// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at http://mozilla.org/MPL/2.0/.

package omni

import (
	"github.com/cosi-project/runtime/pkg/resource"

	"github.com/siderolabs/omni/client/api/omni/specs"
)

// clusterKubernetesState returns the Kubernetes feature state set on the cluster.
func clusterKubernetesState(cluster *Cluster) specs.FeatureState {
	if cluster == nil {
		return specs.FeatureState_FEATURE_STATE_UNSPECIFIED
	}

	return cluster.TypedSpec().Value.GetFeatures().GetKubernetes()
}

// IsKubernetesEnabled returns true if the cluster runs Kubernetes.
//
// Kubernetes is enabled unless it is explicitly disabled.
func IsKubernetesEnabled(cluster *Cluster) bool {
	return clusterKubernetesState(cluster) != specs.FeatureState_FEATURE_STATE_DISABLED
}

// IsEtcdEnabled returns true if the cluster runs etcd.
//
// Talos runs etcd only as a part of the Kubernetes control plane, so etcd is disabled together with Kubernetes.
func IsEtcdEnabled(cluster *Cluster) bool {
	return IsKubernetesEnabled(cluster)
}

// ResolveKubernetes returns true if a machine in the given machine set (and with the given machine set node) runs Kubernetes.
//
// The most specific level which has the feature state set wins. The machine set and the machine set node can be nil.
func ResolveKubernetes(cluster *Cluster, machineSet *MachineSet, machineSetNode *MachineSetNode) bool {
	state := clusterKubernetesState(cluster)

	if machineSet != nil {
		state = resolveFeatureState(state, machineSet.TypedSpec().Value.GetKubernetes())
	}

	if machineSetNode != nil {
		state = resolveFeatureState(state, machineSetNode.TypedSpec().Value.GetKubernetes())
	}

	return state != specs.FeatureState_FEATURE_STATE_DISABLED
}

// ResolveEtcd returns true if a machine in the given machine set (and with the given machine set node) runs etcd.
//
// Talos runs etcd only on the control plane machines, and etcd is disabled together with Kubernetes.
// The machine set node can be nil.
func ResolveEtcd(cluster *Cluster, machineSet *MachineSet, machineSetNode *MachineSetNode) bool {
	if machineSet == nil {
		return false
	}

	_, isControlPlane := machineSet.Metadata().Labels().Get(LabelControlPlaneRole)

	// TODO: etcd follows Kubernetes for now. Replace ResolveKubernetes with a check of the etcd feature flags
	// on the machine set and the machine set node once etcd can be enabled without Kubernetes.
	return isControlPlane && IsEtcdEnabled(cluster) && ResolveKubernetes(cluster, machineSet, machineSetNode)
}

func resolveFeatureState(parent, child specs.FeatureState) specs.FeatureState {
	if child == specs.FeatureState_FEATURE_STATE_UNSPECIFIED {
		return parent
	}

	return child
}

// RunsKubernetes returns true if the resource (ClusterMachine or ClusterMachineStatus) belongs to a machine which runs Kubernetes.
//
// Kubernetes runs unless the machine is explicitly marked with the LabelNoKubernetes label.
func RunsKubernetes(res resource.Resource) bool {
	_, noKubernetes := res.Metadata().Labels().Get(LabelNoKubernetes)

	return !noKubernetes
}

// RunsEtcd returns true if the resource (ClusterMachine or ClusterMachineStatus) belongs to a machine which runs etcd.
//
// Talos runs etcd only on the control plane machines, and etcd is disabled together with Kubernetes.
func RunsEtcd(res resource.Resource) bool {
	_, isControlPlane := res.Metadata().Labels().Get(LabelControlPlaneRole)

	return isControlPlane && RunsKubernetes(res)
}
