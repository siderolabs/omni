// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package authz_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/siderolabs/omni/client/api/omni/specs"
	"github.com/siderolabs/omni/internal/pkg/authz"
	"github.com/siderolabs/omni/internal/pkg/dnslabel"
)

// TestBuiltInRoleSpecs checks that a built-in role stays the same when it is converted to specs.RoleSpec and back,
// and that its name is a DNS label.
func TestBuiltInRoleSpecs(t *testing.T) {
	t.Parallel()

	for _, builtIn := range authz.Roles() {
		t.Run(builtIn.Name, func(t *testing.T) {
			t.Parallel()

			fromSpec, err := authz.RoleFromSpec(builtIn.Name, builtIn.Spec())
			require.NoError(t, err)

			assert.Equal(t, builtIn, fromSpec)

			// a DNS label has no colon, so the name cannot start with "custom:"
			assert.NoError(t, dnslabel.Validate(builtIn.Name))
		})
	}
}

// TestRoleFromSpec checks which rules RoleFromSpec accepts and which it rejects.
func TestRoleFromSpec(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		rule *specs.RoleSpec_Rule
		name string
		err  string
	}{
		{name: "verbs on resource groups", rule: &specs.RoleSpec_Rule{ResourceGroups: []string{"clusters", "talos"}, Verbs: []string{"read", "update"}}},
		{name: "operations", rule: &specs.RoleSpec_Rule{Operations: []string{"audit-log", "talos-upgrade"}}},
		{name: "Kubernetes access with no groups", rule: &specs.RoleSpec_Rule{Operations: []string{"kubernetes-access"}}},
		{name: "Kubernetes access with groups", rule: &specs.RoleSpec_Rule{Operations: []string{"kubernetes-access"}, KubernetesGroups: []string{"developers"}}},
		{name: "empty rule", rule: &specs.RoleSpec_Rule{}, err: "a rule needs resource groups with verbs, or operations"},
		{name: "resource groups without verbs", rule: &specs.RoleSpec_Rule{ResourceGroups: []string{"clusters"}}, err: "must be set together"},
		{name: "verbs without resource groups", rule: &specs.RoleSpec_Rule{Verbs: []string{"read"}}, err: "must be set together"},
		{
			name: "verbs and operations in one rule",
			rule: &specs.RoleSpec_Rule{ResourceGroups: []string{"clusters"}, Verbs: []string{"read"}, Operations: []string{"audit-log"}},
			err:  "use two rules",
		},
		{name: "unknown resource group", rule: &specs.RoleSpec_Rule{ResourceGroups: []string{"cluster"}, Verbs: []string{"read"}}, err: `unknown resource group "cluster"`},
		{name: "unknown verb", rule: &specs.RoleSpec_Rule{ResourceGroups: []string{"clusters"}, Verbs: []string{"write"}}, err: `unknown verb "write"`},
		{name: "unknown operation", rule: &specs.RoleSpec_Rule{Operations: []string{"kubernetes"}}, err: `unknown operation "kubernetes"`},
		{
			name: "Kubernetes groups without Kubernetes access",
			rule: &specs.RoleSpec_Rule{Operations: []string{"audit-log"}, KubernetesGroups: []string{"developers"}},
			err:  `the Kubernetes groups need the "kubernetes-access" operation`,
		},
		{name: "empty Kubernetes group", rule: &specs.RoleSpec_Rule{Operations: []string{"kubernetes-access"}, KubernetesGroups: []string{""}}, err: "cannot be empty"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			_, err := authz.RoleFromSpec("test", &specs.RoleSpec{Rules: []*specs.RoleSpec_Rule{tt.rule}})
			if tt.err == "" {
				require.NoError(t, err)

				return
			}

			require.ErrorContains(t, err, tt.err)
			require.ErrorContains(t, err, "rule 1")
		})
	}

	_, err := authz.RoleFromSpec("test", &specs.RoleSpec{})
	require.ErrorContains(t, err, "at least one rule")
}
