// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package authz

import (
	"path"
	"slices"
	"strings"
)

// AllClustersPattern is the only cluster pattern which covers the requests not limited to a single cluster.
const AllClustersPattern = "*"

// Scope is where a grant applies: either everywhere, or on some clusters.
//
// Only one of the two is set. When Global is set, Clusters is not looked at.
type Scope struct {
	// Clusters are the patterns of the cluster IDs, in the syntax of path.Match.
	Clusters []string
	// Global is set for the grants which apply everywhere: to every cluster, to the machines in no cluster and to the resources of the instance.
	Global bool
}

// ExactPattern returns a pattern which matches only the given text literally.
//
// Special pattern characters such as "*" are escaped so they match themselves instead of acting as wildcards.
func ExactPattern(text string) string {
	return strings.NewReplacer(`\`, `\\`, `*`, `\*`, `?`, `\?`, `[`, `\[`).Replace(text)
}

// covers reports whether the scope includes the target.
//
// A request which is not limited to a single cluster is covered only by the pattern which matches all clusters,
// and a target which belongs to no cluster only by a global scope.
func (s Scope) covers(target Target) bool {
	switch {
	case s.Global:
		return true
	case target.AllClusters:
		return slices.Contains(s.Clusters, AllClustersPattern)
	case target.Cluster == "":
		return false
	}

	return slices.ContainsFunc(s.Clusters, func(pattern string) bool {
		matches, err := path.Match(pattern, target.Cluster)

		return err == nil && matches
	})
}

// Grant is a role given to a caller in a scope.
//
// A grant has only these two. Everything a caller gets comes from the rules of the role, including the Kubernetes groups.
type Grant struct {
	Role  *Role
	Scope Scope
}

// PresetGrants returns the grants a preset stands for: its role, on the whole instance.
func PresetGrants(preset Preset) []Grant {
	r := PresetRole(preset)
	if r == nil {
		return nil
	}

	return []Grant{{Role: r, Scope: Scope{Global: true}}}
}

// AuthenticatedKubernetesGroup is the group Kubernetes adds to every authenticated user.
//
// Omni puts it in a token when a caller has kubernetes-access on a cluster without any other Kubernetes groups,
// because the Kubernetes proxy refuses a token whose group list is empty.
const AuthenticatedKubernetesGroup = "system:authenticated"

// KubernetesGroups returns the Kubernetes groups which the grants give on the cluster, sorted and without duplicates.
//
// When the grants allow kubernetes-access on the cluster without any groups of their own, it returns AuthenticatedKubernetesGroup.
func KubernetesGroups(grants []Grant, cluster string) []string {
	var (
		groups  []string
		allowed bool
	)

	for _, grant := range grants {
		if !grant.Scope.covers(Target{Cluster: cluster}) {
			continue
		}

		for _, rule := range grant.Role.Rules {
			// groups on a rule without the kubernetes-access operation give nothing
			if slices.Contains(rule.Operations, KubernetesAccess) {
				allowed = true

				groups = append(groups, rule.KubernetesGroups...)
			}
		}
	}

	if allowed && len(groups) == 0 {
		return []string{AuthenticatedKubernetesGroup}
	}

	slices.Sort(groups)

	return slices.Compact(groups)
}
