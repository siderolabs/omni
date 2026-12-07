// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package omni_test

import (
	"context"
	"testing"
	"time"

	"github.com/cosi-project/runtime/pkg/resource/rtestutils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/siderolabs/omni/client/api/omni/specs"
	"github.com/siderolabs/omni/client/pkg/omni/resources/omni"
	omnictrl "github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/omni"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/testutils"
)

// TestOngoingTaskClusterLabel checks that the task of a cluster has the cluster label, and that the task of a machine in no cluster has none.
func TestOngoingTaskClusterLabel(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	t.Cleanup(cancel)

	testutils.WithRuntime(
		ctx,
		t,
		testutils.TestOptions{},
		func(_ context.Context, testContext testutils.TestContext) {
			require.NoError(t, testContext.Runtime.RegisterController(&omnictrl.OngoingTaskController{}))
		},
		func(ctx context.Context, testContext testutils.TestContext) {
			talosUpgradeStatus := omni.NewTalosUpgradeStatus("cluster1")
			talosUpgradeStatus.TypedSpec().Value.Status = "updating machine"
			require.NoError(t, testContext.State.Create(ctx, talosUpgradeStatus))

			machineUpgradeStatus := omni.NewMachineUpgradeStatus("machine1")
			machineUpgradeStatus.TypedSpec().Value.IsMaintenance = true
			machineUpgradeStatus.TypedSpec().Value.Phase = specs.MachineUpgradeStatusSpec_Upgrading
			require.NoError(t, testContext.State.Create(ctx, machineUpgradeStatus))

			rtestutils.AssertResource(ctx, t, testContext.State, "cluster1-talos-update", func(res *omni.OngoingTask, asrt *assert.Assertions) {
				cluster, _ := res.Metadata().Labels().Get(omni.LabelCluster)
				asrt.Equal("cluster1", cluster)
			})

			rtestutils.AssertResource(ctx, t, testContext.State, "machine-machine1-maintenance-upgrade", func(res *omni.OngoingTask, asrt *assert.Assertions) {
				_, hasCluster := res.Metadata().Labels().Get(omni.LabelCluster)
				asrt.False(hasCluster)
			})
		},
	)
}
