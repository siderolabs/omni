// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package talos_test

import (
	"testing"

	"github.com/cosi-project/runtime/pkg/state"
	"github.com/cosi-project/runtime/pkg/state/impl/inmem"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"

	"github.com/siderolabs/omni/client/pkg/omni/resources/omni"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/omni/internal/talos"
)

func TestCalculateUpgradeVersionsKubernetesCompatibility(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	st := state.WrapCore(inmem.NewState())

	for _, version := range []string{"1.4.0", "1.5.0", "1.5.1", "1.10.0"} {
		tv := omni.NewTalosVersion(version)
		tv.TypedSpec().Value.Version = version
		tv.TypedSpec().Value.UpgradableTalosVersions = []string{"1.4.0", "1.5.0", "1.5.1", "1.10.0"}

		require.NoError(t, st.Create(ctx, tv))
	}

	// Kubernetes 1.27 is not supported by Talos 1.10
	versions, err := talos.CalculateUpgradeVersions(ctx, st, zaptest.NewLogger(t), "1.5.1", "1.27.0", true)
	require.NoError(t, err)
	assert.Equal(t, []string{"1.5.0", "1.5.1"}, versions)

	// a cluster with Kubernetes must have a Kubernetes version to check the compatibility with
	_, err = talos.CalculateUpgradeVersions(ctx, st, zaptest.NewLogger(t), "1.5.1", "", true)
	require.Error(t, err)

	// a cluster without Kubernetes is not limited by it
	versions, err = talos.CalculateUpgradeVersions(ctx, st, zaptest.NewLogger(t), "1.5.1", "", false)
	require.NoError(t, err)
	assert.Equal(t, []string{"1.5.0", "1.5.1", "1.10.0"}, versions)
}
