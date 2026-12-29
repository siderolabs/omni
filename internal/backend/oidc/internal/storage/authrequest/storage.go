// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package authrequest

import (
	"context"
	"crypto/rand"
	"errors"
	"maps"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/zitadel/oidc/v3/pkg/oidc"
	"github.com/zitadel/oidc/v3/pkg/op"

	"github.com/siderolabs/omni/internal/backend/oidc/external"
	"github.com/siderolabs/omni/internal/backend/oidc/internal/models"
)

const (
	authRequestTTL  = 10 * time.Minute
	maxAuthRequests = 10_000
)

var errRequestNotFound = errors.New("request not found")

// Storage implements authentication request storage.
//
// The request ID is known to whoever started the login, which is not necessarily the user who approves it.
// So the authorize callback, which hands out the authorization code, is reachable only by the callback ID: a secret
// which is generated on the approval and returned only to the approving user.
type Storage struct {
	authRequests map[string]*models.AuthRequest
	// callbacks maps callback IDs to request IDs.
	callbacks map[string]string
	// codes maps authorization codes to request IDs.
	codes map[string]string
	lock  sync.Mutex
}

// NewStorage creates a new auth request storage.
func NewStorage() *Storage {
	return &Storage{
		authRequests: map[string]*models.AuthRequest{},
		callbacks:    map[string]string{},
		codes:        map[string]string{},
	}
}

// CreateAuthRequest implements the op.Storage interface
// it will be called after parsing and validation of the authentication request.
func (s *Storage) CreateAuthRequest(_ context.Context, authReq *oidc.AuthRequest, userID string) (op.AuthRequest, error) {
	s.lock.Lock()
	defer s.lock.Unlock()

	now := time.Now()

	maps.DeleteFunc(s.authRequests, func(_ string, req *models.AuthRequest) bool {
		return now.Sub(req.CreationDate) > authRequestTTL
	})

	orphaned := func(_ string, reqID string) bool {
		_, ok := s.authRequests[reqID]

		return !ok
	}

	maps.DeleteFunc(s.callbacks, orphaned)
	maps.DeleteFunc(s.codes, orphaned)

	if len(s.authRequests) >= maxAuthRequests {
		return nil, errors.New("too many pending authorization requests")
	}

	request := models.AuthRequestToInternal(authReq, userID)
	request.ID = uuid.NewString()

	s.authRequests[request.ID] = request

	return request, nil
}

// AuthRequestByID implements the op.Storage interface
// it will be called after the Login UI redirects back to the OIDC endpoint.
//
// The ID is the callback ID returned by AuthenticateRequest. The request ID is not accepted here on purpose, see Storage.
func (s *Storage) AuthRequestByID(_ context.Context, callbackID string) (op.AuthRequest, error) {
	s.lock.Lock()
	defer s.lock.Unlock()

	requestID, ok := s.callbacks[callbackID]
	if !ok {
		return nil, errRequestNotFound
	}

	return s.getRequest(requestID)
}

// GetAuthRequest returns the request by the request ID.
func (s *Storage) GetAuthRequest(requestID string) (op.AuthRequest, error) {
	s.lock.Lock()
	defer s.lock.Unlock()

	return s.getRequest(requestID)
}

// getRequest returns the request which has not expired, the lock must be held.
func (s *Storage) getRequest(requestID string) (*models.AuthRequest, error) {
	request, ok := s.authRequests[requestID]
	if !ok || time.Since(request.CreationDate) > authRequestTTL {
		return nil, errRequestNotFound
	}

	return request, nil
}

// AuthRequestByCode implements the op.Storage interface
// it will be called after parsing and validation of the token request (in an authorization code flow).
func (s *Storage) AuthRequestByCode(_ context.Context, code string) (op.AuthRequest, error) {
	s.lock.Lock()
	defer s.lock.Unlock()

	requestID, ok := s.codes[code]
	if !ok {
		return nil, errors.New("code invalid or expired")
	}

	return s.getRequest(requestID)
}

// SaveAuthCode implements the op.Storage interface
// it will be called after the authentication has been successful and before redirecting the user agent to the redirect_uri
// (in an authorization code flow).
func (s *Storage) SaveAuthCode(_ context.Context, id string, code string) error {
	s.lock.Lock()
	defer s.lock.Unlock()

	s.codes[code] = id

	// the callback is used up
	maps.DeleteFunc(s.callbacks, func(_ string, requestID string) bool {
		return requestID == id
	})

	return nil
}

// DeleteAuthRequest implements the op.Storage interface.
//
// It will be called after creating the token response (id and access tokens) for a valid
//   - authentication request (in an implicit flow)
//   - token request (in an authorization code flow).
func (s *Storage) DeleteAuthRequest(_ context.Context, id string) error {
	s.lock.Lock()
	defer s.lock.Unlock()

	delete(s.authRequests, id)

	belongsToRequest := func(_ string, requestID string) bool {
		return requestID == id
	}

	maps.DeleteFunc(s.callbacks, belongsToRequest)
	maps.DeleteFunc(s.codes, belongsToRequest)

	return nil
}

// AuthenticateRequest implements the `authenticate` interface of the login.
//
// It returns the callback ID to finish the login with. The callback ID must be given only to the user who approved the request.
// It is empty for the keycode flow, which does not use the callback: the user copies the code by hand.
//
// A request can be approved only once: otherwise, a code issued for the first identity could be exchanged
// for a token of the second one.
func (s *Storage) AuthenticateRequest(requestID, identity string) (string, error) {
	s.lock.Lock()
	defer s.lock.Unlock()

	request, err := s.getRequest(requestID)
	if err != nil {
		return "", err
	}

	if request.Done() {
		return "", errors.New("request is already approved")
	}

	request.UserID = identity
	request.MarkAsAuthenticated(time.Now())

	if request.CallbackURI == external.KeyCodeRedirectURL {
		return "", nil
	}

	callbackID := rand.Text()
	s.callbacks[callbackID] = requestID

	return callbackID, nil
}
