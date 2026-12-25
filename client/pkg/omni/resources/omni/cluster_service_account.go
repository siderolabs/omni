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

// NewClusterServiceAccount creates a new ClusterServiceAccount resource.
func NewClusterServiceAccount(id resource.ID) *ClusterServiceAccount {
	return typed.NewResource[ClusterServiceAccountSpec, ClusterServiceAccountExtension](
		resource.NewMetadata(resources.DefaultNamespace, ClusterServiceAccountType, id, resource.VersionUndefined),
		protobuf.NewResourceSpec(&specs.ClusterServiceAccountSpec{}),
	)
}

// ClusterServiceAccountType is the type of the ClusterServiceAccount resource.
//
// tsgen:ClusterServiceAccountType
const ClusterServiceAccountType = resource.Type("ClusterServiceAccounts.omni.sidero.dev")

// ClusterServiceAccount is a service account requested by a ServiceAccount.omni.sidero.dev Kubernetes resource of a cluster.
//
// The ID is <cluster>/<namespace>/<name>, it is mirrored from the cluster by Omni.
type ClusterServiceAccount = typed.Resource[ClusterServiceAccountSpec, ClusterServiceAccountExtension]

// ClusterServiceAccountSpec wraps specs.ClusterServiceAccountSpec.
type ClusterServiceAccountSpec = protobuf.ResourceSpec[specs.ClusterServiceAccountSpec, *specs.ClusterServiceAccountSpec]

// ClusterServiceAccountExtension provides auxiliary methods for ClusterServiceAccount resource.
type ClusterServiceAccountExtension struct{}

// ResourceDefinition implements [typed.Extension] interface.
func (ClusterServiceAccountExtension) ResourceDefinition() meta.ResourceDefinitionSpec {
	return meta.ResourceDefinitionSpec{
		Type:             ClusterServiceAccountType,
		Aliases:          []resource.Type{},
		DefaultNamespace: resources.DefaultNamespace,
		PrintColumns: []meta.PrintColumn{
			{Name: "Namespace", JSONPath: "{.namespace}"}, {Name: "Name", JSONPath: "{.name}"}, {Name: "Roles", JSONPath: "{.roles}"},
		},
	}
}
