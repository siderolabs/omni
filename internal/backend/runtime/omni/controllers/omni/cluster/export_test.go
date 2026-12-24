// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package cluster

// OmniAPIAccessRule is a rule of the OmniAPIAccessPolicy, for testing.
type OmniAPIAccessRule struct {
	Namespaces []string
	Roles      []string
}

// OmniAPIAccessPolicyFromRules creates an OmniAPIAccessPolicy for testing.
func OmniAPIAccessPolicyFromRules(rules ...OmniAPIAccessRule) OmniAPIAccessPolicy {
	var policy OmniAPIAccessPolicy

	for _, rule := range rules {
		policy.rules = append(policy.rules, omniAPIAccessRule{namespaces: rule.Namespaces, roles: rule.Roles})
	}

	return policy
}
