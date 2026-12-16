// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package authz_test

import (
	"path"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/siderolabs/omni/client/api/omni/specs"
	"github.com/siderolabs/omni/internal/pkg/authz"
)

func userSubject(name string) *specs.RoleBindingSpec_Subject {
	return &specs.RoleBindingSpec_Subject{User: name}
}

func serviceAccountSubject(name string) *specs.RoleBindingSpec_Subject {
	return &specs.RoleBindingSpec_Subject{ServiceAccount: name}
}

func labeledSubject(selectors ...string) *specs.RoleBindingSpec_Subject {
	return &specs.RoleBindingSpec_Subject{LabelSelectors: selectors}
}

type roleBindingValidationCase struct {
	spec *specs.RoleBindingSpec
	name string
	id   string
	err  string
}

func runRoleBindingValidationCases(t *testing.T, cases []roleBindingValidationCase) {
	t.Helper()

	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			id := tt.id
			if id == "" {
				id = "test"
			}

			err := authz.ValidateRoleBinding(id, tt.spec)
			if tt.err == "" {
				require.NoError(t, err)

				return
			}

			require.ErrorContains(t, err, tt.err)
		})
	}
}

func TestExactPattern(t *testing.T) {
	t.Parallel()

	for _, text := range []string{"team*", "a?b[c]", `foo\bar`, "alice@example.org"} {
		pattern := authz.ExactPattern(text)

		matched, err := path.Match(pattern, text)
		require.NoError(t, err, text)
		assert.True(t, matched, text)

		matched, err = path.Match(pattern, text+"x")
		require.NoError(t, err, text)
		assert.False(t, matched, text)
	}
}

// TestValidateRoleBinding checks which regular role bindings ValidateRoleBinding accepts and rejects.
func TestValidateRoleBinding(t *testing.T) {
	t.Parallel()

	global := &specs.RoleBindingSpec_Scope{Global: true}
	onDev := &specs.RoleBindingSpec_Scope{Clusters: []string{"dev-*"}}

	runRoleBindingValidationCases(t, []roleBindingValidationCase{
		{
			name: "user on the whole instance",
			spec: &specs.RoleBindingSpec{Role: "reader", Subjects: []*specs.RoleBindingSpec_Subject{userSubject("alice@example.org")}, Scope: global},
		},
		{
			name: "custom role with several subjects on clusters",
			id:   "access-policy-rule-1-kubernetes",
			spec: &specs.RoleBindingSpec{
				Role:     "custom:db-team",
				Subjects: []*specs.RoleBindingSpec_Subject{userSubject("*@example.org"), serviceAccountSubject("ci-*"), labeledSubject("team=a", "!contractor")},
				Scope:    onDev,
			},
		},
		{
			name: "mixed-case service account name",
			spec: &specs.RoleBindingSpec{Role: "reader", Subjects: []*specs.RoleBindingSpec_Subject{serviceAccountSubject("InitialSA")}, Scope: global},
		},
		{
			name: "no role",
			spec: &specs.RoleBindingSpec{Subjects: []*specs.RoleBindingSpec_Subject{userSubject("alice@example.org")}, Scope: global},
			err:  "needs a role",
		},
		{
			name: "uppercase built-in role",
			spec: &specs.RoleBindingSpec{Role: "Admin", Subjects: []*specs.RoleBindingSpec_Subject{userSubject("alice@example.org")}, Scope: global},
			err:  "invalid role name",
		},
		{
			name: "empty custom role suffix",
			spec: &specs.RoleBindingSpec{Role: "custom:", Subjects: []*specs.RoleBindingSpec_Subject{userSubject("alice@example.org")}, Scope: global},
			err:  "invalid role name",
		},
		{
			name: "unknown role prefix",
			spec: &specs.RoleBindingSpec{Role: "other:reader", Subjects: []*specs.RoleBindingSpec_Subject{userSubject("alice@example.org")}, Scope: global},
			err:  "invalid role name",
		},
		{
			name: "regular binding ID is not a DNS label",
			id:   "Dev_Team",
			spec: &specs.RoleBindingSpec{Role: "reader", Subjects: []*specs.RoleBindingSpec_Subject{userSubject("alice@example.org")}, Scope: global},
			err:  "invalid role binding name",
		},
		{
			name: "regular binding ID with unknown colon prefix",
			id:   "team:dev",
			spec: &specs.RoleBindingSpec{Role: "reader", Subjects: []*specs.RoleBindingSpec_Subject{userSubject("alice@example.org")}, Scope: global},
			err:  "invalid role binding name",
		},
		{
			name: "regular binding ID over 63 characters",
			id:   strings.Repeat("a", 64),
			spec: &specs.RoleBindingSpec{Role: "reader", Subjects: []*specs.RoleBindingSpec_Subject{userSubject("alice@example.org")}, Scope: global},
			err:  "invalid role binding name",
		},
		{
			name: "no scope",
			spec: &specs.RoleBindingSpec{Role: "reader", Subjects: []*specs.RoleBindingSpec_Subject{userSubject("alice@example.org")}},
			err:  "needs a scope",
		},
		{
			name: "both global and cluster scope",
			spec: &specs.RoleBindingSpec{
				Role:     "reader",
				Subjects: []*specs.RoleBindingSpec_Subject{userSubject("alice@example.org")},
				Scope:    &specs.RoleBindingSpec_Scope{Global: true, Clusters: []string{"dev"}},
			},
			err: "not both",
		},
		{
			name: "empty cluster in scope",
			spec: &specs.RoleBindingSpec{
				Role:     "reader",
				Subjects: []*specs.RoleBindingSpec_Subject{userSubject("alice@example.org")},
				Scope:    &specs.RoleBindingSpec_Scope{Clusters: []string{""}},
			},
			err: "cannot be empty",
		},
		{
			name: "invalid cluster pattern after non-matching prefix",
			spec: &specs.RoleBindingSpec{
				Role:     "reader",
				Subjects: []*specs.RoleBindingSpec_Subject{userSubject("alice@example.org")},
				Scope:    &specs.RoleBindingSpec_Scope{Clusters: []string{"dev-*["}},
			},
			err: "invalid cluster pattern",
		},
		{
			name: "no subjects",
			spec: &specs.RoleBindingSpec{Role: "reader", Scope: global},
			err:  "at least one subject",
		},
		{
			name: "empty subject",
			spec: &specs.RoleBindingSpec{Role: "reader", Subjects: []*specs.RoleBindingSpec_Subject{{}}, Scope: global},
			err:  "exactly one of",
		},
		{
			name: "subject with two forms",
			spec: &specs.RoleBindingSpec{Role: "reader", Subjects: []*specs.RoleBindingSpec_Subject{{User: "alice@example.org", ServiceAccount: "ci"}}, Scope: global},
			err:  "exactly one of",
		},
		{
			name: "invalid user pattern after non-matching prefix",
			spec: &specs.RoleBindingSpec{Role: "reader", Subjects: []*specs.RoleBindingSpec_Subject{userSubject("dev-*[")}, Scope: global},
			err:  "invalid user pattern",
		},
		{
			name: "uppercase user",
			spec: &specs.RoleBindingSpec{Role: "reader", Subjects: []*specs.RoleBindingSpec_Subject{userSubject("*@Example.org")}, Scope: global},
			err:  "must be lowercase",
		},
		{
			name: "service account full ID in user field",
			spec: &specs.RoleBindingSpec{Role: "reader", Subjects: []*specs.RoleBindingSpec_Subject{userSubject("ci@serviceaccount.omni.sidero.dev")}, Scope: global},
			err:  `use service account "ci"`,
		},
		{
			name: "service account full ID in service account field",
			spec: &specs.RoleBindingSpec{Role: "reader", Subjects: []*specs.RoleBindingSpec_Subject{serviceAccountSubject("ci@serviceaccount.omni.sidero.dev")}, Scope: global},
			err:  `without "@serviceaccount.omni.sidero.dev"`,
		},
		{
			name: "infra provider full ID in user field",
			spec: &specs.RoleBindingSpec{Role: "reader", Subjects: []*specs.RoleBindingSpec_Subject{userSubject("aws-1@infra-provider.serviceaccount.omni.sidero.dev")}, Scope: global},
			err:  "infra provider service accounts cannot be bound",
		},
		{
			name: "infra provider full ID in service account field",
			spec: &specs.RoleBindingSpec{Role: "reader", Subjects: []*specs.RoleBindingSpec_Subject{serviceAccountSubject("aws-1@infra-provider.serviceaccount.omni.sidero.dev")}, Scope: global},
			err:  "infra provider service accounts cannot be bound",
		},
		{
			name: "invalid service account pattern",
			spec: &specs.RoleBindingSpec{Role: "reader", Subjects: []*specs.RoleBindingSpec_Subject{serviceAccountSubject("ci-*[")}, Scope: global},
			err:  "invalid service account pattern",
		},
		{
			name: "empty label selector",
			spec: &specs.RoleBindingSpec{Role: "reader", Subjects: []*specs.RoleBindingSpec_Subject{labeledSubject("")}, Scope: global},
			err:  "has no condition",
		},
		{
			name: "blank label selector",
			spec: &specs.RoleBindingSpec{Role: "reader", Subjects: []*specs.RoleBindingSpec_Subject{labeledSubject(" ")}, Scope: global},
			err:  "has no condition",
		},
		{
			// The label selector parser stops at a NUL byte and returns an empty query.
			name: "label selector starting with a NUL byte",
			spec: &specs.RoleBindingSpec{Role: "reader", Subjects: []*specs.RoleBindingSpec_Subject{labeledSubject("\x00team=a")}, Scope: global},
			err:  "has no condition",
		},
		{
			name: "label selector split across entries",
			spec: &specs.RoleBindingSpec{Role: "reader", Subjects: []*specs.RoleBindingSpec_Subject{labeledSubject("team in (dev", "ops)")}, Scope: global},
			err:  "invalid label selector",
		},
		{
			name: "invalid label selector",
			spec: &specs.RoleBindingSpec{Role: "reader", Subjects: []*specs.RoleBindingSpec_Subject{labeledSubject("a==b==c")}, Scope: global},
			err:  "invalid label selector",
		},
	})
}

// TestValidateOwnRoleBinding checks the rules for an account's own role binding ("user:<id>" and "serviceaccount:<name>").
func TestValidateOwnRoleBinding(t *testing.T) {
	t.Parallel()

	global := &specs.RoleBindingSpec_Scope{Global: true}
	onDev := &specs.RoleBindingSpec_Scope{Clusters: []string{"dev-*"}}

	runRoleBindingValidationCases(t, []roleBindingValidationCase{
		{
			name: "own binding of a user",
			id:   "user:alice@example.org",
			spec: &specs.RoleBindingSpec{Role: "reader", Subjects: []*specs.RoleBindingSpec_Subject{userSubject("alice@example.org")}, Scope: global},
		},
		{
			name: "own binding of a service account",
			id:   "serviceaccount:ci",
			spec: &specs.RoleBindingSpec{Role: "reader", Subjects: []*specs.RoleBindingSpec_Subject{serviceAccountSubject("ci")}, Scope: global},
		},
		{
			name: "own binding of a mixed-case initial service account",
			id:   "serviceaccount:InitialSA",
			spec: &specs.RoleBindingSpec{Role: "reader", Subjects: []*specs.RoleBindingSpec_Subject{serviceAccountSubject("InitialSA")}, Scope: global},
		},
		{
			name: "own binding of a user pointing at another user",
			id:   "user:alice@example.org",
			spec: &specs.RoleBindingSpec{Role: "reader", Subjects: []*specs.RoleBindingSpec_Subject{userSubject("bob@example.org")}, Scope: global},
			err:  "must be its only subject",
		},
		{
			name: "own binding of a user with an extra subject",
			id:   "user:alice@example.org",
			spec: &specs.RoleBindingSpec{Role: "reader", Subjects: []*specs.RoleBindingSpec_Subject{userSubject("alice@example.org"), userSubject("bob@example.org")}, Scope: global},
			err:  "must be its only subject",
		},
		{
			name: "own binding of a user for a service account",
			id:   "user:ci",
			spec: &specs.RoleBindingSpec{Role: "reader", Subjects: []*specs.RoleBindingSpec_Subject{serviceAccountSubject("ci")}, Scope: global},
			err:  "must be its only subject",
		},
		{
			name: "own binding with service account full ID under user prefix",
			id:   "user:ci@serviceaccount.omni.sidero.dev",
			spec: &specs.RoleBindingSpec{Role: "reader", Subjects: []*specs.RoleBindingSpec_Subject{userSubject("ci@serviceaccount.omni.sidero.dev")}, Scope: global},
			err:  `use service account "ci"`,
		},
		{
			name: "own binding with service account full ID under serviceaccount prefix",
			id:   "serviceaccount:ci@serviceaccount.omni.sidero.dev",
			spec: &specs.RoleBindingSpec{Role: "reader", Subjects: []*specs.RoleBindingSpec_Subject{serviceAccountSubject("ci@serviceaccount.omni.sidero.dev")}, Scope: global},
			err:  `without "@serviceaccount.omni.sidero.dev"`,
		},
		{
			name: "own binding with cluster scope",
			id:   "user:alice@example.org",
			spec: &specs.RoleBindingSpec{Role: "reader", Subjects: []*specs.RoleBindingSpec_Subject{userSubject("alice@example.org")}, Scope: onDev},
			err:  "scope must be global",
		},
		{
			name: "own binding with unescaped wildcard in subject",
			id:   "serviceaccount:team*",
			spec: &specs.RoleBindingSpec{Role: "reader", Subjects: []*specs.RoleBindingSpec_Subject{serviceAccountSubject("team*")}, Scope: global},
			err:  "must be its only subject",
		},
		{
			name: "own binding with escaped wildcard in subject",
			id:   "serviceaccount:team*",
			spec: &specs.RoleBindingSpec{Role: "reader", Subjects: []*specs.RoleBindingSpec_Subject{serviceAccountSubject(`team\*`)}, Scope: global},
		},
		{
			name: "own binding with empty account name",
			id:   "user:",
			spec: &specs.RoleBindingSpec{Role: "reader", Subjects: []*specs.RoleBindingSpec_Subject{userSubject("alice@example.org")}, Scope: global},
			err:  "missing an account name",
		},
	})
}
