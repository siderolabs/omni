// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package validations_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/siderolabs/omni/client/api/omni/specs"
	omnires "github.com/siderolabs/omni/client/pkg/omni/resources/omni"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/validations"
)

func TestValidateOmniAPIAccess(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		access *specs.ClusterSpec_OmniAPIAccess
		name   string
		err    string
	}{
		{name: "unset"},
		{name: "disabled empty", access: &specs.ClusterSpec_OmniAPIAccess{}},
		{
			name:   "valid",
			access: &specs.ClusterSpec_OmniAPIAccess{Enabled: true, AllowedNamespaces: []string{"monitoring"}, AllowedRoles: []string{"cluster-viewer", "kubernetes-upgrader"}},
		},
		{
			name:   "enabled without namespaces",
			access: &specs.ClusterSpec_OmniAPIAccess{Enabled: true, AllowedRoles: []string{"cluster-viewer"}},
			err:    "at least one allowed namespace and one allowed role",
		},
		{
			name:   "enabled without roles",
			access: &specs.ClusterSpec_OmniAPIAccess{Enabled: true, AllowedNamespaces: []string{"monitoring"}},
			err:    "at least one allowed namespace and one allowed role",
		},
		{
			name:   "invalid namespace",
			access: &specs.ClusterSpec_OmniAPIAccess{Enabled: true, AllowedNamespaces: []string{"Not_A_Namespace"}, AllowedRoles: []string{"cluster-viewer"}},
			err:    `invalid allowed namespace "Not_A_Namespace"`,
		},
		{
			name:   "instance-wide role",
			access: &specs.ClusterSpec_OmniAPIAccess{Enabled: true, AllowedNamespaces: []string{"monitoring"}, AllowedRoles: []string{"admin"}},
			err:    `role "admin" can't be given`,
		},
		{
			name:   "kubernetes admin access",
			access: &specs.ClusterSpec_OmniAPIAccess{Enabled: true, AllowedNamespaces: []string{"monitoring"}, AllowedRoles: []string{"kubernetes-user"}},
			err:    `role "kubernetes-user" can't be given`,
		},
		{
			name:   "kubernetes admin access",
			access: &specs.ClusterSpec_OmniAPIAccess{Enabled: true, AllowedNamespaces: []string{"monitoring"}, AllowedRoles: []string{"cluster-manager"}},
			err:    `role "cluster-manager" can't be given`,
		},
		{
			name:   "invalid roles are rejected even when disabled",
			access: &specs.ClusterSpec_OmniAPIAccess{AllowedRoles: []string{"operator"}},
			err:    `role "operator" can't be given`,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			cluster := omnires.NewCluster("test")
			cluster.TypedSpec().Value.Features = &specs.ClusterSpec_Features{OmniApiAccess: tt.access}

			err := validations.ValidateOmniAPIAccess(cluster)
			if tt.err == "" {
				require.NoError(t, err)

				return
			}

			require.ErrorContains(t, err, tt.err)
		})
	}
}
