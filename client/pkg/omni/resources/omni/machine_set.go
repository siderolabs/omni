// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at http://mozilla.org/MPL/2.0/.

package omni

import (
	"fmt"

	"github.com/cosi-project/runtime/pkg/resource"
	"github.com/cosi-project/runtime/pkg/resource/meta"
	"github.com/cosi-project/runtime/pkg/resource/protobuf"
	"github.com/cosi-project/runtime/pkg/resource/typed"

	"github.com/siderolabs/omni/client/api/omni/specs"
	"github.com/siderolabs/omni/client/pkg/omni/resources"
)

// ControlPlanesIDSuffix is the suffix for the MachineSet control planes of a cluster.
//
// tsgen:ControlPlanesIDSuffix
const ControlPlanesIDSuffix = "control-planes"

// DefaultWorkersIDSuffix is the suffix for the MachineSet workers of a cluster.
//
// tsgen:DefaultWorkersIDSuffix
const DefaultWorkersIDSuffix = "workers"

// ControlPlanesResourceID returns the name for the MachineSet control planes of a cluster.
func ControlPlanesResourceID(clusterName string) string {
	return fmt.Sprintf("%s-%s", clusterName, ControlPlanesIDSuffix)
}

// WorkersResourceID returns the name for the default MachineSet workers of a cluster.
func WorkersResourceID(clusterName string) string {
	return fmt.Sprintf("%s-%s", clusterName, DefaultWorkersIDSuffix)
}

// AdditionalWorkersResourceID returns the name for the additional MachineSet workers of a cluster.
func AdditionalWorkersResourceID(clusterName, name string) string {
	return fmt.Sprintf("%s-%s", clusterName, name)
}

// NewMachineSet creates new MachineSet resource.
func NewMachineSet(id resource.ID) *MachineSet {
	return typed.NewResource[MachineSetSpec, MachineSetExtension](
		resource.NewMetadata(resources.DefaultNamespace, MachineSetType, id, resource.VersionUndefined),
		protobuf.NewResourceSpec(&specs.MachineSetSpec{}),
	)
}

const (
	// MachineSetType is the type of the MachineSet resource.
	// tsgen:MachineSetType
	MachineSetType = resource.Type("MachineSets.omni.sidero.dev")
)

// MachineSet describes machine set resource.
type MachineSet = typed.Resource[MachineSetSpec, MachineSetExtension]

// MachineSetSpec wraps specs.MachineSetSpec.
type MachineSetSpec = protobuf.ResourceSpec[specs.MachineSetSpec, *specs.MachineSetSpec]

// MachineSetExtension provides auxiliary methods for MachineSet resource.
type MachineSetExtension struct{}

// ResourceDefinition implements [typed.Extension] interface.
func (MachineSetExtension) ResourceDefinition() meta.ResourceDefinitionSpec {
	return meta.ResourceDefinitionSpec{
		Type:             MachineSetType,
		Aliases:          []resource.Type{},
		DefaultNamespace: resources.DefaultNamespace,
		PrintColumns:     []meta.PrintColumn{},
	}
}

// GetMachineAllocation from the machine set resource.
func GetMachineAllocation(res *MachineSet) *specs.MachineSetSpec_MachineAllocation {
	if res.TypedSpec().Value.MachineClass != nil { //nolint:staticcheck
		return res.TypedSpec().Value.MachineClass //nolint:staticcheck
	}

	if res.TypedSpec().Value.MachineAllocation != nil {
		return res.TypedSpec().Value.MachineAllocation
	}

	return nil
}

// AutoscalerProviderIDPrefix is the prefix of the Kubernetes node provider ID of the machines in the autoscaled machine sets.
//
// The provider ID is omni://<machine-request-id>, the cluster autoscaler uses it to match the nodes to the machine requests.
const AutoscalerProviderIDPrefix = "omni://"

// IsAutoscaled returns true if the machine allocation lets the cluster autoscaler pick the machine count.
func IsAutoscaled(allocation *specs.MachineSetSpec_MachineAllocation) bool {
	return allocation != nil && allocation.AllocationType == specs.MachineSetSpec_MachineAllocation_Auto
}

// ClampAutoscaledMachineCount clamps the machine count requested by the cluster autoscaler to the autoscaling bounds.
//
// The result is never negative.
func ClampAutoscaledMachineCount(allocation *specs.MachineSetSpec_MachineAllocation, count int32) int32 {
	if allocation != nil && allocation.Autoscaling != nil {
		count = min(max(count, allocation.Autoscaling.MinCount), allocation.Autoscaling.MaxCount)
	}

	return max(count, 0)
}

// GetParallelism returns the parallelism for the machine set based on the update strategy.
func GetParallelism(strategyType specs.MachineSetSpec_UpdateStrategy, strategy *specs.MachineSetSpec_UpdateStrategyConfig, def int) int {
	if strategyType == specs.MachineSetSpec_Rolling {
		if strategy == nil || strategy.Rolling == nil {
			return def
		}

		return int(strategy.Rolling.MaxParallelism)
	}

	return def
}
