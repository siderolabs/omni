// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package grpc

import (
	"errors"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp/packet"
	pgpcrypto "github.com/ProtonMail/gopenpgp/v3/crypto"
	authpb "github.com/siderolabs/go-api-signature/api/auth"
	"github.com/siderolabs/go-api-signature/pkg/pgp"
	"github.com/siderolabs/go-api-signature/pkg/plain"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/siderolabs/omni/client/api/omni/specs"
)

type publicKey struct {
	expiration time.Time
	id         string
	data       []byte
	keyType    specs.PublicKeySpec_Type
}

// validatePublicKey validates the public key in the request and returns a publicKey.
func validatePublicKey(keypb *authpb.PublicKey) (publicKey, error) {
	switch {
	case keypb.GetWebauthnData() != nil:
		return publicKey{}, status.Error(codes.Unimplemented, "unimplemented") // todo: implement webauthn
	case keypb.GetPlainKey() != nil:
		return validatePlainKey(keypb)
	case keypb.GetPgpData() != nil:
		return validatePGPPublicKey(keypb.PgpData)
	}

	return publicKey{}, status.Error(codes.InvalidArgument, "no public key data provided")
}

func validatePlainKey(keypb *authpb.PublicKey) (publicKey, error) {
	key, err := plain.ParseKey([]byte(keypb.PlainKey.KeyPem))
	if err != nil {
		return publicKey{}, err
	}

	now := time.Now()
	notBefore := keypb.PlainKey.NotBefore.AsTime()
	notAfter := keypb.PlainKey.NotAfter.AsTime()

	if !notBefore.Before(notAfter) {
		return publicKey{}, status.Error(codes.InvalidArgument, "public key 'not_before' is after 'not_after'")
	}

	if now.Before(notBefore.Add(-pgp.DefaultAllowedClockSkew)) {
		return publicKey{}, status.Error(codes.InvalidArgument, "public key 'not_before' > now")
	}

	if !now.Before(notAfter.Add(pgp.DefaultAllowedClockSkew)) {
		return publicKey{}, status.Error(codes.InvalidArgument, "public key is expired")
	}

	lifespan := notAfter.Sub(notBefore)

	if lifespan > pgp.DefaultMaxAllowedLifetime {
		return publicKey{}, status.Error(codes.InvalidArgument, "public key expiration time exceeds max allowed lifetime")
	}

	return publicKey{
		data:       []byte(keypb.PlainKey.KeyPem),
		id:         key.ID(),
		expiration: notAfter,
		keyType:    specs.PublicKeySpec_PLAIN,
	}, nil
}

func validatePGPPublicKey(armored []byte, opts ...pgp.ValidationOption) (publicKey, error) {
	pgpKey, err := pgpcrypto.NewKeyFromArmored(string(armored))
	if err != nil {
		return publicKey{}, err
	}

	key, err := pgp.NewKey(pgpKey)
	if err != nil {
		return publicKey{}, err
	}

	err = key.Validate(opts...)
	if err != nil {
		return publicKey{}, err
	}

	if key.IsPrivate() {
		return publicKey{}, errors.New("PGP key contains private key")
	}

	sig, _ := pgpKey.GetEntity().PrimaryIdentity(time.Time{}, &packet.Config{})
	if sig == nil {
		return publicKey{}, errors.New("PGP key has no primary identity")
	}

	lifetimeSecs := sig.KeyLifetimeSecs
	if lifetimeSecs == nil {
		return publicKey{}, errors.New("PGP key has no expiration")
	}

	expiration := pgpKey.GetEntity().PrimaryKey.CreationTime.Add(time.Duration(*lifetimeSecs) * time.Second)

	return publicKey{
		data:       armored,
		id:         pgpKey.GetFingerprint(),
		expiration: expiration,
		keyType:    specs.PublicKeySpec_PGP,
	}, nil
}
