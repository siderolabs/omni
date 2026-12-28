// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package grpc_test

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/zitadel/oidc/v3/pkg/op"
	"go.uber.org/zap/zaptest"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/siderolabs/omni/client/api/omni/oidc"
	"github.com/siderolabs/omni/client/pkg/access/role"
	grpcomni "github.com/siderolabs/omni/internal/backend/grpc"
	"github.com/siderolabs/omni/internal/backend/oidc/external"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/audit/auditlog"
)

const (
	oidcTestIdentity = "user@example.com"
	oidcTestRequest  = "request-1"
	oidcTestCallback = "callback-1"
)

// TestOIDCAuthenticationIsAudited checks that an approved OIDC login and a refused one are recorded, that a login is not
// approved when the audit entry cannot be written, and that the caller gets the refusal even when it cannot.
func TestOIDCAuthenticationIsAudited(t *testing.T) {
	auditErr := errors.New("audit write failure")

	for _, test := range []struct {
		auditErr     error
		name         string
		requestID    string
		redirectURI  string
		expected     auditlog.OIDCAuthentication
		expectedCode codes.Code
	}{
		{
			name:        "redirect",
			requestID:   oidcTestRequest,
			redirectURI: "http://localhost:8000",
			expected: auditlog.OIDCAuthentication{
				ClusterName: "cluster-1",
				Flow:        auditlog.OIDCFlowRedirect,
			},
		},
		{
			name:        "key code",
			requestID:   oidcTestRequest,
			redirectURI: external.KeyCodeRedirectURL,
			expected: auditlog.OIDCAuthentication{
				ClusterName: "cluster-1",
				Flow:        auditlog.OIDCFlowKeyCode,
			},
		},
		{
			name:         "audit write failure",
			requestID:    oidcTestRequest,
			redirectURI:  external.KeyCodeRedirectURL,
			auditErr:     auditErr,
			expectedCode: codes.Unknown,
			expected: auditlog.OIDCAuthentication{
				ClusterName: "cluster-1",
				Flow:        auditlog.OIDCFlowKeyCode,
			},
		},
		{
			name:         "unknown request",
			requestID:    "missing",
			expectedCode: codes.PermissionDenied,
			expected:     auditlog.OIDCAuthentication{Denied: true},
		},
		{
			name:         "unknown request, audit write failure",
			requestID:    "missing",
			auditErr:     auditErr,
			expectedCode: codes.PermissionDenied,
			expected:     auditlog.OIDCAuthentication{Denied: true},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			provider := &oidcTestProvider{
				request: &oidcTestAuthRequest{
					redirectURI: test.redirectURI,
					scopes:      []string{"openid", external.ScopeClusterPrefix + "cluster-1"},
				},
			}
			auditor := &oidcTestAuditor{err: test.auditErr}

			server := grpcomni.NewOIDCServer(provider, auditor, zaptest.NewLogger(t))

			resp, err := server.Authenticate(managementPowerTestContext(t.Context(), oidcTestIdentity, role.Reader), &oidc.AuthenticateRequest{AuthRequestId: test.requestID})

			require.Equal(t, test.expectedCode, status.Code(err), "unexpected error: %v", err)

			if err != nil {
				require.Nil(t, resp)
			}

			switch {
			case err != nil:
			case test.expected.Flow == auditlog.OIDCFlowKeyCode:
				require.Regexp(t, "^[0-9a-f]{10}$", resp.GetAuthCode())
				require.Empty(t, resp.GetRedirectUrl())
			default:
				require.Contains(t, resp.GetRedirectUrl(), oidcTestCallback)
				require.NotContains(t, resp.GetRedirectUrl(), oidcTestRequest)
			}

			if test.auditErr != nil && test.expectedCode != codes.PermissionDenied {
				require.ErrorIs(t, err, test.auditErr)
			}

			require.Equal(t, []auditlog.OIDCAuthentication{test.expected}, auditor.authentications)
		})
	}
}

// TestUnauthenticatedOIDCAuthenticationIsNotAudited checks that a request refused for a reason other than permissions
// leaves no entry.
func TestUnauthenticatedOIDCAuthenticationIsNotAudited(t *testing.T) {
	auditor := &oidcTestAuditor{}

	server := grpcomni.NewOIDCServer(&oidcTestProvider{request: &oidcTestAuthRequest{}}, auditor, zaptest.NewLogger(t))

	// the context has no identity in it
	_, err := server.Authenticate(t.Context(), &oidc.AuthenticateRequest{AuthRequestId: oidcTestRequest})
	require.Equal(t, codes.Unauthenticated, status.Code(err), "unexpected error: %v", err)

	require.Empty(t, auditor.authentications)
}

// TestGetOIDCAuthRequest checks that the user gets the cluster the token is going to be issued for.
func TestGetOIDCAuthRequest(t *testing.T) {
	server := grpcomni.NewOIDCServer(&oidcTestProvider{
		request: &oidcTestAuthRequest{
			// the last cluster scope ends up in the token
			scopes: []string{external.ScopeClusterPrefix + "decoy", "openid", external.ScopeClusterPrefix + "cluster-1"},
		},
	}, &oidcTestAuditor{}, zaptest.NewLogger(t))

	ctx := managementPowerTestContext(t.Context(), oidcTestIdentity, role.None)

	resp, err := server.GetAuthRequest(ctx, &oidc.GetAuthRequestRequest{AuthRequestId: oidcTestRequest})
	require.NoError(t, err)
	require.Equal(t, "cluster-1", resp.GetCluster())

	_, err = server.GetAuthRequest(ctx, &oidc.GetAuthRequestRequest{AuthRequestId: "missing"})
	require.Equal(t, codes.NotFound, status.Code(err), "unexpected error: %v", err)

	_, err = server.GetAuthRequest(t.Context(), &oidc.GetAuthRequestRequest{AuthRequestId: oidcTestRequest})
	require.Equal(t, codes.Unauthenticated, status.Code(err), "unexpected error: %v", err)
}

type oidcTestAuditor struct {
	err             error
	authentications []auditlog.OIDCAuthentication
}

func (a *oidcTestAuditor) AuditOIDCAuthentication(_ context.Context, authentication auditlog.OIDCAuthentication) error {
	a.authentications = append(a.authentications, authentication)

	return a.err
}

// oidcTestProvider is an OIDC provider with a single authentication request in it.
type oidcTestProvider struct {
	op.OpenIDProvider

	request *oidcTestAuthRequest
}

func (p *oidcTestProvider) GetAuthRequest(requestID string) (op.AuthRequest, error) {
	if requestID != oidcTestRequest {
		return nil, errors.New("request not found")
	}

	return p.request, nil
}

func (p *oidcTestProvider) AuthenticateRequest(requestID, _ string) (string, error) {
	if requestID != oidcTestRequest {
		return "", errors.New("request not found")
	}

	if p.request.redirectURI == external.KeyCodeRedirectURL {
		return "", nil
	}

	return oidcTestCallback, nil
}

func (p *oidcTestProvider) Storage() op.Storage {
	return oidcTestStorage{}
}

func (p *oidcTestProvider) IssuerFromRequest(*http.Request) string {
	return "https://omni.example.org"
}

func (p *oidcTestProvider) AuthorizationEndpoint() *op.Endpoint {
	return op.NewEndpoint("authorize")
}

type oidcTestStorage struct {
	op.Storage
}

func (s oidcTestStorage) SaveAuthCode(context.Context, string, string) error {
	return nil
}

type oidcTestAuthRequest struct {
	op.AuthRequest

	redirectURI string
	scopes      []string
}

func (r *oidcTestAuthRequest) GetRedirectURI() string {
	return r.redirectURI
}

func (r *oidcTestAuthRequest) GetScopes() []string {
	return r.scopes
}
