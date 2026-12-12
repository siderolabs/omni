// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

//go:build integration

package integration_test

import (
	"context"
	"testing"
	"time"

	"github.com/cosi-project/runtime/pkg/resource"
	"github.com/cosi-project/runtime/pkg/resource/rtestutils"
	"github.com/cosi-project/runtime/pkg/safe"
	"github.com/cosi-project/runtime/pkg/state"
	"github.com/siderolabs/go-retry/retry"
	talosclient "github.com/siderolabs/talos/pkg/machinery/client"
	machineryconfig "github.com/siderolabs/talos/pkg/machinery/config"
	"github.com/siderolabs/talos/pkg/machinery/resources/cluster"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/siderolabs/omni/client/api/omni/specs"
	"github.com/siderolabs/omni/client/pkg/omni/resources/omni"
	"github.com/siderolabs/omni/internal/integration/kubernetes"
)

func testTalosWithoutKubernetes(options *TestOptions) TestFunc {
	return func(t *testing.T) {
		t.Log(`
Tests Talos without Kubernetes:

- a cluster with Kubernetes disabled runs neither Kubernetes nor etcd, its control planes can be scaled down freely
- a cluster with Kubernetes can have a machine set without Kubernetes, which doesn't become a Kubernetes node`)

		if !talosVersionContract(t, options.MachineOptions.TalosVersion).Greater(machineryconfig.TalosVersion1_14) {
			t.Skipf("disabling Kubernetes requires Talos 1.15+, got %q", options.MachineOptions.TalosVersion)
		}

		t.Run("ClusterWithoutKubernetes", testClusterWithoutKubernetes(options))
		t.Run("MachineSetWithoutKubernetes", testMachineSetWithoutKubernetes(options))
	}
}

func testClusterWithoutKubernetes(options *TestOptions) TestFunc {
	return func(t *testing.T) {
		t.Parallel()

		options.claimMachines(t, 4)

		ctx := t.Context()
		st := options.omniClient.Omni().State()
		clusterName := "integration-no-kubernetes"

		t.Run(
			"ClusterShouldBeCreated",
			CreateCluster(ctx, options, ClusterOptions{
				Name:          clusterName,
				ControlPlanes: 3,
				Workers:       1,
				Features: &specs.ClusterSpec_Features{
					Kubernetes: specs.FeatureState_FEATURE_STATE_DISABLED,
				},

				MachineOptions: options.MachineOptions,
				ScalingTimeout: options.ScalingTimeout,

				SkipExtensionCheckOnCreate: options.SkipExtensionsCheckOnCreate,
			}),
		)

		assertClusterWithoutKubernetesReady(t, options, clusterName, 4)

		t.Run("KubernetesResourcesShouldNotExist", func(t *testing.T) {
			rtestutils.AssertResources(ctx, t, st, []string{clusterName}, func(res *omni.ClusterBootstrapStatus, assert *assert.Assertions) {
				assert.True(res.TypedSpec().Value.Bootstrapped)
			})

			rtestutils.AssertResources(ctx, t, st, []string{clusterName}, func(res *omni.LoadBalancerStatus, assert *assert.Assertions) {
				assert.True(res.TypedSpec().Value.Stopped)
				assert.False(res.TypedSpec().Value.Healthy)
			})

			// the Kubeconfig and BackupData resources are internal: the kubeconfig API call and the etcd backup checks below cover them
			rtestutils.AssertNoResource[*omni.KubernetesUpgradeStatus](ctx, t, st, clusterName)

			_, err := options.omniClient.Management().WithCluster(clusterName).Kubeconfig(ctx)
			require.Error(t, err)
			assert.Equal(t, codes.FailedPrecondition, status.Code(err), err.Error())

			// a cluster without etcd has nothing to back up
			rtestutils.AssertNoResource[*omni.EtcdBackupStatus](ctx, t, st, clusterName)

			manualBackup := omni.NewEtcdManualBackup(clusterName)
			manualBackup.TypedSpec().Value.BackupAt = timestamppb.Now()

			err = st.Create(ctx, manualBackup)
			require.Error(t, err)
			assert.Equal(t, codes.InvalidArgument, status.Code(err), err.Error())
		})

		t.Run("ControlPlanesShouldBeRemoved", ScaleClusterDown(ctx, st, ClusterOptions{
			Name:           clusterName,
			ControlPlanes:  -2,
			MachineOptions: options.MachineOptions,
		}))

		assertClusterWithoutKubernetesReady(t, options, clusterName, 2)

		t.Run(
			"ClusterShouldBeDestroyed",
			AssertDestroyCluster(ctx, st, clusterName, false, false),
		)
	}
}

func testMachineSetWithoutKubernetes(options *TestOptions) TestFunc {
	return func(t *testing.T) {
		t.Parallel()

		options.claimMachines(t, 3)

		ctx := t.Context()
		st := options.omniClient.Omni().State()
		clusterName := "integration-machine-set-no-kubernetes"
		noKubernetesMachineSetID := clusterName + "-no-kubernetes"

		t.Run(
			"ClusterShouldBeCreated",
			CreateCluster(ctx, options, ClusterOptions{
				Name:          clusterName,
				ControlPlanes: 1,
				Workers:       1,

				// start from the older Kubernetes version to upgrade it later
				MachineOptions: MachineOptions{
					TalosVersion:      options.MachineOptions.TalosVersion,
					KubernetesVersion: options.AnotherKubernetesVersion,
				},
				ScalingTimeout: options.ScalingTimeout,

				SkipExtensionCheckOnCreate: options.SkipExtensionsCheckOnCreate,
			}),
		)

		assertClusterAndAPIReady(t, clusterName, options, withKubernetesVersion(options.AnotherKubernetesVersion))

		var noKubernetesMachineID resource.ID

		t.Run("MachineWithoutKubernetesShouldBeAdded", func(t *testing.T) {
			pickCtx, cancel := context.WithTimeout(ctx, options.ScalingTimeout)
			defer cancel()

			machineIDs := pickUnallocatedMachines(pickCtx, t, st, 1, nil)
			noKubernetesMachineID = machineIDs[0]

			bindMachine(pickCtx, t, st, bindMachineOptions{
				clusterName:  clusterName,
				role:         omni.LabelWorkerRole,
				machineID:    noKubernetesMachineID,
				talosVersion: options.MachineOptions.TalosVersion,
				machineSetID: noKubernetesMachineSetID,
				kubernetes:   specs.FeatureState_FEATURE_STATE_DISABLED,
			})
		})

		t.Run("ClusterMachinesShouldBeReady", AssertClusterMachinesReady(ctx, st, clusterName))
		t.Run("ClusterShouldHaveStatusReady", AssertClusterStatusReady(ctx, st, clusterName))

		t.Run("MachineShouldNotRunKubernetes", func(t *testing.T) {
			rtestutils.AssertResources(ctx, t, st, []string{clusterName}, func(res *omni.ClusterStatus, assert *assert.Assertions) {
				assert.True(res.TypedSpec().Value.KubernetesEnabled, resourceDetails(res))
			})

			rtestutils.AssertResources(ctx, t, st, []string{omni.ControlPlanesResourceID(clusterName), omni.WorkersResourceID(clusterName)},
				func(res *omni.MachineSetStatus, assert *assert.Assertions) {
					assert.True(res.TypedSpec().Value.KubernetesEnabled, resourceDetails(res))
				},
			)

			rtestutils.AssertResources(ctx, t, st, []string{noKubernetesMachineSetID}, func(res *omni.MachineSetStatus, assert *assert.Assertions) {
				assert.False(res.TypedSpec().Value.KubernetesEnabled, resourceDetails(res))
			})

			rtestutils.AssertResources(ctx, t, st, []string{noKubernetesMachineID}, func(res *omni.ClusterMachine, assert *assert.Assertions) {
				assert.False(omni.RunsKubernetes(res), resourceDetails(res))
			})

			rtestutils.AssertResources(ctx, t, st, []string{noKubernetesMachineID}, func(res *omni.ClusterMachineStatus, assert *assert.Assertions) {
				assert.False(res.TypedSpec().Value.KubernetesEnabled, resourceDetails(res))
				assert.True(res.TypedSpec().Value.Ready, resourceDetails(res))
			})

			assertServicesNotRunning(ctx, t, options, clusterName, noKubernetesMachineID, "kubelet", "etcd")
		})

		t.Run("KubernetesNodesShouldNotIncludeMachine", func(t *testing.T) {
			kubeClient := kubernetes.GetClient(ctx, t, options.omniClient.Management(), clusterName)

			// give the node audit a chance to run: the nodes of the machines with Kubernetes must stay
			err := retry.Constant(time.Minute, retry.WithUnits(5*time.Second)).RetryWithContext(ctx, func(ctx context.Context) error {
				nodes, err := kubeClient.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
				if err != nil {
					return retry.ExpectedError(err)
				}

				if len(nodes.Items) != 2 {
					return retry.ExpectedErrorf("expected 2 Kubernetes nodes, got %d", len(nodes.Items))
				}

				return nil
			})
			require.NoError(t, err)
		})

		// the Kubernetes upgrade and the Kubernetes CA rotation must bypass the machine without Kubernetes:
		// both follow the KubernetesUpgrades and RotateCA suites
		t.Run("KubernetesShouldBeUpgraded", func(t *testing.T) {
			upgradeCtx, cancel := context.WithTimeout(ctx, 15*time.Minute)
			defer cancel()

			kubernetesVersion := options.MachineOptions.KubernetesVersion

			_, err := safe.StateUpdateWithConflicts(upgradeCtx, st, omni.NewCluster(clusterName).Metadata(), func(res *omni.Cluster) error {
				res.TypedSpec().Value.KubernetesVersion = kubernetesVersion

				return nil
			})
			require.NoError(t, err)

			rtestutils.AssertResources(upgradeCtx, t, st, []string{clusterName}, func(res *omni.KubernetesUpgradeStatus, assert *assert.Assertions) {
				assert.Equal(specs.KubernetesUpgradeStatusSpec_Done, res.TypedSpec().Value.Phase, resourceDetails(res))
				assert.Equal(kubernetesVersion, res.TypedSpec().Value.LastUpgradeVersion, resourceDetails(res))
				assert.Empty(res.TypedSpec().Value.Step, resourceDetails(res))
			})

			// only the machines with Kubernetes are upgraded
			rtestutils.AssertResources(upgradeCtx, t, st, []string{clusterName}, func(res *omni.KubernetesStatus, assert *assert.Assertions) {
				assert.Len(res.TypedSpec().Value.Nodes, 2, resourceDetails(res))

				for _, node := range res.TypedSpec().Value.Nodes {
					assert.Equal(kubernetesVersion, node.KubeletVersion, resourceDetails(res))
					assert.True(node.Ready, resourceDetails(res))
				}

				for _, nodePods := range res.TypedSpec().Value.StaticPods {
					for _, pod := range nodePods.StaticPods {
						assert.Equal(kubernetesVersion, pod.Version, resourceDetails(res))
						assert.True(pod.Ready, resourceDetails(res))
					}
				}
			})

			KubernetesBootstrapManifestSync(upgradeCtx, options.omniClient.Management(), clusterName)(t)
		})

		assertClusterAndAPIReady(t, clusterName, options)

		t.Run("KubernetesCAShouldBeRotated", func(t *testing.T) {
			rotateCtx, cancel := context.WithTimeout(ctx, 15*time.Minute)
			defer cancel()

			assertCARotated(rotateCtx, t, st, clusterName, omni.NewRotateKubernetesCA(clusterName))
		})

		assertClusterAndAPIReady(t, clusterName, options)

		t.Run("MachineShouldStillNotRunKubernetes", func(t *testing.T) {
			rtestutils.AssertResources(ctx, t, st, []string{noKubernetesMachineID}, func(res *omni.ClusterMachineStatus, assert *assert.Assertions) {
				assert.True(res.TypedSpec().Value.Ready, resourceDetails(res))
			})

			assertServicesNotRunning(ctx, t, options, clusterName, noKubernetesMachineID, "kubelet", "etcd")
		})

		t.Run("MachineSetWithoutKubernetesShouldBeRemoved", func(t *testing.T) {
			destroyCtx, cancel := context.WithTimeout(ctx, options.ScalingTimeout)
			defer cancel()

			rtestutils.Destroy[*omni.MachineSetNode](destroyCtx, t, st, []string{noKubernetesMachineID})
			rtestutils.AssertNoResource[*omni.ClusterMachine](destroyCtx, t, st, noKubernetesMachineID)

			rtestutils.Destroy[*omni.MachineSet](destroyCtx, t, st, []string{noKubernetesMachineSetID})
		})

		assertClusterAndAPIReady(t, clusterName, options)

		t.Run(
			"ClusterShouldBeDestroyed",
			AssertDestroyCluster(ctx, st, clusterName, false, false),
		)
	}
}

// assertClusterWithoutKubernetesReady checks that a cluster without Kubernetes is ready, and that its machines run
// neither Kubernetes nor etcd.
func assertClusterWithoutKubernetesReady(t *testing.T, options *TestOptions, clusterName string, machines int) {
	ctx := t.Context()
	st := options.omniClient.Omni().State()

	t.Run("ClusterMachinesShouldBeRunning", AssertClusterMachinesStage(ctx, st, clusterName, specs.ClusterMachineStatusSpec_RUNNING))
	t.Run("ClusterMachinesShouldBeReady", AssertClusterMachinesReady(ctx, st, clusterName))

	t.Run("ClusterShouldHaveStatusReady", func(t *testing.T) {
		statusCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
		defer cancel()

		rtestutils.AssertResources(statusCtx, t, st, []string{clusterName}, func(res *omni.ClusterStatus, assert *assert.Assertions) {
			spec := res.TypedSpec().Value

			assert.True(spec.Available, resourceDetails(res))
			assert.True(spec.Ready, resourceDetails(res))
			assert.Equal(specs.ClusterStatusSpec_RUNNING, spec.Phase, resourceDetails(res))
			assert.EqualValues(machines, spec.GetMachines().GetTotal(), resourceDetails(res))
			assert.EqualValues(machines, spec.GetMachines().GetHealthy(), resourceDetails(res))
			assert.False(spec.KubernetesAPIReady, resourceDetails(res))
			assert.False(spec.KubernetesEnabled, resourceDetails(res))
		})

		machineSetIDs := rtestutils.ResourceIDs[*omni.MachineSet](ctx, t, st, state.WithLabelQuery(resource.LabelEqual(omni.LabelCluster, clusterName)))
		require.NotEmpty(t, machineSetIDs)

		rtestutils.AssertResources(statusCtx, t, st, machineSetIDs, func(res *omni.MachineSetStatus, assert *assert.Assertions) {
			assert.False(res.TypedSpec().Value.KubernetesEnabled, resourceDetails(res))
		})
	})

	t.Run("ClusterMachinesShouldNotRunKubernetes", func(t *testing.T) {
		machineIDs := rtestutils.ResourceIDs[*omni.ClusterMachine](ctx, t, st, state.WithLabelQuery(resource.LabelEqual(omni.LabelCluster, clusterName)))
		require.Len(t, machineIDs, machines)

		rtestutils.AssertResources(ctx, t, st, machineIDs, func(res *omni.ClusterMachine, assert *assert.Assertions) {
			assert.False(omni.RunsKubernetes(res), resourceDetails(res))
		})

		for _, machineID := range machineIDs {
			assertServicesNotRunning(ctx, t, options, clusterName, machineID, "kubelet", "etcd")
		}
	})

	t.Run("TalosMembersShouldMatchOmniResources", func(t *testing.T) {
		membersCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		defer cancel()

		talosClient := getTalosClientForCluster(membersCtx, t, options, clusterName)

		t.Cleanup(func() {
			require.NoError(t, talosClient.Close())
		})

		rtestutils.AssertLength[*cluster.Member](membersCtx, t, talosClient.State(), machines)
	})
}

// assertServicesNotRunning checks that the given Talos services don't run on the machine.
func assertServicesNotRunning(ctx context.Context, t *testing.T, options *TestOptions, clusterName string, machineID resource.ID, services ...string) {
	talosClient := getTalosClientForCluster(ctx, t, options, clusterName)

	t.Cleanup(func() {
		require.NoError(t, talosClient.Close())
	})

	// Omni routes the request to the machine by its ID
	serviceList, err := talosClient.ServiceList(talosclient.WithNode(ctx, machineID))
	require.NoError(t, err)

	for _, message := range serviceList.GetMessages() {
		for _, service := range message.GetServices() {
			for _, name := range services {
				assert.NotEqualf(t, name, service.GetId(), "the service %q runs on the machine %q", name, machineID)
			}
		}
	}
}
