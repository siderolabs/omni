// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package authz

import (
	"errors"
	"fmt"
	"path"
	"strings"

	"google.golang.org/protobuf/proto"

	"github.com/siderolabs/omni/client/api/omni/specs"
	"github.com/siderolabs/omni/client/pkg/access"
	"github.com/siderolabs/omni/client/pkg/cosi/labels"
	"github.com/siderolabs/omni/internal/pkg/dnslabel"
)

const (
	// UserRoleBindingIDPrefix is the ID prefix for a user's own role binding: "user:<identity-id>".
	UserRoleBindingIDPrefix = "user:"

	// ServiceAccountRoleBindingIDPrefix is the ID prefix for a service account's own role binding: "serviceaccount:<name>".
	ServiceAccountRoleBindingIDPrefix = "serviceaccount:"
)

// ValidateRoleBinding validates the ID and spec of a RoleBinding resource.
//
// It does not check whether the referenced role exists in the state, so resources can be applied in any order.
// A binding to a missing role grants nothing.
func ValidateRoleBinding(id string, spec *specs.RoleBindingSpec) error {
	if err := validateRoleName(spec.GetRole()); err != nil {
		return err
	}

	if err := validateScope(spec.GetScope()); err != nil {
		return err
	}

	if len(spec.GetSubjects()) == 0 {
		return errors.New("a role binding needs at least one subject")
	}

	for i, subject := range spec.GetSubjects() {
		if err := validateSubject(subject); err != nil {
			return fmt.Errorf("subject %d: %w", i+1, err)
		}
	}

	return validateRoleBindingID(id, spec)
}

// validateRoleName checks that the role name has a valid built-in or custom role syntax without looking it up in state.
//
// Built-in role names are DNS labels (verified by TestBuiltInRoleSpecs), and custom role names are CustomRolePrefix followed by a DNS label.
func validateRoleName(name string) error {
	if name == "" {
		return errors.New("a role binding needs a role")
	}

	if err := dnslabel.Validate(strings.TrimPrefix(name, CustomRolePrefix)); err != nil {
		return fmt.Errorf("invalid role name: %w", err)
	}

	return nil
}

func validateScope(scope *specs.RoleBindingSpec_Scope) error {
	switch {
	case scope.GetGlobal() && len(scope.GetClusters()) > 0:
		return errors.New("the scope of a role binding must be either global or a list of clusters, not both")
	case !scope.GetGlobal() && len(scope.GetClusters()) == 0:
		return errors.New("a role binding needs a scope: global, or a list of clusters")
	}

	for _, cluster := range scope.GetClusters() {
		if cluster == "" {
			return errors.New("a cluster in the scope cannot be empty")
		}

		if !validPattern(cluster) {
			return fmt.Errorf("invalid cluster pattern %q", cluster)
		}
	}

	return nil
}

func validateSubject(subject *specs.RoleBindingSpec_Subject) error {
	forms := 0

	for _, set := range []bool{subject.GetUser() != "", subject.GetServiceAccount() != "", len(subject.GetLabelSelectors()) > 0} {
		if set {
			forms++
		}
	}

	if forms != 1 {
		return errors.New("a subject must set exactly one of user, service account, or label selectors")
	}

	if user := subject.GetUser(); user != "" {
		if !validPattern(user) {
			return fmt.Errorf("invalid user pattern %q", user)
		}

		// Omni stores user identity IDs in lowercase, so user patterns must also be lowercase.
		if user != strings.ToLower(user) {
			return fmt.Errorf("the user %q must be lowercase", user)
		}

		if sa, isSA := access.ParseServiceAccountFromFullID(user); isSA {
			if sa.IsInfraProvider {
				return errors.New("infra provider service accounts cannot be bound")
			}

			return fmt.Errorf("use service account %q instead of user %q", sa.BaseName, user)
		}
	}

	if serviceAccount := subject.GetServiceAccount(); serviceAccount != "" {
		if !validPattern(serviceAccount) {
			return fmt.Errorf("invalid service account pattern %q", serviceAccount)
		}

		if sa, isSA := access.ParseServiceAccountFromFullID(serviceAccount); isSA {
			if sa.IsInfraProvider {
				return errors.New("infra provider service accounts cannot be bound")
			}

			return fmt.Errorf("use the service account name without %q", sa.Suffix)
		}
	}

	for _, selector := range subject.GetLabelSelectors() {
		parsed, err := labels.ParseQuery(selector)
		if err != nil {
			return fmt.Errorf("invalid label selector %q: %w", selector, err)
		}

		// A query with no terms matches every identity, which happens for blank strings and strings starting with a NUL byte.
		if len(parsed.Terms) == 0 {
			return fmt.Errorf("the label selector %q has no condition", selector)
		}
	}

	return nil
}

// validPattern reports whether pattern is valid Go path.Match syntax.
//
// We use path.Match instead of filepath.Match because path.Match validates the whole pattern even after a non-matching prefix.
func validPattern(pattern string) bool {
	_, err := path.Match(pattern, "")

	return err == nil
}

// validateRoleBindingID checks the resource ID of a RoleBinding.
//
// IDs starting with "user:" or "serviceaccount:" are reserved for an account's own binding, so they must be global and target only that account.
// All other binding IDs must be DNS labels, which have no colon and cannot collide with reserved prefixes.
func validateRoleBindingID(id string, spec *specs.RoleBindingSpec) error {
	var (
		name    string
		account *specs.RoleBindingSpec_Subject
	)

	// Escape the account name so pattern characters such as "*" in an account ID match only that account.
	if user, ok := strings.CutPrefix(id, UserRoleBindingIDPrefix); ok {
		name, account = user, &specs.RoleBindingSpec_Subject{User: ExactPattern(user)}
	} else if serviceAccount, ok := strings.CutPrefix(id, ServiceAccountRoleBindingIDPrefix); ok {
		name, account = serviceAccount, &specs.RoleBindingSpec_Subject{ServiceAccount: ExactPattern(serviceAccount)}
	} else {
		if err := dnslabel.Validate(id); err != nil {
			return fmt.Errorf("invalid role binding name: %w", err)
		}

		return nil
	}

	if name == "" {
		return fmt.Errorf("the role binding %q is missing an account name", id)
	}

	if !spec.GetScope().GetGlobal() {
		return fmt.Errorf("the role binding %q belongs to an account, so its scope must be global", id)
	}

	if len(spec.GetSubjects()) != 1 || !proto.Equal(spec.GetSubjects()[0], account) {
		return fmt.Errorf("the role binding %q belongs to an account, so that account must be its only subject", id)
	}

	return nil
}
