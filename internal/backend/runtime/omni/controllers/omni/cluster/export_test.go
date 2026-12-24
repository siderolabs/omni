// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package cluster

// ClusterAutoscalerVersion exports clusterAutoscalerVersion for testing.
var ClusterAutoscalerVersion = clusterAutoscalerVersion

// ClusterAutoscalerKubernetesMinors returns the Kubernetes minor versions of the cluster autoscaler version table.
func ClusterAutoscalerKubernetesMinors() []uint64 {
	minors := make([]uint64, 0, len(clusterAutoscalerVersions))

	for _, v := range clusterAutoscalerVersions {
		minors = append(minors, v.kubernetesMinor)
	}

	return minors
}

// OmniAPIAccessRule is a rule of the OmniAPIAccessPolicy, for testing.
type OmniAPIAccessRule struct {
	Name       string
	Namespaces []string
	Roles      []string
}

// OmniAPIAccessPolicyFromRules creates an OmniAPIAccessPolicy for testing.
func OmniAPIAccessPolicyFromRules(rules ...OmniAPIAccessRule) OmniAPIAccessPolicy {
	var policy OmniAPIAccessPolicy

	for _, rule := range rules {
		policy.rules = append(policy.rules, omniAPIAccessRule{name: rule.Name, namespaces: rule.Namespaces, roles: rule.Roles})
	}

	return policy
}
