// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package grants

import (
	"context"

	"github.com/cosi-project/runtime/pkg/resource"
	"github.com/cosi-project/runtime/pkg/safe"
	"github.com/cosi-project/runtime/pkg/state"

	"github.com/siderolabs/omni/client/api/omni/specs"
	"github.com/siderolabs/omni/client/pkg/access"
	authres "github.com/siderolabs/omni/client/pkg/omni/resources/auth"
	"github.com/siderolabs/omni/internal/pkg/auth/actor"
	"github.com/siderolabs/omni/internal/pkg/authz"
)

// newAccountRoleBinding builds a global RoleBinding with the account as the only subject and the role unset.
// The ID is user:<email> for a user and serviceaccount:<name> for a service account.
// Infra providers have no account RoleBinding, so the function returns nil.
//
// The subject matches the account name literally, even if the name contains a wildcard such as "*".
func newAccountRoleBinding(identity string) *authres.RoleBinding {
	var (
		id      resource.ID
		subject *specs.RoleBindingSpec_Subject
	)

	if sa, isServiceAccount := access.ParseServiceAccountFromFullID(identity); isServiceAccount {
		if sa.IsInfraProvider {
			return nil
		}

		id, subject = authz.ServiceAccountRoleBindingIDPrefix+sa.BaseName, &specs.RoleBindingSpec_Subject{ServiceAccount: authz.ExactPattern(sa.BaseName)}
	} else {
		id, subject = authz.UserRoleBindingIDPrefix+identity, &specs.RoleBindingSpec_Subject{User: authz.ExactPattern(identity)}
	}

	binding := authres.NewRoleBinding(id)
	binding.TypedSpec().Value = &specs.RoleBindingSpec{
		Subjects: []*specs.RoleBindingSpec_Subject{subject},
		Scope:    &specs.RoleBindingSpec_Scope{Global: true},
	}

	return binding
}

// GetAccountRole returns the role name from the account RoleBinding, or an empty string if the RoleBinding does not exist.
func GetAccountRole(ctx context.Context, st state.State, identity string) (string, error) {
	binding := newAccountRoleBinding(identity)
	if binding == nil {
		return "", nil
	}

	stored, err := safe.StateGetByID[*authres.RoleBinding](actor.MarkContextAsInternalActor(ctx), st, binding.Metadata().ID())
	if err != nil {
		if state.IsNotFoundError(err) {
			return "", nil
		}

		return "", err
	}

	return stored.TypedSpec().Value.GetRole(), nil
}

// SetAccountRole replaces the spec of the account RoleBinding or creates the RoleBinding if missing.
// The RoleBinding grants the built-in role for the given preset across the instance.
// A preset without a matching role removes the RoleBinding. Infra providers are skipped.
func SetAccountRole(ctx context.Context, st state.State, identity string, preset authz.Preset) error {
	binding := newAccountRoleBinding(identity)
	if binding == nil {
		return nil
	}

	// Write the RoleBinding as Omni when creating, updating or deleting an account.
	ctx = actor.MarkContextAsInternalActor(ctx)

	builtIn := authz.PresetRole(preset)
	if builtIn == nil {
		err := st.TeardownAndDestroy(ctx, binding.Metadata())
		if state.IsNotFoundError(err) {
			return nil
		}

		return err
	}

	binding.TypedSpec().Value.Role = builtIn.Name

	return safe.StateModify(ctx, st, authres.NewRoleBinding(binding.Metadata().ID()), func(res *authres.RoleBinding) error {
		res.TypedSpec().Value = binding.TypedSpec().Value

		return nil
	})
}
