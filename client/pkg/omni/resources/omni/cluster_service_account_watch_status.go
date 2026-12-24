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

// NewClusterServiceAccountWatchStatus creates a new ClusterServiceAccountWatchStatus resource.
func NewClusterServiceAccountWatchStatus(id resource.ID) *ClusterServiceAccountWatchStatus {
	return typed.NewResource[ClusterServiceAccountWatchStatusSpec, ClusterServiceAccountWatchStatusExtension](
		resource.NewMetadata(resources.DefaultNamespace, ClusterServiceAccountWatchStatusType, id, resource.VersionUndefined),
		protobuf.NewResourceSpec(&specs.ClusterServiceAccountWatchStatusSpec{}),
	)
}

// ClusterServiceAccountWatchStatusType is the type of the ClusterServiceAccountWatchStatus resource.
//
// tsgen:ClusterServiceAccountWatchStatusType
const ClusterServiceAccountWatchStatusType = resource.Type("ClusterServiceAccountWatchStatuses.omni.sidero.dev")

// ClusterServiceAccountWatchStatus is the state of the watch of the ServiceAccount.omni.sidero.dev Kubernetes resources of a cluster.
//
// It has the same ID as the cluster.
type ClusterServiceAccountWatchStatus = typed.Resource[ClusterServiceAccountWatchStatusSpec, ClusterServiceAccountWatchStatusExtension]

// ClusterServiceAccountWatchStatusSpec wraps specs.ClusterServiceAccountWatchStatusSpec.
type ClusterServiceAccountWatchStatusSpec = protobuf.ResourceSpec[specs.ClusterServiceAccountWatchStatusSpec, *specs.ClusterServiceAccountWatchStatusSpec]

// ClusterServiceAccountWatchStatusExtension provides auxiliary methods for ClusterServiceAccountWatchStatus resource.
type ClusterServiceAccountWatchStatusExtension struct{}

// ResourceDefinition implements [typed.Extension] interface.
func (ClusterServiceAccountWatchStatusExtension) ResourceDefinition() meta.ResourceDefinitionSpec {
	return meta.ResourceDefinitionSpec{
		Type:             ClusterServiceAccountWatchStatusType,
		Aliases:          []resource.Type{},
		DefaultNamespace: resources.DefaultNamespace,
		PrintColumns: []meta.PrintColumn{
			{Name: "Watching", JSONPath: "{.watching}"},
			{Name: "Error", JSONPath: "{.error}"},
		},
	}
}
