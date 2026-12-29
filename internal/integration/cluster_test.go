// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

//go:build integration

package integration_test

import (
	"cmp"
	"context"
	_ "embed"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/cosi-project/runtime/pkg/resource"
	"github.com/cosi-project/runtime/pkg/resource/rtestutils"
	"github.com/cosi-project/runtime/pkg/safe"
	"github.com/cosi-project/runtime/pkg/state"
	"github.com/siderolabs/gen/pair"
	"github.com/siderolabs/gen/xslices"
	"github.com/siderolabs/go-retry/retry"
	machineryconfig "github.com/siderolabs/talos/pkg/machinery/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest"
	"go.yaml.in/yaml/v4"

	"github.com/siderolabs/omni/client/api/omni/specs"
	"github.com/siderolabs/omni/client/pkg/client"
	"github.com/siderolabs/omni/client/pkg/omni/resources"
	"github.com/siderolabs/omni/client/pkg/omni/resources/infra"
	"github.com/siderolabs/omni/client/pkg/omni/resources/omni"
	"github.com/siderolabs/omni/client/pkg/omni/resources/siderolink"
	"github.com/siderolabs/omni/client/pkg/omni/resources/system"
	"github.com/siderolabs/omni/client/pkg/omni/resources/virtual"
)

// BeforeClusterCreateFunc is a function that is called before a cluster is created.
type BeforeClusterCreateFunc func(ctx context.Context, t *testing.T, cli *client.Client, machineIDs []resource.ID)

type PickFilterFunc func(machineStatus *omni.MachineStatus, alreadyPicked []*omni.MachineStatus) bool

// ClusterOptions are the options for cluster creation.
//
//nolint:govet
type ClusterOptions struct {
	Name string

	// RestoreFromEtcdBackupClusterID is the cluster ID of the cluster to restore from.
	// When specified, the cluster will be created with the etcd from the latest etcd backup of the specified cluster.
	RestoreFromEtcdBackupClusterID string

	ControlPlanes, Workers int
	Features               *specs.ClusterSpec_Features
	EtcdBackup             *specs.EtcdBackupConf

	MachineOptions MachineOptions

	// VersionContract is the version contract the cluster is created with, empty means the Talos minor of the cluster.
	VersionContract string

	BeforeClusterCreateFunc BeforeClusterCreateFunc
	PickFilterFunc          PickFilterFunc

	InfraProvider string
	ProviderData  string

	ScalingTimeout time.Duration

	SkipExtensionCheckOnCreate bool

	AllowSchedulingOnControlPlanes bool
}

func withEmbeddedDiscoveryService(features *specs.ClusterSpec_Features) *specs.ClusterSpec_Features {
	if features == nil {
		features = &specs.ClusterSpec_Features{}
	}

	features.UseEmbeddedDiscoveryService = true

	return features
}

// CreateCluster verifies cluster creation.
func CreateCluster(testCtx context.Context, testOptions *TestOptions, options ClusterOptions) TestFunc {
	return func(t *testing.T) {
		if options.ScalingTimeout == 0 {
			options.ScalingTimeout = time.Second * 150
		}

		ctx, cancel := context.WithTimeout(testCtx, options.ScalingTimeout)
		defer cancel()

		st := testOptions.omniClient.Omni().State()
		require := require.New(t)

		machineIDs := pickUnallocatedMachines(ctx, t, st, options.ControlPlanes+options.Workers, options.PickFilterFunc)

		if !options.SkipExtensionCheckOnCreate {
			checkExtensionsWithRetries(ctx, t, testOptions, []string{HelloWorldServiceExtensionName}, machineIDs)
		}

		if options.BeforeClusterCreateFunc != nil {
			options.BeforeClusterCreateFunc(ctx, t, testOptions.omniClient, machineIDs)
		}

		if options.VersionContract != "" {
			versionContract := omni.NewClusterConfigVersionContract(options.Name)
			versionContract.TypedSpec().Value.Version = options.VersionContract

			require.NoError(st.Create(ctx, versionContract))
		}

		cluster := omni.NewCluster(options.Name)
		cluster.TypedSpec().Value.TalosVersion = options.MachineOptions.TalosVersion
		cluster.TypedSpec().Value.Features = withEmbeddedDiscoveryService(options.Features)
		cluster.TypedSpec().Value.BackupConfiguration = options.EtcdBackup

		// a cluster without Kubernetes has no Kubernetes version
		if omni.IsKubernetesEnabled(cluster) {
			cluster.TypedSpec().Value.KubernetesVersion = options.MachineOptions.KubernetesVersion
		}

		require.NoError(st.Create(ctx, cluster))

		configVersion := cmp.Or(options.VersionContract, options.MachineOptions.TalosVersion)

		if options.AllowSchedulingOnControlPlanes {
			ensureAllowSchedulingOnControlPlanesConfigPatch(ctx, t, st, options.Name, configVersion)
		}

		for i := range options.ControlPlanes {
			t.Logf("Adding machine %q to control plane (cluster %q)", machineIDs[i], options.Name)
			bindMachine(ctx, t, st, bindMachineOptions{
				clusterName:                    options.Name,
				role:                           omni.LabelControlPlaneRole,
				machineID:                      machineIDs[i],
				restoreFromEtcdBackupClusterID: options.RestoreFromEtcdBackupClusterID,
				talosVersion:                   configVersion,
			})
		}

		for i := options.ControlPlanes; i < options.ControlPlanes+options.Workers; i++ {
			t.Logf("Adding machine %q to workers (cluster %q)", machineIDs[i], options.Name)
			bindMachine(ctx, t, st, bindMachineOptions{
				clusterName:  options.Name,
				role:         omni.LabelWorkerRole,
				machineID:    machineIDs[i],
				talosVersion: configVersion,
			})
		}

		// assert that machines got allocated (label available is removed)
		rtestutils.AssertResources(ctx, t, st, machineIDs, func(machineStatus *omni.MachineStatus, assert *assert.Assertions) {
			assert.True(machineStatus.Metadata().Labels().Matches(
				resource.LabelTerm{
					Key:    omni.MachineStatusLabelAvailable,
					Op:     resource.LabelOpExists,
					Invert: true,
				},
			), resourceDetails(machineStatus))
		})
	}
}

// CreateClusterWithMachineClass verifies cluster creation.
func CreateClusterWithMachineClass(testCtx context.Context, st state.State, options ClusterOptions) TestFunc {
	return func(t *testing.T) {
		if options.ScalingTimeout == 0 {
			options.ScalingTimeout = time.Second * 150
		}

		ctx, cancel := context.WithTimeout(testCtx, options.ScalingTimeout)
		defer cancel()

		require := require.New(t)

		cluster := omni.NewCluster(options.Name)
		cluster.TypedSpec().Value.TalosVersion = options.MachineOptions.TalosVersion
		cluster.TypedSpec().Value.Features = withEmbeddedDiscoveryService(options.Features)
		cluster.TypedSpec().Value.BackupConfiguration = options.EtcdBackup

		// a cluster without Kubernetes has no Kubernetes version
		if omni.IsKubernetesEnabled(cluster) {
			cluster.TypedSpec().Value.KubernetesVersion = options.MachineOptions.KubernetesVersion
		}

		kubespanEnabler := omni.NewConfigPatch(fmt.Sprintf("%s-kubespan-enabler", options.Name))
		kubespanEnabler.Metadata().Labels().Set(omni.LabelCluster, options.Name)

		kubeSpanPatchData := kubeSpanLegacyPatch
		if talosVersionContract(t, options.MachineOptions.TalosVersion).KubeSpanMultidocConfig() {
			kubeSpanPatchData = kubeSpanPatch
		}

		require.NoError(kubespanEnabler.TypedSpec().Value.SetUncompressedData([]byte(kubeSpanPatchData)))

		require.NoError(st.Create(ctx, cluster))
		require.NoError(st.Create(ctx, kubespanEnabler))

		if options.AllowSchedulingOnControlPlanes {
			ensureAllowSchedulingOnControlPlanesConfigPatch(ctx, t, st, options.Name, options.MachineOptions.TalosVersion)
		}

		machineClass := omni.NewMachineClass(options.Name)

		if options.InfraProvider != "" {
			createOrUpdate(ctx, t, st, machineClass, func(r *omni.MachineClass) error {
				r.TypedSpec().Value.MatchLabels = nil
				r.TypedSpec().Value.AutoProvision = &specs.MachineClassSpec_Provision{
					ProviderId:   options.InfraProvider,
					ProviderData: options.ProviderData,
				}

				return nil
			})
		} else {
			pickMachinesForMachineClass(ctx, t, st, options.ControlPlanes+options.Workers, machineClass.Metadata().ID())

			createOrUpdate(ctx, t, st, machineClass, func(r *omni.MachineClass) error {
				r.TypedSpec().Value.MatchLabels = []string{pickedForMachineClass + "=" + machineClass.Metadata().ID()}
				r.TypedSpec().Value.AutoProvision = nil

				return nil
			})
		}

		updateMachineClassMachineSets(ctx, t, st, options, machineClass)
	}
}

// kubeSpanLegacyPatch enables KubeSpan on Talos versions without the KubeSpanConfig document.
const kubeSpanLegacyPatch = `machine:
  network:
    kubespan:
      enabled: true
`

// kubeSpanPatch enables KubeSpan on Talos versions that take it as a standalone document.
const kubeSpanPatch = `apiVersion: v1alpha1
kind: KubeSpanConfig
enabled: true
`

// nodeLabelPatch builds the patch that labels the machine's Kubernetes node with its machine ID.
//
// Talos 1.14 keeps node labels in the KubeNodeConfig document, and rejects a config that also sets
// .machine.nodeLabels. Older Talos has no such document, and takes the labels in v1alpha1 only.
func nodeLabelPatch(t *testing.T, talosVersion, machineID string) []byte {
	if talosVersionContract(t, talosVersion).MultidocKubernetesConfigSupported() {
		return fmt.Appendf(nil, `apiVersion: v1alpha1
kind: KubeNodeConfig
labels:
  %s: %s
`, nodeLabel, machineID)
	}

	return fmt.Appendf(nil, `machine:
  nodeLabels:
    %s: %s
`, nodeLabel, machineID)
}

func machineHostname(clusterName, role, machineID string) string {
	var shortRole string

	switch role {
	case omni.LabelControlPlaneRole:
		shortRole = "cp"
	case omni.LabelWorkerRole:
		shortRole = "w"
	}

	hostname := fmt.Sprintf("%s-%s-%s", clusterName, shortRole, machineID)

	if len(hostname) > 63 {
		// trim left, to keep the UUID intact
		hostname = hostname[len(hostname)-63:]
	}

	return hostname
}

func hostnamePatch(t *testing.T, talosVersion, hostname string) []byte {
	patch := map[string]any{
		"machine": map[string]any{
			"network": map[string]any{
				"hostname": hostname,
			},
		},
	}

	if talosVersionContract(t, talosVersion).MultidocNetworkConfigSupported() {
		patch = map[string]any{
			"apiVersion": "v1alpha1",
			"kind":       "HostnameConfig",
			"auto":       "off",
			"hostname":   hostname,
		}
	}

	patchBytes, err := yaml.Marshal(patch)
	require.NoError(t, err)

	return patchBytes
}

// untaintControlPlanesLegacyPatch removes the control plane taint on Talos versions without the multi-doc
// Kubernetes config.
const untaintControlPlanesLegacyPatch = `cluster:
  allowSchedulingOnControlPlanes: true
`

// untaintControlPlanesPatch removes the control plane taint on Talos 1.14 and later. Those versions hold the taint
// in the KubeNodeConfig document, and reject a config that also sets cluster.allowSchedulingOnControlPlanes.
const untaintControlPlanesPatch = `apiVersion: v1alpha1
kind: KubeNodeConfig
taints:
  node-role.kubernetes.io/control-plane:
    $patch: delete
`

func talosVersionContract(t *testing.T, talosVersion string) *machineryconfig.VersionContract {
	versionContract, err := machineryconfig.ParseContractFromVersion(talosVersion)
	require.NoError(t, err)

	return versionContract
}

// ensureAllowSchedulingOnControlPlanesConfigPatch untaints the control planes of the cluster.
func ensureAllowSchedulingOnControlPlanesConfigPatch(ctx context.Context, t *testing.T, st state.State, clusterID resource.ID, talosVersion string) {
	patchData := untaintControlPlanesLegacyPatch
	if talosVersionContract(t, talosVersion).MultidocKubernetesConfigSupported() {
		patchData = untaintControlPlanesPatch
	}

	createOrUpdate(ctx, t, st, omni.NewConfigPatch(fmt.Sprintf("400-%s-control-planes-untaint", clusterID)), func(patch *omni.ConfigPatch) error {
		patch.Metadata().Labels().Set(omni.LabelCluster, clusterID)
		patch.Metadata().Labels().Set(omni.LabelMachineSet, omni.ControlPlanesResourceID(clusterID))

		return patch.TypedSpec().Value.SetUncompressedData([]byte(patchData))
	})
}

// ScaleClusterMachineSets scales the cluster with machine sets which are using machine classes.
func ScaleClusterMachineSets(testCtx context.Context, st state.State, options ClusterOptions) TestFunc {
	return func(t *testing.T) {
		if options.ScalingTimeout == 0 {
			options.ScalingTimeout = time.Second * 30
		}

		ctx, cancel := context.WithTimeout(testCtx, options.ScalingTimeout)
		defer cancel()

		updateMachineClassMachineSets(ctx, t, st, options, nil)
	}
}

// ScaleClusterUp scales up the cluster.
func ScaleClusterUp(testCtx context.Context, st state.State, options ClusterOptions) TestFunc {
	return func(t *testing.T) {
		if options.ScalingTimeout == 0 {
			options.ScalingTimeout = time.Second * 30
		}

		ctx, cancel := context.WithTimeout(testCtx, options.ScalingTimeout)
		defer cancel()

		machineIDs := pickUnallocatedMachines(ctx, t, st, options.ControlPlanes+options.Workers, options.PickFilterFunc)

		for i := range options.ControlPlanes {
			t.Logf("Adding machine %q to control plane (cluster %q)", machineIDs[i], options.Name)

			bindMachine(ctx, t, st, bindMachineOptions{
				clusterName:  options.Name,
				role:         omni.LabelControlPlaneRole,
				machineID:    machineIDs[i],
				talosVersion: options.MachineOptions.TalosVersion,
			})
		}

		for i := options.ControlPlanes; i < options.ControlPlanes+options.Workers; i++ {
			t.Logf("Adding machine %q to workers (cluster %q)", machineIDs[i], options.Name)

			bindMachine(ctx, t, st, bindMachineOptions{
				clusterName:  options.Name,
				role:         omni.LabelWorkerRole,
				machineID:    machineIDs[i],
				talosVersion: options.MachineOptions.TalosVersion,
			})
		}

		// assert that machines got allocated (label available is removed)
		rtestutils.AssertResources(ctx, t, st, machineIDs, func(machineStatus *omni.MachineStatus, assert *assert.Assertions) {
			assert.True(machineStatus.Metadata().Labels().Matches(
				resource.LabelTerm{
					Key:    omni.MachineStatusLabelAvailable,
					Op:     resource.LabelOpExists,
					Invert: true,
				},
			), resourceDetails(machineStatus))
		})

		// assert that ClusterMachines got created
		rtestutils.AssertResources(ctx, t, st, machineIDs, func(*omni.ClusterMachine, *assert.Assertions) {})
	}
}

// ScaleClusterDown scales cluster down.
//
// Pass < 0 to scale down machine set.
// Pass 0 to leave machine set as is.
func ScaleClusterDown(testCtx context.Context, st state.State, options ClusterOptions) TestFunc {
	return func(t *testing.T) {
		ctx, cancel := context.WithTimeout(testCtx, 10*time.Second)
		defer cancel()

		controlPlanes := rtestutils.ResourceIDs[*omni.MachineSetNode](ctx, t, st,
			state.WithLabelQuery(resource.LabelEqual(omni.LabelCluster, options.Name), resource.LabelExists(omni.LabelControlPlaneRole)))

		workers := rtestutils.ResourceIDs[*omni.MachineSetNode](ctx, t, st,
			state.WithLabelQuery(resource.LabelEqual(omni.LabelCluster, options.Name), resource.LabelExists(omni.LabelWorkerRole)))

		if options.ControlPlanes < 0 {
			finalCount := len(controlPlanes) + options.ControlPlanes

			require.Greaterf(t, finalCount, 0, "can't scale down")
			controlPlanes = controlPlanes[finalCount:]

			t.Logf("Removing machines %q from control planes (cluster %q)", controlPlanes, options.Name)

			rtestutils.Destroy[*omni.MachineSetNode](ctx, t, st, controlPlanes)
		}

		if options.Workers < 0 {
			finalCount := len(workers) + options.Workers

			require.GreaterOrEqualf(t, finalCount, 0, "can't scale down")
			workers = workers[finalCount:]

			t.Logf("Removing machines %q from workers (cluster %q)", workers, options.Name)

			rtestutils.Destroy[*omni.MachineSetNode](ctx, t, st, workers)
		}
	}
}

// ReplaceControlPlanes replaces controlplane nodes.
func ReplaceControlPlanes(testCtx context.Context, st state.State, options ClusterOptions) TestFunc {
	return func(t *testing.T) {
		ctx, cancel := context.WithTimeout(testCtx, 30*time.Second)
		defer cancel()

		existingControlPlanes := rtestutils.ResourceIDs[*omni.MachineSetNode](
			ctx, t, st,
			state.WithLabelQuery(resource.LabelEqual(omni.LabelCluster, options.Name), resource.LabelExists(omni.LabelControlPlaneRole)),
		)

		machineIDs := pickUnallocatedMachines(ctx, t, st, len(existingControlPlanes), options.PickFilterFunc)

		for _, machineID := range machineIDs {
			t.Logf("Adding machine %q to control plane (cluster %q)", machineID, options.Name)

			bindMachine(ctx, t, st, bindMachineOptions{
				clusterName:  options.Name,
				role:         omni.LabelControlPlaneRole,
				machineID:    machineID,
				talosVersion: options.MachineOptions.TalosVersion,
			})
		}

		t.Logf("Removing machines %q from control planes (cluster %q)", existingControlPlanes, options.Name)

		rtestutils.Destroy[*omni.MachineSetNode](ctx, t, st, existingControlPlanes)

		// assert that machines got allocated (label available is removed)
		rtestutils.AssertResources(ctx, t, st, machineIDs, func(machineStatus *omni.MachineStatus, assert *assert.Assertions) {
			assert.True(machineStatus.Metadata().Labels().Matches(
				resource.LabelTerm{
					Key:    omni.MachineStatusLabelAvailable,
					Op:     resource.LabelOpExists,
					Invert: true,
				},
			), resourceDetails(machineStatus))
		})

		// assert that ClusterMachines got created
		rtestutils.AssertResources(ctx, t, st, machineIDs, func(*omni.ClusterMachine, *assert.Assertions) {})
	}
}

// AssertClusterMachinesStage verifies that cluster machines reach a specified phase.
func AssertClusterMachinesStage(testCtx context.Context, st state.State, clusterName string, stage specs.ClusterMachineStatusSpec_Stage) TestFunc {
	return func(t *testing.T) {
		ctx, cancel := context.WithTimeout(testCtx, 6*time.Minute)
		defer cancel()

		require := require.New(t)

		machineIDs := getMachineSetNodes(ctx, t, st, clusterName)
		require.NotEmpty(machineIDs, "no machine set nodes found for cluster %q", clusterName)

		// assert that all machinesetnodes are present as cluster machines
		rtestutils.AssertResources(ctx, t, st, machineIDs, func(*omni.ClusterMachine, *assert.Assertions) {})

		// assert that there are not clustermachines which are not machinesetnodes
		clusterMachines, err := safe.ReaderListAll[*omni.ClusterMachine](ctx, st, state.WithLabelQuery(resource.LabelEqual(omni.LabelCluster, clusterName)))
		require.NoError(err)

		machineIDMap := xslices.ToSet(machineIDs)

		clusterMachines.ForEach(func(r *omni.ClusterMachine) {
			cmID := r.Metadata().ID()

			if _, ok := machineIDMap[cmID]; ok && r.Metadata().Phase() == resource.PhaseRunning {
				// cluster machine matches expected machine set node
				return
			}

			// wait for the cluster machine to be cleaned up
			rtestutils.AssertNoResource[*omni.ClusterMachine](ctx, t, st, cmID)
		})

		// retry with the poller as the set of the machine set nodes can be changed during the lifecycle
		err = retry.Constant(time.Minute*6, retry.WithUnits(time.Second)).RetryWithContext(ctx, func(ctx context.Context) error {
			machineIDs := getMachineSetNodes(ctx, t, st, clusterName)

			for _, machine := range machineIDs {
				var status *omni.ClusterMachineStatus

				status, err = safe.ReaderGetByID[*omni.ClusterMachineStatus](ctx, st, machine)
				if err != nil && !state.IsNotFoundError(err) {
					return err
				}

				if status == nil {
					return retry.ExpectedErrorf("machine %q status doesn't exist yet", machine)
				}

				spec := status.TypedSpec().Value

				if spec.Stage != stage {
					return retry.ExpectedErrorf("%s != %s, %s", stage.String(), spec.Stage.String(), resourceDetails(status))
				}
			}

			return nil
		})
		require.NoError(err)
	}
}

// AssertClusterMachinesReady verifies that cluster machines reach ready state.
func AssertClusterMachinesReady(testCtx context.Context, st state.State, clusterName string) TestFunc {
	return func(t *testing.T) {
		ctx, cancel := context.WithTimeout(testCtx, 20*time.Minute)
		defer cancel()

		require := require.New(t)

		machineIDs := getMachineSetNodes(ctx, t, st, clusterName)
		require.NotEmpty(machineIDs)

		rtestutils.AssertResources(ctx, t, st, machineIDs, func(*omni.ClusterMachine, *assert.Assertions) {})

		rtestutils.AssertResources(ctx, t, st, machineIDs, func(status *omni.ClusterMachineStatus, assert *assert.Assertions) {
			spec := status.TypedSpec().Value

			assert.Truef(spec.Ready, "cluster machine status not ready: %s", resourceDetails(status))
		})

		rtestutils.AssertResources(ctx, t, st, machineIDs, func(status *omni.ClusterMachineIdentity, assert *assert.Assertions) {
			spec := status.TypedSpec().Value

			assert.NotEmptyf(spec.NodeIdentity, "no node identity: %s", resourceDetails(status))
		})
	}
}

// AssertClusterStatusReady verifies that cluster status reaches ready state.
func AssertClusterStatusReady(testCtx context.Context, st state.State, clusterName string) TestFunc {
	return func(t *testing.T) {
		ctx, cancel := context.WithTimeout(testCtx, time.Minute*5)
		defer cancel()

		require := require.New(t)

		rtestutils.AssertResources(ctx, t, st, []string{clusterName}, func(status *omni.ClusterStatus, assert *assert.Assertions) {
			spec := status.TypedSpec().Value

			machineIDs := getMachineSetNodes(ctx, t, st, clusterName)
			require.NotEmpty(machineIDs)

			assert.Truef(spec.Available, "not available: %s", resourceDetails(status))
			assert.Equalf(specs.ClusterStatusSpec_RUNNING, spec.Phase, "cluster is not in phase running: %s", resourceDetails(status))
			assert.Equalf(spec.GetMachines().Total, spec.GetMachines().Healthy, "not all machines are healthy: %s", resourceDetails(status))
			assert.Truef(spec.Ready, "cluster is not ready: %s", resourceDetails(status))
			assert.Truef(spec.ControlplaneReady, "cluster controlplane is not ready: %s", resourceDetails(status))
			assert.Truef(spec.KubernetesAPIReady, "cluster kubernetes API is not ready: %s", resourceDetails(status))
			assert.EqualValuesf(len(machineIDs), spec.GetMachines().Total, "total machines is not the same as in the machine sets: %s", resourceDetails(status))
		})
	}
}

// AssertClusterLoadBalancerReady verifies that cluster load balancer reaches ready state.
func AssertClusterLoadBalancerReady(testCtx context.Context, st state.State, clusterName string) TestFunc {
	return func(t *testing.T) {
		ctx, cancel := context.WithTimeout(testCtx, 30*time.Second)
		defer cancel()

		rtestutils.AssertResources(ctx, t, st, []string{clusterName}, func(status *omni.LoadBalancerStatus, assert *assert.Assertions) {
			spec := status.TypedSpec().Value

			assert.Truef(spec.Healthy, "lb not healthy: %s", resourceDetails(status))
		})
	}
}

// AssertClusterKubernetesVersion verifies that Kubernetes version matches expectations.
func AssertClusterKubernetesVersion(testCtx context.Context, st state.State, clusterName, expectedKubernetesVersion string) TestFunc {
	return func(t *testing.T) {
		ctx, cancel := context.WithTimeout(testCtx, 180*time.Second)
		defer cancel()

		rtestutils.AssertResources(ctx, t, st, []string{clusterName}, func(status *omni.KubernetesUpgradeStatus, assert *assert.Assertions) {
			spec := status.TypedSpec().Value

			assert.Equal(expectedKubernetesVersion, spec.LastUpgradeVersion, resourceDetails(status))
			assert.Equal(specs.KubernetesUpgradeStatusSpec_Done, spec.Phase, resourceDetails(status))
		})
	}
}

// AssertClusterBootstrapManifestStatus verifies that Kubernetes boostrap manifests are in sync.
func AssertClusterBootstrapManifestStatus(testCtx context.Context, st state.State, clusterName string) TestFunc {
	return func(t *testing.T) {
		ctx, cancel := context.WithTimeout(testCtx, 60*time.Second)
		defer cancel()

		rtestutils.AssertResources(ctx, t, st, []string{clusterName}, func(status *omni.KubernetesUpgradeManifestStatus, assert *assert.Assertions) {
			spec := status.TypedSpec().Value

			assert.EqualValues(0, spec.OutOfSync, resourceDetails(status))
		})
	}
}

// AssertClusterKubernetesUsage verifies that Kubernetes usage matches expectations.
func AssertClusterKubernetesUsage(testCtx context.Context, st state.State, clusterName string) TestFunc {
	return func(t *testing.T) {
		ctx, cancel := context.WithTimeout(testCtx, 180*time.Second)
		defer cancel()

		rtestutils.AssertResource(ctx, t, st, clusterName, func(status *virtual.KubernetesUsage, assert *assert.Assertions) {
			spec := status.TypedSpec().Value

			assert.NotNil(spec.Cpu, resourceDetails(status))
			assert.NotNil(spec.Mem, resourceDetails(status))
			assert.NotNil(spec.Storage, resourceDetails(status))
			assert.NotNil(spec.Pods, resourceDetails(status))

			assert.Greater(spec.Cpu.Requests, float64(0), resourceDetails(status))
			assert.Greater(spec.Cpu.Capacity, float64(0), resourceDetails(status))

			assert.Greater(spec.Mem.Requests, float64(0), resourceDetails(status))
			assert.Greater(spec.Mem.Capacity, float64(0), resourceDetails(status))

			assert.Greater(spec.Storage.Capacity, float64(0), resourceDetails(status))

			assert.Greater(spec.Pods.Count, int32(0), resourceDetails(status))
			assert.Greater(spec.Pods.Capacity, int32(0), resourceDetails(status))
		}, rtestutils.WithNamespace(resources.VirtualNamespace))
	}
}

func saveAllSupportBundles(t *testing.T, cli *client.Client, dir string) {
	ctx := t.Context()
	omniState := cli.Omni().State()

	list, err := safe.StateListAll[*omni.Cluster](ctx, omniState)
	require.NoError(t, err, "failed to list all clusters")

	for cluster := range list.All() {
		t.Logf("save support bundle for cluster %q", cluster.Metadata().ID())

		var savePath string

		if savePath, err = saveSupportBundle(ctx, cli, dir, cluster.Metadata().ID()); err != nil {
			t.Logf("failed to save support bundle for cluster %q: %v", cluster.Metadata().ID(), err)

			continue
		}

		t.Logf("saved support bundle for cluster %q to %q", cluster.Metadata().ID(), savePath)
	}
}

func saveSupportBundle(ctx context.Context, cli *client.Client, dir, cluster string) (string, error) {
	supportBundle, err := cli.Management().GetSupportBundle(ctx, cluster, nil)
	if err != nil {
		return "", fmt.Errorf("failed to get support bundle before destruction for cluster %q: %w", cluster, err)
	}

	if err = os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("failed to create directory %q: %w", dir, err)
	}

	fileName := time.Now().Format("2006-01-02_15-04-05") + "-support-bundle-" + cluster + ".zip"
	bundlePath := filepath.Join(dir, fileName)

	if err = os.WriteFile(bundlePath, supportBundle, 0o644); err != nil {
		return "", fmt.Errorf("failed to write support bundle file %q: %w", cluster, err)
	}

	return bundlePath, nil
}

// AssertDestroyCluster destroys a cluster and verifies that all dependent resources are gone.
func AssertDestroyCluster(testCtx context.Context, omniState state.State, clusterName string, expectMachinesRemoved, assertInfraMachinesState bool) TestFunc {
	return func(t *testing.T) {
		ctx, cancel := context.WithTimeout(testCtx, 300*time.Second)
		defer cancel()

		patches := rtestutils.ResourceIDs[*omni.ConfigPatch](ctx, t, omniState, state.WithLabelQuery(
			resource.LabelEqual(omni.LabelCluster, clusterName),
		))

		extensionsConfigurations := rtestutils.ResourceIDs[*omni.ExtensionsConfiguration](ctx, t, omniState, state.WithLabelQuery(
			resource.LabelEqual(omni.LabelCluster, clusterName),
		))

		machineSets := rtestutils.ResourceIDs[*omni.MachineSet](ctx, t, omniState, state.WithLabelQuery(
			resource.LabelEqual(omni.LabelCluster, clusterName),
		))

		clusterMachineIDs := rtestutils.ResourceIDs[*omni.ClusterMachine](ctx, t, omniState, state.WithLabelQuery(
			resource.LabelEqual(omni.LabelCluster, clusterName),
		))

		t.Log("destroying cluster", clusterName)

		_, err := omniState.Teardown(ctx, resource.NewMetadata(resources.DefaultNamespace, omni.ClusterType, clusterName, resource.VersionUndefined))

		require.NoError(t, err)

		rtestutils.AssertNoResource[*omni.Cluster](ctx, t, omniState, clusterName)

		for _, id := range patches {
			rtestutils.AssertNoResource[*omni.ConfigPatch](ctx, t, omniState, id)
		}

		for _, id := range extensionsConfigurations {
			rtestutils.AssertNoResource[*omni.ExtensionsConfiguration](ctx, t, omniState, id)
		}

		for _, id := range machineSets {
			rtestutils.AssertNoResource[*omni.MachineSet](ctx, t, omniState, id)
		}

		if expectMachinesRemoved {
			for _, id := range clusterMachineIDs {
				rtestutils.AssertNoResource[*omni.MachineStatus](ctx, t, omniState, id)
			}

			return
		}

		// wait for all machines to be returned to the pool as 'available' or be part of a different cluster
		rtestutils.AssertResources(ctx, t, omniState, clusterMachineIDs, func(machine *omni.MachineStatus, asrt *assert.Assertions) {
			_, isAvailable := machine.Metadata().Labels().Get(omni.MachineStatusLabelAvailable)
			machineCluster, machineBound := machine.Metadata().Labels().Get(omni.LabelCluster)
			asrt.True(
				isAvailable || (machineBound && machineCluster != clusterName),
				"machine %q: available %v, bound %v, cluster %q", machine.Metadata().ID(), isAvailable, machineBound, machineCluster,
			)
		})

		if assertInfraMachinesState {
			rtestutils.AssertResources(ctx, t, omniState, clusterMachineIDs, func(res *infra.Machine, assertion *assert.Assertions) {
				assertion.Empty(res.TypedSpec().Value.ClusterTalosVersion) // unallocated
				assertion.Empty(res.TypedSpec().Value.Extensions)

				if assertion.NotEmpty(res.TypedSpec().Value.WipeId) { // the machine should be marked for wipe
					t.Logf("machine %q is marked for wipe: %s", res.Metadata().ID(), res.TypedSpec().Value.WipeId)
				}
			})

			// the provider will wipe the machine and sets the Installed field to false
			// after the machine is wiped, ReadyToUse field will be set to true
			rtestutils.AssertResources(ctx, t, omniState, clusterMachineIDs, func(res *infra.MachineStatus, assertion *assert.Assertions) {
				assertion.False(res.TypedSpec().Value.Installed)
				assertion.True(res.TypedSpec().Value.ReadyToUse)
			})
		}
	}
}

// AssertBreakAndDestroyControlPlane breaks the control plane of the given cluster
// by freezing all control plane machines, then destroys its control plane.
func AssertBreakAndDestroyControlPlane(testCtx context.Context, st state.State, clusterName string, options Options) TestFunc {
	return func(t *testing.T) {
		ctx, cancel := context.WithTimeout(testCtx, 300*time.Second)
		defer cancel()

		rtestutils.AssertResource[*omni.ClusterBootstrapStatus](ctx, t, st, clusterName, func(status *omni.ClusterBootstrapStatus, assert *assert.Assertions) {
			assert.True(status.TypedSpec().Value.GetBootstrapped())
		})

		// break the control plane
		frozenMachineIDs := freezeMachinesOfType(ctx, t, st, clusterName, options.FreezeAMachineFunc, omni.LabelControlPlaneRole)

		// remove the broken machines
		rtestutils.Teardown[*siderolink.Link](ctx, t, st, frozenMachineIDs)

		// destroy the control plane
		rtestutils.Destroy[*omni.MachineSet](ctx, t, st, []string{omni.ControlPlanesResourceID(clusterName)})
		rtestutils.Destroy[*siderolink.Link](ctx, t, st, frozenMachineIDs)

		// assert that the bootstrapped flag is set to false
		rtestutils.AssertResource[*omni.ClusterBootstrapStatus](ctx, t, st, clusterName, func(status *omni.ClusterBootstrapStatus, assert *assert.Assertions) {
			assert.False(status.TypedSpec().Value.GetBootstrapped())
		})

		// wipe the frozen machines to bring them back to the pool
		for _, machineID := range frozenMachineIDs {
			wipeMachine(ctx, t, st, machineID, options.WipeAMachineFunc)
		}
	}
}

const nodeLabel = "omni-uuid"

type bindMachineOptions struct {
	clusterName, role, machineID, restoreFromEtcdBackupClusterID, talosVersion string

	// machineSetID overrides the default machine set of the role.
	machineSetID string

	// kubernetes is the Kubernetes feature state of the machine set.
	kubernetes specs.FeatureState
}

func bindMachine(ctx context.Context, t *testing.T, st state.State, bindOpts bindMachineOptions) {
	id := omni.WorkersResourceID(bindOpts.clusterName)
	if bindOpts.role == omni.LabelControlPlaneRole {
		id = omni.ControlPlanesResourceID(bindOpts.clusterName)
	}

	if bindOpts.machineSetID != "" {
		id = bindOpts.machineSetID
	}

	ms := omni.NewMachineSet(id)
	ms.Metadata().Labels().Set(omni.LabelCluster, bindOpts.clusterName)
	ms.Metadata().Labels().Set(bindOpts.role, "")
	ms.TypedSpec().Value.Kubernetes = bindOpts.kubernetes

	cluster, clusterErr := safe.StateGetByID[*omni.Cluster](ctx, st, bindOpts.clusterName)
	require.NoError(t, clusterErr)

	// the node labels are set in the Kubernetes node config, which a machine without Kubernetes must not have
	runsKubernetes := omni.ResolveKubernetes(cluster, ms, nil)

	installDiskConfig := omni.NewMachineInstallDiskConfig(bindOpts.machineID)

	configPatchNodeLabels := omni.NewConfigPatch(
		fmt.Sprintf("000-%s-%s-node-labels", bindOpts.clusterName, bindOpts.machineID),
		pair.MakePair(omni.LabelCluster, bindOpts.clusterName),
		pair.MakePair(omni.LabelClusterMachine, bindOpts.machineID),
	)

	configPatchHostname := omni.NewConfigPatch(
		fmt.Sprintf("001-%s-%s-hostname", bindOpts.clusterName, bindOpts.machineID),
		pair.MakePair(omni.LabelCluster, bindOpts.clusterName),
		pair.MakePair(omni.LabelClusterMachine, bindOpts.machineID),
	)

	createOrUpdate(ctx, t, st, installDiskConfig, func(config *omni.MachineInstallDiskConfig) error {
		config.TypedSpec().Value.Disk = "/dev/vda"

		return nil
	})

	if runsKubernetes {
		createOrUpdate(ctx, t, st, configPatchNodeLabels, func(cps *omni.ConfigPatch) error {
			cps.Metadata().Labels().Set(omni.LabelCluster, bindOpts.clusterName)
			cps.Metadata().Labels().Set(omni.LabelClusterMachine, bindOpts.machineID)

			return cps.TypedSpec().Value.SetUncompressedData(nodeLabelPatch(t, bindOpts.talosVersion, bindOpts.machineID))
		})
	}

	createOrUpdate(ctx, t, st, configPatchHostname, func(cps *omni.ConfigPatch) error {
		cps.Metadata().Labels().Set(omni.LabelCluster, bindOpts.clusterName)
		cps.Metadata().Labels().Set(omni.LabelClusterMachine, bindOpts.machineID)

		return cps.TypedSpec().Value.SetUncompressedData(hostnamePatch(t, bindOpts.talosVersion, machineHostname(bindOpts.clusterName, bindOpts.role, bindOpts.machineID)))
	})

	var bootstrapSpec *specs.MachineSetSpec_BootstrapSpec

	if bindOpts.restoreFromEtcdBackupClusterID != "" && bindOpts.role == omni.LabelControlPlaneRole { // not a fresh cluster - restore from the etcd backup of another cluster
		backupList, err := safe.StateListAll[*omni.EtcdBackup](ctx, st, state.WithLabelQuery(resource.LabelEqual(omni.LabelCluster, bindOpts.restoreFromEtcdBackupClusterID)))
		require.NoError(t, err)

		require.NotEmpty(t, backupList.Len(), "no etcd backup found for cluster %q", bindOpts.restoreFromEtcdBackupClusterID)

		clusterUUID, err := safe.StateGetByID[*omni.ClusterUUID](ctx, st, bindOpts.restoreFromEtcdBackupClusterID)
		require.NoError(t, err)

		backup := backupList.Get(0)

		bootstrapSpec = &specs.MachineSetSpec_BootstrapSpec{
			ClusterUuid: clusterUUID.TypedSpec().Value.GetUuid(),
			Snapshot:    backup.TypedSpec().Value.GetSnapshot(),
		}
	}

	createOrUpdate(ctx, t, st, ms, func(ms *omni.MachineSet) error {
		ms.Metadata().Labels().Set(omni.LabelCluster, bindOpts.clusterName)
		ms.Metadata().Labels().Set(bindOpts.role, "")

		ms.TypedSpec().Value.UpdateStrategy = specs.MachineSetSpec_Rolling
		ms.TypedSpec().Value.Kubernetes = bindOpts.kubernetes

		if bootstrapSpec != nil {
			ms.TypedSpec().Value.BootstrapSpec = bootstrapSpec
		}

		return nil
	})

	machineSetNode := omni.NewMachineSetNode(bindOpts.machineID, ms)

	_, ok := machineSetNode.Metadata().Labels().Get(omni.LabelCluster)
	require.Truef(t, ok, "the machine label cluster is not set on the machine set node")

	createOrUpdate(ctx, t, st, machineSetNode, func(*omni.MachineSetNode) error {
		return nil
	})
}

func getMachineSetNodes(ctx context.Context, t *testing.T, st state.State, clusterName string) []string {
	require := require.New(t)

	machineIDs := rtestutils.ResourceIDs[*omni.MachineSetNode](ctx, t, st, state.WithLabelQuery(resource.LabelEqual(omni.LabelCluster, clusterName)))
	require.NotEmpty(machineIDs)

	return machineIDs
}

// pickedForMachineClass labels machines reserved for a machine-class based machine set, carrying the
// machine class name as its value. Every machine class used in the tests must select exactly this
// label, so the server-side machine allocation can only ever grab machines which some test has
// already picked and reserved. Machines picked for manual allocation carry no label at all, which
// keeps them invisible to the machine classes.
const pickedForMachineClass = "picked-for-machine-class"

// machineReservationSet holds the IDs of the machines currently reserved by running tests.
type machineReservationSet struct {
	ids map[resource.ID]struct{}
	mx  sync.Mutex
}

// reservedLocked reports whether the machine is reserved. The caller must hold mx.
func (s *machineReservationSet) reservedLocked(id resource.ID) bool {
	_, reserved := s.ids[id]

	return reserved
}

// reserveLocked adds the machine to the reservation set. The caller must hold mx.
func (s *machineReservationSet) reserveLocked(id resource.ID) {
	s.ids[id] = struct{}{}
}

// release removes the machines from the reservation set.
func (s *machineReservationSet) release(ids []resource.ID) {
	s.mx.Lock()
	defer s.mx.Unlock()

	for _, id := range ids {
		delete(s.ids, id)
	}
}

// machineReservations pins the machines picked by a test until that test finishes, so that concurrent
// tests do not pick them up while they are not (yet) allocated to a cluster, e.g. before the initial
// binding, between a cluster destroy and a re-bind of the same machine, or during a maintenance
// install of a machine which is never bound to a cluster at all.
//
// The lock also serializes the picks themselves, so that a machine cannot be picked twice before
// getting reserved. The server-side machine allocation cannot race the reservations either, since it
// only sees machines labeled for its machine class, and machines get that label only after they are
// reserved here.
var machineReservations = machineReservationSet{ids: map[resource.ID]struct{}{}}

// pickUnallocatedMachines picks machines which are not allocated to any cluster and not picked by
// another still-running test, and reserves them for the test t until it finishes.
func pickUnallocatedMachines(ctx context.Context, t *testing.T, st state.State, count int, filterFunc PickFilterFunc) []resource.ID {
	var result []resource.ID

	if filterFunc == nil {
		filterFunc = func(*omni.MachineStatus, []*omni.MachineStatus) bool { return true }
	}

	logger := zaptest.NewLogger(t)

	loggedStaleLabels := map[resource.ID]struct{}{}

	err := retry.Constant(time.Minute).RetryWithContext(ctx, func(ctx context.Context) error {
		var attemptErr error

		result, attemptErr = pickUnallocatedMachinesAttempt(ctx, st, count, filterFunc, logger, loggedStaleLabels)

		return attemptErr
	})

	require.NoError(t, err)

	t.Cleanup(func() {
		releasePickedMachines(ctx, t, st, result)
	})

	return result
}

// pickMachinesForMachineClass reserves machines for a machine-class based machine set and labels them
// for the given machine class. The label is what makes them visible to the server-side machine
// allocation, so the allocation can never grab a machine which is not already reserved by a test.
func pickMachinesForMachineClass(ctx context.Context, t *testing.T, st state.State, count int, machineClassName string) {
	for _, id := range pickUnallocatedMachines(ctx, t, st, count, nil) {
		require.NoError(t, safe.StateModify(ctx, st, omni.NewMachineLabels(id), func(machineLabels *omni.MachineLabels) error {
			machineLabels.Metadata().Labels().Set(pickedForMachineClass, machineClassName)

			return nil
		}))
	}
}

// pickUnallocatedMachinesAttempt makes a single scan over the available machines under the reservation
// lock and reserves the picked ones before releasing it.
func pickUnallocatedMachinesAttempt(ctx context.Context, st state.State, count int, filterFunc PickFilterFunc,
	logger *zap.Logger, loggedStaleLabels map[resource.ID]struct{},
) ([]resource.ID, error) {
	machineReservations.mx.Lock()
	defer machineReservations.mx.Unlock()

	machineStatuses, err := safe.StateListAll[*omni.MachineStatus](ctx, st, state.WithLabelQuery(resource.LabelExists(omni.MachineStatusLabelAvailable)))
	if err != nil {
		return nil, err
	}

	nodeList, err := st.List(ctx, resource.NewMetadata(resources.DefaultNamespace, omni.MachineSetNodeType, "", resource.VersionUndefined))
	if err != nil {
		return nil, err
	}

	nodeMap := xslices.ToMap(nodeList.Items, func(node resource.Resource) (resource.ID, resource.Resource) {
		return node.Metadata().ID(), node
	})

	shuffledMachineStatuses := slices.Collect(machineStatuses.All())
	rand.Shuffle(len(shuffledMachineStatuses), func(i, j int) {
		shuffledMachineStatuses[i], shuffledMachineStatuses[j] = shuffledMachineStatuses[j], shuffledMachineStatuses[i]
	})

	pickedMachineStatuses := make([]*omni.MachineStatus, 0, count)

	for _, machineStatus := range shuffledMachineStatuses {
		if machineReservations.reservedLocked(machineStatus.Metadata().ID()) {
			continue
		}

		// provisioned for a machine set, so it is deprovisioned as soon as that machine set scales down
		if _, ok := machineStatus.Metadata().Labels().Get(omni.LabelNoManualAllocation); ok {
			continue
		}

		allocatedNode, isAllocated := nodeMap[machineStatus.Metadata().ID()]
		if isAllocated {
			allocatedCluster, _ := allocatedNode.Metadata().Labels().Get(omni.LabelCluster)

			logger.Error("machine has the label available but is still allocated to a cluster",
				zap.String("machine_id", machineStatus.Metadata().ID()),
				zap.String("allocated_cluster", allocatedCluster))

			continue
		}

		// an unreserved machine carrying a machine class pick label is a leak from a failed release:
		// skip it, since the machine class it is labeled for may still allocate it at any moment
		if className, labeled := machineStatus.Metadata().Labels().Get(pickedForMachineClass); labeled {
			if _, logged := loggedStaleLabels[machineStatus.Metadata().ID()]; !logged {
				loggedStaleLabels[machineStatus.Metadata().ID()] = struct{}{}

				logger.Error("available machine carries a machine class pick label but is not reserved by any test",
					zap.String("machine_id", machineStatus.Metadata().ID()),
					zap.String("machine_class", className))
			}

			continue
		}

		if filterFunc(machineStatus, pickedMachineStatuses) {
			pickedMachineStatuses = append(pickedMachineStatuses, machineStatus)
		}

		if len(pickedMachineStatuses) >= count {
			break
		}
	}

	if len(pickedMachineStatuses) < count {
		return nil, retry.ExpectedErrorf("not enough machines: available %d, requested %d", len(pickedMachineStatuses), count)
	}

	result := make([]resource.ID, 0, count)

	for _, ms := range pickedMachineStatuses {
		result = append(result, ms.Metadata().ID())

		machineReservations.reserveLocked(ms.Metadata().ID())
	}

	return result, nil
}

// releasePickedMachines removes the machine class pick labels from the machines and releases their
// in-memory reservations.
func releasePickedMachines(ctx context.Context, t *testing.T, st state.State, ids []resource.ID) {
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer cancel()

	// Release the in-memory reservations last and unconditionally, even when the label removal
	// below fails: a permanently reserved machine is worse than a leaked label, which the pick
	// scans report and skip.
	defer machineReservations.release(ids)

	removed := make([]resource.ID, 0, len(ids))

	for _, id := range ids {
		machineLabels, err := safe.StateGetByID[*omni.MachineLabels](cleanupCtx, st, id)
		if err != nil {
			if !state.IsNotFoundError(err) {
				t.Errorf("failed to get the machine labels of machine %q: %v", id, err)
			}

			// machines picked for manual allocation carry no label to remove
			continue
		}

		if _, ok := machineLabels.Metadata().Labels().Get(pickedForMachineClass); !ok {
			continue
		}

		if err = safe.StateModify(cleanupCtx, st, omni.NewMachineLabels(id), func(machineLabels *omni.MachineLabels) error {
			machineLabels.Metadata().Labels().Delete(pickedForMachineClass)

			return nil
		}); err != nil {
			t.Errorf("failed to remove the machine class pick label from machine %q: %v", id, err)

			continue
		}

		removed = append(removed, id)
	}

	// Wait for the label removal to propagate before releasing the in-memory reservations, so that
	// the next picker does not skip the machine because of this test's stale label. A failure here
	// only delays that pick, so log it instead of failing an already finished test.
	if err := waitMachineClassPickLabelsGone(cleanupCtx, st, removed); err != nil {
		t.Logf("failed to wait for the machine class pick labels to be removed: %v", err)
	}
}

// waitMachineClassPickLabelsGone waits until the machine class pick label is no longer visible on the
// machine status label projections of the given machines. A missing projection counts as gone, since a
// machine unknown to Omni cannot be allocated.
func waitMachineClassPickLabelsGone(ctx context.Context, st state.State, ids []resource.ID) error {
	return retry.Constant(time.Minute).RetryWithContext(ctx, func(ctx context.Context) error {
		for _, id := range ids {
			labels, err := safe.StateGetByID[*system.ResourceLabels[*omni.MachineStatus]](ctx, st, id)
			if err != nil {
				if state.IsNotFoundError(err) {
					continue
				}

				// wrap to keep retrying on transient read errors, the enclosing context enforces the deadline
				return retry.ExpectedError(err)
			}

			if _, ok := labels.Metadata().Labels().Get(pickedForMachineClass); ok {
				return retry.ExpectedErrorf("machine %q still carries the machine class pick label", id)
			}
		}

		return nil
	})
}

func createOrUpdate[T resource.Resource](ctx context.Context, t *testing.T, s state.State, res T, update func(T) error, createOpts ...state.CreateOption) {
	require := require.New(t)

	cb := func(r T) error {
		for key, value := range res.Metadata().Labels().Raw() {
			r.Metadata().Labels().Set(key, value)
		}

		return update(r)
	}

	// try getting the resource first, and if it exists, skip attempting to create,
	// as relying on create to fail with conflict might not give the expected result due to validation errors
	_, err := s.Get(ctx, res.Metadata())
	notFound := state.IsNotFoundError(err)

	if err != nil && !notFound {
		require.NoError(err)
	}

	if notFound {
		toCreate := res.DeepCopy().(T) //nolint:forcetypeassert,errcheck

		require.NoError(cb(toCreate))

		err = s.Create(ctx, toCreate, createOpts...)
		if err == nil {
			return
		}

		if !state.IsConflictError(err) {
			require.NoError(err)
		}
	}

	if _, err = safe.StateUpdateWithConflicts(ctx, s, res.Metadata(), cb); err != nil {
		require.NoError(err)
	}
}

func waitMachineSetNodesSync(ctx context.Context, t *testing.T, st state.State, options ClusterOptions) {
	machineSets := []resource.ID{
		omni.ControlPlanesResourceID(options.Name),
		omni.WorkersResourceID(options.Name),
	}

	rtestutils.AssertResources(ctx, t, st, machineSets, func(status *omni.MachineSetStatus, assert *assert.Assertions) {
		spec := status.TypedSpec().Value

		ids := rtestutils.ResourceIDs[*omni.MachineSetNode](ctx, t, st, state.WithLabelQuery(
			resource.LabelEqual(omni.LabelMachineSet, status.Metadata().ID()),
		))

		assert.Equal(int(spec.Machines.Requested), len(ids), resourceDetails(status))
	})
}

func updateMachineClassMachineSets(ctx context.Context, t *testing.T, st state.State, options ClusterOptions, machineClass *omni.MachineClass) {
	for _, role := range []string{omni.LabelControlPlaneRole, omni.LabelWorkerRole} {
		id := omni.WorkersResourceID(options.Name)
		machineCount := options.Workers

		if role == omni.LabelControlPlaneRole {
			id = omni.ControlPlanesResourceID(options.Name)
			machineCount = options.ControlPlanes
		}

		ms := omni.NewMachineSet(id)

		// a scale-up of an existing machine-class based machine set needs the additional machines
		// reserved and labeled for its machine class before the machine count is raised
		if machineClass == nil && machineCount > 0 {
			existing, err := safe.StateGetByID[*omni.MachineSet](ctx, st, id)
			require.NoError(t, err)

			allocation := existing.TypedSpec().Value.MachineAllocation
			require.NotNilf(t, allocation, "the machine set doesn't have machine class set")

			cls, err := safe.StateGetByID[*omni.MachineClass](ctx, st, allocation.Name)
			require.NoError(t, err)

			if cls.TypedSpec().Value.AutoProvision == nil {
				pickMachinesForMachineClass(ctx, t, st, machineCount, allocation.Name)
			}
		}

		createOrUpdate(ctx, t, st, ms, func(r *omni.MachineSet) error {
			r.Metadata().Labels().Set(omni.LabelCluster, options.Name)
			r.Metadata().Labels().Set(role, "")

			switch {
			case machineClass != nil:
				r.TypedSpec().Value.MachineAllocation = &specs.MachineSetSpec_MachineAllocation{
					MachineCount: uint32(machineCount),
					Name:         machineClass.Metadata().ID(),
				}
			case r.TypedSpec().Value.MachineAllocation != nil:
				r.TypedSpec().Value.MachineAllocation.MachineCount += uint32(machineCount)
			}

			require.NotNilf(t, r.TypedSpec().Value.MachineAllocation, "the machine set doesn't have machine class set")

			r.TypedSpec().Value.UpdateStrategy = specs.MachineSetSpec_Rolling

			return nil
		})
	}

	waitMachineSetNodesSync(ctx, t, st, options)

	createNodeLabelPatches(ctx, t, st, options.Name, options.MachineOptions.TalosVersion)
}

// createNodeLabelPatches labels the Kubernetes node of each machine of the cluster with its machine ID.
func createNodeLabelPatches(ctx context.Context, t *testing.T, st state.State, clusterName, talosVersion string) {
	ids := rtestutils.ResourceIDs[*omni.MachineSetNode](ctx, t, st, state.WithLabelQuery(resource.LabelEqual(omni.LabelCluster, clusterName)))

	for _, machineID := range ids {
		configPatch := omni.NewConfigPatch(
			fmt.Sprintf("000-%s-uuid-patch", machineID),
			pair.MakePair(omni.LabelCluster, clusterName),
			pair.MakePair(omni.LabelClusterMachine, machineID),
		)

		createOrUpdate(ctx, t, st, configPatch, func(cps *omni.ConfigPatch) error {
			cps.Metadata().Labels().Set(omni.LabelCluster, clusterName)
			cps.Metadata().Labels().Set(omni.LabelClusterMachine, machineID)

			return cps.TypedSpec().Value.SetUncompressedData(nodeLabelPatch(t, talosVersion, machineID))
		})
	}
}
