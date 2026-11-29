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
	"github.com/cosi-project/runtime/pkg/state"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/siderolabs/omni/client/api/omni/specs"
	"github.com/siderolabs/omni/client/pkg/omni/resources/omni"
	omnictrl "github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/omni"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/testutils"
)

func setSnapshotBootID(ctx context.Context, t *testing.T, st state.State, machineID, bootID string) {
	t.Helper()

	require.NoError(t, safe.StateModify(ctx, st, omni.NewMachineStatusSnapshot(machineID), func(res *omni.MachineStatusSnapshot) error {
		res.TypedSpec().Value.BootId = bootID

		return nil
	}))
}

func withRebootStatusController(ctx context.Context, t *testing.T, opts testutils.TestOptions, test testutils.TestFunc) {
	testutils.WithRuntime(ctx, t, opts,
		func(_ context.Context, testContext testutils.TestContext) {
			require.NoError(t, testContext.Runtime.RegisterQController(omnictrl.NewMachineRebootStatusController()))
		},
		test,
	)
}

func TestMachineRebootStatusController(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	t.Cleanup(cancel)

	withRebootStatusController(ctx, t, testutils.TestOptions{}, func(ctx context.Context, testContext testutils.TestContext) {
		st := testContext.State

		const machineID = "machine-1"

		// a machine without a boot ID has a status, but it is not tracked yet
		setSnapshotBootID(ctx, t, st, machineID, "")

		rtestutils.AssertResource(ctx, t, st, machineID, func(status *omni.MachineRebootStatus, assertion *assert.Assertions) {
			assertion.Empty(status.TypedSpec().Value.BootId)
			assertion.Zero(status.TypedSpec().Value.RebootCount)
			assertion.Nil(status.TypedSpec().Value.TrackingSince)
			assertion.Nil(status.TypedSpec().Value.LastRebootDetectedAt)
		})

		// the first boot ID starts the tracking, it is not a reboot
		setSnapshotBootID(ctx, t, st, machineID, "boot-1")

		rtestutils.AssertResource(ctx, t, st, machineID, func(status *omni.MachineRebootStatus, assertion *assert.Assertions) {
			assertion.Equal("boot-1", status.TypedSpec().Value.BootId)
			assertion.Zero(status.TypedSpec().Value.RebootCount)
			assertion.NotNil(status.TypedSpec().Value.TrackingSince)
			assertion.Nil(status.TypedSpec().Value.LastRebootDetectedAt)
		})

		// a snapshot change which keeps the boot ID is not a reboot
		require.NoError(t, safe.StateModify(ctx, st, omni.NewMachineStatusSnapshot(machineID), func(res *omni.MachineStatusSnapshot) error {
			res.TypedSpec().Value.PowerStage = specs.MachineStatusSnapshotSpec_POWER_STAGE_POWERING_ON

			return nil
		}))

		// a new boot ID is a reboot
		setSnapshotBootID(ctx, t, st, machineID, "boot-2")

		var firstReboot time.Time

		rtestutils.AssertResource(ctx, t, st, machineID, func(status *omni.MachineRebootStatus, assertion *assert.Assertions) {
			assertion.Equal("boot-2", status.TypedSpec().Value.BootId)
			assertion.EqualValues(1, status.TypedSpec().Value.RebootCount)

			if assertion.NotNil(status.TypedSpec().Value.LastRebootDetectedAt) {
				firstReboot = status.TypedSpec().Value.LastRebootDetectedAt.AsTime()
			}
		})

		// losing the boot ID, e.g. after a downgrade to a Talos version which does not report it, keeps the last one
		setSnapshotBootID(ctx, t, st, machineID, "")
		setSnapshotBootID(ctx, t, st, machineID, "boot-2")

		rtestutils.AssertResource(ctx, t, st, machineID, func(status *omni.MachineRebootStatus, assertion *assert.Assertions) {
			assertion.Equal("boot-2", status.TypedSpec().Value.BootId)
			assertion.EqualValues(1, status.TypedSpec().Value.RebootCount)
		})

		// a boot ID which comes back different after a gap is a reboot
		setSnapshotBootID(ctx, t, st, machineID, "")
		setSnapshotBootID(ctx, t, st, machineID, "boot-3")

		rtestutils.AssertResource(ctx, t, st, machineID, func(status *omni.MachineRebootStatus, assertion *assert.Assertions) {
			assertion.Equal("boot-3", status.TypedSpec().Value.BootId)
			assertion.EqualValues(2, status.TypedSpec().Value.RebootCount)

			if assertion.NotNil(status.TypedSpec().Value.LastRebootDetectedAt) {
				assertion.False(status.TypedSpec().Value.LastRebootDetectedAt.AsTime().Before(firstReboot))
			}
		})

		// a removed machine loses its status, and starts over when it comes back
		rtestutils.Destroy[*omni.MachineStatusSnapshot](ctx, t, st, []string{machineID})

		rtestutils.AssertNoResource[*omni.MachineRebootStatus](ctx, t, st, machineID)

		setSnapshotBootID(ctx, t, st, machineID, "boot-4")

		rtestutils.AssertResource(ctx, t, st, machineID, func(status *omni.MachineRebootStatus, assertion *assert.Assertions) {
			assertion.Equal("boot-4", status.TypedSpec().Value.BootId)
			assertion.Zero(status.TypedSpec().Value.RebootCount)
		})
	})
}

func TestMachineRebootStatusControllerRestart(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	t.Cleanup(cancel)

	const machineID = "machine-1"

	testutils.WithRuntime(ctx, t, testutils.TestOptions{},
		func(ctx context.Context, testContext testutils.TestContext) {
			// the status written before the restart: one reboot seen, and the machine was on boot-2
			status := omni.NewMachineRebootStatus(machineID)
			status.TypedSpec().Value.BootId = "boot-2"
			status.TypedSpec().Value.RebootCount = 1
			status.TypedSpec().Value.TrackingSince = timestamppb.Now()

			require.NoError(t, testContext.State.Create(ctx, status, state.WithCreateOwner(omnictrl.NewMachineRebootStatusController().Name())))

			// the machine rebooted twice while Omni was down: the snapshot only shows the last boot ID
			setSnapshotBootID(ctx, t, testContext.State, machineID, "boot-4")

			require.NoError(t, testContext.Runtime.RegisterQController(omnictrl.NewMachineRebootStatusController()))
		},
		func(ctx context.Context, testContext testutils.TestContext) {
			rtestutils.AssertResource(ctx, t, testContext.State, machineID, func(status *omni.MachineRebootStatus, assertion *assert.Assertions) {
				assertion.Equal("boot-4", status.TypedSpec().Value.BootId)
				assertion.EqualValues(2, status.TypedSpec().Value.RebootCount)
				assertion.NotNil(status.TypedSpec().Value.LastRebootDetectedAt)
			})
		},
	)
}
