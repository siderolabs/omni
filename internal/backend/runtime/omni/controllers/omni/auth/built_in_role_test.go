// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package auth_test

import (
	"context"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/cosi-project/runtime/pkg/resource/rtestutils"
	"github.com/cosi-project/runtime/pkg/safe"
	"github.com/cosi-project/runtime/pkg/state"
	"github.com/siderolabs/gen/xslices"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	"github.com/siderolabs/omni/client/api/omni/specs"
	authres "github.com/siderolabs/omni/client/pkg/omni/resources/auth"
	authctrl "github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/omni/auth"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/testutils"
	"github.com/siderolabs/omni/internal/pkg/authz"
)

// TestBuiltInRoles checks that the controller writes the built-in roles,
// and that a user can create a custom role but cannot change or delete a built-in role.
func TestBuiltInRoles(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	t.Cleanup(cancel)

	testutils.WithRuntime(
		ctx, t, testutils.TestOptions{},
		func(_ context.Context, tc testutils.TestContext) {
			require.NoError(t, tc.Runtime.RegisterController(authctrl.NewBuiltInRoleController()))
		},
		func(ctx context.Context, tc testutils.TestContext) {
			builtIn := xslices.ToMap(authz.Roles(), func(r *authz.Role) (string, *authz.Role) { return r.Name, r })

			rtestutils.AssertResources(ctx, t, tc.State, slices.Collect(maps.Keys(builtIn)), func(res *authres.Role, assertion *assert.Assertions) {
				assertion.Equal("BuiltInRoleController", res.Metadata().Owner())
				assertion.True(proto.Equal(builtIn[res.Metadata().ID()].Spec(), res.TypedSpec().Value))
			})

			custom := authres.NewRole("custom:cluster-reader")
			custom.TypedSpec().Value.Rules = []*specs.RoleSpec_Rule{{ResourceGroups: []string{"clusters"}, Verbs: []string{"read"}}}

			require.NoError(t, tc.State.Create(ctx, custom))

			_, err := safe.StateUpdateWithConflicts(ctx, tc.State, authres.NewRole("admin").Metadata(), func(res *authres.Role) error {
				res.TypedSpec().Value.Description = "changed"

				return nil
			})
			require.True(t, state.IsOwnerConflictError(err), "expected an owner conflict when updating a built-in role, got %v", err)

			require.True(t, state.IsOwnerConflictError(tc.State.Destroy(ctx, authres.NewRole("admin").Metadata())))
		},
	)
}

// TestBuiltInRolesAfterUpgrade checks that after an upgrade of Omni the controller updates a built-in role whose rules changed,
// removes a role which is not built-in anymore, and keeps custom roles.
func TestBuiltInRolesAfterUpgrade(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	t.Cleanup(cancel)

	readClusters := []*specs.RoleSpec_Rule{{ResourceGroups: []string{"clusters"}, Verbs: []string{"read"}}}

	testutils.WithRuntime(
		ctx, t, testutils.TestOptions{},
		func(ctx context.Context, tc testutils.TestContext) {
			oldReader := authres.NewRole("reader")
			oldReader.TypedSpec().Value.Rules = readClusters

			require.NoError(t, tc.State.Create(ctx, oldReader, state.WithCreateOwner("BuiltInRoleController")))

			obsoleteRole := authres.NewRole("removed-built-in-role")
			obsoleteRole.TypedSpec().Value.Rules = readClusters

			require.NoError(t, tc.State.Create(ctx, obsoleteRole, state.WithCreateOwner("BuiltInRoleController")))

			custom := authres.NewRole("custom:cluster-reader")
			custom.TypedSpec().Value.Rules = readClusters

			require.NoError(t, tc.State.Create(ctx, custom))

			require.NoError(t, tc.Runtime.RegisterController(authctrl.NewBuiltInRoleController()))
		},
		func(ctx context.Context, tc testutils.TestContext) {
			rtestutils.AssertResources(ctx, t, tc.State, []string{"reader"}, func(res *authres.Role, assertion *assert.Assertions) {
				assertion.True(proto.Equal(authz.Reader.Spec(), res.TypedSpec().Value))
			})

			rtestutils.AssertNoResource[*authres.Role](ctx, t, tc.State, "removed-built-in-role")

			rtestutils.AssertResources(ctx, t, tc.State, []string{"custom:cluster-reader"}, func(res *authres.Role, assertion *assert.Assertions) {
				assertion.Empty(res.Metadata().Owner())
			})
		},
	)
}
