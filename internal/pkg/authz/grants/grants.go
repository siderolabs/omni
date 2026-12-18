// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

// Package grants finds out who the caller of a request is and what it was granted.
package grants

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/cosi-project/runtime/pkg/safe"
	"github.com/cosi-project/runtime/pkg/state"

	"github.com/siderolabs/omni/client/pkg/access"
	"github.com/siderolabs/omni/client/pkg/access/role"
	authres "github.com/siderolabs/omni/client/pkg/omni/resources/auth"
	"github.com/siderolabs/omni/client/pkg/omni/resources/omni"
	"github.com/siderolabs/omni/internal/pkg/auth"
	"github.com/siderolabs/omni/internal/pkg/auth/actor"
	"github.com/siderolabs/omni/internal/pkg/authz"
	"github.com/siderolabs/omni/internal/pkg/ctxstore"
)

// CheckResource checks whether the caller in the context can do the request to the resource API, and returns an error when it cannot.
func CheckResource(ctx context.Context, st state.State, target authz.Target) error {
	return check(ctx, st, func(subject authz.Subject) error {
		return authz.CheckResource(subject, target)
	})
}

// CheckResourceGroup checks whether the caller in the context has the verb on the resource group for the target, and returns an error when it has not.
func CheckResourceGroup(ctx context.Context, st state.State, group authz.ResourceGroup, verb authz.Verbs, target authz.Target) error {
	return check(ctx, st, func(subject authz.Subject) error {
		return authz.CheckResourceGroup(subject, group, verb, target)
	})
}

// CheckOperation checks whether the caller in the context can do the operation on the target, and returns an error when it cannot.
func CheckOperation(ctx context.Context, st state.State, operation authz.Operation, target authz.Target) error {
	return check(ctx, st, func(subject authz.Subject) error {
		return authz.CheckOperation(subject, operation, target)
	})
}

// CheckInstallDiskConfig checks whether the caller's access to clusters covers the request to the install disk config
// of the machine, and returns an error when it does not.
//
// It runs only after CheckResource refused the request with authz.ErrNoGrant.
func CheckInstallDiskConfig(ctx context.Context, st state.State, verb state.Verb, machineID string) error {
	cluster, err := ClusterOfMachine(ctx, st, machineID)
	if err != nil {
		return err
	}

	return check(ctx, st, func(subject authz.Subject) error {
		return authz.CheckInstallDiskConfig(subject, verb, cluster)
	})
}

// check runs checkSubject for the caller in the context. It reads the role bindings and the access policy
// only when the grants of the preset do not cover the request.
//
// The preset is available in the context. Role bindings and the access policy can only add access,
// so we can skip the state reads when the preset allows the request.
func check(ctx context.Context, st state.State, checkSubject func(authz.Subject) error) error {
	subject := Subject(ctx)

	err := checkSubject(subject)
	if !errors.Is(err, authz.ErrNoGrant) {
		return err
	}

	stored, storedErr := loadCallerGrants(ctx, st)
	if storedErr != nil {
		return storedErr
	}

	if len(stored) == 0 {
		return err
	}

	subject.Grants = append(subject.Grants, stored...)

	return checkSubject(subject)
}

// SubjectWithAllGrants returns the caller with grants from the preset, role bindings and access policy.
//
// It is for a caller which asks many questions about the same subject, like the permission flags of the UI.
// Reuse the subject across checks to avoid reading the same grants for each check.
func SubjectWithAllGrants(ctx context.Context, st state.State) (authz.Subject, error) {
	subject := Subject(ctx)

	stored, err := loadCallerGrants(ctx, st)
	if err != nil {
		return authz.Subject{}, err
	}

	subject.Grants = append(subject.Grants, stored...)

	return subject, nil
}

// Subject returns the caller in the context, with the grants its preset stands for.
func Subject(ctx context.Context) authz.Subject {
	if actor.ContextIsInternalActor(ctx) {
		return authz.Subject{Internal: true}
	}

	roleVal, authenticated := ctxstore.Value[auth.RoleContextKey](ctx)
	if !authenticated {
		return authz.Subject{}
	}

	_, suspended := ctxstore.Value[auth.SuspendedContextKey](ctx)

	subject := authz.Subject{
		Authenticated: true,
		Suspended:     suspended,
		Grants:        authz.PresetGrants(roleVal.Role),
	}

	// An infra provider is recognized by its service account, and not by a role.
	// It gets no grants: what it can access is decided by the infra provider state and by the resource type table.
	if identity, ok := ctxstore.Value[auth.IdentityContextKey](ctx); ok {
		if sa, isServiceAccount := access.ParseServiceAccountFromFullID(identity.Identity); isServiceAccount && sa.IsInfraProvider {
			subject.Provider = true
			subject.Grants = nil
		}
	}

	return subject
}

// ClusterOfMachine returns the ID of the cluster the machine is a member of, empty when it is in no cluster.
func ClusterOfMachine(ctx context.Context, st state.State, machineID string) (string, error) {
	clusterMachine, err := safe.StateGetByID[*omni.ClusterMachine](actor.MarkContextAsInternalActor(ctx), st, machineID)
	if err != nil {
		if state.IsNotFoundError(err) {
			return "", nil
		}

		return "", err
	}

	cluster, _ := clusterMachine.Metadata().Labels().Get(omni.LabelCluster)

	return cluster, nil
}

// KubernetesGroups returns the Kubernetes groups of the identity on the cluster.
//
// It is for the token which kubectl sends to Omni. Omni issues the token outside of a request of the user,
// so the context has no preset. The preset is read from the User resource. The groups are the same on a suspended instance.
func KubernetesGroups(ctx context.Context, st state.State, identityID, cluster string) ([]string, error) {
	ctx = actor.MarkContextAsInternalActor(ctx)

	identity, err := safe.StateGetByID[*authres.Identity](ctx, st, identityID)
	if err != nil {
		return nil, fmt.Errorf("failed to get identity: %w", err)
	}

	user, err := safe.StateGetByID[*authres.User](ctx, st, identity.TypedSpec().Value.GetUserId())
	if err != nil {
		return nil, fmt.Errorf("failed to get user: %w", err)
	}

	preset, err := role.Parse(user.TypedSpec().Value.GetRole())
	if err != nil {
		return nil, fmt.Errorf("failed to parse user role: %w", err)
	}

	stored, err := loadIdentityGrants(ctx, st, identity)
	if err != nil {
		return nil, err
	}

	return authz.KubernetesGroups(append(authz.PresetGrants(preset), stored...), cluster), nil
}

// loadCallerGrants looks up the caller's Identity and loads its grants from the state.
func loadCallerGrants(ctx context.Context, st state.State) ([]authz.Grant, error) {
	identity, err := callerIdentity(ctx, st)
	if err != nil {
		return nil, err
	}

	if identity == nil {
		return nil, nil
	}

	return loadIdentityGrants(actor.MarkContextAsInternalActor(ctx), st, identity)
}

// callerIdentity returns the Identity of the caller in the context, nil when the context has no caller or the Identity does not exist.
func callerIdentity(ctx context.Context, st state.State) (*authres.Identity, error) {
	identityVal, ok := ctxstore.Value[auth.IdentityContextKey](ctx)
	if !ok {
		return nil, nil //nolint:nilnil
	}

	identity, err := safe.StateGetByID[*authres.Identity](actor.MarkContextAsInternalActor(ctx), st, identityVal.Identity)
	if err != nil {
		if state.IsNotFoundError(err) {
			return nil, nil //nolint:nilnil
		}

		return nil, err
	}

	return identity, nil
}

// loadIdentityGrants reads the role bindings and the access policy on each call
// so that changes take effect at the next access check.
func loadIdentityGrants(ctx context.Context, st state.State, identity *authres.Identity) ([]authz.Grant, error) {
	bindings, err := safe.StateListAll[*authres.RoleBinding](ctx, st)
	if err != nil {
		return nil, fmt.Errorf("failed to list role bindings: %w", err)
	}

	bindingGrants, err := FromRoleBindings(slices.Collect(bindings.All()), func(name string) (*authz.Role, error) {
		return loadRole(ctx, st, name)
	}, identity.Metadata())
	if err != nil {
		return nil, err
	}

	policy, err := safe.StateGetByID[*authres.AccessPolicy](ctx, st, authres.AccessPolicyID)
	if err != nil {
		if state.IsNotFoundError(err) {
			return bindingGrants, nil
		}

		return nil, fmt.Errorf("failed to get access policy: %w", err)
	}

	policyGrants, err := FromAccessPolicy(policy.TypedSpec().Value, identity.Metadata())
	if err != nil {
		return nil, fmt.Errorf("failed to check access policy: %w", err)
	}

	return append(bindingGrants, policyGrants...), nil
}

// loadRole looks up built-in roles in code and reads custom roles from the state.
// It returns nil if the role is missing or this version of Omni cannot interpret it.
// For example, a rule may refer to an unknown resource group.
func loadRole(ctx context.Context, st state.State, name string) (*authz.Role, error) {
	if !strings.HasPrefix(name, authz.CustomRolePrefix) {
		return authz.BuiltInRole(name), nil
	}

	res, err := safe.StateGetByID[*authres.Role](ctx, st, name)
	if err != nil {
		if state.IsNotFoundError(err) {
			return nil, nil //nolint:nilnil
		}

		return nil, fmt.Errorf("failed to get role %q: %w", name, err)
	}

	return customRole(res), nil
}

// customRole converts a custom Role resource to the authz.Role which the access checks use.
// It returns nil if this version of Omni cannot interpret the Role.
func customRole(res *authres.Role) *authz.Role {
	converted, err := authz.RoleFromSpec(res.Metadata().ID(), res.TypedSpec().Value)
	if err != nil {
		return nil
	}

	return converted
}
