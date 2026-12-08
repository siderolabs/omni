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

// NewClusterSecretsStatus creates a new ClusterSecretsStatus resource.
func NewClusterSecretsStatus(id resource.ID) *ClusterSecretsStatus {
	return typed.NewResource[ClusterSecretsStatusSpec, ClusterSecretsStatusExtension](
		resource.NewMetadata(resources.DefaultNamespace, ClusterSecretsStatusType, id, resource.VersionUndefined),
		protobuf.NewResourceSpec(&specs.ClusterSecretsStatusSpec{}),
	)
}

// ClusterSecretsStatusType is the type of ClusterSecretsStatus resource.
//
// tsgen:ClusterSecretsStatusType
const ClusterSecretsStatusType = resource.Type("ClusterSecretsStatuses.omni.sidero.dev")

// ClusterSecretsStatus resource describes the key types and the CA expiry of the cluster secrets.
type ClusterSecretsStatus = typed.Resource[ClusterSecretsStatusSpec, ClusterSecretsStatusExtension]

// ClusterSecretsStatusSpec wraps specs.ClusterSecretsStatusSpec.
type ClusterSecretsStatusSpec = protobuf.ResourceSpec[specs.ClusterSecretsStatusSpec, *specs.ClusterSecretsStatusSpec]

// ClusterSecretsStatusExtension provides auxiliary methods for ClusterSecretsStatus resource.
type ClusterSecretsStatusExtension struct{}

// ResourceDefinition implements [typed.Extension] interface.
func (ClusterSecretsStatusExtension) ResourceDefinition() meta.ResourceDefinitionSpec {
	return meta.ResourceDefinitionSpec{
		Type:             ClusterSecretsStatusType,
		Aliases:          []resource.Type{},
		DefaultNamespace: resources.DefaultNamespace,
		PrintColumns:     []meta.PrintColumn{},
	}
}
