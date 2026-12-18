// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package secrets_test

import (
	"context"
	stdx509 "crypto/x509"
	"fmt"
	"net"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/cosi-project/runtime/pkg/resource"
	"github.com/cosi-project/runtime/pkg/resource/rtestutils"
	"github.com/cosi-project/runtime/pkg/safe"
	"github.com/cosi-project/runtime/pkg/state"
	talosx509 "github.com/siderolabs/crypto/x509"
	"github.com/siderolabs/gen/xslices"
	"github.com/siderolabs/talos/pkg/machinery/api/common"
	"github.com/siderolabs/talos/pkg/machinery/api/machine"
	"github.com/siderolabs/talos/pkg/machinery/config"
	"github.com/siderolabs/talos/pkg/machinery/config/configloader"
	talosconstants "github.com/siderolabs/talos/pkg/machinery/constants"
	"github.com/siderolabs/talos/pkg/machinery/pemutils"
	etcdres "github.com/siderolabs/talos/pkg/machinery/resources/etcd"
	k8sres "github.com/siderolabs/talos/pkg/machinery/resources/k8s"
	"github.com/siderolabs/talos/pkg/machinery/resources/secrets"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/emptypb"

	"github.com/siderolabs/omni/client/api/omni/specs"
	"github.com/siderolabs/omni/client/pkg/omni/resources"
	"github.com/siderolabs/omni/client/pkg/omni/resources/omni"
	"github.com/siderolabs/omni/client/pkg/omni/resources/siderolink"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/helpers"
	omnictrl "github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/omni"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/omni/internal/configtry"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/omni/machineconfig"
	secretsctrl "github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/omni/secrets"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/testutils"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/testutils/rmock"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/testutils/rmock/options"
	omnicfg "github.com/siderolabs/omni/internal/pkg/config"
)

// fastTryTimings keeps the machine config rollouts of these tests short, as every config change goes through try mode.
var fastTryTimings = configtry.Timings{
	Timeout:         4 * time.Second,
	ConfirmAfter:    300 * time.Millisecond,
	ConfirmDeadline: 3 * time.Second,
	RollbackGrace:   500 * time.Millisecond,
	ConfirmRetry:    200 * time.Millisecond,
	MaxAttempts:     2,
}

// testTimeout bounds each subtest. It is generous on purpose, so that the tests survive CPU starvation on overloaded CI runners, especially when the race detector multiplies the cost.
const testTimeout = 30 * time.Second

//nolint:maintidx
func Test_TalosCARotation(t *testing.T) {
	t.Parallel()

	//nolint:dupl
	t.Run("no rotation", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithTimeout(t.Context(), testTimeout)
		t.Cleanup(cancel)

		testutils.WithRuntime(
			ctx, t, testutils.TestOptions{},
			func(ctx context.Context, testContext testutils.TestContext) {
				require.NoError(t, testContext.Runtime.RegisterQController(
					secretsctrl.NewSecretRotationStatusController(
						&fakeKubernetesClientFactory{},
					),
				))
				require.NoError(t, testContext.Runtime.RegisterQController(omnictrl.NewClusterMachineConfigController(nil, omnicfg.Registries{})))
				require.NoError(t, testContext.Runtime.RegisterQController(
					machineconfig.NewStatusController(testutils.NewLifecycleManager(t, testContext.State, nil), machineconfig.WithTryTimings(fastTryTimings)),
				))
			},
			func(ctx context.Context, testContext testutils.TestContext) {
				machineServices := testutils.NewMachineServices(t, testContext.State)

				cluster, machines := createCluster(ctx, t, testContext.State, machineServices, "rotate-talos-ca", 3, 2)
				ids := xslices.Map(machines, func(m *omni.ClusterMachine) string {
					return m.Metadata().ID()
				})

				clusterSecrets, err := safe.ReaderGetByID[*omni.ClusterSecrets](ctx, testContext.State, cluster.Metadata().ID())
				require.NoError(t, err)

				secretsBundle, err := omni.ToSecretsBundle(clusterSecrets.TypedSpec().Value.Data)
				require.NoError(t, err)

				rtestutils.AssertResource(ctx, t, testContext.State, cluster.Metadata().ID(), func(res *omni.ClusterSecretsRotationStatus, assertion *assert.Assertions) {
					assertion.Equal(specs.SecretRotationSpec_OK, res.TypedSpec().Value.Phase)
					assertion.Equal(specs.SecretRotationSpec_NONE, res.TypedSpec().Value.Component)
					assertion.Empty(res.TypedSpec().Value.Status)
					assertion.Empty(res.TypedSpec().Value.Step)
					assertion.Empty(res.TypedSpec().Value.Error)
				})

				rtestutils.AssertResources(ctx, t, testContext.State, ids, func(res *omni.ClusterMachineSecrets, assertion *assert.Assertions) {
					assertion.False(res.TypedSpec().Value.GetKubernetesDisabled())
					assertion.False(res.TypedSpec().Value.GetEtcdDisabled())
					assertion.Nil(res.TypedSpec().Value.GetRotation())
					assertion.Equal(string(clusterSecrets.TypedSpec().Value.Data), string(res.TypedSpec().Value.Data))
				})

				rtestutils.AssertResource(ctx, t, testContext.State, cluster.Metadata().ID(), func(res *omni.SecretRotation, assertion *assert.Assertions) {
					assertion.Equal(specs.SecretRotationSpec_OK, res.TypedSpec().Value.Phase)
					assertion.Equal(specs.SecretRotationSpec_NONE, res.TypedSpec().Value.Component)
					assertion.NotNil(res.TypedSpec().Value.GetCerts())
					assertion.NotNil(res.TypedSpec().Value.GetExtraCerts())
					assertion.Empty(res.TypedSpec().Value.GetBackupCertsOs())
					assertion.Equal(secretsBundle.Certs.OS.Crt, res.TypedSpec().Value.Certs.Os.Crt)
					assertion.Equal(secretsBundle.Certs.OS.Key, res.TypedSpec().Value.Certs.Os.Key)
					assertion.Nil(res.TypedSpec().Value.ExtraCerts.GetOs())
				})
			},
		)
	})

	t.Run("rotation", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithTimeout(t.Context(), testTimeout)
		t.Cleanup(cancel)

		testutils.WithRuntime(
			ctx, t, testutils.TestOptions{},
			func(ctx context.Context, testContext testutils.TestContext) {
				require.NoError(t, testContext.Runtime.RegisterQController(
					secretsctrl.NewSecretRotationStatusController(
						&fakeKubernetesClientFactory{},
					),
				))
				require.NoError(t, testContext.Runtime.RegisterQController(secretsctrl.NewSecretsController(nil, false)))
				require.NoError(t, testContext.Runtime.RegisterQController(omnictrl.NewClusterMachineConfigController(nil, omnicfg.Registries{})))
				require.NoError(t, testContext.Runtime.RegisterQController(
					machineconfig.NewStatusController(testutils.NewLifecycleManager(t, testContext.State, nil), machineconfig.WithTryTimings(fastTryTimings)),
				))
			},
			func(ctx context.Context, testContext testutils.TestContext) {
				machineServices := testutils.NewMachineServices(t, testContext.State)
				syncOSRoot(ctx, t, testContext.State, machineServices)

				cluster, _ := createCluster(ctx, t, testContext.State, machineServices, "rotate-talos-ca", 3, 2)

				rtestutils.AssertResource(ctx, t, testContext.State, cluster.Metadata().ID(), func(res *omni.ClusterSecretsRotationStatus, assertion *assert.Assertions) {
					assertion.Equal(specs.SecretRotationSpec_OK, res.TypedSpec().Value.Phase)
					assertion.Equal(specs.SecretRotationSpec_NONE, res.TypedSpec().Value.Component)
				})

				eventCh := make(chan safe.WrappedStateEvent[*omni.SecretRotation])

				var event safe.WrappedStateEvent[*omni.SecretRotation]

				require.NoError(t,
					safe.StateWatchKind(
						ctx,
						testContext.State,
						resource.NewMetadata(resources.DefaultNamespace, omni.SecretRotationType, "", resource.VersionUndefined),
						eventCh,
					))

				currentPhase := specs.SecretRotationSpec_OK
				nextPhase := func(phase specs.SecretRotationSpec_Phase) specs.SecretRotationSpec_Phase {
					switch phase {
					case specs.SecretRotationSpec_OK:
						return specs.SecretRotationSpec_PRE_ROTATE
					case specs.SecretRotationSpec_PRE_ROTATE:
						return specs.SecretRotationSpec_ROTATE
					case specs.SecretRotationSpec_ROTATE:
						return specs.SecretRotationSpec_POST_ROTATE
					case specs.SecretRotationSpec_POST_ROTATE:
						return specs.SecretRotationSpec_OK
					}

					t.Fatalf("unexpected phase: %s", phase.String())

					return specs.SecretRotationSpec_OK
				}

				// trigger rotation
				rmock.Mock[*omni.RotateTalosCA](ctx, t, testContext.State, options.WithID(cluster.Metadata().ID()))

				processesStages := 0
				expectedStages := 4

				for {
					select {
					case event = <-eventCh:
					case <-ctx.Done():
						t.Fatal("timeout")
					}

					require.NoError(t, event.Error(), "error received in secret rotation event")

					rotation, err := event.Resource()
					require.NoError(t, err)

					if rotation.TypedSpec().Value.Phase == currentPhase {
						processesStages++
						currentPhase = nextPhase(currentPhase)
					}

					if processesStages == expectedStages {
						break
					}
				}

				rtestutils.AssertResource(ctx, t, testContext.State, cluster.Metadata().ID(), func(res *omni.SecretRotation, assertion *assert.Assertions) {
					assertion.Equal(specs.SecretRotationSpec_OK, res.TypedSpec().Value.Phase)
					assertion.Equal(specs.SecretRotationSpec_NONE, res.TypedSpec().Value.Component)
					assertion.NotEmpty(res.TypedSpec().Value.GetBackupCertsOs())
					assertion.Equal(1, len(res.TypedSpec().Value.GetBackupCertsOs()))
				})
			},
		)
	})

	for _, tc := range []struct {
		name              string
		keyType           specs.RotateTalosCASpec_KeyType
		expectedAlgorithm stdx509.PublicKeyAlgorithm
	}{
		{name: "default", keyType: specs.RotateTalosCASpec_DEFAULT, expectedAlgorithm: stdx509.MLDSA},
		{name: "classic", keyType: specs.RotateTalosCASpec_CLASSIC, expectedAlgorithm: stdx509.ECDSA},
	} {
		t.Run("post-quantum preference "+tc.name, func(t *testing.T) {
			t.Parallel()

			ctx, cancel := context.WithTimeout(t.Context(), testTimeout)
			t.Cleanup(cancel)

			testutils.WithRuntime(
				ctx, t, testutils.TestOptions{},
				func(ctx context.Context, testContext testutils.TestContext) {
					require.NoError(t, testContext.Runtime.RegisterQController(
						secretsctrl.NewSecretRotationStatusController(
							&fakeKubernetesClientFactory{},
						),
					))
					require.NoError(t, testContext.Runtime.RegisterQController(omnictrl.NewClusterMachineConfigController(nil, omnicfg.Registries{})))
					require.NoError(t, testContext.Runtime.RegisterQController(
						machineconfig.NewStatusController(testutils.NewLifecycleManager(t, testContext.State, nil), machineconfig.WithTryTimings(fastTryTimings)),
					))
				},
				func(ctx context.Context, testContext testutils.TestContext) {
					machineServices := testutils.NewMachineServices(t, testContext.State)
					syncOSRoot(ctx, t, testContext.State, machineServices)

					cluster, _ := createCluster(ctx, t, testContext.State, machineServices, "rotate-talos-ca", 1, 0, options.Modify(func(res *omni.Cluster) error {
						res.TypedSpec().Value.TalosVersion = "1.15.0"
						res.TypedSpec().Value.SecretsOptions = &specs.SecretsOptions{TalosCaPostQuantum: true}

						return nil
					}))

					rmock.Mock[*omni.RotateTalosCA](ctx, t, testContext.State, options.WithID(cluster.Metadata().ID()), options.Modify(func(res *omni.RotateTalosCA) error {
						res.TypedSpec().Value.KeyType = tc.keyType

						return nil
					}))

					rtestutils.AssertResource(ctx, t, testContext.State, cluster.Metadata().ID(), func(res *omni.SecretRotation, assertion *assert.Assertions) {
						if !assertion.NotNil(res.TypedSpec().Value.GetExtraCerts().GetOs()) {
							return
						}

						ca := &talosx509.PEMEncodedCertificateAndKey{Crt: res.TypedSpec().Value.ExtraCerts.Os.Crt}

						crt, err := ca.GetCert()
						if !assertion.NoError(err) {
							return
						}

						assertion.Equal(tc.expectedAlgorithm, crt.PublicKeyAlgorithm)
					})
				},
			)
		})
	}

	t.Run("cluster locked", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithTimeout(t.Context(), testTimeout)
		t.Cleanup(cancel)

		testutils.WithRuntime(
			ctx, t, testutils.TestOptions{},
			func(ctx context.Context, testContext testutils.TestContext) {
				require.NoError(t, testContext.Runtime.RegisterQController(
					secretsctrl.NewSecretRotationStatusController(
						&fakeKubernetesClientFactory{},
					),
				))
				require.NoError(t, testContext.Runtime.RegisterQController(omnictrl.NewClusterMachineConfigController(nil, omnicfg.Registries{})))
				require.NoError(t, testContext.Runtime.RegisterQController(
					machineconfig.NewStatusController(testutils.NewLifecycleManager(t, testContext.State, nil), machineconfig.WithTryTimings(fastTryTimings)),
				))
			},
			func(ctx context.Context, testContext testutils.TestContext) {
				machineServices := testutils.NewMachineServices(t, testContext.State)
				syncOSRoot(ctx, t, testContext.State, machineServices)

				cluster, _ := createCluster(ctx, t, testContext.State, machineServices, "rotate-talos-ca", 3, 2)

				rtestutils.AssertResource(ctx, t, testContext.State, cluster.Metadata().ID(), func(res *omni.ClusterSecretsRotationStatus, assertion *assert.Assertions) {
					assertion.Equal(specs.SecretRotationSpec_OK, res.TypedSpec().Value.Phase)
					assertion.Equal(specs.SecretRotationSpec_NONE, res.TypedSpec().Value.Component)
				})

				rmock.Mock[*omni.ClusterStatus](
					ctx, t, testContext.State,
					options.WithID(cluster.Metadata().ID()),
					options.Modify(func(res *omni.ClusterStatus) error {
						res.Metadata().Annotations().Set(omni.ClusterLocked, "")

						return nil
					}),
				)

				// trigger rotation
				rmock.Mock[*omni.RotateTalosCA](ctx, t, testContext.State, options.WithID(cluster.Metadata().ID()))

				rtestutils.AssertResource(ctx, t, testContext.State, cluster.Metadata().ID(), func(res *omni.ClusterSecretsRotationStatus, assertions *assert.Assertions) {
					assertions.Contains(res.TypedSpec().Value.Status, secretsctrl.RotationPaused)
					assertions.Equal("waiting for the cluster to be unlocked", res.TypedSpec().Value.Step)
					assertions.Equal(specs.OperationPauseReason_OPERATION_PAUSE_REASON_CLUSTER_LOCKED, res.TypedSpec().Value.PauseReason)
				})

				rmock.Mock[*omni.ClusterStatus](
					ctx, t, testContext.State,
					options.WithID(cluster.Metadata().ID()),
					options.Modify(func(res *omni.ClusterStatus) error {
						res.Metadata().Annotations().Delete(omni.ClusterLocked)

						return nil
					}),
				)

				rtestutils.AssertResource(ctx, t, testContext.State, cluster.Metadata().ID(), func(res *omni.ClusterSecretsRotationStatus, assertions *assert.Assertions) {
					assertions.NotContains(res.TypedSpec().Value.Status, secretsctrl.RotationPaused)
					assertions.Equal(specs.OperationPauseReason_OPERATION_PAUSE_REASON_NONE, res.TypedSpec().Value.PauseReason)
					assertions.NotEqual("waiting for the cluster to be unlocked", res.TypedSpec().Value.Step)
				})
			},
		)
	})

	t.Run("cluster unhealthy", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithTimeout(t.Context(), testTimeout)
		t.Cleanup(cancel)

		testutils.WithRuntime(
			ctx, t, testutils.TestOptions{},
			func(ctx context.Context, testContext testutils.TestContext) {
				require.NoError(t, testContext.Runtime.RegisterQController(
					secretsctrl.NewSecretRotationStatusController(
						&fakeKubernetesClientFactory{},
					),
				))
				require.NoError(t, testContext.Runtime.RegisterQController(omnictrl.NewClusterMachineConfigController(nil, omnicfg.Registries{})))
				require.NoError(t, testContext.Runtime.RegisterQController(
					machineconfig.NewStatusController(testutils.NewLifecycleManager(t, testContext.State, nil), machineconfig.WithTryTimings(fastTryTimings)),
				))
			},
			func(ctx context.Context, testContext testutils.TestContext) {
				machineServices := testutils.NewMachineServices(t, testContext.State)
				syncOSRoot(ctx, t, testContext.State, machineServices)

				cluster, _ := createCluster(ctx, t, testContext.State, machineServices, "rotate-talos-ca", 3, 2)

				rtestutils.AssertResource(ctx, t, testContext.State, cluster.Metadata().ID(), func(res *omni.ClusterSecretsRotationStatus, assertion *assert.Assertions) {
					assertion.Equal(specs.SecretRotationSpec_OK, res.TypedSpec().Value.Phase)
					assertion.Equal(specs.SecretRotationSpec_NONE, res.TypedSpec().Value.Component)
				})

				rmock.Mock[*omni.ClusterStatus](
					ctx, t, testContext.State,
					options.WithID(cluster.Metadata().ID()),
					options.Modify(func(res *omni.ClusterStatus) error {
						res.TypedSpec().Value.Ready = false
						res.TypedSpec().Value.Phase = specs.ClusterStatusSpec_SCALING_UP

						return nil
					}),
				)

				// trigger rotation
				rmock.Mock[*omni.RotateTalosCA](ctx, t, testContext.State, options.WithID(cluster.Metadata().ID()))

				rtestutils.AssertResource(ctx, t, testContext.State, cluster.Metadata().ID(), func(res *omni.ClusterSecretsRotationStatus, assertions *assert.Assertions) {
					assertions.Equal(specs.SecretRotationSpec_PRE_ROTATE, res.TypedSpec().Value.Phase)
					assertions.Equal(specs.SecretRotationSpec_TALOS_CA, res.TypedSpec().Value.Component)
					assertions.Contains(res.TypedSpec().Value.Status, secretsctrl.RotationPaused)
					assertions.Equal("waiting for the cluster to become ready", res.TypedSpec().Value.Step)
					assertions.Equal(specs.OperationPauseReason_OPERATION_PAUSE_REASON_CLUSTER_NOT_READY, res.TypedSpec().Value.PauseReason)
				})

				rmock.Mock[*omni.ClusterStatus](
					ctx, t, testContext.State,
					options.WithID(cluster.Metadata().ID()),
					options.Modify(func(res *omni.ClusterStatus) error {
						res.TypedSpec().Value.Ready = true
						res.TypedSpec().Value.Phase = specs.ClusterStatusSpec_RUNNING

						return nil
					}),
				)

				rtestutils.AssertResource(ctx, t, testContext.State, cluster.Metadata().ID(), func(res *omni.ClusterSecretsRotationStatus, assertions *assert.Assertions) {
					assertions.NotContains(res.TypedSpec().Value.Status, secretsctrl.RotationPaused)
					assertions.Equal(specs.OperationPauseReason_OPERATION_PAUSE_REASON_NONE, res.TypedSpec().Value.PauseReason)
					assertions.NotEqual("waiting for the cluster to become ready", res.TypedSpec().Value.Step)
				})
			},
		)
	})

	t.Run("machine locked", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithTimeout(t.Context(), testTimeout)
		t.Cleanup(cancel)

		testutils.WithRuntime(
			ctx, t, testutils.TestOptions{},
			func(ctx context.Context, testContext testutils.TestContext) {
				require.NoError(t, testContext.Runtime.RegisterQController(
					secretsctrl.NewSecretRotationStatusController(
						&fakeKubernetesClientFactory{},
					),
				))
				require.NoError(t, testContext.Runtime.RegisterQController(omnictrl.NewClusterMachineConfigController(nil, omnicfg.Registries{})))
				require.NoError(t, testContext.Runtime.RegisterQController(
					machineconfig.NewStatusController(testutils.NewLifecycleManager(t, testContext.State, nil), machineconfig.WithTryTimings(fastTryTimings)),
				))
			},
			func(ctx context.Context, testContext testutils.TestContext) {
				machineServices := testutils.NewMachineServices(t, testContext.State)
				syncOSRoot(ctx, t, testContext.State, machineServices)

				cluster, machines := createCluster(ctx, t, testContext.State, machineServices, "rotate-talos-ca", 3, 2)
				workers := xslices.Filter(machines, func(m *omni.ClusterMachine) bool {
					_, isWorker := m.Metadata().Labels().Get(omni.LabelWorkerRole)

					return isWorker
				})

				machineID := workers[0].Metadata().ID()

				rtestutils.AssertResource(ctx, t, testContext.State, cluster.Metadata().ID(), func(res *omni.ClusterSecretsRotationStatus, assertion *assert.Assertions) {
					assertion.Equal(specs.SecretRotationSpec_OK, res.TypedSpec().Value.Phase)
					assertion.Equal(specs.SecretRotationSpec_NONE, res.TypedSpec().Value.Component)
				})

				rmock.Mock[*omni.ClusterMachineStatus](
					ctx, t, testContext.State,
					options.WithID(machineID),
					options.Modify(func(res *omni.ClusterMachineStatus) error {
						res.Metadata().Annotations().Set(omni.MachineLocked, "")

						return nil
					}),
				)

				// trigger rotation
				rmock.Mock[*omni.RotateTalosCA](ctx, t, testContext.State, options.WithID(cluster.Metadata().ID()))

				rtestutils.AssertResource(ctx, t, testContext.State, cluster.Metadata().ID(), func(res *omni.ClusterSecretsRotationStatus, assertions *assert.Assertions) {
					assertions.Equal(specs.SecretRotationSpec_PRE_ROTATE, res.TypedSpec().Value.Phase)
					assertions.Equal(specs.SecretRotationSpec_TALOS_CA, res.TypedSpec().Value.Component)
					assertions.Contains(res.TypedSpec().Value.Status, secretsctrl.RotationPaused)
					assertions.Contains(res.TypedSpec().Value.Step, "waiting for machines")
					assertions.Equal(specs.OperationPauseReason_OPERATION_PAUSE_REASON_MACHINES_LOCKED, res.TypedSpec().Value.PauseReason)
				})

				rmock.Mock[*omni.ClusterMachineStatus](
					ctx, t, testContext.State,
					options.WithID(machineID),
					options.Modify(func(res *omni.ClusterMachineStatus) error {
						res.Metadata().Annotations().Delete(omni.MachineLocked)

						return nil
					}),
				)

				rtestutils.AssertResource(ctx, t, testContext.State, cluster.Metadata().ID(), func(res *omni.ClusterSecretsRotationStatus, assertions *assert.Assertions) {
					assertions.NotContains(res.TypedSpec().Value.Status, secretsctrl.RotationPaused)
					assertions.Equal(specs.OperationPauseReason_OPERATION_PAUSE_REASON_NONE, res.TypedSpec().Value.PauseReason)
				})
			},
		)
	})

	t.Run("machine unhealthy", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithTimeout(t.Context(), testTimeout)
		t.Cleanup(cancel)

		testutils.WithRuntime(
			ctx, t, testutils.TestOptions{},
			func(ctx context.Context, testContext testutils.TestContext) {
				require.NoError(t, testContext.Runtime.RegisterQController(
					secretsctrl.NewSecretRotationStatusController(
						&fakeKubernetesClientFactory{},
					),
				))
				require.NoError(t, testContext.Runtime.RegisterQController(omnictrl.NewClusterMachineConfigController(nil, omnicfg.Registries{})))
				require.NoError(t, testContext.Runtime.RegisterQController(
					machineconfig.NewStatusController(testutils.NewLifecycleManager(t, testContext.State, nil), machineconfig.WithTryTimings(fastTryTimings)),
				))
			},
			func(ctx context.Context, testContext testutils.TestContext) {
				machineServices := testutils.NewMachineServices(t, testContext.State)
				syncOSRoot(ctx, t, testContext.State, machineServices)

				cluster, machines := createCluster(ctx, t, testContext.State, machineServices, "rotate-talos-ca", 3, 2)
				workers := xslices.Filter(machines, func(m *omni.ClusterMachine) bool {
					_, isWorker := m.Metadata().Labels().Get(omni.LabelWorkerRole)

					return isWorker
				})

				machineID := workers[0].Metadata().ID()

				rtestutils.AssertResource(ctx, t, testContext.State, cluster.Metadata().ID(), func(res *omni.ClusterSecretsRotationStatus, assertion *assert.Assertions) {
					assertion.Equal(specs.SecretRotationSpec_OK, res.TypedSpec().Value.Phase)
					assertion.Equal(specs.SecretRotationSpec_NONE, res.TypedSpec().Value.Component)
				})

				rmock.Mock[*omni.ClusterMachineStatus](
					ctx, t, testContext.State,
					options.WithID(machineID),
					options.Modify(func(res *omni.ClusterMachineStatus) error {
						res.TypedSpec().Value.Ready = false

						return nil
					}),
				)

				// trigger rotation
				rmock.Mock[*omni.RotateTalosCA](ctx, t, testContext.State, options.WithID(cluster.Metadata().ID()))

				rtestutils.AssertResource(ctx, t, testContext.State, cluster.Metadata().ID(), func(res *omni.ClusterSecretsRotationStatus, assertions *assert.Assertions) {
					assertions.Equal(specs.SecretRotationSpec_PRE_ROTATE, res.TypedSpec().Value.Phase)
					assertions.Equal(specs.SecretRotationSpec_TALOS_CA, res.TypedSpec().Value.Component)
					assertions.Contains(res.TypedSpec().Value.Status, secretsctrl.RotationPaused)
					assertions.Contains(res.TypedSpec().Value.Step, "waiting for machines")
					assertions.Equal(specs.OperationPauseReason_OPERATION_PAUSE_REASON_MACHINES_NOT_READY, res.TypedSpec().Value.PauseReason)
				})

				rmock.Mock[*omni.ClusterMachineStatus](
					ctx, t, testContext.State,
					options.WithID(machineID),
					options.Modify(func(res *omni.ClusterMachineStatus) error {
						res.TypedSpec().Value.Ready = true

						return nil
					}),
				)

				rtestutils.AssertResource(ctx, t, testContext.State, cluster.Metadata().ID(), func(res *omni.ClusterSecretsRotationStatus, assertions *assert.Assertions) {
					assertions.NotContains(res.TypedSpec().Value.Status, secretsctrl.RotationPaused)
					assertions.Equal(specs.OperationPauseReason_OPERATION_PAUSE_REASON_NONE, res.TypedSpec().Value.PauseReason)
				})
			},
		)
	})

	t.Run("rotation ongoing", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithTimeout(t.Context(), testTimeout)
		t.Cleanup(cancel)

		testutils.WithRuntime(
			ctx, t, testutils.TestOptions{},
			func(ctx context.Context, testContext testutils.TestContext) {
				require.NoError(t, testContext.Runtime.RegisterQController(
					secretsctrl.NewSecretRotationStatusController(
						&fakeKubernetesClientFactory{},
					),
				))
				require.NoError(t, testContext.Runtime.RegisterQController(omnictrl.NewClusterMachineConfigController(nil, omnicfg.Registries{})))
				require.NoError(t, testContext.Runtime.RegisterQController(
					machineconfig.NewStatusController(testutils.NewLifecycleManager(t, testContext.State, nil), machineconfig.WithTryTimings(fastTryTimings)),
				))
			},
			func(ctx context.Context, testContext testutils.TestContext) {
				machineServices := testutils.NewMachineServices(t, testContext.State)
				syncOSRoot(ctx, t, testContext.State, machineServices)

				cluster, machines := createCluster(ctx, t, testContext.State, machineServices, "rotate-talos-ca", 3, 2)
				machineID := machines[0].Metadata().ID()

				machineServices.Get(machineID).SetVersionHandler(
					func(ctx context.Context, _ *emptypb.Empty) (*machine.VersionResponse, error) {
						return nil, fmt.Errorf("failed to get version")
					},
				)

				rtestutils.AssertResource(ctx, t, testContext.State, cluster.Metadata().ID(), func(res *omni.ClusterSecretsRotationStatus, assertion *assert.Assertions) {
					assertion.Equal(specs.SecretRotationSpec_OK, res.TypedSpec().Value.Phase)
					assertion.Equal(specs.SecretRotationSpec_NONE, res.TypedSpec().Value.Component)
				})

				// trigger rotation
				rmock.Mock[*omni.RotateTalosCA](ctx, t, testContext.State, options.WithID(cluster.Metadata().ID()))

				rmock.Mock[*omni.ClusterSecrets](
					ctx, t, testContext.State,
					options.WithID(cluster.Metadata().ID()),
					options.Modify(func(res *omni.ClusterSecrets) error {
						return nil
					}),
				)

				rtestutils.AssertResource(ctx, t, testContext.State, cluster.Metadata().ID(), func(res *omni.ClusterSecretsRotationStatus, assertions *assert.Assertions) {
					assertions.Equal(specs.SecretRotationSpec_PRE_ROTATE, res.TypedSpec().Value.Phase)
					assertions.Equal(specs.SecretRotationSpec_TALOS_CA, res.TypedSpec().Value.Component)
					assertions.Contains(res.TypedSpec().Value.Step, "rotating secret for machines: [node-cp-0]")
				})

				machineServices.Get(machineID).SetVersionHandler(nil)

				rtestutils.AssertResource(ctx, t, testContext.State, cluster.Metadata().ID(), func(res *omni.ClusterSecretsRotationStatus, assertions *assert.Assertions) {
					assertions.Empty(res.TypedSpec().Value.Error)
				})
			},
		)
	})
}

//nolint:maintidx,gocognit,gocyclo,cyclop
func Test_KubernetesCARotation(t *testing.T) {
	t.Parallel()

	ensureCerts := kubernetesCertificate

	//nolint:dupl
	t.Run("no rotation", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithTimeout(t.Context(), testTimeout)
		t.Cleanup(cancel)

		testutils.WithRuntime(
			ctx, t, testutils.TestOptions{},
			func(ctx context.Context, testContext testutils.TestContext) {
				require.NoError(t, testContext.Runtime.RegisterQController(
					secretsctrl.NewSecretRotationStatusController(
						&fakeKubernetesClientFactory{},
					),
				))
				require.NoError(t, testContext.Runtime.RegisterQController(omnictrl.NewClusterMachineConfigController(nil, omnicfg.Registries{})))
				require.NoError(t, testContext.Runtime.RegisterQController(
					machineconfig.NewStatusController(testutils.NewLifecycleManager(t, testContext.State, nil), machineconfig.WithTryTimings(fastTryTimings)),
				))
			},
			func(ctx context.Context, testContext testutils.TestContext) {
				machineServices := testutils.NewMachineServices(t, testContext.State)

				cluster, machines := createCluster(ctx, t, testContext.State, machineServices, "rotate-k8s-ca", 3, 2)
				ids := xslices.Map(machines, func(m *omni.ClusterMachine) string {
					return m.Metadata().ID()
				})

				clusterSecrets, err := safe.ReaderGetByID[*omni.ClusterSecrets](ctx, testContext.State, cluster.Metadata().ID())
				require.NoError(t, err)

				secretsBundle, err := omni.ToSecretsBundle(clusterSecrets.TypedSpec().Value.Data)
				require.NoError(t, err)

				rtestutils.AssertResource(ctx, t, testContext.State, cluster.Metadata().ID(), func(res *omni.ClusterSecretsRotationStatus, assertion *assert.Assertions) {
					assertion.Equal(specs.SecretRotationSpec_OK, res.TypedSpec().Value.Phase)
					assertion.Equal(specs.SecretRotationSpec_NONE, res.TypedSpec().Value.Component)
					assertion.Empty(res.TypedSpec().Value.Status)
					assertion.Empty(res.TypedSpec().Value.Step)
					assertion.Empty(res.TypedSpec().Value.Error)
				})

				rtestutils.AssertResources(ctx, t, testContext.State, ids, func(res *omni.ClusterMachineSecrets, assertion *assert.Assertions) {
					assertion.Nil(res.TypedSpec().Value.GetRotation())
					assertion.Equal(string(clusterSecrets.TypedSpec().Value.Data), string(res.TypedSpec().Value.Data))
				})

				rtestutils.AssertResource(ctx, t, testContext.State, cluster.Metadata().ID(), func(res *omni.SecretRotation, assertion *assert.Assertions) {
					assertion.Equal(specs.SecretRotationSpec_OK, res.TypedSpec().Value.Phase)
					assertion.Equal(specs.SecretRotationSpec_NONE, res.TypedSpec().Value.Component)
					assertion.NotNil(res.TypedSpec().Value.GetCerts())
					assertion.NotNil(res.TypedSpec().Value.GetExtraCerts())
					assertion.Empty(res.TypedSpec().Value.GetBackupCertsK8S())
					assertion.Equal(secretsBundle.Certs.K8s.Crt, res.TypedSpec().Value.Certs.K8S.Crt)
					assertion.Equal(secretsBundle.Certs.K8s.Key, res.TypedSpec().Value.Certs.K8S.Key)
					assertion.Nil(res.TypedSpec().Value.ExtraCerts.GetK8S())
				})
			},
		)
	})

	t.Run("rotation", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithTimeout(t.Context(), testTimeout)
		t.Cleanup(cancel)

		testutils.WithRuntime(
			ctx, t, testutils.TestOptions{},
			func(ctx context.Context, testContext testutils.TestContext) {
				require.NoError(t, testContext.Runtime.RegisterQController(
					secretsctrl.NewSecretRotationStatusController(
						&fakeKubernetesClientFactory{},
					),
				))
				require.NoError(t, testContext.Runtime.RegisterQController(secretsctrl.NewSecretsController(nil, false)))
				require.NoError(t, testContext.Runtime.RegisterQController(omnictrl.NewClusterMachineConfigController(nil, omnicfg.Registries{})))
				require.NoError(t, testContext.Runtime.RegisterQController(
					machineconfig.NewStatusController(testutils.NewLifecycleManager(t, testContext.State, nil), machineconfig.WithTryTimings(fastTryTimings)),
				))
			},
			func(ctx context.Context, testContext testutils.TestContext) {
				machineServices := testutils.NewMachineServices(t, testContext.State)
				cluster, _ := createCluster(ctx, t, testContext.State, machineServices, "rotate-k8s-ca", 3, 2)

				machineServices.ForEach(func(m *testutils.MachineServiceMock) {
					m.SetReadHandler(func(request *machine.ReadRequest, g grpc.ServerStreamingServer[common.Data]) error {
						cert, err := ensureCerts(ctx, testContext.State, m.ID(), request.Path)
						if err != nil {
							return err
						}

						return g.Send(&common.Data{Bytes: cert})
					})
				})

				rtestutils.AssertResource(ctx, t, testContext.State, cluster.Metadata().ID(), func(res *omni.ClusterSecretsRotationStatus, assertion *assert.Assertions) {
					assertion.Equal(specs.SecretRotationSpec_OK, res.TypedSpec().Value.Phase)
					assertion.Equal(specs.SecretRotationSpec_NONE, res.TypedSpec().Value.Component)
				})

				eventCh := make(chan safe.WrappedStateEvent[*omni.SecretRotation])

				var event safe.WrappedStateEvent[*omni.SecretRotation]

				require.NoError(t,
					safe.StateWatchKind(
						ctx,
						testContext.State,
						resource.NewMetadata(resources.DefaultNamespace, omni.SecretRotationType, "", resource.VersionUndefined),
						eventCh,
					))

				currentPhase := specs.SecretRotationSpec_OK
				nextPhase := func(phase specs.SecretRotationSpec_Phase) specs.SecretRotationSpec_Phase {
					switch phase {
					case specs.SecretRotationSpec_OK:
						return specs.SecretRotationSpec_PRE_ROTATE
					case specs.SecretRotationSpec_PRE_ROTATE:
						return specs.SecretRotationSpec_ROTATE
					case specs.SecretRotationSpec_ROTATE:
						return specs.SecretRotationSpec_POST_ROTATE
					case specs.SecretRotationSpec_POST_ROTATE:
						return specs.SecretRotationSpec_OK
					}

					t.Fatalf("unexpected phase: %s", phase.String())

					return specs.SecretRotationSpec_OK
				}

				// trigger rotation
				rmock.Mock[*omni.RotateKubernetesCA](ctx, t, testContext.State, options.WithID(cluster.Metadata().ID()))

				processesStages := 0
				expectedStages := 4

				for {
					select {
					case event = <-eventCh:
					case <-ctx.Done():
						t.Fatal("timeout")
					}

					require.NoError(t, event.Error(), "error received in secret rotation event")

					rotation, err := event.Resource()
					require.NoError(t, err)

					if rotation.TypedSpec().Value.Phase == currentPhase {
						processesStages++
						currentPhase = nextPhase(currentPhase)
					}

					if processesStages == expectedStages {
						break
					}
				}

				rtestutils.AssertResource(ctx, t, testContext.State, cluster.Metadata().ID(), func(res *omni.SecretRotation, assertion *assert.Assertions) {
					assertion.Equal(specs.SecretRotationSpec_OK, res.TypedSpec().Value.Phase)
					assertion.Equal(specs.SecretRotationSpec_NONE, res.TypedSpec().Value.Component)
					assertion.NotEmpty(res.TypedSpec().Value.GetBackupCertsK8S())
					assertion.Equal(1, len(res.TypedSpec().Value.GetBackupCertsK8S()))
				})
			},
		)
	})

	t.Run("cluster locked", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithTimeout(t.Context(), testTimeout)
		t.Cleanup(cancel)

		testutils.WithRuntime(
			ctx, t, testutils.TestOptions{},
			func(ctx context.Context, testContext testutils.TestContext) {
				require.NoError(t, testContext.Runtime.RegisterQController(
					secretsctrl.NewSecretRotationStatusController(
						&fakeKubernetesClientFactory{},
					),
				))
				require.NoError(t, testContext.Runtime.RegisterQController(omnictrl.NewClusterMachineConfigController(nil, omnicfg.Registries{})))
				require.NoError(t, testContext.Runtime.RegisterQController(
					machineconfig.NewStatusController(testutils.NewLifecycleManager(t, testContext.State, nil), machineconfig.WithTryTimings(fastTryTimings)),
				))
			},
			func(ctx context.Context, testContext testutils.TestContext) {
				machineServices := testutils.NewMachineServices(t, testContext.State)
				cluster, _ := createCluster(ctx, t, testContext.State, machineServices, "rotate-talos-ca", 3, 2)

				machineServices.ForEach(func(m *testutils.MachineServiceMock) {
					m.SetReadHandler(func(request *machine.ReadRequest, g grpc.ServerStreamingServer[common.Data]) error {
						cert, err := ensureCerts(ctx, testContext.State, m.ID(), request.Path)
						if err != nil {
							return err
						}

						return g.Send(&common.Data{Bytes: cert})
					})
				})

				rtestutils.AssertResource(ctx, t, testContext.State, cluster.Metadata().ID(), func(res *omni.ClusterSecretsRotationStatus, assertion *assert.Assertions) {
					assertion.Equal(specs.SecretRotationSpec_OK, res.TypedSpec().Value.Phase)
					assertion.Equal(specs.SecretRotationSpec_NONE, res.TypedSpec().Value.Component)
				})

				rmock.Mock[*omni.ClusterStatus](
					ctx, t, testContext.State,
					options.WithID(cluster.Metadata().ID()),
					options.Modify(func(res *omni.ClusterStatus) error {
						res.Metadata().Annotations().Set(omni.ClusterLocked, "")

						return nil
					}),
				)

				// trigger rotation
				rmock.Mock[*omni.RotateKubernetesCA](ctx, t, testContext.State, options.WithID(cluster.Metadata().ID()))

				rtestutils.AssertResource(ctx, t, testContext.State, cluster.Metadata().ID(), func(res *omni.ClusterSecretsRotationStatus, assertions *assert.Assertions) {
					assertions.Contains(res.TypedSpec().Value.Status, secretsctrl.RotationPaused)
					assertions.Equal("waiting for the cluster to be unlocked", res.TypedSpec().Value.Step)
					assertions.Equal(specs.OperationPauseReason_OPERATION_PAUSE_REASON_CLUSTER_LOCKED, res.TypedSpec().Value.PauseReason)
				})

				rmock.Mock[*omni.ClusterStatus](
					ctx, t, testContext.State,
					options.WithID(cluster.Metadata().ID()),
					options.Modify(func(res *omni.ClusterStatus) error {
						res.Metadata().Annotations().Delete(omni.ClusterLocked)

						return nil
					}),
				)

				rtestutils.AssertResource(ctx, t, testContext.State, cluster.Metadata().ID(), func(res *omni.ClusterSecretsRotationStatus, assertions *assert.Assertions) {
					assertions.NotContains(res.TypedSpec().Value.Status, secretsctrl.RotationPaused)
					assertions.Equal(specs.OperationPauseReason_OPERATION_PAUSE_REASON_NONE, res.TypedSpec().Value.PauseReason)
					assertions.NotEqual("waiting for the cluster to be unlocked", res.TypedSpec().Value.Step)
				})
			},
		)
	})

	t.Run("cluster unhealthy", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithTimeout(t.Context(), testTimeout)
		t.Cleanup(cancel)

		testutils.WithRuntime(
			ctx, t, testutils.TestOptions{},
			func(ctx context.Context, testContext testutils.TestContext) {
				require.NoError(t, testContext.Runtime.RegisterQController(
					secretsctrl.NewSecretRotationStatusController(
						&fakeKubernetesClientFactory{},
					),
				))
				require.NoError(t, testContext.Runtime.RegisterQController(omnictrl.NewClusterMachineConfigController(nil, omnicfg.Registries{})))
				require.NoError(t, testContext.Runtime.RegisterQController(
					machineconfig.NewStatusController(testutils.NewLifecycleManager(t, testContext.State, nil), machineconfig.WithTryTimings(fastTryTimings)),
				))
			},
			func(ctx context.Context, testContext testutils.TestContext) {
				machineServices := testutils.NewMachineServices(t, testContext.State)
				cluster, _ := createCluster(ctx, t, testContext.State, machineServices, "rotate-talos-ca", 3, 2)

				machineServices.ForEach(func(m *testutils.MachineServiceMock) {
					m.SetReadHandler(func(request *machine.ReadRequest, g grpc.ServerStreamingServer[common.Data]) error {
						cert, err := ensureCerts(ctx, testContext.State, m.ID(), request.Path)
						if err != nil {
							return err
						}

						return g.Send(&common.Data{Bytes: cert})
					})
				})

				rtestutils.AssertResource(ctx, t, testContext.State, cluster.Metadata().ID(), func(res *omni.ClusterSecretsRotationStatus, assertion *assert.Assertions) {
					assertion.Equal(specs.SecretRotationSpec_OK, res.TypedSpec().Value.Phase)
					assertion.Equal(specs.SecretRotationSpec_NONE, res.TypedSpec().Value.Component)
				})

				rmock.Mock[*omni.ClusterStatus](
					ctx, t, testContext.State,
					options.WithID(cluster.Metadata().ID()),
					options.Modify(func(res *omni.ClusterStatus) error {
						res.TypedSpec().Value.Ready = false
						res.TypedSpec().Value.Phase = specs.ClusterStatusSpec_SCALING_UP

						return nil
					}),
				)

				// trigger rotation
				rmock.Mock[*omni.RotateKubernetesCA](ctx, t, testContext.State, options.WithID(cluster.Metadata().ID()))

				rtestutils.AssertResource(ctx, t, testContext.State, cluster.Metadata().ID(), func(res *omni.ClusterSecretsRotationStatus, assertions *assert.Assertions) {
					assertions.Equal(specs.SecretRotationSpec_PRE_ROTATE, res.TypedSpec().Value.Phase)
					assertions.Equal(specs.SecretRotationSpec_KUBERNETES_CA, res.TypedSpec().Value.Component)
					assertions.Contains(res.TypedSpec().Value.Status, secretsctrl.RotationPaused)
					assertions.Equal("waiting for the cluster to become ready", res.TypedSpec().Value.Step)
					assertions.Equal(specs.OperationPauseReason_OPERATION_PAUSE_REASON_CLUSTER_NOT_READY, res.TypedSpec().Value.PauseReason)
				})

				rmock.Mock[*omni.ClusterStatus](
					ctx, t, testContext.State,
					options.WithID(cluster.Metadata().ID()),
					options.Modify(func(res *omni.ClusterStatus) error {
						res.TypedSpec().Value.Ready = true
						res.TypedSpec().Value.Phase = specs.ClusterStatusSpec_RUNNING

						return nil
					}),
				)

				rtestutils.AssertResource(ctx, t, testContext.State, cluster.Metadata().ID(), func(res *omni.ClusterSecretsRotationStatus, assertions *assert.Assertions) {
					assertions.NotContains(res.TypedSpec().Value.Status, secretsctrl.RotationPaused)
					assertions.Equal(specs.OperationPauseReason_OPERATION_PAUSE_REASON_NONE, res.TypedSpec().Value.PauseReason)
					assertions.NotEqual("waiting for the cluster to become ready", res.TypedSpec().Value.Step)
				})
			},
		)
	})

	t.Run("machine locked", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithTimeout(t.Context(), testTimeout)
		t.Cleanup(cancel)

		testutils.WithRuntime(
			ctx, t, testutils.TestOptions{},
			func(ctx context.Context, testContext testutils.TestContext) {
				require.NoError(t, testContext.Runtime.RegisterQController(
					secretsctrl.NewSecretRotationStatusController(
						&fakeKubernetesClientFactory{},
					),
				))
				require.NoError(t, testContext.Runtime.RegisterQController(omnictrl.NewClusterMachineConfigController(nil, omnicfg.Registries{})))
				require.NoError(t, testContext.Runtime.RegisterQController(
					machineconfig.NewStatusController(testutils.NewLifecycleManager(t, testContext.State, nil), machineconfig.WithTryTimings(fastTryTimings)),
				))
			},
			func(ctx context.Context, testContext testutils.TestContext) {
				machineServices := testutils.NewMachineServices(t, testContext.State)
				cluster, machines := createCluster(ctx, t, testContext.State, machineServices, "rotate-talos-ca", 3, 2)
				workers := xslices.Filter(machines, func(m *omni.ClusterMachine) bool {
					_, isWorker := m.Metadata().Labels().Get(omni.LabelWorkerRole)

					return isWorker
				})

				machineID := workers[0].Metadata().ID()

				machineServices.ForEach(func(m *testutils.MachineServiceMock) {
					m.SetReadHandler(func(request *machine.ReadRequest, g grpc.ServerStreamingServer[common.Data]) error {
						cert, err := ensureCerts(ctx, testContext.State, m.ID(), request.Path)
						if err != nil {
							return err
						}

						return g.Send(&common.Data{Bytes: cert})
					})
				})

				rtestutils.AssertResource(ctx, t, testContext.State, cluster.Metadata().ID(), func(res *omni.ClusterSecretsRotationStatus, assertion *assert.Assertions) {
					assertion.Equal(specs.SecretRotationSpec_OK, res.TypedSpec().Value.Phase)
					assertion.Equal(specs.SecretRotationSpec_NONE, res.TypedSpec().Value.Component)
				})

				rmock.Mock[*omni.ClusterMachineStatus](
					ctx, t, testContext.State,
					options.WithID(machineID),
					options.Modify(func(res *omni.ClusterMachineStatus) error {
						res.Metadata().Annotations().Set(omni.MachineLocked, "")

						return nil
					}),
				)

				// trigger rotation
				rmock.Mock[*omni.RotateKubernetesCA](ctx, t, testContext.State, options.WithID(cluster.Metadata().ID()))

				rtestutils.AssertResource(ctx, t, testContext.State, cluster.Metadata().ID(), func(res *omni.ClusterSecretsRotationStatus, assertions *assert.Assertions) {
					assertions.Equal(specs.SecretRotationSpec_PRE_ROTATE, res.TypedSpec().Value.Phase)
					assertions.Equal(specs.SecretRotationSpec_KUBERNETES_CA, res.TypedSpec().Value.Component)
					assertions.Contains(res.TypedSpec().Value.Status, secretsctrl.RotationPaused)
					assertions.Contains(res.TypedSpec().Value.Step, "waiting for machines")
					assertions.Equal(specs.OperationPauseReason_OPERATION_PAUSE_REASON_MACHINES_LOCKED, res.TypedSpec().Value.PauseReason)
				})

				rmock.Mock[*omni.ClusterMachineStatus](
					ctx, t, testContext.State,
					options.WithID(machineID),
					options.Modify(func(res *omni.ClusterMachineStatus) error {
						res.Metadata().Annotations().Delete(omni.MachineLocked)

						return nil
					}),
				)

				rtestutils.AssertResource(ctx, t, testContext.State, cluster.Metadata().ID(), func(res *omni.ClusterSecretsRotationStatus, assertions *assert.Assertions) {
					assertions.NotContains(res.TypedSpec().Value.Status, secretsctrl.RotationPaused)
					assertions.Equal(specs.OperationPauseReason_OPERATION_PAUSE_REASON_NONE, res.TypedSpec().Value.PauseReason)
				})
			},
		)
	})

	t.Run("machine unhealthy", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithTimeout(t.Context(), testTimeout)
		t.Cleanup(cancel)

		testutils.WithRuntime(
			ctx, t, testutils.TestOptions{},
			func(ctx context.Context, testContext testutils.TestContext) {
				require.NoError(t, testContext.Runtime.RegisterQController(
					secretsctrl.NewSecretRotationStatusController(
						&fakeKubernetesClientFactory{},
					),
				))
				require.NoError(t, testContext.Runtime.RegisterQController(omnictrl.NewClusterMachineConfigController(nil, omnicfg.Registries{})))
				require.NoError(t, testContext.Runtime.RegisterQController(
					machineconfig.NewStatusController(testutils.NewLifecycleManager(t, testContext.State, nil), machineconfig.WithTryTimings(fastTryTimings)),
				))
			},
			func(ctx context.Context, testContext testutils.TestContext) {
				machineServices := testutils.NewMachineServices(t, testContext.State)
				cluster, machines := createCluster(ctx, t, testContext.State, machineServices, "rotate-talos-ca", 3, 2)
				workers := xslices.Filter(machines, func(m *omni.ClusterMachine) bool {
					_, isWorker := m.Metadata().Labels().Get(omni.LabelWorkerRole)

					return isWorker
				})

				machineID := workers[0].Metadata().ID()

				machineServices.ForEach(func(m *testutils.MachineServiceMock) {
					m.SetReadHandler(func(request *machine.ReadRequest, g grpc.ServerStreamingServer[common.Data]) error {
						cert, err := ensureCerts(ctx, testContext.State, m.ID(), request.Path)
						if err != nil {
							return err
						}

						return g.Send(&common.Data{Bytes: cert})
					})
				})

				rtestutils.AssertResource(ctx, t, testContext.State, cluster.Metadata().ID(), func(res *omni.ClusterSecretsRotationStatus, assertion *assert.Assertions) {
					assertion.Equal(specs.SecretRotationSpec_OK, res.TypedSpec().Value.Phase)
					assertion.Equal(specs.SecretRotationSpec_NONE, res.TypedSpec().Value.Component)
				})

				rmock.Mock[*omni.ClusterMachineStatus](
					ctx, t, testContext.State,
					options.WithID(machineID),
					options.Modify(func(res *omni.ClusterMachineStatus) error {
						res.TypedSpec().Value.Ready = false

						return nil
					}),
				)

				// trigger rotation
				rmock.Mock[*omni.RotateKubernetesCA](ctx, t, testContext.State, options.WithID(cluster.Metadata().ID()))

				rtestutils.AssertResource(ctx, t, testContext.State, cluster.Metadata().ID(), func(res *omni.ClusterSecretsRotationStatus, assertions *assert.Assertions) {
					assertions.Equal(specs.SecretRotationSpec_PRE_ROTATE, res.TypedSpec().Value.Phase)
					assertions.Equal(specs.SecretRotationSpec_KUBERNETES_CA, res.TypedSpec().Value.Component)
					assertions.Contains(res.TypedSpec().Value.Status, secretsctrl.RotationPaused)
					assertions.Contains(res.TypedSpec().Value.Step, "waiting for machines")
					assertions.Equal(specs.OperationPauseReason_OPERATION_PAUSE_REASON_MACHINES_NOT_READY, res.TypedSpec().Value.PauseReason)
				})

				rmock.Mock[*omni.ClusterMachineStatus](
					ctx, t, testContext.State,
					options.WithID(machineID),
					options.Modify(func(res *omni.ClusterMachineStatus) error {
						res.TypedSpec().Value.Ready = true

						return nil
					}),
				)

				rtestutils.AssertResource(ctx, t, testContext.State, cluster.Metadata().ID(), func(res *omni.ClusterSecretsRotationStatus, assertions *assert.Assertions) {
					assertions.NotContains(res.TypedSpec().Value.Status, secretsctrl.RotationPaused)
					assertions.Equal(specs.OperationPauseReason_OPERATION_PAUSE_REASON_NONE, res.TypedSpec().Value.PauseReason)
				})
			},
		)
	})

	t.Run("rotation ongoing", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithTimeout(t.Context(), testTimeout)
		t.Cleanup(cancel)

		testutils.WithRuntime(
			ctx, t, testutils.TestOptions{},
			func(ctx context.Context, testContext testutils.TestContext) {
				require.NoError(t, testContext.Runtime.RegisterQController(
					secretsctrl.NewSecretRotationStatusController(
						&fakeKubernetesClientFactory{},
					),
				))
				require.NoError(t, testContext.Runtime.RegisterQController(omnictrl.NewClusterMachineConfigController(nil, omnicfg.Registries{})))
				require.NoError(t, testContext.Runtime.RegisterQController(
					machineconfig.NewStatusController(testutils.NewLifecycleManager(t, testContext.State, nil), machineconfig.WithTryTimings(fastTryTimings)),
				))
				require.NoError(t, testContext.Runtime.RegisterQController(secretsctrl.NewSecretsController(nil, false)))
			},
			func(ctx context.Context, testContext testutils.TestContext) {
				machineServices := testutils.NewMachineServices(t, testContext.State)
				cluster, _ := createCluster(ctx, t, testContext.State, machineServices, "rotate-talos-ca", 3, 2)

				rtestutils.AssertResource(ctx, t, testContext.State, cluster.Metadata().ID(), func(res *omni.ClusterSecretsRotationStatus, assertion *assert.Assertions) {
					assertion.Equal(specs.SecretRotationSpec_OK, res.TypedSpec().Value.Phase)
					assertion.Equal(specs.SecretRotationSpec_NONE, res.TypedSpec().Value.Component)
				})

				// trigger rotation
				rmock.Mock[*omni.RotateKubernetesCA](ctx, t, testContext.State, options.WithID(cluster.Metadata().ID()))

				rmock.Mock[*omni.ClusterSecrets](
					ctx, t, testContext.State,
					options.WithID(cluster.Metadata().ID()),
					options.Modify(func(res *omni.ClusterSecrets) error {
						return nil
					}),
				)

				rtestutils.AssertResource(ctx, t, testContext.State, cluster.Metadata().ID(), func(res *omni.ClusterSecretsRotationStatus, assertions *assert.Assertions) {
					assertions.Equal(specs.SecretRotationSpec_PRE_ROTATE, res.TypedSpec().Value.Phase)
					assertions.Equal(specs.SecretRotationSpec_KUBERNETES_CA, res.TypedSpec().Value.Component)
					assertions.Contains(res.TypedSpec().Value.Step, "rotating secret for machines: [node-cp-0]")
				})

				machineServices.ForEach(func(m *testutils.MachineServiceMock) {
					m.SetReadHandler(func(request *machine.ReadRequest, g grpc.ServerStreamingServer[common.Data]) error {
						cert, err := ensureCerts(ctx, testContext.State, m.ID(), request.Path)
						if err != nil {
							return err
						}

						return g.Send(&common.Data{Bytes: cert})
					})
				})

				rtestutils.AssertResource(ctx, t, testContext.State, cluster.Metadata().ID(), func(res *omni.ClusterSecretsRotationStatus, assertions *assert.Assertions) {
					assertions.Empty(res.TypedSpec().Value.Error)
				})
			},
		)
	})
}

func Test_ConcurrentRotationRejection(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), testTimeout)
	t.Cleanup(cancel)

	testutils.WithRuntime(
		ctx, t, testutils.TestOptions{},
		func(ctx context.Context, testContext testutils.TestContext) {
			require.NoError(t, testContext.Runtime.RegisterQController(
				secretsctrl.NewSecretRotationStatusController(
					&fakeKubernetesClientFactory{},
				),
			))
			require.NoError(t, testContext.Runtime.RegisterQController(omnictrl.NewClusterMachineConfigController(nil, omnicfg.Registries{})))
			require.NoError(t, testContext.Runtime.RegisterQController(
				machineconfig.NewStatusController(testutils.NewLifecycleManager(t, testContext.State, nil), machineconfig.WithTryTimings(fastTryTimings)),
			))
		},
		func(ctx context.Context, testContext testutils.TestContext) {
			machineServices := testutils.NewMachineServices(t, testContext.State)
			syncOSRoot(ctx, t, testContext.State, machineServices)

			cluster, _ := createCluster(ctx, t, testContext.State, machineServices, "concurrent-rotation", 3, 2)

			rtestutils.AssertResource(ctx, t, testContext.State, cluster.Metadata().ID(), func(res *omni.ClusterSecretsRotationStatus, assertion *assert.Assertions) {
				assertion.Equal(specs.SecretRotationSpec_OK, res.TypedSpec().Value.Phase)
				assertion.Equal(specs.SecretRotationSpec_NONE, res.TypedSpec().Value.Component)
			})

			// Trigger Talos CA rotation first
			rmock.Mock[*omni.RotateTalosCA](ctx, t, testContext.State, options.WithID(cluster.Metadata().ID()))

			// Wait for Talos CA rotation to start (phase changes from OK)
			rtestutils.AssertResource(ctx, t, testContext.State, cluster.Metadata().ID(), func(res *omni.ClusterSecretsRotationStatus, assertion *assert.Assertions) {
				assertion.Equal(specs.SecretRotationSpec_TALOS_CA, res.TypedSpec().Value.Component)
				assertion.NotEqual(specs.SecretRotationSpec_OK, res.TypedSpec().Value.Phase)
			})

			// Trigger Kubernetes CA rotation while Talos CA rotation is in progress
			rmock.Mock[*omni.RotateKubernetesCA](ctx, t, testContext.State, options.WithID(cluster.Metadata().ID()))

			rtestutils.AssertResource(ctx, t, testContext.State, cluster.Metadata().ID(), func(res *omni.ClusterSecretsRotationStatus, assertion *assert.Assertions) {
				assertion.Equal(specs.SecretRotationSpec_TALOS_CA, res.TypedSpec().Value.Component)
			})
		},
	)
}

func Test_ComponentIsolationDuringRotation(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), testTimeout)
	t.Cleanup(cancel)

	testutils.WithRuntime(
		ctx, t, testutils.TestOptions{},
		func(ctx context.Context, testContext testutils.TestContext) {
			require.NoError(t, testContext.Runtime.RegisterQController(
				secretsctrl.NewSecretRotationStatusController(
					&fakeKubernetesClientFactory{},
				),
			))
			require.NoError(t, testContext.Runtime.RegisterQController(omnictrl.NewClusterMachineConfigController(nil, omnicfg.Registries{})))
			require.NoError(t, testContext.Runtime.RegisterQController(
				machineconfig.NewStatusController(testutils.NewLifecycleManager(t, testContext.State, nil), machineconfig.WithTryTimings(fastTryTimings)),
			))
		},
		func(ctx context.Context, testContext testutils.TestContext) {
			machineServices := testutils.NewMachineServices(t, testContext.State)
			cluster, _ := createCluster(ctx, t, testContext.State, machineServices, "component-isolation", 3, 2)

			rtestutils.AssertResource(ctx, t, testContext.State, cluster.Metadata().ID(), func(res *omni.ClusterSecretsRotationStatus, assertion *assert.Assertions) {
				assertion.Equal(specs.SecretRotationSpec_OK, res.TypedSpec().Value.Phase)
			})

			var initialTalosOsCrt, initialTalosOsKey []byte

			rtestutils.AssertResource(ctx, t, testContext.State, cluster.Metadata().ID(), func(res *omni.SecretRotation, assertion *assert.Assertions) {
				assertion.NotNil(res.TypedSpec().Value.GetCerts())
				assertion.NotNil(res.TypedSpec().Value.Certs.GetOs())
				initialTalosOsCrt = res.TypedSpec().Value.Certs.Os.Crt
				initialTalosOsKey = res.TypedSpec().Value.Certs.Os.Key
			})

			machineServices.ForEach(func(m *testutils.MachineServiceMock) {
				m.SetReadHandler(func(request *machine.ReadRequest, g grpc.ServerStreamingServer[common.Data]) error {
					// Return dummy cert data - the actual validation is mocked
					return g.Send(&common.Data{Bytes: []byte("mock-cert-data")})
				})
			})

			// Trigger Kubernetes CA rotation
			rmock.Mock[*omni.RotateKubernetesCA](ctx, t, testContext.State, options.WithID(cluster.Metadata().ID()))

			rtestutils.AssertResource(ctx, t, testContext.State, cluster.Metadata().ID(), func(res *omni.SecretRotation, assertion *assert.Assertions) {
				if res.TypedSpec().Value.Component != specs.SecretRotationSpec_KUBERNETES_CA {
					return
				}

				assertion.Equal(initialTalosOsCrt, res.TypedSpec().Value.Certs.Os.Crt, "Talos CA cert should be preserved during Kubernetes CA rotation")
				assertion.Equal(initialTalosOsKey, res.TypedSpec().Value.Certs.Os.Key, "Talos CA key should be preserved during Kubernetes CA rotation")

				if res.TypedSpec().Value.ExtraCerts != nil {
					assertion.Nil(res.TypedSpec().Value.ExtraCerts.GetOs(), "Talos CA extra certs should be nil during Kubernetes CA rotation")
				}
			})
		},
	)
}

func Test_BackupCertificateLimitConstant(t *testing.T) {
	t.Parallel()

	assert.Equal(t, 5, secretsctrl.BackedUpRotatedSecretsLimit,
		"BackedUpRotatedSecretsLimit should be 5 to store historical CA certificates for rollback purposes")

	assert.Greater(t, secretsctrl.BackedUpRotatedSecretsLimit, 0,
		"BackedUpRotatedSecretsLimit must be positive")
}

//nolint:unparam
func createCluster(
	ctx context.Context,
	t *testing.T,
	st state.State,
	machineServices *testutils.MachineServices,
	clusterName string,
	controlPlanes, workers int,
	opts ...options.MockOption,
) (*omni.Cluster, []*omni.ClusterMachine) {
	clusterOptions := append([]options.MockOption{
		options.WithID(clusterName),
	}, opts...)

	cluster := rmock.Mock[*omni.Cluster](
		ctx, t, st,
		clusterOptions...,
	)

	rmock.Mock[*omni.ClusterConfigVersion](ctx, t, st, options.SameID(cluster))
	rmock.Mock[*omni.ClusterSecrets](ctx, t, st, options.SameID(cluster))
	rmock.Mock[*omni.TalosConfig](ctx, t, st, options.SameID(cluster))
	rmock.Mock[*omni.ClusterStatus](ctx, t, st, options.SameID(cluster))
	rmock.Mock[*omni.LoadBalancerConfig](ctx, t, st, options.SameID(cluster), options.Modify(func(res *omni.LoadBalancerConfig) error {
		res.TypedSpec().Value.SiderolinkEndpoint = "https://[fdae:41e4:649b:9303::1]:10000"

		return nil
	}))

	cpMachineSet := rmock.Mock[*omni.MachineSet](
		ctx, t, st,
		options.WithID(omni.ControlPlanesResourceID(clusterName)),
		options.LabelCluster(cluster),
		options.EmptyLabel(omni.LabelControlPlaneRole),
	)
	rmock.Mock[*omni.MachineSetStatus](ctx, t, st, options.SameID(cpMachineSet))
	rmock.Mock[*omni.MachineSetConfigStatus](ctx, t, st, options.SameID(cpMachineSet))

	workersMachineSet := rmock.Mock[*omni.MachineSet](
		ctx, t, st,
		options.WithID(omni.WorkersResourceID(clusterName)),
		options.LabelCluster(cluster),
		options.EmptyLabel(omni.LabelWorkerRole),
	)
	rmock.Mock[*omni.MachineSetStatus](ctx, t, st, options.SameID(workersMachineSet))
	rmock.Mock[*omni.MachineSetConfigStatus](ctx, t, st, options.SameID(workersMachineSet))

	getIDs := func(machineType string, count int) []string {
		res := make([]string, 0, count)

		for i := range count {
			res = append(res, fmt.Sprintf("node-%s-%d", machineType, i))
		}

		return res
	}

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

	cpMachines := rmock.MockList[*omni.ClusterMachine](
		ctx, t, st,
		options.QueryIDs[*omni.MachineSetNode](resource.LabelEqual(omni.LabelMachineSet, cpMachineSet.Metadata().ID())),
		options.ItemOptions(
			options.LabelCluster(cluster),
			options.LabelMachineSet(cpMachineSet),
			options.Modify(
				func(res *omni.ClusterMachine) error {
					res.TypedSpec().Value.KubernetesVersion = cluster.TypedSpec().Value.KubernetesVersion

					return nil
				},
			),
		),
	)

	workerMachines := rmock.MockList[*omni.ClusterMachine](
		ctx, t, st,
		options.QueryIDs[*omni.MachineSetNode](resource.LabelEqual(omni.LabelMachineSet, workersMachineSet.Metadata().ID())),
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

	machines := slices.Concat(cpMachines, workerMachines)

	for _, machine := range machines {
		rmock.Mock[*siderolink.MachineJoinConfig](
			ctx, t, st, options.SameID(machine),
			options.Modify(func(res *siderolink.MachineJoinConfig) error {
				res.TypedSpec().Value.Config = &specs.JoinConfig{
					Config: `
apiVersion: v1alpha1
kind: SideroLinkConfig
apiUrl: grpc://omni.localhost:8090?jointoken=test-token
---
apiVersion: v1alpha1
kind: EventSinkConfig
endpoint: '[fdae:41e4:649b:9303::1]:8091'
---
apiVersion: v1alpha1
kind: KmsgLogConfig
name: omni-kmsg
url: tcp://[fdae:41e4:649b:9303::1]:8092`,
				}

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

		rmock.Mock[*omni.MachineStatus](
			ctx, t, st, options.SameID(machine),
			options.Modify(func(res *omni.MachineStatus) error {
				service := machineServices.Create(ctx, res.Metadata().ID())
				res.TypedSpec().Value.Maintenance = false
				res.TypedSpec().Value.ManagementAddress = service.SocketConnectionString

				return nil
			}),
		)

		rmock.Mock[*omni.Machine](ctx, t, st, options.SameID(machine))
		rmock.Mock[*omni.ClusterMachineStatus](ctx, t, st, options.SameID(machine),
			options.Modify(func(res *omni.ClusterMachineStatus) error {
				service := machineServices.Get(res.Metadata().ID())
				helpers.CopyLabels(machine, res, omni.LabelCluster, omni.LabelMachineSet, omni.LabelControlPlaneRole, omni.LabelWorkerRole)
				res.Metadata().Labels().Set(omni.LabelHostname, res.Metadata().ID())
				res.TypedSpec().Value.ManagementAddress = service.SocketConnectionString
				res.TypedSpec().Value.Ready = true

				return nil
			}))
		rmock.Mock[*omni.MachineStatusSnapshot](ctx, t, st, options.SameID(machine))
		rmock.Mock[*omni.ClusterMachineConfigPatches](ctx, t, st, options.SameID(machine))
		rmock.Mock[*omni.MachineStatusSnapshot](ctx, t, st, options.SameID(machine))
		rmock.Mock[*omni.MachineConfigGenOptions](ctx, t, st, options.SameID(machine))
		rmock.Mock[*omni.ClusterMachineTalosVersion](ctx, t, st, options.SameID(machine))
		rmock.Mock[*omni.MachineInstallDiskStatus](ctx, t, st, options.SameID(machine))
	}

	return cluster, machines
}

// syncOSRoot watches ClusterMachineSecrets and creates/updates OSRoot in mock machine states.
// This simulates the Talos RootOSController that populates OSRoot from machine config.
//
//nolint:gocognit
func syncOSRoot(ctx context.Context, t *testing.T, omniState state.State, machineServices *testutils.MachineServices) {
	eventCh := make(chan safe.WrappedStateEvent[*omni.ClusterMachineSecrets])

	require.NoError(t,
		safe.StateWatchKind(
			ctx,
			omniState,
			resource.NewMetadata(resources.DefaultNamespace, omni.ClusterMachineSecretsType, "", resource.VersionUndefined),
			eventCh,
		))

	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case event := <-eventCh:
				if event.Error() != nil {
					continue
				}

				if event.Type() == state.Destroyed || event.Type() == state.Bootstrapped {
					continue
				}

				res, err := event.Resource()
				if err != nil {
					continue
				}

				m := machineServices.Get(res.Metadata().ID())
				if m == nil {
					continue
				}

				secretsBundle, err := omni.ToSecretsBundle(res.TypedSpec().Value.GetData())
				if err != nil {
					continue
				}

				osRoot := secrets.NewOSRoot(secrets.OSRootID)
				osRoot.TypedSpec().IssuingCA = secretsBundle.Certs.OS
				osRoot.TypedSpec().AcceptedCAs = []*talosx509.PEMEncodedCertificate{
					{Crt: secretsBundle.Certs.OS.Crt},
				}

				if res.TypedSpec().Value.GetRotation().GetExtraCerts().GetOs() != nil {
					osRoot.TypedSpec().AcceptedCAs = append(osRoot.TypedSpec().AcceptedCAs,
						&talosx509.PEMEncodedCertificate{Crt: res.TypedSpec().Value.Rotation.ExtraCerts.Os.Crt})
				}

				if err = safe.StateModify(ctx, m.State, osRoot, func(r *secrets.OSRoot) error {
					r.TypedSpec().IssuingCA = osRoot.TypedSpec().IssuingCA
					r.TypedSpec().AcceptedCAs = osRoot.TypedSpec().AcceptedCAs

					return nil
				}); err != nil {
					t.Logf("failed to update OSRoot for machine %s: %v", res.Metadata().ID(), err)
				}
			}
		}
	}()
}

// A cluster without Kubernetes has no Kubernetes CA, so a Kubernetes CA rotation request (e.g. created before the cluster) is ignored.
func Test_KubernetesCARotationWithoutKubernetes(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), testTimeout)
	t.Cleanup(cancel)

	testutils.WithRuntime(
		ctx, t, testutils.TestOptions{},
		func(_ context.Context, testContext testutils.TestContext) {
			require.NoError(t, testContext.Runtime.RegisterQController(
				secretsctrl.NewSecretRotationStatusController(
					&fakeKubernetesClientFactory{},
				),
			))
		},
		func(ctx context.Context, testContext testutils.TestContext) {
			st := testContext.State
			machineServices := testutils.NewMachineServices(t, st)

			cluster, _ := createCluster(ctx, t, st, machineServices, "rotate-k8s-ca-no-kubernetes", 1, 1,
				options.Modify(func(res *omni.Cluster) error {
					res.TypedSpec().Value.KubernetesVersion = ""
					res.TypedSpec().Value.Features = &specs.ClusterSpec_Features{Kubernetes: specs.FeatureState_FEATURE_STATE_DISABLED}

					return nil
				}),
			)

			rtestutils.AssertResource(ctx, t, st, cluster.Metadata().ID(), func(res *omni.ClusterSecretsRotationStatus, assertion *assert.Assertions) {
				assertion.Equal(specs.SecretRotationSpec_OK, res.TypedSpec().Value.Phase)
			})

			// the machine secrets are copies of the cluster ones, so they have neither the Kubernetes nor the etcd PKI
			rtestutils.AssertResources(ctx, t, st, []resource.ID{"node-cp-0", "node-w-0"}, func(res *omni.ClusterMachineSecrets, assertion *assert.Assertions) {
				assertion.True(res.TypedSpec().Value.GetKubernetesDisabled())
				assertion.True(res.TypedSpec().Value.GetEtcdDisabled())
			})

			require.NoError(t, st.Create(ctx, omni.NewRotateKubernetesCA(cluster.Metadata().ID())))

			assert.Never(t, func() bool {
				rotationStatus, err := safe.ReaderGetByID[*omni.ClusterSecretsRotationStatus](ctx, st, cluster.Metadata().ID())

				return err != nil || rotationStatus.TypedSpec().Value.Phase != specs.SecretRotationSpec_OK
			}, 2*time.Second, 100*time.Millisecond)
		},
	)
}

// a cluster without Kubernetes runs no etcd: a request to rotate the etcd CA is ignored.
func Test_EtcdCARotationWithoutEtcd(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), testTimeout)
	t.Cleanup(cancel)

	testutils.WithRuntime(
		ctx, t, testutils.TestOptions{},
		func(_ context.Context, testContext testutils.TestContext) {
			require.NoError(t, testContext.Runtime.RegisterQController(
				secretsctrl.NewSecretRotationStatusController(
					&fakeKubernetesClientFactory{},
				),
			))
		},
		func(ctx context.Context, testContext testutils.TestContext) {
			st := testContext.State
			machineServices := testutils.NewMachineServices(t, st)

			cluster, _ := createCluster(ctx, t, st, machineServices, "rotate-etcd-ca-no-etcd", 1, 1,
				options.Modify(func(res *omni.Cluster) error {
					res.TypedSpec().Value.KubernetesVersion = ""
					res.TypedSpec().Value.Features = &specs.ClusterSpec_Features{Kubernetes: specs.FeatureState_FEATURE_STATE_DISABLED}

					return nil
				}),
			)

			rtestutils.AssertResource(ctx, t, st, cluster.Metadata().ID(), func(res *omni.ClusterSecretsRotationStatus, assertion *assert.Assertions) {
				assertion.Equal(specs.SecretRotationSpec_OK, res.TypedSpec().Value.Phase)
			})

			require.NoError(t, st.Create(ctx, omni.NewRotateEtcdCA(cluster.Metadata().ID())))

			assert.Never(t, func() bool {
				rotationStatus, err := safe.ReaderGetByID[*omni.ClusterSecretsRotationStatus](ctx, st, cluster.Metadata().ID())

				return err != nil || rotationStatus.TypedSpec().Value.Phase != specs.SecretRotationSpec_OK
			}, 2*time.Second, 100*time.Millisecond)
		},
	)
}

// A machine without Kubernetes has no Kubernetes certificates, so the Kubernetes CA rotation of its cluster leaves it as is.
func Test_KubernetesCARotationSkipsMachinesWithoutKubernetes(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), testTimeout)
	t.Cleanup(cancel)

	testutils.WithRuntime(
		ctx, t, testutils.TestOptions{},
		func(_ context.Context, testContext testutils.TestContext) {
			require.NoError(t, testContext.Runtime.RegisterQController(
				secretsctrl.NewSecretRotationStatusController(
					&fakeKubernetesClientFactory{},
				),
			))
			require.NoError(t, testContext.Runtime.RegisterQController(secretsctrl.NewSecretsController(nil, false)))
			require.NoError(t, testContext.Runtime.RegisterQController(omnictrl.NewClusterMachineConfigController(nil, omnicfg.Registries{})))
			require.NoError(t, testContext.Runtime.RegisterQController(
				machineconfig.NewStatusController(testutils.NewLifecycleManager(t, testContext.State, nil), machineconfig.WithTryTimings(fastTryTimings)),
			))
		},
		func(ctx context.Context, testContext testutils.TestContext) {
			st := testContext.State
			machineServices := testutils.NewMachineServices(t, st)

			const noKubernetesMachine = "node-w-0"

			cluster, _ := createCluster(ctx, t, st, machineServices, "rotate-k8s-ca-mixed", 1, 2)

			machineServices.ForEach(func(m *testutils.MachineServiceMock) {
				m.SetReadHandler(func(request *machine.ReadRequest, g grpc.ServerStreamingServer[common.Data]) error {
					// the machine without Kubernetes has no Kubernetes certificates to read
					if m.ID() == noKubernetesMachine {
						return fmt.Errorf("unexpected read of %q", request.Path)
					}

					cert, err := kubernetesCertificate(ctx, st, m.ID(), request.Path)
					if err != nil {
						return err
					}

					return g.Send(&common.Data{Bytes: cert})
				})
			})

			cmStatus, err := safe.ReaderGetByID[*omni.ClusterMachineStatus](ctx, st, noKubernetesMachine)
			require.NoError(t, err)

			_, err = safe.StateUpdateWithConflicts(ctx, st, cmStatus.Metadata(), func(res *omni.ClusterMachineStatus) error {
				res.Metadata().Labels().Set(omni.LabelNoKubernetes, "")

				return nil
			}, state.WithUpdateOwner(cmStatus.Metadata().Owner()))
			require.NoError(t, err)

			rtestutils.AssertResource(ctx, t, st, cluster.Metadata().ID(), func(res *omni.ClusterSecretsRotationStatus, assertion *assert.Assertions) {
				assertion.Equal(specs.SecretRotationSpec_OK, res.TypedSpec().Value.Phase)
			})

			var cmSecretsVersion resource.Version

			rtestutils.AssertResource(ctx, t, st, noKubernetesMachine, func(res *omni.ClusterMachineSecrets, _ *assert.Assertions) {
				cmSecretsVersion = res.Metadata().Version()
			})

			rmock.Mock[*omni.RotateKubernetesCA](ctx, t, st, options.WithID(cluster.Metadata().ID()))

			rtestutils.AssertResource(ctx, t, st, cluster.Metadata().ID(), func(res *omni.SecretRotation, assertion *assert.Assertions) {
				assertion.Equal(specs.SecretRotationSpec_OK, res.TypedSpec().Value.Phase)
				assertion.Len(res.TypedSpec().Value.GetBackupCertsK8S(), 1)
			})

			// the machines with Kubernetes went through the rotation
			rtestutils.AssertResources(ctx, t, st, []resource.ID{"node-cp-0", "node-w-1"}, func(res *omni.ClusterMachineSecrets, assertion *assert.Assertions) {
				assertion.Equal(specs.SecretRotationSpec_KUBERNETES_CA, res.TypedSpec().Value.GetRotation().GetComponent())
				assertion.Equal(specs.SecretRotationSpec_POST_ROTATE, res.TypedSpec().Value.GetRotation().GetPhase())
			})

			// the machine without Kubernetes is left as is
			cmSecrets, err := safe.ReaderGetByID[*omni.ClusterMachineSecrets](ctx, st, noKubernetesMachine)
			require.NoError(t, err)
			require.True(t, cmSecrets.Metadata().Version().Equal(cmSecretsVersion), "the secrets of the machine without Kubernetes must not be updated")
			require.Nil(t, cmSecrets.TypedSpec().Value.GetRotation())
		},
	)
}

// kubernetesCertificate returns a Kubernetes certificate signed by the Kubernetes CA of the machine secrets, as a machine would serve it.
func kubernetesCertificate(ctx context.Context, st state.State, machineID, path string) ([]byte, error) {
	secrets, err := safe.ReaderGetByID[*omni.ClusterMachineSecrets](ctx, st, machineID)
	if err != nil {
		return nil, fmt.Errorf("failed to get cluster machine secrets: %w", err)
	}

	secretsBundle, err := omni.ToSecretsBundle(secrets.TypedSpec().Value.Data)
	if err != nil {
		return nil, fmt.Errorf("failed to parse secrets bundle: %w", err)
	}

	k8sCA := secretsBundle.Certs.K8s

	ca, err := talosx509.NewCertificateAuthorityFromCertificateAndKey(k8sCA)
	if err != nil {
		return nil, fmt.Errorf("failed to create CA from certificate and key: %w", err)
	}

	var certBytes []byte

	switch path {
	case filepath.Join(talosconstants.KubeletPKIDir, "kubelet-client-current.pem"):
		// Generate client certificate for kubelet
		clientKeyPair, certErr := talosx509.NewKeyPair(
			ca,
			talosx509.CommonName("system:node:"+machineID),
			talosx509.Organization("system:nodes"),
			talosx509.NotBefore(time.Now().Add(-10*time.Second)),
			talosx509.NotAfter(time.Now().Add(24*time.Hour)),
			talosx509.KeyUsage(stdx509.KeyUsageDigitalSignature|stdx509.KeyUsageKeyEncipherment),
			talosx509.ExtKeyUsage([]stdx509.ExtKeyUsage{stdx509.ExtKeyUsageClientAuth}),
		)
		if certErr != nil {
			return nil, fmt.Errorf("failed to generate kubelet client certificate: %w", certErr)
		}

		certBytes = clientKeyPair.CrtPEM // talosx509.NewCertificateAndKeyFromKeyPair(clientKeyPair).Crt

	case filepath.Join(talosconstants.KubernetesAPIServerSecretsDir, "apiserver.crt"):
		// Generate server certificate for apiserver
		serverKeyPair, certErr := talosx509.NewKeyPair(
			ca,
			talosx509.CommonName("kube-apiserver"),
			talosx509.DNSNames([]string{"kubernetes", "kubernetes.default", "kubernetes.default.svc", "kubernetes.default.svc.cluster.local"}),
			talosx509.IPAddresses([]net.IP{net.ParseIP("127.0.0.1")}),
			talosx509.NotBefore(time.Now().Add(-10*time.Second)),
			talosx509.NotAfter(time.Now().Add(24*time.Hour)),
			talosx509.KeyUsage(stdx509.KeyUsageDigitalSignature|stdx509.KeyUsageKeyEncipherment),
			talosx509.ExtKeyUsage([]stdx509.ExtKeyUsage{stdx509.ExtKeyUsageServerAuth}),
		)
		if certErr != nil {
			return nil, fmt.Errorf("failed to generate apiserver certificate: %w", certErr)
		}

		certBytes = serverKeyPair.CrtPEM // talosx509.NewCertificateAndKeyFromKeyPair(serverKeyPair).Crt

	default:
		return nil, fmt.Errorf("unexpected path requested: %s", path)
	}

	return certBytes, nil
}

func Test_EtcdCARotation(t *testing.T) {
	t.Parallel()

	setup := func(ctx context.Context, t *testing.T, testContext testutils.TestContext, apiServerPods *sync.Map) {
		require.NoError(t, testContext.Runtime.RegisterQController(
			secretsctrl.NewSecretRotationStatusController(
				&fakeKubernetesClientFactory{apiServerPods: apiServerPods},
			),
		))
		require.NoError(t, testContext.Runtime.RegisterQController(secretsctrl.NewSecretsController(nil, false)))
		require.NoError(t, testContext.Runtime.RegisterQController(omnictrl.NewClusterMachineConfigController(nil, omnicfg.Registries{})))
		require.NoError(t, testContext.Runtime.RegisterQController(
			machineconfig.NewStatusController(testutils.NewLifecycleManager(t, testContext.State, nil), machineconfig.WithTryTimings(fastTryTimings)),
		))
	}

	talos115 := options.Modify(func(res *omni.Cluster) error {
		res.TypedSpec().Value.TalosVersion = "1.15.0"

		return nil
	})

	t.Run("rotation", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithTimeout(t.Context(), testTimeout)
		t.Cleanup(cancel)

		var apiServerPods sync.Map

		testutils.WithRuntime(
			ctx, t, testutils.TestOptions{},
			func(ctx context.Context, testContext testutils.TestContext) {
				setup(ctx, t, testContext, &apiServerPods)
			},
			func(ctx context.Context, testContext testutils.TestContext) {
				machineServices := testutils.NewMachineServices(t, testContext.State)
				pkiStates := syncEtcdPKI(ctx, t, testContext.State, machineServices, &apiServerPods)

				cluster, machines := createCluster(ctx, t, testContext.State, machineServices, "rotate-etcd-ca", 3, 2, talos115)

				clusterSecrets, err := safe.ReaderGetByID[*omni.ClusterSecrets](ctx, testContext.State, cluster.Metadata().ID())
				require.NoError(t, err)

				oldBundle, err := omni.ToSecretsBundle(clusterSecrets.TypedSpec().Value.Data)
				require.NoError(t, err)

				rmock.Mock[*omni.RotateEtcdCA](ctx, t, testContext.State, options.WithID(cluster.Metadata().ID()))

				var newCA *specs.ClusterSecretsSpec_Certs_CA

				rtestutils.AssertResource(ctx, t, testContext.State, cluster.Metadata().ID(), func(res *omni.SecretRotation, assertion *assert.Assertions) {
					assertion.Equal(specs.SecretRotationSpec_OK, res.TypedSpec().Value.Phase)
					assertion.Equal(specs.SecretRotationSpec_NONE, res.TypedSpec().Value.Component)

					if !assertion.Len(res.TypedSpec().Value.GetBackupCertsEtcd(), 1) {
						return
					}

					assertion.Equal(oldBundle.Certs.Etcd.Crt, res.TypedSpec().Value.GetBackupCertsEtcd()[0].GetCrt())
					assertion.NotEqual(oldBundle.Certs.Etcd.Crt, res.TypedSpec().Value.GetCerts().GetEtcd().GetCrt())

					newCA = res.TypedSpec().Value.GetCerts().GetEtcd()
				})

				rtestutils.AssertResource(ctx, t, testContext.State, cluster.Metadata().ID(), func(res *omni.ClusterSecrets, assertion *assert.Assertions) {
					bundle, bundleErr := omni.ToSecretsBundle(res.TypedSpec().Value.Data)
					assertion.NoError(bundleErr)

					assertion.Equal(newCA.GetCrt(), bundle.Certs.Etcd.Crt)
					assertion.NotEmpty(res.Metadata().Annotations().Get(omni.RotateEtcdCATimestamp))
				})

				oldCACert := []*talosx509.PEMEncodedCertificate{{Crt: oldBundle.Certs.Etcd.Crt}}
				newCACert := []*talosx509.PEMEncodedCertificate{{Crt: newCA.GetCrt()}}
				bothCAs := pemutils.Fingerprint(slices.Concat(oldCACert, newCACert))

				for _, issuingCA := range [][]*talosx509.PEMEncodedCertificate{oldCACert, newCACert} {
					_, seen := pkiStates.Load(etcdPKIState{cas: bothCAs, issuingCA: pemutils.Fingerprint(issuingCA)})
					assert.True(t, seen, "the control planes should accept both etcd CAs while each of them issues")
				}

				for _, machine := range machines {
					if _, controlPlane := machine.Metadata().Labels().Get(omni.LabelControlPlaneRole); !controlPlane {
						continue
					}

					rtestutils.AssertResource(ctx, t, testContext.State, machine.Metadata().ID(), func(res *omni.ClusterMachineConfig, assertion *assert.Assertions) {
						cfg, cfgErr := loadMachineConfig(res)
						if !assertion.NoError(cfgErr) {
							return
						}

						caConfig := cfg.EtcdCAConfig()

						assertion.Equal(newCA.GetCrt(), caConfig.IssuingCA().Crt)
						assertion.Len(caConfig.AcceptedCAs(), 1)
					})
				}
			},
		)
	})

	t.Run("etcd unhealthy", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithTimeout(t.Context(), testTimeout)
		t.Cleanup(cancel)

		var apiServerPods sync.Map

		testutils.WithRuntime(
			ctx, t, testutils.TestOptions{},
			func(ctx context.Context, testContext testutils.TestContext) {
				setup(ctx, t, testContext, &apiServerPods)
			},
			func(ctx context.Context, testContext testutils.TestContext) {
				machineServices := testutils.NewMachineServices(t, testContext.State)
				syncEtcdPKI(ctx, t, testContext.State, machineServices, &apiServerPods)

				cluster, _ := createCluster(ctx, t, testContext.State, machineServices, "rotate-etcd-ca", 3, 2, talos115)

				noLeader := machineServices.Get("node-cp-2")
				noLeader.SetEtcdStatusHandler(func(context.Context, *emptypb.Empty) (*machine.EtcdStatusResponse, error) {
					return &machine.EtcdStatusResponse{
						Messages: []*machine.EtcdStatus{{MemberStatus: &machine.EtcdMemberStatus{MemberId: 3}}},
					}, nil
				})

				rmock.Mock[*omni.RotateEtcdCA](ctx, t, testContext.State, options.WithID(cluster.Metadata().ID()))

				rtestutils.AssertResource(ctx, t, testContext.State, cluster.Metadata().ID(), func(res *omni.ClusterSecretsRotationStatus, assertion *assert.Assertions) {
					assertion.Equal(specs.SecretRotationSpec_ETCD_CA, res.TypedSpec().Value.Component)
					assertion.Contains(res.TypedSpec().Value.Status, secretsctrl.RotationPaused)
					assertion.Contains(res.TypedSpec().Value.Step, `waiting for the cluster to be healthy: machine "node-cp-2": etcd member has no leader`)
					assertion.Equal(specs.OperationPauseReason_OPERATION_PAUSE_REASON_CLUSTER_NOT_READY, res.TypedSpec().Value.PauseReason)
				})

				rtestutils.AssertResources(ctx, t, testContext.State, []resource.ID{"node-cp-0", "node-cp-1", "node-cp-2"},
					func(res *omni.ClusterMachineSecrets, assertion *assert.Assertions) {
						assertion.NotEqual(specs.SecretRotationSpec_PRE_ROTATE, res.TypedSpec().Value.GetRotation().GetPhase())
					})

				noLeader.SetEtcdStatusHandler(nil)

				rtestutils.AssertResource(ctx, t, testContext.State, cluster.Metadata().ID(), func(res *omni.SecretRotation, assertion *assert.Assertions) {
					assertion.Equal(specs.SecretRotationSpec_OK, res.TypedSpec().Value.Phase)
					assertion.Len(res.TypedSpec().Value.GetBackupCertsEtcd(), 1)
				})
			},
		)
	})
}

type etcdPKIState struct {
	cas       string
	issuingCA string
}

// syncEtcdPKI watches the generated machine configs and reports the etcd PKI of the control plane machines in their mock states,
// the way Talos does after it restarts etcd and kube-apiserver with the etcd CAs of the config.
//
// It returns the set of the etcd PKI states the machines were configured with.
//
//nolint:gocognit
func syncEtcdPKI(ctx context.Context, t *testing.T, omniState state.State, machineServices *testutils.MachineServices, apiServerPods *sync.Map) *sync.Map {
	var pkiStates sync.Map

	eventCh := make(chan safe.WrappedStateEvent[*omni.ClusterMachineConfig])

	require.NoError(t,
		safe.StateWatchKind(
			ctx,
			omniState,
			resource.NewMetadata(resources.DefaultNamespace, omni.ClusterMachineConfigType, "", resource.VersionUndefined),
			eventCh,
		))

	go func() {
		for {
			var event safe.WrappedStateEvent[*omni.ClusterMachineConfig]

			select {
			case <-ctx.Done():
				return
			case event = <-eventCh:
			}

			if event.Error() != nil || event.Type() == state.Destroyed || event.Type() == state.Bootstrapped {
				continue
			}

			res, err := event.Resource()
			if err != nil {
				continue
			}

			m := machineServices.Get(res.Metadata().ID())
			if m == nil {
				continue
			}

			cfg, err := loadMachineConfig(res)
			if err != nil {
				continue
			}

			caConfig := cfg.EtcdCAConfig()
			if caConfig == nil {
				continue
			}

			pkiState := etcdPKIState{
				cas:       pemutils.Fingerprint(caConfig.AcceptedCAs()),
				issuingCA: pemutils.Fingerprint([]*talosx509.PEMEncodedCertificate{{Crt: caConfig.IssuingCA().Crt}}),
			}

			if err = syncEtcdPKIResources(ctx, m, pkiState); err != nil {
				t.Logf("failed to sync the etcd PKI of machine %s: %v", res.Metadata().ID(), err)

				continue
			}

			pkiStates.Store(pkiState, struct{}{})
			apiServerPods.Store(m.ID(), pkiState.cas)
		}
	}()

	return &pkiStates
}

func syncEtcdPKIResources(ctx context.Context, m *testutils.MachineServiceMock, pkiState etcdPKIState) error {
	if err := safe.StateModify(ctx, m.State, etcdres.NewPKIStatus(etcdres.NamespaceName, etcdres.PKIID), func(r *etcdres.PKIStatus) error {
		r.TypedSpec().CAFingerprint = pkiState.cas
		r.TypedSpec().IssuingCAFingerprint = pkiState.issuingCA

		return nil
	}); err != nil {
		return err
	}

	if err := safe.StateModify(ctx, m.State, etcdres.NewServiceSpec(), func(r *etcdres.ServiceSpec) error {
		r.TypedSpec().CAFingerprint = pkiState.cas

		return nil
	}); err != nil {
		return err
	}

	if err := safe.StateModify(ctx, m.State, k8sres.NewSecretsStatus(k8sres.ControlPlaneNamespaceName, k8sres.StaticPodSecretsStaticPodID),
		func(r *k8sres.SecretsStatus) error {
			r.TypedSpec().EtcdCAFingerprint = pkiState.cas
			r.TypedSpec().EtcdIssuingCAFingerprint = pkiState.issuingCA

			return nil
		}); err != nil {
		return err
	}

	return safe.StateModify(ctx, m.State, k8sres.NewNodename(k8sres.NamespaceName, k8sres.NodenameID), func(r *k8sres.Nodename) error {
		r.TypedSpec().Nodename = m.ID()

		return nil
	})
}

func loadMachineConfig(res *omni.ClusterMachineConfig) (config.Provider, error) {
	buffer, err := res.TypedSpec().Value.GetUncompressedData()
	if err != nil {
		return nil, err
	}

	defer buffer.Free()

	return configloader.NewFromBytes(buffer.Data())
}
