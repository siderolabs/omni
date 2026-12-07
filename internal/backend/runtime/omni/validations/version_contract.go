// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package validations

import (
	"context"
	"errors"
	"fmt"

	"github.com/blang/semver/v4"
	"github.com/cosi-project/runtime/pkg/resource"
	"github.com/cosi-project/runtime/pkg/safe"
	"github.com/cosi-project/runtime/pkg/state"
	machineryconfig "github.com/siderolabs/talos/pkg/machinery/config"

	"github.com/siderolabs/omni/client/api/omni/specs"
	"github.com/siderolabs/omni/client/pkg/constants"
	"github.com/siderolabs/omni/client/pkg/omni/resources/omni"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/validated"
)

// minInitialVersionContract is the oldest initial version contract a cluster can be created with or bumped from.
//
// The secrets bundle of the older contracts has only the AES-CBC etcd encryption secret, which the newer contracts do not use.
var minInitialVersionContract = machineryconfig.TalosVersion1_3

func clusterConfigVersionContractValidationOptions(st state.State) []validated.StateOption {
	return []validated.StateOption{
		validated.WithCreateValidations(validated.NewCreateValidationForType(func(ctx context.Context, res *omni.ClusterConfigVersionContract, _ ...state.CreateOption) error {
			if _, err := parseVersionContract(res.TypedSpec().Value.Version); err != nil {
				return err
			}

			return validateVersionContract(ctx, st, res.Metadata().ID(), "", res.TypedSpec().Value.Version)
		})),
		validated.WithUpdateValidations(validated.NewUpdateValidationForType(
			func(ctx context.Context, existingRes, newRes *omni.ClusterConfigVersionContract, _ ...state.UpdateOption) error {
				if existingRes == nil || newRes.Metadata().Phase() == resource.PhaseTearingDown {
					return nil
				}

				if _, err := parseVersionContract(newRes.TypedSpec().Value.Version); err != nil {
					return err
				}

				return validateVersionContract(ctx, st, newRes.Metadata().ID(), existingRes.TypedSpec().Value.Version, newRes.TypedSpec().Value.Version)
			},
		)),
		validated.WithDestroyValidations(validated.NewDestroyValidationForType(
			func(ctx context.Context, _ resource.Pointer, res *omni.ClusterConfigVersionContract, _ ...state.DestroyOption) error {
				if res == nil {
					return nil
				}

				return validateVersionContract(ctx, st, res.Metadata().ID(), res.TypedSpec().Value.Version, "")
			},
		)),
	}
}

// validateVersionContract checks a change of the version contract set for the cluster, an empty value is a destroy back to the initial version contract.
//
//nolint:gocognit,gocyclo,cyclop
func validateVersionContract(ctx context.Context, st state.State, clusterID resource.ID, existing, value string) error {
	if existing == value {
		return nil
	}

	var contract *machineryconfig.VersionContract

	if value != "" {
		var err error

		if contract, err = parseVersionContract(value); err != nil {
			return err
		}
	}

	cluster, err := safe.StateGetByID[*omni.Cluster](ctx, st, clusterID)
	if err != nil {
		if !state.IsNotFoundError(err) {
			return err
		}

		// the version contract is created before its cluster, the cluster create validation checks it against the Talos version
		if value != "" && minInitialVersionContract.Greater(contract) {
			return fmt.Errorf("the Talos config contract cannot be older than %q", minInitialVersionContract)
		}

		return nil
	}

	if cluster.Metadata().Phase() == resource.PhaseTearingDown {
		return nil
	}

	initialVersion, err := initialConfigVersion(ctx, st, clusterID)
	if err != nil {
		return err
	}

	if initialVersion == "" {
		return errors.New("the initial Talos config contract of the cluster is not known yet")
	}

	initialContract, err := machineryconfig.ParseContractFromVersion(initialVersion)
	if err != nil {
		return fmt.Errorf("invalid initial Talos config contract %q: %w", initialVersion, err)
	}

	if minInitialVersionContract.Greater(initialContract) {
		return fmt.Errorf("the Talos config contract of clusters created before Talos %d.%d cannot be changed", minInitialVersionContract.Major, minInitialVersionContract.Minor)
	}

	if value == "" {
		contract = initialContract
	}

	talosVersion, err := semver.ParseTolerant(cluster.TypedSpec().Value.TalosVersion)
	if err != nil {
		return fmt.Errorf("invalid talos version %q: %w", cluster.TypedSpec().Value.TalosVersion, err)
	}

	if talosVersion.LT(semver.MustParse(constants.MinTalosVersion)) {
		return fmt.Errorf("the Talos config contract cannot be changed while the cluster runs Talos older than %s", constants.MinTalosVersion)
	}

	if initialContract.Greater(contract) {
		return fmt.Errorf("the Talos config contract cannot be older than the initial config contract %q", initialContract)
	}

	if err = validateNotNewerThanTalos(contract, cluster.TypedSpec().Value.TalosVersion); err != nil {
		return err
	}

	if cluster.TypedSpec().Value.GetFeatures().GetDisablePublicDiscoveryService() && !contract.DiscoveryServiceMultidocConfig() {
		return errors.New("the public discovery service can only be configured for clusters on Talos config contract 1.14 or newer")
	}

	if err = validateKubernetesDisabledMachinesContract(ctx, st, clusterID, contract); err != nil {
		return err
	}

	// refused during a Talos upgrade, so every machine runs the Talos version of the cluster
	inProgress, err := talosUpgradeInProgress(ctx, st, cluster)
	if err != nil {
		return err
	}

	if inProgress {
		return errors.New("the Talos config contract cannot be changed while a Talos upgrade is in progress")
	}

	if inProgress, err = kubernetesUpgradeInProgress(ctx, st, cluster); err != nil {
		return err
	}

	if inProgress {
		return errors.New("the Talos config contract cannot be changed while a Kubernetes upgrade is in progress")
	}

	// a locked cluster applies nothing, the dry runs show what the unlock would do
	if _, locked := cluster.Metadata().Annotations().Get(omni.ClusterLocked); locked {
		return nil
	}

	clusterStatus, err := safe.StateGetByID[*omni.ClusterStatus](ctx, st, clusterID)
	if err != nil {
		if state.IsNotFoundError(err) {
			return errors.New("the Talos config contract cannot be changed before the cluster is ready")
		}

		return err
	}

	if !clusterStatus.TypedSpec().Value.Ready {
		return errors.New("the Talos config contract of an unlocked cluster can only be changed while the cluster is ready, lock the cluster to change it anyway")
	}

	pendingUpdates, err := safe.StateListAll[*omni.MachinePendingUpdates](ctx, st, state.WithLabelQuery(resource.LabelEqual(omni.LabelCluster, clusterID)))
	if err != nil {
		return err
	}

	if pendingUpdates.Len() > 0 {
		return errors.New("the Talos config contract of an unlocked cluster can only be changed while no machine has pending updates, lock the cluster to change it anyway")
	}

	return nil
}

// validateVersionContractOnCreate checks the version contract a new cluster is created with, which becomes its initial version contract.
func validateVersionContractOnCreate(ctx context.Context, st state.State, cluster *omni.Cluster) error {
	value, err := userVersionContract(ctx, st, cluster.Metadata().ID())
	if err != nil || value == "" {
		return err
	}

	contract, err := parseVersionContract(value)
	if err != nil {
		return err
	}

	if importVersion, importing := omni.GetImportInitialVersion(cluster, omni.ClusterImportInitialTalosVersion); importing {
		initialContract, parseErr := machineryconfig.ParseContractFromVersion(importVersion)
		if parseErr != nil {
			return fmt.Errorf("invalid initial talos version %q: %w", importVersion, parseErr)
		}

		if contract.String() != initialContract.String() {
			return fmt.Errorf("the Talos config contract of an imported cluster must be %q, the Talos minor it was created with", initialContract)
		}

		return nil
	}

	if minInitialVersionContract.Greater(contract) {
		return fmt.Errorf("the Talos config contract cannot be older than %q", minInitialVersionContract)
	}

	return validateNotNewerThanTalos(contract, cluster.TypedSpec().Value.TalosVersion)
}

func validateNotNewerThanTalos(contract *machineryconfig.VersionContract, talosVersion string) error {
	talosContract, err := machineryconfig.ParseContractFromVersion(talosVersion)
	if err != nil {
		return fmt.Errorf("invalid talos version %q: %w", talosVersion, err)
	}

	if contract.Greater(talosContract) {
		return fmt.Errorf("the Talos config contract cannot be newer than %q, the Talos minor of the cluster", talosContract)
	}

	return nil
}

func validateKubernetesDisabledMachinesContract(ctx context.Context, st state.State, clusterID resource.ID, contract *machineryconfig.VersionContract) error {
	if validateKubernetesDisabledTalosVersion(contract.String()) == nil {
		return nil
	}

	query := state.WithLabelQuery(resource.LabelEqual(omni.LabelCluster, clusterID))

	machineSets, err := safe.StateListAll[*omni.MachineSet](ctx, st, query)
	if err != nil {
		return err
	}

	machineSetNodes, err := safe.StateListAll[*omni.MachineSetNode](ctx, st, query)
	if err != nil {
		return err
	}

	_, machineSetDisabled := machineSets.Find(func(machineSet *omni.MachineSet) bool {
		return machineSet.TypedSpec().Value.GetKubernetes() == specs.FeatureState_FEATURE_STATE_DISABLED
	})

	_, machineDisabled := machineSetNodes.Find(func(machineSetNode *omni.MachineSetNode) bool {
		return machineSetNode.TypedSpec().Value.GetKubernetes() == specs.FeatureState_FEATURE_STATE_DISABLED
	})

	if machineSetDisabled || machineDisabled {
		return errors.New("the Talos config contract cannot be older than 1.15 while machines of the cluster run without Kubernetes")
	}

	return nil
}

// userVersionContract returns the version contract of the ClusterConfigVersionContract of the cluster, empty when there is none.
func userVersionContract(ctx context.Context, st state.State, clusterID resource.ID) (string, error) {
	contract, err := safe.StateGetByID[*omni.ClusterConfigVersionContract](ctx, st, clusterID)
	if err != nil {
		if state.IsNotFoundError(err) {
			return "", nil
		}

		return "", err
	}

	return contract.TypedSpec().Value.Version, nil
}

// clusterVersionContract returns the version contract the configs of the cluster are generated with, empty when it is not known yet.
func clusterVersionContract(ctx context.Context, st state.State, clusterID resource.ID) (string, error) {
	contract, err := userVersionContract(ctx, st, clusterID)
	if err != nil || contract != "" {
		return contract, err
	}

	return initialConfigVersion(ctx, st, clusterID)
}

// initialConfigVersion returns the initial config version of the cluster, empty when it is not known yet.
func initialConfigVersion(ctx context.Context, st state.State, clusterID resource.ID) (string, error) {
	clusterConfigVersion, err := safe.StateGetByID[*omni.ClusterConfigVersion](ctx, st, clusterID)
	if err != nil {
		if state.IsNotFoundError(err) {
			return "", nil
		}

		return "", err
	}

	return clusterConfigVersion.TypedSpec().Value.InitialVersion, nil
}

func parseVersionContract(value string) (*machineryconfig.VersionContract, error) {
	contract, err := machineryconfig.ParseContractFromVersion(value)
	if err != nil || contract.String() != value {
		return nil, fmt.Errorf("invalid Talos config contract %q: it must be a Talos minor, e.g. %q", value, machineryconfig.TalosVersion1_14)
	}

	return contract, nil
}
