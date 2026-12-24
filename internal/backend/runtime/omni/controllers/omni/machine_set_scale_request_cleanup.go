// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package omni

import (
	"context"
	"fmt"

	"github.com/cosi-project/runtime/pkg/controller"
	"github.com/cosi-project/runtime/pkg/controller/generic"
	"github.com/cosi-project/runtime/pkg/resource"
	"github.com/cosi-project/runtime/pkg/state"
	"github.com/siderolabs/gen/optional"
	"go.uber.org/zap"

	"github.com/siderolabs/omni/client/pkg/cosi/helpers"
	"github.com/siderolabs/omni/client/pkg/omni/resources"
	"github.com/siderolabs/omni/client/pkg/omni/resources/omni"
)

// MachineSetScaleRequestCleanupControllerName is the name of the MachineSetScaleRequestCleanupController.
const MachineSetScaleRequestCleanupControllerName = "MachineSetScaleRequestCleanupController"

// MachineSetScaleRequestCleanupController removes the scale request of a machine set which is no longer autoscaled,
// so an outdated request is not applied if the machine set becomes autoscaled again.
//
// The scale request of a destroyed machine set is removed by the MachineSetController.
type MachineSetScaleRequestCleanupController struct {
	generic.NamedController
}

// NewMachineSetScaleRequestCleanupController creates a new MachineSetScaleRequestCleanupController.
func NewMachineSetScaleRequestCleanupController() *MachineSetScaleRequestCleanupController {
	return &MachineSetScaleRequestCleanupController{
		ControllerName: MachineSetScaleRequestCleanupControllerName,
	}
}

// Settings implements controller.QController interface.
func (ctrl *MachineSetScaleRequestCleanupController) Settings() controller.QSettings {
	return controller.QSettings{
		Inputs: []controller.Input{
			{
				Namespace: resources.DefaultNamespace,
				Type:      omni.MachineSetType,
				Kind:      controller.InputQPrimary,
			},
			{
				Namespace: resources.DefaultNamespace,
				Type:      omni.MachineSetScaleRequestType,
				Kind:      controller.InputQMapped,
			},
		},
		Outputs: []controller.Output{
			{
				Type: omni.MachineSetScaleRequestType,
				Kind: controller.OutputShared,
			},
		},
		Concurrency: optional.Some(uint(4)),
	}
}

// MapInput implements controller.QController interface.
func (ctrl *MachineSetScaleRequestCleanupController) MapInput(_ context.Context, _ *zap.Logger, _ controller.QRuntime,
	ptr controller.ReducedResourceMetadata,
) ([]resource.Pointer, error) {
	if ptr.Type() != omni.MachineSetScaleRequestType {
		return nil, fmt.Errorf("unexpected resource type %q", ptr.Type())
	}

	return []resource.Pointer{omni.NewMachineSet(ptr.ID()).Metadata()}, nil
}

// Reconcile implements controller.QController interface.
func (ctrl *MachineSetScaleRequestCleanupController) Reconcile(ctx context.Context, logger *zap.Logger, r controller.QRuntime, ptr resource.Pointer) error {
	// a cached machine set can be older than its scale request: if it has just become autoscaled, the new request would be removed
	res, err := r.GetUncached(ctx, ptr)
	if err != nil {
		if state.IsNotFoundError(err) {
			return nil
		}

		return err
	}

	machineSet, ok := res.(*omni.MachineSet)
	if !ok {
		return fmt.Errorf("unexpected resource %T", res)
	}

	if machineSet.Metadata().Phase() != resource.PhaseRunning || omni.IsAutoscaled(omni.GetMachineAllocation(machineSet)) {
		return nil
	}

	scaleRequest := omni.NewMachineSetScaleRequest(machineSet.Metadata().ID()).Metadata()

	if _, err = r.Get(ctx, scaleRequest); err != nil {
		if state.IsNotFoundError(err) {
			return nil
		}

		return err
	}

	destroyed, err := helpers.TeardownAndDestroy(ctx, r, scaleRequest, controller.WithOwner(""))
	if err != nil {
		return err
	}

	if destroyed {
		logger.Info("removed the scale request of the machine set which is not autoscaled", zap.String("machine_set", machineSet.Metadata().ID()))
	}

	return nil
}
