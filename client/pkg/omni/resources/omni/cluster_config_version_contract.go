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

// NewClusterConfigVersionContract creates a new ClusterConfigVersionContract resource.
func NewClusterConfigVersionContract(id resource.ID) *ClusterConfigVersionContract {
	return typed.NewResource[ClusterConfigVersionContractSpec, ClusterConfigVersionContractExtension](
		resource.NewMetadata(resources.DefaultNamespace, ClusterConfigVersionContractType, id, resource.VersionUndefined),
		protobuf.NewResourceSpec(&specs.ClusterConfigVersionContractSpec{}),
	)
}

// ClusterConfigVersionContractType is the type of the ClusterConfigVersionContract resource.
//
// tsgen:ClusterConfigVersionContractType
const ClusterConfigVersionContractType = resource.Type("ClusterConfigVersionContracts.omni.sidero.dev")

// ClusterConfigVersionContract is the version contract the user sets for the configs of the cluster with the same ID.
//
// It is kept apart from the Cluster, so that the clients which do not know it never reset it.
type ClusterConfigVersionContract = typed.Resource[ClusterConfigVersionContractSpec, ClusterConfigVersionContractExtension]

// ClusterConfigVersionContractSpec wraps specs.ClusterConfigVersionContractSpec.
type ClusterConfigVersionContractSpec = protobuf.ResourceSpec[specs.ClusterConfigVersionContractSpec, *specs.ClusterConfigVersionContractSpec]

// ClusterConfigVersionContractExtension provides auxiliary methods for ClusterConfigVersionContract resource.
type ClusterConfigVersionContractExtension struct{}

// ResourceDefinition implements [typed.Extension] interface.
func (ClusterConfigVersionContractExtension) ResourceDefinition() meta.ResourceDefinitionSpec {
	return meta.ResourceDefinitionSpec{
		Type:             ClusterConfigVersionContractType,
		Aliases:          []resource.Type{},
		DefaultNamespace: resources.DefaultNamespace,
		PrintColumns: []meta.PrintColumn{
			{
				Name:     "Version",
				JSONPath: "{.version}",
			},
		},
	}
}
