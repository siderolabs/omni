// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package grants_test

import (
	"fmt"
	"testing"

	"github.com/cosi-project/runtime/pkg/safe"
	"github.com/cosi-project/runtime/pkg/state"
	"github.com/cosi-project/runtime/pkg/state/impl/inmem"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/siderolabs/omni/client/api/omni/specs"
	"github.com/siderolabs/omni/client/pkg/access"
	authres "github.com/siderolabs/omni/client/pkg/omni/resources/auth"
	"github.com/siderolabs/omni/client/pkg/omni/resources/omni"
	"github.com/siderolabs/omni/internal/pkg/auth/actor"
	"github.com/siderolabs/omni/internal/pkg/authz"
	"github.com/siderolabs/omni/internal/pkg/authz/authztest"
	"github.com/siderolabs/omni/internal/pkg/authz/grants"
)

func TestFromRoleBindings(t *testing.T) {
	t.Parallel()

	global := &specs.RoleBindingSpec_Scope{Global: true}

	bindings := map[string]*specs.RoleBindingSpec{
		"user-by-name": {
			Role:     "cluster-manager",
			Subjects: []*specs.RoleBindingSpec_Subject{{User: "alice@example.org"}},
			Scope:    &specs.RoleBindingSpec_Scope{Clusters: []string{"dev-*"}},
		},
		"every-user":            {Role: "auditor", Subjects: []*specs.RoleBindingSpec_Subject{{User: "*"}}, Scope: global},
		"service-account":       {Role: "operator", Subjects: []*specs.RoleBindingSpec_Subject{{ServiceAccount: "ci-*"}}, Scope: global},
		"every-service-account": {Role: "reader", Subjects: []*specs.RoleBindingSpec_Subject{{ServiceAccount: "*"}}, Scope: global},
		"labels": {
			Role:     "custom:db-team",
			Subjects: []*specs.RoleBindingSpec_Subject{{LabelSelectors: []string{"team=db", "!contractor"}}},
			Scope:    &specs.RoleBindingSpec_Scope{Clusters: []string{"db"}},
		},
		"labels-on-another-cluster": {
			Role:     "custom:db-team",
			Subjects: []*specs.RoleBindingSpec_Subject{{LabelSelectors: []string{"team=db", "!contractor"}}},
			Scope:    &specs.RoleBindingSpec_Scope{Clusters: []string{"db-staging"}},
		},
		"several-subjects": {
			Role:     "machine-viewer",
			Subjects: []*specs.RoleBindingSpec_Subject{{User: "nobody@example.org"}, {User: "bob@example.org"}},
			Scope:    global,
		},
		"role-does-not-exist": {Role: "custom:not-created", Subjects: []*specs.RoleBindingSpec_Subject{{User: "*"}, {ServiceAccount: "*"}}, Scope: global},
		"role-does-not-exist-on-dev": {
			Role:     "custom:not-created",
			Subjects: []*specs.RoleBindingSpec_Subject{{User: "*"}, {ServiceAccount: "*"}},
			Scope:    &specs.RoleBindingSpec_Scope{Clusters: []string{"dev-*"}},
		},
		// Invalid subjects must match nobody even if the binding bypasses validation.
		"invalid-subjects": {Role: "admin", Subjects: []*specs.RoleBindingSpec_Subject{{User: "["}, {ServiceAccount: "["}, {LabelSelectors: []string{""}}}, Scope: global},
	}

	for id, spec := range bindings {
		if id != "invalid-subjects" {
			require.NoError(t, authz.ValidateRoleBinding(id, spec), id)
		}
	}

	dbTeam := &authz.Role{Name: "custom:db-team"}

	lookupRole := func(name string) *authz.Role {
		if name == dbTeam.Name {
			return dbTeam
		}

		return authz.BuiltInRole(name)
	}

	for _, tt := range []struct {
		labels   map[string]string
		identity string
		expected []string
	}{
		{identity: "alice@example.org", expected: []string{"auditor on the whole instance", "cluster-manager on [dev-*]"}},
		{
			identity: "bob@example.org", labels: map[string]string{"team": "db"},
			expected: []string{"auditor on the whole instance", "custom:db-team on [db]", "custom:db-team on [db-staging]", "machine-viewer on the whole instance"},
		},
		{identity: "contractor@example.org", labels: map[string]string{"team": "db", "contractor": ""}, expected: []string{"auditor on the whole instance"}},
		{identity: "ci-deploy" + access.ServiceAccountNameSuffix, expected: []string{"operator on the whole instance", "reader on the whole instance"}},
		{
			identity: "db-backup" + access.ServiceAccountNameSuffix, labels: map[string]string{"team": "db"},
			expected: []string{"custom:db-team on [db]", "custom:db-team on [db-staging]", "reader on the whole instance"},
		},
		{identity: "aws" + access.InfraProviderServiceAccountNameSuffix, labels: map[string]string{"team": "db"}},
	} {
		t.Run(tt.identity, func(t *testing.T) {
			t.Parallel()

			identity := authres.NewIdentity(tt.identity)

			for k, v := range tt.labels {
				identity.Metadata().Labels().Set(k, v)
			}

			resources := make([]*authres.RoleBinding, 0, len(bindings))

			for id, spec := range bindings {
				binding := authres.NewRoleBinding(id)
				binding.TypedSpec().Value = spec

				resources = append(resources, binding)
			}

			lookups := map[string]int{}

			bindingGrants, err := grants.FromRoleBindings(resources, func(name string) (*authz.Role, error) {
				lookups[name]++

				return lookupRole(name), nil
			}, identity.Metadata())
			require.NoError(t, err)

			for name, count := range lookups {
				assert.Equal(t, 1, count, "expected one lookup for role %q", name)
			}

			actual := make([]string, 0, len(bindingGrants))

			for _, grant := range bindingGrants {
				scope := "the whole instance"
				if !grant.Scope.Global {
					scope = fmt.Sprint(grant.Scope.Clusters)
				}

				actual = append(actual, grant.Role.Name+" on "+scope)
			}

			assert.ElementsMatch(t, tt.expected, actual)
		})
	}
}

// TestRoleBindingToCustomRole checks that an invalid or missing custom role grants no access.
func TestRoleBindingToCustomRole(t *testing.T) {
	t.Parallel()

	keys := authztest.GenerateKeys(t)
	st := state.WrapCore(inmem.NewState())

	authztest.Seed(t, st, keys)

	internalCtx := actor.MarkContextAsInternalActor(t.Context())

	// The binding must grant access even without an access policy.
	require.NoError(t, st.Destroy(internalCtx, authres.NewAccessPolicy().Metadata()))

	fleetViewer := subjectByName(t, "binding-fleet-viewer")

	ctx := authztest.SignIn(t, st, keys, fleetViewer)
	checkMachineReadAccess := func() error {
		return grants.CheckResourceGroup(ctx, st, authz.Machines, authz.Read, authz.Target{})
	}

	require.NoError(t, checkMachineReadAccess())

	role := authres.NewRole(authz.CustomRolePrefix + "fleet-viewer").Metadata()

	_, err := safe.StateUpdateWithConflicts(internalCtx, st, role, func(res *authres.Role) error {
		res.TypedSpec().Value.Rules[0].ResourceGroups = append(res.TypedSpec().Value.Rules[0].ResourceGroups, "unknown-resource-group")

		return nil
	})
	require.NoError(t, err)

	require.ErrorIs(t, checkMachineReadAccess(), authz.ErrNoGrant)

	require.NoError(t, st.Destroy(internalCtx, role))

	require.ErrorIs(t, checkMachineReadAccess(), authz.ErrNoGrant)

	kubernetesGroups, err := grants.KubernetesGroups(t.Context(), st, fleetViewer.Identity(), authztest.ClusterA)
	require.NoError(t, err)
	require.Empty(t, kubernetesGroups)
}

// TestRoleBindingWithAccessPolicy checks that an account gets the grants of a role binding and of the access policy together.
func TestRoleBindingWithAccessPolicy(t *testing.T) {
	t.Parallel()

	keys := authztest.GenerateKeys(t)
	st := state.WrapCore(inmem.NewState())

	authztest.Seed(t, st, keys)

	// The access policy gives this user the Kubernetes group developers on cluster-a.
	aclReader := subjectByName(t, "acl-reader-a")

	// The role custom:fleet-viewer gives the Kubernetes group viewers.
	binding := authres.NewRoleBinding("fleet-viewer-for-acl-reader")
	binding.TypedSpec().Value = &specs.RoleBindingSpec{
		Role:     authz.CustomRolePrefix + "fleet-viewer",
		Subjects: []*specs.RoleBindingSpec_Subject{{User: aclReader.Identity()}},
		Scope:    &specs.RoleBindingSpec_Scope{Global: true},
	}

	require.NoError(t, authz.ValidateRoleBinding(binding.Metadata().ID(), binding.TypedSpec().Value))
	require.NoError(t, st.Create(actor.MarkContextAsInternalActor(t.Context()), binding))

	onClusterA, err := grants.KubernetesGroups(t.Context(), st, aclReader.Identity(), authztest.ClusterA)
	require.NoError(t, err)
	assert.Equal(t, []string{"developers", "viewers"}, onClusterA)

	onClusterB, err := grants.KubernetesGroups(t.Context(), st, aclReader.Identity(), authztest.ClusterB)
	require.NoError(t, err)
	assert.Equal(t, []string{"viewers"}, onClusterB)
}

func subjectByName(t *testing.T, name string) authztest.Subject {
	t.Helper()

	for _, subject := range authztest.Subjects {
		if subject.Name == name {
			return subject
		}
	}

	require.FailNow(t, "no test subject with this name", name)

	return authztest.Subject{}
}

// TestFromRoleBindingsClusterServiceAccount checks that the service account of a cluster workload gets only the role bindings Omni created for it.
func TestFromRoleBindingsClusterServiceAccount(t *testing.T) {
	t.Parallel()

	const (
		id   = "prod/monitoring/reader"
		name = "k8s-1"
	)

	identity := authres.NewIdentity(name + "@serviceaccount.omni.sidero.dev")
	identity.Metadata().Labels().Set(omni.LabelClusterServiceAccount, id)
	identity.Metadata().Labels().Set("team", "db")

	newBinding := func(bindingID, label, owner string, subject *specs.RoleBindingSpec_Subject) *authres.RoleBinding {
		binding := authres.NewRoleBinding(bindingID)
		binding.TypedSpec().Value = &specs.RoleBindingSpec{
			Role:     "cluster-viewer",
			Subjects: []*specs.RoleBindingSpec_Subject{subject},
			Scope:    &specs.RoleBindingSpec_Scope{Clusters: []string{bindingID}},
		}

		if label != "" {
			binding.Metadata().Labels().Set(omni.LabelClusterServiceAccount, label)
		}

		require.NoError(t, binding.Metadata().SetOwner(owner))

		return binding
	}

	everyone := &specs.RoleBindingSpec_Subject{ServiceAccount: "*"}

	bindings := []*authres.RoleBinding{
		newBinding("own", id, "ClusterServiceAccountController", &specs.RoleBindingSpec_Subject{ServiceAccount: name}),
		newBinding("every-service-account", "", "", everyone),
		newBinding("by-name", "", "", &specs.RoleBindingSpec_Subject{ServiceAccount: name}),
		newBinding("by-label", "", "", &specs.RoleBindingSpec_Subject{LabelSelectors: []string{"team=db"}}),
		newBinding("copied-label", id, "", everyone),
		newBinding("another-workload", "prod/monitoring/writer", "ClusterServiceAccountController", everyone),
	}

	lookupRole := func(name string) (*authz.Role, error) { return authz.BuiltInRole(name), nil }

	workloadGrants, err := grants.FromRoleBindings(bindings, lookupRole, identity.Metadata())
	require.NoError(t, err)
	require.Len(t, workloadGrants, 1)
	assert.Equal(t, []string{"own"}, workloadGrants[0].Scope.Clusters)

	// the other service accounts are not affected
	userGrants, err := grants.FromRoleBindings(bindings, lookupRole, authres.NewIdentity("ci@serviceaccount.omni.sidero.dev").Metadata())
	require.NoError(t, err)
	assert.Len(t, userGrants, 3)
}
