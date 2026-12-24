// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package grants

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/cosi-project/runtime/pkg/resource"

	"github.com/siderolabs/omni/client/api/omni/specs"
	"github.com/siderolabs/omni/client/pkg/access"
	"github.com/siderolabs/omni/client/pkg/access/role"
	"github.com/siderolabs/omni/client/pkg/cosi/labels"
	"github.com/siderolabs/omni/client/pkg/omni/resources/omni"
	"github.com/siderolabs/omni/internal/pkg/authz"
)

// groupPrefix marks a reference to a user group or a cluster group in a rule of an access policy.
const groupPrefix = "group/"

// policyRole returns the role which a rule of an access policy with the given preset gives on its clusters.
//
// A rule gives the role on its clusters only. A request about the instance or about a machine in no cluster has no cluster,
// so the parts of the role about them give nothing through a rule. The parts about machines do apply to a request
// with one of these clusters. Only reads of a machine are checked with its cluster, and a rule always allowed them.
//
// A rule with Admin gives the operator role. The admin role would add break-glass access to the clusters of the rule,
// which a rule never gave.
func policyRole(preset authz.Preset) *authz.Role {
	if preset == role.Admin {
		return authz.Operator
	}

	return authz.PresetRole(preset)
}

// kubernetesGroupsRole returns a role which gives access to the Kubernetes API with the given Kubernetes groups, and nothing else.
//
// A grant has no Kubernetes groups of its own, so the groups of a rule of the access policy are given through this role.
// It is not a built-in role.
func kubernetesGroupsRole(groups []string) *authz.Role {
	return &authz.Role{
		Name: "kubernetes-groups",
		Rules: []authz.Rule{
			{Operations: []authz.Operation{authz.KubernetesAccess}, KubernetesGroups: groups},
		},
	}
}

// FromAccessPolicy returns what the access policy grants to the identity.
//
// Every rule which matches the identity becomes grants on the clusters of the rule:
//   - The preset in the rule (Reader, Operator or Admin) gives the role of policyRole.
//   - The Kubernetes groups in the rule become a role which gives access to the Kubernetes API with these groups.
//
// An infra provider and a service account of a cluster workload get no grants, also from a rule which matches every identity.
func FromAccessPolicy(policy *specs.AccessPolicySpec, identity *resource.Metadata) ([]authz.Grant, error) {
	// The access of an infra provider is decided separately from the roles and grants: by the infra provider state
	// (the infraprovider package) and by the resource type table. So a provider gets nothing from the access policy.
	if sa, isServiceAccount := access.ParseServiceAccountFromFullID(identity.ID()); isServiceAccount && sa.IsInfraProvider {
		return nil, nil
	}

	// a cluster workload has access only to its own cluster, with the roles from its own role bindings, see FromRoleBindings
	if _, isClusterServiceAccount := identity.Labels().Get(omni.LabelClusterServiceAccount); isClusterServiceAccount {
		return nil, nil
	}

	var grants []authz.Grant

	for _, rule := range policy.GetRules() {
		matches, err := ruleMatchesIdentity(policy, rule, identity)
		if err != nil {
			return nil, err
		}

		if !matches {
			continue
		}

		scope := authz.Scope{Clusters: clusterPatterns(policy, rule)}

		if rule.GetRole() != "" {
			preset, err := role.Parse(rule.GetRole())
			if err != nil {
				return nil, err
			}

			if policyRole := policyRole(preset); policyRole != nil {
				grants = append(grants, authz.Grant{Role: policyRole, Scope: scope})
			}
		}

		if kubernetesGroups := rule.GetKubernetes().GetImpersonate().GetGroups(); len(kubernetesGroups) > 0 {
			grants = append(grants, authz.Grant{Role: kubernetesGroupsRole(kubernetesGroups), Scope: scope})
		}
	}

	return grants, nil
}

// ruleMatchesIdentity reports whether a rule of an access policy is for the identity:
// the identity is listed in the rule, or it is in one of the user groups listed in the rule.
func ruleMatchesIdentity(policy *specs.AccessPolicySpec, rule *specs.AccessPolicyRule, identity *resource.Metadata) (bool, error) {
	for _, user := range rule.GetUsers() {
		if user == identity.ID() {
			return true, nil
		}

		groupName, isGroup := strings.CutPrefix(user, groupPrefix)
		if !isGroup {
			continue
		}

		for _, groupUser := range policy.GetUserGroups()[groupName].GetUsers() {
			matches, err := userMatchesIdentity(groupUser, identity)
			if err != nil {
				return false, err
			}

			if matches {
				return true, nil
			}
		}
	}

	return false, nil
}

// userMatchesIdentity reports whether an entry of a user group is for the identity. An entry is for it
// by its name, by a pattern on its name, or by label selectors on its labels.
func userMatchesIdentity(user *specs.AccessPolicyUserGroup_User, identity *resource.Metadata) (bool, error) {
	if user.GetName() != "" && user.GetName() == identity.ID() {
		return true, nil
	}

	if user.GetMatch() != "" {
		matches, err := filepath.Match(user.GetMatch(), identity.ID())
		if err != nil {
			return false, fmt.Errorf("invalid match pattern %q for %s", user.GetMatch(), identity)
		}

		if matches {
			return true, nil
		}
	}

	if len(user.GetLabelSelectors()) == 0 {
		return false, nil
	}

	query, err := labels.ParseSelectors([]string{strings.Join(user.GetLabelSelectors(), ",")})
	if err != nil {
		return false, err
	}

	return query.Matches(*identity.Labels()), nil
}

// clusterPatterns returns the clusters of the rule as patterns.
//
// A cluster named in the rule itself or by its name in a cluster group is an exact ID, only the match of a cluster group is a pattern.
func clusterPatterns(policy *specs.AccessPolicySpec, rule *specs.AccessPolicyRule) []string {
	var patterns []string

	for _, cluster := range rule.GetClusters() {
		groupName, isGroup := strings.CutPrefix(cluster, groupPrefix)
		if !isGroup {
			patterns = append(patterns, authz.ExactPattern(cluster))

			continue
		}

		for _, groupCluster := range policy.GetClusterGroups()[groupName].GetClusters() {
			if groupCluster.GetName() != "" {
				patterns = append(patterns, authz.ExactPattern(groupCluster.GetName()))
			}

			if groupCluster.GetMatch() != "" {
				patterns = append(patterns, groupCluster.GetMatch())
			}
		}
	}

	return patterns
}
