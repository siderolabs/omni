// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package user_test

import (
	"context"
	"testing"

	"github.com/cosi-project/runtime/pkg/resource/rtestutils"
	"github.com/cosi-project/runtime/pkg/safe"
	"github.com/cosi-project/runtime/pkg/state"
	"github.com/cosi-project/runtime/pkg/state/impl/inmem"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest"
	"go.uber.org/zap/zaptest/observer"

	"github.com/siderolabs/omni/client/pkg/access"
	"github.com/siderolabs/omni/client/pkg/access/role"
	"github.com/siderolabs/omni/client/pkg/omni/resources/auth"
	"github.com/siderolabs/omni/internal/pkg/auth/user"
	"github.com/siderolabs/omni/internal/pkg/authz"
	"github.com/siderolabs/omni/internal/pkg/authz/grants"
)

func assertUsers(ctx context.Context, t *testing.T, st state.State, expectedUsers []string) {
	var userIDs []string

	rtestutils.AssertResources(ctx, t, st, expectedUsers, func(identity *auth.Identity, assert *assert.Assertions) {
		userIDs = append(userIDs, identity.TypedSpec().Value.UserId)

		label, ok := identity.Metadata().Labels().Get(auth.LabelIdentityUserID)

		assert.True(ok)
		assert.Equal(identity.TypedSpec().Value.UserId, label)
	})

	assert.Len(t, userIDs, len(expectedUsers))

	rtestutils.AssertResources(ctx, t, st, userIDs, func(*auth.User, *assert.Assertions) {})
}

func TestInitialUsers(t *testing.T) {
	st := state.WrapCore(inmem.NewState())
	logger := zaptest.NewLogger(t)
	ctx := t.Context()

	const (
		john    = "john@example.com"
		richard = "richard@example.com"
		timothy = "timothy@example.com"
	)

	require.NoError(t, user.EnsureInitialResources(
		ctx, st, logger,
		[]string{
			john,
			richard,
		},
	))

	assertUsers(ctx, t, st, []string{john, richard})

	require.NoError(t, user.EnsureInitialResources(
		ctx, st, logger,
		[]string{
			richard,
			john,
		},
	))

	assertUsers(ctx, t, st, []string{john, richard})

	require.NoError(t, user.EnsureInitialResources(
		ctx, st, logger,
		[]string{
			richard,
			timothy,
		},
	))

	// new user doesn't get created, as the state is already initialized
	assertUsers(ctx, t, st, []string{john, richard})
}

// roleOf reads the role of the auth.User behind the given email.
func roleOf(ctx context.Context, t *testing.T, st state.State, email string) string {
	identity, err := safe.StateGetByID[*auth.Identity](ctx, st, email)
	require.NoError(t, err)

	usr, err := safe.StateGetByID[*auth.User](ctx, st, identity.TypedSpec().Value.UserId)
	require.NoError(t, err)

	return usr.TypedSpec().Value.Role
}

func TestElevateRecoveryAdmin(t *testing.T) {
	t.Parallel()

	const (
		locked      = "locked-out@example.com"
		untouched   = "untouched@example.com"
		absent      = "absent@example.com"
		automation  = "automation" + access.ServiceAccountNameSuffix
		roleAdmin   = string(role.Admin)
		roleReader  = string(role.Reader)
		roleNone    = string(role.None)
		roleUnknown = "Nonsense"
	)

	setup := func(t *testing.T) (context.Context, state.State, *zap.Logger) {
		t.Helper()

		st := state.WrapCore(inmem.NewState())
		ctx := t.Context()

		require.NoError(t, user.Ensure(ctx, st, locked, role.None, false))
		require.NoError(t, user.Ensure(ctx, st, untouched, role.Reader, false))

		return ctx, st, zaptest.NewLogger(t)
	}

	t.Run("raises the configured user and leaves the rest alone", func(t *testing.T) {
		t.Parallel()

		ctx, st, logger := setup(t)

		require.NoError(t, user.ElevateRecoveryAdmin(ctx, st, logger, locked))

		assert.Equal(t, roleAdmin, roleOf(ctx, t, st, locked))
		assert.Equal(t, roleReader, roleOf(ctx, t, st, untouched))
	})

	t.Run("stays quiet when the user is already Admin", func(t *testing.T) {
		t.Parallel()

		ctx, st, _ := setup(t)

		require.NoError(t, user.Update(ctx, st, locked, roleAdmin))

		identity, err := safe.StateGetByID[*auth.Identity](ctx, st, locked)
		require.NoError(t, err)

		before, err := safe.StateGetByID[*auth.User](ctx, st, identity.TypedSpec().Value.UserId)
		require.NoError(t, err)

		core, logs := observer.New(zapcore.InfoLevel)

		require.NoError(t, user.ElevateRecoveryAdmin(ctx, st, zap.New(core), locked))

		after, err := safe.StateGetByID[*auth.User](ctx, st, identity.TypedSpec().Value.UserId)
		require.NoError(t, err)

		assert.Equal(t, roleAdmin, after.TypedSpec().Value.Role)

		// an unchanged version means COSI suppressed the write, and with it the audit entry
		assert.True(t, before.Metadata().Version().Equal(after.Metadata().Version()),
			"expected no write, version went from %s to %s", before.Metadata().Version(), after.Metadata().Version())

		assert.Empty(t, logs.FilterMessageSnippet("elevated recovery admin").All(),
			"a restart that changed nothing should not announce an elevation")
	})

	t.Run("announces a real elevation", func(t *testing.T) {
		t.Parallel()

		ctx, st, _ := setup(t)

		core, logs := observer.New(zapcore.InfoLevel)

		require.NoError(t, user.ElevateRecoveryAdmin(ctx, st, zap.New(core), locked))

		entries := logs.FilterMessageSnippet("elevated recovery admin").All()
		require.Len(t, entries, 1)
		assert.Equal(t, roleNone, entries[0].ContextMap()["previous_role"])
	})

	t.Run("matches the email case-insensitively", func(t *testing.T) {
		t.Parallel()

		ctx, st, logger := setup(t)

		require.NoError(t, user.ElevateRecoveryAdmin(ctx, st, logger, "Locked-Out@Example.com"))

		assert.Equal(t, roleAdmin, roleOf(ctx, t, st, locked))
	})

	t.Run("is a no-op when no email is configured", func(t *testing.T) {
		t.Parallel()

		ctx, st, logger := setup(t)

		require.NoError(t, user.ElevateRecoveryAdmin(ctx, st, logger, ""))

		assert.Equal(t, roleNone, roleOf(ctx, t, st, locked))
	})

	t.Run("does not create a user that does not exist", func(t *testing.T) {
		t.Parallel()

		ctx, st, logger := setup(t)

		require.NoError(t, user.ElevateRecoveryAdmin(ctx, st, logger, absent))

		_, err := safe.StateGetByID[*auth.Identity](ctx, st, absent)
		assert.True(t, state.IsNotFoundError(err), "identity should not have been created, got %v", err)
	})

	t.Run("skips service accounts", func(t *testing.T) {
		t.Parallel()

		ctx, st, logger := setup(t)

		require.NoError(t, user.Ensure(ctx, st, automation, role.Reader, false))

		identity, err := safe.StateGetByID[*auth.Identity](ctx, st, automation)
		require.NoError(t, err)

		identity.Metadata().Labels().Set(auth.LabelIdentityTypeServiceAccount, "")
		require.NoError(t, st.Update(ctx, identity))

		require.NoError(t, user.ElevateRecoveryAdmin(ctx, st, logger, automation))

		assert.Equal(t, roleReader, roleOf(ctx, t, st, automation))
	})

	t.Run("overwrites an unparseable role", func(t *testing.T) {
		t.Parallel()

		ctx, st, logger := setup(t)

		identity, err := safe.StateGetByID[*auth.Identity](ctx, st, locked)
		require.NoError(t, err)

		_, err = safe.StateUpdateWithConflicts(ctx, st, auth.NewUser(identity.TypedSpec().Value.UserId).Metadata(),
			func(usr *auth.User) error {
				usr.TypedSpec().Value.Role = roleUnknown

				return nil
			})
		require.NoError(t, err)

		require.NoError(t, user.ElevateRecoveryAdmin(ctx, st, logger, locked))

		assert.Equal(t, roleAdmin, roleOf(ctx, t, st, locked))
	})
}

func TestRoleBindingOfUser(t *testing.T) {
	t.Parallel()

	const alice = "alice@example.com"

	roleFromBinding := func(t *testing.T, st state.State) string {
		role, err := grants.GetAccountRole(t.Context(), st, alice)
		require.NoError(t, err)

		return role
	}

	createReaderBinding := func(t *testing.T, st state.State) {
		require.NoError(t, grants.SetAccountRole(t.Context(), st, alice, role.Reader))
	}

	t.Run("create, update and destroy", func(t *testing.T) {
		t.Parallel()

		st := state.WrapCore(inmem.NewState())

		_, err := user.Create(t.Context(), st, "Alice@Example.com", string(role.Operator))
		require.NoError(t, err)

		binding, err := safe.StateGetByID[*auth.RoleBinding](t.Context(), st, "user:"+alice)
		require.NoError(t, err)
		require.NoError(t, authz.ValidateRoleBinding(binding.Metadata().ID(), binding.TypedSpec().Value))
		assert.Equal(t, "operator", binding.TypedSpec().Value.Role)

		require.NoError(t, user.Update(t.Context(), st, alice, string(role.Admin)))
		assert.Equal(t, "admin", roleFromBinding(t, st))

		require.NoError(t, user.Update(t.Context(), st, alice, string(role.None)))
		assert.Empty(t, roleFromBinding(t, st), "setting the role to None should remove the RoleBinding")

		require.NoError(t, user.Update(t.Context(), st, alice, string(role.Reader)))
		require.NoError(t, user.Destroy(t.Context(), st, alice))
		assert.Empty(t, roleFromBinding(t, st), "the RoleBinding is removed with the user")
	})

	t.Run("user.Create replaces an existing RoleBinding", func(t *testing.T) {
		t.Parallel()

		st := state.WrapCore(inmem.NewState())

		createReaderBinding(t, st)

		_, err := user.Create(t.Context(), st, alice, string(role.Admin))
		require.NoError(t, err)

		assert.Equal(t, "admin", roleFromBinding(t, st))
	})

	t.Run("first login keeps an existing RoleBinding", func(t *testing.T) {
		t.Parallel()

		st := state.WrapCore(inmem.NewState())

		createReaderBinding(t, st)

		require.NoError(t, user.Ensure(t.Context(), st, alice, role.Operator, false))
		assert.Equal(t, "reader", roleFromBinding(t, st))
		assert.Equal(t, string(role.Operator), roleOf(t.Context(), t, st, alice), "User.spec.role should get the role of the login")
	})

	t.Run("setting the role on every login replaces an existing RoleBinding", func(t *testing.T) {
		t.Parallel()

		st := state.WrapCore(inmem.NewState())

		createReaderBinding(t, st)

		require.NoError(t, user.Ensure(t.Context(), st, alice, role.Operator, true))
		assert.Equal(t, "operator", roleFromBinding(t, st))

		require.NoError(t, user.Ensure(t.Context(), st, alice, role.Reader, true))
		assert.Equal(t, "reader", roleFromBinding(t, st))
	})

	t.Run("first login creates a missing RoleBinding", func(t *testing.T) {
		t.Parallel()

		st := state.WrapCore(inmem.NewState())

		require.NoError(t, user.Ensure(t.Context(), st, alice, role.Operator, false))
		assert.Equal(t, "operator", roleFromBinding(t, st))

		require.NoError(t, user.Ensure(t.Context(), st, alice, role.Reader, false))
		assert.Equal(t, "operator", roleFromBinding(t, st))
	})

	t.Run("the recovery admin", func(t *testing.T) {
		t.Parallel()

		st := state.WrapCore(inmem.NewState())

		require.NoError(t, user.Ensure(t.Context(), st, alice, role.None, false))
		require.Empty(t, roleFromBinding(t, st))

		require.NoError(t, user.ElevateRecoveryAdmin(t.Context(), st, zaptest.NewLogger(t), alice))
		assert.Equal(t, "admin", roleFromBinding(t, st))
	})
}
