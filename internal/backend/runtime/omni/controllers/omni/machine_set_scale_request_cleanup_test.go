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
	"github.com/cosi-project/runtime/pkg/safe"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/siderolabs/omni/client/api/omni/specs"
	"github.com/siderolabs/omni/client/pkg/omni/resources/omni"
	omnictrl "github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/omni"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/testutils"
)

func TestMachineSetScaleRequestCleanup(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	t.Cleanup(cancel)

	testutils.WithRuntime(ctx, t, testutils.TestOptions{}, func(_ context.Context, tc testutils.TestContext) {
		require.NoError(t, tc.Runtime.RegisterQController(omnictrl.NewMachineSetScaleRequestCleanupController()))
	}, func(ctx context.Context, tc testutils.TestContext) {
		st := tc.State

		for _, id := range []string{"switched", "autoscaled"} {
			machineSet := omni.NewMachineSet(id)
			machineSet.TypedSpec().Value.MachineAllocation = &specs.MachineSetSpec_MachineAllocation{
				Name:           "class",
				AllocationType: specs.MachineSetSpec_MachineAllocation_Auto,
				Autoscaling:    &specs.MachineSetSpec_MachineAllocation_Autoscaling{MaxCount: 3},
			}

			require.NoError(t, st.Create(ctx, machineSet))
			require.NoError(t, st.Create(ctx, omni.NewMachineSetScaleRequest(id)))
		}

		_, err := safe.StateUpdateWithConflicts(ctx, st, omni.NewMachineSet("switched").Metadata(), func(res *omni.MachineSet) error {
			res.TypedSpec().Value.MachineAllocation = &specs.MachineSetSpec_MachineAllocation{Name: "class", MachineCount: 1}

			return nil
		})
		require.NoError(t, err)

		rtestutils.AssertNoResource[*omni.MachineSetScaleRequest](ctx, t, st, "switched")
		rtestutils.AssertResource(ctx, t, st, "autoscaled", func(*omni.MachineSetScaleRequest, *assert.Assertions) {})
	})
}
