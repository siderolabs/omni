// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at http://mozilla.org/MPL/2.0/.

package template

import (
	"cmp"
	"fmt"
	"slices"

	"github.com/cosi-project/runtime/pkg/resource"

	"github.com/siderolabs/omni/client/pkg/omni/resources/omni"
)

// Canonical order of resources in the generated list.
var canonicalResourceOrder = map[resource.Type]int{
	// the version contract a cluster is created with must exist before the cluster
	omni.ClusterConfigVersionContractType: 1,
	omni.ClusterType:                      2,
	omni.ExtensionsConfigurationType:      3,
	omni.ConfigPatchType:                  4,
	// the install disk selection must be committed before the MachineSetNode makes the machine installable
	omni.MachineInstallDiskConfigType: 5,
	omni.KubernetesManifestGroupType:  6,
	omni.KubernetesHealthCheckType:    7,
	omni.MachineSetType:               8,
	omni.MachineSetNodeType:           9,
	omni.KernelArgsType:               10,
}

func sortResources[T any](s []T, mapper func(T) resource.Metadata) {
	slices.SortStableFunc(s, func(a, b T) int {
		orderI := canonicalResourceOrder[mapper(a).Type()]
		orderJ := canonicalResourceOrder[mapper(b).Type()]

		if orderI == 0 {
			panic(fmt.Sprintf("unknown resource type %q", mapper(a).Type()))
		}

		if orderJ == 0 {
			panic(fmt.Sprintf("unknown resource type %q", mapper(b).Type()))
		}

		return cmp.Compare(orderI, orderJ)
	})
}
