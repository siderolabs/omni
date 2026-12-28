// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package serviceaccount_test

import (
	"testing"
	"time"

	"github.com/cosi-project/runtime/pkg/safe"
	"github.com/cosi-project/runtime/pkg/state"
	"github.com/cosi-project/runtime/pkg/state/impl/inmem"
	"github.com/siderolabs/go-api-signature/pkg/pgp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/siderolabs/omni/client/pkg/access"
	"github.com/siderolabs/omni/client/pkg/access/role"
	authres "github.com/siderolabs/omni/client/pkg/omni/resources/auth"
	"github.com/siderolabs/omni/internal/pkg/auth/serviceaccount"
	"github.com/siderolabs/omni/internal/pkg/authz"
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
		_, err := serviceaccount.Create(t.Context(), state.WrapCore(inmem.NewState()), tt.name, string(tt.role), nil)

		assert.ErrorIs(t, err, serviceaccount.ErrInvalid, "name %q", tt.name)
		assert.ErrorContains(t, err, "must not be empty", "name %q", tt.name)
	}
}

func TestRoleBindingOfServiceAccount(t *testing.T) {
	t.Parallel()

	st := state.WrapCore(inmem.NewState())

	create := func(name string, r role.Role) {
		sa := access.ParseServiceAccountFromName(name)

		key, err := pgp.GenerateKey(sa.BaseName, "", sa.FullID(), time.Hour)
		require.NoError(t, err)

		armored, err := key.ArmorPublic()
		require.NoError(t, err)

		_, err = serviceaccount.Create(t.Context(), st, name, string(r), []byte(armored))
		require.NoError(t, err)
	}

	create("ci", role.Operator)
	create(access.InfraProviderServiceAccountPrefix+"aws", role.InfraProvider)

	bindings, err := safe.StateListAll[*authres.RoleBinding](t.Context(), st)
	require.NoError(t, err)
	require.Equal(t, 1, bindings.Len(), "only ci should have a RoleBinding")

	binding := bindings.Get(0)

	assert.Equal(t, "serviceaccount:ci", binding.Metadata().ID())
	assert.Equal(t, "operator", binding.TypedSpec().Value.Role)
	require.NoError(t, authz.ValidateRoleBinding(binding.Metadata().ID(), binding.TypedSpec().Value))

	require.NoError(t, serviceaccount.Destroy(t.Context(), st, "ci"))

	bindings, err = safe.StateListAll[*authres.RoleBinding](t.Context(), st)
	require.NoError(t, err)
	assert.Zero(t, bindings.Len(), "the RoleBinding is removed with the service account")
}
