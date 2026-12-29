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
		cluster.OmniAPIAccessRule{Name: "omni-cluster-autoscaler", Namespaces: []string{"kube-system"}, Roles: []string{"cluster-autoscaler"}},
	)

	assert.True(t, policy.Active())
	assert.False(t, cluster.OmniAPIAccessPolicyFromRules().Active())

	for _, tt := range []struct {
		name      string
		namespace string
		account   string
		err       string
		roles     []string
	}{
		{name: "allowed", namespace: "monitoring", roles: []string{"cluster-viewer"}},
		{name: "all allowed roles", namespace: "ci", roles: []string{"cluster-viewer", "talos-upgrader"}},
		{name: "cluster autoscaler", namespace: "kube-system", account: "omni-cluster-autoscaler", roles: []string{"cluster-autoscaler"}},
		{name: "no roles", namespace: "monitoring", err: "no roles requested"},
		{name: "namespace", namespace: "default", roles: []string{"cluster-viewer"}, err: `not allowed in the namespace "default"`},
		{name: "role", namespace: "monitoring", roles: []string{"cluster-viewer", "kubernetes-upgrader"}, err: "are not allowed in the namespace"},
		// the rules don't mix: the cluster autoscaler role is allowed only in kube-system
		{name: "rules don't mix", namespace: "kube-system", account: "omni-cluster-autoscaler", roles: []string{"cluster-viewer"}, err: "are not allowed in the namespace"},
		{name: "another name", namespace: "kube-system", account: "app", roles: []string{"cluster-autoscaler"}, err: `not allowed in the namespace "kube-system"`},
		{name: "role from another rule", namespace: "monitoring", roles: []string{"cluster-autoscaler"}, err: "are not allowed in the namespace"},
		// never allowed, even if the policy lists them
		{name: "kubernetes user", namespace: "monitoring", roles: []string{"kubernetes-user"}, err: `role "kubernetes-user" can't be given`},
		{name: "cluster manager", namespace: "monitoring", roles: []string{"cluster-manager"}, err: `role "cluster-manager" can't be given`},
		{name: "admin", namespace: "monitoring", roles: []string{"admin"}, err: `role "admin" can't be given`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := policy.Check(tt.namespace, tt.account, tt.roles)
			if tt.err == "" {
				require.NoError(t, err)

				return
			}

			require.ErrorContains(t, err, tt.err)
		})
	}

	// even a policy listing them doesn't allow the roles outside of the cluster scope
	require.ErrorContains(t, cluster.OmniAPIAccessPolicyFromRules(cluster.OmniAPIAccessRule{Namespaces: []string{"a"}, Roles: []string{"operator"}}).Check("a", "app", []string{"operator"}),
		"can't be given")
}
