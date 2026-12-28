// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

// Package serviceaccount defines common code for creating a service account.
package serviceaccount

import (
	"context"
	"errors"
	"fmt"

	"github.com/cosi-project/runtime/pkg/resource"
	"github.com/cosi-project/runtime/pkg/safe"
	"github.com/cosi-project/runtime/pkg/state"
	"github.com/google/uuid"
	"github.com/hashicorp/go-multierror"
	"github.com/siderolabs/go-api-signature/pkg/pgp"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/siderolabs/omni/client/api/omni/specs"
	"github.com/siderolabs/omni/client/pkg/access"
	"github.com/siderolabs/omni/client/pkg/access/role"
	authres "github.com/siderolabs/omni/client/pkg/omni/resources/auth"
	"github.com/siderolabs/omni/internal/pkg/auth"
	"github.com/siderolabs/omni/internal/pkg/auth/actor"
	"github.com/siderolabs/omni/internal/pkg/authz/grants"
)

// Create a service account with the given role.
func Create(ctx context.Context, st state.State, name, roleName string, armoredPGPPublicKey []byte) (string, error) {
	sa := access.ParseServiceAccountFromName(name)
	if sa.BaseName == "" {
		return "", fmt.Errorf("%w: the name of a service account must not be empty", ErrInvalid)
	}

	if roleName == "" {
		return "", fmt.Errorf("%w: the role of the service account is required", ErrInvalid)
	}

	saRole, err := role.Parse(roleName)
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrInvalid, err)
	}

	if sa.IsInfraProvider && saRole != role.InfraProvider {
		return "", fmt.Errorf("%w: infra-provider service accounts must have the role %q", ErrInvalid, role.InfraProvider)
	}

	if saRole == role.InfraProvider && !sa.IsInfraProvider {
		return "", fmt.Errorf("%w: service accounts with role %q must be prefixed with %q", ErrInvalid, role.InfraProvider, access.InfraProviderServiceAccountPrefix)
	}

	id := sa.FullID()

	ctx = actor.MarkContextAsInternalActor(ctx)

	ptr := authres.NewIdentity(id).Metadata()

	_, err = st.Get(ctx, ptr)
	if err == nil {
		return "", &eConflict{
			error: fmt.Errorf("service account %q already exists", id),
			res:   ptr,
		}
	}

	if !state.IsNotFoundError(err) { // the identity must not exist
		return "", err
	}

	key, err := access.ValidatePGPPublicKey(
		armoredPGPPublicKey,
		pgp.WithMaxAllowedLifetime(auth.ServiceAccountMaxAllowedLifetime),
	)
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrInvalid, err)
	}

	newUserID := uuid.NewString()

	publicKeyResource := authres.NewPublicKey(key.ID)
	publicKeyResource.Metadata().Labels().Set(authres.LabelPublicKeyUserID, newUserID)

	if sa.IsInfraProvider {
		publicKeyResource.Metadata().Labels().Set(authres.LabelInfraProvider, "")
	}

	publicKeyResource.TypedSpec().Value.PublicKey = key.Data
	publicKeyResource.TypedSpec().Value.Expiration = timestamppb.New(key.Expiration)

	// register the public key of the service account as "confirmed" because we are already authenticated
	publicKeyResource.TypedSpec().Value.Confirmed = true //nolint:staticcheck

	publicKeyResource.TypedSpec().Value.Identity = &specs.Identity{
		Email: id,
	}

	err = st.Create(ctx, publicKeyResource)
	if err != nil {
		return "", err
	}

	// create the identity resource representing the service account
	identity := authres.NewIdentity(id)
	identity.TypedSpec().Value.UserId = newUserID
	identity.Metadata().Labels().Set(authres.LabelIdentityUserID, newUserID)
	identity.Metadata().Labels().Set(authres.LabelIdentityTypeServiceAccount, "")

	if sa.IsInfraProvider {
		identity.Metadata().Labels().Set(authres.LabelInfraProvider, "")
	}

	err = st.Create(ctx, identity)
	if err != nil {
		return "", err
	}

	// create the user resource representing the service account
	user := authres.NewUser(newUserID)
	user.TypedSpec().Value.Role = string(saRole)

	if sa.IsInfraProvider {
		user.Metadata().Labels().Set(authres.LabelInfraProvider, "")
	}

	err = st.Create(ctx, user)
	if err != nil {
		_ = st.Destroy(ctx, identity.Metadata()) //nolint:errcheck // best-effort cleanup

		return "", err
	}

	if err = st.Create(ctx, authres.NewIdentityLastActive(id)); err != nil {
		return "", err
	}

	return key.ID, grants.SetAccountRole(ctx, st, id, saRole)
}

// Destroy service account.
func Destroy(ctx context.Context, st state.State, name string) error {
	sa := access.ParseServiceAccountFromName(name)
	id := sa.FullID()

	identity, err := safe.StateGet[*authres.Identity](ctx, st, authres.NewIdentity(id).Metadata())
	if err != nil {
		return err
	}

	_, isServiceAccount := identity.Metadata().Labels().Get(authres.LabelIdentityTypeServiceAccount)
	if !isServiceAccount {
		return &eNotFound{}
	}

	pubKeys, err := st.List(
		ctx,
		authres.NewPublicKey("").Metadata(),
		state.WithLabelQuery(resource.LabelEqual(authres.LabelIdentityUserID, identity.TypedSpec().Value.UserId)),
	)
	if err != nil {
		return err
	}

	// Remove the account RoleBinding first so a new service account with the same name does not inherit the role.
	if err = grants.SetAccountRole(ctx, st, id, role.None); err != nil {
		return err
	}

	var destroyErr error

	for _, pubKey := range pubKeys.Items {
		err = st.TeardownAndDestroy(ctx, pubKey.Metadata())
		if err != nil && !state.IsNotFoundError(err) {
			destroyErr = multierror.Append(destroyErr, err)
		}
	}

	err = st.TeardownAndDestroy(ctx, identity.Metadata())
	if err != nil && !state.IsNotFoundError(err) {
		destroyErr = multierror.Append(destroyErr, err)
	}

	err = st.TeardownAndDestroy(ctx, authres.NewUser(identity.TypedSpec().Value.UserId).Metadata())
	if err != nil && !state.IsNotFoundError(err) {
		destroyErr = multierror.Append(destroyErr, err)
	}

	return destroyErr
}

// ErrLastKey is returned when revoking the only remaining key of a service account.
var ErrLastKey = errors.New("cannot revoke the last key of a service account, destroy the service account instead")

// RevokeKey destroys a single public key of the service account.
func RevokeKey(ctx context.Context, st state.State, name, publicKeyID string) error {
	sa := access.ParseServiceAccountFromName(name)
	id := sa.FullID()

	identity, err := safe.StateGet[*authres.Identity](ctx, st, authres.NewIdentity(id).Metadata())
	if err != nil {
		return err
	}

	_, isServiceAccount := identity.Metadata().Labels().Get(authres.LabelIdentityTypeServiceAccount)
	if !isServiceAccount {
		return &eNotFound{}
	}

	pubKeys, err := safe.StateListAll[*authres.PublicKey](
		ctx,
		st,
		state.WithLabelQuery(resource.LabelEqual(authres.LabelPublicKeyUserID, identity.TypedSpec().Value.UserId)),
	)
	if err != nil {
		return err
	}

	var (
		found       bool
		runningKeys int
	)

	for pubKey := range pubKeys.All() {
		if pubKey.Metadata().Phase() != resource.PhaseRunning {
			continue
		}

		runningKeys++

		if pubKey.Metadata().ID() == publicKeyID {
			found = true
		}
	}

	if !found {
		return &eNotFound{error: fmt.Errorf("public key %q not found", publicKeyID)}
	}

	if runningKeys == 1 {
		return ErrLastKey
	}

	return st.TeardownAndDestroy(ctx, authres.NewPublicKey(publicKeyID).Metadata())
}
