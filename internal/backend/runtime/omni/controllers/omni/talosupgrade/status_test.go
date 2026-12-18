// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package talosupgrade_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/blang/semver/v4"
	"github.com/cosi-project/runtime/pkg/resource"
	"github.com/cosi-project/runtime/pkg/resource/rtestutils"
	"github.com/cosi-project/runtime/pkg/safe"
	"github.com/cosi-project/runtime/pkg/state"
	xmaps "github.com/siderolabs/gen/maps"
	"github.com/siderolabs/gen/xslices"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/siderolabs/omni/client/api/omni/specs"
	"github.com/siderolabs/omni/client/pkg/omni/resources/omni"
	"github.com/siderolabs/omni/internal/backend/runtime/kubernetes"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/helpers"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/omni/machineconfig"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/omni/talosupgrade"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/testutils"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/testutils/rmock"
	testoptions "github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/testutils/rmock/options"
	"github.com/siderolabs/omni/internal/pkg/constants"
)

type fakeKubernetesRuntime struct {
	getClientCalls atomic.Int32
}

func (f *fakeKubernetesRuntime) GetClient(context.Context, string) (*kubernetes.Client, error) {
	f.getClientCalls.Add(1)

	return nil, errors.New("no kubernetes client in tests")
}

const (
	defaultSchematic = "376567988ad370138ad8b2698212367b8edcb69b5fd68c80be1f2ec7d603b4ba"

	testHealthCheckJobManifest = `apiVersion: batch/v1
kind: Job
metadata:
  name: user-chosen-name
spec:
  backoffLimit: 0
  template:
    spec:
      serviceAccountName: my-sa
      restartPolicy: Never
      containers:
        - name: check
          image: alpine
          command: ["true"]
`
)

//nolint:gocognit,gocyclo,cyclop,maintidx
func TestStatusController(t *testing.T) {
	t.Parallel()

	addControllers := func(_ context.Context, testContext testutils.TestContext) {
		require.NoError(t, testContext.Runtime.RegisterQController(talosupgrade.NewStatusController(nil)))
	}

	createCluster := func(
		ctx context.Context,
		t *testing.T,
		st state.State,
		clusterName string,
		controlPlanes, workers int,
		opts ...testoptions.MockOption,
	) (*omni.Cluster, []*omni.ClusterMachine) {
		clusterOptions := append([]testoptions.MockOption{
			testoptions.WithID(clusterName),
		}, opts...)

		cluster := rmock.Mock[*omni.Cluster](ctx, t, st, clusterOptions...)

		cpMachineSet := rmock.Mock[*omni.MachineSet](
			ctx, t, st,
			testoptions.WithID(omni.ControlPlanesResourceID(clusterName)),
			testoptions.LabelCluster(cluster),
			testoptions.EmptyLabel(omni.LabelControlPlaneRole),
		)

		workersMachineSet := rmock.Mock[*omni.MachineSet](
			ctx, t, st,
			testoptions.WithID(omni.WorkersResourceID(clusterName)),
			testoptions.LabelCluster(cluster),
			testoptions.EmptyLabel(omni.LabelWorkerRole),
		)

		getIDs := func(machineType string, count int) []string {
			res := make([]string, 0, count)

			for i := range count {
				res = append(res, fmt.Sprintf("node-%s-%s-%d", clusterName, machineType, i))
			}

			return res
		}

		// create control planes
		rmock.MockList[*omni.MachineSetNode](
			ctx, t, st,
			testoptions.IDs(getIDs("cp", controlPlanes)),
			testoptions.ItemOptions(
				testoptions.LabelCluster(cluster),
				testoptions.LabelMachineSet(cpMachineSet),
				testoptions.EmptyLabel(omni.LabelControlPlaneRole),
			),
		)

		if workers > 0 {
			// create workers
			rmock.MockList[*omni.MachineSetNode](
				ctx, t, st,
				testoptions.IDs(getIDs("w", workers)),
				testoptions.ItemOptions(
					testoptions.LabelCluster(cluster),
					testoptions.LabelMachineSet(workersMachineSet),
					testoptions.EmptyLabel(omni.LabelWorkerRole),
				),
			)
		}

		cpMachines := rmock.MockList[*omni.ClusterMachine](
			ctx, t, st,
			testoptions.QueryIDs[*omni.MachineSetNode](resource.LabelEqual(omni.LabelMachineSet, cpMachineSet.Metadata().ID())),
			testoptions.ItemOptions(
				testoptions.LabelCluster(cluster),
				testoptions.LabelMachineSet(cpMachineSet),
				testoptions.EmptyLabel(omni.LabelControlPlaneRole),
				testoptions.Modify(func(res *omni.ClusterMachine) error {
					res.TypedSpec().Value.KubernetesVersion = cluster.TypedSpec().Value.KubernetesVersion

					return nil
				}),
			),
		)

		workerMachines := rmock.MockList[*omni.ClusterMachine](
			ctx, t, st,
			testoptions.QueryIDs[*omni.MachineSetNode](resource.LabelEqual(omni.LabelMachineSet, workersMachineSet.Metadata().ID())),
			testoptions.ItemOptions(
				testoptions.LabelCluster(cluster),
				testoptions.LabelMachineSet(workersMachineSet),
				testoptions.EmptyLabel(omni.LabelWorkerRole),
				testoptions.Modify(func(res *omni.ClusterMachine) error {
					res.TypedSpec().Value.KubernetesVersion = cluster.TypedSpec().Value.KubernetesVersion

					return nil
				}),
			),
		)

		machines := slices.Concat(cpMachines, workerMachines)

		for _, machine := range machines {
			rmock.Mock[*omni.SchematicConfiguration](ctx, t, st, testoptions.SameID(machine),
				testoptions.Modify(func(res *omni.SchematicConfiguration) error {
					res.Metadata().Labels().Set(omni.LabelCluster, cluster.Metadata().ID())

					res.TypedSpec().Value.TalosVersion = cluster.TypedSpec().Value.TalosVersion
					res.TypedSpec().Value.SchematicId = defaultSchematic

					return nil
				}))

			rmock.Mock[*omni.ClusterMachineConfigStatus](ctx, t, st, testoptions.SameID(machine),
				testoptions.Modify(func(res *omni.ClusterMachineConfigStatus) error {
					helpers.CopyAllLabels(machine, res)

					res.TypedSpec().Value.ClusterMachineConfigSha256 = "aaaa"
					res.TypedSpec().Value.TalosVersion = cluster.TypedSpec().Value.TalosVersion
					res.TypedSpec().Value.SchematicId = defaultSchematic

					return nil
				}))

			rmock.Mock[*omni.ClusterMachineStatus](ctx, t, st, testoptions.SameID(machine),
				testoptions.Modify(func(res *omni.ClusterMachineStatus) error {
					helpers.CopyAllLabels(machine, res)

					res.TypedSpec().Value.Stage = specs.ClusterMachineStatusSpec_RUNNING
					res.TypedSpec().Value.Ready = true

					return nil
				}))
		}

		return cluster, machines
	}

	destroyCluster := func(ctx context.Context, t *testing.T, st state.State, clusterID string) {
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()

		list, err := safe.StateListAll[*omni.ClusterMachine](
			ctx, st,
			state.WithLabelQuery(resource.LabelEqual(omni.LabelCluster, clusterID)),
		)

		require.NoError(t, err)

		for cm := range list.All() {
			rmock.Destroy[*omni.MachineSetNode](ctx, t, st, []string{cm.Metadata().ID()})
			rmock.Destroy[*omni.ClusterMachine](ctx, t, st, []string{cm.Metadata().ID()})
			rmock.Destroy[*omni.ClusterMachineStatus](ctx, t, st, []string{cm.Metadata().ID()})
			rmock.Destroy[*omni.SchematicConfiguration](ctx, t, st, []string{cm.Metadata().ID()})
			rmock.Destroy[*omni.ClusterMachineConfigStatus](ctx, t, st, []string{cm.Metadata().ID()})
		}

		rmock.Destroy[*omni.Cluster](ctx, t, st, []string{clusterID})
	}

	// Tests the full upgrade cycle:
	// 1. Starts at version V1 in sync → Done
	// 2. Upgrades to V2 → Upgrading with correct status messages
	// 3. Marks each machine as upgraded → Done with lastUpgradeVersion = V2
	// Also verifies ClusterMachineTalosVersion resources lifecycle.
	t.Run("reconcile", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithTimeout(t.Context(), time.Second*30)
		t.Cleanup(cancel)

		testutils.WithRuntime(
			ctx, t, testutils.TestOptions{}, addControllers,
			func(ctx context.Context, testContext testutils.TestContext) {
				st := testContext.State
				clusterName := "talos-upgrade-cluster"
				talosVersion := constants.DefaultTalosVersion
				anotherTalosVersion := constants.AnotherTalosVersion
				stableTalosVersion := constants.StableTalosVersion

				cluster, machines := createCluster(ctx, t, st, clusterName, 3, 1,
					testoptions.WithTalosVersion(talosVersion))

				talosVersions := map[string][]string{
					stableTalosVersion:  {"1.29.1", "1.32.0", "1.33.0"},
					talosVersion:        {"1.32.0", "1.33.0"},
					anotherTalosVersion: {"1.32.0", "1.33.0", "1.34.2"},
				}

				talosVersionIDs := xmaps.Keys(talosVersions)
				slices.SortFunc(talosVersionIDs, func(v1 string, v2 string) int {
					sv1 := semver.MustParse(v1)
					sv2 := semver.MustParse(v2)

					return sv1.Compare(sv2)
				})

				rmock.MockList[*omni.TalosVersion](
					ctx, t, st,
					testoptions.IDs(talosVersionIDs),
					testoptions.ItemOptions(
						testoptions.Modify(func(res *omni.TalosVersion) error {
							res.TypedSpec().Value.Version = res.Metadata().ID()
							res.TypedSpec().Value.CompatibleKubernetesVersions = talosVersions[res.Metadata().ID()]
							res.TypedSpec().Value.UpgradableTalosVersions = talosVersionIDs

							return nil
						}),
					),
				)

				// Assert ClusterMachineTalosVersion is created for each machine with the cluster's Talos version.
				for _, machine := range machines {
					rtestutils.AssertResource(ctx, t, st, machine.Metadata().ID(),
						func(res *omni.ClusterMachineTalosVersion, assertions *assert.Assertions) {
							assertions.Equal(talosVersion, res.TypedSpec().Value.TalosVersion)
							assertions.Equal(defaultSchematic, res.TypedSpec().Value.SchematicId)
						})
				}

				// All machines are in sync → status should be Done.
				rtestutils.AssertResource(
					ctx, t, st, clusterName,
					func(res *omni.TalosUpgradeStatus, assertions *assert.Assertions) {
						assertions.Equal(specs.TalosUpgradeStatusSpec_Done, res.TypedSpec().Value.Phase)
						assertions.Equal(talosVersion, res.TypedSpec().Value.LastUpgradeVersion)
						assertions.Empty(res.TypedSpec().Value.CurrentUpgradeVersion)
						assertions.Empty(res.TypedSpec().Value.Status)
					},
				)

				// Upgrade to a new version.
				rmock.Mock[*omni.Cluster](ctx, t, st, testoptions.SameID(cluster),
					testoptions.Modify(func(res *omni.Cluster) error {
						res.TypedSpec().Value.TalosVersion = anotherTalosVersion

						return nil
					}))

				// Update schematics to reflect the new version.
				rmock.MockList[*omni.SchematicConfiguration](ctx, t, st,
					testoptions.IDs(xslices.Map(machines, func(m *omni.ClusterMachine) resource.ID { return m.Metadata().ID() })),
					testoptions.ItemOptions(
						testoptions.Modify(func(res *omni.SchematicConfiguration) error {
							res.TypedSpec().Value.TalosVersion = anotherTalosVersion

							return nil
						}),
					))

				// Create MachinePendingUpdates to simulate the machineconfig controller detecting pending upgrades.
				for _, machine := range machines {
					rmock.Mock[*omni.MachinePendingUpdates](
						ctx, t, st,
						testoptions.WithID(machine.Metadata().ID()),
						testoptions.Modify(func(res *omni.MachinePendingUpdates) error {
							res.Metadata().Labels().Set(omni.LabelCluster, clusterName)
							res.TypedSpec().Value.Upgrade = &specs.MachinePendingUpdatesSpec_Upgrade{
								FromVersion:   talosVersion,
								ToVersion:     anotherTalosVersion,
								FromSchematic: defaultSchematic,
								ToSchematic:   defaultSchematic,
							}

							return nil
						}),
					)
				}

				// The upgrade should now be in progress: Upgrading phase.
				rtestutils.AssertResource(ctx, t, st, clusterName,
					func(res *omni.TalosUpgradeStatus, assertions *assert.Assertions) {
						assertions.Equal(specs.TalosUpgradeStatusSpec_Upgrading, res.TypedSpec().Value.Phase)
						assertions.Equal(anotherTalosVersion, res.TypedSpec().Value.CurrentUpgradeVersion)
						assertions.Equal(talosVersion, res.TypedSpec().Value.LastUpgradeVersion)
						assertions.Contains(res.TypedSpec().Value.Status, "updating machines")
					})

				// Simulate each machine completing the upgrade:
				// remove MachinePendingUpdates and update ClusterMachineConfigStatus.
				for i, machine := range machines {
					// Remove pending update for this machine.
					require.NoError(t, st.Destroy(ctx, omni.NewMachinePendingUpdates(machine.Metadata().ID()).Metadata()))

					// Update config status to reflect the new version.
					rmock.Mock[*omni.ClusterMachineConfigStatus](ctx, t, st, testoptions.SameID(machine),
						testoptions.Modify(func(res *omni.ClusterMachineConfigStatus) error {
							helpers.CopyAllLabels(machine, res)

							res.TypedSpec().Value.ClusterMachineConfigSha256 = "bbbb"
							res.TypedSpec().Value.TalosVersion = anotherTalosVersion
							res.TypedSpec().Value.SchematicId = defaultSchematic

							return nil
						}))

					if i < len(machines)-1 {
						// Not the last machine: still upgrading.
						rtestutils.AssertResource(ctx, t, st, clusterName,
							func(res *omni.TalosUpgradeStatus, assertions *assert.Assertions) {
								assertions.Equal(specs.TalosUpgradeStatusSpec_Upgrading, res.TypedSpec().Value.Phase)
								assertions.Equal(anotherTalosVersion, res.TypedSpec().Value.CurrentUpgradeVersion)
							})
					}
				}

				// All machines upgraded: Done.
				rtestutils.AssertResource(ctx, t, st, clusterName,
					func(res *omni.TalosUpgradeStatus, assertions *assert.Assertions) {
						assertions.Equal(specs.TalosUpgradeStatusSpec_Done, res.TypedSpec().Value.Phase)
						assertions.Equal(anotherTalosVersion, res.TypedSpec().Value.LastUpgradeVersion)
						assertions.Empty(res.TypedSpec().Value.CurrentUpgradeVersion)
						assertions.Empty(res.TypedSpec().Value.Status)
						assertions.Empty(res.TypedSpec().Value.Step)
						// Upgrade versions should list the previous version as a downgrade option.
						assertions.True(slices.Contains(res.TypedSpec().Value.UpgradeVersions, talosVersion))
					})

				// ClusterMachineTalosVersion should be updated to the new version.
				for _, machine := range machines {
					rtestutils.AssertResource(ctx, t, st, machine.Metadata().ID(),
						func(res *omni.ClusterMachineTalosVersion, assertions *assert.Assertions) {
							assertions.Equal(anotherTalosVersion, res.TypedSpec().Value.TalosVersion)
						})
				}

				destroyCluster(ctx, t, st, clusterName)

				// All ClusterMachineTalosVersion resources should be cleaned up.
				for _, machine := range machines {
					rtestutils.AssertNoResource[*omni.ClusterMachineTalosVersion](ctx, t, st, machine.Metadata().ID())
				}
			},
		)
	})

	// Tests that when all machines with pending upgrades are locked,
	// the status reports "all machines are locked".
	t.Run("locked", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithTimeout(t.Context(), time.Second*15)
		t.Cleanup(cancel)

		testutils.WithRuntime(
			ctx, t, testutils.TestOptions{}, addControllers,
			func(ctx context.Context, testContext testutils.TestContext) {
				st := testContext.State
				clusterName := "talos-upgrade-locked"
				talosVersion := constants.DefaultTalosVersion
				anotherTalosVersion := constants.AnotherTalosVersion

				rmock.Mock[*omni.TalosVersion](ctx, t, st, testoptions.WithID(talosVersion))

				cluster, machines := createCluster(ctx, t, st, clusterName, 1, 3,
					testoptions.WithTalosVersion(talosVersion))

				machineIDs := xslices.Map(machines, func(m *omni.ClusterMachine) string { return m.Metadata().ID() })

				// Wait for initial Done state.
				rtestutils.AssertResource(ctx, t, st, clusterName,
					func(res *omni.TalosUpgradeStatus, assertions *assert.Assertions) {
						assertions.Equal(specs.TalosUpgradeStatusSpec_Done, res.TypedSpec().Value.Phase)
					})

				// Change cluster version to trigger upgrade.
				rmock.Mock[*omni.Cluster](ctx, t, st, testoptions.SameID(cluster),
					testoptions.Modify(func(res *omni.Cluster) error {
						res.TypedSpec().Value.TalosVersion = anotherTalosVersion

						return nil
					}))

				// Update schematics to new version.
				rmock.MockList[*omni.SchematicConfiguration](ctx, t, st,
					testoptions.IDs(machineIDs),
					testoptions.ItemOptions(
						testoptions.Modify(func(res *omni.SchematicConfiguration) error {
							res.TypedSpec().Value.TalosVersion = anotherTalosVersion

							return nil
						}),
					))

				// Lock all machines.
				rmock.MockList[*omni.MachineSetNode](
					ctx, t, st,
					testoptions.IDs(machineIDs),
					testoptions.ItemOptions(
						testoptions.Modify(func(r *omni.MachineSetNode) error {
							r.Metadata().Annotations().Set(omni.MachineLocked, "")

							return nil
						}),
					),
				)

				// Create MachinePendingUpdates for all machines.
				for _, machine := range machines {
					rmock.Mock[*omni.MachinePendingUpdates](
						ctx, t, st,
						testoptions.WithID(machine.Metadata().ID()),
						testoptions.Modify(func(res *omni.MachinePendingUpdates) error {
							res.Metadata().Labels().Set(omni.LabelCluster, clusterName)
							res.TypedSpec().Value.Upgrade = &specs.MachinePendingUpdatesSpec_Upgrade{
								FromVersion:   talosVersion,
								ToVersion:     anotherTalosVersion,
								FromSchematic: "doesn't matter",
								ToSchematic:   "doesn't matter",
							}

							return nil
						}),
					)
				}

				// All machines are locked, no machines upgrading → "all machines are locked".
				rtestutils.AssertResource(ctx, t, st, clusterName,
					func(res *omni.TalosUpgradeStatus, assertions *assert.Assertions) {
						assertions.Equal("all machines are locked", res.TypedSpec().Value.Step)
						assertions.Equal("waiting for machines to be unlocked", res.TypedSpec().Value.Status)
						assertions.Equal(specs.OperationPauseReason_OPERATION_PAUSE_REASON_MACHINES_LOCKED, res.TypedSpec().Value.PauseReason)
					})
			},
		)
	})

	// Tests that the UpgradeRollout resource is created and quotas are computed correctly
	// based on machine set parallelism and cluster readiness.
	t.Run("upgradeRollout", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithTimeout(t.Context(), time.Second*15)
		t.Cleanup(cancel)

		testutils.WithRuntime(
			ctx, t, testutils.TestOptions{}, addControllers,
			func(ctx context.Context, testContext testutils.TestContext) {
				st := testContext.State
				clusterName := "talos-upgrade-rollout"
				talosVersion := constants.DefaultTalosVersion

				_, machines := createCluster(ctx, t, st, clusterName, 3, 2,
					testoptions.WithTalosVersion(talosVersion))

				cpMachineSetID := omni.ControlPlanesResourceID(clusterName)
				workerMachineSetID := omni.WorkersResourceID(clusterName)

				// UpgradeRollout should be created with quota=1 per machine set (default Rolling strategy).
				rtestutils.AssertResource(ctx, t, st, clusterName,
					func(res *omni.UpgradeRollout, assertions *assert.Assertions) {
						assertions.Equal(int32(1), res.TypedSpec().Value.MachineSetsUpgradeQuota[cpMachineSetID])
						assertions.Equal(int32(1), res.TypedSpec().Value.MachineSetsUpgradeQuota[workerMachineSetID])
					})

				// Mark one machine as not ready — this should reduce quotas to 0.
				rmock.Mock[*omni.ClusterMachineStatus](ctx, t, st, testoptions.SameID(machines[0]),
					testoptions.Modify(func(res *omni.ClusterMachineStatus) error {
						helpers.CopyAllLabels(machines[0], res)

						res.TypedSpec().Value.Stage = specs.ClusterMachineStatusSpec_BOOTING
						res.TypedSpec().Value.Ready = false

						return nil
					}))

				// With 1 not-ready machine and default parallelism of 1, quota = max(1-1, 0) = 0.
				// All quotas become 0, so the map should be empty.
				rtestutils.AssertResource(ctx, t, st, clusterName,
					func(res *omni.UpgradeRollout, assertions *assert.Assertions) {
						assertions.Empty(res.TypedSpec().Value.MachineSetsUpgradeQuota)
					})

				// Restore machine to ready state.
				rmock.Mock[*omni.ClusterMachineStatus](ctx, t, st, testoptions.SameID(machines[0]),
					testoptions.Modify(func(res *omni.ClusterMachineStatus) error {
						helpers.CopyAllLabels(machines[0], res)

						res.TypedSpec().Value.Stage = specs.ClusterMachineStatusSpec_RUNNING
						res.TypedSpec().Value.Ready = true

						return nil
					}))

				rtestutils.AssertResource(ctx, t, st, clusterName,
					func(res *omni.UpgradeRollout, assertions *assert.Assertions) {
						assertions.Equal(int32(1), res.TypedSpec().Value.MachineSetsUpgradeQuota[cpMachineSetID])
						assertions.Equal(int32(1), res.TypedSpec().Value.MachineSetsUpgradeQuota[workerMachineSetID])
					})

				// A machine set that asks for more parallelism must get it, so that a regression which
				// ignores the configured value is caught here rather than in an integration run.
				_, err := safe.StateUpdateWithConflicts[*omni.MachineSet](ctx, st, omni.NewMachineSet(workerMachineSetID).Metadata(),
					func(ms *omni.MachineSet) error {
						ms.TypedSpec().Value.UpgradeStrategy = specs.MachineSetSpec_Rolling
						ms.TypedSpec().Value.UpgradeStrategyConfig = &specs.MachineSetSpec_UpdateStrategyConfig{
							Rolling: &specs.MachineSetSpec_RollingUpdateStrategyConfig{
								MaxParallelism: 2,
							},
						}

						return nil
					})
				require.NoError(t, err)

				rtestutils.AssertResource(ctx, t, st, clusterName,
					func(res *omni.UpgradeRollout, assertions *assert.Assertions) {
						assertions.Equal(int32(2), res.TypedSpec().Value.MachineSetsUpgradeQuota[workerMachineSetID])
						assertions.Equal(int32(1), res.TypedSpec().Value.MachineSetsUpgradeQuota[cpMachineSetID])
					})

				// A not ready machine is counted cluster wide and subtracted from the quota of every
				// machine set, so one machine going not ready (a control plane here) costs the worker
				// set one of its two slots and zeroes out the control plane set, whose entry drops
				// from the map entirely.
				rmock.Mock[*omni.ClusterMachineStatus](ctx, t, st, testoptions.SameID(machines[0]),
					testoptions.Modify(func(res *omni.ClusterMachineStatus) error {
						helpers.CopyAllLabels(machines[0], res)

						res.TypedSpec().Value.Stage = specs.ClusterMachineStatusSpec_BOOTING
						res.TypedSpec().Value.Ready = false

						return nil
					}))

				rtestutils.AssertResource(ctx, t, st, clusterName,
					func(res *omni.UpgradeRollout, assertions *assert.Assertions) {
						assertions.Equal(int32(1), res.TypedSpec().Value.MachineSetsUpgradeQuota[workerMachineSetID])
						assertions.NotContains(res.TypedSpec().Value.MachineSetsUpgradeQuota, cpMachineSetID)
					})

				// Upgrade the workers only, the control planes are already on the new version.
				rmock.Mock[*omni.Cluster](ctx, t, st, testoptions.WithID(clusterName),
					testoptions.Modify(func(res *omni.Cluster) error {
						res.TypedSpec().Value.TalosVersion = constants.AnotherTalosVersion

						return nil
					}))

				for _, machine := range machines[:3] {
					rmock.Mock[*omni.SchematicConfiguration](ctx, t, st, testoptions.SameID(machine),
						testoptions.Modify(func(res *omni.SchematicConfiguration) error {
							res.TypedSpec().Value.TalosVersion = constants.AnotherTalosVersion

							return nil
						}))

					rmock.Mock[*omni.ClusterMachineConfigStatus](ctx, t, st, testoptions.SameID(machine),
						testoptions.Modify(func(res *omni.ClusterMachineConfigStatus) error {
							res.TypedSpec().Value.TalosVersion = constants.AnotherTalosVersion

							return nil
						}))
				}

				rtestutils.AssertResource(ctx, t, st, clusterName,
					func(res *omni.TalosUpgradeStatus, assertions *assert.Assertions) {
						assertions.Equal(specs.TalosUpgradeStatusSpec_Upgrading, res.TypedSpec().Value.Phase)
					})

				rtestutils.AssertResource(ctx, t, st, clusterName,
					func(res *omni.UpgradeRollout, assertions *assert.Assertions) {
						assertions.Equal(int32(1), res.TypedSpec().Value.MachineSetsUpgradeQuota[workerMachineSetID])
					})

				// A rebooting worker reduces the quota until it is seen as holding the upgrade lock, which already takes a slot.
				upgradingWorker := machines[3]

				rmock.Mock[*omni.ClusterMachineStatus](ctx, t, st, testoptions.SameID(upgradingWorker),
					testoptions.Modify(func(res *omni.ClusterMachineStatus) error {
						helpers.CopyAllLabels(upgradingWorker, res)
						res.Metadata().Labels().Set(omni.ClusterMachineStatusLabelNodeName, "upgrading-worker")

						res.TypedSpec().Value.Stage = specs.ClusterMachineStatusSpec_REBOOTING

						return nil
					}))

				rtestutils.AssertResource(ctx, t, st, clusterName,
					func(res *omni.UpgradeRollout, assertions *assert.Assertions) {
						assertions.Empty(res.TypedSpec().Value.MachineSetsUpgradeQuota)
					})

				require.NoError(t, st.AddFinalizer(ctx, upgradingWorker.Metadata(), machineconfig.UpgradeFinalizer))

				rtestutils.AssertResource(ctx, t, st, clusterName,
					func(res *omni.TalosUpgradeStatus, assertions *assert.Assertions) {
						assertions.Equal("current machine: upgrading-worker", res.TypedSpec().Value.Step)
					})

				t.Cleanup(func() {
					require.NoError(t, st.RemoveFinalizer(context.WithoutCancel(ctx), upgradingWorker.Metadata(), machineconfig.UpgradeFinalizer))
				})

				rtestutils.AssertResource(ctx, t, st, clusterName,
					func(res *omni.UpgradeRollout, assertions *assert.Assertions) {
						assertions.Equal(int32(1), res.TypedSpec().Value.MachineSetsUpgradeQuota[workerMachineSetID])
					})
			},
		)
	})

	// The health checks must wait for a rebooting machine which holds the upgrade lock but is not in outdatedMachines.upgrading,
	// as it has no schematic yet.
	t.Run("healthChecksWaitForUpgradeLock", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithTimeout(t.Context(), time.Second*15)
		t.Cleanup(cancel)

		kubernetesRuntime := &fakeKubernetesRuntime{}

		testutils.WithRuntime(
			ctx, t, testutils.TestOptions{},
			func(_ context.Context, testContext testutils.TestContext) {
				require.NoError(t, testContext.Runtime.RegisterQController(talosupgrade.NewStatusController(kubernetesRuntime)))
			},
			func(ctx context.Context, testContext testutils.TestContext) {
				st := testContext.State
				clusterName := "talos-upgrade-health-checks-lock"

				cluster, machines := createCluster(ctx, t, st, clusterName, 3, 2,
					testoptions.WithTalosVersion(constants.DefaultTalosVersion))

				rtestutils.AssertResource(ctx, t, st, clusterName,
					func(res *omni.TalosUpgradeStatus, assertions *assert.Assertions) {
						assertions.Equal(specs.TalosUpgradeStatusSpec_Done, res.TypedSpec().Value.Phase)
					})

				healthCheck := omni.NewKubernetesHealthCheck("health-check")
				healthCheck.Metadata().Labels().Set(omni.LabelCluster, clusterName)

				require.NoError(t, st.Create(ctx, healthCheck))

				lockHolder := machines[3]

				rmock.Mock[*omni.ClusterMachineConfigStatus](ctx, t, st, testoptions.SameID(lockHolder),
					testoptions.Modify(func(res *omni.ClusterMachineConfigStatus) error {
						res.TypedSpec().Value.SchematicId = ""

						return nil
					}))

				rmock.Mock[*omni.ClusterMachineStatus](ctx, t, st, testoptions.SameID(lockHolder),
					testoptions.Modify(func(res *omni.ClusterMachineStatus) error {
						res.TypedSpec().Value.Stage = specs.ClusterMachineStatusSpec_REBOOTING
						res.TypedSpec().Value.Ready = false

						return nil
					}))

				// wait for the controller to see the lock holder as not ready
				rtestutils.AssertResource(ctx, t, st, clusterName,
					func(res *omni.UpgradeRollout, assertions *assert.Assertions) {
						assertions.NotContains(res.TypedSpec().Value.MachineSetsUpgradeQuota, omni.WorkersResourceID(clusterName))
					})

				require.NoError(t, st.AddFinalizer(ctx, lockHolder.Metadata(), machineconfig.UpgradeFinalizer))

				// wait for the controller to see the upgrade lock, before the upgrade starts
				rtestutils.AssertResource(ctx, t, st, clusterName,
					func(res *omni.UpgradeRollout, assertions *assert.Assertions) {
						assertions.Contains(res.TypedSpec().Value.MachineSetsUpgradeQuota, omni.WorkersResourceID(clusterName))
					})

				// Upgrade the workers only, the control planes are already on the new version.
				rmock.Mock[*omni.Cluster](ctx, t, st, testoptions.SameID(cluster),
					testoptions.Modify(func(res *omni.Cluster) error {
						res.TypedSpec().Value.TalosVersion = constants.AnotherTalosVersion

						return nil
					}))

				for _, machine := range machines[:3] {
					rmock.Mock[*omni.SchematicConfiguration](ctx, t, st, testoptions.SameID(machine),
						testoptions.Modify(func(res *omni.SchematicConfiguration) error {
							res.TypedSpec().Value.TalosVersion = constants.AnotherTalosVersion

							return nil
						}))

					rmock.Mock[*omni.ClusterMachineConfigStatus](ctx, t, st, testoptions.SameID(machine),
						testoptions.Modify(func(res *omni.ClusterMachineConfigStatus) error {
							res.TypedSpec().Value.TalosVersion = constants.AnotherTalosVersion

							return nil
						}))
				}

				// running the health checks fails the reconcile, so the status is only updated if they are skipped
				rtestutils.AssertResource(ctx, t, st, clusterName,
					func(res *omni.TalosUpgradeStatus, assertions *assert.Assertions) {
						assertions.Equal(specs.TalosUpgradeStatusSpec_Upgrading, res.TypedSpec().Value.Phase)
					})

				// no machine may start upgrading while the health checks are skipped: the slot the lock holder frees
				// must not be taken before the health checks run again
				rtestutils.AssertResource(ctx, t, st, clusterName,
					func(res *omni.UpgradeRollout, assertions *assert.Assertions) {
						assertions.Empty(res.TypedSpec().Value.MachineSetsUpgradeQuota)
					})

				assert.Zero(t, kubernetesRuntime.getClientCalls.Load())

				require.NoError(t, st.RemoveFinalizer(ctx, lockHolder.Metadata(), machineconfig.UpgradeFinalizer))

				rmock.Mock[*omni.ClusterMachineStatus](ctx, t, st, testoptions.SameID(lockHolder),
					testoptions.Modify(func(res *omni.ClusterMachineStatus) error {
						res.TypedSpec().Value.Stage = specs.ClusterMachineStatusSpec_RUNNING
						res.TypedSpec().Value.Ready = true

						return nil
					}))

				assert.EventuallyWithT(t, func(collect *assert.CollectT) {
					assert.NotZero(collect, kubernetesRuntime.getClientCalls.Load())
				}, 10*time.Second, 50*time.Millisecond)
			},
		)
	})

	// A cluster without Kubernetes has no workload cluster to run the healthchecks in, so a healthcheck doesn't hold its upgrade.
	t.Run("healthChecksSkippedWithoutKubernetes", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithTimeout(t.Context(), time.Second*15)
		t.Cleanup(cancel)

		kubernetesRuntime := &fakeKubernetesRuntime{}

		testutils.WithRuntime(
			ctx, t, testutils.TestOptions{},
			func(_ context.Context, testContext testutils.TestContext) {
				require.NoError(t, testContext.Runtime.RegisterQController(talosupgrade.NewStatusController(kubernetesRuntime)))
			},
			func(ctx context.Context, testContext testutils.TestContext) {
				st := testContext.State
				clusterName := "talos-upgrade-health-checks-no-kubernetes"

				cluster, machines := createCluster(ctx, t, st, clusterName, 1, 1,
					testoptions.WithTalosVersion(constants.DefaultTalosVersion),
					testoptions.Modify(func(res *omni.Cluster) error {
						res.TypedSpec().Value.KubernetesVersion = ""
						res.TypedSpec().Value.Features = &specs.ClusterSpec_Features{Kubernetes: specs.FeatureState_FEATURE_STATE_DISABLED}

						return nil
					}))

				// wait for the controller to see all machines: otherwise it can reconcile the version change below without them,
				// consider the upgrade done, and then see the machines as outdated, which means reverting
				for _, machine := range machines {
					rtestutils.AssertResource(ctx, t, st, machine.Metadata().ID(),
						func(res *omni.ClusterMachineTalosVersion, assertions *assert.Assertions) {
							assertions.Equal(constants.DefaultTalosVersion, res.TypedSpec().Value.TalosVersion)
							assertions.Equal(defaultSchematic, res.TypedSpec().Value.SchematicId)
						})
				}

				rtestutils.AssertResource(ctx, t, st, clusterName,
					func(res *omni.TalosUpgradeStatus, assertions *assert.Assertions) {
						assertions.Equal(specs.TalosUpgradeStatusSpec_Done, res.TypedSpec().Value.Phase)
						assertions.Equal(constants.DefaultTalosVersion, res.TypedSpec().Value.LastUpgradeVersion)
					})

				// e.g. created before the cluster, which is not rejected
				healthCheck := omni.NewKubernetesHealthCheck("health-check-no-kubernetes")
				healthCheck.Metadata().Labels().Set(omni.LabelCluster, clusterName)

				require.NoError(t, st.Create(ctx, healthCheck))

				rmock.Mock[*omni.Cluster](ctx, t, st, testoptions.SameID(cluster),
					testoptions.Modify(func(res *omni.Cluster) error {
						res.TypedSpec().Value.TalosVersion = constants.AnotherTalosVersion

						return nil
					}))

				rtestutils.AssertResource(ctx, t, st, clusterName,
					func(res *omni.TalosUpgradeStatus, assertions *assert.Assertions) {
						assertions.Equal(specs.TalosUpgradeStatusSpec_Upgrading, res.TypedSpec().Value.Phase)
					})

				// the rollout is not held by the healthcheck
				rtestutils.AssertResource(ctx, t, st, clusterName,
					func(res *omni.UpgradeRollout, assertions *assert.Assertions) {
						assertions.NotEmpty(res.TypedSpec().Value.MachineSetsUpgradeQuota)
					})

				assert.Zero(t, kubernetesRuntime.getClientCalls.Load())
			},
		)
	})

	// Tests that when control planes are upgrading (outdated), the worker machine set
	// gets zero quota in the UpgradeRollout.
	t.Run("upgradeRolloutControlPlaneFirst", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithTimeout(t.Context(), time.Second*15)
		t.Cleanup(cancel)

		testutils.WithRuntime(
			ctx, t, testutils.TestOptions{}, addControllers,
			func(ctx context.Context, testContext testutils.TestContext) {
				st := testContext.State
				clusterName := "talos-upgrade-rollout-cp-first"
				talosVersion := constants.DefaultTalosVersion
				anotherTalosVersion := constants.AnotherTalosVersion

				rmock.Mock[*omni.TalosVersion](ctx, t, st, testoptions.WithID(talosVersion))

				cluster, machines := createCluster(ctx, t, st, clusterName, 1, 2,
					testoptions.WithTalosVersion(talosVersion))

				workerMachineSetID := omni.WorkersResourceID(clusterName)
				cpMachineSetID := omni.ControlPlanesResourceID(clusterName)

				// Wait for initial Done state.
				rtestutils.AssertResource(ctx, t, st, clusterName,
					func(res *omni.TalosUpgradeStatus, assertions *assert.Assertions) {
						assertions.Equal(specs.TalosUpgradeStatusSpec_Done, res.TypedSpec().Value.Phase)
					})

				// Change cluster version.
				rmock.Mock[*omni.Cluster](ctx, t, st, testoptions.SameID(cluster),
					testoptions.Modify(func(res *omni.Cluster) error {
						res.TypedSpec().Value.TalosVersion = anotherTalosVersion

						return nil
					}))

				// Update schematics to new version for all machines.
				rmock.MockList[*omni.SchematicConfiguration](ctx, t, st,
					testoptions.IDs(xslices.Map(machines, func(m *omni.ClusterMachine) resource.ID { return m.Metadata().ID() })),
					testoptions.ItemOptions(
						testoptions.Modify(func(res *omni.SchematicConfiguration) error {
							res.TypedSpec().Value.TalosVersion = anotherTalosVersion

							return nil
						}),
					))

				// Create MachinePendingUpdates for all machines.
				for _, machine := range machines {
					rmock.Mock[*omni.MachinePendingUpdates](
						ctx, t, st,
						testoptions.WithID(machine.Metadata().ID()),
						testoptions.Modify(func(res *omni.MachinePendingUpdates) error {
							res.Metadata().Labels().Set(omni.LabelCluster, clusterName)
							res.TypedSpec().Value.Upgrade = &specs.MachinePendingUpdatesSpec_Upgrade{
								FromVersion: talosVersion,
								ToVersion:   anotherTalosVersion,
							}

							return nil
						}),
					)
				}

				// With control planes outdated, workers should get zero quota.
				// CP quota remains non-zero (control planes upgrade first).
				rtestutils.AssertResource(ctx, t, st, clusterName,
					func(res *omni.UpgradeRollout, assertions *assert.Assertions) {
						assertions.Equal(int32(0), res.TypedSpec().Value.MachineSetsUpgradeQuota[workerMachineSetID])
						assertions.Equal(int32(1), res.TypedSpec().Value.MachineSetsUpgradeQuota[cpMachineSetID])
					})
			},
		)
	})

	// Tests that ClusterMachineTalosVersion is reconciled from SchematicConfiguration:
	// - created when schematic exists with matching version
	// - updated when schematic changes (same version, different schematic ID)
	// - updated when SchematicConfiguration version is updated to match cluster version
	// - destroyed when SchematicConfiguration is removed (machine removed from cluster)
	t.Run("reconcileTalosVersions", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithTimeout(t.Context(), time.Second*15)
		t.Cleanup(cancel)

		testutils.WithRuntime(
			ctx, t, testutils.TestOptions{}, addControllers,
			func(ctx context.Context, testContext testutils.TestContext) {
				st := testContext.State
				clusterName := "talos-upgrade-versions"
				talosVersion := constants.DefaultTalosVersion
				anotherTalosVersion := constants.AnotherTalosVersion
				altSchematic := "c6ee5f479027e5ca84e5518c3a56d62e2283b6d30a5846e6295aa7113735df40"

				cluster, machines := createCluster(ctx, t, st, clusterName, 2, 1,
					testoptions.WithTalosVersion(talosVersion))

				// All machines should get ClusterMachineTalosVersion with the cluster's version and default schematic.
				for _, machine := range machines {
					rtestutils.AssertResource(ctx, t, st, machine.Metadata().ID(),
						func(res *omni.ClusterMachineTalosVersion, assertions *assert.Assertions) {
							assertions.Equal(talosVersion, res.TypedSpec().Value.TalosVersion)
							assertions.Equal(defaultSchematic, res.TypedSpec().Value.SchematicId)
						})
				}

				// Change schematic for one machine (same version, different schematic).
				rmock.Mock[*omni.SchematicConfiguration](ctx, t, st, testoptions.SameID(machines[1]),
					testoptions.Modify(func(res *omni.SchematicConfiguration) error {
						res.TypedSpec().Value.TalosVersion = talosVersion
						res.TypedSpec().Value.SchematicId = altSchematic
						res.TypedSpec().Value.AcceptedIds = []string{defaultSchematic}

						return nil
					}))

				// That machine's ClusterMachineTalosVersion should reflect the new schematic and the accepted one.
				rtestutils.AssertResource(ctx, t, st, machines[1].Metadata().ID(),
					func(res *omni.ClusterMachineTalosVersion, assertions *assert.Assertions) {
						assertions.Equal(altSchematic, res.TypedSpec().Value.SchematicId)
						assertions.Equal([]string{defaultSchematic}, res.TypedSpec().Value.AcceptedIds)
					})

				// Change cluster version and update schematics accordingly.
				rmock.Mock[*omni.Cluster](ctx, t, st, testoptions.SameID(cluster),
					testoptions.Modify(func(res *omni.Cluster) error {
						res.TypedSpec().Value.TalosVersion = anotherTalosVersion

						return nil
					}))

				// Update schematics to new version.
				rmock.MockList[*omni.SchematicConfiguration](ctx, t, st,
					testoptions.IDs(xslices.Map(machines, func(m *omni.ClusterMachine) resource.ID { return m.Metadata().ID() })),
					testoptions.ItemOptions(
						testoptions.Modify(func(res *omni.SchematicConfiguration) error {
							res.TypedSpec().Value.TalosVersion = anotherTalosVersion

							return nil
						}),
					))

				// ClusterMachineTalosVersion should be updated with the new version.
				for _, machine := range machines {
					rtestutils.AssertResource(ctx, t, st, machine.Metadata().ID(),
						func(res *omni.ClusterMachineTalosVersion, assertions *assert.Assertions) {
							assertions.Equal(anotherTalosVersion, res.TypedSpec().Value.TalosVersion)
						})
				}

				// Remove one machine from the cluster — its SchematicConfiguration is destroyed.
				removedMachine := machines[0]

				rmock.Destroy[*omni.MachineSetNode](ctx, t, st, []string{removedMachine.Metadata().ID()})
				rmock.Destroy[*omni.ClusterMachine](ctx, t, st, []string{removedMachine.Metadata().ID()})
				rmock.Destroy[*omni.ClusterMachineStatus](ctx, t, st, []string{removedMachine.Metadata().ID()})
				rmock.Destroy[*omni.SchematicConfiguration](ctx, t, st, []string{removedMachine.Metadata().ID()})
				rmock.Destroy[*omni.ClusterMachineConfigStatus](ctx, t, st, []string{removedMachine.Metadata().ID()})

				rmock.Mock[*omni.Cluster](ctx, t, st, testoptions.SameID(cluster),
					testoptions.Modify(func(res *omni.Cluster) error {
						res.Metadata().Annotations().Set("test-poke-reconcile", "1")

						return nil
					}))

				// ClusterMachineTalosVersion for the removed machine should be cleaned up.
				rtestutils.AssertNoResource[*omni.ClusterMachineTalosVersion](ctx, t, st, removedMachine.Metadata().ID())

				// Other machines should still have their ClusterMachineTalosVersion.
				for _, machine := range machines[1:] {
					rtestutils.AssertResource(ctx, t, st, machine.Metadata().ID(),
						func(_ *omni.ClusterMachineTalosVersion, _ *assert.Assertions) {})
				}

				destroyCluster(ctx, t, st, clusterName)
			},
		)
	})

	// Tests that a SchematicConfiguration not yet computed for the cluster (no cluster label) is not published
	// as the ClusterMachineTalosVersion, even if its Talos version matches the cluster version.
	// It carries the schematic id of whatever the machine runs, e.g. a stock cloud image, which must not end up as the install image.
	t.Run("reconcileTalosVersionsSchematicNotComputedForCluster", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithTimeout(t.Context(), time.Second*15)
		t.Cleanup(cancel)

		testutils.WithRuntime(
			ctx, t, testutils.TestOptions{}, addControllers,
			func(ctx context.Context, testContext testutils.TestContext) {
				st := testContext.State
				clusterName := "talos-upgrade-unlabeled-schematic"
				talosVersion := constants.DefaultTalosVersion
				stockSchematic := "376567988ad370138ad8b2698212367b8edcb69b5fd68c80be1f2ec7d603b4ba"
				clusterSchematic := "c6ee5f479027e5ca84e5518c3a56d62e2283b6d30a5846e6295aa7113735df40"

				cluster, machines := createCluster(ctx, t, st, clusterName, 1, 0,
					testoptions.WithTalosVersion(talosVersion))

				existingMachine := machines[0]

				rtestutils.AssertResource(ctx, t, st, existingMachine.Metadata().ID(),
					func(res *omni.ClusterMachineTalosVersion, assertions *assert.Assertions) {
						assertions.Equal(defaultSchematic, res.TypedSpec().Value.SchematicId)
					})

				// Add a machine to the cluster. Its schematic configuration was computed before it was allocated:
				// no cluster label, the schematic id of what it runs.
				// The id sorts before the existing machine, so it is reconciled first within a pass.
				newMachineID := fmt.Sprintf("node-%s-added-0", clusterName)

				cpMachineSet := omni.NewMachineSet(omni.ControlPlanesResourceID(clusterName))

				rmock.Mock[*omni.MachineSetNode](ctx, t, st,
					testoptions.WithID(newMachineID),
					testoptions.LabelCluster(cluster),
					testoptions.LabelMachineSet(cpMachineSet),
					testoptions.EmptyLabel(omni.LabelControlPlaneRole),
				)

				rmock.Mock[*omni.ClusterMachine](ctx, t, st,
					testoptions.WithID(newMachineID),
					testoptions.LabelCluster(cluster),
					testoptions.LabelMachineSet(cpMachineSet),
					testoptions.EmptyLabel(omni.LabelControlPlaneRole),
				)

				rmock.Mock[*omni.SchematicConfiguration](ctx, t, st,
					testoptions.WithID(newMachineID),
					testoptions.Modify(func(res *omni.SchematicConfiguration) error {
						res.TypedSpec().Value.TalosVersion = talosVersion
						res.TypedSpec().Value.SchematicId = stockSchematic

						return nil
					}))

				// Change the existing machine's schematic: once it is published, the pass that published it has also seen the new machine.
				rmock.Mock[*omni.SchematicConfiguration](ctx, t, st, testoptions.SameID(existingMachine),
					testoptions.Modify(func(res *omni.SchematicConfiguration) error {
						res.TypedSpec().Value.SchematicId = clusterSchematic

						return nil
					}))

				rtestutils.AssertResource(ctx, t, st, existingMachine.Metadata().ID(),
					func(res *omni.ClusterMachineTalosVersion, assertions *assert.Assertions) {
						assertions.Equal(clusterSchematic, res.TypedSpec().Value.SchematicId)
					})

				rtestutils.AssertNoResource[*omni.ClusterMachineTalosVersion](ctx, t, st, newMachineID)

				// The schematic controller computes the schematic for the cluster.
				rmock.Mock[*omni.SchematicConfiguration](ctx, t, st,
					testoptions.WithID(newMachineID),
					testoptions.Modify(func(res *omni.SchematicConfiguration) error {
						res.Metadata().Labels().Set(omni.LabelCluster, cluster.Metadata().ID())

						res.TypedSpec().Value.SchematicId = clusterSchematic

						return nil
					}))

				rtestutils.AssertResource(ctx, t, st, newMachineID,
					func(res *omni.ClusterMachineTalosVersion, assertions *assert.Assertions) {
						assertions.Equal(talosVersion, res.TypedSpec().Value.TalosVersion)
						assertions.Equal(clusterSchematic, res.TypedSpec().Value.SchematicId)
					})

				destroyCluster(ctx, t, st, clusterName)
			},
		)
	})

	// Tests that when a cluster is deleted, the controller cleans up
	// ClusterMachineTalosVersion and UpgradeRollout resources.
	t.Run("finalization", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithTimeout(t.Context(), time.Second*15)
		t.Cleanup(cancel)

		testutils.WithRuntime(
			ctx, t, testutils.TestOptions{}, addControllers,
			func(ctx context.Context, testContext testutils.TestContext) {
				st := testContext.State
				clusterName := "talos-upgrade-finalization"

				_, machines := createCluster(ctx, t, st, clusterName, 2, 1,
					testoptions.WithTalosVersion(constants.DefaultTalosVersion))

				// Wait for ClusterMachineTalosVersion and UpgradeRollout to be created.
				for _, machine := range machines {
					rtestutils.AssertResource[*omni.ClusterMachineTalosVersion](ctx, t, st, machine.Metadata().ID(),
						func(_ *omni.ClusterMachineTalosVersion, _ *assert.Assertions) {})
				}

				rtestutils.AssertResource[*omni.UpgradeRollout](ctx, t, st, clusterName,
					func(_ *omni.UpgradeRollout, _ *assert.Assertions) {})

				// Destroy the cluster — triggers finalizer removal flow.
				destroyCluster(ctx, t, st, clusterName)

				// ClusterMachineTalosVersion should all be cleaned up.
				for _, machine := range machines {
					rtestutils.AssertNoResource[*omni.ClusterMachineTalosVersion](ctx, t, st, machine.Metadata().ID())
				}

				// UpgradeRollout should be destroyed too.
				rtestutils.AssertNoResource[*omni.UpgradeRollout](ctx, t, st, clusterName)
			},
		)
	})

	// Tests the schematic-only update path (no version change):
	// Phase should be UpdatingMachineSchematics when schematics change without a version bump.
	t.Run("schematicUpdate", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithTimeout(t.Context(), time.Second*15)
		t.Cleanup(cancel)

		testutils.WithRuntime(
			ctx, t, testutils.TestOptions{}, addControllers,
			func(ctx context.Context, testContext testutils.TestContext) {
				st := testContext.State
				clusterName := "talos-upgrade-schematic"
				talosVersion := constants.DefaultTalosVersion
				altSchematic := "c6ee5f479027e5ca84e5518c3a56d62e2283b6d30a5846e6295aa7113735df40"

				rmock.Mock[*omni.TalosVersion](ctx, t, st, testoptions.WithID(talosVersion))

				_, machines := createCluster(ctx, t, st, clusterName, 1, 1,
					testoptions.WithTalosVersion(talosVersion))

				// Wait for initial Done state.
				rtestutils.AssertResource(ctx, t, st, clusterName,
					func(res *omni.TalosUpgradeStatus, assertions *assert.Assertions) {
						assertions.Equal(specs.TalosUpgradeStatusSpec_Done, res.TypedSpec().Value.Phase)
					})

				// Create pending updates indicating a schematic change (same version, different schematic).
				for _, machine := range machines {
					rmock.Mock[*omni.MachinePendingUpdates](
						ctx, t, st,
						testoptions.WithID(machine.Metadata().ID()),
						testoptions.Modify(func(res *omni.MachinePendingUpdates) error {
							res.Metadata().Labels().Set(omni.LabelCluster, clusterName)
							res.TypedSpec().Value.Upgrade = &specs.MachinePendingUpdatesSpec_Upgrade{
								FromVersion:   talosVersion,
								ToVersion:     talosVersion,
								FromSchematic: defaultSchematic,
								ToSchematic:   altSchematic,
							}

							return nil
						}),
					)
				}

				// Schematic-only update should yield UpdatingMachineSchematics phase.
				rtestutils.AssertResource(ctx, t, st, clusterName,
					func(res *omni.TalosUpgradeStatus, assertions *assert.Assertions) {
						assertions.Equal(specs.TalosUpgradeStatusSpec_UpdatingMachineSchematics, res.TypedSpec().Value.Phase)
						assertions.Contains(res.TypedSpec().Value.Status, "updating machines")
					})
			},
		)
	})

	// Tests a revert of machines whose schematic changes only because the join config moved into it: the schematic they run
	// is accepted, so the phase must stay Reverting, which skips the health checks to let a broken cluster be rolled back.
	t.Run("revertWithAcceptedSchematic", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithTimeout(t.Context(), time.Second*15)
		t.Cleanup(cancel)

		testutils.WithRuntime(
			ctx, t, testutils.TestOptions{}, addControllers,
			func(ctx context.Context, testContext testutils.TestContext) {
				st := testContext.State
				clusterName := "talos-upgrade-revert-accepted"
				talosVersion := constants.DefaultTalosVersion
				desiredSchematic := "c6ee5f479027e5ca84e5518c3a56d62e2283b6d30a5846e6295aa7113735df40"

				rmock.Mock[*omni.TalosVersion](ctx, t, st, testoptions.WithID(talosVersion))

				_, machines := createCluster(ctx, t, st, clusterName, 1, 1,
					testoptions.WithTalosVersion(talosVersion))

				rtestutils.AssertResource(ctx, t, st, clusterName,
					func(res *omni.TalosUpgradeStatus, assertions *assert.Assertions) {
						assertions.Equal(specs.TalosUpgradeStatusSpec_Done, res.TypedSpec().Value.Phase)
					})

				for _, machine := range machines {
					rmock.Mock[*omni.SchematicConfiguration](ctx, t, st, testoptions.SameID(machine),
						testoptions.Modify(func(res *omni.SchematicConfiguration) error {
							res.TypedSpec().Value.TalosVersion = talosVersion
							res.TypedSpec().Value.SchematicId = desiredSchematic
							res.TypedSpec().Value.AcceptedIds = []string{defaultSchematic}

							return nil
						}))

					rtestutils.AssertResource(ctx, t, st, machine.Metadata().ID(),
						func(res *omni.ClusterMachineTalosVersion, assertions *assert.Assertions) {
							assertions.Equal([]string{defaultSchematic}, res.TypedSpec().Value.AcceptedIds)
						})
				}

				// the machines still run an older version and the schematic they run, which is accepted
				for _, machine := range machines {
					rmock.Mock[*omni.MachinePendingUpdates](
						ctx, t, st,
						testoptions.WithID(machine.Metadata().ID()),
						testoptions.Modify(func(res *omni.MachinePendingUpdates) error {
							res.Metadata().Labels().Set(omni.LabelCluster, clusterName)
							res.TypedSpec().Value.Upgrade = &specs.MachinePendingUpdatesSpec_Upgrade{
								FromVersion:   "1.11.6",
								ToVersion:     talosVersion,
								FromSchematic: defaultSchematic,
								ToSchematic:   desiredSchematic,
							}

							return nil
						}),
					)
				}

				rtestutils.AssertResource(ctx, t, st, clusterName,
					func(res *omni.TalosUpgradeStatus, assertions *assert.Assertions) {
						assertions.Equal(specs.TalosUpgradeStatusSpec_Reverting, res.TypedSpec().Value.Phase)
					})
			},
		)
	})
}

func TestComposeHealthCheckJob(t *testing.T) {
	t.Parallel()

	job, err := talosupgrade.ComposeHealthCheckJob("omni-healthcheck-x", testHealthCheckJobManifest)
	require.NoError(t, err)

	// Omni owns the name, so the manifest's name is overridden
	assert.Equal(t, "omni-healthcheck-x", job.Name)
	// namespace defaults when the manifest doesn't set one
	assert.Equal(t, talosupgrade.DefaultHealthCheckNamespace, job.Namespace)
	assert.Equal(t, talosupgrade.HealthCheckRunnerName, job.Labels["app.kubernetes.io/name"])
	// the pod template carries the runner label too, so the runner pods can be cleaned up
	assert.Equal(t, talosupgrade.HealthCheckRunnerName, job.Spec.Template.Labels["app.kubernetes.io/name"])
	assert.NotEmpty(t, job.Annotations[talosupgrade.HealthCheckConfigHashAnnotation])

	// the user's spec is preserved
	require.NotNil(t, job.Spec.BackoffLimit)
	assert.Equal(t, int32(0), *job.Spec.BackoffLimit)
	assert.Equal(t, "my-sa", job.Spec.Template.Spec.ServiceAccountName)
	require.Len(t, job.Spec.Template.Spec.Containers, 1)
	assert.Equal(t, "alpine", job.Spec.Template.Spec.Containers[0].Image)
	// Omni defaults the termination message policy so the container's failure output can be read from the pod status
	assert.Equal(t, corev1.TerminationMessageFallbackToLogsOnError, job.Spec.Template.Spec.Containers[0].TerminationMessagePolicy)
}

func TestComposeHealthCheckJob_KeepsTerminationMessagePolicy(t *testing.T) {
	t.Parallel()

	manifest := "apiVersion: batch/v1\nkind: Job\nspec:\n  template:\n    spec:\n      containers:\n        - name: check\n          image: alpine\n          terminationMessagePolicy: File\n"

	job, err := talosupgrade.ComposeHealthCheckJob("omni-healthcheck-x", manifest)
	require.NoError(t, err)

	// the user's explicit choice is preserved
	assert.Equal(t, corev1.TerminationMessageReadFile, job.Spec.Template.Spec.Containers[0].TerminationMessagePolicy)
}

func TestFailedContainerMessage(t *testing.T) {
	t.Parallel()

	pod := func(name, message string, exitCode int32, finishedAt int64) corev1.Pod {
		return corev1.Pod{
			Name: name,
			Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{
				State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{
					ExitCode:   exitCode,
					Message:    message,
					FinishedAt: metav1.Unix(finishedAt, 0),
				}},
			}}},
		}
	}

	// the most recently finished failed container wins
	assert.Equal(t, "second failure", talosupgrade.FailedContainerMessage([]corev1.Pod{
		pod("a", "first failure", 1, 100),
		pod("b", "second failure", 1, 200),
	}))

	// successful containers are ignored
	assert.Empty(t, talosupgrade.FailedContainerMessage([]corev1.Pod{pod("a", "ignored", 0, 100)}))

	// no terminated containers -> empty
	assert.Empty(t, talosupgrade.FailedContainerMessage([]corev1.Pod{{}}))
}

func TestApplyHealthCheckOutcome(t *testing.T) {
	t.Parallel()

	spec := &specs.KubernetesHealthCheckStatusSpec{}

	for _, step := range []struct {
		output       string
		expectedLast string
		state        specs.KubernetesHealthCheckStatusSpec_State
	}{
		{state: specs.KubernetesHealthCheckStatusSpec_RUNNING},
		{state: specs.KubernetesHealthCheckStatusSpec_FAILED, output: "first", expectedLast: "first"},
		// a retry keeps the failure readable, however many times it is observed
		{state: specs.KubernetesHealthCheckStatusSpec_RUNNING, expectedLast: "first"},
		{state: specs.KubernetesHealthCheckStatusSpec_RUNNING, expectedLast: "first"},
		{state: specs.KubernetesHealthCheckStatusSpec_FAILED, output: "second", expectedLast: "second"},
		{state: specs.KubernetesHealthCheckStatusSpec_UNKNOWN, expectedLast: "second"},
		{state: specs.KubernetesHealthCheckStatusSpec_RUNNING, expectedLast: "second"},
		// the failure is kept as history once the check passes, and dropped when it runs again
		{state: specs.KubernetesHealthCheckStatusSpec_PASSED, expectedLast: "second"},
		{state: specs.KubernetesHealthCheckStatusSpec_RUNNING},
	} {
		talosupgrade.ApplyHealthCheckOutcome(spec, step.state, step.output)

		assert.Equal(t, step.state, spec.State)
		assert.Equal(t, step.expectedLast, spec.LastError)
		assert.Equal(t, step.expectedLast, spec.LastOutput)
	}
}

func TestUnschedulablePodMessage(t *testing.T) {
	t.Parallel()

	pod := func(phase corev1.PodPhase, conditions ...corev1.PodCondition) corev1.Pod {
		return corev1.Pod{Status: corev1.PodStatus{Phase: phase, Conditions: conditions}}
	}

	unschedulable := func(message string) corev1.PodCondition {
		return corev1.PodCondition{
			Type:    corev1.PodScheduled,
			Status:  corev1.ConditionFalse,
			Reason:  corev1.PodReasonUnschedulable,
			Message: message,
		}
	}

	assert.Equal(t, "0/1 nodes are available: 1 node(s) had untolerated taint(s).", talosupgrade.UnschedulablePodMessage([]corev1.Pod{
		pod(corev1.PodPending, unschedulable("0/1 nodes are available:\n1 node(s) had untolerated taint(s).")),
	}), "the scheduler's message is collapsed into a single line")

	assert.Equal(t, corev1.PodReasonUnschedulable, talosupgrade.UnschedulablePodMessage([]corev1.Pod{
		pod(corev1.PodPending, unschedulable("")),
	}), "the reason stands in for a missing message")

	assert.Equal(t, "no nodes", talosupgrade.UnschedulablePodMessage([]corev1.Pod{
		pod(corev1.PodSucceeded),
		pod(corev1.PodPending, unschedulable("no nodes")),
	}), "a pod of an earlier attempt doesn't hide a stuck one")

	assert.Empty(t, talosupgrade.UnschedulablePodMessage([]corev1.Pod{
		pod(corev1.PodPending, corev1.PodCondition{Type: corev1.PodScheduled, Status: corev1.ConditionTrue}),
	}), "a scheduled pod still pulling its image is not stuck on scheduling")

	assert.Empty(t, talosupgrade.UnschedulablePodMessage([]corev1.Pod{
		pod(corev1.PodPending, corev1.PodCondition{Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: "SchedulingGated"}),
	}), "only unschedulable pods are reported")

	assert.Empty(t, talosupgrade.UnschedulablePodMessage(nil))
}

func TestComposeHealthCheckJob_KeepsPodTemplateLabels(t *testing.T) {
	t.Parallel()

	manifest := "apiVersion: batch/v1\nkind: Job\nspec:\n  template:\n    metadata:\n      labels:\n        mine: label\n    spec:\n      containers:\n        - name: check\n          image: alpine\n"

	job, err := talosupgrade.ComposeHealthCheckJob("omni-healthcheck-x", manifest)
	require.NoError(t, err)

	// the runner label is added without dropping the user's own pod template labels
	assert.Equal(t, "label", job.Spec.Template.Labels["mine"])
	assert.Equal(t, talosupgrade.HealthCheckRunnerName, job.Spec.Template.Labels["app.kubernetes.io/name"])
}

func TestComposeHealthCheckJob_NamespaceFromManifest(t *testing.T) {
	t.Parallel()

	manifest := "apiVersion: batch/v1\nkind: Job\nmetadata:\n  namespace: custom-ns\nspec:\n  template:\n    spec:\n      containers:\n        - name: check\n          image: alpine\n"

	job, err := talosupgrade.ComposeHealthCheckJob("omni-healthcheck-x", manifest)
	require.NoError(t, err)

	assert.Equal(t, "custom-ns", job.Namespace)
}

func TestComposeHealthCheckJob_ConfigHashChangesWithManifest(t *testing.T) {
	t.Parallel()

	a, err := talosupgrade.ComposeHealthCheckJob("omni-healthcheck-x", testHealthCheckJobManifest)
	require.NoError(t, err)

	b, err := talosupgrade.ComposeHealthCheckJob("omni-healthcheck-x", testHealthCheckJobManifest+"# changed\n")
	require.NoError(t, err)

	assert.NotEqual(
		t,
		a.Annotations[talosupgrade.HealthCheckConfigHashAnnotation],
		b.Annotations[talosupgrade.HealthCheckConfigHashAnnotation],
	)
}

func TestJobConditions(t *testing.T) {
	t.Parallel()

	complete := &batchv1.Job{Status: batchv1.JobStatus{Conditions: []batchv1.JobCondition{
		{Type: batchv1.JobComplete, Status: corev1.ConditionTrue},
	}}}
	assert.True(t, talosupgrade.JobComplete(complete))
	assert.Nil(t, talosupgrade.JobFailedCondition(complete))

	failed := &batchv1.Job{Status: batchv1.JobStatus{Conditions: []batchv1.JobCondition{
		{Type: batchv1.JobFailed, Status: corev1.ConditionTrue, Reason: "BackoffLimitExceeded", Message: "Job has reached the specified backoff limit"},
	}}}
	assert.False(t, talosupgrade.JobComplete(failed))

	cond := talosupgrade.JobFailedCondition(failed)
	require.NotNil(t, cond)
	assert.Equal(t, "BackoffLimitExceeded", cond.Reason)
	assert.Equal(t, "Job has reached the specified backoff limit", cond.Message)

	// a job with a false/absent condition is neither complete nor failed
	pending := &batchv1.Job{Status: batchv1.JobStatus{Conditions: []batchv1.JobCondition{
		{Type: batchv1.JobFailed, Status: corev1.ConditionFalse},
	}}}
	assert.False(t, talosupgrade.JobComplete(pending))
	assert.Nil(t, talosupgrade.JobFailedCondition(pending))
}
