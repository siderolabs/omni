// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package grants

import (
	"context"
	"fmt"
	"slices"

	"github.com/cosi-project/runtime/pkg/resource"
	"github.com/cosi-project/runtime/pkg/safe"
	"github.com/cosi-project/runtime/pkg/state"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	authres "github.com/siderolabs/omni/client/pkg/omni/resources/auth"
	"github.com/siderolabs/omni/internal/pkg/auth/actor"
	"github.com/siderolabs/omni/internal/pkg/authz"
)

// roleLookup returns the authz.Role with the given name, or nil when there is no such role.
type roleLookup = func(name string) (*authz.Role, error)

// CheckRoleBindingWrite checks an update or a destroy of a RoleBinding by the caller in the context,
// to make sure that the caller is not locking itself out by that action, i.e., the caller can still manage access control after the write.
//
// The passed argument `updated` must be the desired (updated) version of the RoleBinding. It must be nil when the RoleBinding is destroyed.
func CheckRoleBindingWrite(ctx context.Context, st state.State, id resource.ID, updated *authres.RoleBinding) error {
	return checkCallerKeepsAccessControl(ctx, st, func(bindings []*authres.RoleBinding, lookupRole roleLookup) ([]*authres.RoleBinding, roleLookup) {
		// Delete the RoleBinding with the given ID from a copy of the list. For an update, add the updated RoleBinding back.
		bindings = slices.DeleteFunc(slices.Clone(bindings), func(binding *authres.RoleBinding) bool { return binding.Metadata().ID() == id })

		if updated != nil {
			bindings = append(bindings, updated)
		}

		return bindings, lookupRole
	})
}

// CheckRoleWrite checks an update or a destroy of a custom Role by the caller in the context,
// to make sure that the caller is not locking itself out by that action, i.e., the caller can still manage access control after the write.
//
// The passed argument `updated` must be the desired (updated) version of the Role. It must be nil when the Role is destroyed.
//
// A write to a built-in Role does not get here: the validations of the Role resource reject it first.
func CheckRoleWrite(ctx context.Context, st state.State, name resource.ID, updated *authres.Role) error {
	return checkCallerKeepsAccessControl(ctx, st, func(bindings []*authres.RoleBinding, lookupRole roleLookup) ([]*authres.RoleBinding, roleLookup) {
		return bindings, func(lookedUp string) (*authz.Role, error) {
			if lookedUp != name {
				return lookupRole(lookedUp)
			}

			if updated == nil {
				return nil, nil //nolint:nilnil
			}

			return customRole(updated), nil
		}
	})
}

// checkCallerKeepsAccessControl checks that the caller in the context can still manage access control
// after a write to a RoleBinding or to a Role. The write function returns the RoleBinding resources and the role lookup as they are after the write.
//
// A caller which can create or update the access control resources can give itself any other access.
// A caller which removes this access from itself cannot give it back to itself. If no other caller has this access, nobody can manage Role and RoleBinding resources anymore.
// So a write which removes this access from the caller is rejected. A write which removes it from another caller is allowed.
func checkCallerKeepsAccessControl(
	ctx context.Context, st state.State, write func([]*authres.RoleBinding, roleLookup) ([]*authres.RoleBinding, roleLookup),
) error {
	subject := Subject(ctx)
	if subject.Internal {
		return nil
	}

	identity, err := callerIdentity(ctx, st)
	if err != nil {
		return err
	}

	// Without an Identity the caller has no RoleBinding, so no write can take access away from it.
	if identity == nil {
		return nil
	}

	ctx = actor.MarkContextAsInternalActor(ctx)

	list, err := safe.StateListAll[*authres.RoleBinding](ctx, st)
	if err != nil {
		return fmt.Errorf("failed to list role bindings: %w", err)
	}

	managesAccessControl := func(bindings []*authres.RoleBinding, lookupRole roleLookup) (bool, error) {
		bindingGrants, grantsErr := FromRoleBindings(bindings, lookupRole, identity.Metadata())
		if grantsErr != nil {
			return false, grantsErr
		}

		// Here, we do not need to read the AccessPolicy, because it only gives access to clusters, never to the access control of the instance.
		withBindings := subject
		withBindings.Grants = slices.Concat(subject.Grants, bindingGrants)

		return authz.CheckResourceGroup(withBindings, authz.AccessControl, authz.Create, authz.Target{}) == nil ||
			authz.CheckResourceGroup(withBindings, authz.AccessControl, authz.Update, authz.Target{}) == nil, nil
	}

	bindings := slices.Collect(list.All())
	lookupRole := func(name string) (*authz.Role, error) { return loadRole(ctx, st, name) }

	before, err := managesAccessControl(bindings, lookupRole)
	if err != nil {
		return err
	}

	// The caller cannot manage access control before the write, so the write takes nothing away from the caller.
	if !before {
		return nil
	}

	after, err := managesAccessControl(write(bindings, lookupRole))
	if err != nil {
		return err
	}

	if !after {
		return status.Error(codes.PermissionDenied, "this change would remove your own access to manage roles and role bindings")
	}

	return nil
}
