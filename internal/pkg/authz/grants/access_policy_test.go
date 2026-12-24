// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package grants_test

import (
	"testing"

	"github.com/cosi-project/runtime/pkg/state"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/siderolabs/omni/client/api/omni/specs"
	"github.com/siderolabs/omni/client/pkg/access/role"
	"github.com/siderolabs/omni/client/pkg/constants"
	authres "github.com/siderolabs/omni/client/pkg/omni/resources/auth"
	"github.com/siderolabs/omni/client/pkg/omni/resources/omni"
	"github.com/siderolabs/omni/internal/pkg/auth/accesspolicy"
	"github.com/siderolabs/omni/internal/pkg/authz"
	"github.com/siderolabs/omni/internal/pkg/authz/grants"
)

// TestFromAccessPolicyMatchesCheck checks that the grants made from an access policy give the same access to a cluster
// as the role accesspolicy.Check returns for it.
func TestFromAccessPolicyMatchesCheck(t *testing.T) {
	t.Parallel()

	policy := authres.NewAccessPolicy()
	policy.TypedSpec().Value = &specs.AccessPolicySpec{
		UserGroups: map[string]*specs.AccessPolicyUserGroup{
			"named":    {Users: []*specs.AccessPolicyUserGroup_User{{Name: "named@example.org"}}},
			"matched":  {Users: []*specs.AccessPolicyUserGroup_User{{Match: "dev-*@example.org"}}},
			"labeled":  {Users: []*specs.AccessPolicyUserGroup_User{{LabelSelectors: []string{"team=a", "!contractor"}}}},
			"everyone": {Users: []*specs.AccessPolicyUserGroup_User{{Match: "*"}}},
		},
		ClusterGroups: map[string]*specs.AccessPolicyClusterGroup{
			"named":   {Clusters: []*specs.AccessPolicyClusterGroup_Cluster{{Name: "prod-1"}, {Name: "prod-*"}}},
			"matched": {Clusters: []*specs.AccessPolicyClusterGroup_Cluster{{Match: "staging-?"}}},
			"all":     {Clusters: []*specs.AccessPolicyClusterGroup_Cluster{{Match: "*"}}},
		},
		Rules: []*specs.AccessPolicyRule{
			{Users: []string{"direct@example.org"}, Clusters: []string{"prod-1", "*"}, Role: string(role.Operator)},
			{Users: []string{"group/named"}, Clusters: []string{"group/named"}, Role: string(role.Reader)},
			{Users: []string{"group/matched"}, Clusters: []string{"group/matched"}, Role: string(role.Admin)},
			{Users: []string{"group/labeled"}, Clusters: []string{"group/all"}, Role: string(role.Reader)},
			{Users: []string{"group/labeled"}, Clusters: []string{"prod-2"}, Role: string(role.Operator)},
			{Users: []string{"group/everyone"}, Clusters: []string{"shared"}, Role: string(role.None)},
			{Users: []string{"group/everyone"}, Clusters: []string{"dev"}},
		},
	}

	require.NoError(t, accesspolicy.Validate(policy))

	identities := map[string]map[string]string{
		"direct@example.org":     nil,
		"named@example.org":      nil,
		"dev-1@example.org":      nil,
		"labeled@example.org":    {"team": "a"},
		"contractor@example.org": {"team": "a", "contractor": ""},
		"nobody@example.org":     nil,
	}

	clusters := []string{"prod-1", "prod-2", "prod-*", "*", "staging-1", "staging-10", "shared", "dev", "other"}

	for id, labels := range identities {
		identity := authres.NewIdentity(id)

		for k, v := range labels {
			identity.Metadata().Labels().Set(k, v)
		}

		policyGrants, err := grants.FromAccessPolicy(policy.TypedSpec().Value, identity.Metadata())
		require.NoError(t, err)

		subject := authz.Subject{Authenticated: true, Grants: policyGrants}

		for _, cluster := range clusters {
			result, checkErr := accesspolicy.Check(policy, omni.NewCluster(cluster).Metadata(), identity.Metadata())
			require.NoError(t, checkErr)

			canRead := authz.CheckResource(subject, authz.Target{Type: omni.ClusterType, Verb: state.Get, Cluster: cluster}) == nil
			canWrite := authz.CheckResource(subject, authz.Target{Type: omni.ClusterType, Verb: state.Update, Cluster: cluster}) == nil

			assert.Equal(t, result.Role.Check(role.Reader) == nil, canRead, "%s reads %s, the policy gives %s", id, cluster, result.Role)
			assert.Equal(t, result.Role.Check(role.Operator) == nil, canWrite, "%s changes %s, the policy gives %s", id, cluster, result.Role)
		}

		// only the match of a cluster group with the value "*" stands for all clusters
		result, err := accesspolicy.Check(policy, omni.NewCluster("any").Metadata(), identity.Metadata())
		require.NoError(t, err)

		canListAll := authz.CheckResource(subject, authz.Target{Type: omni.ClusterType, Verb: state.List, AllClusters: true}) == nil

		assert.Equal(t, result.MatchesAllClusters && result.Role.Check(role.Reader) == nil, canListAll, "%s lists all clusters", id)
	}
}

// TestFromAccessPolicyExcluded checks that an access policy rule which matches every identity gives nothing to an infra provider
// and to the service account of a cluster workload.
func TestFromAccessPolicyExcluded(t *testing.T) {
	t.Parallel()

	policy := &specs.AccessPolicySpec{
		UserGroups: map[string]*specs.AccessPolicyUserGroup{
			"everyone": {Users: []*specs.AccessPolicyUserGroup_User{{Match: "*"}}},
		},
		Rules: []*specs.AccessPolicyRule{
			{
				Users:    []string{"group/everyone"},
				Clusters: []string{"dev"},
				Role:     string(role.Operator),
				Kubernetes: &specs.AccessPolicyRule_Kubernetes{
					Impersonate: &specs.AccessPolicyRule_Kubernetes_Impersonate{Groups: []string{"developers"}},
				},
			},
		},
	}

	userGrants, err := grants.FromAccessPolicy(policy, authres.NewIdentity("user@example.org").Metadata())
	require.NoError(t, err)
	assert.NotEmpty(t, userGrants)

	serviceAccountGrants, err := grants.FromAccessPolicy(policy, authres.NewIdentity("ci@serviceaccount.omni.sidero.dev").Metadata())
	require.NoError(t, err)
	assert.NotEmpty(t, serviceAccountGrants)

	providerGrants, err := grants.FromAccessPolicy(policy, authres.NewIdentity("aws-1@infra-provider.serviceaccount.omni.sidero.dev").Metadata())
	require.NoError(t, err)
	assert.Empty(t, providerGrants)

	workload := authres.NewIdentity("k8s-1@serviceaccount.omni.sidero.dev")
	workload.Metadata().Labels().Set(omni.LabelClusterServiceAccount, "prod/monitoring/reader")

	workloadGrants, err := grants.FromAccessPolicy(policy, workload.Metadata())
	require.NoError(t, err)
	assert.Empty(t, workloadGrants)
}

// TestFromAccessPolicyRoles checks what a rule gives on its clusters: the reader or the operator role, also for a rule with Admin,
// and the Kubernetes groups of the rule.
func TestFromAccessPolicyRoles(t *testing.T) {
	t.Parallel()

	policy := &specs.AccessPolicySpec{
		Rules: []*specs.AccessPolicyRule{
			{Users: []string{"reader@example.org"}, Clusters: []string{"dev"}, Role: string(role.Reader)},
			{Users: []string{"admin@example.org"}, Clusters: []string{"dev"}, Role: string(role.Admin)},
			{
				Users:    []string{"developer@example.org"},
				Clusters: []string{"dev"},
				Kubernetes: &specs.AccessPolicyRule_Kubernetes{
					Impersonate: &specs.AccessPolicyRule_Kubernetes_Impersonate{Groups: []string{"developers"}},
				},
			},
		},
	}

	subject := func(email string) authz.Subject {
		policyGrants, err := grants.FromAccessPolicy(policy, authres.NewIdentity(email).Metadata())
		require.NoError(t, err)

		return authz.Subject{Authenticated: true, Grants: policyGrants}
	}

	onDev := authz.Target{Cluster: "dev"}

	reader := subject("reader@example.org")
	assert.NoError(t, authz.CheckResourceGroup(reader, authz.Clusters, authz.Read, onDev))
	assert.Error(t, authz.CheckResourceGroup(reader, authz.Clusters, authz.Update, onDev))
	assert.Empty(t, authz.KubernetesGroups(reader.Grants, "dev"))

	admin := subject("admin@example.org")
	assert.NoError(t, authz.CheckResourceGroup(admin, authz.Clusters, authz.Update, onDev))
	assert.Equal(t, []string{constants.DefaultAccessGroup}, authz.KubernetesGroups(admin.Grants, "dev"))
	assert.Error(t, authz.CheckOperation(admin, authz.BreakGlass, onDev), "a rule with Admin gives no break-glass access")
	// the operator role has these, but a request without a cluster is outside of the clusters of the rule
	assert.Error(t, authz.CheckResourceGroup(admin, authz.MachineManagement, authz.Read, authz.Target{}), "a rule gives no access to the settings of machines")
	assert.Error(t, authz.CheckResourceGroup(admin, authz.Machines, authz.Destroy, authz.Target{}), "a rule gives no write access to machines")
	assert.Error(t, authz.CheckOperation(admin, authz.MachineMaintenance, authz.Target{}), "a rule gives no access to machines in no cluster")

	developer := subject("developer@example.org")
	assert.Equal(t, []string{"developers"}, authz.KubernetesGroups(developer.Grants, "dev"))
	assert.Empty(t, authz.KubernetesGroups(developer.Grants, "prod"))
	assert.Error(t, authz.CheckResourceGroup(developer, authz.Clusters, authz.Read, onDev), "Kubernetes groups alone give no access to the cluster in Omni")
}
