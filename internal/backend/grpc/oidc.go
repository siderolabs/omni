// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package grpc

import (
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"strings"

	gateway "github.com/grpc-ecosystem/grpc-gateway/v2/runtime"
	"github.com/zitadel/oidc/v3/pkg/op"
	"go.uber.org/zap"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/siderolabs/omni/client/api/omni/oidc"
	"github.com/siderolabs/omni/internal/backend/oidc/external"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/audit/auditlog"
	"github.com/siderolabs/omni/internal/pkg/auth"
)

// OIDCProvider provides a link to the OIDC implementation to authenticate the actual request.
type OIDCProvider interface {
	op.OpenIDProvider
	// GetAuthRequest returns the request by its ID.
	GetAuthRequest(requestID string) (op.AuthRequest, error)
	// AuthenticateRequest approves the request, and returns the ID for the authorize callback.
	AuthenticateRequest(requestID, identity string) (string, error)
}

// keyCodeLength is the length of the access code the user copies by hand.
//
// Whoever started the login can try to guess the code until the request expires, so it must be long enough.
const keyCodeLength = 10

// OIDCAuthenticationAuditor records the OIDC logins in the audit log.
type OIDCAuthenticationAuditor interface {
	AuditOIDCAuthentication(ctx context.Context, authentication auditlog.OIDCAuthentication) error
}

type oidcServer struct {
	oidc.UnimplementedOIDCServiceServer

	provider OIDCProvider
	auditor  OIDCAuthenticationAuditor
	logger   *zap.Logger
}

func (s *oidcServer) register(server grpc.ServiceRegistrar) {
	oidc.RegisterOIDCServiceServer(server, s)
}

func (s *oidcServer) gateway(ctx context.Context, mux *gateway.ServeMux, address string, opts []grpc.DialOption) error {
	return oidc.RegisterOIDCServiceHandlerFromEndpoint(ctx, mux, address, opts)
}

// GetAuthRequest returns the details of the request for the user to review before approving it.
func (s *oidcServer) GetAuthRequest(ctx context.Context, req *oidc.GetAuthRequestRequest) (*oidc.GetAuthRequestResponse, error) {
	if _, err := auth.CheckGRPC(ctx, auth.WithValidSignature(true)); err != nil {
		return nil, err
	}

	request, err := s.provider.GetAuthRequest(req.AuthRequestId)
	if err != nil {
		return nil, status.Errorf(codes.NotFound, "failed to get auth request: %s", err)
	}

	return &oidc.GetAuthRequestResponse{
		Cluster: requestedCluster(request),
	}, nil
}

func (s *oidcServer) Authenticate(ctx context.Context, req *oidc.AuthenticateRequest) (resp *oidc.AuthenticateResponse, err error) {
	var authentication auditlog.OIDCAuthentication

	// records the login which is approved, and the request which is refused, on every return below
	defer func() {
		if err = s.auditAuthentication(ctx, authentication, err); err != nil {
			resp = nil
		}
	}()

	authResult, err := auth.CheckGRPC(ctx, auth.WithValidSignature(true))
	if err != nil {
		return nil, err
	}

	request, err := s.provider.GetAuthRequest(req.AuthRequestId)
	if err != nil {
		return nil, status.Errorf(codes.PermissionDenied, "failed to authenticate request: %s", err)
	}

	authentication.ClusterName = requestedCluster(request)
	authentication.Flow = auditlog.OIDCFlowRedirect

	if request.GetRedirectURI() == external.KeyCodeRedirectURL {
		authentication.Flow = auditlog.OIDCFlowKeyCode
	}

	callbackID, err := s.provider.AuthenticateRequest(req.AuthRequestId, authResult.Identity)
	if err != nil {
		return nil, status.Errorf(codes.PermissionDenied, "failed to authenticate request: %s", err)
	}

	if authentication.Flow == auditlog.OIDCFlowKeyCode {
		var code string

		code, err = encodeToString(keyCodeLength)
		if err != nil {
			return nil, err
		}

		if err = s.provider.Storage().SaveAuthCode(ctx, req.AuthRequestId, code); err != nil {
			return nil, status.Errorf(codes.PermissionDenied, "failed to authenticate request: %s", err)
		}

		return &oidc.AuthenticateResponse{
			AuthCode: code,
		}, nil
	}

	issuer := s.provider.IssuerFromRequest(nil) // this is safe because we use op.StaticIssuer

	return &oidc.AuthenticateResponse{
		RedirectUrl: op.AuthCallbackURL(s.provider)(op.ContextWithIssuer(ctx, issuer), callbackID),
	}, nil
}

// requestedCluster returns the cluster the client asks for in a scope.
//
// The last one wins, the same way as in the claims of the issued token.
func requestedCluster(request op.AuthRequest) string {
	var clusterName string

	for _, scope := range request.GetScopes() {
		if cluster, ok := strings.CutPrefix(scope, external.ScopeClusterPrefix); ok {
			clusterName = cluster
		}
	}

	return clusterName
}

// auditAuthentication records the outcome of an authentication request, and returns the error to give to the caller.
//
// A login which was approved is recorded when requestErr is nil, and the request fails when the entry cannot be written.
// A request refused for the lack of permissions is recorded as denied, and the caller gets the refusal even when the entry
// cannot be written. A request which failed for another reason is not recorded.
func (s *oidcServer) auditAuthentication(ctx context.Context, authentication auditlog.OIDCAuthentication, requestErr error) error {
	authentication.Denied = status.Code(requestErr) == codes.PermissionDenied

	if s.auditor == nil || (requestErr != nil && !authentication.Denied) {
		return requestErr
	}

	if err := s.auditor.AuditOIDCAuthentication(ctx, authentication); err != nil {
		if authentication.Denied {
			s.logger.Warn("failed to audit denied OIDC authentication request", zap.String("cluster", authentication.ClusterName), zap.Error(err))

			return requestErr
		}

		return fmt.Errorf("failed to audit OIDC authentication: %w", err)
	}

	return requestErr
}

func encodeToString(maxChars int) (string, error) {
	b := make([]byte, maxChars)

	n, err := io.ReadAtLeast(rand.Reader, b, maxChars)
	if n != maxChars {
		return "", err
	}

	for i := range b {
		b[i] = table[int(b[i])%len(table)]
	}

	return string(b), nil
}

var table = [...]byte{'1', '2', '3', '4', '5', '6', '7', '8', '9', '0', 'a', 'b', 'c', 'd', 'e', 'f'}
