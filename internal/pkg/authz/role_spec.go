// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package authz

import (
	"errors"
	"fmt"
	"slices"

	"github.com/siderolabs/omni/client/api/omni/specs"
)

// This file converts between the two forms of a role:
//   - specs.RoleSpec is the spec of a Role resource. Users write it and the API returns it. Its resource groups, verbs and operations are strings.
//   - Role is the type which the access checks use.

// CustomRolePrefix is the prefix which the name of every custom role (a role created by a user) starts with.
//
// The name of a built-in role has no colon, so a built-in role of a later version of Omni cannot have the same name as a custom role.
const CustomRolePrefix = "custom:"

// resourceGroups lists all resource groups. A role cannot refer to any other.
var resourceGroups = []ResourceGroup{Clusters, ExposedServices, Machines, MachineManagement, Talos, Providers, AccessControl, Credentials, Autoscaling}

// operations lists all operations. A role cannot refer to any other.
var operations = []Operation{AuditLog, BreakGlass, ClusterDiagnostics, MachineMaintenance, KubernetesAccess, TalosUpgrade, KubernetesUpgrade}

type namedVerb struct {
	name  string
	value Verbs
}

// namedVerbs lists the verbs with the names they have in a Role resource. Verbs.String and Role.Spec write them in this order.
var namedVerbs = []namedVerb{{"read", Read}, {"create", Create}, {"update", Update}, {"destroy", Destroy}}

// RoleFromSpec validates the spec of a Role resource and converts it to a Role.
//
// It rejects a resource group, a verb or an operation which Omni does not know, e.g., "cluster" instead of "clusters".
func RoleFromSpec(name string, spec *specs.RoleSpec) (*Role, error) {
	if len(spec.GetRules()) == 0 {
		return nil, errors.New("a role needs at least one rule")
	}

	r := &Role{Name: name, Description: spec.GetDescription()}

	for i, specRule := range spec.GetRules() {
		rule, err := ruleFromSpec(specRule)
		if err != nil {
			return nil, fmt.Errorf("rule %d: %w", i+1, err)
		}

		r.Rules = append(r.Rules, rule)
	}

	return r, nil
}

// ruleFromSpec validates one rule of a spec and converts it to a Rule.
//
// A rule allows either verbs on resource groups (e.g., read on "clusters") or operations (e.g., "audit-log"), not both.
// A rule with the "kubernetes-access" operation can also have Kubernetes groups.
func ruleFromSpec(specRule *specs.RoleSpec_Rule) (Rule, error) {
	var rule Rule

	hasResourceGroups := len(specRule.GetResourceGroups()) > 0
	hasVerbs := len(specRule.GetVerbs()) > 0
	hasOperations := len(specRule.GetOperations()) > 0

	switch {
	case (hasResourceGroups || hasVerbs) && hasOperations:
		return Rule{}, errors.New("a rule cannot have resource groups or verbs together with operations, use two rules")
	case hasResourceGroups != hasVerbs:
		return Rule{}, errors.New("resource groups and verbs must be set together")
	case !hasResourceGroups && !hasOperations:
		return Rule{}, errors.New("a rule needs resource groups with verbs, or operations")
	}

	for _, group := range specRule.GetResourceGroups() {
		if !slices.Contains(resourceGroups, ResourceGroup(group)) {
			return Rule{}, fmt.Errorf("unknown resource group %q", group)
		}

		rule.Groups = append(rule.Groups, ResourceGroup(group))
	}

	for _, name := range specRule.GetVerbs() {
		index := slices.IndexFunc(namedVerbs, func(v namedVerb) bool { return v.name == name })
		if index < 0 {
			return Rule{}, fmt.Errorf("unknown verb %q", name)
		}

		rule.Verbs |= namedVerbs[index].value
	}

	for _, operation := range specRule.GetOperations() {
		if !slices.Contains(operations, Operation(operation)) {
			return Rule{}, fmt.Errorf("unknown operation %q", operation)
		}

		rule.Operations = append(rule.Operations, Operation(operation))
	}

	if len(specRule.GetKubernetesGroups()) > 0 {
		if !slices.Contains(rule.Operations, KubernetesAccess) {
			return Rule{}, fmt.Errorf("the Kubernetes groups need the %q operation in the same rule", KubernetesAccess)
		}

		if slices.Contains(specRule.GetKubernetesGroups(), "") {
			return Rule{}, errors.New("a Kubernetes group cannot be empty")
		}

		rule.KubernetesGroups = slices.Clone(specRule.GetKubernetesGroups())
	}

	return rule, nil
}

// Spec converts the role to the spec of a Role resource, rule by rule.
func (r *Role) Spec() *specs.RoleSpec {
	spec := &specs.RoleSpec{Description: r.Description}

	for _, rule := range r.Rules {
		specRule := &specs.RoleSpec_Rule{KubernetesGroups: slices.Clone(rule.KubernetesGroups)}

		for _, group := range rule.Groups {
			specRule.ResourceGroups = append(specRule.ResourceGroups, string(group))
		}

		for _, verb := range namedVerbs {
			if rule.Verbs&verb.value != 0 {
				specRule.Verbs = append(specRule.Verbs, verb.name)
			}
		}

		for _, operation := range rule.Operations {
			specRule.Operations = append(specRule.Operations, string(operation))
		}

		spec.Rules = append(spec.Rules, specRule)
	}

	return spec
}
