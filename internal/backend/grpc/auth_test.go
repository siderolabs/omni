// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package grpc_test

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/cosi-project/runtime/pkg/safe"
	"github.com/cosi-project/runtime/pkg/state"
	"github.com/golang-jwt/jwt/v5"
	"github.com/siderolabs/go-api-signature/api/auth"
	"github.com/siderolabs/go-api-signature/pkg/message"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"
	"golang.org/x/sync/errgroup"
	googlegrpc "google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/siderolabs/omni/client/api/omni/specs"
	"github.com/siderolabs/omni/client/pkg/access/role"
	authres "github.com/siderolabs/omni/client/pkg/omni/resources/auth"
	"github.com/siderolabs/omni/internal/backend/grpc"
	omniruntime "github.com/siderolabs/omni/internal/backend/runtime/omni"
	omnictrl "github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/omni"
	omniauth "github.com/siderolabs/omni/internal/pkg/auth"
	oidcauth "github.com/siderolabs/omni/internal/pkg/auth/oidc"
	"github.com/siderolabs/omni/internal/pkg/auth/user"
	"github.com/siderolabs/omni/internal/pkg/config"
	"github.com/siderolabs/omni/internal/pkg/ctxstore"
)

func TestRegisterPublicKey(t *testing.T) {
	serverState, _ := newAuthServerState(t)

	authServer, err := grpc.NewAuthServer(serverState, config.Services{
		Api: config.Service{
			AdvertisedURL: new("http://localhost:8099"),
		},
	}, zaptest.NewLogger(t))

	require.NoError(t, err)

	ctx, cancel := context.WithTimeout(t.Context(), time.Second*10)
	defer cancel()

	email := "a@a.com"

	key := `-----BEGIN PUBLIC KEY-----
MFkwEwYHKoZIzj0CAQYIKoZIzj0DAQcDQgAE8N0YkTeVTfD8xgJsjSMgvAmZquzv
LwfQb9Oa7fBNdyIiS2GPVzSFQtcIYbxBYBzvEY8RZjteEf7e/c/WWznGTQ==
-----END PUBLIC KEY-----`

	for _, tt := range []struct {
		request    *auth.RegisterPublicKeyRequest
		checkError func(t *testing.T, e error)
		name       string
	}{
		{
			name: "no public key data",
			request: &auth.RegisterPublicKeyRequest{
				Identity: &auth.Identity{
					Email: email,
				},
			},
			checkError: func(t *testing.T, e error) {
				require.Equal(t, codes.InvalidArgument, status.Code(e))
			},
		},
		{
			name: "plain key",
			request: &auth.RegisterPublicKeyRequest{
				Identity: &auth.Identity{
					Email: email,
				},
				PublicKey: &auth.PublicKey{
					PlainKey: &auth.PublicKey_Plain{
						KeyPem:    key,
						NotBefore: timestamppb.Now(),
						NotAfter:  timestamppb.New(time.Now().Add(time.Hour * 7)),
					},
				},
			},
		},
		{
			name: "plain key expiration rejected",
			request: &auth.RegisterPublicKeyRequest{
				Identity: &auth.Identity{
					Email: email,
				},
				PublicKey: &auth.PublicKey{
					PlainKey: &auth.PublicKey_Plain{
						KeyPem:    key,
						NotBefore: timestamppb.Now(),
						NotAfter:  timestamppb.New(time.Now().Add(time.Hour * 9)),
					},
				},
			},
			checkError: func(t *testing.T, e error) {
				require.Equal(t, codes.InvalidArgument, status.Code(e))
			},
		},
		{
			name: "plain key wrong validity range",
			request: &auth.RegisterPublicKeyRequest{
				Identity: &auth.Identity{
					Email: email,
				},
				PublicKey: &auth.PublicKey{
					PlainKey: &auth.PublicKey_Plain{
						KeyPem:    key,
						NotBefore: timestamppb.New(time.Now().Add(time.Hour * 5)),
						NotAfter:  timestamppb.Now(),
					},
				},
			},
			checkError: func(t *testing.T, e error) {
				require.Equal(t, codes.InvalidArgument, status.Code(e))
			},
		},
		{
			name: "plain key wrong not range",
			request: &auth.RegisterPublicKeyRequest{
				Identity: &auth.Identity{
					Email: email,
				},
				PublicKey: &auth.PublicKey{
					PlainKey: &auth.PublicKey_Plain{
						KeyPem:    key,
						NotBefore: timestamppb.New(time.Now().Add(-time.Hour)),
						NotAfter:  timestamppb.New(time.Now().Add(-time.Minute * 10)),
					},
				},
			},
			checkError: func(t *testing.T, e error) {
				require.Equal(t, codes.InvalidArgument, status.Code(e))
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err = authServer.RegisterPublicKey(ctx, tt.request)

			if tt.checkError != nil {
				tt.checkError(t, err)

				return
			}

			require.NoError(t, err)
		})
	}
}

// TestRevokePublicKeyDenials checks that a missing key and a key owned by someone else are answered the same way.
func TestRevokePublicKeyDenials(t *testing.T) {
	serverState, st := newAuthServerState(t)

	authServer, err := grpc.NewAuthServer(serverState, config.Services{
		Api: config.Service{
			AdvertisedURL: new("http://localhost:8099"),
		},
	}, zaptest.NewLogger(t))
	require.NoError(t, err)

	ctx := ctxstore.WithValue(t.Context(), omniauth.RoleContextKey{Role: role.Admin})
	ctx = ctxstore.WithValue(ctx, omniauth.IdentityContextKey{Identity: "caller@a.com"})

	someoneElses := authres.NewPublicKey("aa9e26dbdc5b4e5d9fa5ed21d0f3a2e1")
	someoneElses.TypedSpec().Value.Identity = &specs.Identity{Email: "someone-else@a.com"}

	require.NoError(t, st.Create(ctx, someoneElses))

	_, othersErr := authServer.RevokePublicKey(ctx, &auth.RevokePublicKeyRequest{PublicKeyId: someoneElses.Metadata().ID()})
	_, missingErr := authServer.RevokePublicKey(ctx, &auth.RevokePublicKeyRequest{PublicKeyId: "4a5e1cf0a7b24bd2bb0a6f1d3e7c9088"})

	require.Error(t, othersErr)
	require.Error(t, missingErr)
	require.Equal(t, othersErr.Error(), missingErr.Error())
	require.Equal(t, codes.PermissionDenied, status.Code(othersErr))
}

func TestRevokePublicKey(t *testing.T) {
	serverState, st := newAuthServerState(t)

	authServer, err := grpc.NewAuthServer(serverState, config.Services{
		Api: config.Service{
			AdvertisedURL: new("http://localhost:8099"),
		},
	}, zaptest.NewLogger(t))
	require.NoError(t, err)

	ctx := ctxstore.WithValue(t.Context(), omniauth.RoleContextKey{Role: role.Admin})
	ctx = ctxstore.WithValue(ctx, omniauth.IdentityContextKey{Identity: "caller@a.com"})
	ctx = googlegrpc.NewContextWithServerTransportStream(ctx, noopTransportStream{})

	ownKey := authres.NewPublicKey("aa9e26dbdc5b4e5d9fa5ed21d0f3a2e1")
	ownKey.TypedSpec().Value.Identity = &specs.Identity{Email: "caller@a.com"}

	require.NoError(t, st.Create(ctx, ownKey, state.WithCreateOwner(new(omnictrl.KeyPrunerController{}).Name())))

	_, err = authServer.RevokePublicKey(ctx, &auth.RevokePublicKeyRequest{PublicKeyId: ownKey.Metadata().ID()})
	require.NoError(t, err)

	_, err = st.Get(ctx, ownKey.Metadata())
	require.True(t, state.IsNotFoundError(err), "the key is destroyed: %v", err)
}

// TestConfirmPublicKeyDenials checks that a missing key and a key owned by someone else are answered the same way.
func TestConfirmPublicKeyDenials(t *testing.T) {
	serverState, st := newAuthServerState(t)

	authServer, err := grpc.NewAuthServer(serverState, config.Services{
		Api: config.Service{
			AdvertisedURL: new("http://localhost:8099"),
		},
	}, zaptest.NewLogger(t))
	require.NoError(t, err)

	ctx := ctxstore.WithValue(t.Context(), omniauth.VerifiedEmailContextKey{Email: "caller@a.com"})

	identity := authres.NewIdentity("caller@a.com")
	identity.TypedSpec().Value.UserId = "3f1b7f26-97f6-4d0a-9b4e-2a6b1c0f9d55"

	require.NoError(t, st.Create(ctx, identity))

	someoneElses := authres.NewPublicKey("c1de4a7b90f24e6ab3d5182f6c0e9a44")
	someoneElses.Metadata().Labels().Set(authres.LabelPublicKeyUserID, "8c2e0f11-5a33-4f8d-bb97-1d4e6a0c7b32")

	require.NoError(t, st.Create(ctx, someoneElses))

	_, othersErr := authServer.ConfirmPublicKey(ctx, &auth.ConfirmPublicKeyRequest{PublicKeyId: someoneElses.Metadata().ID()})
	_, missingErr := authServer.ConfirmPublicKey(ctx, &auth.ConfirmPublicKeyRequest{PublicKeyId: "6b0f92c4ad314e7f88a3c5d1e0724b19"})

	require.Error(t, othersErr)
	require.Error(t, missingErr)
	require.Equal(t, othersErr.Error(), missingErr.Error())
	require.Equal(t, codes.PermissionDenied, status.Code(othersErr))
}

// TestPublicKeyRegisterConfirm checks that a registered key is stored only once it is confirmed, and that a wait for an
// unknown key takes as long as a wait for a registered one. Overlapping confirmations of one key all succeed.
func TestPublicKeyRegisterConfirm(t *testing.T) {
	serverState, st := newAuthServerState(t)

	authServer, err := grpc.NewAuthServer(serverState, config.Services{
		Api: config.Service{
			AdvertisedURL: new("http://localhost:8099"),
		},
	}, zaptest.NewLogger(t))
	require.NoError(t, err)

	ctx := ctxstore.WithValue(t.Context(), omniauth.VerifiedEmailContextKey{Email: "caller@a.com"})

	identity := authres.NewIdentity("caller@a.com")
	identity.TypedSpec().Value.UserId = "3f1b7f26-97f6-4d0a-9b4e-2a6b1c0f9d55"
	require.NoError(t, st.Create(ctx, identity))

	user := authres.NewUser(identity.TypedSpec().Value.UserId)
	require.NoError(t, st.Create(ctx, user))

	otherIdentity := authres.NewIdentity("other@a.com")
	otherIdentity.TypedSpec().Value.UserId = "8c2e0f11-5a33-4f8d-bb97-1d4e6a0c7b32"
	require.NoError(t, st.Create(ctx, otherIdentity))

	otherCtx := ctxstore.WithValue(t.Context(), omniauth.VerifiedEmailContextKey{Email: "other@a.com"})

	registerWithLifetime := func(email, keyPem string, lifetime time.Duration) string {
		resp, registerErr := authServer.RegisterPublicKey(ctx, &auth.RegisterPublicKeyRequest{
			Identity: &auth.Identity{Email: email},
			PublicKey: &auth.PublicKey{
				PlainKey: &auth.PublicKey_Plain{
					KeyPem:    keyPem,
					NotBefore: timestamppb.Now(),
					NotAfter:  timestamppb.New(time.Now().Add(lifetime)),
				},
			},
		})
		require.NoError(t, registerErr)

		return resp.PublicKeyId
	}

	register := func(email, keyPem string) string {
		return registerWithLifetime(email, keyPem, time.Hour)
	}

	awaitWithin := func(keyID string, timeout time.Duration) error {
		awaitCtx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()

		_, awaitErr := authServer.AwaitPublicKeyConfirmation(awaitCtx, &auth.AwaitPublicKeyConfirmationRequest{PublicKeyId: keyID})

		return awaitErr
	}

	callerKeyPEM := `-----BEGIN PUBLIC KEY-----
MFkwEwYHKoZIzj0CAQYIKoZIzj0DAQcDQgAE8N0YkTeVTfD8xgJsjSMgvAmZquzv
LwfQb9Oa7fBNdyIiS2GPVzSFQtcIYbxBYBzvEY8RZjteEf7e/c/WWznGTQ==
-----END PUBLIC KEY-----`

	keyID := register("caller@a.com", callerKeyPEM)

	_, err = safe.StateGetByID[*authres.PublicKey](ctx, st, keyID)
	require.True(t, state.IsNotFoundError(err), "the key must not be stored before it is confirmed")

	// a registered key and a key of an unknown email wait the same way
	registeredErr := awaitWithin(keyID, 100*time.Millisecond)
	unknownID := register("nobody@a.com", `-----BEGIN PUBLIC KEY-----
MFkwEwYHKoZIzj0CAQYIKoZIzj0DAQcDQgAEsJ+S5HzNM92M894Nv1oa+wWBVBDf
hsVo7TvVWjCmeFq64NncUawbmwbeWaYoSahFCc7jRVqrL+txdG9p+9+YHg==
-----END PUBLIC KEY-----`)
	unknownErr := awaitWithin(unknownID, 100*time.Millisecond)

	require.Error(t, registeredErr)
	require.Equal(t, registeredErr.Error(), unknownErr.Error())

	// another user cannot confirm the key, and it is not stored
	_, err = authServer.ConfirmPublicKey(otherCtx, &auth.ConfirmPublicKeyRequest{PublicKeyId: keyID})
	require.Equal(t, codes.PermissionDenied, status.Code(err))

	_, err = safe.StateGetByID[*authres.PublicKey](ctx, st, keyID)
	require.True(t, state.IsNotFoundError(err))

	var eg errgroup.Group

	eg.Go(func() error { return awaitWithin(keyID, 10*time.Second) })

	for range 4 {
		eg.Go(func() error {
			_, confirmErr := authServer.ConfirmPublicKey(ctx, &auth.ConfirmPublicKeyRequest{PublicKeyId: keyID})

			return confirmErr
		})
	}

	require.NoError(t, eg.Wait())

	stored, err := safe.StateGetByID[*authres.PublicKey](ctx, st, keyID)
	require.NoError(t, err)
	require.True(t, stored.TypedSpec().Value.Confirmed) //nolint:staticcheck
	require.Equal(t, identity.TypedSpec().Value.UserId, stored.Metadata().Labels().Raw()[authres.LabelPublicKeyUserID])

	// a wait after the confirmation returns without waiting, and a second confirmation succeeds
	require.NoError(t, awaitWithin(keyID, time.Second))

	_, err = authServer.ConfirmPublicKey(ctx, &auth.ConfirmPublicKeyRequest{PublicKeyId: keyID})
	require.NoError(t, err)

	// the stored key registered again for an email without a user does not block its owner
	register("nobody@a.com", callerKeyPEM)

	_, err = authServer.ConfirmPublicKey(ctx, &auth.ConfirmPublicKeyRequest{PublicKeyId: keyID})
	require.NoError(t, err)

	// a key registered before its user existed is bound to the user created by the login in the meantime
	nobody := authres.NewIdentity("nobody@a.com")
	nobody.TypedSpec().Value.UserId = "5d7e2c90-1f4b-4a8e-9c3d-6b2a0e8f1c47"
	require.NoError(t, st.Create(ctx, nobody))
	require.NoError(t, st.Create(ctx, authres.NewUser(nobody.TypedSpec().Value.UserId)))

	_, err = authServer.ConfirmPublicKey(otherCtx, &auth.ConfirmPublicKeyRequest{PublicKeyId: unknownID})
	require.Equal(t, codes.PermissionDenied, status.Code(err))

	_, err = authServer.ConfirmPublicKey(ctxstore.WithValue(t.Context(), omniauth.VerifiedEmailContextKey{Email: "nobody@a.com"}),
		&auth.ConfirmPublicKeyRequest{PublicKeyId: unknownID})
	require.NoError(t, err)

	stored, err = safe.StateGetByID[*authres.PublicKey](ctx, st, unknownID)
	require.NoError(t, err)
	require.Equal(t, nobody.TypedSpec().Value.UserId, stored.Metadata().Labels().Raw()[authres.LabelPublicKeyUserID])

	// a registered key whose ID is taken by a key of another user in the meantime is not confirmed
	takenID := register("caller@a.com", `-----BEGIN PUBLIC KEY-----
MFkwEwYHKoZIzj0CAQYIKoZIzj0DAQcDQgAEtIVVNP0J82GHkzOMh5DWZpmaw8No
rjVb6m+7ndeoP+9CB3SOfmjkCJDJpr/Mgc4u6sh8leeEMXjUFGRg1nsY8A==
-----END PUBLIC KEY-----`)

	taken := authres.NewPublicKey(takenID)
	taken.Metadata().Labels().Set(authres.LabelPublicKeyUserID, otherIdentity.TypedSpec().Value.UserId)
	require.NoError(t, st.Create(ctx, taken))

	_, err = authServer.ConfirmPublicKey(ctx, &auth.ConfirmPublicKeyRequest{PublicKeyId: takenID})
	require.Equal(t, codes.PermissionDenied, status.Code(err))

	// a registered key that expired before the confirmation is not confirmed
	expiredID := registerWithLifetime("caller@a.com", `-----BEGIN PUBLIC KEY-----
MFkwEwYHKoZIzj0CAQYIKoZIzj0DAQcDQgAE3WDXzo5+zBpxy8gVRLkIGSFmUEb6
e3jZVPlrk+078y8/+99sKfmGskU+ynBsKNglG/uy2LO1yl8WGXhJtXJF+w==
-----END PUBLIC KEY-----`, 200*time.Millisecond)

	time.Sleep(300 * time.Millisecond)

	_, err = authServer.ConfirmPublicKey(ctx, &auth.ConfirmPublicKeyRequest{PublicKeyId: expiredID})
	require.Equal(t, codes.PermissionDenied, status.Code(err))

	// a key stored unconfirmed by an earlier version is confirmed in place
	stored = authres.NewPublicKey("6b0f92c4ad314e7f88a3c5d1e0724b19")
	stored.Metadata().Labels().Set(authres.LabelPublicKeyUserID, identity.TypedSpec().Value.UserId)
	stored.TypedSpec().Value.Expiration = timestamppb.New(time.Now().Add(time.Hour))
	require.NoError(t, st.Create(ctx, stored, state.WithCreateOwner(new(omnictrl.KeyPrunerController{}).Name())))

	_, err = authServer.ConfirmPublicKey(ctx, &auth.ConfirmPublicKeyRequest{PublicKeyId: stored.Metadata().ID()})
	require.NoError(t, err)
	require.NoError(t, awaitWithin(stored.Metadata().ID(), time.Second))
}

// TestPendingKeyApprovalWindow checks that a pending key can be confirmed only in the 5 minutes after its registration,
// and that registering the same key again does not start a new approval window.
func TestPendingKeyApprovalWindow(t *testing.T) {
	const id = "3f9c1a7e90f24e6ab3d5182f6c0e9a44"

	start := time.Now()

	keyRegisteredAt := func(registeredAt time.Time) *authres.PublicKey {
		key := authres.NewPublicKey(id)
		key.TypedSpec().Value.Expiration = timestamppb.New(registeredAt.Add(10 * time.Minute))
		key.Metadata().SetCreated(registeredAt)

		return key
	}

	pending := grpc.NewPendingKeys()
	pending.Add(keyRegisteredAt(start), start)

	assert.True(t, pending.CanConfirm(id, start.Add(5*time.Minute)))
	assert.False(t, pending.CanConfirm(id, start.Add(5*time.Minute+time.Nanosecond)))

	// the same key registered again with new validity dates, also after the first registration has expired
	for _, registeredAt := range []time.Time{
		start.Add(6 * time.Minute),
		start.Add(time.Hour),
		start.Add(8*time.Hour - time.Minute),
	} {
		pending.Add(keyRegisteredAt(registeredAt), registeredAt)

		assert.False(t, pending.CanConfirm(id, registeredAt), "registered again at %s", registeredAt.Sub(start))
	}
}

// TestRegisterPublicKeyLimited checks that registrations from one address are limited, and other addresses are not affected.
func TestRegisterPublicKeyLimited(t *testing.T) {
	serverState, _ := newAuthServerState(t)

	authServer, err := grpc.NewAuthServer(serverState, config.Services{
		Api: config.Service{
			AdvertisedURL: new("http://localhost:8099"),
		},
	}, zaptest.NewLogger(t))
	require.NoError(t, err)

	register := func(ip string) error {
		ctx := metadata.NewIncomingContext(t.Context(), metadata.Pairs("x-forwarded-for", ip))

		_, registerErr := authServer.RegisterPublicKey(ctx, &auth.RegisterPublicKeyRequest{
			Identity: &auth.Identity{Email: "nobody@a.com"},
			PublicKey: &auth.PublicKey{
				PlainKey: &auth.PublicKey_Plain{
					KeyPem: `-----BEGIN PUBLIC KEY-----
MFkwEwYHKoZIzj0CAQYIKoZIzj0DAQcDQgAE8N0YkTeVTfD8xgJsjSMgvAmZquzv
LwfQb9Oa7fBNdyIiS2GPVzSFQtcIYbxBYBzvEY8RZjteEf7e/c/WWznGTQ==
-----END PUBLIC KEY-----`,
					NotBefore: timestamppb.Now(),
					NotAfter:  timestamppb.New(time.Now().Add(time.Hour)),
				},
			},
		})

		return registerErr
	}

	for range grpc.RegistrationBurst {
		require.NoError(t, register("203.0.113.9"))
	}

	require.Equal(t, codes.ResourceExhausted, status.Code(register("203.0.113.9")))
	require.NoError(t, register("203.0.113.10"))
}

// TestAwaitPublicKeyConfirmationLimited checks that confirmation waits from one address are limited, and other addresses are not affected.
func TestAwaitPublicKeyConfirmationLimited(t *testing.T) {
	serverState, _ := newAuthServerState(t)

	authServer, err := grpc.NewAuthServer(serverState, config.Services{
		Api: config.Service{
			AdvertisedURL: new("http://localhost:8099"),
		},
	}, zaptest.NewLogger(t))
	require.NoError(t, err)

	await := func(ip string) error {
		// canceled, so that an allowed call returns without waiting
		ctx, cancel := context.WithCancel(metadata.NewIncomingContext(t.Context(), metadata.Pairs("x-forwarded-for", ip)))
		cancel()

		_, awaitErr := authServer.AwaitPublicKeyConfirmation(ctx, &auth.AwaitPublicKeyConfirmationRequest{PublicKeyId: "missing"})

		return awaitErr
	}

	for range grpc.RegistrationBurst {
		require.NotEqual(t, codes.ResourceExhausted, status.Code(await("203.0.113.9")))
	}

	require.Equal(t, codes.ResourceExhausted, status.Code(await("203.0.113.9")))
	require.NotEqual(t, codes.ResourceExhausted, status.Code(await("203.0.113.10")))
}

func TestConfirmPublicKeySyncsOIDCUser(t *testing.T) {
	const email = "newcomer@example.com"

	idpKey, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)

	jwksServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		assert.NoError(t, json.NewEncoder(w).Encode(map[string]any{
			"keys": []map[string]string{{
				"kty": "RSA",
				"alg": "RS256",
				"kid": "test",
				"n":   base64.RawURLEncoding.EncodeToString(idpKey.N.Bytes()),
				"e":   base64.RawURLEncoding.EncodeToString(big.NewInt(int64(idpKey.E)).Bytes()),
			}},
		}))
	}))
	t.Cleanup(jwksServer.Close)

	provider := (&oidc.ProviderConfig{IssuerURL: "https://idp.example.com", JWKSURL: jwksServer.URL}).NewProvider(t.Context())

	verifier, err := oidcauth.NewIDTokenVerifier(t.Context(), provider, "omni", false)
	require.NoError(t, err)

	serverState, st := newAuthServerState(t)
	require.NoError(t, user.Ensure(t.Context(), st, "admin@example.com", role.Admin, false))

	authServer, err := grpc.NewOIDCAuthServer(serverState, config.Services{Api: config.Service{AdvertisedURL: new("http://localhost:8099")}},
		verifier, user.NewSyncer(serverState, zaptest.NewLogger(t), "", true), zaptest.NewLogger(t))
	require.NoError(t, err)

	// login confirms a key with an ID token carrying the given groups, the user is synced before the key is looked up
	login := func(groups ...string) {
		idToken := jwt.NewWithClaims(jwt.SigningMethodRS256, jwt.MapClaims{
			"iss":            "https://idp.example.com",
			"aud":            "omni",
			"sub":            "1",
			"iat":            time.Now().Unix(),
			"exp":            time.Now().Add(time.Hour).Unix(),
			"email":          email,
			"email_verified": true,
			"groups":         groups,
		})
		idToken.Header["kid"] = "test"

		signedIDToken, signErr := idToken.SignedString(idpKey)
		require.NoError(t, signErr)

		md := metadata.Pairs("authorization", "Bearer "+signedIDToken)

		ctx := ctxstore.WithValue(t.Context(), omniauth.GRPCMessageContextKey{Message: message.NewGRPC(md, "/auth.AuthService/ConfirmPublicKey")})
		ctx = ctxstore.WithValue(ctx, omniauth.VerifiedEmailContextKey{Email: email})

		_, confirmErr := authServer.ConfirmPublicKey(ctx, &auth.ConfirmPublicKeyRequest{PublicKeyId: "unknown"})
		require.Equal(t, codes.PermissionDenied, status.Code(confirmErr))
	}

	// the first login creates the user, and the next one brings the changed groups, without going through the login callback
	login("devs")
	login("ops")

	identity, err := safe.StateGetByID[*authres.Identity](t.Context(), st, email)
	require.NoError(t, err)

	assert.Equal(t, map[string]string{
		authres.LabelIdentityUserID:            identity.TypedSpec().Value.UserId,
		authres.OIDCLabelPrefix + "groups/ops": "",
	}, identity.Metadata().Labels().Raw())
}

// newAuthServerState returns a state with the access checks for the auth server, and the same state without them for the setup of the test.
func newAuthServerState(t *testing.T) (state.State, state.State) {
	t.Helper()

	authorized, unauthorized, err := omniruntime.NewAuthorizedState("https://omni.example.org")
	require.NoError(t, err)

	return authorized, unauthorized
}

// noopTransportStream accepts the headers a handler sets, as there is no real gRPC stream in the test.
type noopTransportStream struct{}

func (noopTransportStream) Method() string               { return "" }
func (noopTransportStream) SetHeader(metadata.MD) error  { return nil }
func (noopTransportStream) SendHeader(metadata.MD) error { return nil }
func (noopTransportStream) SetTrailer(metadata.MD) error { return nil }

func TestAuthRequestSizeLimit(t *testing.T) {
	t.Parallel()

	serverState, _ := newAuthServerState(t)

	authServer, err := grpc.NewAuthServer(serverState, config.Services{
		Api: config.Service{
			AdvertisedURL: new("http://localhost:8099"),
		},
	}, zaptest.NewLogger(t))
	require.NoError(t, err)

	_, err = authServer.RegisterPublicKey(t.Context(), &auth.RegisterPublicKeyRequest{
		Identity: &auth.Identity{
			Email: strings.Repeat("a", 16<<10) + "@example.com",
		},
	})
	require.Equal(t, codes.InvalidArgument, status.Code(err))
	assert.ErrorContains(t, err, "exceeds maximum allowed size")

	_, err = authServer.RegisterPublicKey(t.Context(), &auth.RegisterPublicKeyRequest{
		Identity: &auth.Identity{
			Email: "user@example.com",
		},
		PublicKey: &auth.PublicKey{
			PlainKey: &auth.PublicKey_Plain{
				KeyPem: strings.Repeat("a", 16<<10),
			},
		},
	})
	require.Equal(t, codes.InvalidArgument, status.Code(err))
	assert.ErrorContains(t, err, "exceeds maximum allowed size")

	_, err = authServer.AwaitPublicKeyConfirmation(t.Context(), &auth.AwaitPublicKeyConfirmationRequest{
		PublicKeyId: strings.Repeat("k", 16<<10),
	})
	require.Equal(t, codes.InvalidArgument, status.Code(err))
	assert.ErrorContains(t, err, "exceeds maximum allowed size")
}
