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
	req2, err := s.AuthRequestByID(ctx, req.GetID())
	require.NoError(t, err)

	assert.Equal(t, req, req2)

	_, err = s.AuthRequestByID(ctx, "invalid")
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
	err = s.AuthenticateRequest(req.GetID(), "test@example.com")
	require.NoError(t, err)

	req, err = s.AuthRequestByID(ctx, req.GetID())
	require.NoError(t, err)

	assert.True(t, req.Done())
	assert.Equal(t, "test@example.com", req.GetSubject())

	// delete
	err = s.DeleteAuthRequest(ctx, req.GetID())
	require.NoError(t, err)

	_, err = s.AuthRequestByID(ctx, req.GetID())
	assert.Error(t, err)

	_, err = s.AuthRequestByCode(ctx, "code")
	assert.Error(t, err)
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
		require.NoError(t, s.AuthenticateRequest(authed.GetID(), "user@example.com"))

		time.Sleep(10*time.Minute + time.Second)

		fresh, err := s.CreateAuthRequest(ctx, &oidc.AuthRequest{ClientID: "fresh"}, "")
		require.NoError(t, err)

		_, err = s.AuthRequestByCode(ctx, "expired-code")
		require.ErrorContains(t, err, "code invalid or expired")

		_, err = s.AuthRequestByID(ctx, expired.GetID())
		require.Error(t, err)

		require.Error(t, s.AuthenticateRequest(expired.GetID(), "user@example.com"))

		_, err = s.AuthRequestByID(ctx, authed.GetID())
		require.Error(t, err)

		_, err = s.AuthRequestByID(ctx, fresh.GetID())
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
		_, err = s.AuthRequestByID(ctx, firstID)
		require.NoError(t, err)

		// Advance past TTL so expired entries are cleaned on the next create.
		time.Sleep(10*time.Minute + time.Second)

		fresh, err := s.CreateAuthRequest(ctx, &oidc.AuthRequest{ClientID: "after-expiry"}, "")
		require.NoError(t, err)
		assert.NotEmpty(t, fresh.GetID())
	})
}
