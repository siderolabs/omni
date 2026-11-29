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

// NewMachineRebootStatus creates new MachineRebootStatus state.
func NewMachineRebootStatus(id string) *MachineRebootStatus {
	return typed.NewResource[MachineRebootStatusSpec, MachineRebootStatusExtension](
		resource.NewMetadata(resources.DefaultNamespace, MachineRebootStatusType, id, resource.VersionUndefined),
		protobuf.NewResourceSpec(&specs.MachineRebootStatusSpec{}),
	)
}

// MachineRebootStatusType is the type of MachineRebootStatus resource.
//
// tsgen:MachineRebootStatusType
const MachineRebootStatusType = resource.Type("MachineRebootStatuses.omni.sidero.dev")

// MachineRebootStatus resource counts the reboots of a machine.
//
// MachineRebootStatus resource ID is a Machine UUID.
type MachineRebootStatus = typed.Resource[MachineRebootStatusSpec, MachineRebootStatusExtension]

// MachineRebootStatusSpec wraps specs.MachineRebootStatusSpec.
type MachineRebootStatusSpec = protobuf.ResourceSpec[specs.MachineRebootStatusSpec, *specs.MachineRebootStatusSpec]

// MachineRebootStatusExtension provides auxiliary methods for MachineRebootStatus resource.
type MachineRebootStatusExtension struct{}

// ResourceDefinition implements [typed.Extension] interface.
func (MachineRebootStatusExtension) ResourceDefinition() meta.ResourceDefinitionSpec {
	return meta.ResourceDefinitionSpec{
		Type:             MachineRebootStatusType,
		Aliases:          []resource.Type{},
		DefaultNamespace: resources.DefaultNamespace,
		PrintColumns: []meta.PrintColumn{
			{
				Name:     "Reboots",
				JSONPath: "{.rebootcount}",
			},
			{
				Name:     "Last Reboot",
				JSONPath: "{.lastrebootdetectedat}",
			},
		},
	}
}
