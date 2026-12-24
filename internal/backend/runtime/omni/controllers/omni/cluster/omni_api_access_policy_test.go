// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package cluster_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/omni/cluster"
)

func TestOmniAPIAccessPolicyCheck(t *testing.T) {
	t.Parallel()

	policy := cluster.OmniAPIAccessPolicyFromRules(
		cluster.OmniAPIAccessRule{Namespaces: []string{"monitoring", "ci"}, Roles: []string{"cluster-viewer", "talos-upgrader"}},
		cluster.OmniAPIAccessRule{Namespaces: []string{"kube-system"}, Roles: []string{"kubernetes-upgrader"}},
	)

	assert.True(t, policy.Active())
	assert.False(t, cluster.OmniAPIAccessPolicyFromRules().Active())

	for _, tt := range []struct {
		name      string
		namespace string
		err       string
		roles     []string
	}{
		{name: "allowed", namespace: "monitoring", roles: []string{"cluster-viewer"}},
		{name: "all allowed roles", namespace: "ci", roles: []string{"cluster-viewer", "talos-upgrader"}},
		{name: "second rule", namespace: "kube-system", roles: []string{"kubernetes-upgrader"}},
		{name: "no roles", namespace: "monitoring", err: "no roles requested"},
		{name: "namespace", namespace: "default", roles: []string{"cluster-viewer"}, err: `not allowed in the namespace "default"`},
		{name: "role", namespace: "monitoring", roles: []string{"cluster-viewer", "kubernetes-upgrader"}, err: "are not allowed in the namespace"},
		// the rules don't mix: the kubernetes-upgrader role is allowed only in kube-system
		{name: "rules don't mix", namespace: "kube-system", roles: []string{"cluster-viewer"}, err: "are not allowed in the namespace"},
		{name: "role from another rule", namespace: "monitoring", roles: []string{"kubernetes-upgrader"}, err: "are not allowed in the namespace"},
		// never allowed, even if the policy lists them
		{name: "kubernetes user", namespace: "monitoring", roles: []string{"kubernetes-user"}, err: `role "kubernetes-user" can't be given`},
		{name: "cluster manager", namespace: "monitoring", roles: []string{"cluster-manager"}, err: `role "cluster-manager" can't be given`},
		{name: "admin", namespace: "monitoring", roles: []string{"admin"}, err: `role "admin" can't be given`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := policy.Check(tt.namespace, tt.roles)
			if tt.err == "" {
				require.NoError(t, err)

				return
			}

			require.ErrorContains(t, err, tt.err)
		})
	}

	// even a policy listing them doesn't allow the roles outside of the cluster scope
	require.ErrorContains(t, cluster.OmniAPIAccessPolicyFromRules(cluster.OmniAPIAccessRule{Namespaces: []string{"a"}, Roles: []string{"operator"}}).Check("a", []string{"operator"}),
		"can't be given")
}
