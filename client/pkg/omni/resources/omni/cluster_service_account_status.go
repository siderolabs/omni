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

// NewClusterServiceAccountStatus creates a new ClusterServiceAccountStatus resource.
func NewClusterServiceAccountStatus(id resource.ID) *ClusterServiceAccountStatus {
	return typed.NewResource[ClusterServiceAccountStatusSpec, ClusterServiceAccountStatusExtension](
		resource.NewMetadata(resources.DefaultNamespace, ClusterServiceAccountStatusType, id, resource.VersionUndefined),
		protobuf.NewResourceSpec(&specs.ClusterServiceAccountStatusSpec{}),
	)
}

// ClusterServiceAccountStatusType is the type of the ClusterServiceAccountStatus resource.
//
// tsgen:ClusterServiceAccountStatusType
const ClusterServiceAccountStatusType = resource.Type("ClusterServiceAccountStatuses.omni.sidero.dev")

// ClusterServiceAccountStatus is the state of the Omni service account created for a ClusterServiceAccount.
//
// It has the same ID as the ClusterServiceAccount.
type ClusterServiceAccountStatus = typed.Resource[ClusterServiceAccountStatusSpec, ClusterServiceAccountStatusExtension]

// ClusterServiceAccountStatusSpec wraps specs.ClusterServiceAccountStatusSpec.
type ClusterServiceAccountStatusSpec = protobuf.ResourceSpec[specs.ClusterServiceAccountStatusSpec, *specs.ClusterServiceAccountStatusSpec]

// ClusterServiceAccountStatusExtension provides auxiliary methods for ClusterServiceAccountStatus resource.
type ClusterServiceAccountStatusExtension struct{}

// ResourceDefinition implements [typed.Extension] interface.
func (ClusterServiceAccountStatusExtension) ResourceDefinition() meta.ResourceDefinitionSpec {
	return meta.ResourceDefinitionSpec{
		Type:             ClusterServiceAccountStatusType,
		Aliases:          []resource.Type{},
		DefaultNamespace: resources.DefaultNamespace,
		PrintColumns: []meta.PrintColumn{
			{Name: "Service Account", JSONPath: "{.serviceaccount}"}, {Name: "Error", JSONPath: "{.error}"},
		},
	}
}
