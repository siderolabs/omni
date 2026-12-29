// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package cluster_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/omni/cluster"
)

func TestClusterAutoscalerVersion(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		kubernetesVersion string
		expected          string
		exact             bool
		err               bool
	}{
		{kubernetesVersion: "1.35.0", expected: "1.35.3", exact: true},
		{kubernetesVersion: "v1.33.4", expected: "1.33.6", exact: true},
		{kubernetesVersion: "1.30.0", expected: "1.30.7", exact: true},
		{kubernetesVersion: "1.29.10", expected: "1.29.5", exact: true},
		{kubernetesVersion: "1.28.0", expected: "1.28.7", exact: true},
		{kubernetesVersion: "1.27.3", expected: "1.28.7"},
		{kubernetesVersion: "1.40.0", expected: "1.37.0"},
		{kubernetesVersion: "2.0.0", err: true},
		{kubernetesVersion: "", err: true},
	} {
		t.Run(tt.kubernetesVersion, func(t *testing.T) {
			t.Parallel()

			version, exact, err := cluster.ClusterAutoscalerVersion(tt.kubernetesVersion)
			if tt.err {
				require.Error(t, err)

				return
			}

			require.NoError(t, err)
			assert.Equal(t, tt.expected, version)
			assert.Equal(t, tt.exact, exact)
		})
	}
}

func TestClusterAutoscalerVersionsSorted(t *testing.T) {
	t.Parallel()

	minors := cluster.ClusterAutoscalerKubernetesMinors()

	for i := 1; i < len(minors); i++ {
		assert.Equal(t, minors[i-1]+1, minors[i], "the table must be sorted without gaps")
	}
}
