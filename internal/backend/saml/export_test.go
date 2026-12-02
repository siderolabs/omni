// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package saml

import (
	"context"

	"github.com/siderolabs/omni/internal/pkg/auth/user"
)

// MatchIdentityLabelRule is exported for testing.
var MatchIdentityLabelRule = user.MatchIdentityLabelRule

// EnsureUser exposes the user sync to the external test package.
func (sp *SessionProvider) EnsureUser(ctx context.Context, email string, samlLabels map[string]string) error {
	return sp.syncer.Sync(ctx, email, samlLabels)
}

// Metadata is exported for testing.
var Metadata = metadata
