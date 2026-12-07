// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package validations

import (
	"cmp"
	"context"
	"errors"
	"fmt"

	"github.com/cosi-project/runtime/pkg/resource"
	"github.com/cosi-project/runtime/pkg/safe"
	"github.com/cosi-project/runtime/pkg/state"
	machineryconfig "github.com/siderolabs/talos/pkg/machinery/config"

	"github.com/siderolabs/omni/client/api/omni/specs"
	"github.com/siderolabs/omni/client/pkg/omni/resources/omni"
)

// validateClusterKubernetesFeature validates the Kubernetes feature of the cluster.
//
// The feature is immutable: Kubernetes can't be enabled or disabled after the cluster is created.
func validateClusterKubernetesFeature(ctx context.Context, st state.State, oldRes, newRes *omni.Cluster) error {
	if err := validateFeatureState(newRes.TypedSpec().Value.GetFeatures().GetKubernetes()); err != nil {
		return err
	}

	enabled := omni.IsKubernetesEnabled(newRes)

	if oldRes != nil && omni.IsKubernetesEnabled(oldRes) != enabled {
		return errors.New("the Kubernetes feature of the cluster can't be changed after the cluster is created")
	}

	if !omni.IsEtcdEnabled(newRes) && newRes.TypedSpec().Value.GetBackupConfiguration().GetEnabled() {
		return errors.New("etcd backups can't be enabled for a cluster without Kubernetes")
	}

	if enabled {
		return nil
	}

	if _, importing := newRes.Metadata().Annotations().Get(omni.ClusterImportIsInProgress); importing {
		return errors.New("importing a cluster without Kubernetes is not supported yet")
	}

	if newRes.TypedSpec().Value.GetKubernetesVersion() != "" {
		return errors.New("a cluster without Kubernetes can't have a Kubernetes version")
	}

	if newRes.TypedSpec().Value.GetFeatures().GetEnableWorkloadProxy() {
		return errors.New("workload proxy can't be enabled for a cluster without Kubernetes")
	}

	// the feature is immutable and the version contract never goes below the initial one, so it is checked only on create
	if oldRes == nil {
		return validateKubernetesDisabledClusterConfigVersion(ctx, st, newRes)
	}

	return nil
}

// validateFeatureState rejects the values which are not defined in the FeatureState enum.
func validateFeatureState(featureState specs.FeatureState) error {
	if _, ok := specs.FeatureState_name[int32(featureState)]; !ok {
		return fmt.Errorf("unknown feature state %d", featureState)
	}

	return nil
}

func validateKubernetesDisabledTalosVersion(contract string) error {
	versionContract, err := machineryconfig.ParseContractFromVersion(contract)
	if err != nil {
		return fmt.Errorf("failed to parse Talos config contract %q: %w", contract, err)
	}

	if !versionContract.Greater(machineryconfig.TalosVersion1_14) {
		return fmt.Errorf("disabling Kubernetes requires Talos config contract 1.15 or newer, the cluster is on %q", contract)
	}

	return nil
}

// validateKubernetesDisabledClusterConfigVersion checks the version contract of the cluster, the Talos minor when it is not known yet.
//
// A cluster upgraded to Talos 1.15 can still generate configs with an older contract.
func validateKubernetesDisabledClusterConfigVersion(ctx context.Context, st state.State, cluster *omni.Cluster) error {
	contract, err := clusterVersionContract(ctx, st, cluster.Metadata().ID())
	if err != nil {
		return err
	}

	return validateKubernetesDisabledTalosVersion(cmp.Or(contract, cluster.TypedSpec().Value.GetTalosVersion()))
}

// validateMachineSetKubernetesFeature validates the Kubernetes feature of the machine set.
func validateMachineSetKubernetesFeature(ctx context.Context, st state.State, cluster *omni.Cluster, oldRes, newRes *omni.MachineSet) error {
	featureState := newRes.TypedSpec().Value.GetKubernetes()

	if err := validateFeatureState(featureState); err != nil {
		return err
	}

	// a cluster without etcd has nothing to restore from a backup
	if !omni.IsEtcdEnabled(cluster) && newRes.TypedSpec().Value.GetBootstrapSpec() != nil {
		return errors.New("a machine set of a cluster without Kubernetes can't have a bootstrap spec")
	}

	if oldRes != nil && omni.ResolveKubernetes(cluster, oldRes, nil) != omni.ResolveKubernetes(cluster, newRes, nil) {
		return errors.New("the Kubernetes feature of the machine set can't be changed after the machine set is created")
	}

	if featureState == specs.FeatureState_FEATURE_STATE_UNSPECIFIED {
		return nil
	}

	clusterEnabled := omni.IsKubernetesEnabled(cluster)

	switch featureState { //nolint:exhaustive // the unspecified state is handled above
	case specs.FeatureState_FEATURE_STATE_ENABLED:
		if !clusterEnabled {
			return errors.New("Kubernetes can't be enabled for a machine set when it is disabled for the cluster") //nolint:staticcheck
		}
	case specs.FeatureState_FEATURE_STATE_DISABLED:
		if isControlPlaneMachineSet(newRes) && clusterEnabled {
			return errors.New("Kubernetes can't be disabled for the control plane machine set of a cluster with Kubernetes") //nolint:staticcheck
		}
	}

	if oldRes == nil && featureState == specs.FeatureState_FEATURE_STATE_DISABLED {
		return validateKubernetesDisabledClusterConfigVersion(ctx, st, cluster)
	}

	return nil
}

// validateMachineSetNodeKubernetesFeature validates the Kubernetes feature of the machine set node.
func validateMachineSetNodeKubernetesFeature(ctx context.Context, st state.State, cluster *omni.Cluster, machineSet *omni.MachineSet, oldRes, newRes *omni.MachineSetNode) error {
	featureState := newRes.TypedSpec().Value.GetKubernetes()

	if err := validateFeatureState(featureState); err != nil {
		return err
	}

	if oldRes != nil && omni.ResolveKubernetes(cluster, machineSet, oldRes) != omni.ResolveKubernetes(cluster, machineSet, newRes) {
		return errors.New("the Kubernetes feature of the machine can't be changed after the machine is added to the cluster")
	}

	if featureState == specs.FeatureState_FEATURE_STATE_UNSPECIFIED {
		return nil
	}

	parentEnabled := omni.ResolveKubernetes(cluster, machineSet, nil)

	switch featureState { //nolint:exhaustive // the unspecified state is handled above
	case specs.FeatureState_FEATURE_STATE_ENABLED:
		if !parentEnabled {
			return errors.New("Kubernetes can't be enabled for a machine when it is disabled for its machine set or cluster") //nolint:staticcheck
		}
	case specs.FeatureState_FEATURE_STATE_DISABLED:
		if isControlPlaneMachineSet(machineSet) && omni.IsKubernetesEnabled(cluster) {
			return errors.New("Kubernetes can't be disabled for a control plane machine of a cluster with Kubernetes") //nolint:staticcheck
		}
	}

	if oldRes == nil && featureState == specs.FeatureState_FEATURE_STATE_DISABLED {
		return validateKubernetesDisabledClusterConfigVersion(ctx, st, cluster)
	}

	return nil
}

// validateMachineSetNodeMatchesClusterMachine checks that a machine set node created again for a machine which is still in the cluster keeps its Kubernetes feature.
//
// The cluster machine stays while it waits for the teardown, so the node can be created again before it is gone,
// e.g. when the machine removal is canceled. The cluster machine is marked once, when it is created, so the feature can't change.
func validateMachineSetNodeMatchesClusterMachine(ctx context.Context, st state.State, cluster *omni.Cluster, machineSet *omni.MachineSet, res *omni.MachineSetNode) error {
	clusterMachine, err := safe.StateGetByID[*omni.ClusterMachine](ctx, st, res.Metadata().ID())
	if err != nil {
		if state.IsNotFoundError(err) {
			return nil
		}

		return err
	}

	if clusterName, _ := clusterMachine.Metadata().Labels().Get(omni.LabelCluster); clusterName != cluster.Metadata().ID() {
		return nil
	}

	runsKubernetes := omni.RunsKubernetes(clusterMachine)
	resolved := omni.ResolveKubernetes(cluster, machineSet, res)

	if runsKubernetes != resolved {
		return fmt.Errorf("the machine %q is still in the cluster with Kubernetes %s, it can't be added back with Kubernetes %s",
			res.Metadata().ID(), enabledString(runsKubernetes), enabledString(resolved))
	}

	return nil
}

func enabledString(enabled bool) string {
	if enabled {
		return "enabled"
	}

	return "disabled"
}

// validateClusterRunsKubernetes returns an error if the cluster the resource belongs to has Kubernetes disabled.
//
// A missing cluster is not an error: the resources can be created before the cluster.
func validateClusterRunsKubernetes(ctx context.Context, st state.State, clusterName resource.ID, what string) error {
	return validateClusterFeature(ctx, st, clusterName, what, omni.IsKubernetesEnabled)
}

// validateClusterRunsEtcd returns an error if the cluster the resource belongs to has etcd disabled.
//
// A missing cluster is not an error: the resources can be created before the cluster.
func validateClusterRunsEtcd(ctx context.Context, st state.State, clusterName resource.ID, what string) error {
	return validateClusterFeature(ctx, st, clusterName, what, omni.IsEtcdEnabled)
}

// validateClusterFeature returns an error if the cluster the resource belongs to doesn't have the feature enabled.
//
// The feature is disabled through disabling Kubernetes, so the error says so.
func validateClusterFeature(ctx context.Context, st state.State, clusterName resource.ID, what string, enabled func(*omni.Cluster) bool) error {
	if clusterName == "" {
		return nil
	}

	cluster, err := safe.StateGetByID[*omni.Cluster](ctx, st, clusterName)
	if err != nil {
		if state.IsNotFoundError(err) {
			return nil
		}

		return err
	}

	if !enabled(cluster) {
		return fmt.Errorf("%s can't be used with the cluster %q: Kubernetes is disabled for the cluster", what, clusterName)
	}

	return nil
}

func isControlPlaneMachineSet(machineSet *omni.MachineSet) bool {
	if machineSet == nil {
		return false
	}

	_, isControlPlane := machineSet.Metadata().Labels().Get(omni.LabelControlPlaneRole)

	return isControlPlane
}
