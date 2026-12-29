// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package authrequest_test

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/zitadel/oidc/v3/pkg/oidc"

	"github.com/siderolabs/omni/internal/backend/oidc/external"
	"github.com/siderolabs/omni/internal/backend/oidc/internal/storage/authrequest"
)

func TestStorage(t *testing.T) {
	ctx := t.Context()

	s := authrequest.NewStorage()

	// create
	req, err := s.CreateAuthRequest(ctx,
		&oidc.AuthRequest{
			ClientID: "test",
		}, "")
	require.NoError(t, err)

	assert.Equal(t, "test", req.GetClientID())
	assert.False(t, req.Done())

	// get by ID
	req2, err := s.GetAuthRequest(req.GetID())
	require.NoError(t, err)

	assert.Equal(t, req, req2)

	_, err = s.GetAuthRequest("invalid")
	assert.Error(t, err)

	// attach code, get by code
	err = s.SaveAuthCode(ctx, req.GetID(), "code")
	require.NoError(t, err)

	req3, err := s.AuthRequestByCode(ctx, "code")
	require.NoError(t, err)

	assert.Equal(t, req, req3)

	_, err = s.AuthRequestByCode(ctx, "invalid")
	assert.Error(t, err)

	// authenticate request
	callbackID, err := s.AuthenticateRequest(req.GetID(), "test@example.com")
	require.NoError(t, err)

	req, err = s.AuthRequestByID(ctx, callbackID)
	require.NoError(t, err)

	assert.True(t, req.Done())
	assert.Equal(t, "test@example.com", req.GetSubject())

	// delete
	err = s.DeleteAuthRequest(ctx, req.GetID())
	require.NoError(t, err)

	_, err = s.GetAuthRequest(req.GetID())
	assert.Error(t, err)

	_, err = s.AuthRequestByID(ctx, callbackID)
	assert.Error(t, err)

	_, err = s.AuthRequestByCode(ctx, "code")
	assert.Error(t, err)
}

// TestCallbackIsBoundToApproval checks that knowing the request ID is not enough to get the approved request.
func TestCallbackIsBoundToApproval(t *testing.T) {
	ctx := t.Context()
	s := authrequest.NewStorage()

	req, err := s.CreateAuthRequest(ctx, &oidc.AuthRequest{ClientID: "test", RedirectURI: "http://localhost:8000"}, "")
	require.NoError(t, err)

	_, err = s.AuthRequestByID(ctx, req.GetID())
	require.ErrorContains(t, err, "request not found")

	callbackID, err := s.AuthenticateRequest(req.GetID(), "victim@example.com")
	require.NoError(t, err)
	require.NotEmpty(t, callbackID)
	require.NotEqual(t, req.GetID(), callbackID)

	_, err = s.AuthRequestByID(ctx, req.GetID())
	require.ErrorContains(t, err, "request not found")

	_, err = s.AuthRequestByID(ctx, "")
	require.ErrorContains(t, err, "request not found")

	approved, err := s.AuthRequestByID(ctx, callbackID)
	require.NoError(t, err)
	assert.True(t, approved.Done())

	// the callback works once
	require.NoError(t, s.SaveAuthCode(ctx, approved.GetID(), "code"))

	_, err = s.AuthRequestByID(ctx, callbackID)
	require.ErrorContains(t, err, "request not found")

	_, err = s.AuthRequestByCode(ctx, "code")
	require.NoError(t, err)
}

// TestRequestIsApprovedOnce checks that a code issued to one user cannot become a code of another user.
func TestRequestIsApprovedOnce(t *testing.T) {
	ctx := t.Context()
	s := authrequest.NewStorage()

	req, err := s.CreateAuthRequest(ctx, &oidc.AuthRequest{ClientID: "test", RedirectURI: external.KeyCodeRedirectURL}, "")
	require.NoError(t, err)

	// the keycode flow has no callback
	callbackID, err := s.AuthenticateRequest(req.GetID(), "attacker@example.com")
	require.NoError(t, err)
	require.Empty(t, callbackID)
	require.NoError(t, s.SaveAuthCode(ctx, req.GetID(), "code"))

	for _, id := range []string{"", req.GetID()} {
		_, err = s.AuthRequestByID(ctx, id)
		require.ErrorContains(t, err, "request not found")
	}

	_, err = s.AuthenticateRequest(req.GetID(), "victim@example.com")
	require.ErrorContains(t, err, "already approved")

	byCode, err := s.AuthRequestByCode(ctx, "code")
	require.NoError(t, err)
	assert.Equal(t, "attacker@example.com", byCode.GetSubject())
}

func TestStorageExpirationAndSweep(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		s := authrequest.NewStorage()

		req, err := s.CreateAuthRequest(ctx, &oidc.AuthRequest{ClientID: "test"}, "")
		require.NoError(t, err)
		require.NoError(t, s.SaveAuthCode(ctx, req.GetID(), "code-1"))
		require.NoError(t, s.SaveAuthCode(ctx, req.GetID(), "code-2"))

		// Deleting removes every code attached to the request.
		require.NoError(t, s.DeleteAuthRequest(ctx, req.GetID()))

		for _, code := range []string{"code-1", "code-2"} {
			_, err = s.AuthRequestByCode(ctx, code)
			require.ErrorContains(t, err, "code invalid or expired")
		}

		expired, err := s.CreateAuthRequest(ctx, &oidc.AuthRequest{ClientID: "expired"}, "")
		require.NoError(t, err)
		require.NoError(t, s.SaveAuthCode(ctx, expired.GetID(), "expired-code"))

		authed, err := s.CreateAuthRequest(ctx, &oidc.AuthRequest{ClientID: "authed"}, "")
		require.NoError(t, err)

		authedCallbackID, err := s.AuthenticateRequest(authed.GetID(), "user@example.com")
		require.NoError(t, err)

		time.Sleep(10*time.Minute + time.Second)

		fresh, err := s.CreateAuthRequest(ctx, &oidc.AuthRequest{ClientID: "fresh"}, "")
		require.NoError(t, err)

		_, err = s.AuthRequestByCode(ctx, "expired-code")
		require.ErrorContains(t, err, "code invalid or expired")

		_, err = s.GetAuthRequest(expired.GetID())
		require.Error(t, err)

		_, err = s.AuthenticateRequest(expired.GetID(), "user@example.com")
		require.Error(t, err)

		_, err = s.GetAuthRequest(authed.GetID())
		require.Error(t, err)

		_, err = s.AuthRequestByID(ctx, authedCallbackID)
		require.Error(t, err)

		_, err = s.GetAuthRequest(fresh.GetID())
		require.NoError(t, err)
	})
}

func TestStorageMaxPendingAuthRequests(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		s := authrequest.NewStorage()

		var firstID string

		for i := range 10_000 {
			req, err := s.CreateAuthRequest(ctx, &oidc.AuthRequest{ClientID: "test"}, "")
			require.NoError(t, err)

			if i == 0 {
				firstID = req.GetID()
			}
		}

		_, err := s.CreateAuthRequest(ctx, &oidc.AuthRequest{ClientID: "overflow"}, "")
		require.ErrorContains(t, err, "too many pending authorization requests")

		// Existing active login requests remain intact when the ceiling is hit.
		_, err = s.GetAuthRequest(firstID)
		require.NoError(t, err)

		// Advance past TTL so expired entries are cleaned on the next create.
		time.Sleep(10*time.Minute + time.Second)

		fresh, err := s.CreateAuthRequest(ctx, &oidc.AuthRequest{ClientID: "after-expiry"}, "")
		require.NoError(t, err)
		assert.NotEmpty(t, fresh.GetID())
	})
}
