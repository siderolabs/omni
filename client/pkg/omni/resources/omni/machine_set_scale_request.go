// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at http://mozilla.org/MPL/2.0/.

package omni

import (
	"github.com/cosi-project/runtime/pkg/resource"
	"github.com/cosi-project/runtime/pkg/resource/meta"
	"github.com/cosi-project/runtime/pkg/resource/protobuf"
	"github.com/cosi-project/runtime/pkg/resource/typed"

	"github.com/siderolabs/omni/client/api/omni/specs"
	"github.com/siderolabs/omni/client/pkg/omni/resources"
)

// NewMachineSetScaleRequest creates a new MachineSetScaleRequest resource.
//
// The ID of the resource is the ID of the machine set it belongs to.
func NewMachineSetScaleRequest(id resource.ID) *MachineSetScaleRequest {
	return typed.NewResource[MachineSetScaleRequestSpec, MachineSetScaleRequestExtension](
		resource.NewMetadata(resources.DefaultNamespace, MachineSetScaleRequestType, id, resource.VersionUndefined),
		protobuf.NewResourceSpec(&specs.MachineSetScaleRequestSpec{}),
	)
}

// MachineSetScaleRequestType is the type of the MachineSetScaleRequest resource.
//
// tsgen:MachineSetScaleRequestType
const MachineSetScaleRequestType = resource.Type("MachineSetScaleRequests.omni.sidero.dev")

// MachineSetScaleRequest is the machine count the cluster autoscaler requested for a machine set
// with the Auto machine allocation type.
//
// It is written only by the Omni cluster autoscaler API.
type MachineSetScaleRequest = typed.Resource[MachineSetScaleRequestSpec, MachineSetScaleRequestExtension]

// MachineSetScaleRequestSpec wraps specs.MachineSetScaleRequestSpec.
type MachineSetScaleRequestSpec = protobuf.ResourceSpec[specs.MachineSetScaleRequestSpec, *specs.MachineSetScaleRequestSpec]

// MachineSetScaleRequestExtension provides auxiliary methods for MachineSetScaleRequest resource.
type MachineSetScaleRequestExtension struct{}

// ResourceDefinition implements [typed.Extension] interface.
func (MachineSetScaleRequestExtension) ResourceDefinition() meta.ResourceDefinitionSpec {
	return meta.ResourceDefinitionSpec{
		Type:             MachineSetScaleRequestType,
		Aliases:          []resource.Type{},
		DefaultNamespace: resources.DefaultNamespace,
		PrintColumns: []meta.PrintColumn{
			{
				Name:     "Target",
				JSONPath: "{.targetcount}",
			},
		},
	}
}
