// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package omni

import (
	"fmt"

	"github.com/cosi-project/runtime/pkg/controller/generic/cleanup"
	"github.com/cosi-project/runtime/pkg/resource"
	"github.com/cosi-project/runtime/pkg/state"

	"github.com/siderolabs/omni/client/pkg/omni/resources/omni"
	customcleanup "github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/cleanup"
)

// MachineSetController manages MachineSet resource lifecycle.
type MachineSetController = cleanup.Controller[*omni.MachineSet]

// NewMachineSetController returns a new MachineSet controller.
func NewMachineSetController() *MachineSetController {
	return cleanup.NewController(
		cleanup.Settings[*omni.MachineSet]{
			Name: "MachineSetController",
			Handler: cleanup.Combine(
				cleanup.RemoveOutputs[*omni.MachineSetNode](func(machineSet *omni.MachineSet) state.ListOption {
					return state.WithLabelQuery(
						resource.LabelEqual(omni.LabelMachineSet, machineSet.Metadata().ID()),
						// filter machine set nodes created by the MachineSetNode controller
						// they also have no owner, but the controller will clean them up by itself
						resource.LabelExists(omni.LabelManagedByMachineSetNodeController, resource.NotMatches),
					)
				}),
				// the cluster autoscaler scale request has the same ID as the machine set and no owner
				&customcleanup.SameIDHandler[*omni.MachineSet, *omni.MachineSetScaleRequest]{},
				cleanup.RemoveOutputs[*omni.ExtensionsConfiguration](func(machineSet *omni.MachineSet) state.ListOption {
					return state.WithLabelQuery(resource.LabelEqual(omni.LabelMachineSet, machineSet.Metadata().ID()))
				}),
				withFinalizerCheck(cleanup.RemoveOutputs[*omni.ConfigPatch](func(machineSet *omni.MachineSet) state.ListOption {
					clusterName, _ := machineSet.Metadata().Labels().Get(omni.LabelCluster)

					return state.WithLabelQuery(
						resource.LabelEqual(omni.LabelCluster, clusterName),
						resource.LabelEqual(omni.LabelMachineSet, machineSet.Metadata().ID()),
					)
				}), func(machineSet *omni.MachineSet) error {
					_, ok := machineSet.Metadata().Labels().Get(omni.LabelCluster)
					if !ok {
						return fmt.Errorf("machine set doesn't have %q label", omni.LabelCluster)
					}

					return nil
				}),
			),
		},
	)
}
