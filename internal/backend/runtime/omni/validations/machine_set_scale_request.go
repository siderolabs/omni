// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package validations

import (
	"context"
	"errors"
	"fmt"

	"github.com/cosi-project/runtime/pkg/safe"
	"github.com/cosi-project/runtime/pkg/state"
	"github.com/siderolabs/gen/xslices"

	"github.com/siderolabs/omni/client/pkg/omni/resources/infra"
	"github.com/siderolabs/omni/client/pkg/omni/resources/omni"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/validated"
)

// machineSetScaleRequestValidationOptions returns the validation options for the machine set scale request resource.
//
// The scale requests are written by the cluster autoscaler through the resource API, with a service account
// which can write them only in its own cluster. The validations make sure such a caller can only scale
// an autoscaled machine set of that cluster within its bounds, and only remove the machines of that machine set.
func machineSetScaleRequestValidationOptions(st state.State) []validated.StateOption {
	return []validated.StateOption{
		validated.WithCreateValidations(validated.NewCreateValidationForType(func(ctx context.Context, res *omni.MachineSetScaleRequest, _ ...state.CreateOption) error {
			return validateMachineSetScaleRequest(ctx, st, nil, res)
		})),
		validated.WithUpdateValidations(validated.NewUpdateValidationForType(
			func(ctx context.Context, oldRes *omni.MachineSetScaleRequest, newRes *omni.MachineSetScaleRequest, _ ...state.UpdateOption) error {
				return validateMachineSetScaleRequest(ctx, st, oldRes, newRes)
			},
		)),
	}
}

// validateMachineSetScaleRequest validates a new or updated scale request, oldRes is nil on create.
func validateMachineSetScaleRequest(ctx context.Context, st state.State, oldRes, res *omni.MachineSetScaleRequest) error {
	machineSet, err := safe.ReaderGetByID[*omni.MachineSet](ctx, st, res.Metadata().ID())
	if err != nil {
		if state.IsNotFoundError(err) {
			return fmt.Errorf("machine set %q doesn't exist", res.Metadata().ID())
		}

		return err
	}

	allocation := omni.GetMachineAllocation(machineSet)
	if !omni.IsAutoscaled(allocation) || allocation.GetAutoscaling() == nil {
		return fmt.Errorf("machine set %q is not autoscaled", res.Metadata().ID())
	}

	cluster, _ := res.Metadata().Labels().Get(omni.LabelCluster)
	if cluster == "" {
		return fmt.Errorf("label %q must be set", omni.LabelCluster)
	}

	if err = validateClusterLabelMatches(res, machineSet); err != nil {
		return err
	}

	if value, _ := res.Metadata().Labels().Get(omni.LabelMachineSet); value != machineSet.Metadata().ID() {
		return fmt.Errorf("label %q must be %q", omni.LabelMachineSet, machineSet.Metadata().ID())
	}

	spec := res.TypedSpec().Value
	bounds := allocation.GetAutoscaling()

	// the bounds can be changed after the target was set, an unchanged target is clamped by the controllers
	if oldRes == nil || oldRes.TypedSpec().Value.TargetCount != spec.TargetCount {
		if spec.TargetCount < bounds.MinCount || spec.TargetCount > bounds.MaxCount {
			return fmt.Errorf("target count %d is not within the autoscaling bounds [%d, %d] of the machine set %q",
				spec.TargetCount, bounds.MinCount, bounds.MaxCount, machineSet.Metadata().ID())
		}
	}

	if len(spec.DeleteRequestIds) > int(bounds.MaxCount) {
		return fmt.Errorf("at most %d machine requests can be picked for removal", bounds.MaxCount)
	}

	if len(xslices.ToSet(spec.DeleteRequestIds)) != len(spec.DeleteRequestIds) {
		return errors.New("the machine requests picked for removal must be unique")
	}

	var known map[string]struct{}

	if oldRes != nil {
		known = xslices.ToSet(oldRes.TypedSpec().Value.DeleteRequestIds)
	}

	for _, id := range spec.DeleteRequestIds {
		// the requests picked before can be gone already
		if _, ok := known[id]; ok {
			continue
		}

		if err = validateMachineRequestOfMachineSet(ctx, st, id, machineSet.Metadata().ID()); err != nil {
			return err
		}
	}

	return nil
}

func validateMachineRequestOfMachineSet(ctx context.Context, st state.State, id, machineSetID string) error {
	request, err := safe.ReaderGetByID[*infra.MachineRequest](ctx, st, id)
	if err != nil {
		if state.IsNotFoundError(err) {
			return fmt.Errorf("machine request %q doesn't exist", id)
		}

		return err
	}

	if value, _ := request.Metadata().Labels().Get(omni.LabelMachineRequestSet); value != machineSetID {
		return fmt.Errorf("machine request %q doesn't belong to the machine set %q", id, machineSetID)
	}

	return nil
}
