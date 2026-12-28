// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package oidc_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path"
	"strings"
	"testing"
	"time"

	"github.com/cosi-project/runtime/pkg/state"
	"github.com/cosi-project/runtime/pkg/state/impl/inmem"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/zitadel/oidc/v3/pkg/op"
	"go.uber.org/zap/zaptest"
	"golang.org/x/oauth2"

	"github.com/siderolabs/omni/internal/backend/oidc"
	"github.com/siderolabs/omni/internal/backend/oidc/external"
)

const (
	testIssuer      = "https://omni.example.com/oidc"
	testRedirectURI = "http://localhost:8000"
	testVictim      = "victim@example.com"
)

// TestLoginIsBoundToApprovingUser checks that whoever started the login does not get the authorization code
// after another user approves it, while the browser of that user does.
func TestLoginIsBoundToApprovingUser(t *testing.T) {
	t.Parallel()

	provider, _ := newTestProvider(t)
	verifier := oauth2.GenerateVerifier()
	requestID := startLogin(t, provider, testRedirectURI, verifier)

	require.Empty(t, callback(t, provider, requestID), "the request is not approved yet")

	callbackID, err := provider.AuthenticateRequest(requestID, testVictim)
	require.NoError(t, err)

	require.Empty(t, callback(t, provider, requestID), "the request ID must not give the code")

	code := callback(t, provider, callbackID)
	require.NotEmpty(t, code)

	require.Empty(t, callback(t, provider, requestID), "the request ID must not give the code")
	require.Empty(t, callback(t, provider, callbackID), "the callback must work once")

	status, subject := exchange(t, provider, testRedirectURI, code, verifier)
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, testVictim, subject)
}

// TestKeyCodeLoginHasNoCallback checks that the callback does not give a code in the flow where the user copies the code by hand.
func TestKeyCodeLoginHasNoCallback(t *testing.T) {
	t.Parallel()

	provider, storage := newTestProvider(t)
	verifier := oauth2.GenerateVerifier()
	requestID := startLogin(t, provider, external.KeyCodeRedirectURL, verifier)

	callbackID, err := provider.AuthenticateRequest(requestID, testVictim)
	require.NoError(t, err)
	require.Empty(t, callbackID)
	require.NoError(t, storage.SaveAuthCode(t.Context(), requestID, "displayed-code"))

	require.Empty(t, callback(t, provider, requestID))
	require.Empty(t, callback(t, provider, ""))

	status, subject := exchange(t, provider, external.KeyCodeRedirectURL, "displayed-code", verifier)
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, testVictim, subject)
}

// TestLoginIsApprovedOnce checks that a user cannot approve their own login, and then use the code after another user approves it too.
func TestLoginIsApprovedOnce(t *testing.T) {
	t.Parallel()

	provider, _ := newTestProvider(t)
	verifier := oauth2.GenerateVerifier()
	requestID := startLogin(t, provider, testRedirectURI, verifier)

	callbackID, err := provider.AuthenticateRequest(requestID, "attacker@example.com")
	require.NoError(t, err)

	code := callback(t, provider, callbackID)
	require.NotEmpty(t, code)

	_, err = provider.AuthenticateRequest(requestID, testVictim)
	require.ErrorContains(t, err, "already approved")

	status, subject := exchange(t, provider, testRedirectURI, code, verifier)
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, "attacker@example.com", subject)
}

func newTestProvider(t *testing.T) (*oidc.Provider, oidc.Storage) {
	t.Helper()

	storage := oidc.NewStorage(state.WrapCore(inmem.NewState()), zaptest.NewLogger(t))

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})

	go func() {
		defer close(done)

		assert.NoError(t, storage.Run(ctx))
	}()

	t.Cleanup(func() {
		cancel()
		<-done
	})

	require.EventuallyWithT(t, func(c *assert.CollectT) {
		_, err := storage.SigningKey(ctx)
		assert.NoError(c, err)
	}, 10*time.Second, 10*time.Millisecond)

	provider, err := oidc.NewProvider(storage, testIssuer)
	require.NoError(t, err)

	return provider, storage
}

// startLogin starts the login without any credentials, and returns the request ID.
func startLogin(t *testing.T, provider *oidc.Provider, redirectURI, verifier string) string {
	t.Helper()

	query := url.Values{
		"client_id":             {external.DefaultClientID},
		"response_type":         {"code"},
		"redirect_uri":          {redirectURI},
		"scope":                 {"openid"},
		"state":                 {"state"},
		"code_challenge":        {oauth2.S256ChallengeFromVerifier(verifier)},
		"code_challenge_method": {"S256"},
	}

	rec := serve(t, provider, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/authorize?"+query.Encode(), nil))
	require.Equal(t, http.StatusFound, rec.Code, rec.Body.String())

	location := rec.Header().Get("Location")
	require.Contains(t, location, "/omni/oidc-login/")

	return path.Base(location)
}

// callback calls the authorize callback, and returns the authorization code if there is one in the response.
func callback(t *testing.T, provider *oidc.Provider, id string) string {
	t.Helper()

	callbackURL, err := url.Parse(op.AuthCallbackURL(provider)(op.ContextWithIssuer(t.Context(), testIssuer), id))
	require.NoError(t, err)

	target := strings.TrimPrefix(callbackURL.RequestURI(), "/oidc")
	rec := serve(t, provider, httptest.NewRequestWithContext(t.Context(), http.MethodGet, target, nil))

	location, err := url.Parse(rec.Header().Get("Location"))
	require.NoError(t, err)

	return location.Query().Get("code")
}

// exchange exchanges the code for a token, and returns the response status and the subject of the ID token.
func exchange(t *testing.T, provider *oidc.Provider, redirectURI, code, verifier string) (int, string) {
	t.Helper()

	form := url.Values{
		"grant_type":    {"authorization_code"},
		"client_id":     {external.DefaultClientID},
		"redirect_uri":  {redirectURI},
		"code":          {code},
		"code_verifier": {verifier},
	}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/oauth/token", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	rec := serve(t, provider, req)
	if rec.Code != http.StatusOK {
		return rec.Code, ""
	}

	var response struct {
		IDToken string `json:"id_token"`
	}

	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &response))

	parts := strings.Split(response.IDToken, ".")
	require.Len(t, parts, 3)

	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	require.NoError(t, err)

	var claims struct {
		Subject string `json:"sub"`
	}

	require.NoError(t, json.Unmarshal(payload, &claims))

	return rec.Code, claims.Subject
}

func serve(t *testing.T, provider *oidc.Provider, req *http.Request) *httptest.ResponseRecorder {
	t.Helper()

	rec := httptest.NewRecorder()
	provider.ServeHTTP(rec, req)

	return rec
}
