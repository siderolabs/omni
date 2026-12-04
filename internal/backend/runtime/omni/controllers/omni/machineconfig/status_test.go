// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package machineconfig_test

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cosi-project/runtime/pkg/controller/generic/qtransform"
	"github.com/cosi-project/runtime/pkg/resource"
	"github.com/cosi-project/runtime/pkg/resource/rtestutils"
	"github.com/cosi-project/runtime/pkg/safe"
	"github.com/cosi-project/runtime/pkg/state"
	"github.com/cosi-project/runtime/pkg/state/impl/inmem"
	"github.com/siderolabs/crypto/x509"
	"github.com/siderolabs/gen/xerrors"
	"github.com/siderolabs/gen/xslices"
	"github.com/siderolabs/talos/pkg/machinery/api/machine"
	"github.com/siderolabs/talos/pkg/machinery/config/configloader"
	"github.com/siderolabs/talos/pkg/machinery/config/configpatcher"
	"github.com/siderolabs/talos/pkg/machinery/config/container"
	"github.com/siderolabs/talos/pkg/machinery/config/encoder"
	"github.com/siderolabs/talos/pkg/machinery/config/types/cri"
	"github.com/siderolabs/talos/pkg/machinery/config/types/security"
	"github.com/siderolabs/talos/pkg/machinery/config/types/v1alpha1"
	"github.com/siderolabs/talos/pkg/machinery/constants"
	"github.com/siderolabs/talos/pkg/machinery/resources/block"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/emptypb"
	"google.golang.org/protobuf/types/known/timestamppb"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	ktesting "k8s.io/client-go/testing"

	"github.com/siderolabs/omni/client/api/omni/specs"
	"github.com/siderolabs/omni/client/pkg/diff"
	"github.com/siderolabs/omni/client/pkg/meta"
	"github.com/siderolabs/omni/client/pkg/omni/resources/omni"
	"github.com/siderolabs/omni/client/pkg/omni/resources/siderolink"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/omni/machineconfig"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/testutils"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/testutils/rmock"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/testutils/rmock/options"
	"github.com/siderolabs/omni/internal/backend/talos/lifecycle"
)

const (
	imageFactoryHost          = "factory-test.talos.dev"
	maintenanceMachineVersion = "1.13.0" // running in maintenance, supports the LifecycleService API
	maintenanceTargetVersion  = "1.14.0" // target install version, different minor
)

//nolint:gocognit,maintidx,gocyclo,cyclop
func TestMachineConfigStatusController(t *testing.T) {
	t.Parallel()

	addControllers := func(_ context.Context, testContext testutils.TestContext) {
		require.NoError(t, testContext.Runtime.RegisterQController(
			machineconfig.NewStatusController(testutils.NewLifecycleManager(t, testContext.State, nil), machineconfig.WithTryTimings(fastTryTimings)),
		))
	}

	awaitAllMachinesConfigured := func(ctx context.Context, t *testing.T, st state.State, clusterName string) {
		ids := rtestutils.ResourceIDs[*omni.ClusterMachine](
			ctx, t, st,
			state.WithLabelQuery(resource.LabelEqual(omni.LabelCluster, clusterName)),
		)

		rtestutils.AssertResources( // fails
			ctx,
			t,
			st,
			ids,
			func(res *omni.ClusterMachineConfigStatus, assertions *assert.Assertions) {
				assertions.NotEmpty(res.TypedSpec().Value.ClusterMachineConfigSha256, "the machine is not configured yet")
			},
		)
	}

	upgradeHandler := func(ctx context.Context, ur *machine.UpgradeRequest, st state.State, id string) (*machine.UpgradeResponse, error) {
		if err := safe.StateModify(ctx, st, omni.NewMachineStatus(id), func(res *omni.MachineStatus) error {
			urlString, tag, found := strings.Cut(ur.Image, ":")
			if !found {
				return fmt.Errorf("bad install image")
			}

			u, err := url.Parse(urlString)
			if err != nil {
				return err
			}

			parts := strings.Split(u.Path, "/")

			if !strings.HasPrefix(urlString, "ghcr.io") {
				res.TypedSpec().Value.Schematic.FullId = parts[2]
			} else {
				res.TypedSpec().Value.Schematic.FullId = ""
			}

			res.TypedSpec().Value.TalosVersion = strings.TrimLeft(tag, "v")

			return nil
		}); err != nil {
			return nil, err
		}

		return &machine.UpgradeResponse{}, nil
	}

	resetHandler := func(ctx context.Context, _ *machine.ResetRequest, st state.State, id string) (*machine.ResetResponse, error) {
		t.Logf("setting maintenance for %v", id)

		if err := safe.StateModify(
			ctx, st, omni.NewMachineStatusSnapshot(id),
			func(res *omni.MachineStatusSnapshot) error {
				res.TypedSpec().Value.MachineStatus.Stage = machine.MachineStatusEvent_MAINTENANCE

				return nil
			},
		); err != nil {
			return nil, err
		}

		return &machine.ResetResponse{}, nil
	}

	// Wait for the initial configs to be created.
	// Then update the status to simulate that machines are running.
	// Reset the machines.
	t.Run("applyReset", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithTimeout(t.Context(), time.Second*30)
		t.Cleanup(cancel)

		testutils.WithRuntime(
			ctx, t, testutils.TestOptions{}, addControllers,
			func(ctx context.Context, testContext testutils.TestContext) {
				machineServices := testutils.NewMachineServices(t, testContext.State)

				cluster, machines := createCluster(ctx, t, testContext.State, machineServices, "apply-reset", 3, 3)

				machineServices.ForEach(func(m *testutils.MachineServiceMock) {
					m.OnReset = resetHandler
				})

				ids := xslices.Map(machines, func(m *omni.ClusterMachine) string {
					return m.Metadata().ID()
				})

				awaitAllMachinesConfigured(ctx, t, testContext.State, cluster.Metadata().ID())

				machineServices.ForEach(func(machineServer *testutils.MachineServiceMock) {
					assert.GreaterOrEqual(t, len(machineServer.GetApplyRequests()), 1)
				})

				rmock.Destroy[*omni.ClusterMachineConfig](ctx, t, testContext.State, ids)

				for _, m := range ids {
					rtestutils.AssertNoResource[*omni.ClusterMachineConfigStatus](ctx, t, testContext.State, m)
				}

				machineServices.ForEach(func(machineServer *testutils.MachineServiceMock) {
					assert.GreaterOrEqual(t, len(machineServer.GetResetRequests()), 1)
				})
			},
		)
	})

	// TearDown omni.Machine resource.
	// The controller shouldn't try calling reset and remove the machine forcefully.
	t.Run("resetMachineRemoved", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithTimeout(t.Context(), time.Second*30)
		t.Cleanup(cancel)

		testutils.WithRuntime(
			ctx, t, testutils.TestOptions{}, addControllers,
			func(ctx context.Context, testContext testutils.TestContext) {
				machineServices := testutils.NewMachineServices(t, testContext.State)

				cluster, machines := createCluster(ctx, t, testContext.State, machineServices, "forced-removal", 3, 3)

				ids := xslices.Map(machines, func(m *omni.ClusterMachine) string {
					return m.Metadata().ID()
				})

				awaitAllMachinesConfigured(ctx, t, testContext.State, cluster.Metadata().ID())

				rmock.Destroy[*omni.Machine](ctx, t, testContext.State, ids[:1])
				rmock.Destroy[*omni.ClusterMachineConfig](ctx, t, testContext.State, ids[:1])

				rtestutils.AssertNoResource[*omni.ClusterMachineConfigStatus](ctx, t, testContext.State, ids[0])

				require.Len(t, machineServices.Get(ids[0]).GetResetRequests(), 0)
			},
		)
	})

	// Create a cluster with one broken control plane node.
	// The cluster teardown should still work: the broken control plane should resort to ungraceful reset.
	t.Run("retryNonGraceful", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithTimeout(t.Context(), time.Second*30)
		t.Cleanup(cancel)

		testutils.WithRuntime(
			ctx, t, testutils.TestOptions{}, addControllers,
			func(ctx context.Context, testContext testutils.TestContext) {
				machineServices := testutils.NewMachineServices(t, testContext.State)

				cluster, machines := createCluster(ctx, t, testContext.State, machineServices, "ungraceful-cp-removal", 3, 0)

				ids := xslices.Map(machines, func(m *omni.ClusterMachine) string {
					return m.Metadata().ID()
				})

				machineServices.Get(ids[2]).SetEtcdLeaveHandler(
					func(context.Context, *machine.EtcdLeaveClusterRequest) (*machine.EtcdLeaveClusterResponse, error) {
						return nil, errors.New("sowwy I'm bwoken")
					},
				)

				awaitAllMachinesConfigured(ctx, t, testContext.State, cluster.Metadata().ID())

				machineServices.ForEach(func(m *testutils.MachineServiceMock) {
					m.OnReset = resetHandler
				})

				rmock.Destroy[*omni.ClusterMachineConfig](ctx, t, testContext.State, ids)

				for _, m := range ids {
					rtestutils.AssertNoResource[*omni.ClusterMachineConfigStatus](ctx, t, testContext.State, m)
				}

				machineServices.ForEach(func(machineService *testutils.MachineServiceMock) {
					assert.GreaterOrEqual(t, len(machineService.GetResetRequests()), 1)
				})
			},
		)
	})

	// Test advanced control plane cleanup mode when NodeForceDestroyRequest is created.
	// Sometimes the machine might stuck in provisioning before it can join the etcd cluster
	// for these cases there's force destroy option that deletes the control plane even if it might hurt etcd quorum.
	// User can create this NodeForceDestroyRequest to force the control plane reset.
	t.Run("resetForceDestroy", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithTimeout(t.Context(), time.Second*30)
		t.Cleanup(cancel)

		testutils.WithRuntime(ctx, t, testutils.TestOptions{}, addControllers, func(ctx context.Context, testContext testutils.TestContext) {
			clusterName := "force-destroy"

			machineServices := testutils.NewMachineServices(t, testContext.State)

			_, machines := createCluster(ctx, t, testContext.State, machineServices, clusterName, 3, 0)

			awaitAllMachinesConfigured(ctx, t, testContext.State, clusterName)

			brokenMachineID := machines[2].Metadata().ID()

			rmock.Mock[*omni.MachineStatusSnapshot](
				ctx, t, testContext.State,
				options.WithID(brokenMachineID),
				options.Modify(func(res *omni.MachineStatusSnapshot) error {
					res.TypedSpec().Value.MachineStatus.Stage = machine.MachineStatusEvent_BOOTING

					return nil
				}),
			)

			machineServices.ForEach(func(m *testutils.MachineServiceMock) {
				m.OnReset = resetHandler
			})

			require.NoError(t, testContext.State.Create(ctx, omni.NewNodeForceDestroyRequest(brokenMachineID)))       // create a force-destroy request
			rmock.Destroy[*omni.ClusterMachineConfig](ctx, t, testContext.State, []string{brokenMachineID})           // destroy the broken machine
			rtestutils.AssertNoResource[*omni.ClusterMachineConfigStatus](ctx, t, testContext.State, brokenMachineID) // assert the broken machine is reset
			rtestutils.AssertNoResource[*omni.NodeForceDestroyRequest](ctx, t, testContext.State, brokenMachineID)    // assert the force-destroy request is cleaned up after force-destroy was done
		})
	})

	// Create a cluster with a single node and check that upgrades API is called with the correct parameters.
	t.Run("upgrades", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithTimeout(t.Context(), time.Second*30)
		t.Cleanup(cancel)

		testutils.WithRuntime(ctx, t, testutils.TestOptions{}, addControllers, func(ctx context.Context, testContext testutils.TestContext) {
			clusterName := "test-upgrades"

			machineServices := testutils.NewMachineServices(t, testContext.State)

			cluster, machines := createCluster(ctx, t, testContext.State, machineServices, clusterName, 1, 0)

			awaitAllMachinesConfigured(ctx, t, testContext.State, clusterName)

			machineServices.ForEach(func(m *testutils.MachineServiceMock) {
				m.OnUpdate = upgradeHandler
			})

			const (
				expectedTalosVersion = "1.10.1"
				expectedSchematicID  = "cccc"
			)

			rmock.MockList[*omni.MachineConfigGenOptions](
				ctx, t, testContext.State,
				options.QueryIDs[*omni.MachineSetNode](resource.LabelEqual(omni.LabelCluster, cluster.Metadata().ID())),
				options.ItemOptions(
					options.Modify(func(res *omni.MachineConfigGenOptions) error {
						res.TypedSpec().Value.InstallImage.SchematicId = expectedSchematicID
						res.TypedSpec().Value.InstallImage.TalosVersion = expectedTalosVersion

						return nil
					}),
				),
			)

			rtestutils.AssertResources(
				ctx, t, testContext.State, rtestutils.ResourceIDs[*omni.MachineStatus](ctx, t, testContext.State),
				func(res *omni.MachineStatus, assert *assert.Assertions) {
					assert.Equal(expectedTalosVersion, res.TypedSpec().Value.TalosVersion)
					assert.Equal(expectedSchematicID, res.TypedSpec().Value.Schematic.FullId)
				},
			)

			require.EventuallyWithT(t, func(collect *assert.CollectT) {
				metaDeletes := machineServices.Get(machines[0].Metadata().ID()).GetMetaDeleteKeyToCount()

				if !assert.Len(collect, metaDeletes, 1) {
					return
				}

				count, ok := metaDeletes[meta.Upgrade]

				if !assert.True(collect, ok) {
					return
				}

				if assert.Greater(collect, count, 0) {
					t.Logf("upgrade meta key deletes: %v", count)
				}
			}, time.Second*5, 50*time.Millisecond)
		})
	})

	// Verifies staged upgrade mode (workaround for Talos 1.9.1).
	t.Run("stagedUpgrade", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithTimeout(t.Context(), time.Second*30)
		t.Cleanup(cancel)

		testutils.WithRuntime(ctx, t, testutils.TestOptions{}, addControllers, func(ctx context.Context, testContext testutils.TestContext) {
			clusterName := "test-staged-upgrade"

			actualTalosVersion := "1.9.1"

			machineServices := testutils.NewMachineServices(t, testContext.State)

			_, machines := createCluster(ctx, t, testContext.State, machineServices, clusterName, 1, 0, withClusterMockOption(options.WithTalosVersion(actualTalosVersion)))

			machineServices.ForEach(func(m *testutils.MachineServiceMock) {
				m.OnUpdate = upgradeHandler
			})

			ids := xslices.Map(machines, func(m *omni.ClusterMachine) string {
				return m.Metadata().ID()
			})

			rmock.Mock[*omni.MachineConfigGenOptions](
				ctx, t, testContext.State,
				options.WithID(ids[0]),
				options.Modify(func(res *omni.MachineConfigGenOptions) error {
					res.TypedSpec().Value.InstallImage.TalosVersion = "1.9.3"

					return nil
				}),
			)

			rtestutils.AssertResources(
				ctx, t, testContext.State, ids,
				func(res *omni.MachineStatus, assert *assert.Assertions) {
					assert.Equal("1.9.3", res.TypedSpec().Value.TalosVersion)
				},
			)

			requests := machineServices.Get(ids[0]).GetUpgradeRequests()

			if assert.NotEmpty(t, requests, "no upgrade requests received") {
				for _, request := range requests {
					assert.True(t, request.Stage, "expected staged upgrade")
				}
			}
		})
	})

	// Creates a cluster with a single node, changes the schematic, checks that schematic is updated.
	// Updates the machine status to have an invalid schematic with a differing id, checks that no upgrade follows.
	t.Run("schematicChange", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithTimeout(t.Context(), time.Second*30)
		t.Cleanup(cancel)

		testutils.WithRuntime(ctx, t, testutils.TestOptions{}, addControllers, func(ctx context.Context, testContext testutils.TestContext) {
			clusterName := "test-upgrades"

			machineServices := testutils.NewMachineServices(t, testContext.State)

			_, machines := createCluster(ctx, t, testContext.State, machineServices, clusterName, 1, 0, withClusterMockOption(options.WithTalosVersion("1.10.0")))

			ids := xslices.Map(machines, func(m *omni.ClusterMachine) string {
				return m.Metadata().ID()
			})

			machineServices.ForEach(func(m *testutils.MachineServiceMock) {
				m.OnUpdate = upgradeHandler
			})

			awaitAllMachinesConfigured(ctx, t, testContext.State, clusterName)

			rmock.Mock[*omni.MachineConfigGenOptions](
				ctx, t, testContext.State,
				options.WithID(ids[0]),
				options.Modify(func(res *omni.MachineConfigGenOptions) error {
					res.TypedSpec().Value.InstallImage.SchematicId = "bbbb"

					return nil
				}),
			)

			rtestutils.AssertResources(ctx, t, testContext.State, ids, func(res *omni.MachineStatus, assert *assert.Assertions) {
				assert.Equal("bbbb", res.TypedSpec().Value.Schematic.FullId)
			})

			machineServices.Get(ids[0]).ClearUpgradeRequests()

			rmock.Mock[*omni.MachineStatus](
				ctx, t, testContext.State,
				options.WithID(ids[0]),
				options.Modify(func(res *omni.MachineStatus) error {
					res.TypedSpec().Value.Schematic.Invalid = true
					res.TypedSpec().Value.Schematic.FullId = "cccc"

					return nil
				}),
			)

			// a schematic difference never upgrades an invalid machine, the recorded schematic id is cleared instead
			rtestutils.AssertResources(ctx, t, testContext.State, ids, func(res *omni.ClusterMachineConfigStatus, assert *assert.Assertions) {
				assert.Empty(res.TypedSpec().Value.SchematicId)
			})

			assert.Empty(t, machineServices.Get(ids[0]).GetUpgradeRequests())
		})
	})

	// Creates a cluster with a single node running an accepted schematic, then changes the desired schematic twice, like a join config change does.
	// Neither change upgrades the machine, and the schematic it runs is recorded.
	t.Run("acceptedSchematic", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithTimeout(t.Context(), time.Second*30)
		t.Cleanup(cancel)

		testutils.WithRuntime(ctx, t, testutils.TestOptions{}, addControllers, func(ctx context.Context, testContext testutils.TestContext) {
			clusterName := "test-accepted-schematic"

			machineServices := testutils.NewMachineServices(t, testContext.State)

			_, machines := createCluster(ctx, t, testContext.State, machineServices, clusterName, 1, 0, withClusterMockOption(options.WithTalosVersion("1.10.0")))

			id := machines[0].Metadata().ID()

			machineServices.ForEach(func(m *testutils.MachineServiceMock) {
				m.OnUpdate = upgradeHandler
			})

			awaitAllMachinesConfigured(ctx, t, testContext.State, clusterName)

			machineStatus, err := safe.StateGetByID[*omni.MachineStatus](ctx, testContext.State, id)
			require.NoError(t, err)

			runningID := machineStatus.TypedSpec().Value.Schematic.FullId

			for _, desiredID := range []string{"desired-1", "desired-2"} {
				rmock.Mock[*omni.MachineConfigGenOptions](
					ctx, t, testContext.State,
					options.WithID(id),
					options.Modify(func(res *omni.MachineConfigGenOptions) error {
						res.TypedSpec().Value.InstallImage.SchematicId = desiredID
						res.TypedSpec().Value.AcceptedIds = []string{runningID}

						return nil
					}),
				)

				rtestutils.AssertResource(ctx, t, testContext.State, id, func(res *omni.ClusterMachineConfigStatus, assert *assert.Assertions) {
					assert.Equal(runningID, res.TypedSpec().Value.SchematicId)
				})

				assert.Never(t, func() bool {
					return len(machineServices.Get(id).GetUpgradeRequests()) > 0
				}, time.Second, 50*time.Millisecond, "the machine runs an accepted schematic, it must not be upgraded")
			}
		})
	})

	// Creates a cluster with a single node, marks it as having an invalid schematic (not provisioned via image factory),
	// verifies that configStatus.SchematicId is cleared and config changes are still applied normally.
	t.Run("invalidSchematic", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithTimeout(t.Context(), time.Second*30)
		t.Cleanup(cancel)

		testutils.WithRuntime(ctx, t, testutils.TestOptions{}, addControllers, func(ctx context.Context, testContext testutils.TestContext) {
			clusterName := "test-invalid-schematic"
			machineServices := testutils.NewMachineServices(t, testContext.State)
			_, machines := createCluster(ctx, t, testContext.State, machineServices, clusterName, 1, 0)
			require.Len(t, machines, 1)

			id := machines[0].Metadata().ID()

			awaitAllMachinesConfigured(ctx, t, testContext.State, clusterName)

			// Schematic ID should be set after initial config apply, and so should the
			// image factory host: they describe the same installed image and are
			// recorded together everywhere else.
			rtestutils.AssertResource(ctx, t, testContext.State, id, func(res *omni.ClusterMachineConfigStatus, assert *assert.Assertions) {
				assert.NotEmpty(res.TypedSpec().Value.SchematicId)
				assert.NotEmpty(res.TypedSpec().Value.ImageFactoryHost)
			})

			// Mark the machine as having an invalid schematic, with an id differing from the published one
			rmock.Mock[*omni.MachineStatus](
				ctx, t, testContext.State,
				options.WithID(id),
				options.Modify(func(res *omni.MachineStatus) error {
					res.TypedSpec().Value.Schematic.Invalid = true
					res.TypedSpec().Value.Schematic.FullId = "not-the-published-one"

					return nil
				}),
			)

			// configStatus.SchematicId should be cleared, machine should remain configured
			var sha256BeforePatch string

			rtestutils.AssertResource(ctx, t, testContext.State, id, func(res *omni.ClusterMachineConfigStatus, assert *assert.Assertions) {
				assert.Empty(res.TypedSpec().Value.SchematicId)
				assert.NotEmpty(res.TypedSpec().Value.ClusterMachineConfigSha256)

				sha256BeforePatch = res.TypedSpec().Value.ClusterMachineConfigSha256
			})

			// Apply a config change to verify the controller still processes it
			rmock.Mock[*omni.ClusterMachineConfig](
				ctx, t, testContext.State,
				options.WithID(id),
				options.Modify(func(r *omni.ClusterMachineConfig) error {
					r.TypedSpec().Value.VersionContract = "1.14"

					return r.TypedSpec().Value.SetUncompressedData([]byte(`machine:
  network:
    kubespan:
      enabled: true`))
				}),
			)

			// Config change should be applied, schematic should stay empty
			var sha256AfterPatch string

			rtestutils.AssertResource(ctx, t, testContext.State, id, func(res *omni.ClusterMachineConfigStatus, assert *assert.Assertions) {
				assert.NotEqual(sha256BeforePatch, res.TypedSpec().Value.ClusterMachineConfigSha256)
				assert.Equal("1.14", res.TypedSpec().Value.VersionContract)
				assert.Empty(res.TypedSpec().Value.SchematicId)

				sha256AfterPatch = res.TypedSpec().Value.ClusterMachineConfigSha256
			})

			machineConfig, err := safe.StateGetByID[*omni.ClusterMachineConfig](ctx, testContext.State, id)
			require.NoError(t, err)

			machineConfig.TypedSpec().Value.VersionContract = "1.13"
			require.NoError(t, testContext.State.Update(ctx, machineConfig, state.WithUpdateOwner(machineConfig.Metadata().Owner())))

			rtestutils.AssertResource(ctx, t, testContext.State, id, func(res *omni.ClusterMachineConfigStatus, assert *assert.Assertions) {
				assert.Equal(sha256AfterPatch, res.TypedSpec().Value.ClusterMachineConfigSha256)
				assert.Equal("1.13", res.TypedSpec().Value.VersionContract)
			})
		})
	})

	t.Run("configUpdatesBlockedStillPersistsStatus", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithTimeout(t.Context(), time.Second*30)
		t.Cleanup(cancel)

		testutils.WithRuntime(ctx, t, testutils.TestOptions{}, addControllers, func(ctx context.Context, testContext testutils.TestContext) {
			clusterName := "config-updates-blocked"
			machineServices := testutils.NewMachineServices(t, testContext.State)
			_, machines := createCluster(ctx, t, testContext.State, machineServices, clusterName, 1, 0)
			require.Len(t, machines, 1)

			id := machines[0].Metadata().ID()

			awaitAllMachinesConfigured(ctx, t, testContext.State, clusterName)

			var sha256BeforeBlock string

			rtestutils.AssertResource(ctx, t, testContext.State, id, func(res *omni.ClusterMachineConfigStatus, assert *assert.Assertions) {
				assert.NotEmpty(res.TypedSpec().Value.SchematicId)
				assert.NotEmpty(res.TypedSpec().Value.ClusterMachineConfigSha256)

				sha256BeforeBlock = res.TypedSpec().Value.ClusterMachineConfigSha256
			})

			rmock.Mock[*omni.MachineSetConfigStatus](
				ctx, t, testContext.State,
				options.WithID(omni.ControlPlanesResourceID(clusterName)),
				options.Modify(func(res *omni.MachineSetConfigStatus) error {
					res.TypedSpec().Value.ConfigUpdatesAllowed = false

					return nil
				}),
			)

			// Push a config change that produces a new SHA. With updates blocked, acquireConfigUpdateLock
			// will fail and the new SHA must not land on the status.
			rmock.Mock[*omni.ClusterMachineConfig](
				ctx, t, testContext.State,
				options.WithID(id),
				options.Modify(func(r *omni.ClusterMachineConfig) error {
					return r.TypedSpec().Value.SetUncompressedData([]byte(`machine:
  network:
    kubespan:
      enabled: true`))
				}),
			)

			rtestutils.AssertResource(ctx, t, testContext.State, id, func(res *omni.MachinePendingUpdates, assert *assert.Assertions) {
				assert.True(res.TypedSpec().Value.HasConfigDiff())
			})

			rmock.Mock[*omni.MachineStatus](
				ctx, t, testContext.State,
				options.WithID(id),
				options.Modify(func(res *omni.MachineStatus) error {
					res.TypedSpec().Value.Schematic.Invalid = true
					res.TypedSpec().Value.Schematic.FullId = "not-the-published-one"

					return nil
				}),
			)

			rtestutils.AssertResource(ctx, t, testContext.State, id, func(res *omni.ClusterMachineConfigStatus, assert *assert.Assertions) {
				assert.Empty(res.TypedSpec().Value.SchematicId)
				assert.Equal(sha256BeforeBlock, res.TypedSpec().Value.ClusterMachineConfigSha256)
			})

			rmock.Mock[*omni.MachineSetConfigStatus](
				ctx, t, testContext.State,
				options.WithID(omni.ControlPlanesResourceID(clusterName)),
				options.Modify(func(res *omni.MachineSetConfigStatus) error {
					res.TypedSpec().Value.ConfigUpdatesAllowed = true

					return nil
				}),
			)

			rtestutils.AssertResource(ctx, t, testContext.State, id, func(res *omni.ClusterMachineConfigStatus, assert *assert.Assertions) {
				assert.NotEqual(sha256BeforeBlock, res.TypedSpec().Value.ClusterMachineConfigSha256)
			})
		})
	})

	// Creates a cluster with the machine with secure boot mode enabled.
	// Install image should have `installer-secureboot` path.
	t.Run("secureBootInstallImage", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithTimeout(t.Context(), time.Second*30)
		t.Cleanup(cancel)

		testutils.WithRuntime(ctx, t, testutils.TestOptions{}, addControllers, func(ctx context.Context, testContext testutils.TestContext) {
			talosVersion := "1.9.0"

			clusterName := "test-secure-boot-install-image"

			machineServices := testutils.NewMachineServices(t, testContext.State)

			_, machines := createCluster(ctx, t, testContext.State, machineServices, clusterName, 1, 0, withClusterMockOption(options.WithTalosVersion(talosVersion)))

			ids := xslices.Map(machines, func(m *omni.ClusterMachine) string {
				return m.Metadata().ID()
			})

			machineServices.ForEach(func(m *testutils.MachineServiceMock) {
				m.OnUpdate = upgradeHandler
			})

			awaitAllMachinesConfigured(ctx, t, testContext.State, clusterName)

			rmock.MockList[*omni.MachineConfigGenOptions](
				ctx, t, testContext.State,
				options.QueryIDs[*omni.MachineSetNode](),
				options.ItemOptions(
					options.Modify(func(res *omni.MachineConfigGenOptions) error {
						res.TypedSpec().Value.InstallImage.SecurityState = &specs.SecurityState{
							SecureBoot:    true,
							BootedWithUki: true,
						}
						res.TypedSpec().Value.InstallImage.SchematicId = "bbbb"

						return nil
					}),
				),
			)

			rtestutils.AssertResources(ctx, t, testContext.State, ids, func(res *omni.MachineStatus, assert *assert.Assertions) {
				assert.Equal(res.TypedSpec().Value.Schematic.FullId, "bbbb")
			})

			requests := machineServices.Get(ids[0]).GetUpgradeRequests()

			require.NotEmpty(t, requests)

			// expected installer image without the platform prepended to it, as the Talos version is < 1.10.0
			expectedImage := imageFactoryHost + "/installer-secureboot/bbbb:v" + talosVersion
			for _, r := range requests {
				if r.Image != expectedImage {
					assert.Equal(t, expectedImage, r.Image)
				}
			}
		})
	})

	// Generate the ClusterMachineConfig with the error.
	// Check that ClusterMachineConfigStatus has the error copied from the ClusterMachineConfig.
	t.Run("generationErrorPropagation", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithTimeout(t.Context(), time.Second*30)
		t.Cleanup(cancel)

		testutils.WithRuntime(ctx, t, testutils.TestOptions{}, addControllers, func(ctx context.Context, testContext testutils.TestContext) {
			clusterName := "test-generation-error-propagation"

			_, machines := createCluster(ctx, t, testContext.State, testutils.NewMachineServices(t, testContext.State), clusterName, 1, 0)

			awaitAllMachinesConfigured(ctx, t, testContext.State, clusterName)

			rmock.Mock[*omni.ClusterMachineConfig](
				ctx, t, testContext.State,
				options.WithID(machines[0].Metadata().ID()),
				options.Modify(func(res *omni.ClusterMachineConfig) error {
					res.TypedSpec().Value.GenerationError = "TestGenerationErrorPropagation error"

					return res.TypedSpec().Value.SetUncompressedData(nil)
				}),
			)

			rtestutils.AssertResources(
				ctx, t, testContext.State, []string{machines[0].Metadata().ID()},
				func(res *omni.ClusterMachineConfigStatus, assert *assert.Assertions) {
					assert.Equal("TestGenerationErrorPropagation error", res.TypedSpec().Value.LastConfigError)
				},
			)

			rtestutils.AssertNoResource[*omni.MachinePendingUpdates](ctx, t, testContext.State, machines[0].Metadata().ID())
		})
	})

	// Wait for the initial configs to be created.
	// Lock the machine.
	// Update the config, check that lock works.
	// Unlock the machine see the config being applied.
	t.Run("applyLocked", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithTimeout(t.Context(), time.Second*30)
		t.Cleanup(cancel)

		testutils.WithRuntime(
			ctx, t, testutils.TestOptions{}, addControllers,
			func(ctx context.Context, testContext testutils.TestContext) {
				machineServices := testutils.NewMachineServices(t, testContext.State)

				cluster, machines := createCluster(ctx, t, testContext.State, machineServices, "apply-reset", 3, 3)

				machineServices.ForEach(func(m *testutils.MachineServiceMock) {
					m.OnReset = resetHandler
				})

				ids := xslices.Map(machines, func(m *omni.ClusterMachine) string {
					return m.Metadata().ID()
				})

				rmock.MockList[*omni.MachineSetNode](
					ctx, t, testContext.State,
					options.IDs(ids),
					options.ItemOptions(
						options.Modify(func(r *omni.MachineSetNode) error {
							r.Metadata().Annotations().Set(omni.MachineLocked, "")

							return nil
						}),
					),
				)

				awaitAllMachinesConfigured(ctx, t, testContext.State, cluster.Metadata().ID())

				machineServices.ForEach(func(machineServer *testutils.MachineServiceMock) {
					assert.GreaterOrEqual(t, len(machineServer.GetApplyRequests()), 1)
				})

				rmock.MockList[*omni.ClusterMachineConfig](
					ctx, t, testContext.State,
					options.IDs(ids),
					options.ItemOptions(
						options.Modify(func(r *omni.ClusterMachineConfig) error {
							return r.TypedSpec().Value.SetUncompressedData([]byte(`machine:
  network:
    kubespan:
      enabled: true`))
						}),
					),
				)

				rtestutils.AssertResources(ctx, t, testContext.State, ids, func(res *omni.MachinePendingUpdates, assert *assert.Assertions) {
					assert.True(res.TypedSpec().Value.HasConfigDiff())
				})

				// unlock all machines
				rmock.MockList[*omni.MachineSetNode](
					ctx, t, testContext.State,
					options.IDs(ids),
					options.ItemOptions(
						options.Modify(func(r *omni.MachineSetNode) error {
							r.Metadata().Annotations().Delete(omni.MachineLocked)

							return nil
						}),
					),
				)

				for _, id := range ids {
					rtestutils.AssertNoResource[*omni.MachinePendingUpdates](ctx, t, testContext.State, id)
				}

				rmock.Destroy[*omni.ClusterMachineConfig](ctx, t, testContext.State, ids)

				for _, m := range ids {
					rtestutils.AssertNoResource[*omni.ClusterMachineConfigStatus](ctx, t, testContext.State, m)
				}

				machineServices.ForEach(func(machineServer *testutils.MachineServiceMock) {
					assert.GreaterOrEqual(t, len(machineServer.GetResetRequests()), 1)
				})
			},
		)
	})

	t.Run("importAbortKeepsConfigPending", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithTimeout(t.Context(), time.Second*30)
		t.Cleanup(cancel)

		testutils.WithRuntime(ctx, t, testutils.TestOptions{}, addControllers, func(ctx context.Context, testContext testutils.TestContext) {
			clusterName := "import-abort"
			machineServices := testutils.NewMachineServices(t, testContext.State)
			cluster, machines := createCluster(ctx, t, testContext.State, machineServices, clusterName, 1, 0)
			require.Len(t, machines, 1)

			id := machines[0].Metadata().ID()

			awaitAllMachinesConfigured(ctx, t, testContext.State, clusterName)

			rmock.Mock[*omni.ClusterStatus](ctx, t, testContext.State, options.SameID(cluster), options.EmptyLabel(omni.LabelClusterTaintedByImporting))
			rmock.Mock[*omni.Cluster](ctx, t, testContext.State, options.SameID(cluster), options.Modify(func(res *omni.Cluster) error {
				res.Metadata().Annotations().Set(omni.ClusterLocked, "")
				res.Metadata().Annotations().Set(omni.ClusterImportIsInProgress, "")

				return nil
			}))

			setConfig := func(hostname string) {
				rmock.Mock[*omni.ClusterMachineConfig](ctx, t, testContext.State, options.WithID(id), options.Modify(func(r *omni.ClusterMachineConfig) error {
					return r.TypedSpec().Value.SetUncompressedData([]byte("machine:\n  network:\n    hostname: " + hostname))
				}))
			}

			assertPendingHostname := func(hostname string) {
				rtestutils.AssertResource(ctx, t, testContext.State, id, func(res *omni.MachinePendingUpdates, assert *assert.Assertions) {
					diff, err := res.TypedSpec().Value.GetUncompressedData()
					if !assert.NoError(err) {
						return
					}

					defer diff.Free()

					assert.Contains(string(diff.Data()), hostname)
				})
			}

			setConfig("first-hostname")

			assertPendingHostname("first-hostname")

			appliedBeforeTeardown := len(machineServices.Get(id).GetApplyRequests())

			_, err := testContext.State.Teardown(ctx, cluster.Metadata())
			require.NoError(t, err)

			setConfig("second-hostname")

			assertPendingHostname("second-hostname")

			require.Len(t, machineServices.Get(id).GetApplyRequests(), appliedBeforeTeardown, "the config of a cluster whose import is aborted must not be applied")
		})
	})

	// A config big enough to make the plaintext diff outgrow the state backend's request
	// limit must still produce a storable MachinePendingUpdates, otherwise every reconcile
	// fails on the write and the machine never gets its config.
	t.Run("largeConfigDiff", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithTimeout(t.Context(), time.Second*30)
		t.Cleanup(cancel)

		testutils.WithRuntime(
			ctx, t, testutils.TestOptions{}, addControllers,
			func(ctx context.Context, testContext testutils.TestContext) {
				machineServices := testutils.NewMachineServices(t, testContext.State)

				cluster, machines := createCluster(ctx, t, testContext.State, machineServices, "large-config-diff", 1, 1)

				ids := xslices.Map(machines, func(m *omni.ClusterMachine) string {
					return m.Metadata().ID()
				})

				// Lock the machines so the pending updates resource sticks around long
				// enough to assert on, instead of being applied and destroyed.
				rmock.MockList[*omni.MachineSetNode](
					ctx, t, testContext.State,
					options.IDs(ids),
					options.ItemOptions(
						options.Modify(func(r *omni.MachineSetNode) error {
							r.Metadata().Annotations().Set(omni.MachineLocked, "")

							return nil
						}),
					),
				)

				awaitAllMachinesConfigured(ctx, t, testContext.State, cluster.Metadata().ID())

				// One inline manifest per line, the shape that defeats a line-count bound.
				largeConfig := []byte("cluster:\n  inlineManifests:\n")
				for i := range 8 {
					largeConfig = fmt.Appendf(largeConfig, "    - name: manifest-%d\n      contents: %s\n",
						i, strings.Repeat("x", 128*1024))
				}

				rmock.MockList[*omni.ClusterMachineConfig](
					ctx, t, testContext.State,
					options.IDs(ids),
					options.ItemOptions(
						options.Modify(func(r *omni.ClusterMachineConfig) error {
							return r.TypedSpec().Value.SetUncompressedData(largeConfig)
						}),
					),
				)

				rtestutils.AssertResources(ctx, t, testContext.State, ids, func(res *omni.MachinePendingUpdates, assert *assert.Assertions) {
					buf, err := res.TypedSpec().Value.GetUncompressedData()

					assert.NoError(err)

					if err == nil {
						defer buf.Free()
					}

					assert.NotEmpty(buf.Data())
					assert.LessOrEqual(len(buf.Data()), diff.MaxBytes)
				})
			},
		)
	})

	t.Run("noPendingUpdatesStorm", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithTimeout(t.Context(), time.Second*10)
		t.Cleanup(cancel)

		testutils.WithRuntime(
			ctx, t, testutils.TestOptions{}, addControllers,
			func(ctx context.Context, testContext testutils.TestContext) {
				clusterName := "no-system-disk"

				machineServices := testutils.NewMachineServices(t, testContext.State)

				// Drop the system disk from the MachineStatus default before
				// the ClusterMachineConfig is created so the controller never
				// observes a system disk on its first reconciliation.
				cluster, machines := createCluster(
					ctx, t, testContext.State, machineServices, clusterName, 1, 0,
					withMachineStatusModifier(func(res *omni.MachineStatus) error {
						res.TypedSpec().Value.Hardware.Blockdevices = nil

						return nil
					}),
				)

				require.Len(t, machines, 1)

				id := machines[0].Metadata().ID()

				updates := make(chan state.Event, 32)

				err := testContext.State.Watch(ctx, omni.NewMachinePendingUpdates(id).Metadata(), updates)
				require.NoError(t, err)

				rmock.Mock[*omni.ClusterMachineConfigStatus](
					ctx, t, testContext.State,
					options.WithID(id),
					options.Modify(func(res *omni.ClusterMachineConfigStatus) error {
						res.TypedSpec().Value.ClusterMachineConfigSha256 = "fake-sha256"
						res.TypedSpec().Value.SchematicId = "abcd"
						res.TypedSpec().Value.TalosVersion = "1.12.6"

						return nil
					}),
				)

				rmock.Mock[*omni.MachineConfigGenOptions](
					ctx, t, testContext.State,
					options.WithID(id),
					options.Modify(func(res *omni.MachineConfigGenOptions) error {
						res.TypedSpec().Value.InstallImage.TalosVersion = "1.13.0"

						return nil
					}),
				)

				awaitAllMachinesConfigured(ctx, t, testContext.State, cluster.Metadata().ID())

				rmock.Mock[*omni.ClusterStatus](
					ctx, t, testContext.State,
					options.WithID(cluster.Metadata().ID()),
					options.Modify(func(res *omni.ClusterStatus) error {
						res.TypedSpec().Value.Ready = false

						return nil
					}),
				)

				time.Sleep(time.Second * 2)

				updateCount := 0

				watchCtx, cancel := context.WithTimeout(ctx, time.Second*2)
				defer cancel()

				for {
					select {
					case e := <-updates:
						updateCount++

						t.Logf("event %s %s", e.Type, e.Resource.Metadata())

						require.Less(t, updateCount, 30, "too many updates received, possible pending updates storm")
					case <-watchCtx.Done():
						return
					}
				}
			},
		)
	})

	// Test graceful rollout with max parallelism.
	t.Run("gracefulConfigRollout", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithTimeout(t.Context(), time.Second*30)
		t.Cleanup(cancel)

		testutils.WithRuntime(
			ctx, t, testutils.TestOptions{}, addControllers,
			func(ctx context.Context, testContext testutils.TestContext) {
				clusterName := "graceful"

				machineServices := testutils.NewMachineServices(t, testContext.State)

				_, machines := createCluster(ctx, t, testContext.State, machineServices, clusterName, 3, 0)

				var mu sync.Mutex

				mockReboot := map[string]struct{}{}

				awaitAllMachinesConfigured(ctx, t, testContext.State, clusterName)

				// faking reboot mode on the apply config calls
				machineServices.ForEach(func(m *testutils.MachineServiceMock) {
					m.OnApplyConfig = func(_ context.Context, _ *machine.ApplyConfigurationRequest, _ state.State, id string) (*machine.ApplyConfigurationResponse, error) {
						mu.Lock()

						_, reboot := mockReboot[id]

						mu.Unlock()

						mode := machine.ApplyConfigurationRequest_NO_REBOOT
						if reboot {
							//nolint:staticcheck // Talos 1.9-1.13 answer an AUTO apply with REBOOT and MinTalosVersion is 1.9.0. Drop when MinTalosVersion moves past 1.13.
							mode = machine.ApplyConfigurationRequest_REBOOT
						}

						return &machine.ApplyConfigurationResponse{
							Messages: []*machine.ApplyConfiguration{
								{
									Mode: mode,
								},
							},
						}, nil
					}
				})

				ids := xslices.Map(machines, func(m *omni.ClusterMachine) string {
					mu.Lock()
					defer mu.Unlock()

					mockReboot[m.Metadata().ID()] = struct{}{}

					return m.Metadata().ID()
				})

				cfg := `machine:
  network:
    kubespan:
      enabled: true`

				rmock.MockList[*omni.ClusterMachineConfig](
					ctx, t, testContext.State,
					options.IDs(ids),
					options.ItemOptions(
						options.Modify(func(r *omni.ClusterMachineConfig) error {
							return r.TypedSpec().Value.SetUncompressedData([]byte(cfg))
						}),
					),
				)

				// as we have 3 machines, do the routine 3 times
				for range 3 {
					getUpdatedID := func() string {
						var updatedID string

						require.EventuallyWithT(t, func(collect *assert.CollectT) {
							clusterMachines, err := safe.ReaderListAll[*omni.ClusterMachine](ctx, testContext.State)
							require.NoError(t, err)

							for machine := range clusterMachines.All() {
								if machine.Metadata().Finalizers().Has(machineconfig.ConfigUpdateFinalizer) {
									updatedID = machine.Metadata().ID()

									break
								}
							}

							assert.NotEmpty(collect, updatedID)
						}, time.Second*5, time.Millisecond*100)

						return updatedID
					}

					// wait for the machine to start updating
					updatedID := getUpdatedID()

					// update was started, drop the id from the id list
					ids = slices.DeleteFunc(ids, func(id string) bool {
						return id == updatedID
					})

					if len(ids) != 0 {
						rtestutils.AssertResources(ctx, t, testContext.State, ids, func(res *omni.MachinePendingUpdates, assert *assert.Assertions) {
							assert.True(res.TypedSpec().Value.HasConfigDiff())
						})
					}

					mu.Lock()
					delete(mockReboot, updatedID)
					mu.Unlock()

					// poke the machine set node to trigger update after we switch the updatedID to NO_REBOOT mode
					rmock.Mock[*omni.MachineSetNode](
						ctx, t, testContext.State,
						options.WithID(updatedID),
						options.EmptyLabel("poke"),
					)

					rtestutils.AssertResources(ctx, t, testContext.State, []string{updatedID}, func(res *omni.ClusterMachine, assert *assert.Assertions) {
						assert.False(res.Metadata().Finalizers().Has(machineconfig.ConfigUpdateFinalizer))
					})
				}

				config, err := configloader.NewFromBytes([]byte(cfg))
				require.NoError(t, err)

				rawConfig, err := config.RedactSecrets(x509.Redacted).EncodeBytes(encoder.WithComments(encoder.CommentsDisabled))
				require.NoError(t, err)

				rtestutils.AssertAll(ctx, t, testContext.State, func(res *omni.ClusterMachineConfigStatus, assert *assert.Assertions) {
					buf, err := res.TypedSpec().Value.GetUncompressedData()

					assert.NoError(err)

					if err == nil {
						defer buf.Free()
					}

					assert.EqualValues(string(rawConfig), string(buf.Data()))
				})
			},
		)
	})

	// maintenanceInstall verifies a maintenance machine with nothing on disk gets a
	// LifecycleService.Install with the target version and install disk, and that the boot ID is
	// recorded so the operation is not re-run until the machine reboots.
	t.Run("maintenanceInstall", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		t.Cleanup(cancel)

		testutils.WithRuntime(
			ctx, t, testutils.TestOptions{},
			func(_ context.Context, tc testutils.TestContext) {
				require.NoError(t, tc.Runtime.RegisterQController(
					machineconfig.NewStatusController(testutils.NewLifecycleManager(t, tc.State, nil), machineconfig.WithTryTimings(fastTryTimings)),
				))
			},
			func(ctx context.Context, tc testutils.TestContext) {
				st := tc.State
				machineServices := testutils.NewMachineServices(t, st)

				const bootID = "boot-before-install"

				id := setupMaintenanceMachine(ctx, t, st, machineServices, "maint-install", false, bootID)

				// A successful operation records the boot ID and clears the error.
				rtestutils.AssertResource(ctx, t, st, id, func(res *omni.ClusterMachineConfigStatus, a *assert.Assertions) {
					a.Equal(bootID, res.TypedSpec().Value.PreRebootBootId)
					a.Empty(res.TypedSpec().Value.LastConfigError)
				})

				installs := machineServices.Get(id).GetLifecycleInstallRequests()
				require.NotEmpty(t, installs)
				assert.Equal(t, "/dev/vda", installs[0].GetDestination().GetDisk())
				assert.Contains(t, installs[0].GetSource().GetImageName(), maintenanceTargetVersion)
				assert.Empty(t, machineServices.Get(id).GetLifecycleUpgradeRequests(), "a maintenance machine with no disk must be installed, not upgraded")
			},
		)
	})

	// maintenanceInstallDisk verifies which disk a maintenance install targets. It is the disk
	// recorded on the ClusterMachineConfig, which the rmock preset fills from the mocked
	// install disk resolution (the default is /dev/vda). The config carries its disk from its very first
	// version, as the selection is settled before the machine becomes installable.
	t.Run("maintenanceInstallDisk", func(t *testing.T) {
		t.Parallel()

		for i, tt := range []struct {
			name         string
			resolvedDisk string
		}{
			{name: "selected disk", resolvedDisk: "/dev/vdb"},
			{name: "default disk", resolvedDisk: "/dev/vda"},
		} {
			t.Run(tt.name, func(t *testing.T) {
				t.Parallel()

				ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
				t.Cleanup(cancel)

				clusterName := fmt.Sprintf("maint-install-disk-%d", i)
				bootID := fmt.Sprintf("boot-before-install-%d", i)

				testutils.WithRuntime(
					ctx, t, testutils.TestOptions{},
					func(_ context.Context, tc testutils.TestContext) {
						require.NoError(t, tc.Runtime.RegisterQController(
							machineconfig.NewStatusController(testutils.NewLifecycleManager(t, tc.State, nil), machineconfig.WithTryTimings(fastTryTimings)),
						))
					},
					func(ctx context.Context, tc testutils.TestContext) {
						st := tc.State
						machineServices := testutils.NewMachineServices(t, st)

						id := setupMaintenanceMachineWithClusterOpts(ctx, t, st, machineServices, clusterName, false, bootID,
							[]createClusterOption{
								withInstallDiskStatusModifier(func(res *omni.MachineInstallDiskStatus) error {
									res.TypedSpec().Value.Disk = tt.resolvedDisk

									return nil
								}),
							})

						rtestutils.AssertResource(ctx, t, st, id, func(res *omni.ClusterMachineConfigStatus, a *assert.Assertions) {
							a.Equal(bootID, res.TypedSpec().Value.PreRebootBootId)
						})

						installs := machineServices.Get(id).GetLifecycleInstallRequests()
						require.NotEmpty(t, installs)
						assert.Equal(t, tt.resolvedDisk, installs[0].GetDestination().GetDisk())
					},
				)
			})
		}
	})

	// maintenanceInstallHeldWithoutDisk verifies the recorded-disk check end to end. While the
	// config carries no recorded install disk, no install happens. Once the install disk
	// resolution catches up
	// and the config is re-generated with the disk recorded, the install runs on that disk.
	// Exactly one install with the resolved disk proves both halves, as an install leaking
	// through the waiting phase would show up as an extra request or an empty destination.
	t.Run("maintenanceInstallHeldWithoutDisk", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		t.Cleanup(cancel)

		const bootID = "boot-before-install-held"

		testutils.WithRuntime(
			ctx, t, testutils.TestOptions{},
			func(_ context.Context, tc testutils.TestContext) {
				require.NoError(t, tc.Runtime.RegisterQController(
					machineconfig.NewStatusController(testutils.NewLifecycleManager(t, tc.State, nil), machineconfig.WithTryTimings(fastTryTimings)),
				))
			},
			func(ctx context.Context, tc testutils.TestContext) {
				st := tc.State
				machineServices := testutils.NewMachineServices(t, st)

				id := setupMaintenanceMachineWithClusterOpts(ctx, t, st, machineServices, "maint-install-held", false, bootID,
					[]createClusterOption{
						withInstallDiskStatusModifier(func(res *omni.MachineInstallDiskStatus) error {
							res.TypedSpec().Value.Disk = ""
							res.TypedSpec().Value.Message = "no disk matches the install disk selector"

							return nil
						}),
					})

				// Resolve the disk and re-generate the config. The disk is carried by the config,
				// so the re-mocked config preset picks the new resolved disk up and records it.
				rmock.Mock[*omni.MachineInstallDiskStatus](ctx, t, st, options.WithID(id), options.Modify(func(res *omni.MachineInstallDiskStatus) error {
					res.TypedSpec().Value.Disk = "/dev/vdc"

					return nil
				}))
				rmock.Mock[*omni.ClusterMachineConfig](ctx, t, st, options.WithID(id))

				rtestutils.AssertResource(ctx, t, st, id, func(res *omni.ClusterMachineConfigStatus, a *assert.Assertions) {
					a.Equal(bootID, res.TypedSpec().Value.PreRebootBootId)
				})

				installs := machineServices.Get(id).GetLifecycleInstallRequests()
				require.Len(t, installs, 1)
				assert.Equal(t, "/dev/vdc", installs[0].GetDestination().GetDisk())
			},
		)
	})

	// maintenanceUpgrade verifies a maintenance machine that already has Talos on disk gets a
	// LifecycleService.Upgrade (not Install).
	t.Run("maintenanceUpgrade", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		t.Cleanup(cancel)

		testutils.WithRuntime(
			ctx, t, testutils.TestOptions{},
			func(_ context.Context, tc testutils.TestContext) {
				require.NoError(t, tc.Runtime.RegisterQController(
					machineconfig.NewStatusController(testutils.NewLifecycleManager(t, tc.State, nil), machineconfig.WithTryTimings(fastTryTimings)),
				))
			},
			func(ctx context.Context, tc testutils.TestContext) {
				st := tc.State
				machineServices := testutils.NewMachineServices(t, st)

				const bootID = "boot-before-upgrade"

				id := setupMaintenanceMachine(ctx, t, st, machineServices, "maint-upgrade", true, bootID)

				rtestutils.AssertResource(ctx, t, st, id, func(res *omni.ClusterMachineConfigStatus, a *assert.Assertions) {
					a.Equal(bootID, res.TypedSpec().Value.PreRebootBootId)
				})

				upgrades := machineServices.Get(id).GetLifecycleUpgradeRequests()
				require.NotEmpty(t, upgrades)
				assert.Contains(t, upgrades[0].GetSource().GetImageName(), maintenanceTargetVersion)
				assert.Empty(t, machineServices.Get(id).GetLifecycleInstallRequests(), "a maintenance machine with a disk must be upgraded, not installed")
			},
		)
	})

	// maintenanceUpgradeConvergesOnLiveVersion verifies that after a maintenance upgrade reboots, a cached
	// MachineStatus still reporting the pre-upgrade version (the post-reboot lag) does not cause a second
	// upgrade: the controller reads the live version, sees the machine already at the target, and converges
	// on it. Without the live re-check the stale version mismatch would re-run the upgrade and reboot the
	// machine again. The schematic is marked invalid so the re-check turns purely on the version, isolating
	// the version lag.
	t.Run("maintenanceUpgradeConvergesOnLiveVersion", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		t.Cleanup(cancel)

		testutils.WithRuntime(
			ctx, t, testutils.TestOptions{},
			func(_ context.Context, tc testutils.TestContext) {
				require.NoError(t, tc.Runtime.RegisterQController(
					machineconfig.NewStatusController(testutils.NewLifecycleManager(t, tc.State, nil), machineconfig.WithTryTimings(fastTryTimings)),
				))
			},
			func(ctx context.Context, tc testutils.TestContext) {
				st := tc.State
				machineServices := testutils.NewMachineServices(t, st)

				// The machine has Talos on disk and is booted in maintenance, but its cached MachineStatus
				// still lags at the pre-upgrade version. An invalid schematic keeps the re-check version-only.
				_, machines := createCluster(
					ctx, t, st, machineServices, "maint-upgrade-converged", 1, 0,
					withMachineStatusModifier(func(res *omni.MachineStatus) error {
						res.TypedSpec().Value.Maintenance = true
						res.TypedSpec().Value.TalosVersion = maintenanceMachineVersion
						res.TypedSpec().Value.Schematic.Invalid = true

						return nil
					}),
				)

				id := machines[0].Metadata().ID()

				// Set the live version before the trigger resources below, so the controller cannot fire an
				// upgrade before it can observe the machine is already at the target. The node reports the
				// target version even though the cached MachineStatus still reports the old one.
				machineServices.Get(id).SetVersionHandler(func(context.Context, *emptypb.Empty) (*machine.VersionResponse, error) {
					return &machine.VersionResponse{
						Messages: []*machine.Version{{Version: &machine.VersionInfo{Tag: "v" + maintenanceTargetVersion}}},
					}, nil
				})

				rmock.Mock[*omni.MachineConfigGenOptions](ctx, t, st, options.WithID(id), options.Modify(func(res *omni.MachineConfigGenOptions) error {
					res.TypedSpec().Value.InstallImage.TalosVersion = maintenanceTargetVersion

					return nil
				}))

				// Open the maintenance install/upgrade gate.
				markMaintenanceConfigApplied(ctx, t, st, id)

				rmock.Mock[*omni.MachineStatusSnapshot](ctx, t, st, options.WithID(id), options.Modify(func(res *omni.MachineStatusSnapshot) error {
					res.TypedSpec().Value.MachineStatus = &machine.MachineStatusEvent{Stage: machine.MachineStatusEvent_MAINTENANCE}
					res.TypedSpec().Value.BootId = "boot-converged"

					return nil
				}))

				// The config status converges to the live version with the reboot marker left empty. Had the
				// controller re-triggered instead, it would have recorded the boot ID and never stamped the
				// target version here, so this pair of positive checks rules out a spurious upgrade.
				rtestutils.AssertResource(ctx, t, st, id, func(res *omni.ClusterMachineConfigStatus, a *assert.Assertions) {
					a.Equal(maintenanceTargetVersion, res.TypedSpec().Value.TalosVersion)
					a.Empty(res.TypedSpec().Value.PreRebootBootId)
				})

				assert.Empty(t, machineServices.Get(id).GetLifecycleUpgradeRequests(), "a machine already at the target must not be upgraded again")
				assert.Empty(t, machineServices.Get(id).GetLifecycleInstallRequests())
			},
		)
	})

	// maintenanceLifecycleError verifies a failed operation surfaces the error in LastConfigError
	// (returning a raw error would make qtransform drop the output write) and does not record the boot
	// ID, so the operation is retried.
	t.Run("maintenanceLifecycleError", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		t.Cleanup(cancel)

		testutils.WithRuntime(
			ctx, t, testutils.TestOptions{},
			func(_ context.Context, tc testutils.TestContext) {
				require.NoError(t, tc.Runtime.RegisterQController(
					machineconfig.NewStatusController(testutils.NewLifecycleManager(t, tc.State, nil), machineconfig.WithTryTimings(fastTryTimings)),
				))
			},
			func(ctx context.Context, tc testutils.TestContext) {
				st := tc.State
				machineServices := testutils.NewMachineServices(t, st)

				id := setupMaintenanceMachine(
					ctx, t, st, machineServices, "maint-error", false, "boot-error",
					func(svc *testutils.MachineServiceMock) {
						svc.SetLifecycleInstallHandler(func(
							*machine.LifecycleServiceInstallRequest, grpc.ServerStreamingServer[machine.LifecycleServiceInstallResponse],
						) error {
							return errors.New("installer blew up")
						})
					},
				)

				rtestutils.AssertResource(ctx, t, st, id, func(res *omni.ClusterMachineConfigStatus, a *assert.Assertions) {
					a.Contains(res.TypedSpec().Value.LastConfigError, "installer blew up")
					a.Empty(res.TypedSpec().Value.PreRebootBootId, "a failed operation must not record the boot ID")
				})
			},
		)
	})

	// maintenanceLifecyclePermanentExitCode verifies the installer's exit code is translated into a
	// reason the operator can act on, rather than the bare number Talos reports.
	t.Run("maintenanceLifecyclePermanentExitCode", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		t.Cleanup(cancel)

		testutils.WithRuntime(
			ctx, t, testutils.TestOptions{},
			func(_ context.Context, tc testutils.TestContext) {
				require.NoError(t, tc.Runtime.RegisterQController(
					machineconfig.NewStatusController(testutils.NewLifecycleManager(t, tc.State, nil), machineconfig.WithTryTimings(fastTryTimings)),
				))
			},
			func(ctx context.Context, tc testutils.TestContext) {
				st := tc.State
				machineServices := testutils.NewMachineServices(t, st)

				id := setupMaintenanceMachine(
					ctx, t, st, machineServices, "maint-exit-code", false, "boot-exit-code",
					func(svc *testutils.MachineServiceMock) {
						svc.SetLifecycleInstallHandler(func(
							_ *machine.LifecycleServiceInstallRequest, srv grpc.ServerStreamingServer[machine.LifecycleServiceInstallResponse],
						) error {
							return srv.Send(&machine.LifecycleServiceInstallResponse{
								Progress: &machine.LifecycleServiceInstallProgress{
									Response: &machine.LifecycleServiceInstallProgress_ExitCode{ExitCode: constants.ExitInvalidInput},
								},
							})
						})
					},
				)

				rtestutils.AssertResource(ctx, t, st, id, func(res *omni.ClusterMachineConfigStatus, a *assert.Assertions) {
					a.Contains(res.TypedSpec().Value.LastConfigError, "machine configuration")
					a.Contains(res.TypedSpec().Value.LastConfigError, "installer exit code 2")
					a.Empty(res.TypedSpec().Value.PreRebootBootId, "a failed operation must not record the boot ID")
				})
			},
		)
	})

	// maintenanceLifecycleAlreadyInFlight verifies an in-flight operation requeues without surfacing an
	// error (the management RPC is already operating on the machine, so this is not a failure).
	t.Run("maintenanceLifecycleAlreadyInFlight", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		t.Cleanup(cancel)

		// The controller and the background holder share one Manager, so the background operation holds the
		// machine's in-flight slot and the controller's own Run observes ErrAlreadyInFlight.
		var manager *lifecycle.Manager

		testutils.WithRuntime(
			ctx, t, testutils.TestOptions{},
			func(_ context.Context, tc testutils.TestContext) {
				manager = testutils.NewLifecycleManager(t, tc.State, nil)
				require.NoError(t, tc.Runtime.RegisterQController(machineconfig.NewStatusController(manager, machineconfig.WithTryTimings(fastTryTimings))))
			},
			func(ctx context.Context, tc testutils.TestContext) {
				st := tc.State
				machineServices := testutils.NewMachineServices(t, st)

				installEntered := make(chan struct{})
				release := make(chan struct{})

				var once sync.Once

				id := setupMaintenanceMachine(
					ctx, t, st, machineServices, "maint-inflight", false, "boot-inflight",
					func(svc *testutils.MachineServiceMock) {
						svc.SetLifecycleInstallHandler(func(
							*machine.LifecycleServiceInstallRequest, grpc.ServerStreamingServer[machine.LifecycleServiceInstallResponse],
						) error {
							once.Do(func() { close(installEntered) })
							<-release

							return nil
						})
					},
				)

				machineStatus, err := safe.StateGetByID[*omni.MachineStatus](ctx, st, id)
				require.NoError(t, err)

				genOptions, err := safe.StateGetByID[*omni.MachineConfigGenOptions](ctx, st, id)
				require.NoError(t, err)

				runErr := make(chan error, 1)

				go func() {
					runErr <- manager.Run(ctx, lifecycle.Operation{
						MachineID:     id,
						MachineStatus: machineStatus,
						Version:       maintenanceTargetVersion,
						InstallImage:  genOptions.TypedSpec().Value.InstallImage,
						Kind:          lifecycle.KindInstall,
						Disk:          "/dev/vda",
					})
				}()

				select {
				case <-installEntered:
				case <-ctx.Done():
					t.Fatal("background install never started")
				}

				// The slot is held, so the controller's Run returns ErrAlreadyInFlight, which is not a failure:
				// no error is recorded and the boot ID is not set. Negative assertion: give the controller time
				// to (not) record anything.
				time.Sleep(time.Second)

				rtestutils.AssertResource(ctx, t, st, id, func(res *omni.ClusterMachineConfigStatus, a *assert.Assertions) {
					a.Empty(res.TypedSpec().Value.LastConfigError)
					a.Empty(res.TypedSpec().Value.PreRebootBootId)
				})

				close(release)
				require.NoError(t, <-runErr)
			},
		)
	})

	// maintenanceLivenessProbeFailure verifies that when the pre-flight liveness probe fails, the
	// operation is never started.
	t.Run("maintenanceLivenessProbeFailure", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		t.Cleanup(cancel)

		testutils.WithRuntime(
			ctx, t, testutils.TestOptions{},
			func(_ context.Context, tc testutils.TestContext) {
				require.NoError(t, tc.Runtime.RegisterQController(
					machineconfig.NewStatusController(testutils.NewLifecycleManager(t, tc.State, nil), machineconfig.WithTryTimings(fastTryTimings)),
				))
			},
			func(ctx context.Context, tc testutils.TestContext) {
				st := tc.State
				machineServices := testutils.NewMachineServices(t, st)

				// The machine is unreachable: its Version RPC (used by the pre-flight liveness probe) fails.
				probed := make(chan struct{}, 1)

				id := setupMaintenanceMachine(
					ctx, t, st, machineServices, "maint-dead", false, "boot-dead",
					func(svc *testutils.MachineServiceMock) {
						svc.SetVersionHandler(func(context.Context, *emptypb.Empty) (*machine.VersionResponse, error) {
							select {
							case probed <- struct{}{}:
							default:
							}

							return nil, errors.New("machine unreachable")
						})
					},
				)

				// The machine is contacted (probe attempted) but keeps failing.
				select {
				case <-probed:
				case <-ctx.Done():
					t.Fatal("machine was never probed")
				}

				// The probe keeps failing, so the operation must never start. Negative assertion: give the
				// controller time to (not) act.
				time.Sleep(time.Second)

				assert.Empty(t, machineServices.Get(id).GetLifecycleInstallRequests(), "the operation must not start when the machine is unreachable")
				assert.Empty(t, machineServices.Get(id).GetLifecycleUpgradeRequests())
			},
		)
	})

	// maintenanceBootIDDebounce verifies that once an operation has run, it is not re-run while the
	// machine still reports the same boot ID (it has not rebooted yet).
	t.Run("maintenanceBootIDDebounce", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		t.Cleanup(cancel)

		testutils.WithRuntime(
			ctx, t, testutils.TestOptions{},
			func(_ context.Context, tc testutils.TestContext) {
				require.NoError(t, tc.Runtime.RegisterQController(
					machineconfig.NewStatusController(testutils.NewLifecycleManager(t, tc.State, nil), machineconfig.WithTryTimings(fastTryTimings)),
				))
			},
			func(ctx context.Context, tc testutils.TestContext) {
				st := tc.State
				machineServices := testutils.NewMachineServices(t, st)

				const bootID = "boot-debounce"

				id := setupMaintenanceMachine(ctx, t, st, machineServices, "maint-debounce", false, bootID)

				// The operation runs once and the boot ID is recorded.
				rtestutils.AssertResource(ctx, t, st, id, func(res *omni.ClusterMachineConfigStatus, a *assert.Assertions) {
					a.Equal(bootID, res.TypedSpec().Value.PreRebootBootId)
				})

				require.Len(t, machineServices.Get(id).GetLifecycleInstallRequests(), 1)

				// Poke a declared input to force another reconcile while the boot ID is unchanged.
				rmock.Mock[*omni.MachineStatusSnapshot](ctx, t, st, options.WithID(id), options.Modify(func(res *omni.MachineStatusSnapshot) error {
					res.TypedSpec().Value.MachineStatus = &machine.MachineStatusEvent{Stage: machine.MachineStatusEvent_MAINTENANCE}
					res.TypedSpec().Value.BootId = bootID

					return nil
				}))

				// Negative assertion: the operation must not run again until the machine reboots.
				time.Sleep(time.Second)

				assert.Len(t, machineServices.Get(id).GetLifecycleInstallRequests(), 1, "operation must not re-run while the boot ID is unchanged")
			},
		)
	})

	// maintenanceNotInMaintenanceStage verifies the operation does not run when the machine is not in
	// the MAINTENANCE stage (e.g. it already rebooted into a normal boot).
	t.Run("maintenanceNotInMaintenanceStage", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		t.Cleanup(cancel)

		testutils.WithRuntime(
			ctx, t, testutils.TestOptions{},
			func(_ context.Context, tc testutils.TestContext) {
				require.NoError(t, tc.Runtime.RegisterQController(
					machineconfig.NewStatusController(testutils.NewLifecycleManager(t, tc.State, nil), machineconfig.WithTryTimings(fastTryTimings)),
				))
			},
			func(ctx context.Context, tc testutils.TestContext) {
				st := tc.State
				machineServices := testutils.NewMachineServices(t, st)

				id := setupMaintenanceMachine(ctx, t, st, machineServices, "maint-wrong-stage", false, "boot-wrong-stage")

				// Flip the snapshot out of the MAINTENANCE stage before the controller acts on it.
				rmock.Mock[*omni.MachineStatusSnapshot](ctx, t, st, options.WithID(id), options.Modify(func(res *omni.MachineStatusSnapshot) error {
					res.TypedSpec().Value.MachineStatus = &machine.MachineStatusEvent{Stage: machine.MachineStatusEvent_BOOTING}

					return nil
				}))

				// Negative assertion: nothing to poll on, so give the controller time to (not) act.
				time.Sleep(time.Second)

				assert.Empty(t, machineServices.Get(id).GetLifecycleInstallRequests(), "the operation must not run outside the maintenance stage")
				assert.Empty(t, machineServices.Get(id).GetLifecycleUpgradeRequests())
			},
		)
	})

	// maintenanceUpgradeLockReleased verifies the upgrade lock taken before the operation is released
	// once the machine reboots into the target, so it is never leaked. The lock is only taken once the
	// machine already has an applied config (a non-empty config SHA), so we seed one.
	t.Run("maintenanceUpgradeLockReleased", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		t.Cleanup(cancel)

		testutils.WithRuntime(
			ctx, t, testutils.TestOptions{},
			func(_ context.Context, tc testutils.TestContext) {
				require.NoError(t, tc.Runtime.RegisterQController(
					machineconfig.NewStatusController(testutils.NewLifecycleManager(t, tc.State, nil), machineconfig.WithTryTimings(fastTryTimings)),
				))
			},
			func(ctx context.Context, tc testutils.TestContext) {
				st := tc.State
				machineServices := testutils.NewMachineServices(t, st)

				id := setupMaintenanceMachine(ctx, t, st, machineServices, "maint-lock", true, "boot-lock")

				machineStatus, err := safe.StateGetByID[*omni.MachineStatus](ctx, st, id)
				require.NoError(t, err)

				schematicID := machineStatus.TypedSpec().Value.GetSchematic().GetFullId()

				// Seed an applied config SHA so acquireUpgradeLock actually takes the lock (it is a no-op
				// while the SHA is empty, i.e. during the very first install). Seed the target
				// version/schematic too, so that once the machine reports as upgraded the lifecycle op
				// becomes None.
				rmock.Mock[*omni.ClusterMachineConfigStatus](ctx, t, st, options.WithID(id), options.Modify(func(res *omni.ClusterMachineConfigStatus) error {
					res.TypedSpec().Value.ClusterMachineConfigSha256 = "seeded-sha"
					res.TypedSpec().Value.TalosVersion = maintenanceTargetVersion
					res.TypedSpec().Value.SchematicId = schematicID

					return nil
				}))

				// The operation runs and the upgrade lock is held (it stays held across the reboot).
				rtestutils.AssertResource(ctx, t, st, id, func(res *omni.ClusterMachine, a *assert.Assertions) {
					a.True(res.Metadata().Finalizers().Has(machineconfig.UpgradeFinalizer), "the upgrade lock must be held while the operation is in flight")
				})

				require.EventuallyWithT(t, func(c *assert.CollectT) {
					assert.NotEmpty(c, machineServices.Get(id).GetLifecycleUpgradeRequests())
				}, 10*time.Second, 50*time.Millisecond)

				// The machine reboots into the target Talos: it leaves maintenance mode and reports the
				// target version, so there is no longer an operation to run. The upgrade lock must then be
				// released.
				rmock.Mock[*omni.MachineStatus](ctx, t, st, options.WithID(id), options.Modify(func(res *omni.MachineStatus) error {
					res.TypedSpec().Value.Maintenance = false
					res.TypedSpec().Value.TalosVersion = maintenanceTargetVersion

					return nil
				}))
				rmock.Mock[*omni.MachineStatusSnapshot](ctx, t, st, options.WithID(id), options.Modify(func(res *omni.MachineStatusSnapshot) error {
					res.TypedSpec().Value.MachineStatus = &machine.MachineStatusEvent{Stage: machine.MachineStatusEvent_RUNNING, Status: &machine.MachineStatusEvent_MachineStatus{Ready: true}}
					res.TypedSpec().Value.BootId = "boot-after-reboot"

					return nil
				}))

				rtestutils.AssertResource(ctx, t, st, id, func(res *omni.ClusterMachine, a *assert.Assertions) {
					a.False(res.Metadata().Finalizers().Has(machineconfig.UpgradeFinalizer), "the upgrade lock must be released once the machine reboots into the target")
				})
			},
		)
	})

	// maintenanceSameMinorInstallUsesLifecycleService verifies a fresh maintenance machine (no system
	// disk) whose booted version shares the target's major.minor but differs in patch still installs
	// through an explicit LifecycleService.Install, not through config-apply: DecideLifecycleOp returns
	// LifecycleOpMaintenanceInstall regardless of minor match (see TestDecideLifecycleOp's "patch-only
	// mismatch" case). The pre-install live version must also not be recorded as the confirmed installed
	// version until the install actually completes, or TalosUpgradeStatusController would think a real
	// upgrade/downgrade is needed once it does.
	t.Run("maintenanceSameMinorInstallUsesLifecycleService", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		t.Cleanup(cancel)

		testutils.WithRuntime(
			ctx, t, testutils.TestOptions{},
			func(_ context.Context, tc testutils.TestContext) {
				require.NoError(t, tc.Runtime.RegisterQController(
					machineconfig.NewStatusController(testutils.NewLifecycleManager(t, tc.State, nil), machineconfig.WithTryTimings(fastTryTimings)),
				))
			},
			func(ctx context.Context, tc testutils.TestContext) {
				st := tc.State
				machineServices := testutils.NewMachineServices(t, st)

				const (
					machineVersion = "1.13.0"
					targetVersion  = "1.13.4" // same major.minor as machineVersion, different patch
				)

				_, machines := createCluster(
					ctx, t, st, machineServices, "maint-same-minor-install", 1, 0,
					withMachineStatusModifier(func(res *omni.MachineStatus) error {
						res.TypedSpec().Value.Maintenance = true
						res.TypedSpec().Value.TalosVersion = machineVersion
						res.TypedSpec().Value.Hardware = &specs.MachineStatusSpec_HardwareStatus{} // no system disk yet

						return nil
					}),
				)

				id := machines[0].Metadata().ID()

				rmock.Mock[*omni.MachineConfigGenOptions](ctx, t, st, options.WithID(id), options.Modify(func(res *omni.MachineConfigGenOptions) error {
					res.TypedSpec().Value.InstallImage.TalosVersion = targetVersion

					return nil
				}))

				// Open the maintenance install/upgrade gate.
				markMaintenanceConfigApplied(ctx, t, st, id)

				rmock.Mock[*omni.MachineStatusSnapshot](ctx, t, st, options.WithID(id), options.Modify(func(res *omni.MachineStatusSnapshot) error {
					res.TypedSpec().Value.MachineStatus = &machine.MachineStatusEvent{Stage: machine.MachineStatusEvent_MAINTENANCE}
					res.TypedSpec().Value.BootId = "boot-same-minor-install"

					return nil
				}))

				// The install runs and the boot ID marker is recorded, a real signal that
				// runMaintenanceLifecycle triggered LifecycleService.Install.
				rtestutils.AssertResource(ctx, t, st, id, func(res *omni.ClusterMachineConfigStatus, a *assert.Assertions) {
					a.Equal("boot-same-minor-install", res.TypedSpec().Value.PreRebootBootId)
					a.Empty(res.TypedSpec().Value.ClusterMachineConfigSha256, "config-apply must not run until after the install completes")
					a.Empty(res.TypedSpec().Value.TalosVersion, "the pre-install live version must not be recorded as the confirmed installed version")
				})

				require.Len(t, machineServices.Get(id).GetLifecycleInstallRequests(), 1, "a same-minor no-disk install must go through an explicit lifecycle install")
				assert.Empty(t, machineServices.Get(id).GetLifecycleUpgradeRequests())
			},
		)
	})
}

// createClusterOption customizes the resources spawned by createCluster.
type createClusterOption func(*createClusterOptions)

type createClusterOptions struct {
	machineStatusModifier         func(*omni.MachineStatus) error
	installDiskStatusModifier     func(*omni.MachineInstallDiskStatus) error
	machineStatusSnapshotModifier func(*omni.MachineStatusSnapshot) error
	genOptionsModifier            func(*omni.MachineConfigGenOptions) error
	machineConfigModifier         func(*omni.ClusterMachineConfig) error
	clusterOpts                   []options.MockOption
}

// withClusterMockOption forwards an option to the cluster Mock call.
func withClusterMockOption(opt options.MockOption) createClusterOption {
	return func(o *createClusterOptions) {
		o.clusterOpts = append(o.clusterOpts, opt)
	}
}

// withMachineStatusModifier applies an additional modifier to every
// MachineStatus created by createCluster. It runs after the default preset,
// so it can override defaults like the system disk.
func withMachineStatusModifier(fn func(*omni.MachineStatus) error) createClusterOption {
	return func(o *createClusterOptions) {
		o.machineStatusModifier = fn
	}
}

// withInstallDiskStatusModifier applies an additional modifier to every MachineInstallDiskStatus
// created by createCluster, before the ClusterMachineConfig preset generates the config from it, so
// the very first version of the config reflects the modification, e.g. its install disk.
func withInstallDiskStatusModifier(fn func(*omni.MachineInstallDiskStatus) error) createClusterOption {
	return func(o *createClusterOptions) {
		o.installDiskStatusModifier = fn
	}
}

// withMachineStatusSnapshotModifier applies an additional modifier to every MachineStatusSnapshot created by createCluster.
func withMachineStatusSnapshotModifier(fn func(*omni.MachineStatusSnapshot) error) createClusterOption {
	return func(o *createClusterOptions) {
		o.machineStatusSnapshotModifier = fn
	}
}

// withGenOptionsModifier applies an additional modifier to every MachineConfigGenOptions created by createCluster, before the
// ClusterMachineConfig preset generates the config from it.
func withGenOptionsModifier(fn func(*omni.MachineConfigGenOptions) error) createClusterOption {
	return func(o *createClusterOptions) {
		o.genOptionsModifier = fn
	}
}

// withMachineConfigModifier applies an additional modifier to every ClusterMachineConfig created by createCluster, so the controller
// never sees the config without the modification.
func withMachineConfigModifier(fn func(*omni.ClusterMachineConfig) error) createClusterOption {
	return func(o *createClusterOptions) {
		o.machineConfigModifier = fn
	}
}

func createCluster(
	ctx context.Context,
	t *testing.T,
	st state.State,
	machineServices *testutils.MachineServices,
	clusterName string,
	controlPlanes, workers int,
	opts ...createClusterOption,
) (*omni.Cluster, []*omni.ClusterMachine) {
	var clusterOpts createClusterOptions

	for _, o := range opts {
		o(&clusterOpts)
	}

	clusterOptions := append([]options.MockOption{
		options.WithID(clusterName),
	}, clusterOpts.clusterOpts...)

	cluster := rmock.Mock[*omni.Cluster](
		ctx, t, st,
		clusterOptions...,
	)

	rmock.Mock[*omni.ClusterSecrets](ctx, t, st, options.SameID(cluster))
	rmock.Mock[*omni.ClusterConfigVersion](ctx, t, st, options.SameID(cluster))
	rmock.Mock[*omni.TalosConfig](ctx, t, st, options.SameID(cluster))
	rmock.Mock[*omni.ClusterStatus](ctx, t, st, options.SameID(cluster))
	rmock.Mock[*omni.LoadBalancerConfig](ctx, t, st, options.SameID(cluster))

	cpMachineSet := rmock.Mock[*omni.MachineSet](
		ctx, t, st,
		options.WithID(omni.ControlPlanesResourceID(clusterName)),
		options.LabelCluster(cluster),
		options.EmptyLabel(omni.LabelControlPlaneRole),
	)

	workersMachineSet := rmock.Mock[*omni.MachineSet](
		ctx, t, st,
		options.WithID(omni.WorkersResourceID(clusterName)),
		options.LabelCluster(cluster),
		options.EmptyLabel(omni.LabelWorkerRole),
	)

	getIDs := func(machineType string, count int) []string {
		res := make([]string, 0, count)

		for i := range count {
			res = append(res, fmt.Sprintf("node-%s-%d", machineType, i))
		}

		return res
	}

	rmock.MockList[*omni.MachineSetConfigStatus](
		ctx, t, st,
		options.IDs([]string{
			cpMachineSet.Metadata().ID(),
			workersMachineSet.Metadata().ID(),
		}),
	)

	// create control planes
	rmock.MockList[*omni.MachineSetNode](
		ctx, t, st,
		options.IDs(getIDs("cp", controlPlanes)),
		options.ItemOptions(
			options.LabelCluster(cluster),
			options.LabelMachineSet(cpMachineSet),
			options.EmptyLabel(omni.LabelControlPlaneRole),
		),
	)

	if workers > 0 {
		// create workers
		rmock.MockList[*omni.MachineSetNode](
			ctx, t, st,
			options.IDs(getIDs("w", workers)),
			options.ItemOptions(
				options.LabelCluster(cluster),
				options.LabelMachineSet(workersMachineSet),
				options.EmptyLabel(omni.LabelWorkerRole),
			),
		)
	}

	machines := rmock.MockList[*omni.ClusterMachine](
		ctx, t, st,
		options.QueryIDs[*omni.MachineSetNode](),
		options.ItemOptions(
			options.LabelCluster(cluster),
			options.LabelMachineSet(workersMachineSet),
			options.Modify(
				func(res *omni.ClusterMachine) error {
					res.TypedSpec().Value.KubernetesVersion = cluster.TypedSpec().Value.KubernetesVersion

					return nil
				},
			),
		),
	)

	for _, machine := range machines {
		rmock.Mock[*siderolink.MachineJoinConfig](
			ctx, t, st, options.SameID(machine),
			options.Modify(func(res *siderolink.MachineJoinConfig) error {
				res.TypedSpec().Value.Config = &specs.JoinConfig{}

				return nil
			}),
		)

		rmock.Mock[*siderolink.Link](
			ctx, t, st, options.SameID(machine),
			options.Modify(func(res *siderolink.Link) error {
				res.TypedSpec().Value.Connected = true

				return nil
			}),
		)

		machineStatusOpts := []options.MockOption{
			options.SameID(machine),
			options.Modify(func(res *omni.MachineStatus) error {
				res.TypedSpec().Value.Maintenance = false

				return nil
			}),
			options.WithMachineServices(ctx, machineServices),
		}

		if clusterOpts.machineStatusModifier != nil {
			machineStatusOpts = append(machineStatusOpts, options.Modify(clusterOpts.machineStatusModifier))
		}

		rmock.Mock[*omni.MachineStatus](ctx, t, st, machineStatusOpts...)

		rmock.Mock[*omni.Machine](ctx, t, st, options.SameID(machine))
		rmock.Mock[*omni.ClusterMachineStatus](ctx, t, st, options.SameID(machine))
		snapshotOpts := []options.MockOption{options.SameID(machine)}

		if clusterOpts.machineStatusSnapshotModifier != nil {
			snapshotOpts = append(snapshotOpts, options.Modify(clusterOpts.machineStatusSnapshotModifier))
		}

		rmock.Mock[*omni.MachineStatusSnapshot](ctx, t, st, snapshotOpts...)
		rmock.Mock[*omni.ClusterMachineConfigPatches](ctx, t, st, options.SameID(machine))
		rmock.Mock[*omni.MachineStatusSnapshot](ctx, t, st, snapshotOpts...)

		genOptionsOpts := []options.MockOption{options.SameID(machine)}

		if clusterOpts.genOptionsModifier != nil {
			genOptionsOpts = append(genOptionsOpts, options.Modify(clusterOpts.genOptionsModifier))
		}

		rmock.Mock[*omni.MachineConfigGenOptions](ctx, t, st, genOptionsOpts...)

		installDiskStatusOpts := []options.MockOption{options.SameID(machine)}

		if clusterOpts.installDiskStatusModifier != nil {
			installDiskStatusOpts = append(installDiskStatusOpts, options.Modify(clusterOpts.installDiskStatusModifier))
		}

		rmock.Mock[*omni.MachineInstallDiskStatus](ctx, t, st, installDiskStatusOpts...)

		machineConfigOpts := []options.MockOption{options.SameID(machine)}

		if clusterOpts.machineConfigModifier != nil {
			machineConfigOpts = append(machineConfigOpts, options.Modify(clusterOpts.machineConfigModifier))
		}

		rmock.Mock[*omni.ClusterMachineConfig](ctx, t, st, machineConfigOpts...)
	}

	rmock.Mock[*omni.UpgradeRollout](ctx, t, st, options.SameID(cluster))

	return cluster, machines
}

// TestResetSystemPartitionsToWipe verifies which system partitions Omni asks Talos
// to wipe on reset: Talos 1.14.0-beta.1+ additionally wipes the CRI, KUBELET, ETCD
// and LOG volumes. Omni always requests all of them regardless of whether they
// exist on the machine - Talos itself skips labels with no matching volume.
//
// It also guards against a Talos version carrying a "v" prefix, which must be parsed
// without panicking the controller.
func TestResetSystemPartitionsToWipe(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name           string
		talosVersion   string
		expectedLabels []string
	}{
		{
			name:           "pre-1.14 wipes STATE and EPHEMERAL only",
			talosVersion:   "1.13.0",
			expectedLabels: []string{"EPHEMERAL", "STATE"},
		},
		{
			name:           "1.14 also wipes CRI, KUBELET, ETCD and LOG",
			talosVersion:   "1.14.1",
			expectedLabels: []string{"EPHEMERAL", "STATE", "CRI", "KUBELET", "ETCD", "LOG"},
		},
		{
			name:           "1.14 alpha predates the beta.1 cutoff and wipes STATE and EPHEMERAL only",
			talosVersion:   "1.14.0-alpha.2",
			expectedLabels: []string{"EPHEMERAL", "STATE"},
		},
		{
			name:           "1.14 beta.0 predates the beta.1 cutoff and wipes STATE and EPHEMERAL only",
			talosVersion:   "1.14.0-beta.0",
			expectedLabels: []string{"EPHEMERAL", "STATE"},
		},
		{
			name:           "1.14 beta.1 meets the cutoff and also wipes CRI, KUBELET, ETCD and LOG",
			talosVersion:   "1.14.0-beta.1",
			expectedLabels: []string{"EPHEMERAL", "STATE", "CRI", "KUBELET", "ETCD", "LOG"},
		},
		{
			name:           "v-prefixed version is parsed without panicking",
			talosVersion:   "v1.14.1",
			expectedLabels: []string{"EPHEMERAL", "STATE", "CRI", "KUBELET", "ETCD", "LOG"},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			ctx, cancel := context.WithTimeout(t.Context(), time.Second*30)
			t.Cleanup(cancel)

			testutils.WithRuntime(
				ctx, t, testutils.TestOptions{DisableCache: true},
				func(_ context.Context, testContext testutils.TestContext) {
					require.NoError(t, testContext.Runtime.RegisterQController(
						machineconfig.NewStatusController(testutils.NewLifecycleManager(t, testContext.State, nil), machineconfig.WithTryTimings(fastTryTimings)),
					))
				},
				func(ctx context.Context, testContext testutils.TestContext) {
					machineServices := testutils.NewMachineServices(t, testContext.State)

					resetHandler := func(ctx context.Context, _ *machine.ResetRequest, st state.State, id string) (*machine.ResetResponse, error) {
						if err := safe.StateModify(
							ctx, st, omni.NewMachineStatusSnapshot(id),
							func(res *omni.MachineStatusSnapshot) error {
								res.TypedSpec().Value.MachineStatus.Stage = machine.MachineStatusEvent_MAINTENANCE

								return nil
							},
						); err != nil {
							return nil, err
						}

						return &machine.ResetResponse{}, nil
					}

					_, machines := createCluster(ctx, t, testContext.State, machineServices, "reset-partitions", 3, 3)

					machineServices.ForEach(func(m *testutils.MachineServiceMock) {
						m.OnReset = resetHandler
					})

					ids := xslices.Map(machines, func(m *omni.ClusterMachine) string {
						return m.Metadata().ID()
					})

					// Let the machines configure with the default version (matching the cluster,
					// so no upgrade is required), then pin the reported Talos version before tearing
					// down: the reset path reads it to decide which partitions to wipe.
					rtestutils.AssertResources(ctx, t, testContext.State, ids, func(res *omni.ClusterMachineConfigStatus, a *assert.Assertions) {
						a.NotEmpty(res.TypedSpec().Value.ClusterMachineConfigSha256)
					})

					for _, id := range ids {
						require.NoError(t, safe.StateModify(ctx, testContext.State, omni.NewMachineStatus(id), func(res *omni.MachineStatus) error {
							res.TypedSpec().Value.TalosVersion = tt.talosVersion

							return nil
						}))
					}

					rmock.Destroy[*omni.ClusterMachineConfig](ctx, t, testContext.State, ids)

					for _, id := range ids {
						rtestutils.AssertNoResource[*omni.ClusterMachineConfigStatus](ctx, t, testContext.State, id)
					}

					machineServices.ForEach(func(machineServer *testutils.MachineServiceMock) {
						requests := machineServer.GetResetRequests()
						require.NotEmpty(t, requests)

						labels := xslices.Map(requests[len(requests)-1].SystemPartitionsToWipe, func(p *machine.ResetPartitionSpec) string {
							return p.Label
						})

						assert.ElementsMatch(t, tt.expectedLabels, labels)
					})
				},
			)
		})
	}
}

// TestUpgradeLockReleasedBeforeConfigApply is a regression test for siderolabs/omni#2805.
//
// Once a machine is in sync, it must release the upgrade lock before entering the
// config-apply phase, so it never holds both the upgrade and the config-update lock at the
// same time. If it held both, two machines could deadlock, each holding one lock while
// waiting for the other, stalling the whole machine set.
func TestUpgradeLockReleasedBeforeConfigApply(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), time.Second*30)
	t.Cleanup(cancel)

	testutils.WithRuntime(
		ctx, t, testutils.TestOptions{},
		func(_ context.Context, tc testutils.TestContext) {
			require.NoError(t, tc.Runtime.RegisterQController(
				machineconfig.NewStatusController(testutils.NewLifecycleManager(t, tc.State, nil), machineconfig.WithTryTimings(fastTryTimings)),
			))
		},
		func(ctx context.Context, tc testutils.TestContext) {
			st := tc.State

			machineServices := testutils.NewMachineServices(t, st)

			// Pin to a pre-1.13 version so the upgrade takes the legacy MachineService.Upgrade path
			// (the OnUpdate handler below stands in for it). This test exercises lock release, not the path.
			_, machines := createCluster(ctx, t, st, machineServices, "deadlock-regression", 1, 0, withClusterMockOption(options.WithTalosVersion("1.12.5")))
			id := machines[0].Metadata().ID()

			// Wait for the initial config to be applied: the config-update lock is only taken
			// once the machine already has an applied config.
			rtestutils.AssertResource(ctx, t, st, id, func(res *omni.ClusterMachineConfigStatus, a *assert.Assertions) {
				a.NotEmpty(res.TypedSpec().Value.ClusterMachineConfigSha256)
			})

			// The machine completes upgrades on request, but its config apply never succeeds, so
			// it stays in the config-apply phase holding the config-update lock.
			machineServices.Get(id).OnUpdate = func(ctx context.Context, req *machine.UpgradeRequest, st state.State, machineID string) (*machine.UpgradeResponse, error) {
				_, tag, _ := strings.Cut(req.Image, ":")

				return &machine.UpgradeResponse{}, safe.StateModify(ctx, st, omni.NewMachineStatus(machineID), func(res *omni.MachineStatus) error {
					res.TypedSpec().Value.TalosVersion = strings.TrimLeft(tag, "v")

					return nil
				})
			}
			machineServices.Get(id).OnApplyConfig = func(context.Context, *machine.ApplyConfigurationRequest, state.State, string) (*machine.ApplyConfigurationResponse, error) {
				return nil, errors.New("config apply blocked")
			}

			// Trigger a config change and an upgrade at the same time.
			rmock.Mock[*omni.ClusterMachineConfig](ctx, t, st, options.WithID(id), options.Modify(func(r *omni.ClusterMachineConfig) error {
				return r.TypedSpec().Value.SetUncompressedData([]byte("machine:\n  network:\n    kubespan:\n      enabled: true"))
			}))
			rmock.Mock[*omni.MachineConfigGenOptions](ctx, t, st, options.WithID(id), options.Modify(func(res *omni.MachineConfigGenOptions) error {
				res.TypedSpec().Value.InstallImage.TalosVersion = "1.12.7"

				return nil
			}))

			// The upgrade completes on the machine.
			rtestutils.AssertResource(ctx, t, st, id, func(res *omni.MachineStatus, a *assert.Assertions) {
				a.Equal("1.12.7", res.TypedSpec().Value.TalosVersion)
			})

			// The machine is now stuck applying config, holding the config-update lock. It must
			// not also hold the upgrade lock: the upgrade lock has to be released before the
			// config-apply phase, so a machine never holds both at once.
			rtestutils.AssertResource(ctx, t, st, id, func(res *omni.ClusterMachine, a *assert.Assertions) {
				a.True(res.Metadata().Finalizers().Has(machineconfig.ConfigUpdateFinalizer), "should hold the config-update lock")
				a.False(res.Metadata().Finalizers().Has(machineconfig.UpgradeFinalizer), "must not hold the upgrade lock during config apply")
			})
		},
	)
}

// TestConfigUpdateLockReleasedWhenUpgradeBlocked is a regression test for the config-update
// starvation fixed alongside siderolabs/omni#2805.
//
// A machine that holds the config-update lock and then needs an upgrade enters the upgrade
// phase, which runs before the config-apply phase. If the upgrade cannot proceed (no free
// upgrade slot), the machine must release the config-update lock instead of pinning it while
// parked waiting for an upgrade turn. Otherwise it starves the rest of the machine set, which
// can only ever recover by restarting Omni.
func TestConfigUpdateLockReleasedWhenUpgradeBlocked(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), time.Second*30)
	t.Cleanup(cancel)

	testutils.WithRuntime(
		ctx, t, testutils.TestOptions{},
		func(_ context.Context, tc testutils.TestContext) {
			require.NoError(t, tc.Runtime.RegisterQController(
				machineconfig.NewStatusController(testutils.NewLifecycleManager(t, tc.State, nil), machineconfig.WithTryTimings(fastTryTimings)),
			))
		},
		func(ctx context.Context, tc testutils.TestContext) {
			st := tc.State

			clusterName := "config-lock-starvation"

			machineServices := testutils.NewMachineServices(t, st)

			// Pin to a pre-1.13 version so the upgrade takes the legacy path. This test exercises the
			// config-update/upgrade lock interaction, not the upgrade path itself.
			_, machines := createCluster(ctx, t, st, machineServices, clusterName, 1, 0, withClusterMockOption(options.WithTalosVersion("1.12.5")))
			id := machines[0].Metadata().ID()

			// Wait for the initial config to be applied: the config-update lock is only taken
			// once the machine already has an applied config.
			rtestutils.AssertResource(ctx, t, st, id, func(res *omni.ClusterMachineConfigStatus, a *assert.Assertions) {
				a.NotEmpty(res.TypedSpec().Value.ClusterMachineConfigSha256)
			})

			// The machine's config apply never succeeds, so it grabs and holds the config-update lock.
			machineServices.Get(id).OnApplyConfig = func(context.Context, *machine.ApplyConfigurationRequest, state.State, string) (*machine.ApplyConfigurationResponse, error) {
				return nil, errors.New("config apply blocked")
			}

			rmock.Mock[*omni.ClusterMachineConfig](ctx, t, st, options.WithID(id), options.Modify(func(r *omni.ClusterMachineConfig) error {
				return r.TypedSpec().Value.SetUncompressedData([]byte("machine:\n  network:\n    kubespan:\n      enabled: true"))
			}))

			// The machine holds the config-update lock.
			rtestutils.AssertResource(ctx, t, st, id, func(res *omni.ClusterMachine, a *assert.Assertions) {
				a.True(res.Metadata().Finalizers().Has(machineconfig.ConfigUpdateFinalizer), "machine should hold the config-update lock")
			})

			// Now the machine also needs an upgrade, but the upgrade slot is unavailable (quota 0).
			rmock.Mock[*omni.UpgradeRollout](ctx, t, st, options.WithID(clusterName), options.Modify(func(res *omni.UpgradeRollout) error {
				res.TypedSpec().Value.MachineSetsUpgradeQuota[omni.ControlPlanesResourceID(clusterName)] = 0

				return nil
			}))
			rmock.Mock[*omni.MachineConfigGenOptions](ctx, t, st, options.WithID(id), options.Modify(func(res *omni.MachineConfigGenOptions) error {
				res.TypedSpec().Value.InstallImage.TalosVersion = "1.12.7"

				return nil
			}))

			// Blocked on the upgrade, the machine must release the config-update lock so it does not
			// pin the slot while waiting for an upgrade turn.
			rtestutils.AssertResource(ctx, t, st, id, func(res *omni.ClusterMachine, a *assert.Assertions) {
				a.False(res.Metadata().Finalizers().Has(machineconfig.ConfigUpdateFinalizer), "machine must release the config-update lock while blocked on the upgrade")
			})
		},
	)
}

// TestRevertRebootRequiringPatchRecoversMachine is a regression test for a machine getting stuck on a
// reverted config patch. Its integration twin was removed with Talos 1.14, which no longer reboots on a
// config apply, so this is the only coverage of the scenario, which stays real for machines on Talos 1.13
// and older.
//
// The scenario: a reboot-requiring config patch is applied, the machine reboots into
// it, and the patch is removed before the machine confirms it. The controller has to re-apply the
// reverted config so the machine reboots back into a good state, rather than treating it as already
// in sync and leaving it stuck on the removed patch.
//
// A reboot-mode apply records the applied config sha only after the machine comes back, so when the
// patch is removed first the recorded sha still matches the reverted config and, before the fix, the
// controller saw nothing to do. The mock keeps the patch in reboot mode so its sha is never
// recorded, which makes the lost race reproduce on every run.
func TestRevertRebootRequiringPatchRecoversMachine(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), time.Second*30)
	t.Cleanup(cancel)

	testutils.WithRuntime(
		ctx, t, testutils.TestOptions{},
		func(_ context.Context, tc testutils.TestContext) {
			controller := machineconfig.NewStatusController(testutils.NewLifecycleManager(t, tc.State, nil), machineconfig.WithTryTimings(fastTryTimings))
			require.NoError(t, tc.Runtime.RegisterQController(controller))
		},
		func(ctx context.Context, tc testutils.TestContext) {
			st := tc.State

			machineServices := testutils.NewMachineServices(t, st)

			_, machines := createCluster(ctx, t, st, machineServices, "revert-wedge", 1, 0, withClusterMockOption(options.WithTalosVersion("1.13.0")))
			id := machines[0].Metadata().ID()

			const brokenMarker = "config-patch-test-file-broken"

			// The broken patch reports a reboot-requiring change, like Talos does for a machine.files
			// change; the initial config and the revert report no reboot. Because the patch always
			// reports reboot, the controller never records its sha through a follow-up no-op apply,
			// which is what makes the lost race reproduce on every run.
			machineServices.Get(id).OnApplyConfig = func(_ context.Context, req *machine.ApplyConfigurationRequest, _ state.State, _ string) (*machine.ApplyConfigurationResponse, error) {
				mode := machine.ApplyConfigurationRequest_NO_REBOOT
				if strings.Contains(string(req.GetData()), brokenMarker) {
					//nolint:staticcheck // Talos 1.9-1.13 answer an AUTO apply with REBOOT and MinTalosVersion is 1.9.0. Drop when MinTalosVersion moves past 1.13.
					mode = machine.ApplyConfigurationRequest_REBOOT
				}

				return &machine.ApplyConfigurationResponse{
					Messages: []*machine.ApplyConfiguration{{Mode: mode}},
				}, nil
			}

			// Wait for the initial (good) config to be applied and recorded.
			rtestutils.AssertResource(ctx, t, st, id, func(res *omni.ClusterMachineConfigStatus, a *assert.Assertions) {
				a.NotEmpty(res.TypedSpec().Value.ClusterMachineConfigSha256)
			})

			// Capture the good config so we can revert to it byte-for-byte later.
			goodCfg := func() []byte {
				cmc, err := safe.ReaderGetByID[*omni.ClusterMachineConfig](ctx, st, id)
				require.NoError(t, err)

				buf, err := cmc.TypedSpec().Value.GetUncompressedData()
				require.NoError(t, err)

				defer buf.Free()

				return slices.Clone(buf.Data())
			}()

			setStage := func(stage machine.MachineStatusEvent_MachineStage) {
				rmock.Mock[*omni.MachineStatusSnapshot](ctx, t, st, options.WithID(id), options.Modify(func(res *omni.MachineStatusSnapshot) error {
					if res.TypedSpec().Value.MachineStatus == nil {
						res.TypedSpec().Value.MachineStatus = &machine.MachineStatusEvent{}
					}

					res.TypedSpec().Value.MachineStatus.Stage = stage

					return nil
				}))
			}

			lastAppliedIsBroken := func() bool {
				reqs := machineServices.Get(id).GetApplyRequests()
				if len(reqs) == 0 {
					return false
				}

				return strings.Contains(string(reqs[len(reqs)-1].GetData()), brokenMarker)
			}

			// 1. Apply the broken, reboot-requiring patch.
			brokenCfg := "machine:\n  files:\n    - content: test\n      permissions: 0o666\n      path: /tmp/config-patch-test-file-broken-1.txt\n      op: create"

			rmock.Mock[*omni.ClusterMachineConfig](ctx, t, st, options.WithID(id), options.Modify(func(r *omni.ClusterMachineConfig) error {
				return r.TypedSpec().Value.SetUncompressedData([]byte(brokenCfg))
			}))

			// The broken config reaches the machine (it is now "rebooting into" it).
			require.EventuallyWithT(t, func(c *assert.CollectT) {
				assert.True(c, lastAppliedIsBroken(), "broken config should have been applied to the machine")
			}, 5*time.Second, 20*time.Millisecond)

			// 2. The machine reboots into the patch. Its sha was never recorded (the apply reported
			// a reboot), so the controller has no confirmed record of what the machine is running.
			setStage(machine.MachineStatusEvent_REBOOTING)

			// 3. Remove the broken patch while the machine is still mid-reboot: revert to the good config.
			rmock.Mock[*omni.ClusterMachineConfig](ctx, t, st, options.WithID(id), options.Modify(func(r *omni.ClusterMachineConfig) error {
				return r.TypedSpec().Value.SetUncompressedData(goodCfg)
			}))

			// 4. The machine comes back up (still running the broken config on disk).
			setStage(machine.MachineStatusEvent_RUNNING)

			// 5. The controller has to recover the machine by re-applying the reverted config so it
			// can reboot back into it. Before the fix it considered the machine in sync (recorded
			// sha == reverted config sha) and never re-applied, leaving it stuck and timing out this
			// assertion.
			require.EventuallyWithT(t, func(c *assert.CollectT) {
				assert.False(c, lastAppliedIsBroken(), "controller should re-apply the reverted config to recover the machine, but the last config applied is still the broken one")
			}, 10*time.Second, 50*time.Millisecond)
		},
	)
}

// setupMaintenanceMachine creates a single-machine cluster whose machine is booted in maintenance
// mode and needs Talos written to disk via the LifecycleService.
func setupMaintenanceMachine(
	ctx context.Context, t *testing.T, st state.State, machineServices *testutils.MachineServices,
	clusterName string, hasSystemDisk bool, bootID string,
	configureService ...func(*testutils.MachineServiceMock),
) string {
	return setupMaintenanceMachineWithClusterOpts(ctx, t, st, machineServices, clusterName, hasSystemDisk, bootID, nil, configureService...)
}

// setupMaintenanceMachineWithClusterOpts is setupMaintenanceMachine with additional createCluster
// options, e.g. to shape the machine config at its creation.
func setupMaintenanceMachineWithClusterOpts(
	ctx context.Context, t *testing.T, st state.State, machineServices *testutils.MachineServices,
	clusterName string, hasSystemDisk bool, bootID string,
	clusterOpts []createClusterOption,
	configureService ...func(*testutils.MachineServiceMock),
) string {
	_, machines := createCluster(
		ctx, t, st, machineServices, clusterName, 1, 0,
		append([]createClusterOption{
			withMachineStatusModifier(func(res *omni.MachineStatus) error {
				res.TypedSpec().Value.Maintenance = true
				res.TypedSpec().Value.TalosVersion = maintenanceMachineVersion

				if !hasSystemDisk {
					res.TypedSpec().Value.Hardware = &specs.MachineStatusSpec_HardwareStatus{}
				}

				return nil
			}),
		}, clusterOpts...)...,
	)

	id := machines[0].Metadata().ID()

	// Configure the machine service before the trigger resources below, so failure injection is in place
	// before the controller can run the operation.
	for _, configure := range configureService {
		configure(machineServices.Get(id))
	}

	// The target version differs from the machine's running version in minor and supports the API.
	rmock.Mock[*omni.MachineConfigGenOptions](ctx, t, st, options.WithID(id), options.Modify(func(res *omni.MachineConfigGenOptions) error {
		res.TypedSpec().Value.InstallImage.TalosVersion = maintenanceTargetVersion

		return nil
	}))

	// The maintenance config controller has applied its config for the current connection, so the
	// install/upgrade gate in reconcileUpgrade is open.
	markMaintenanceConfigApplied(ctx, t, st, id)

	rmock.Mock[*omni.MachineStatusSnapshot](ctx, t, st, options.WithID(id), options.Modify(func(res *omni.MachineStatusSnapshot) error {
		res.TypedSpec().Value.MachineStatus = &machine.MachineStatusEvent{Stage: machine.MachineStatusEvent_MAINTENANCE}
		res.TypedSpec().Value.BootId = bootID

		return nil
	}))

	return id
}

// markMaintenanceConfigApplied sets up a machine so the status controller's maintenance install/upgrade
// gate is open: the machine's siderolink Link has a known public key and the MaintenanceConfigStatus
// records an apply against that same key (see reconcileUpgrade's maintenance gate).
func markMaintenanceConfigApplied(ctx context.Context, t *testing.T, st state.State, id string) {
	const publicKey = "pk-applied"

	rmock.Mock[*siderolink.Link](ctx, t, st, options.WithID(id), options.Modify(func(res *siderolink.Link) error {
		res.TypedSpec().Value.Connected = true
		res.TypedSpec().Value.NodePublicKey = publicKey

		return nil
	}))

	rmock.Mock[*omni.MaintenanceConfigStatus](ctx, t, st, options.WithID(id), options.Modify(func(res *omni.MaintenanceConfigStatus) error {
		res.TypedSpec().Value.LastAppliedConfigHash = "applied"
		res.TypedSpec().Value.PublicKeyAtLastApply = publicKey

		return nil
	}))
}

// TestClusterLifecycleUpgrade verifies that a running (non-maintenance) Talos 1.13+ cluster machine
// with a version mismatch is upgraded through the cluster lifecycle path (LifecycleService.Upgrade via
// the lifecycle manager), not the legacy MachineService.Upgrade, and that the reboot is debounced by
// the boot ID.
func TestClusterLifecycleUpgrade(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), time.Second*30)
	t.Cleanup(cancel)

	provider := &testutils.FakeKubernetesProvider{}

	testutils.WithRuntime(
		ctx, t, testutils.TestOptions{},
		func(_ context.Context, tc testutils.TestContext) {
			require.NoError(t, tc.Runtime.RegisterQController(
				machineconfig.NewStatusController(testutils.NewLifecycleManager(t, tc.State, provider), machineconfig.WithTryTimings(fastTryTimings)),
			))
		},
		func(ctx context.Context, tc testutils.TestContext) {
			st := tc.State

			clusterName := "cluster-lifecycle-upgrade"

			machineServices := testutils.NewMachineServices(t, st)

			_, machines := createCluster(ctx, t, st, machineServices, clusterName, 1, 0)
			id := machines[0].Metadata().ID()

			// Wait for the initial config to be applied so the upgrade lock logic engages.
			rtestutils.AssertResource(ctx, t, st, id, func(res *omni.ClusterMachineConfigStatus, a *assert.Assertions) {
				a.NotEmpty(res.TypedSpec().Value.ClusterMachineConfigSha256)
			})

			nodeName := "node-" + id

			// Seed the node the cluster-upgrade path cordons and drains before rebooting.
			provider.SetClientset(testutils.NewFakeKubernetesClientset(nodeName))

			const bootID = "boot-cluster-upgrade"

			// The machine is up and running with a known boot ID.
			rmock.Mock[*omni.MachineStatusSnapshot](ctx, t, st, options.WithID(id), options.Modify(func(res *omni.MachineStatusSnapshot) error {
				res.TypedSpec().Value.MachineStatus = &machine.MachineStatusEvent{Stage: machine.MachineStatusEvent_RUNNING, Status: &machine.MachineStatusEvent_MachineStatus{Ready: true}}
				res.TypedSpec().Value.BootId = bootID

				return nil
			}))

			rmock.Mock[*omni.ClusterMachineIdentity](ctx, t, st, options.WithID(id), options.Modify(func(res *omni.ClusterMachineIdentity) error {
				res.TypedSpec().Value.Nodename = nodeName

				return nil
			}))

			// Free upgrade quota for the control plane machine set so the upgrade lock can be acquired.
			rmock.Mock[*omni.UpgradeRollout](ctx, t, st, options.WithID(clusterName), options.Modify(func(res *omni.UpgradeRollout) error {
				if res.TypedSpec().Value.MachineSetsUpgradeQuota == nil {
					res.TypedSpec().Value.MachineSetsUpgradeQuota = map[string]int32{}
				}

				res.TypedSpec().Value.MachineSetsUpgradeQuota[omni.ControlPlanesResourceID(clusterName)] = 1

				return nil
			}))

			// Request a same-minor upgrade: both the machine and the target support the LifecycleService API,
			// so this must take the cluster lifecycle path rather than the legacy one.
			targetVersion := "1.13.6"

			rmock.Mock[*omni.MachineConfigGenOptions](ctx, t, st, options.WithID(id), options.Modify(func(res *omni.MachineConfigGenOptions) error {
				res.TypedSpec().Value.InstallImage.TalosVersion = targetVersion

				return nil
			}))

			// The boot ID is recorded so the reboot is debounced, and the machine received a
			// LifecycleService.Upgrade (not the legacy MachineService.Upgrade).
			rtestutils.AssertResource(ctx, t, st, id, func(res *omni.ClusterMachineConfigStatus, a *assert.Assertions) {
				a.Equal(bootID, res.TypedSpec().Value.PreRebootBootId)
			})

			upgrades := machineServices.Get(id).GetLifecycleUpgradeRequests()
			require.NotEmpty(t, upgrades)
			assert.Contains(t, upgrades[0].GetSource().GetImageName(), targetVersion)
			assert.Empty(t, machineServices.Get(id).GetUpgradeRequests(), "the machine must not receive a legacy MachineService.Upgrade")
		},
	)
}

// TestClusterLifecycleUpgradeKubernetesDisabled checks that a machine without Kubernetes is upgraded without
// being cordoned and drained: it is not a Kubernetes node, so it has no node name nor a Kubernetes API to call.
func TestClusterLifecycleUpgradeKubernetesDisabled(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), time.Second*30)
	t.Cleanup(cancel)

	// no clientset: any Kubernetes API call fails
	provider := &testutils.FakeKubernetesProvider{}

	testutils.WithRuntime(
		ctx, t, testutils.TestOptions{},
		func(_ context.Context, tc testutils.TestContext) {
			require.NoError(t, tc.Runtime.RegisterQController(
				machineconfig.NewStatusController(testutils.NewLifecycleManager(t, tc.State, provider), machineconfig.WithTryTimings(fastTryTimings)),
			))
		},
		func(ctx context.Context, tc testutils.TestContext) {
			st := tc.State

			clusterName := "cluster-lifecycle-upgrade-no-kubernetes"

			machineServices := testutils.NewMachineServices(t, st)

			_, machines := createCluster(ctx, t, st, machineServices, clusterName, 1, 0,
				withClusterMockOption(options.Modify(func(res *omni.Cluster) error {
					res.TypedSpec().Value.Features = &specs.ClusterSpec_Features{Kubernetes: specs.FeatureState_FEATURE_STATE_DISABLED}

					return nil
				})),
			)
			id := machines[0].Metadata().ID()

			require.False(t, omni.RunsKubernetes(machines[0]))

			rtestutils.AssertResource(ctx, t, st, id, func(res *omni.ClusterMachineConfigStatus, a *assert.Assertions) {
				a.NotEmpty(res.TypedSpec().Value.ClusterMachineConfigSha256)
			})

			const bootID = "boot-cluster-upgrade-no-kubernetes"

			rmock.Mock[*omni.MachineStatusSnapshot](ctx, t, st, options.WithID(id), options.Modify(func(res *omni.MachineStatusSnapshot) error {
				res.TypedSpec().Value.MachineStatus = &machine.MachineStatusEvent{Stage: machine.MachineStatusEvent_RUNNING, Status: &machine.MachineStatusEvent_MachineStatus{Ready: true}}
				res.TypedSpec().Value.BootId = bootID

				return nil
			}))

			rmock.Mock[*omni.UpgradeRollout](ctx, t, st, options.WithID(clusterName), options.Modify(func(res *omni.UpgradeRollout) error {
				if res.TypedSpec().Value.MachineSetsUpgradeQuota == nil {
					res.TypedSpec().Value.MachineSetsUpgradeQuota = map[string]int32{}
				}

				res.TypedSpec().Value.MachineSetsUpgradeQuota[omni.ControlPlanesResourceID(clusterName)] = 1

				return nil
			}))

			targetVersion := "1.13.6"

			rmock.Mock[*omni.MachineConfigGenOptions](ctx, t, st, options.WithID(id), options.Modify(func(res *omni.MachineConfigGenOptions) error {
				res.TypedSpec().Value.InstallImage.TalosVersion = targetVersion

				return nil
			}))

			rtestutils.AssertResource(ctx, t, st, id, func(res *omni.ClusterMachineConfigStatus, a *assert.Assertions) {
				a.Equal(bootID, res.TypedSpec().Value.PreRebootBootId)
				a.Empty(res.TypedSpec().Value.CordonedNode)
			})

			upgrades := machineServices.Get(id).GetLifecycleUpgradeRequests()
			require.NotEmpty(t, upgrades)
			assert.Contains(t, upgrades[0].GetSource().GetImageName(), targetVersion)
		},
	)
}

// TestClusterLifecycleConvergesOnLiveVersion is a regression test for the upgrade re-trigger race.
//
// DecideLifecycleOp routes off the cached MachineStatus, which lags a reboot, so it can still ask for an
// upgrade just after the node has come back on the target version. runClusterLifecycle re-checks the
// node's live version and, finding it already at the target, converges instead of cordoning, draining and
// rebooting the machine a second time.
func TestClusterLifecycleConvergesOnLiveVersion(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), time.Second*30)
	t.Cleanup(cancel)

	testutils.WithRuntime(
		ctx, t, testutils.TestOptions{},
		func(_ context.Context, tc testutils.TestContext) {
			require.NoError(t, tc.Runtime.RegisterQController(
				machineconfig.NewStatusController(testutils.NewLifecycleManager(t, tc.State, nil), machineconfig.WithTryTimings(fastTryTimings)),
			))
		},
		func(ctx context.Context, tc testutils.TestContext) {
			st := tc.State

			clusterName := "cluster-lifecycle-converged"

			machineServices := testutils.NewMachineServices(t, st)

			_, machines := createCluster(ctx, t, st, machineServices, clusterName, 1, 0)
			id := machines[0].Metadata().ID()

			// Let the machine settle and resolve its schematic so the live re-check compares against the
			// schematic the machine genuinely reports.
			var installedSchematic string

			rtestutils.AssertResource(ctx, t, st, id, func(res *omni.ClusterMachineConfigStatus, a *assert.Assertions) {
				a.NotEmpty(res.TypedSpec().Value.ClusterMachineConfigSha256)
				a.NotEmpty(res.TypedSpec().Value.SchematicId)

				installedSchematic = res.TypedSpec().Value.SchematicId
			})

			targetVersion := "1.13.6"

			// The node already runs the target version live, even though the cached MachineStatus still
			// reports the old one (the post-reboot lag the re-check is meant to absorb).
			machineServices.ForEach(func(m *testutils.MachineServiceMock) {
				m.SetVersionHandler(func(context.Context, *emptypb.Empty) (*machine.VersionResponse, error) {
					return &machine.VersionResponse{
						Messages: []*machine.Version{{Version: &machine.VersionInfo{Tag: "v" + targetVersion}}},
					}, nil
				})
			})

			rmock.Mock[*omni.MachineStatusSnapshot](ctx, t, st, options.WithID(id), options.Modify(func(res *omni.MachineStatusSnapshot) error {
				res.TypedSpec().Value.MachineStatus = &machine.MachineStatusEvent{Stage: machine.MachineStatusEvent_RUNNING, Status: &machine.MachineStatusEvent_MachineStatus{Ready: true}}
				res.TypedSpec().Value.BootId = "boot-converged"

				return nil
			}))

			rmock.Mock[*omni.UpgradeRollout](ctx, t, st, options.WithID(clusterName), options.Modify(func(res *omni.UpgradeRollout) error {
				if res.TypedSpec().Value.MachineSetsUpgradeQuota == nil {
					res.TypedSpec().Value.MachineSetsUpgradeQuota = map[string]int32{}
				}

				res.TypedSpec().Value.MachineSetsUpgradeQuota[omni.ControlPlanesResourceID(clusterName)] = 1

				return nil
			}))

			// Target the live version, keeping the resolved schematic so only the version mismatch (from the
			// lagging MachineStatus) would route to an upgrade.
			rmock.Mock[*omni.MachineConfigGenOptions](ctx, t, st, options.WithID(id), options.Modify(func(res *omni.MachineConfigGenOptions) error {
				res.TypedSpec().Value.InstallImage.TalosVersion = targetVersion
				res.TypedSpec().Value.InstallImage.SchematicId = installedSchematic

				return nil
			}))

			// The config status converges to the live version with the reboot marker left empty. Had the
			// controller re-triggered instead, it would have recorded the boot ID and never stamped the
			// target version here, so this pair of positive checks rules out a spurious upgrade.
			rtestutils.AssertResource(ctx, t, st, id, func(res *omni.ClusterMachineConfigStatus, a *assert.Assertions) {
				a.Equal(targetVersion, res.TypedSpec().Value.TalosVersion)
				a.Empty(res.TypedSpec().Value.PreRebootBootId)
			})
		},
	)
}

// TestClusterLifecycleHoldsUpgradeLockUntilFinalized verifies the upgrade lock is held until the node is
// finalized: when the post-reboot uncordon fails, the lock stays held so the rollout waits rather than
// freeing the quota slot and letting the next machine start through an unfinalized node.
func TestClusterLifecycleHoldsUpgradeLockUntilFinalized(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), time.Second*30)
	t.Cleanup(cancel)

	provider := &testutils.FakeKubernetesProvider{}

	testutils.WithRuntime(
		ctx, t, testutils.TestOptions{},
		func(_ context.Context, tc testutils.TestContext) {
			require.NoError(t, tc.Runtime.RegisterQController(
				machineconfig.NewStatusController(testutils.NewLifecycleManager(t, tc.State, provider), machineconfig.WithTryTimings(fastTryTimings)),
			))
		},
		func(ctx context.Context, tc testutils.TestContext) {
			st := tc.State

			clusterName := "cluster-lifecycle-finalize-fail"

			machineServices := testutils.NewMachineServices(t, st)

			_, machines := createCluster(ctx, t, st, machineServices, clusterName, 1, 0)
			id := machines[0].Metadata().ID()

			var installedSchematic string

			rtestutils.AssertResource(ctx, t, st, id, func(res *omni.ClusterMachineConfigStatus, a *assert.Assertions) {
				a.NotEmpty(res.TypedSpec().Value.ClusterMachineConfigSha256)
				a.NotEmpty(res.TypedSpec().Value.SchematicId)

				installedSchematic = res.TypedSpec().Value.SchematicId
			})

			nodeName := "node-" + id

			// Step 1 needs cordon/drain/reboot to succeed, so seed the node into a working clientset.
			provider.SetClientset(testutils.NewFakeKubernetesClientset(nodeName))

			rmock.Mock[*omni.ClusterMachineIdentity](ctx, t, st, options.WithID(id), options.Modify(func(res *omni.ClusterMachineIdentity) error {
				res.TypedSpec().Value.Nodename = nodeName

				return nil
			}))

			rmock.Mock[*omni.UpgradeRollout](ctx, t, st, options.WithID(clusterName), options.Modify(func(res *omni.UpgradeRollout) error {
				if res.TypedSpec().Value.MachineSetsUpgradeQuota == nil {
					res.TypedSpec().Value.MachineSetsUpgradeQuota = map[string]int32{}
				}

				res.TypedSpec().Value.MachineSetsUpgradeQuota[omni.ControlPlanesResourceID(clusterName)] = 1

				return nil
			}))

			rmock.Mock[*omni.MachineStatusSnapshot](ctx, t, st, options.WithID(id), options.Modify(func(res *omni.MachineStatusSnapshot) error {
				res.TypedSpec().Value.MachineStatus = &machine.MachineStatusEvent{Stage: machine.MachineStatusEvent_RUNNING, Status: &machine.MachineStatusEvent_MachineStatus{Ready: true}}
				res.TypedSpec().Value.BootId = "boot-before"

				return nil
			}))

			targetVersion := "1.13.6"

			rmock.Mock[*omni.MachineConfigGenOptions](ctx, t, st, options.WithID(id), options.Modify(func(res *omni.MachineConfigGenOptions) error {
				res.TypedSpec().Value.InstallImage.TalosVersion = targetVersion
				res.TypedSpec().Value.InstallImage.SchematicId = installedSchematic

				return nil
			}))

			// The upgrade triggers (live version still differs) and takes the upgrade lock.
			rtestutils.AssertResource(ctx, t, st, id, func(res *omni.ClusterMachineConfigStatus, a *assert.Assertions) {
				a.Equal("boot-before", res.TypedSpec().Value.PreRebootBootId)
			})

			rtestutils.AssertResource(ctx, t, st, id, func(res *omni.ClusterMachine, a *assert.Assertions) {
				a.True(res.Metadata().Finalizers().Has(machineconfig.UpgradeFinalizer))
			})

			// Swap in a clientset whose node reads fail, so the post-reboot uncordon can never succeed.
			uncordonAttempted := make(chan struct{}, 1)

			failingClientset := testutils.NewFakeKubernetesClientset(nodeName)
			failingClientset.PrependReactor("get", "nodes", func(ktesting.Action) (bool, k8sruntime.Object, error) {
				select {
				case uncordonAttempted <- struct{}{}:
				default:
				}

				return true, nil, errors.New("node unreachable")
			})
			provider.SetClientset(failingClientset)

			// The node comes back on the target version, so the controller converges and moves to finalize.
			machineServices.ForEach(func(m *testutils.MachineServiceMock) {
				m.SetVersionHandler(func(context.Context, *emptypb.Empty) (*machine.VersionResponse, error) {
					return &machine.VersionResponse{
						Messages: []*machine.Version{{Version: &machine.VersionInfo{Tag: "v" + targetVersion}}},
					}, nil
				})
			})

			rmock.Mock[*omni.MachineStatusSnapshot](ctx, t, st, options.WithID(id), options.Modify(func(res *omni.MachineStatusSnapshot) error {
				res.TypedSpec().Value.MachineStatus = &machine.MachineStatusEvent{Stage: machine.MachineStatusEvent_RUNNING, Status: &machine.MachineStatusEvent_MachineStatus{Ready: true}}
				res.TypedSpec().Value.BootId = "boot-after"

				return nil
			}))

			// Finalize (uncordon) is attempted, proving we reached the finalize step.
			select {
			case <-uncordonAttempted:
			case <-ctx.Done():
				t.Fatal("uncordon was never attempted")
			}

			// Because it fails, the upgrade lock is still held.
			rtestutils.AssertResource(ctx, t, st, id, func(res *omni.ClusterMachine, a *assert.Assertions) {
				a.True(res.Metadata().Finalizers().Has(machineconfig.UpgradeFinalizer), "the upgrade lock must be held until the node is finalized")
			})
		},
	)
}

// triggerClusterUpgrade points machine id at targetVersion, gives it a node name, and frees control-plane
// upgrade quota, so the controller runs the cluster-lifecycle upgrade for it.
func triggerClusterUpgrade(ctx context.Context, t *testing.T, st state.State, clusterName, id, nodeName, targetVersion string) {
	rmock.Mock[*omni.MachineStatusSnapshot](ctx, t, st, options.WithID(id), options.Modify(func(res *omni.MachineStatusSnapshot) error {
		res.TypedSpec().Value.MachineStatus = &machine.MachineStatusEvent{Stage: machine.MachineStatusEvent_RUNNING, Status: &machine.MachineStatusEvent_MachineStatus{Ready: true}}
		res.TypedSpec().Value.BootId = "boot-" + id

		return nil
	}))

	rmock.Mock[*omni.ClusterMachineIdentity](ctx, t, st, options.WithID(id), options.Modify(func(res *omni.ClusterMachineIdentity) error {
		res.TypedSpec().Value.Nodename = nodeName

		return nil
	}))

	rmock.Mock[*omni.UpgradeRollout](ctx, t, st, options.WithID(clusterName), options.Modify(func(res *omni.UpgradeRollout) error {
		if res.TypedSpec().Value.MachineSetsUpgradeQuota == nil {
			res.TypedSpec().Value.MachineSetsUpgradeQuota = map[string]int32{}
		}

		res.TypedSpec().Value.MachineSetsUpgradeQuota[omni.ControlPlanesResourceID(clusterName)] = 1

		return nil
	}))

	rmock.Mock[*omni.MachineConfigGenOptions](ctx, t, st, options.WithID(id), options.Modify(func(res *omni.MachineConfigGenOptions) error {
		res.TypedSpec().Value.InstallImage.TalosVersion = targetVersion

		return nil
	}))
}

// TestClusterLifecycleForfeitsEtcdLeadership verifies a control-plane node in a multi-control-plane cluster
// forfeits etcd leadership before the upgrade reboot.
func TestClusterLifecycleForfeitsEtcdLeadership(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), time.Second*30)
	t.Cleanup(cancel)

	provider := &testutils.FakeKubernetesProvider{}

	testutils.WithRuntime(
		ctx, t, testutils.TestOptions{},
		func(_ context.Context, tc testutils.TestContext) {
			require.NoError(t, tc.Runtime.RegisterQController(
				machineconfig.NewStatusController(testutils.NewLifecycleManager(t, tc.State, provider), machineconfig.WithTryTimings(fastTryTimings)),
			))
		},
		func(ctx context.Context, tc testutils.TestContext) {
			st := tc.State
			clusterName := "cluster-forfeit"
			machineServices := testutils.NewMachineServices(t, st)

			// Three control planes, so the upgraded control plane has somewhere to hand leadership off to.
			_, machines := createCluster(ctx, t, st, machineServices, clusterName, 3, 0)
			id := machines[0].Metadata().ID()

			rtestutils.AssertResource(ctx, t, st, id, func(res *omni.ClusterMachineConfigStatus, a *assert.Assertions) {
				a.NotEmpty(res.TypedSpec().Value.ClusterMachineConfigSha256)
			})

			nodeName := "node-" + id
			provider.SetClientset(testutils.NewFakeKubernetesClientset(nodeName))

			triggerClusterUpgrade(ctx, t, st, clusterName, id, nodeName, "1.13.6")

			// The control-plane node forfeits etcd leadership before its reboot.
			require.EventuallyWithT(t, func(c *assert.CollectT) {
				assert.Positive(c, machineServices.Get(id).GetEtcdForfeitLeadershipCount())
			}, 10*time.Second, 50*time.Millisecond)
		},
	)
}

// TestClusterLifecycleSkipsEtcdForfeitForLoneControlPlane verifies a lone control plane does not forfeit
// etcd leadership (there is nowhere to hand it off to).
func TestClusterLifecycleSkipsEtcdForfeitForLoneControlPlane(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), time.Second*30)
	t.Cleanup(cancel)

	provider := &testutils.FakeKubernetesProvider{}

	testutils.WithRuntime(
		ctx, t, testutils.TestOptions{},
		func(_ context.Context, tc testutils.TestContext) {
			require.NoError(t, tc.Runtime.RegisterQController(
				machineconfig.NewStatusController(testutils.NewLifecycleManager(t, tc.State, provider), machineconfig.WithTryTimings(fastTryTimings)),
			))
		},
		func(ctx context.Context, tc testutils.TestContext) {
			st := tc.State
			clusterName := "cluster-lone-cp"
			machineServices := testutils.NewMachineServices(t, st)

			_, machines := createCluster(ctx, t, st, machineServices, clusterName, 1, 0)
			id := machines[0].Metadata().ID()

			rtestutils.AssertResource(ctx, t, st, id, func(res *omni.ClusterMachineConfigStatus, a *assert.Assertions) {
				a.NotEmpty(res.TypedSpec().Value.ClusterMachineConfigSha256)
			})

			nodeName := "node-" + id
			provider.SetClientset(testutils.NewFakeKubernetesClientset(nodeName))

			triggerClusterUpgrade(ctx, t, st, clusterName, id, nodeName, "1.13.6")

			// Wait until the upgrade has run (boot ID recorded): the forfeit, if any, happens during the run.
			rtestutils.AssertResource(ctx, t, st, id, func(res *omni.ClusterMachineConfigStatus, a *assert.Assertions) {
				a.NotEmpty(res.TypedSpec().Value.PreRebootBootId)
			})

			// A lone control plane must not forfeit leadership.
			assert.Zero(t, machineServices.Get(id).GetEtcdForfeitLeadershipCount())
		},
	)
}

// highPriorityConfigOption returns a Mock option that appends high-priority config documents — image
// factory registry auth (cri.RegistryAuthConfig) and a custom CA / trusted roots
// (security.TrustedRootsConfig) — to a machine's rendered ClusterMachineConfig, so the status
// controller sees them as high-priority documents.
func highPriorityConfigOption() options.MockOption {
	return options.Modify(func(res *omni.ClusterMachineConfig) error {
		buffer, err := res.TypedSpec().Value.GetUncompressedData()
		if err != nil {
			return err
		}

		defer buffer.Free()

		provider, err := configloader.NewFromBytes(buffer.Data())
		if err != nil {
			return err
		}

		authDoc := cri.NewRegistryAuthConfigV1Alpha1("registry.example.com")
		authDoc.RegistryUsername = "user"
		authDoc.RegistryPassword = "pass"

		caDoc := security.NewTrustedRootsConfigV1Alpha1()
		caDoc.MetaName = "custom-ca"
		caDoc.Certificates = "-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----"

		docs := append(provider.Documents(), authDoc, caDoc)

		ctr, err := container.New(docs...)
		if err != nil {
			return err
		}

		data, err := ctr.EncodeBytes(encoder.WithComments(encoder.CommentsDisabled))
		if err != nil {
			return err
		}

		return res.TypedSpec().Value.SetUncompressedData(data)
	})
}

// addHighPriorityConfig injects the high-priority documents into an already-created ClusterMachineConfig.
func addHighPriorityConfig(ctx context.Context, t *testing.T, st state.State, id string) {
	rmock.Mock[*omni.ClusterMachineConfig](ctx, t, st, options.WithID(id), highPriorityConfigOption())
}

// TestClusterUpgradeDeferredForHighPriorityConfig verifies that when an in-cluster machine has both a
// pending upgrade and a pending high-priority config change (image factory registry auth / custom CA),
// the upgrade is deferred and the config is applied first — the upgrade pulls the installer image and
// needs those credentials/CA on the machine already.
func TestClusterUpgradeDeferredForHighPriorityConfig(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), time.Second*30)
	t.Cleanup(cancel)

	provider := &testutils.FakeKubernetesProvider{}

	testutils.WithRuntime(
		ctx, t, testutils.TestOptions{},
		func(_ context.Context, tc testutils.TestContext) {
			require.NoError(t, tc.Runtime.RegisterQController(
				machineconfig.NewStatusController(testutils.NewLifecycleManager(t, tc.State, provider), machineconfig.WithTryTimings(fastTryTimings)),
			))
		},
		func(ctx context.Context, tc testutils.TestContext) {
			st := tc.State

			clusterName := "cluster-hp-defer"

			machineServices := testutils.NewMachineServices(t, st)

			_, machines := createCluster(ctx, t, st, machineServices, clusterName, 1, 0, withClusterMockOption(options.WithTalosVersion("1.13.0")))
			id := machines[0].Metadata().ID()

			// Wait for the initial config to be applied (records the empty high-priority hash baseline).
			rtestutils.AssertResource(ctx, t, st, id, func(res *omni.ClusterMachineConfigStatus, a *assert.Assertions) {
				a.NotEmpty(res.TypedSpec().Value.ClusterMachineConfigSha256)
			})

			nodeName := "node-" + id
			provider.SetClientset(testutils.NewFakeKubernetesClientset(nodeName))

			// Make config apply require a reboot so the applied high-priority hash is never recorded and the
			// change stays pending, keeping the upgrade deferred for the whole test.
			machineServices.ForEach(func(m *testutils.MachineServiceMock) {
				m.OnApplyConfig = func(_ context.Context, _ *machine.ApplyConfigurationRequest, _ state.State, _ string) (*machine.ApplyConfigurationResponse, error) {
					//nolint:staticcheck // Talos 1.9-1.13 answer an AUTO apply with REBOOT and MinTalosVersion is 1.9.0. Drop when MinTalosVersion moves past 1.13.
					mode := machine.ApplyConfigurationRequest_REBOOT

					return &machine.ApplyConfigurationResponse{
						Messages: []*machine.ApplyConfiguration{{Mode: mode}},
					}, nil
				}
			})

			// A high-priority config change is now pending. Wait until the controller has actually observed
			// and pushed it (an apply request carrying the high-priority docs) BEFORE requesting the upgrade.
			// The upgrade trigger and the config change are separate resources, so if the upgrade became
			// visible to the controller first it would run against a config with no high-priority docs yet
			// (highPriorityPending still false). Waiting for the apply pins the doc into the controller's
			// cache (COSI caches are monotonic), making the deferral deterministic.
			addHighPriorityConfig(ctx, t, st, id)

			require.EventuallyWithT(t, func(collect *assert.CollectT) {
				requests := machineServices.Get(id).GetApplyRequests()
				if !assert.NotEmpty(collect, requests) {
					return
				}

				assert.Contains(collect, string(requests[len(requests)-1].GetData()), "RegistryAuthConfig")
			}, time.Second*5, 50*time.Millisecond)

			// Now request a version upgrade. The high-priority change stays pending (config apply requires a
			// reboot, so its hash is never recorded), so the upgrade is deferred and no LifecycleService.Upgrade
			// is issued.
			triggerClusterUpgrade(ctx, t, st, clusterName, id, nodeName, "1.13.6")

			require.Never(t, func() bool {
				return len(machineServices.Get(id).GetLifecycleUpgradeRequests()) > 0
			}, time.Second, 50*time.Millisecond)
		},
	)
}

// grubUseUKICmdlineOption returns a Mock option that sets .machine.install.grubUseUKICmdline in a machine's
// rendered ClusterMachineConfig and records it on the resource, as ClusterMachineConfigController does.
func grubUseUKICmdlineOption(value bool) options.MockOption {
	return options.Modify(func(res *omni.ClusterMachineConfig) error {
		res.TypedSpec().Value.GrubUseUkiCmdline = value

		buffer, err := res.TypedSpec().Value.GetUncompressedData()
		if err != nil {
			return err
		}

		defer buffer.Free()

		patch, err := configpatcher.LoadPatch(fmt.Appendf(nil, "machine:\n  install:\n    grubUseUKICmdline: %t\n", value))
		if err != nil {
			return err
		}

		patched, err := configpatcher.Apply(configpatcher.WithBytes(buffer.Data()), []configpatcher.Patch{patch})
		if err != nil {
			return err
		}

		data, err := patched.Bytes()
		if err != nil {
			return err
		}

		return res.TypedSpec().Value.SetUncompressedData(data)
	})
}

// TestClusterUpgradeDeferredForGrubUseUKICmdlineChange verifies that a pending change of grubUseUKICmdline
// defers an upgrade like a high-priority config document does: the installer reads it from the config on the
// machine, so it has to be applied before the upgrade.
func TestClusterUpgradeDeferredForGrubUseUKICmdlineChange(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), time.Second*30)
	t.Cleanup(cancel)

	provider := &testutils.FakeKubernetesProvider{}

	testutils.WithRuntime(
		ctx, t, testutils.TestOptions{},
		func(_ context.Context, tc testutils.TestContext) {
			require.NoError(t, tc.Runtime.RegisterQController(
				machineconfig.NewStatusController(testutils.NewLifecycleManager(t, tc.State, provider), machineconfig.WithTryTimings(fastTryTimings)),
			))
		},
		func(ctx context.Context, tc testutils.TestContext) {
			st := tc.State

			clusterName := "cluster-grub-defer"

			machineServices := testutils.NewMachineServices(t, st)

			_, machines := createCluster(ctx, t, st, machineServices, clusterName, 1, 0, withClusterMockOption(options.WithTalosVersion("1.13.0")))
			id := machines[0].Metadata().ID()

			// The machine starts with the legacy GRUB command line, applied.
			rmock.Mock[*omni.ClusterMachineConfig](ctx, t, st, options.WithID(id), grubUseUKICmdlineOption(false))

			require.EventuallyWithT(t, func(collect *assert.CollectT) {
				requests := machineServices.Get(id).GetApplyRequests()
				if !assert.NotEmpty(collect, requests) {
					return
				}

				assert.Contains(collect, string(requests[len(requests)-1].GetData()), "grubUseUKICmdline: false")
			}, time.Second*5, 50*time.Millisecond)

			nodeName := "node-" + id
			provider.SetClientset(testutils.NewFakeKubernetesClientset(nodeName))

			// Make config apply require a reboot so the change is never recorded as applied and stays pending.
			machineServices.ForEach(func(m *testutils.MachineServiceMock) {
				m.OnApplyConfig = func(_ context.Context, _ *machine.ApplyConfigurationRequest, _ state.State, _ string) (*machine.ApplyConfigurationResponse, error) {
					//nolint:staticcheck // Talos 1.9-1.13 answer an AUTO apply with REBOOT and MinTalosVersion is 1.9.0. Drop when MinTalosVersion moves past 1.13.
					mode := machine.ApplyConfigurationRequest_REBOOT

					return &machine.ApplyConfigurationResponse{
						Messages: []*machine.ApplyConfiguration{{Mode: mode}},
					}, nil
				}
			})

			rmock.Mock[*omni.ClusterMachineConfig](ctx, t, st, options.WithID(id), grubUseUKICmdlineOption(true))

			require.EventuallyWithT(t, func(collect *assert.CollectT) {
				requests := machineServices.Get(id).GetApplyRequests()
				if !assert.NotEmpty(collect, requests) {
					return
				}

				assert.Contains(collect, string(requests[len(requests)-1].GetData()), "grubUseUKICmdline: true")
			}, time.Second*5, 50*time.Millisecond)

			triggerClusterUpgrade(ctx, t, st, clusterName, id, nodeName, "1.13.6")

			require.Never(t, func() bool {
				return len(machineServices.Get(id).GetLifecycleUpgradeRequests()) > 0
			}, time.Second, 50*time.Millisecond)
		},
	)
}

// TestClusterUpgradeProceedsWithGrubUseUKICmdlineInSync verifies that a machine whose config already has grubUseUKICmdline
// set to true is not held back when the flag starts counting as high-priority config (e.g., on the first reconcile after
// an Omni update): its config is in sync, so the hash is recorded without an apply and the upgrade proceeds.
func TestClusterUpgradeProceedsWithGrubUseUKICmdlineInSync(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), time.Second*30)
	t.Cleanup(cancel)

	provider := &testutils.FakeKubernetesProvider{}

	testutils.WithRuntime(
		ctx, t, testutils.TestOptions{},
		func(_ context.Context, tc testutils.TestContext) {
			require.NoError(t, tc.Runtime.RegisterQController(
				machineconfig.NewStatusController(testutils.NewLifecycleManager(t, tc.State, provider), machineconfig.WithTryTimings(fastTryTimings)),
			))
		},
		func(ctx context.Context, tc testutils.TestContext) {
			st := tc.State

			clusterName := "cluster-grub-in-sync"

			machineServices := testutils.NewMachineServices(t, st)

			_, machines := createCluster(ctx, t, st, machineServices, clusterName, 1, 0, withClusterMockOption(options.WithTalosVersion("1.13.0")))
			id := machines[0].Metadata().ID()

			rtestutils.AssertResource(ctx, t, st, id, func(res *omni.ClusterMachineConfigStatus, a *assert.Assertions) {
				a.NotEmpty(res.TypedSpec().Value.ClusterMachineConfigSha256)
				a.Empty(res.TypedSpec().Value.AppliedHighPriorityConfigHash)
			})

			nodeName := "node-" + id
			provider.SetClientset(testutils.NewFakeKubernetesClientset(nodeName))

			// Only the recorded flag changes, the config itself stays in sync: the desired hash now differs from the
			// recorded one, like for every machine with the flag on the first reconcile after this was introduced.
			rmock.Mock[*omni.ClusterMachineConfig](ctx, t, st, options.WithID(id), options.Modify(func(res *omni.ClusterMachineConfig) error {
				res.TypedSpec().Value.GrubUseUkiCmdline = true

				return nil
			}))

			// an upgrade which runs before the flag is seen holds the config apply back until the machine reboots, which it does not do here
			rtestutils.AssertResource(ctx, t, st, id, func(res *omni.ClusterMachineConfigStatus, a *assert.Assertions) {
				a.NotEmpty(res.TypedSpec().Value.AppliedHighPriorityConfigHash)
			})

			triggerClusterUpgrade(ctx, t, st, clusterName, id, nodeName, "1.13.6")

			rtestutils.AssertResource(ctx, t, st, id, func(res *omni.ClusterMachineConfigStatus, a *assert.Assertions) {
				a.NotEmpty(res.TypedSpec().Value.PreRebootBootId)
			})

			require.NotEmpty(t, machineServices.Get(id).GetLifecycleUpgradeRequests())
		},
	)
}

// TestClusterUpgradeProceedsAfterHighPriorityConfigApplied verifies the deferral is temporary: once the
// high-priority config has been applied, the upgrade is no longer pending and proceeds normally.
func TestClusterUpgradeProceedsAfterHighPriorityConfigApplied(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), time.Second*30)
	t.Cleanup(cancel)

	provider := &testutils.FakeKubernetesProvider{}

	testutils.WithRuntime(
		ctx, t, testutils.TestOptions{},
		func(_ context.Context, tc testutils.TestContext) {
			require.NoError(t, tc.Runtime.RegisterQController(
				machineconfig.NewStatusController(testutils.NewLifecycleManager(t, tc.State, provider), machineconfig.WithTryTimings(fastTryTimings)),
			))
		},
		func(ctx context.Context, tc testutils.TestContext) {
			st := tc.State

			clusterName := "cluster-hp-proceed"

			machineServices := testutils.NewMachineServices(t, st)

			_, machines := createCluster(ctx, t, st, machineServices, clusterName, 1, 0)
			id := machines[0].Metadata().ID()

			rtestutils.AssertResource(ctx, t, st, id, func(res *omni.ClusterMachineConfigStatus, a *assert.Assertions) {
				a.NotEmpty(res.TypedSpec().Value.ClusterMachineConfigSha256)
			})

			nodeName := "node-" + id
			provider.SetClientset(testutils.NewFakeKubernetesClientset(nodeName))

			// Config apply succeeds without a reboot (mock default), so the applied high-priority hash is
			// recorded and the change stops being pending.
			addHighPriorityConfig(ctx, t, st, id)

			triggerClusterUpgrade(ctx, t, st, clusterName, id, nodeName, "1.13.6")

			// The upgrade eventually runs (boot ID recorded and a LifecycleService.Upgrade is issued), proving
			// the deferral released once the high-priority config was applied.
			rtestutils.AssertResource(ctx, t, st, id, func(res *omni.ClusterMachineConfigStatus, a *assert.Assertions) {
				a.NotEmpty(res.TypedSpec().Value.PreRebootBootId)
			})

			require.NotEmpty(t, machineServices.Get(id).GetLifecycleUpgradeRequests())
		},
	)
}

// TestClusterUpgradeWaitsForRebootWithHighPriorityConfig verifies that a high-priority config change which arrives while the machine reboots
// after its upgrade does not uncordon the node and does not release the upgrade lock before the machine is back.
func TestClusterUpgradeWaitsForRebootWithHighPriorityConfig(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), time.Second*30)
	t.Cleanup(cancel)

	provider := &testutils.FakeKubernetesProvider{}

	testutils.WithRuntime(
		ctx, t, testutils.TestOptions{},
		func(_ context.Context, tc testutils.TestContext) {
			require.NoError(t, tc.Runtime.RegisterQController(
				machineconfig.NewStatusController(testutils.NewLifecycleManager(t, tc.State, provider), machineconfig.WithTryTimings(fastTryTimings)),
			))
		},
		func(ctx context.Context, tc testutils.TestContext) {
			st := tc.State

			clusterName := "cluster-hp-reboot"

			machineServices := testutils.NewMachineServices(t, st)

			_, machines := createCluster(ctx, t, st, machineServices, clusterName, 1, 0)
			id := machines[0].Metadata().ID()

			rtestutils.AssertResource(ctx, t, st, id, func(res *omni.ClusterMachineConfigStatus, a *assert.Assertions) {
				a.NotEmpty(res.TypedSpec().Value.ClusterMachineConfigSha256)
			})

			nodeName := "node-" + id
			clientset := testutils.NewFakeKubernetesClientset(nodeName)
			provider.SetClientset(clientset)

			triggerClusterUpgrade(ctx, t, st, clusterName, id, nodeName, "1.13.6")

			rtestutils.AssertResource(ctx, t, st, id, func(res *omni.ClusterMachineConfigStatus, a *assert.Assertions) {
				a.Equal("boot-"+id, res.TypedSpec().Value.PreRebootBootId)
			})

			addHighPriorityConfig(ctx, t, st, id)
			assertPendingConfigDiff(ctx, t, st, id, "RegistryAuthConfig")

			// the reconciles of a machine run one by one, so the one which saw the high-priority config has finished once the next one is seen
			rmock.Mock[*omni.ClusterMachineConfig](ctx, t, st, options.WithID(id), grubUseUKICmdlineOption(true))
			assertPendingConfigDiff(ctx, t, st, id, "grubUseUKICmdline: true")

			node, err := clientset.CoreV1().Nodes().Get(ctx, nodeName, metav1.GetOptions{})
			require.NoError(t, err)
			assert.True(t, node.Spec.Unschedulable, "the node must stay cordoned while the machine reboots")

			clusterMachine, err := safe.StateGetByID[*omni.ClusterMachine](ctx, st, id)
			require.NoError(t, err)
			assert.True(t, clusterMachine.Metadata().Finalizers().Has(machineconfig.UpgradeFinalizer), "the upgrade lock must be held while the machine reboots")

			rmock.Mock[*omni.MachineStatusSnapshot](ctx, t, st, options.WithID(id), options.Modify(func(res *omni.MachineStatusSnapshot) error {
				res.TypedSpec().Value.BootId = "boot-after"

				return nil
			}))

			rtestutils.AssertResource(ctx, t, st, id, func(res *omni.ClusterMachineConfigStatus, a *assert.Assertions) {
				a.Empty(res.TypedSpec().Value.PreRebootBootId, "the reboot must be finalized once the machine is back")
				a.Empty(res.TypedSpec().Value.CordonedNode)
			})
		},
	)
}

// TestCancelledClusterUpgradeUncordonsNode verifies that the node an upgrade cordoned is uncordoned once the upgrade is not needed
// anymore, when no attempt of the upgrade rebooted the machine.
func TestCancelledClusterUpgradeUncordonsNode(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), time.Second*30)
	t.Cleanup(cancel)

	provider := &testutils.FakeKubernetesProvider{}

	testutils.WithRuntime(
		ctx, t, testutils.TestOptions{},
		func(_ context.Context, tc testutils.TestContext) {
			require.NoError(t, tc.Runtime.RegisterQController(
				machineconfig.NewStatusController(testutils.NewLifecycleManager(t, tc.State, provider), machineconfig.WithTryTimings(fastTryTimings)),
			))
		},
		func(ctx context.Context, tc testutils.TestContext) {
			st := tc.State

			clusterName := "cluster-cancel-uncordon"

			machineServices := testutils.NewMachineServices(t, st)

			_, machines := createCluster(ctx, t, st, machineServices, clusterName, 1, 0)
			id := machines[0].Metadata().ID()

			rtestutils.AssertResource(ctx, t, st, id, func(res *omni.ClusterMachineConfigStatus, a *assert.Assertions) {
				a.NotEmpty(res.TypedSpec().Value.ClusterMachineConfigSha256)
			})

			genOptions, err := safe.StateGetByID[*omni.MachineConfigGenOptions](ctx, st, id)
			require.NoError(t, err)

			runningVersion := genOptions.TypedSpec().Value.InstallImage.TalosVersion

			nodeName := "node-" + id
			clientset := testutils.NewFakeKubernetesClientset(nodeName)
			provider.SetClientset(clientset)

			// every attempt fails after it cordoned and drained the node
			machineServices.Get(id).SetRebootHandler(func() error { return errors.New("reboot refused") })

			triggerClusterUpgrade(ctx, t, st, clusterName, id, nodeName, "1.13.6")

			rtestutils.AssertResource(ctx, t, st, id, func(res *omni.ClusterMachineConfigStatus, a *assert.Assertions) {
				a.Contains(res.TypedSpec().Value.LastConfigError, "reboot refused")
				a.Equal(nodeName, res.TypedSpec().Value.CordonedNode)
			})

			node, err := clientset.CoreV1().Nodes().Get(ctx, nodeName, metav1.GetOptions{})
			require.NoError(t, err)
			assert.True(t, node.Spec.Unschedulable, "the node must stay cordoned while the upgrade is still needed")

			rmock.Mock[*omni.MachineConfigGenOptions](ctx, t, st, options.WithID(id), options.Modify(func(res *omni.MachineConfigGenOptions) error {
				res.TypedSpec().Value.InstallImage.TalosVersion = runningVersion

				return nil
			}))

			rtestutils.AssertResource(ctx, t, st, id, func(res *omni.ClusterMachine, a *assert.Assertions) {
				a.False(res.Metadata().Finalizers().Has(machineconfig.UpgradeFinalizer), "the upgrade lock must be released once the upgrade is not needed anymore")
			})

			node, err = clientset.CoreV1().Nodes().Get(ctx, nodeName, metav1.GetOptions{})
			require.NoError(t, err)
			assert.False(t, node.Spec.Unschedulable, "the node must be uncordoned once the upgrade is not needed anymore")

			rtestutils.AssertResource(ctx, t, st, id, func(res *omni.ClusterMachineConfigStatus, a *assert.Assertions) {
				a.Empty(res.TypedSpec().Value.CordonedNode)
			})
		},
	)
}

// TestDeferredClusterUpgradeUncordonsNode verifies that the node a failed upgrade attempt cordoned is uncordoned when the upgrade is deferred
// for a high-priority config change, as the deferral releases the upgrade lock.
func TestDeferredClusterUpgradeUncordonsNode(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), time.Second*30)
	t.Cleanup(cancel)

	provider := &testutils.FakeKubernetesProvider{}

	testutils.WithRuntime(
		ctx, t, testutils.TestOptions{},
		func(_ context.Context, tc testutils.TestContext) {
			require.NoError(t, tc.Runtime.RegisterQController(
				machineconfig.NewStatusController(testutils.NewLifecycleManager(t, tc.State, provider), machineconfig.WithTryTimings(fastTryTimings)),
			))
		},
		func(ctx context.Context, tc testutils.TestContext) {
			st := tc.State

			clusterName := "cluster-defer-uncordon"

			machineServices := testutils.NewMachineServices(t, st)

			_, machines := createCluster(ctx, t, st, machineServices, clusterName, 1, 0)
			id := machines[0].Metadata().ID()

			rtestutils.AssertResource(ctx, t, st, id, func(res *omni.ClusterMachineConfigStatus, a *assert.Assertions) {
				a.NotEmpty(res.TypedSpec().Value.ClusterMachineConfigSha256)
			})

			nodeName := "node-" + id
			clientset := testutils.NewFakeKubernetesClientset(nodeName)
			provider.SetClientset(clientset)

			// the applied high-priority hash is never recorded, so the upgrade stays deferred
			machineServices.Get(id).OnApplyConfig = func(context.Context, *machine.ApplyConfigurationRequest, state.State, string) (*machine.ApplyConfigurationResponse, error) {
				//nolint:staticcheck // Talos 1.9-1.13 answer an AUTO apply with REBOOT and MinTalosVersion is 1.9.0. Drop when MinTalosVersion moves past 1.13.
				mode := machine.ApplyConfigurationRequest_REBOOT

				return &machine.ApplyConfigurationResponse{
					Messages: []*machine.ApplyConfiguration{{Mode: mode}},
				}, nil
			}

			machineServices.Get(id).SetRebootHandler(func() error { return errors.New("reboot refused") })

			triggerClusterUpgrade(ctx, t, st, clusterName, id, nodeName, "1.13.6")

			rtestutils.AssertResource(ctx, t, st, id, func(res *omni.ClusterMachineConfigStatus, a *assert.Assertions) {
				a.Contains(res.TypedSpec().Value.LastConfigError, "reboot refused")
				a.Equal(nodeName, res.TypedSpec().Value.CordonedNode)
			})

			node, err := clientset.CoreV1().Nodes().Get(ctx, nodeName, metav1.GetOptions{})
			require.NoError(t, err)
			assert.True(t, node.Spec.Unschedulable, "the node must stay cordoned while the upgrade is retried")

			addHighPriorityConfig(ctx, t, st, id)

			rtestutils.AssertResource(ctx, t, st, id, func(res *omni.ClusterMachine, a *assert.Assertions) {
				a.False(res.Metadata().Finalizers().Has(machineconfig.UpgradeFinalizer), "the upgrade lock must be released while the upgrade is deferred")
			})

			node, err = clientset.CoreV1().Nodes().Get(ctx, nodeName, metav1.GetOptions{})
			require.NoError(t, err)
			assert.False(t, node.Spec.Unschedulable, "the node must be uncordoned when the upgrade is deferred")

			rtestutils.AssertResource(ctx, t, st, id, func(res *omni.ClusterMachineConfigStatus, a *assert.Assertions) {
				a.Empty(res.TypedSpec().Value.CordonedNode)
			})
		},
	)
}

// TestDeferredClusterUpgradeWithoutKubernetesAPI verifies that an upgrade attempt which fails before it cordons the node does not need the
// Kubernetes API when the upgrade is deferred for a high-priority config change, e.g. the registry auth the failed image pull was missing.
func TestDeferredClusterUpgradeWithoutKubernetesAPI(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), time.Second*30)
	t.Cleanup(cancel)

	testutils.WithRuntime(
		ctx, t, testutils.TestOptions{},
		func(_ context.Context, tc testutils.TestContext) {
			require.NoError(t, tc.Runtime.RegisterQController(
				machineconfig.NewStatusController(
					testutils.NewLifecycleManager(t, tc.State, &testutils.FakeKubernetesProvider{}),
					machineconfig.WithTryTimings(fastTryTimings),
				),
			))
		},
		func(ctx context.Context, tc testutils.TestContext) {
			st := tc.State

			clusterName := "cluster-defer-no-k8s"

			machineServices := testutils.NewMachineServices(t, st)

			_, machines := createCluster(ctx, t, st, machineServices, clusterName, 1, 0)
			id := machines[0].Metadata().ID()

			rtestutils.AssertResource(ctx, t, st, id, func(res *omni.ClusterMachineConfigStatus, a *assert.Assertions) {
				a.NotEmpty(res.TypedSpec().Value.ClusterMachineConfigSha256)
			})

			// the applied high-priority hash is never recorded, so the upgrade stays deferred
			machineServices.Get(id).OnApplyConfig = func(context.Context, *machine.ApplyConfigurationRequest, state.State, string) (*machine.ApplyConfigurationResponse, error) {
				//nolint:staticcheck // Talos 1.9-1.13 answer an AUTO apply with REBOOT and MinTalosVersion is 1.9.0. Drop when MinTalosVersion moves past 1.13.
				mode := machine.ApplyConfigurationRequest_REBOOT

				return &machine.ApplyConfigurationResponse{
					Messages: []*machine.ApplyConfiguration{{Mode: mode}},
				}, nil
			}

			machineServices.Get(id).SetLifecycleUpgradeHandler(func(*machine.LifecycleServiceUpgradeRequest, grpc.ServerStreamingServer[machine.LifecycleServiceUpgradeResponse]) error {
				return errors.New("upgrade refused")
			})

			nodeName := "node-" + id

			triggerClusterUpgrade(ctx, t, st, clusterName, id, nodeName, "1.13.6")

			rtestutils.AssertResource(ctx, t, st, id, func(res *omni.ClusterMachineConfigStatus, a *assert.Assertions) {
				a.Contains(res.TypedSpec().Value.LastConfigError, "upgrade refused")
			})

			addHighPriorityConfig(ctx, t, st, id)

			rtestutils.AssertResource(ctx, t, st, id, func(res *omni.ClusterMachine, a *assert.Assertions) {
				a.False(res.Metadata().Finalizers().Has(machineconfig.UpgradeFinalizer), "the upgrade lock must be released while the upgrade is deferred")
			})
		},
	)
}

func assertPendingConfigDiff(ctx context.Context, t *testing.T, st state.State, id, diff string) {
	t.Helper()

	rtestutils.AssertResource(ctx, t, st, id, func(res *omni.MachinePendingUpdates, a *assert.Assertions) {
		buffer, err := res.TypedSpec().Value.GetUncompressedData()
		if !a.NoError(err) {
			return
		}

		defer buffer.Free()

		a.Contains(string(buffer.Data()), diff)
	})
}

// TestMaintenanceInstallGatedOnHighPriorityConfig verifies that a maintenance-mode machine with
// high-priority config documents is not installed/upgraded by the status controller until the
// maintenance config controller has applied the config it generated for the machine's current
// connection (matched by the siderolink public key).
func TestMaintenanceInstallGatedOnHighPriorityConfig(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	t.Cleanup(cancel)

	testutils.WithRuntime(
		ctx, t, testutils.TestOptions{},
		func(_ context.Context, tc testutils.TestContext) {
			require.NoError(t, tc.Runtime.RegisterQController(
				machineconfig.NewStatusController(testutils.NewLifecycleManager(t, tc.State, nil), machineconfig.WithTryTimings(fastTryTimings)),
			))
		},
		func(ctx context.Context, tc testutils.TestContext) {
			st := tc.State
			machineServices := testutils.NewMachineServices(t, st)

			clusterName := "maint-hp-gate"

			// Note: the rendered ClusterMachineConfig here does NOT carry high-priority documents. The gate
			// must still block the install until the maintenance config controller has applied its config for
			// the current connection — it does not rely on the rendered config (which lags its inputs), only
			// on the maintenance controller, which applies credentials/CA straight from their source resources.
			_, machines := createCluster(
				ctx, t, st, machineServices, clusterName, 1, 0,
				withMachineStatusModifier(func(res *omni.MachineStatus) error {
					res.TypedSpec().Value.Maintenance = true
					res.TypedSpec().Value.TalosVersion = maintenanceMachineVersion
					res.TypedSpec().Value.Hardware = &specs.MachineStatusSpec_HardwareStatus{} // no system disk -> install

					return nil
				}),
			)
			id := machines[0].Metadata().ID()

			// The machine's current siderolink public key.
			rmock.Mock[*siderolink.Link](ctx, t, st, options.WithID(id), options.Modify(func(res *siderolink.Link) error {
				res.TypedSpec().Value.Connected = true
				res.TypedSpec().Value.NodePublicKey = "pk-current"

				return nil
			}))

			rmock.Mock[*omni.MachineConfigGenOptions](ctx, t, st, options.WithID(id), options.Modify(func(res *omni.MachineConfigGenOptions) error {
				res.TypedSpec().Value.InstallImage.TalosVersion = maintenanceTargetVersion

				return nil
			}))

			rmock.Mock[*omni.MachineStatusSnapshot](ctx, t, st, options.WithID(id), options.Modify(func(res *omni.MachineStatusSnapshot) error {
				res.TypedSpec().Value.MachineStatus = &machine.MachineStatusEvent{Stage: machine.MachineStatusEvent_MAINTENANCE}
				res.TypedSpec().Value.BootId = "boot-maint-gate"

				return nil
			}))

			// Fresh machine: the maintenance config controller has not applied anything yet (no
			// MaintenanceConfigStatus), so the install is gated.
			require.Never(t, func() bool {
				return len(machineServices.Get(id).GetLifecycleInstallRequests()) > 0
			}, time.Second, 50*time.Millisecond)

			// The controller has applied config, but for a previous connection (the machine reconnected with a
			// new public key, so its maintenance config is gone). The install must stay gated.
			rmock.Mock[*omni.MaintenanceConfigStatus](ctx, t, st, options.WithID(id), options.Modify(func(res *omni.MaintenanceConfigStatus) error {
				res.TypedSpec().Value.LastAppliedConfigHash = "maintenance-hash"
				res.TypedSpec().Value.PublicKeyAtLastApply = "pk-stale"

				return nil
			}))

			require.Never(t, func() bool {
				return len(machineServices.Get(id).GetLifecycleInstallRequests()) > 0
			}, time.Second, 50*time.Millisecond)

			// The maintenance config controller applies its config for the current connection.
			rmock.Mock[*omni.MaintenanceConfigStatus](ctx, t, st, options.WithID(id), options.Modify(func(res *omni.MaintenanceConfigStatus) error {
				res.TypedSpec().Value.LastAppliedConfigHash = "maintenance-hash"
				res.TypedSpec().Value.PublicKeyAtLastApply = "pk-current"
				res.TypedSpec().Value.ConfigTry = &specs.ConfigTryStatus{Sha256: "maintenance-hash-next", Attempts: 1, BootId: "boot-maint-gate", StartedAt: timestamppb.Now()}

				return nil
			}))

			// A change to it is still being tried, so it can still be rolled back. The install must stay gated.
			require.Never(t, func() bool {
				return len(machineServices.Get(id).GetLifecycleInstallRequests()) > 0
			}, time.Second, 50*time.Millisecond)

			// The change was rolled back twice and the maintenance controller stopped. The last applied config is
			// still on the machine, so the install goes ahead with it.
			rmock.Mock[*omni.MaintenanceConfigStatus](ctx, t, st, options.WithID(id), options.Modify(func(res *omni.MaintenanceConfigStatus) error {
				res.TypedSpec().Value.ConfigTry = &specs.ConfigTryStatus{
					Sha256:    "maintenance-hash-next",
					Attempts:  2,
					BootId:    "boot-maint-gate",
					StartedAt: timestamppb.New(time.Now().Add(-time.Hour)),
				}
				res.TypedSpec().Value.LastConfigError = "the maintenance config was rolled back 2 times"

				return nil
			}))

			// The install now proceeds.
			require.EventuallyWithT(t, func(collect *assert.CollectT) {
				assert.NotEmpty(collect, machineServices.Get(id).GetLifecycleInstallRequests())
			}, time.Second*5, 50*time.Millisecond)
		},
	)
}

// stateReader adapts a bare state.State into a controller.Reader for calling
// BuildReconciliationContext directly, without a controller runtime in between.
// Uncached reads delegate to the same state, as there is no cache to bypass.
type stateReader struct {
	st state.State
}

func (r stateReader) Get(ctx context.Context, ptr resource.Pointer, opts ...state.GetOption) (resource.Resource, error) {
	return r.st.Get(ctx, ptr, opts...)
}

func (r stateReader) List(ctx context.Context, kind resource.Kind, opts ...state.ListOption) (resource.List, error) {
	return r.st.List(ctx, kind, opts...)
}

func (r stateReader) GetUncached(ctx context.Context, ptr resource.Pointer, opts ...state.GetOption) (resource.Resource, error) {
	return r.st.Get(ctx, ptr, opts...)
}

func (r stateReader) ListUncached(ctx context.Context, kind resource.Kind, opts ...state.ListOption) (resource.List, error) {
	return r.st.List(ctx, kind, opts...)
}

func (stateReader) ContextWithTeardown(ctx context.Context, _ resource.Pointer) (context.Context, error) {
	return ctx, nil
}

// TestMaintenanceApplyWaitsForTalosOnDisk checks that a config without an install image is not applied to a machine in maintenance with
// nothing installed, even when Omni still lists the system disk it had before a wipe: Talos would install its default installer from it.
func TestMaintenanceApplyWaitsForTalosOnDisk(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	t.Cleanup(cancel)

	testutils.WithRuntime(
		ctx, t, testutils.TestOptions{},
		func(_ context.Context, tc testutils.TestContext) {
			require.NoError(t, tc.Runtime.RegisterQController(
				machineconfig.NewStatusController(testutils.NewLifecycleManager(t, tc.State, nil), machineconfig.WithTryTimings(fastTryTimings)),
			))
		},
		func(ctx context.Context, tc testutils.TestContext) {
			st := tc.State
			machineServices := testutils.NewMachineServices(t, st)

			// The machine is in maintenance with nothing installed, but Omni still lists its old system disk. An invalid schematic keeps the
			// schematic out of the decision, so the config is applied. The cluster was created at 1.13, so its configs have an install section,
			// and the config has no install image from the start.
			_, machines := createCluster(
				ctx, t, st, machineServices, "apply-without-install-image", 1, 0,
				withClusterMockOption(options.WithTalosVersion(maintenanceMachineVersion)),
				withMachineStatusModifier(func(res *omni.MachineStatus) error {
					res.TypedSpec().Value.Maintenance = true
					res.TypedSpec().Value.TalosVersion = maintenanceMachineVersion
					res.TypedSpec().Value.Schematic.Invalid = true

					return nil
				}),
				withMachineStatusSnapshotModifier(func(res *omni.MachineStatusSnapshot) error {
					res.TypedSpec().Value.MachineStatus = &machine.MachineStatusEvent{Stage: machine.MachineStatusEvent_MAINTENANCE}
					res.TypedSpec().Value.BootId = "boot-wiped"

					return nil
				}),
				withGenOptionsModifier(func(res *omni.MachineConfigGenOptions) error {
					res.TypedSpec().Value.InstallImage.TalosVersion = maintenanceMachineVersion

					return nil
				}),
				withMachineConfigModifier(stripInstallImage),
			)

			id := machines[0].Metadata().ID()

			machineConfig, err := safe.StateGetByID[*omni.ClusterMachineConfig](ctx, st, id)
			require.NoError(t, err)

			// the reconcile of this config version completed without an apply
			rtestutils.AssertResource(ctx, t, st, id, func(res *omni.ClusterMachineConfigStatus, a *assert.Assertions) {
				a.Equal(machineConfig.Metadata().Version().String(), res.TypedSpec().Value.ClusterMachineConfigVersion)
				a.Empty(res.TypedSpec().Value.ClusterMachineConfigSha256)
			})

			require.Empty(t, machineServices.Get(id).GetApplyRequests())

			// Talos is on the disk now, and a change of the snapshot triggers the next reconcile
			require.NoError(t, machineServices.Get(id).State.Create(ctx, block.NewSystemDisk(block.NamespaceName, block.SystemDiskID)))

			// the preset of the mock resets the stage, so it is set again to keep the apply in maintenance
			rmock.Mock[*omni.MachineStatusSnapshot](ctx, t, st, options.WithID(id), options.Modify(func(res *omni.MachineStatusSnapshot) error {
				res.TypedSpec().Value.MachineStatus = &machine.MachineStatusEvent{Stage: machine.MachineStatusEvent_MAINTENANCE}
				res.TypedSpec().Value.BootId = "boot-installed"

				return nil
			}))

			rtestutils.AssertResource(ctx, t, st, id, func(res *omni.ClusterMachineConfigStatus, a *assert.Assertions) {
				a.NotEmpty(res.TypedSpec().Value.ClusterMachineConfigSha256)
			})

			require.NotEmpty(t, machineServices.Get(id).GetApplyRequests())
		},
	)
}

// stripInstallImage removes the install image from the config, as the config generation does for the machines installed over the
// LifecycleService.
func stripInstallImage(res *omni.ClusterMachineConfig) error {
	buffer, err := res.TypedSpec().Value.GetUncompressedData()
	if err != nil {
		return err
	}

	defer buffer.Free()

	cfg, err := configloader.NewFromBytes(buffer.Data())
	if err != nil {
		return err
	}

	cfg, err = cfg.PatchV1Alpha1(func(c *v1alpha1.Config) error {
		c.MachineConfig.MachineInstall.InstallImage = "" //nolint:staticcheck

		return nil
	})
	if err != nil {
		return err
	}

	data, err := cfg.Bytes()
	if err != nil {
		return err
	}

	return res.TypedSpec().Value.SetUncompressedData(data)
}

// TestBuildReconciliationContextHeldWithoutDisk pins the recorded-disk check directly, without
// the timing of a running controller in between. A config carrying no recorded install disk must
// skip the reconcile of a machine without Talos installed, no matter what the operation is. This
// way, no path (neither the install API nor the old-style config apply) can do anything before a
// config generated from a checked install disk resolution exists.
func TestBuildReconciliationContextHeldWithoutDisk(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	t.Cleanup(cancel)

	st := state.WrapCore(inmem.NewState())
	machineServices := testutils.NewMachineServices(t, st)

	_, machines := createCluster(
		ctx, t, st, machineServices, "guard-test", 1, 0,
		withMachineStatusModifier(func(res *omni.MachineStatus) error {
			// no system disk, as the check only ever stops machines before their first install
			res.TypedSpec().Value.Hardware = &specs.MachineStatusSpec_HardwareStatus{}

			return nil
		}),
		withInstallDiskStatusModifier(func(res *omni.MachineInstallDiskStatus) error {
			res.TypedSpec().Value.Disk = ""
			res.TypedSpec().Value.Message = "no disk matches the install disk selector"

			return nil
		}),
	)

	id := machines[0].Metadata().ID()

	machineConfig, err := safe.StateGetByID[*omni.ClusterMachineConfig](ctx, st, id)
	require.NoError(t, err)

	_, err = machineconfig.BuildReconciliationContext(ctx, stateReader{st: st}, machineConfig, omni.NewClusterMachineConfigStatus(id), fastTryTimings, time.Now())
	require.Error(t, err)
	require.True(t, xerrors.TagIs[qtransform.SkipReconcileTag](err), "a config with no recorded install disk must skip the reconcile for an uninstalled machine")
	require.ErrorContains(t, err, "carries no install disk")

	// The positive case: with the disk resolved and the config re-generated, the context is not
	// stopped on the install disk.
	rmock.Mock[*omni.MachineInstallDiskStatus](ctx, t, st, options.WithID(id))
	rmock.Mock[*omni.ClusterMachineConfig](ctx, t, st, options.WithID(id))

	machineConfig, err = safe.StateGetByID[*omni.ClusterMachineConfig](ctx, st, id)
	require.NoError(t, err)

	_, err = machineconfig.BuildReconciliationContext(ctx, stateReader{st: st}, machineConfig, omni.NewClusterMachineConfigStatus(id), fastTryTimings, time.Now())
	if err != nil {
		require.NotContains(t, err.Error(), "carries no install disk")
	}
}

func TestPendingUpgradeImageFactoryHost(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), time.Second*30)
	t.Cleanup(cancel)

	testutils.WithRuntime(
		ctx, t, testutils.TestOptions{},
		func(_ context.Context, tc testutils.TestContext) {
			require.NoError(t, tc.Runtime.RegisterQController(
				machineconfig.NewStatusController(
					testutils.NewLifecycleManager(t, tc.State, &testutils.FakeKubernetesProvider{}),
					machineconfig.WithTryTimings(fastTryTimings),
				),
			))
		},
		func(ctx context.Context, tc testutils.TestContext) {
			st := tc.State

			_, machines := createCluster(ctx, t, st, testutils.NewMachineServices(t, st), "cluster-pending-upgrade-host", 1, 0)
			id := machines[0].Metadata().ID()

			rtestutils.AssertResource(ctx, t, st, id, func(res *omni.ClusterMachineConfigStatus, a *assert.Assertions) {
				a.NotEmpty(res.TypedSpec().Value.ClusterMachineConfigSha256)
				a.NotEmpty(res.TypedSpec().Value.ImageFactoryHost)
			})

			configStatus, err := safe.StateGetByID[*omni.ClusterMachineConfigStatus](ctx, st, id)
			require.NoError(t, err)

			const (
				targetVersion = "1.13.6"
				targetHost    = "factory-new.talos.dev"
			)

			rmock.Mock[*omni.MachineConfigGenOptions](ctx, t, st, options.WithID(id), options.Modify(func(res *omni.MachineConfigGenOptions) error {
				res.TypedSpec().Value.InstallImage.TalosVersion = targetVersion
				res.TypedSpec().Value.InstallImage.ImageFactoryHost = targetHost

				return nil
			}))

			rtestutils.AssertResource(ctx, t, st, id, func(res *omni.MachinePendingUpdates, a *assert.Assertions) {
				upgrade := res.TypedSpec().Value.GetUpgrade()

				a.Equal(configStatus.TypedSpec().Value.TalosVersion, upgrade.GetFromVersion())
				a.Equal(targetVersion, upgrade.GetToVersion())
				a.Equal(configStatus.TypedSpec().Value.ImageFactoryHost, upgrade.GetFromImageFactoryHost())
				a.Equal(targetHost, upgrade.GetToImageFactoryHost())
			})
		},
	)
}
