// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package validations_test

import (
	"context"
	"testing"
	"time"

	"github.com/cosi-project/runtime/pkg/safe"
	"github.com/cosi-project/runtime/pkg/state"
	"github.com/cosi-project/runtime/pkg/state/impl/inmem"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/siderolabs/omni/client/api/omni/specs"
	omnires "github.com/siderolabs/omni/client/pkg/omni/resources/omni"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/omni/etcdbackup/store"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/validated"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/validations"
	"github.com/siderolabs/omni/internal/pkg/config"
)

const (
	featureUnset    = specs.FeatureState_FEATURE_STATE_UNSPECIFIED
	featureEnabled  = specs.FeatureState_FEATURE_STATE_ENABLED
	featureDisabled = specs.FeatureState_FEATURE_STATE_DISABLED
)

func newKubernetesFeatureState(t *testing.T) (context.Context, state.State) {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	t.Cleanup(cancel)

	etcdBackupStoreFactory, err := store.NewStoreFactory(config.EtcdBackup{})
	require.NoError(t, err)

	innerSt := state.WrapCore(inmem.NewState())

	etcdBackupConfig := config.EtcdBackup{
		TickInterval: new(time.Minute),
		MinInterval:  new(time.Hour),
		MaxInterval:  new(24 * time.Hour),
	}

	opts := validations.ClusterValidationOptions(innerSt, etcdBackupConfig, config.EmbeddedDiscoveryService{})
	opts = append(opts, validations.MachineSetValidationOptions(innerSt, etcdBackupStoreFactory)...)
	opts = append(opts, validations.MachineSetNodeValidationOptions(innerSt)...)
	opts = append(opts, validations.KubernetesManifestsValidationOptions(innerSt)...)
	opts = append(opts, validations.KubernetesHealthCheckValidationOptions(innerSt)...)
	opts = append(opts, validations.RotateSecretsValidationOptions(innerSt)...)
	opts = append(opts, validations.EtcdManualBackupValidationOptions(innerSt)...)

	st := state.WrapCore(validated.NewState(innerSt, opts...))

	for version, k8sVersion := range map[string]string{"1.14.0": "1.34.0", "1.15.0": "1.35.0", "1.15.1": "1.35.0"} {
		talosVersion := omnires.NewTalosVersion(version)
		talosVersion.TypedSpec().Value.CompatibleKubernetesVersions = []string{k8sVersion}

		require.NoError(t, innerSt.Create(ctx, talosVersion))
	}

	return ctx, st
}

func newFeatureCluster(id, talosVersion string, kubernetes specs.FeatureState) *omnires.Cluster {
	k8sVersion := "1.35.0"
	if talosVersion == "1.14.0" {
		k8sVersion = "1.34.0"
	}

	cluster := omnires.NewCluster(id)
	cluster.TypedSpec().Value.TalosVersion = talosVersion
	cluster.TypedSpec().Value.KubernetesVersion = k8sVersion

	// a cluster without Kubernetes has no Kubernetes version
	if kubernetes == featureDisabled {
		cluster.TypedSpec().Value.KubernetesVersion = ""
	}

	cluster.TypedSpec().Value.Features = &specs.ClusterSpec_Features{Kubernetes: kubernetes}

	return cluster
}

func newFeatureMachineSet(cluster, id string, controlPlane bool, kubernetes specs.FeatureState) *omnires.MachineSet {
	machineSet := omnires.NewMachineSet(id)
	machineSet.Metadata().Labels().Set(omnires.LabelCluster, cluster)

	if controlPlane {
		machineSet.Metadata().Labels().Set(omnires.LabelControlPlaneRole, "")
	} else {
		machineSet.Metadata().Labels().Set(omnires.LabelWorkerRole, "")
	}

	machineSet.TypedSpec().Value.Kubernetes = kubernetes

	return machineSet
}

func newFeatureMachineSetNode(id string, machineSet *omnires.MachineSet, kubernetes specs.FeatureState) *omnires.MachineSetNode {
	node := omnires.NewMachineSetNode(id, machineSet)
	node.TypedSpec().Value.Kubernetes = kubernetes

	return node
}

func assertValidationError(t *testing.T, err error, contains string) {
	t.Helper()

	require.Error(t, err)
	assert.True(t, validated.IsValidationError(err), "expected validation error, got %v", err)
	assert.ErrorContains(t, err, contains)
}

func TestClusterKubernetesFeatureValidation(t *testing.T) {
	t.Parallel()

	ctx, st := newKubernetesFeatureState(t)

	t.Run("old talos", func(t *testing.T) {
		t.Parallel()

		assertValidationError(t, st.Create(ctx, newFeatureCluster("old-talos", "1.14.0", featureDisabled)), "requires Talos config contract 1.15 or newer")
	})

	t.Run("old version contract", func(t *testing.T) {
		t.Parallel()

		contract := omnires.NewClusterConfigVersionContract("old-contract")
		contract.TypedSpec().Value.Version = "v1.14"
		require.NoError(t, st.Create(ctx, contract))

		assertValidationError(t, st.Create(ctx, newFeatureCluster("old-contract", "1.15.0", featureDisabled)), "requires Talos config contract 1.15 or newer")
	})

	t.Run("kubernetes version", func(t *testing.T) {
		t.Parallel()

		cluster := newFeatureCluster("kubernetes-version", "1.15.0", featureDisabled)
		cluster.TypedSpec().Value.KubernetesVersion = "1.35.0"

		assertValidationError(t, st.Create(ctx, cluster), "can't have a Kubernetes version")
	})

	t.Run("workload proxy", func(t *testing.T) {
		t.Parallel()

		cluster := newFeatureCluster("workload-proxy", "1.15.0", featureDisabled)
		cluster.TypedSpec().Value.Features.EnableWorkloadProxy = true

		assertValidationError(t, st.Create(ctx, cluster), "workload proxy")
	})

	t.Run("backups", func(t *testing.T) {
		t.Parallel()

		cluster := newFeatureCluster("backups", "1.15.0", featureDisabled)
		cluster.TypedSpec().Value.BackupConfiguration = &specs.EtcdBackupConf{Enabled: true, Interval: durationpb.New(time.Hour)}

		assertValidationError(t, st.Create(ctx, cluster), "etcd backups")
	})

	t.Run("imported", func(t *testing.T) {
		t.Parallel()

		cluster := newFeatureCluster("imported", "1.15.0", featureDisabled)
		cluster.Metadata().Annotations().Set(omnires.ClusterImportIsInProgress, "")
		cluster.Metadata().Annotations().Set(omnires.ClusterImportInitialTalosVersion, "1.15.0")

		assertValidationError(t, st.Create(ctx, cluster), "importing a cluster without Kubernetes is not supported")
	})

	t.Run("unknown feature state", func(t *testing.T) {
		t.Parallel()

		assertValidationError(t, st.Create(ctx, newFeatureCluster("unknown-state", "1.15.0", specs.FeatureState(3))), "unknown feature state")
	})

	t.Run("immutable", func(t *testing.T) {
		t.Parallel()

		disabled := newFeatureCluster("immutable-disabled", "1.15.0", featureDisabled)
		require.NoError(t, st.Create(ctx, disabled))

		_, err := safe.StateUpdateWithConflicts(ctx, st, disabled.Metadata(), func(res *omnires.Cluster) error {
			res.TypedSpec().Value.Features.Kubernetes = featureEnabled

			return nil
		})
		assertValidationError(t, err, "can't be changed")

		_, err = safe.StateUpdateWithConflicts(ctx, st, disabled.Metadata(), func(res *omnires.Cluster) error {
			res.TypedSpec().Value.KubernetesVersion = "1.35.0"

			return nil
		})
		assertValidationError(t, err, "can't have a Kubernetes version")

		enabled := newFeatureCluster("immutable-enabled", "1.15.0", featureUnset)
		require.NoError(t, st.Create(ctx, enabled))

		_, err = safe.StateUpdateWithConflicts(ctx, st, enabled.Metadata(), func(res *omnires.Cluster) error {
			res.TypedSpec().Value.Features.Kubernetes = featureDisabled

			return nil
		})
		assertValidationError(t, err, "can't be changed")

		// unspecified and enabled mean the same
		_, err = safe.StateUpdateWithConflicts(ctx, st, enabled.Metadata(), func(res *omnires.Cluster) error {
			res.TypedSpec().Value.Features.Kubernetes = featureEnabled

			return nil
		})
		require.NoError(t, err)
	})

	t.Run("resources requiring kubernetes", func(t *testing.T) {
		t.Parallel()

		require.NoError(t, st.Create(ctx, newFeatureCluster("no-k8s-resources", "1.15.0", featureDisabled)))

		manifest := omnires.NewKubernetesManifestGroup("no-k8s-resources-manifest")
		manifest.TypedSpec().Value.Mode = specs.KubernetesManifestGroupSpec_ONE_TIME
		manifest.Metadata().Labels().Set(omnires.LabelCluster, "no-k8s-resources")

		assertValidationError(t, st.Create(ctx, manifest), "Kubernetes is disabled")

		assertValidationError(t, st.Create(ctx, omnires.NewRotateKubernetesCA("no-k8s-resources")), "Kubernetes is disabled")
		assertValidationError(t, st.Create(ctx, omnires.NewRotateEtcdCA("no-k8s-resources")), "Kubernetes is disabled")

		manualBackup := omnires.NewEtcdManualBackup("no-k8s-resources")
		manualBackup.TypedSpec().Value.BackupAt = timestamppb.Now()

		assertValidationError(t, st.Create(ctx, manualBackup), "Kubernetes is disabled")

		healthCheck := omnires.NewKubernetesHealthCheck("no-k8s-resources-check")
		healthCheck.TypedSpec().Value.Job = "apiVersion: batch/v1\nkind: Job\nspec:\n  template:\n    spec:\n      containers:\n        - name: check\n          image: alpine\n"
		healthCheck.Metadata().Labels().Set(omnires.LabelCluster, "no-k8s-resources")

		assertValidationError(t, st.Create(ctx, healthCheck), "Kubernetes is disabled")
	})

	t.Run("etcd CA rotation needs the config contract 1.15", func(t *testing.T) {
		t.Parallel()

		for _, tc := range []struct {
			cluster         string
			initialContract string
			expectedErr     string
		}{
			{cluster: "etcd-ca-unknown-contract", expectedErr: "until the Talos config contract of the cluster is known"},
			{cluster: "etcd-ca-contract-114", initialContract: "v1.14", expectedErr: "requires the Talos config contract 1.15 or newer"},
			{cluster: "etcd-ca-contract-115", initialContract: "v1.15"},
		} {
			require.NoError(t, st.Create(ctx, newFeatureCluster(tc.cluster, "1.15.0", featureUnset)))

			if tc.initialContract != "" {
				clusterConfigVersion := omnires.NewClusterConfigVersion(tc.cluster)
				clusterConfigVersion.TypedSpec().Value.InitialVersion = tc.initialContract

				require.NoError(t, st.Create(ctx, clusterConfigVersion))
			}

			err := st.Create(ctx, omnires.NewRotateEtcdCA(tc.cluster))
			if tc.expectedErr == "" {
				require.NoError(t, err)

				continue
			}

			assertValidationError(t, err, tc.expectedErr)
		}
	})

	t.Run("manual etcd backup left from a deleted cluster", func(t *testing.T) {
		t.Parallel()

		require.NoError(t, st.Create(ctx, newFeatureCluster("recreated", "1.15.0", featureUnset)))

		// the manual backup request lives in the ephemeral namespace and stays after the cluster is deleted
		manualBackup := omnires.NewEtcdManualBackup("recreated")
		manualBackup.TypedSpec().Value.BackupAt = timestamppb.Now()
		require.NoError(t, st.Create(ctx, manualBackup))

		require.NoError(t, st.Destroy(ctx, omnires.NewCluster("recreated").Metadata()))

		// the cluster can be created again without Kubernetes
		require.NoError(t, st.Create(ctx, newFeatureCluster("recreated", "1.15.0", featureDisabled)))

		// but the next manual backup is rejected
		_, err := safe.StateUpdateWithConflicts(ctx, st, manualBackup.Metadata(), func(res *omnires.EtcdManualBackup) error {
			res.TypedSpec().Value.BackupAt = timestamppb.New(time.Now().Add(time.Second))

			return nil
		})
		assertValidationError(t, err, "Kubernetes is disabled")
	})
}

func TestMachineSetKubernetesFeatureValidation(t *testing.T) {
	t.Parallel()

	ctx, st := newKubernetesFeatureState(t)

	require.NoError(t, st.Create(ctx, newFeatureCluster("k8s", "1.15.0", featureUnset)))
	require.NoError(t, st.Create(ctx, newFeatureCluster("old", "1.14.0", featureUnset)))
	require.NoError(t, st.Create(ctx, newFeatureCluster("no-k8s", "1.15.0", featureDisabled)))

	assertValidationError(t,
		st.Create(ctx, newFeatureMachineSet("k8s", omnires.ControlPlanesResourceID("k8s"), true, featureDisabled)),
		"control plane machine set",
	)

	assertValidationError(t,
		st.Create(ctx, newFeatureMachineSet("no-k8s", "no-k8s-workers", false, featureEnabled)),
		"disabled for the cluster",
	)

	assertValidationError(t,
		st.Create(ctx, newFeatureMachineSet("old", "old-workers", false, featureDisabled)),
		"requires Talos config contract 1.15 or newer",
	)

	// the cluster was upgraded to Talos 1.15, but its config contract is still pinned to 1.14
	require.NoError(t, st.Create(ctx, newFeatureCluster("upgraded", "1.15.0", featureUnset)))

	configVersion := omnires.NewClusterConfigVersion("upgraded")
	configVersion.TypedSpec().Value.Version = "v1.14"
	configVersion.TypedSpec().Value.InitialVersion = "v1.14"
	require.NoError(t, st.Create(ctx, configVersion))

	assertValidationError(t,
		st.Create(ctx, newFeatureMachineSet("upgraded", "upgraded-workers", false, featureDisabled)),
		"requires Talos config contract 1.15 or newer",
	)

	// a cluster without Kubernetes has no etcd to restore from a backup
	require.NoError(t, st.Create(ctx, newFeatureCluster("no-k8s-restore", "1.15.0", featureDisabled)))

	restored := newFeatureMachineSet("no-k8s-restore", omnires.ControlPlanesResourceID("no-k8s-restore"), true, featureUnset)
	restored.TypedSpec().Value.BootstrapSpec = &specs.MachineSetSpec_BootstrapSpec{ClusterUuid: "uuid", Snapshot: "snapshot"}

	assertValidationError(t, st.Create(ctx, restored), "bootstrap spec")

	assertValidationError(t,
		st.Create(ctx, newFeatureMachineSet("k8s", "k8s-unknown", false, specs.FeatureState(3))),
		"unknown feature state",
	)

	// a cluster without Kubernetes can have its control planes or not, and they don't run Kubernetes
	require.NoError(t, st.Create(ctx, newFeatureMachineSet("no-k8s", omnires.ControlPlanesResourceID("no-k8s"), true, featureUnset)))

	// a cluster without Kubernetes has no etcd to bootstrap, so a control plane machine set can be added after the cluster is bootstrapped
	require.NoError(t, st.Create(ctx, newFeatureCluster("no-k8s-bootstrapped", "1.15.0", featureDisabled)))

	bootstrapStatus := omnires.NewClusterBootstrapStatus("no-k8s-bootstrapped")
	bootstrapStatus.TypedSpec().Value.Bootstrapped = true
	require.NoError(t, st.Create(ctx, bootstrapStatus))

	require.NoError(t, st.Create(ctx, newFeatureMachineSet("no-k8s-bootstrapped", omnires.ControlPlanesResourceID("no-k8s-bootstrapped"), true, featureUnset)))

	// while a cluster with Kubernetes can't get a new control plane machine set after the bootstrap
	require.NoError(t, st.Create(ctx, newFeatureCluster("k8s-bootstrapped", "1.15.0", featureUnset)))

	bootstrapStatus = omnires.NewClusterBootstrapStatus("k8s-bootstrapped")
	bootstrapStatus.TypedSpec().Value.Bootstrapped = true
	require.NoError(t, st.Create(ctx, bootstrapStatus))

	assertValidationError(t,
		st.Create(ctx, newFeatureMachineSet("k8s-bootstrapped", omnires.ControlPlanesResourceID("k8s-bootstrapped"), true, featureUnset)),
		"already bootstrapped",
	)

	workers := newFeatureMachineSet("k8s", "k8s-workers", false, featureDisabled)
	require.NoError(t, st.Create(ctx, workers))

	_, err := safe.StateUpdateWithConflicts(ctx, st, workers.Metadata(), func(res *omnires.MachineSet) error {
		res.TypedSpec().Value.Kubernetes = featureUnset

		return nil
	})
	assertValidationError(t, err, "can't be changed")
}

func TestMachineSetNodeKubernetesFeatureValidation(t *testing.T) {
	t.Parallel()

	ctx, st := newKubernetesFeatureState(t)

	require.NoError(t, st.Create(ctx, newFeatureCluster("k8s", "1.15.0", featureUnset)))

	controlPlanes := newFeatureMachineSet("k8s", omnires.ControlPlanesResourceID("k8s"), true, featureUnset)
	disabledWorkers := newFeatureMachineSet("k8s", "k8s-disabled", false, featureDisabled)
	workers := newFeatureMachineSet("k8s", "k8s-workers", false, featureUnset)

	for _, machineSet := range []*omnires.MachineSet{controlPlanes, disabledWorkers, workers} {
		require.NoError(t, st.Create(ctx, machineSet))
	}

	assertValidationError(t,
		st.Create(ctx, newFeatureMachineSetNode("cp-1", controlPlanes, featureDisabled)),
		"control plane machine",
	)

	assertValidationError(t,
		st.Create(ctx, newFeatureMachineSetNode("disabled-1", disabledWorkers, featureEnabled)),
		"disabled for its machine set",
	)

	require.NoError(t, st.Create(ctx, newFeatureCluster("upgraded", "1.15.0", featureUnset)))

	configVersion := omnires.NewClusterConfigVersion("upgraded")
	configVersion.TypedSpec().Value.Version = "v1.14"
	configVersion.TypedSpec().Value.InitialVersion = "v1.14"
	require.NoError(t, st.Create(ctx, configVersion))

	upgradedWorkers := newFeatureMachineSet("upgraded", "upgraded-workers", false, featureUnset)
	require.NoError(t, st.Create(ctx, upgradedWorkers))

	assertValidationError(t,
		st.Create(ctx, newFeatureMachineSetNode("upgraded-1", upgradedWorkers, featureDisabled)),
		"requires Talos config contract 1.15 or newer",
	)

	assertValidationError(t,
		st.Create(ctx, newFeatureMachineSetNode("unknown-1", workers, specs.FeatureState(3))),
		"unknown feature state",
	)

	// a machine which is still in the cluster keeps its Kubernetes feature when its node is created again
	returning := omnires.NewClusterMachine("returning")
	returning.Metadata().Labels().Set(omnires.LabelCluster, "k8s")
	returning.Metadata().Labels().Set(omnires.LabelNoKubernetes, "")
	require.NoError(t, st.Create(ctx, returning))

	assertValidationError(t,
		st.Create(ctx, newFeatureMachineSetNode("returning", workers, featureUnset)),
		`the machine "returning" is still in the cluster with Kubernetes disabled, it can't be added back with Kubernetes enabled`,
	)

	require.NoError(t, st.Create(ctx, newFeatureMachineSetNode("returning", workers, featureDisabled)))

	staying := omnires.NewClusterMachine("staying")
	staying.Metadata().Labels().Set(omnires.LabelCluster, "k8s")
	require.NoError(t, st.Create(ctx, staying))

	assertValidationError(t,
		st.Create(ctx, newFeatureMachineSetNode("staying", workers, featureDisabled)),
		"can't be added back with Kubernetes disabled",
	)

	require.NoError(t, st.Create(ctx, newFeatureMachineSetNode("disabled-2", disabledWorkers, featureUnset)))
	require.NoError(t, st.Create(ctx, newFeatureMachineSetNode("disabled-3", disabledWorkers, featureDisabled)))

	worker := newFeatureMachineSetNode("worker-1", workers, featureDisabled)
	require.NoError(t, st.Create(ctx, worker))

	_, err := safe.StateUpdateWithConflicts(ctx, st, worker.Metadata(), func(res *omnires.MachineSetNode) error {
		res.TypedSpec().Value.Kubernetes = featureEnabled

		return nil
	})
	assertValidationError(t, err, "can't be changed")
}

func TestClusterTalosCAPostQuantumPreferenceValidation(t *testing.T) {
	t.Parallel()

	ctx, st := newKubernetesFeatureState(t)

	setPreference := func(cluster *omnires.Cluster, postQuantum bool) *omnires.Cluster {
		cluster.TypedSpec().Value.SecretsOptions = &specs.SecretsOptions{TalosCaPostQuantum: postQuantum}

		return cluster
	}

	updatePreference := func(cluster *omnires.Cluster, postQuantum bool) error {
		_, err := safe.StateUpdateWithConflicts(ctx, st, cluster.Metadata(), func(res *omnires.Cluster) error {
			setPreference(res, postQuantum)

			return nil
		})

		return err
	}

	t.Run("create", func(t *testing.T) {
		t.Parallel()

		assertValidationError(t, st.Create(ctx, setPreference(newFeatureCluster("pqc-114", "1.14.0", featureUnset), true)), "requires Talos 1.15 or newer")

		require.NoError(t, st.Create(ctx, setPreference(newFeatureCluster("pqc-115", "1.15.0", featureUnset), true)))
	})

	t.Run("update", func(t *testing.T) {
		t.Parallel()

		old := newFeatureCluster("update-114", "1.14.0", featureUnset)
		require.NoError(t, st.Create(ctx, old))
		assertValidationError(t, updatePreference(old, true), "requires Talos 1.15 or newer")

		current := newFeatureCluster("update-115", "1.15.0", featureUnset)
		require.NoError(t, st.Create(ctx, current))
		require.NoError(t, updatePreference(current, true))
		require.NoError(t, updatePreference(current, false))
	})

	t.Run("upgrading", func(t *testing.T) {
		t.Parallel()

		cluster := newFeatureCluster("upgrading", "1.15.0", featureUnset)
		require.NoError(t, st.Create(ctx, cluster))

		upgradeStatus := omnires.NewTalosUpgradeStatus(cluster.Metadata().ID())
		upgradeStatus.TypedSpec().Value.Phase = specs.TalosUpgradeStatusSpec_Upgrading
		upgradeStatus.TypedSpec().Value.LastUpgradeVersion = "1.14.0"
		require.NoError(t, st.Create(ctx, upgradeStatus))

		assertValidationError(t, updatePreference(cluster, true), "while a Talos upgrade is in progress")

		preferring := setPreference(newFeatureCluster("upgrading-preferring", "1.15.0", featureUnset), true)
		require.NoError(t, st.Create(ctx, preferring))

		preferringUpgradeStatus := omnires.NewTalosUpgradeStatus(preferring.Metadata().ID())
		preferringUpgradeStatus.TypedSpec().Value.Phase = specs.TalosUpgradeStatusSpec_Done
		preferringUpgradeStatus.TypedSpec().Value.LastUpgradeVersion = "1.15.0"
		require.NoError(t, st.Create(ctx, preferringUpgradeStatus))

		_, err := safe.StateUpdateWithConflicts(ctx, st, preferring.Metadata(), func(res *omnires.Cluster) error {
			res.TypedSpec().Value.TalosVersion = "1.15.1"

			return nil
		})
		require.NoError(t, err)
	})
}

// TestMachineSetAutoscalingWithoutKubernetes checks that a machine set can be autoscaled only if its machines run Kubernetes.
func TestMachineSetAutoscalingWithoutKubernetes(t *testing.T) {
	t.Parallel()

	ctx, st := newKubernetesFeatureState(t)

	require.NoError(t, st.Create(ctx, newFeatureCluster("k8s", "1.15.0", featureUnset)))
	require.NoError(t, st.Create(ctx, newFeatureCluster("no-k8s", "1.15.0", featureDisabled)))

	machineClass := omnires.NewMachineClass("auto-provisioned")
	machineClass.TypedSpec().Value.AutoProvision = &specs.MachineClassSpec_Provision{ProviderId: "test"}
	require.NoError(t, st.Create(ctx, machineClass))

	allocation := func(allocationType specs.MachineSetSpec_MachineAllocation_Type) *specs.MachineSetSpec_MachineAllocation {
		res := &specs.MachineSetSpec_MachineAllocation{Name: "auto-provisioned", AllocationType: allocationType}

		if allocationType == specs.MachineSetSpec_MachineAllocation_Auto {
			res.Autoscaling = &specs.MachineSetSpec_MachineAllocation_Autoscaling{MinCount: 1, MaxCount: 3}
		}

		return res
	}

	const errContains = "auto allocation type is not supported for a machine set without Kubernetes"

	workers := newFeatureMachineSet("k8s", "k8s-workers", false, featureUnset)
	workers.TypedSpec().Value.MachineAllocation = allocation(specs.MachineSetSpec_MachineAllocation_Auto)
	require.NoError(t, st.Create(ctx, workers))

	// Kubernetes is disabled only for the machine set
	talosOnly := newFeatureMachineSet("k8s", "k8s-talos-only", false, featureDisabled)
	talosOnly.TypedSpec().Value.MachineAllocation = allocation(specs.MachineSetSpec_MachineAllocation_Auto)
	assertValidationError(t, st.Create(ctx, talosOnly), errContains)

	// Kubernetes is disabled for the whole cluster
	workers = newFeatureMachineSet("no-k8s", "no-k8s-workers", false, featureUnset)
	workers.TypedSpec().Value.MachineAllocation = allocation(specs.MachineSetSpec_MachineAllocation_Auto)
	assertValidationError(t, st.Create(ctx, workers), errContains)

	// an existing machine set can't be switched to it either
	workers.TypedSpec().Value.MachineAllocation = allocation(specs.MachineSetSpec_MachineAllocation_Static)
	require.NoError(t, st.Create(ctx, workers))

	_, err := safe.StateUpdateWithConflicts(ctx, st, workers.Metadata(), func(res *omnires.MachineSet) error {
		res.TypedSpec().Value.MachineAllocation = allocation(specs.MachineSetSpec_MachineAllocation_Auto)

		return nil
	})
	assertValidationError(t, err, errContains)
}
