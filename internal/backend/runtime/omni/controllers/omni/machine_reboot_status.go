// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package omni

import (
	"context"

	"github.com/cosi-project/runtime/pkg/controller"
	"github.com/cosi-project/runtime/pkg/controller/generic/qtransform"
	"go.uber.org/zap"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/siderolabs/omni/client/pkg/omni/resources/omni"
)

// MachineRebootStatusController counts the reboots of each machine by watching the boot ID in its omni.MachineStatusSnapshot.
type MachineRebootStatusController = qtransform.QController[*omni.MachineStatusSnapshot, *omni.MachineRebootStatus]

// NewMachineRebootStatusController creates a new MachineRebootStatusController.
func NewMachineRebootStatusController() *MachineRebootStatusController {
	return qtransform.NewQController(
		qtransform.Settings[*omni.MachineStatusSnapshot, *omni.MachineRebootStatus]{
			Name: "MachineRebootStatusController",
			MapMetadataFunc: func(snapshot *omni.MachineStatusSnapshot) *omni.MachineRebootStatus {
				return omni.NewMachineRebootStatus(snapshot.Metadata().ID())
			},
			UnmapMetadataFunc: func(status *omni.MachineRebootStatus) *omni.MachineStatusSnapshot {
				return omni.NewMachineStatusSnapshot(status.Metadata().ID())
			},
			TransformFunc: func(_ context.Context, _ controller.Reader, _ *zap.Logger, snapshot *omni.MachineStatusSnapshot, status *omni.MachineRebootStatus) error {
				updateRebootStatus(status, snapshot.TypedSpec().Value.BootId)

				return nil
			},
		},
	)
}

func updateRebootStatus(status *omni.MachineRebootStatus, bootID string) {
	spec := status.TypedSpec().Value

	switch {
	case bootID == "":
		// the boot ID is not known: the machine runs a Talos version which does not report it, or it is not read yet
	case spec.BootId == "":
		// the first boot ID seen is where the tracking starts, it is not a reboot
		spec.BootId = bootID
		spec.TrackingSince = timestamppb.Now()
	case spec.BootId != bootID:
		spec.BootId = bootID
		spec.RebootCount++
		spec.LastRebootDetectedAt = timestamppb.Now()
	}
}
