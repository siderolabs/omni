// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package serviceaccount_test

import (
	"testing"

	"github.com/cosi-project/runtime/pkg/state"
	"github.com/cosi-project/runtime/pkg/state/impl/inmem"
	"github.com/stretchr/testify/assert"

	"github.com/siderolabs/omni/client/pkg/access"
	"github.com/siderolabs/omni/client/pkg/access/role"
	"github.com/siderolabs/omni/internal/pkg/auth/serviceaccount"
)

// TestCreateEmptyName checks that a service account cannot be created with an empty name,
// also not as the service account of an infra provider, whose name is what follows the prefix.
func TestCreateEmptyName(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name string
		role role.Role
	}{
		{name: "", role: role.Reader},
		{name: access.InfraProviderServiceAccountPrefix, role: role.InfraProvider},
	} {
		_, err := serviceaccount.Create(t.Context(), state.WrapCore(inmem.NewState()), tt.name, string(tt.role), false, nil)

		assert.ErrorIs(t, err, serviceaccount.ErrInvalid, "name %q", tt.name)
		assert.ErrorContains(t, err, "must not be empty", "name %q", tt.name)
	}
}
