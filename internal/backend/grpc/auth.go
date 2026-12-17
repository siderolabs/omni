// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package grpc

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/cosi-project/runtime/pkg/resource"
	"github.com/cosi-project/runtime/pkg/safe"
	"github.com/cosi-project/runtime/pkg/state"
	gateway "github.com/grpc-ecosystem/grpc-gateway/v2/runtime"
	authpb "github.com/siderolabs/go-api-signature/api/auth"
	"github.com/siderolabs/go-api-signature/pkg/message"
	"go.uber.org/zap"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/emptypb"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/siderolabs/omni/client/api/omni/specs"
	authres "github.com/siderolabs/omni/client/pkg/omni/resources/auth"
	"github.com/siderolabs/omni/internal/backend/grpc/cookies"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/omni"
	"github.com/siderolabs/omni/internal/backend/services/workloadproxy"
	"github.com/siderolabs/omni/internal/pkg/auth"
	"github.com/siderolabs/omni/internal/pkg/auth/actor"
	oidcauth "github.com/siderolabs/omni/internal/pkg/auth/oidc"
	"github.com/siderolabs/omni/internal/pkg/auth/user"
	"github.com/siderolabs/omni/internal/pkg/config"
	"github.com/siderolabs/omni/internal/pkg/ctxstore"
)

const (
	loginPath = "/authenticate"

	// tsgen:authPublicKeyIDQueryParam
	publicKeyIDQueryParam = "public-key-id"

	awaitPublicKeyConfirmationTimeout = 5 * time.Minute
)

// errPublicKeyNotConfirmed is the answer whichever way the key cannot be confirmed. It names no cause, because the key
// may be gone as well as owned by someone else, and points at the one step that helps in both cases.
var errPublicKeyNotConfirmed = status.Error(codes.PermissionDenied, "this login link is not valid, start the login again")

// workloadProxyCookieSameSite is Lax so that a link to an exposed service still works when someone
// follows it from outside the instance domain. Strict withholds these cookies on that navigation and
// turns the click into a full login round trip for a person who is already logged in. The proxy
// handler reads fetch metadata to refuse cross-site subresource loads and unsafe methods, which is
// the part SameSite cannot express on its own.
const workloadProxyCookieSameSite = http.SameSiteLaxMode

type authServer struct {
	authpb.UnimplementedAuthServiceServer

	logger                    *zap.Logger
	loginURL                  *url.URL
	oidcVerifier              *oidcauth.IDTokenVerifier
	oidcSyncer                *user.Syncer
	state                     state.State
	workloadProxyCookieDomain string
	pending                   pendingKeys
	registrations             SourceLimiter
	confirmationWaits         SourceLimiter
}

func newAuthServer(state state.State, services config.Services, oidcVerifier *oidcauth.IDTokenVerifier, oidcSyncer *user.Syncer, logger *zap.Logger) (*authServer, error) {
	advertisedURL, err := url.Parse(services.Api.URL())
	if err != nil {
		return nil, err
	}

	var workloadProxyCookieDomain string

	domainParts := strings.Split(advertisedURL.Hostname(), ".")
	if len(domainParts) < 2 {
		workloadProxyCookieDomain = domainParts[0]
	} else {
		workloadProxyCookieDomain = "." + strings.Join(domainParts[1:], ".")
	}

	loginURL, err := url.Parse(services.Api.URL())
	if err != nil {
		return nil, err
	}

	return &authServer{
		state:                     state,
		logger:                    logger,
		workloadProxyCookieDomain: workloadProxyCookieDomain,
		loginURL:                  loginURL,
		oidcVerifier:              oidcVerifier,
		oidcSyncer:                oidcSyncer,
		pending:                   pendingKeys{keys: map[string]*authres.PublicKey{}},
	}, nil
}

func (s *authServer) register(server grpc.ServiceRegistrar) {
	authpb.RegisterAuthServiceServer(server, s)
}

func (s *authServer) gateway(ctx context.Context, mux *gateway.ServeMux, address string, opts []grpc.DialOption) error {
	return authpb.RegisterAuthServiceHandlerFromEndpoint(ctx, mux, address, opts)
}

const maxAuthRequestSize = 16 << 10 // 16 KiB

// RegisterPublicKey registers a public key for the given identity.
// The registered key will be unconfirmed, and a login page URL will be returned.
func (s *authServer) RegisterPublicKey(ctx context.Context, request *authpb.RegisterPublicKeyRequest) (*authpb.RegisterPublicKeyResponse, error) {
	if size := proto.Size(request); size > maxAuthRequestSize {
		return nil, status.Errorf(codes.InvalidArgument, "request size %d exceeds maximum allowed size %d", size, maxAuthRequestSize)
	}

	if !s.registrations.Allow(sourceAddress(ctx), time.Now()) {
		return nil, status.Error(codes.ResourceExhausted, "too many public key registrations from this address, try again later")
	}

	ctx = actor.MarkContextAsInternalActor(ctx)

	email := strings.ToLower(request.GetIdentity().GetEmail())

	pubKey, err := validatePublicKey(request.GetPublicKey())
	if err != nil {
		return nil, err
	}

	result := &authpb.RegisterPublicKeyResponse{
		PublicKeyId: pubKey.id,
		LoginUrl:    s.buildLoginURL(pubKey.id),
	}

	newPubKey := authres.NewPublicKey(pubKey.id)

	newPubKey.TypedSpec().Value.Confirmed = true //nolint:staticcheck
	newPubKey.TypedSpec().Value.PublicKey = pubKey.data
	newPubKey.TypedSpec().Value.Type = pubKey.keyType
	newPubKey.TypedSpec().Value.Expiration = timestamppb.New(pubKey.expiration)
	newPubKey.TypedSpec().Value.Identity = &specs.Identity{
		Email: email,
	}

	_, err = safe.StateGet[*authres.PublicKey](ctx, s.state, newPubKey.Metadata())
	if err == nil {
		return result, nil // it already exists, do nothing
	}

	if !state.IsNotFoundError(err) {
		return nil, err
	}

	identity, err := safe.StateGet[*authres.Identity](ctx, s.state, authres.NewIdentity(email).Metadata())
	if state.IsNotFoundError(err) {
		s.logger.Info(
			"new public key registered for an identity which does not exist yet",
			zap.String("email", email),
			zap.String("fingerprint", pubKey.id),
		)

		// the login can create the user, the key is bound to it on confirmation
		// we do not fail explicitly to prevent user enumeration
		s.pending.add(newPubKey, time.Now())

		return result, nil
	}

	if err != nil {
		return nil, err
	}

	newPubKey.Metadata().Labels().Set(authres.LabelPublicKeyUserID, identity.TypedSpec().Value.GetUserId())

	s.pending.add(newPubKey, time.Now()) // stored once it is confirmed

	s.logger.Info(
		"new public key registered",
		zap.String("email", email),
		zap.String("fingerprint", pubKey.id),
		zap.Time("expiration", pubKey.expiration),
	)

	return result, nil
}

// AwaitPublicKeyConfirmation waits until the public key with the given information is confirmed.
func (s *authServer) AwaitPublicKeyConfirmation(ctx context.Context, request *authpb.AwaitPublicKeyConfirmationRequest) (*emptypb.Empty, error) {
	if size := proto.Size(request); size > maxAuthRequestSize {
		return nil, status.Errorf(codes.InvalidArgument, "request size %d exceeds maximum allowed size %d", size, maxAuthRequestSize)
	}

	// each call keeps a watch open until the timeout
	if !s.confirmationWaits.Allow(sourceAddress(ctx), time.Now()) {
		return nil, status.Error(codes.ResourceExhausted, "too many public key confirmation requests from this address, try again later")
	}

	ctx = actor.MarkContextAsInternalActor(ctx)

	ctx, cancel := context.WithTimeout(ctx, awaitPublicKeyConfirmationTimeout)
	defer cancel()

	pubKey := authres.NewPublicKey(request.GetPublicKeyId())

	_, err := s.state.WatchFor(ctx, pubKey.Metadata(),
		state.WithEventTypes(state.Created, state.Updated),
		state.WithCondition(func(r resource.Resource) (bool, error) {
			pubKeyResource, ok := r.(*authres.PublicKey)
			if !ok {
				return false, errors.New("resource is not a PublicKey")
			}

			return pubKeyResource.TypedSpec().Value.GetConfirmed(), nil //nolint:staticcheck
		}))
	if err != nil {
		return nil, err
	}

	return &emptypb.Empty{}, nil
}

// storePendingKey creates the resource of a pending key. A conflict is accepted when the stored key belongs to the same user.
func (s *authServer) storePendingKey(ctx context.Context, pubKey *authres.PublicKey, email, userID string) error {
	storedKey := pubKey.DeepCopy()
	storedKey.Metadata().Labels().Set(authres.LabelPublicKeyUserID, userID)

	if err := s.state.Create(ctx, storedKey, state.WithCreateOwner(new(omni.KeyPrunerController{}).Name())); err != nil {
		if !state.IsConflictError(err) {
			return err
		}

		// stored in the meantime, by another confirmation of the same key or by something else
		stored, err := safe.StateGetByID[*authres.PublicKey](ctx, s.state, pubKey.Metadata().ID())
		if err != nil {
			return err
		}

		if storedUserID, _ := stored.Metadata().Labels().Get(authres.LabelPublicKeyUserID); storedUserID != userID {
			s.logger.Info("public key not confirmed",
				zap.String("email", email),
				zap.String("fingerprint", pubKey.Metadata().ID()),
				zap.String("reason", "the key belongs to another user"),
			)

			return errPublicKeyNotConfirmed
		}
	}

	s.pending.remove(pubKey.Metadata().ID())

	return nil
}

// RevokePublicKey deletes public key by ID.
// Only authenticated user keys can be removed.
func (s *authServer) RevokePublicKey(ctx context.Context, request *authpb.RevokePublicKeyRequest) (*emptypb.Empty, error) {
	creds, err := auth.CheckGRPC(ctx)
	if err != nil {
		return nil, err
	}

	if !creds.HasValidSignature {
		return nil, status.Error(codes.PermissionDenied, "permission denied")
	}

	ctx = actor.MarkContextAsInternalActor(ctx)

	pubKey, err := safe.StateGetByID[*authres.PublicKey](ctx, s.state, request.PublicKeyId)
	if err != nil {
		if state.IsNotFoundError(err) {
			return nil, status.Error(codes.PermissionDenied, "permission denied")
		}

		return nil, err
	}

	if pubKey.TypedSpec().Value.Identity == nil || pubKey.TypedSpec().Value.Identity.Email != creds.Identity {
		return nil, status.Error(codes.PermissionDenied, "permission denied")
	}

	// resetting the workload proxy cookies
	if err = cookies.Set(
		ctx,
		&http.Cookie{
			Name:     workloadproxy.PublicKeyIDCookie,
			Path:     "/",
			Expires:  time.Unix(0, 0),
			HttpOnly: true,
			Secure:   true,
			Domain:   s.workloadProxyCookieDomain,
			SameSite: workloadProxyCookieSameSite,
		},
		&http.Cookie{
			Name:     workloadproxy.PublicKeyIDSignatureBase64Cookie,
			Path:     "/",
			Expires:  time.Unix(0, 0),
			HttpOnly: true,
			Secure:   true,
			Domain:   s.workloadProxyCookieDomain,
			SameSite: workloadProxyCookieSameSite,
		},
	); err != nil {
		return nil, err
	}

	if err = s.state.TeardownAndDestroy(
		ctx, pubKey.Metadata(),
		state.WithTeardownAndDestroyOwner((&omni.KeyPrunerController{}).Name()),
	); err != nil {
		return nil, err
	}

	return &emptypb.Empty{}, nil
}

// ConfirmPublicKey confirms the public key with the given ID.
// It uses the ID token in the request metadata to validate the user identity.
func (s *authServer) ConfirmPublicKey(ctx context.Context, request *authpb.ConfirmPublicKeyRequest) (*emptypb.Empty, error) {
	ctx = actor.MarkContextAsInternalActor(ctx)

	email, err := verifiedEmail(ctx)
	if err != nil {
		return nil, err
	}

	if request.GetPublicKeyId() == "" {
		return nil, status.Error(codes.InvalidArgument, "public key id is required")
	}

	if err = s.syncOIDCUser(ctx); err != nil {
		return nil, err
	}

	identity, err := safe.StateGet[*authres.Identity](ctx, s.state, authres.NewIdentity(email).Metadata())
	if err != nil {
		if state.IsNotFoundError(err) {
			return nil, status.Errorf(codes.PermissionDenied, "The identity %q is not authorized for this instance", email)
		}

		return nil, err
	}

	pubKey, isPending := s.pending.get(request.GetPublicKeyId(), time.Now())
	if !isPending {
		pubKey, err = safe.StateGet[*authres.PublicKey](ctx, s.state, authres.NewPublicKey(request.GetPublicKeyId()).Metadata())
		if err != nil {
			if state.IsNotFoundError(err) {
				s.logger.Info("public key not confirmed",
					zap.String("email", email),
					zap.String("fingerprint", request.GetPublicKeyId()),
					zap.String("reason", "the key is not there"),
				)

				return nil, errPublicKeyNotConfirmed
			}

			return nil, err
		}
	}

	userID := identity.TypedSpec().Value.UserId

	if !belongsTo(pubKey, isPending, email, userID) {
		s.logger.Info("public key not confirmed",
			zap.String("email", email),
			zap.String("fingerprint", request.GetPublicKeyId()),
			zap.String("reason", "the key belongs to another user"),
		)

		return nil, errPublicKeyNotConfirmed
	}

	if isPending {
		if err = s.storePendingKey(ctx, pubKey, email, userID); err != nil {
			return nil, err
		}
	} else {
		_, err = safe.StateUpdateWithConflicts(ctx, s.state, pubKey.Metadata(), func(pk *authres.PublicKey) error {
			pk.TypedSpec().Value.Confirmed = true //nolint:staticcheck

			return nil
		}, state.WithUpdateOwner(new(omni.KeyPrunerController{}).Name()))
		if err != nil {
			return nil, err
		}
	}

	s.logger.Info(
		"public key confirmed",
		zap.String("email", email),
		zap.String("fingerprint", pubKey.Metadata().ID()),
		zap.Time("expiration", pubKey.TypedSpec().Value.GetExpiration().AsTime()),
	)

	if err = auth.SetHasInitialUser(ctx, s.state); err != nil {
		return nil, err
	}

	md, ok := metadata.FromIncomingContext(ctx)
	if ok {
		values := md.Get(workloadproxy.PublicKeyIDSignatureBase64Cookie)
		if len(values) > 0 {
			if err = cookies.Set(
				ctx,
				&http.Cookie{
					Name:     workloadproxy.PublicKeyIDCookie,
					Value:    request.PublicKeyId,
					Path:     "/",
					Expires:  pubKey.TypedSpec().Value.Expiration.AsTime(),
					HttpOnly: true,
					Secure:   true,
					Domain:   s.workloadProxyCookieDomain,
					SameSite: workloadProxyCookieSameSite,
				},
				&http.Cookie{
					Name:     workloadproxy.PublicKeyIDSignatureBase64Cookie,
					Value:    values[0],
					Path:     "/",
					Expires:  pubKey.TypedSpec().Value.Expiration.AsTime(),
					HttpOnly: true,
					Secure:   true,
					Domain:   s.workloadProxyCookieDomain,
					SameSite: workloadProxyCookieSameSite,
				},
			); err != nil {
				return nil, err
			}
		}
	}

	return &emptypb.Empty{}, nil
}

// belongsTo reports whether the key belongs to the user. A pending key registered before the user was created belongs to the user with its email.
func belongsTo(pubKey *authres.PublicKey, isPending bool, email, userID string) bool {
	keyUserID, ok := pubKey.Metadata().Labels().Get(authres.LabelPublicKeyUserID)
	if !ok {
		return isPending && pubKey.TypedSpec().Value.GetIdentity().GetEmail() == email
	}

	return keyUserID == userID
}

// syncOIDCUser syncs the user with the claims of the OIDC ID token which authenticated the request.
func (s *authServer) syncOIDCUser(ctx context.Context) error {
	if s.oidcSyncer == nil {
		return nil
	}

	msg, ok := ctxstore.Value[auth.GRPCMessageContextKey](ctx)
	if !ok {
		return nil
	}

	token, err := msg.Message.JWT()
	if errors.Is(err, message.ErrNotFound) {
		return nil
	}

	if err != nil {
		return err
	}

	email, labels, err := s.oidcVerifier.VerifyWithLabels(ctx, token)
	if err != nil {
		return err
	}

	return s.oidcSyncer.Sync(ctx, email, labels)
}

func verifiedEmail(ctx context.Context) (string, error) {
	if email := debugEmail(ctx); email != "" {
		return email, nil
	}

	authCheckResult, err := auth.Check(ctx, auth.WithVerifiedEmail())
	if err != nil {
		return "", err
	}

	return authCheckResult.VerifiedEmail, nil
}

func (s *authServer) buildLoginURL(pgpKeyID string) string {
	loginURL := *s.loginURL

	loginURL.Path = loginPath

	query := loginURL.Query()
	query.Set(publicKeyIDQueryParam, pgpKeyID)
	query.Set(auth.FlowQueryParam, auth.CLIAuthFlow)

	loginURL.RawQuery = query.Encode()

	return loginURL.String()
}
