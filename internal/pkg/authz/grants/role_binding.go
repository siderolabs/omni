// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package grants

import (
	"path"
	"slices"

	"github.com/cosi-project/runtime/pkg/resource"

	"github.com/siderolabs/omni/client/api/omni/specs"
	"github.com/siderolabs/omni/client/pkg/access"
	"github.com/siderolabs/omni/client/pkg/cosi/labels"
	authres "github.com/siderolabs/omni/client/pkg/omni/resources/auth"
	"github.com/siderolabs/omni/internal/pkg/authz"
)

// FromRoleBindings returns the role and scope of each binding that matches the identity.
// Role bindings grant no access to infra providers.
//
// FromRoleBindings calls lookupRole once per distinct role in the matching bindings.
// A binding can be created before its role. If lookupRole returns nil without an error,
// the binding grants no access.
func FromRoleBindings(bindings []*authres.RoleBinding, lookupRole func(name string) (*authz.Role, error), identity *resource.Metadata) ([]authz.Grant, error) {
	// The infra provider state and the resource type table determine access for infra providers.
	if sa, isServiceAccount := access.ParseServiceAccountFromFullID(identity.ID()); isServiceAccount && sa.IsInfraProvider {
		return nil, nil
	}

	var grants []authz.Grant

	roles := map[string]*authz.Role{}

	for _, binding := range bindings {
		spec := binding.TypedSpec().Value

		if !slices.ContainsFunc(spec.GetSubjects(), func(subject *specs.RoleBindingSpec_Subject) bool {
			return subjectMatchesIdentity(subject, identity)
		}) {
			continue
		}

		role, found := roles[spec.GetRole()]
		if !found {
			var err error

			if role, err = lookupRole(spec.GetRole()); err != nil {
				return nil, err
			}

			roles[spec.GetRole()] = role
		}

		if role == nil {
			continue
		}

		grants = append(grants, authz.Grant{
			Role:  role,
			Scope: authz.Scope{Global: spec.GetScope().GetGlobal(), Clusters: spec.GetScope().GetClusters()},
		})
	}

	return grants, nil
}

// subjectMatchesIdentity matches users by identity ID and service accounts by name without the suffix.
// A user pattern never matches a service account, and a service account pattern never matches a user.
// Label selectors apply to both. All selectors in a subject must match.
func subjectMatchesIdentity(subject *specs.RoleBindingSpec_Subject, identity *resource.Metadata) bool {
	serviceAccount, isServiceAccount := access.ParseServiceAccountFromFullID(identity.ID())

	switch {
	case subject.GetUser() != "":
		matches, err := path.Match(subject.GetUser(), identity.ID())

		return !isServiceAccount && matches && err == nil
	case subject.GetServiceAccount() != "":
		matches, err := path.Match(subject.GetServiceAccount(), serviceAccount.BaseName)

		return isServiceAccount && matches && err == nil
	case len(subject.GetLabelSelectors()) > 0:
		for _, selector := range subject.GetLabelSelectors() {
			query, err := labels.ParseQuery(selector)
			// A selector without terms would match every identity.
			if err != nil || len(query.Terms) == 0 || !query.Matches(*identity.Labels()) {
				return false
			}
		}

		return true
	}

	return false
}
