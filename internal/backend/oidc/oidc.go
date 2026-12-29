// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

// Package oidc implements OIDC server.
package oidc

import (
	"context"
	"crypto/rand"
	"fmt"

	"github.com/cosi-project/runtime/pkg/state"
	"github.com/sirupsen/logrus"
	//nolint:staticcheck
	oidc_logging "github.com/zitadel/logging"
	"github.com/zitadel/oidc/v3/pkg/op"
	"go.uber.org/zap"

	"github.com/siderolabs/omni/client/pkg/constants"
	"github.com/siderolabs/omni/internal/backend/oidc/internal/storage"
)

func init() {
	oidc_logging.SetFormatter(&logrus.JSONFormatter{})
}

// NewStorage creates OIDC internal storage.
func NewStorage(st state.State, logger *zap.Logger) Storage {
	return storage.NewStorage(st, logger)
}

// Provider combines OIDC provider and storage.
type Provider struct {
	op.OpenIDProvider

	storage Storage
}

// NewProvider creates new OIDC provider.
func NewProvider(store Storage, issuerEndpoint string) (*Provider, error) {
	// generate fresh crypto key time, as all auth requests are ephemeral in the storage
	var cryptoKey [32]byte

	_, err := rand.Read(cryptoKey[:])
	if err != nil {
		return nil, fmt.Errorf("failed to generate crypto key: %w", err)
	}

	cfg := &op.Config{
		CryptoKey:                cryptoKey,
		DefaultLogoutRedirectURI: "/",
		CodeMethodS256:           true,
		AuthMethodPost:           true,
		AuthMethodPrivateKeyJWT:  true,
		GrantTypeRefreshToken:    false,
		RequestObjectSupported:   true,
	}

	var opts []op.Option

	if constants.IsDebugBuild {
		// allow HTTP in OIDC issuer endpoint
		opts = append(opts, op.WithAllowInsecure())
	}

	h, err := op.NewProvider(cfg, store, op.StaticIssuer(issuerEndpoint), opts...)
	if err != nil {
		return nil, err
	}

	return &Provider{
		OpenIDProvider: h,
		storage:        store,
	}, nil
}

// GetAuthRequest returns the OIDC request by its ID.
func (p *Provider) GetAuthRequest(requestID string) (op.AuthRequest, error) {
	return p.storage.GetAuthRequest(requestID)
}

// AuthenticateRequest authenticates OIDC request.
//
// It returns the ID for the authorize callback, which must be given only to the user who approved the request.
func (p *Provider) AuthenticateRequest(requestID, identity string) (string, error) {
	return p.storage.AuthenticateRequest(requestID, identity)
}

// Storage is the OIDC storage interface. It's here because storage.Storage is in internal package.
type Storage interface {
	op.Storage
	GetAuthRequest(requestID string) (op.AuthRequest, error)
	AuthenticateRequest(requestID, identity string) (string, error)
	GetPublicKeyByID(ctx context.Context, keyID string) (any, error)
	Run(context.Context) error
}
