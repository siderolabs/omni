// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package omni_test

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/blang/semver/v4"
	"github.com/cosi-project/runtime/pkg/resource/rtestutils"
	"github.com/cosi-project/runtime/pkg/safe"
	"github.com/cosi-project/runtime/pkg/state"
	talosx509 "github.com/siderolabs/crypto/x509"
	"github.com/siderolabs/gen/xslices"
	"github.com/siderolabs/talos/pkg/machinery/config"
	configconfig "github.com/siderolabs/talos/pkg/machinery/config/config"
	"github.com/siderolabs/talos/pkg/machinery/config/configloader"
	"github.com/siderolabs/talos/pkg/machinery/config/container"
	"github.com/siderolabs/talos/pkg/machinery/config/encoder"
	"github.com/siderolabs/talos/pkg/machinery/config/machine"
	talosconstants "github.com/siderolabs/talos/pkg/machinery/constants"
	"github.com/siderolabs/talos/pkg/machinery/version"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/siderolabs/omni/client/api/omni/specs"
	"github.com/siderolabs/omni/client/pkg/omni/resources/omni"
	"github.com/siderolabs/omni/client/pkg/omni/resources/siderolink"
	siderolinkpkg "github.com/siderolabs/omni/client/pkg/siderolink"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/helpers"
	omnictrl "github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/omni"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/omni/installdisk"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/testutils"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/testutils/rmock"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/testutils/rmock/options"
	conf "github.com/siderolabs/omni/internal/pkg/config"
)

var testSiderolinkCfg = conf.SiderolinkService{
	EventSinkPort: new(8091),
	LogServerPort: new(8092),
}

var testMachineAPIURL = "http://127.0.0.1:8090"

// registerClusterMachineConfigControllers registers the controller under test plus the siderolink
// join config chain. Talos 1.5+ carries the join config as a document of the generated machine
// config, so the real controllers have to produce it instead of a fixture.
func registerClusterMachineConfigControllers(t *testing.T) testutils.TestFunc {
	return func(_ context.Context, tc testutils.TestContext) {
		require.NoError(t, tc.Runtime.RegisterQController(omnictrl.NewClusterMachineConfigController(nil, conf.Registries{})))
		require.NoError(t, tc.Runtime.RegisterQController(omnictrl.NewMachineJoinConfigController()))
		require.NoError(t, tc.Runtime.RegisterQController(omnictrl.NewSiderolinkAPIConfigController(testMachineAPIURL, testSiderolinkCfg, "")))
		require.NoError(t, tc.Runtime.RegisterQController(newMockJoinTokenUsageController[*siderolink.Link]()))
	}
}

// createConfigTestCluster creates everything the ClusterMachineConfigController reads for a cluster
// of one control plane and the requested number of workers. The control plane comes first in the
// returned machines. The extra machine options are applied to every created ClusterMachine.
func createConfigTestCluster(ctx context.Context, t *testing.T, st state.State, clusterName string, workers int, talosVersion string, machineOptions ...options.MockOption) (
	*omni.Cluster, []*omni.ClusterMachine,
) {
	const controlPlanes = 1

	createJoinParams(ctx, st, t)

	cluster := rmock.Mock[*omni.Cluster](ctx, t, st, options.WithID(clusterName), options.WithTalosVersion(talosVersion))

	rmock.Mock[*omni.ClusterSecrets](ctx, t, st, options.SameID(cluster))
	rmock.Mock[*omni.ClusterConfigVersion](ctx, t, st, options.SameID(cluster))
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

	ids := make([]string, 0, controlPlanes+workers)

	for i := range controlPlanes + workers {
		ids = append(ids, fmt.Sprintf("%s-node-%d", clusterName, i))
	}

	rmock.MockList[*omni.MachineSetNode](
		ctx, t, st,
		options.IDs(ids[:controlPlanes]),
		options.ItemOptions(
			options.LabelCluster(cluster),
			options.LabelMachineSet(cpMachineSet),
			options.EmptyLabel(omni.LabelControlPlaneRole),
		),
	)

	if workers > 0 {
		rmock.MockList[*omni.MachineSetNode](
			ctx, t, st,
			options.IDs(ids[controlPlanes:]),
			options.ItemOptions(
				options.LabelCluster(cluster),
				options.LabelMachineSet(workersMachineSet),
				options.EmptyLabel(omni.LabelWorkerRole),
			),
		)
	}

	machines := rmock.MockList[*omni.ClusterMachine](
		ctx, t, st,
		options.IDs(ids),
		options.ItemOptions(
			append([]options.MockOption{
				options.Modify(func(res *omni.ClusterMachine) error {
					res.TypedSpec().Value.KubernetesVersion = cluster.TypedSpec().Value.KubernetesVersion

					return nil
				}),
			}, machineOptions...)...,
		),
	)

	for _, m := range machines {
		rmock.Mock[*omni.ClusterMachineSecrets](ctx, t, st, options.SameID(m))
		rmock.Mock[*omni.Machine](ctx, t, st, options.SameID(m))
		rmock.Mock[*omni.ClusterMachineConfigPatches](ctx, t, st, options.SameID(m))
		rmock.Mock[*omni.MachineInstallDiskStatus](ctx, t, st, options.SameID(m))

		rmock.Mock[*siderolink.Link](
			ctx, t, st, options.SameID(m),
			options.Modify(func(res *siderolink.Link) error {
				res.TypedSpec().Value.Connected = true

				return nil
			}),
		)

		mockGenOptions(ctx, t, st, m.Metadata().ID(), talosVersion)
	}

	return cluster, machines
}

// mockGenOptions points the machine at the given Talos version. That is all an upgrade amounts to
// for the config generation.
func mockGenOptions(ctx context.Context, t *testing.T, st state.State, machineID, talosVersion string) {
	rmock.Mock[*omni.MachineConfigGenOptions](
		ctx, t, st, options.WithID(machineID),
		options.Modify(func(res *omni.MachineConfigGenOptions) error {
			res.TypedSpec().Value.InstallImage.TalosVersion = talosVersion
			res.TypedSpec().Value.InstallImage.ImageFactoryHost = imageFactoryHost

			return nil
		}),
	)

	// the install image is only used for the config once it is computed for the cluster
	rmock.Mock[*omni.ClusterMachineTalosVersion](ctx, t, st, options.WithID(machineID))
}

func appendPatch(ctx context.Context, t *testing.T, st state.State, machineID, patch string) {
	_, err := safe.StateUpdateWithConflicts(
		ctx, st, omni.NewClusterMachineConfigPatches(machineID).Metadata(),
		func(config *omni.ClusterMachineConfigPatches) error {
			patches, err := config.TypedSpec().Value.GetUncompressedPatches()
			if err != nil {
				return err
			}

			return config.TypedSpec().Value.SetUncompressedPatches(append(patches, patch))
		},
	)
	require.NoError(t, err)
}

// awaitGeneratedConfig waits for the controller to generate the config of the machine and returns
// it. Assertions on the contents then run once instead of on every poll.
func awaitGeneratedConfig(ctx context.Context, t *testing.T, st state.State, machineID string) *omni.ClusterMachineConfig {
	rtestutils.AssertResource(ctx, t, st, machineID, func(res *omni.ClusterMachineConfig, assertions *assert.Assertions) {
		assertions.Empty(res.TypedSpec().Value.GenerationError)
	})

	res, err := safe.StateGetByID[*omni.ClusterMachineConfig](ctx, st, machineID)
	require.NoError(t, err)

	return res
}

// machineConfigOf loads the generated Talos config of the machine.
func machineConfigOf(t *testing.T, res *omni.ClusterMachineConfig) config.Provider {
	buffer, err := res.TypedSpec().Value.GetUncompressedData()
	require.NoError(t, err)

	defer buffer.Free()

	cfg, err := configloader.NewFromBytes(buffer.Data())
	require.NoError(t, err)

	return cfg
}

func TestClusterMachineConfigReconcile(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	t.Cleanup(cancel)

	testutils.WithRuntime(
		ctx, t, testutils.TestOptions{}, registerClusterMachineConfigControllers(t),
		func(ctx context.Context, tc testutils.TestContext) {
			const talosVersion = "1.10.0"

			_, machines := createConfigTestCluster(ctx, t, tc.State, "talos-default-2", 1, talosVersion)

			appendPatch(ctx, t, tc.State, machines[0].Metadata().ID(), `machine:
  network:
    hostname: patched-node`)

			for i, m := range machines {
				rtestutils.AssertResource(ctx, t, tc.State, m.Metadata().ID(), func(res *omni.ClusterMachineConfig, assertions *assert.Assertions) {
					cfg := machineConfigOf(t, res)

					expectedType := machine.TypeWorker
					if _, ok := m.Metadata().Labels().Get(omni.LabelControlPlaneRole); ok {
						expectedType = machine.TypeControlPlane
					}

					assertions.Equal(expectedType, cfg.Machine().Type())
					assertions.Equal(testInstallDisk, cfg.Machine().Install().Disk())
					assertions.Equal(testInstallDisk, res.TypedSpec().Value.InstallDisk)
					assertions.Equal(
						fmt.Sprintf("%s/%s-installer/%s:v%s", imageFactoryHost, talosconstants.PlatformMetal, defaultSchematic, talosVersion),
						cfg.Machine().Install().Image(),
					)

					if i == 0 {
						assertions.Equal("patched-node", cfg.NetworkHostnameConfig().Hostname())
					}
				})
			}

			newImage := fmt.Sprintf("%s:v1.0.2", conf.Default().Registries.GetTalos())

			appendPatch(ctx, t, tc.State, machines[0].Metadata().ID(), `machine:
  install:
    image: `+newImage)

			rtestutils.AssertResource(ctx, t, tc.State, machines[0].Metadata().ID(), func(res *omni.ClusterMachineConfig, assertions *assert.Assertions) {
				assertions.Equal(newImage, machineConfigOf(t, res).Machine().Install().Image())
			})

			for _, m := range machines {
				rmock.Destroy[*omni.ClusterMachine](ctx, t, tc.State, []string{m.Metadata().ID()})

				rtestutils.AssertNoResource[*omni.ClusterMachineConfig](ctx, t, tc.State, m.Metadata().ID())
			}
		},
	)
}

// TestClusterMachineConfigWaitsForClusterInstallImage checks that the config is never generated from an install image
// that was not computed for the cluster of the machine, e.g. the one kept from the cluster it was allocated to before.
// If the machine runs that image, such config is applied as is.
func TestClusterMachineConfigWaitsForClusterInstallImage(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	t.Cleanup(cancel)

	testutils.WithRuntime(
		ctx, t, testutils.TestOptions{}, registerClusterMachineConfigControllers(t),
		func(ctx context.Context, tc testutils.TestContext) {
			const (
				clusterName      = "cluster-install-image"
				talosVersion     = "1.10.0"
				staleSchematic   = "376567988ad370138ad8b2698212367b8edcb69b5fd68c80be1f2ec7d603b4ba"
				clusterSchematic = "c6ee5f479027e5ca84e5518c3a56d62e2283b6d30a5846e6295aa7113735df40"
			)

			st := tc.State

			cluster, _ := createConfigTestCluster(ctx, t, st, clusterName, 0, talosVersion)

			machineID := clusterName + "-node-added"

			workersMachineSet := omni.NewMachineSet(omni.WorkersResourceID(clusterName))

			rmock.Mock[*omni.MachineSetNode](ctx, t, st, options.WithID(machineID),
				options.LabelCluster(cluster),
				options.LabelMachineSet(workersMachineSet),
				options.EmptyLabel(omni.LabelWorkerRole),
			)

			rmock.Mock[*omni.ClusterMachine](ctx, t, st, options.WithID(machineID),
				options.LabelCluster(cluster),
				options.LabelMachineSet(workersMachineSet),
				options.EmptyLabel(omni.LabelWorkerRole),
				options.Modify(func(res *omni.ClusterMachine) error {
					res.TypedSpec().Value.KubernetesVersion = cluster.TypedSpec().Value.KubernetesVersion

					return nil
				}),
			)

			rmock.Mock[*omni.ClusterMachineSecrets](ctx, t, st, options.WithID(machineID))
			rmock.Mock[*omni.Machine](ctx, t, st, options.WithID(machineID))
			rmock.Mock[*omni.ClusterMachineConfigPatches](ctx, t, st, options.WithID(machineID))
			rmock.Mock[*omni.MachineInstallDiskStatus](ctx, t, st, options.WithID(machineID))
			rmock.Mock[*siderolink.Link](ctx, t, st, options.WithID(machineID),
				options.Modify(func(res *siderolink.Link) error {
					res.TypedSpec().Value.Connected = true

					return nil
				}),
			)

			setInstallImageSchematic := func(schematicID string) {
				rmock.Mock[*omni.MachineConfigGenOptions](ctx, t, st, options.WithID(machineID),
					options.Modify(func(res *omni.MachineConfigGenOptions) error {
						res.TypedSpec().Value.InstallImage.TalosVersion = talosVersion
						res.TypedSpec().Value.InstallImage.SchematicId = schematicID
						res.TypedSpec().Value.InstallImage.ImageFactoryHost = imageFactoryHost

						return nil
					}),
				)
			}

			assertNotGenerated := func(msg string) {
				assert.Never(t, func() bool {
					_, err := safe.StateGetByID[*omni.ClusterMachineConfig](ctx, st, machineID)

					return !state.IsNotFoundError(err)
				}, time.Second, 50*time.Millisecond, msg)
			}

			// everything else the config is generated from is in place, so only the install image holds it back
			rtestutils.AssertResource(ctx, t, st, machineID, func(*siderolink.MachineJoinConfig, *assert.Assertions) {})

			// the install image kept from the cluster the machine was allocated to before
			setInstallImageSchematic(staleSchematic)

			assertNotGenerated("config generated before the install image was computed for the cluster")

			// the schematic is computed for the cluster, the install image did not pick it up yet
			rmock.Mock[*omni.ClusterMachineTalosVersion](ctx, t, st, options.WithID(machineID),
				options.Modify(func(res *omni.ClusterMachineTalosVersion) error {
					res.TypedSpec().Value.SchematicId = clusterSchematic

					return nil
				}),
			)

			assertNotGenerated("config generated from the install image not in sync with the one computed for the cluster")

			setInstallImageSchematic(clusterSchematic)

			rtestutils.AssertResource(ctx, t, st, machineID, func(res *omni.ClusterMachineConfig, assertions *assert.Assertions) {
				assertions.Equal(
					fmt.Sprintf("%s/%s-installer/%s:v%s", imageFactoryHost, talosconstants.PlatformMetal, clusterSchematic, talosVersion),
					machineConfigOf(t, res).Machine().Install().Image(),
				)
			})
		},
	)
}

func TestClusterMachineConfigGeneratePreserveFeatures(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	t.Cleanup(cancel)

	testutils.WithRuntime(
		ctx, t, testutils.TestOptions{}, registerClusterMachineConfigControllers(t),
		func(ctx context.Context, tc testutils.TestContext) {
			// The annotations are set when the machines are created. If they were set with a
			// later update, they would sporadically be missed: the controller does not
			// re-generate the config when the cluster machine itself is updated, because in
			// production, it is never updated in place after it is created.
			_, machines := createConfigTestCluster(
				ctx, t, tc.State, "talos-default-old", 1, "1.2.0",
				options.Modify(func(res *omni.ClusterMachine) error {
					res.Metadata().Annotations().Set(omni.PreserveApidCheckExtKeyUsage, "")
					res.Metadata().Annotations().Set(omni.PreserveDiskQuotaSupport, "")

					return nil
				}),
			)

			rtestutils.AssertResource(ctx, t, tc.State, machines[0].Metadata().ID(), func(res *omni.ClusterMachineConfig, assertions *assert.Assertions) {
				assertions.True(machineConfigOf(t, res).Machine().Features().DiskQuotaSupportEnabled())
			})
		},
	)
}

func TestClusterMachineConfigAutoscalerProviderID(t *testing.T) {
	t.Parallel()

	for _, talosVersion := range []string{"1.15.0", "1.2.0"} {
		t.Run(talosVersion, func(t *testing.T) {
			t.Parallel()

			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			t.Cleanup(cancel)

			testutils.WithRuntime(
				ctx, t, testutils.TestOptions{}, registerClusterMachineConfigControllers(t),
				func(ctx context.Context, tc testutils.TestContext) {
					_, machines := createConfigTestCluster(ctx, t, tc.State, "autoscaled", 1, talosVersion)

					controlPlane, worker := machines[0].Metadata().ID(), machines[1].Metadata().ID()

					kubeletArgs := func(res *omni.ClusterMachineConfig) map[string][]string {
						return machineConfigOf(t, res).K8sKubeletConfig().ExtraArgs()
					}

					rtestutils.AssertResource(ctx, t, tc.State, worker, func(res *omni.ClusterMachineConfig, assertions *assert.Assertions) {
						assertions.NotContains(kubeletArgs(res), "provider-id")
					})

					// the machine set node controller sets the machine request label when it creates the nodes of the autoscaled machine sets
					_, err := safe.StateUpdateWithConflicts(ctx, tc.State, omni.NewMachineSetNode(worker, omni.NewMachineSet("")).Metadata(),
						func(res *omni.MachineSetNode) error {
							res.Metadata().Labels().Set(omni.LabelMachineRequest, "autoscaled-workers-abcdef")

							return nil
						},
					)
					require.NoError(t, err)

					// a user patch can't override the provider ID, the other kubelet arguments are kept
					userPatch := `machine:
  kubelet:
    extraArgs:
      provider-id: user://custom
      v: "4"
`
					if talosVersion == "1.15.0" {
						userPatch = `apiVersion: v1alpha1
kind: KubeletConfig
extraArgs:
  provider-id: user://custom
  v: "4"
`
					}

					appendPatch(ctx, t, tc.State, worker, userPatch)

					// the label is there before the first config is generated in production, here a config input is bumped to generate it again
					for _, id := range []string{worker, controlPlane} {
						_, err = safe.StateUpdateWithConflicts(ctx, tc.State, omni.NewClusterMachineConfigPatches(id).Metadata(),
							func(res *omni.ClusterMachineConfigPatches) error {
								res.Metadata().Annotations().Set("test", "regenerate")

								return nil
							},
						)
						require.NoError(t, err)
					}

					rtestutils.AssertResource(ctx, t, tc.State, worker, func(res *omni.ClusterMachineConfig, assertions *assert.Assertions) {
						assertions.Equal([]string{"omni://autoscaled-workers-abcdef"}, kubeletArgs(res)["provider-id"])
						assertions.Equal([]string{"4"}, kubeletArgs(res)["v"])
					})

					rtestutils.AssertResource(ctx, t, tc.State, controlPlane, func(res *omni.ClusterMachineConfig, assertions *assert.Assertions) {
						assertions.NotContains(kubeletArgs(res), "provider-id")
					})
				},
			)
		})
	}
}

func TestClusterMachineConfigKubernetesDisabled(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	t.Cleanup(cancel)

	testutils.WithRuntime(
		ctx, t, testutils.TestOptions{}, registerClusterMachineConfigControllers(t),
		func(ctx context.Context, tc testutils.TestContext) {
			_, machines := createConfigTestCluster(
				ctx, t, tc.State, "no-kubernetes", 1, "1.15.0",
				options.Modify(func(res *omni.ClusterMachine) error {
					// the worker keeps running Kubernetes, the control plane doesn't
					if strings.HasSuffix(res.Metadata().ID(), "-0") {
						res.Metadata().Labels().Set(omni.LabelNoKubernetes, "")
					}

					return nil
				}),
			)

			for i, machine := range machines {
				expectKubernetes := i != 0

				rtestutils.AssertResource(ctx, t, tc.State, machine.Metadata().ID(), func(res *omni.ClusterMachineConfig, assertions *assert.Assertions) {
					cfg := machineConfigOf(t, res)

					hasKubernetes := slices.ContainsFunc(cfg.Documents(), func(doc configconfig.Document) bool {
						return strings.HasPrefix(doc.Kind(), "Kube")
					})

					assertions.Equal(expectKubernetes, hasKubernetes)
				})
			}

			// a Kubernetes CA rotation adds the new CA as accepted only on the machines with Kubernetes
			extraCA, err := talosx509.NewSelfSignedCertificateAuthority()
			require.NoError(t, err)

			for _, machine := range machines {
				_, err = safe.StateUpdateWithConflicts(ctx, tc.State, omni.NewClusterMachineSecrets(machine.Metadata().ID()).Metadata(),
					func(res *omni.ClusterMachineSecrets) error {
						res.TypedSpec().Value.Rotation = &specs.ClusterMachineSecretsSpec_Rotation{
							Component: specs.SecretRotationSpec_KUBERNETES_CA,
							Phase:     specs.SecretRotationSpec_PRE_ROTATE,
							ExtraCerts: &specs.ClusterSecretsSpec_Certs{
								K8S: &specs.ClusterSecretsSpec_Certs_CA{Crt: extraCA.CrtPEM, Key: extraCA.KeyPEM},
							},
						}

						return nil
					})
				require.NoError(t, err)
			}

			for i, machine := range machines {
				expectKubernetes := i != 0

				rtestutils.AssertResource(ctx, t, tc.State, machine.Metadata().ID(), func(res *omni.ClusterMachineConfig, assertions *assert.Assertions) {
					assertions.Empty(res.TypedSpec().Value.GenerationError)

					cfg := machineConfigOf(t, res)

					hasKubernetes := slices.ContainsFunc(cfg.Documents(), func(doc configconfig.Document) bool {
						return strings.HasPrefix(doc.Kind(), "Kube")
					})

					assertions.Equal(expectKubernetes, hasKubernetes)

					v1alpha1Config := cfg.RawV1Alpha1()
					if !assertions.NotNil(v1alpha1Config) {
						return
					}

					// the config is generated for the rotation: it accepts the OS CA
					assertions.NotEmpty(v1alpha1Config.MachineConfig.MachineAcceptedCAs)

					if !expectKubernetes && v1alpha1Config.ClusterConfig != nil {
						// Talos rejects the legacy cluster section on a machine without Kubernetes
						assertions.Empty(v1alpha1Config.ClusterConfig.ClusterAcceptedCAs) //nolint:staticcheck // legacy config
					}
				})
			}
		},
	)
}

func TestClusterMachineConfigGenerationError(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	t.Cleanup(cancel)

	testutils.WithRuntime(
		ctx, t, testutils.TestOptions{}, registerClusterMachineConfigControllers(t),
		func(ctx context.Context, tc testutils.TestContext) {
			_, machines := createConfigTestCluster(ctx, t, tc.State, "test-generation-error", 0, TalosVersion)

			appendPatch(ctx, t, tc.State, machines[0].Metadata().ID(), `machine:
  network:
    interfaces:
      - interface: eth42
        bridge: invalidValueType`)

			rtestutils.AssertResource(ctx, t, tc.State, machines[0].Metadata().ID(), func(res *omni.ClusterMachineConfig, assertions *assert.Assertions) {
				assertions.Contains(res.TypedSpec().Value.GenerationError, "yaml: construct errors")
			})
		},
	)
}

func TestClusterMachineConfigGenerateWithoutComments(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	t.Cleanup(cancel)

	testutils.WithRuntime(
		ctx, t, testutils.TestOptions{}, registerClusterMachineConfigControllers(t),
		func(ctx context.Context, tc testutils.TestContext) {
			st := tc.State

			cluster, machines := createConfigTestCluster(ctx, t, st, "talos-default", 1, "1.10.0")
			machineID := machines[0].Metadata().ID()

			rtestutils.AssertResource(ctx, t, st, machineID, func(res *omni.ClusterMachineConfig, assertions *assert.Assertions) {
				assertions.True(res.TypedSpec().Value.WithoutComments)
			})

			cmc, err := safe.StateUpdateWithConflicts(
				ctx, st, omni.NewClusterMachineConfig(machineID).Metadata(),
				func(res *omni.ClusterMachineConfig) error {
					res.TypedSpec().Value.WithoutComments = false

					return nil
				},
				state.WithUpdateOwner(omnictrl.ClusterMachineConfigControllerName),
			)
			require.NoError(t, err)

			_, err = safe.StateUpdateWithConflicts(ctx, st, cluster.Metadata(), func(res *omni.Cluster) error {
				res.Metadata().Labels().Set("test-label", "test-value")

				return nil
			})
			require.NoError(t, err)

			inputVersionOld, _ := cmc.Metadata().Annotations().Get(helpers.InputResourceVersionAnnotation)
			oldConf := machineConfigOf(t, cmc)

			// re-generating over a config whose comments were stripped must not change the config itself
			rtestutils.AssertResource(ctx, t, st, machineID, func(res *omni.ClusterMachineConfig, assertions *assert.Assertions) {
				assertions.NotEqual(res.Metadata().Version(), cmc.Metadata().Version())

				inputVersionNew, _ := res.Metadata().Annotations().Get(helpers.InputResourceVersionAnnotation)
				assertions.NotEqual(inputVersionOld, inputVersionNew)

				assertions.Equal(oldConf, machineConfigOf(t, res))
				assertions.False(res.TypedSpec().Value.WithoutComments)
			})

			cmcNew, err := safe.ReaderGetByID[*omni.ClusterMachineConfig](ctx, st, machineID)
			require.NoError(t, err)

			inputVersionOld, _ = cmcNew.Metadata().Annotations().Get(helpers.InputResourceVersionAnnotation)
			oldConf = machineConfigOf(t, cmcNew)

			newImage := fmt.Sprintf("%s:v1.10.1", conf.Default().Registries.GetTalos())

			appendPatch(ctx, t, st, machineID, `machine:
  install:
    image: `+newImage)

			rtestutils.AssertResource(ctx, t, st, machineID, func(res *omni.ClusterMachineConfig, assertions *assert.Assertions) {
				inputVersionNew, _ := res.Metadata().Annotations().Get(helpers.InputResourceVersionAnnotation)
				assertions.NotEqual(inputVersionOld, inputVersionNew)

				assertions.NotEqual(oldConf, machineConfigOf(t, res))
				assertions.True(res.TypedSpec().Value.WithoutComments)
			})
		},
	)
}

// TestClusterMachineConfigGrubUseUKICmdline covers the flag that gates kernel args updates on
// GRUB-booted machines. It comes from .machine.install, which Talos 1.14+ no longer generates.
func TestClusterMachineConfigGrubUseUKICmdline(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		talosVersion string
		expected     bool
	}{
		{talosVersion: "1.11.1", expected: false}, // predates grubUseUKICmdline
		{talosVersion: "1.13.1", expected: true},  // carries grubUseUKICmdline in .machine.install
		{talosVersion: "1.14.1", expected: true},  // no .machine.install, the LifecycleService install always uses the UKI cmdline
	} {
		t.Run(test.talosVersion, func(t *testing.T) {
			t.Parallel()

			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			t.Cleanup(cancel)

			testutils.WithRuntime(
				ctx, t, testutils.TestOptions{}, registerClusterMachineConfigControllers(t),
				func(ctx context.Context, tc testutils.TestContext) {
					_, machines := createConfigTestCluster(ctx, t, tc.State, "grub-uki-cmdline-"+test.talosVersion, 0, test.talosVersion)

					clusterMachineConfig := awaitGeneratedConfig(ctx, t, tc.State, machines[0].Metadata().ID())

					assert.Equal(t, test.expected, clusterMachineConfig.TypedSpec().Value.GrubUseUkiCmdline)
				},
			)
		})
	}
}

func TestClusterMachineConfigEncodingStability(t *testing.T) {
	t.Parallel()

	maxTalosVersion, err := semver.ParseTolerant(version.Tag)
	require.NoError(t, err)

	const initialTalosMinorVersion = 2

	var talosVersions []string

	for i := initialTalosMinorVersion; i <= int(maxTalosVersion.Minor); i++ {
		talosVersions = append(talosVersions, fmt.Sprintf("1.%d.1", i)) // use .1 as the patch version instead of .0 so that the goconst linter does not complain
	}

	for i, initialVersion := range talosVersions {
		t.Run("initial-"+initialVersion, func(t *testing.T) {
			t.Parallel()

			testConfigEncodingStabilityFrom(t, talosVersions[i:])
		})
	}
}

// testConfigEncodingStabilityFrom creates a cluster on the first of the given versions and walks it
// through the later ones. Nothing but the Talos version may move in the config.
func testConfigEncodingStabilityFrom(t *testing.T, talosVersions []string) {
	initialVersion := talosVersions[0]

	versionContract, err := config.ParseContractFromVersion(initialVersion)
	require.NoError(t, err)

	// Talos 1.14 moved installation out of the machine config. Omni installs over the
	// LifecycleService API, so a cluster created on 1.14+ gets neither a .machine.install section
	// nor the UnattendedInstallConfig document, which exists for standalone Talos.
	omniOwnsInstall := versionContract.UnattendedInstallConfig()

	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	t.Cleanup(cancel)

	testutils.WithRuntime(
		ctx, t, testutils.TestOptions{}, registerClusterMachineConfigControllers(t),
		func(ctx context.Context, tc testutils.TestContext) {
			st := tc.State

			_, machines := createConfigTestCluster(ctx, t, st, "encoding-stability-from-"+initialVersion, 0, initialVersion)
			machineID := machines[0].Metadata().ID()

			previousConfig := machineConfigOf(t, awaitGeneratedConfig(ctx, t, st, machineID))

			if omniOwnsInstall {
				assertOmniOwnsInstall(t, previousConfig)
			} else {
				assert.Contains(t, previousConfig.Machine().Install().Image(), initialVersion)
			}

			previousTalosVersion := initialVersion

			for _, upgradeVersion := range talosVersions[1:] { // simulate upgrades and assert the config stability
				t.Run(fmt.Sprintf("from-%s-to-%s", previousTalosVersion, upgradeVersion), func(t *testing.T) {
					previousConfig = assertUpgradeKeepsConfigStable(ctx, t, st, machineID, previousTalosVersion, upgradeVersion, previousConfig, omniOwnsInstall)
					previousTalosVersion = upgradeVersion
				})
			}

			// assert that no unexpected features were enabled on the final config - we test the regressions in https://github.com/siderolabs/omni/issues/1095#issue-2993591967
			assertFinalConfigFeatures(t, previousConfig, initialVersion, omniOwnsInstall)
		},
	)
}

// assertUpgradeKeepsConfigStable bumps the machine to the given Talos version and asserts that the
// regenerated config differs from the previous one only in the install image.
func assertUpgradeKeepsConfigStable(ctx context.Context, t *testing.T, st state.State, machineID, previousTalosVersion, upgradeTalosVersion string,
	previousConfig config.Provider, omniOwnsInstall bool,
) config.Provider {
	t.Logf("upgrade %s->%s", previousTalosVersion, upgradeTalosVersion)

	previousResource, err := safe.StateGetByID[*omni.ClusterMachineConfig](ctx, st, machineID)
	require.NoError(t, err)

	previousInputVersion, _ := previousResource.Metadata().Annotations().Get(helpers.InputResourceVersionAnnotation)

	mockGenOptions(ctx, t, st, machineID, upgradeTalosVersion)

	var currentConfig config.Provider

	rtestutils.AssertResource(ctx, t, st, machineID, func(res *omni.ClusterMachineConfig, assertions *assert.Assertions) {
		currentConfig = machineConfigOf(t, res)

		// on Talos 1.14+ the install image is no longer part of the config, so the input versions
		// annotation is the only sign that the controller picked up the new version
		if omniOwnsInstall {
			inputVersion, _ := res.Metadata().Annotations().Get(helpers.InputResourceVersionAnnotation)

			assertions.NotEqual(previousInputVersion, inputVersion, "the new install image is not picked up yet")

			return
		}

		assertions.Containsf(currentConfig.Machine().Install().Image(), upgradeTalosVersion,
			"the install image in the config is not updated yet to have the new version %q", upgradeTalosVersion)
	})

	t.Logf("compare configs %s<>%s", previousTalosVersion, upgradeTalosVersion)

	if omniOwnsInstall {
		assertOmniOwnsInstall(t, currentConfig)

		// nothing else in the config depends on the Talos version, so it has to stay byte-identical
		assert.Equal(t, previousConfig, currentConfig)

		return currentConfig
	}

	// make sure that we didn't overwrite the previous image, so we compare the correct two things
	require.Contains(t, previousConfig.Machine().Install().Image(), previousTalosVersion)

	comparedConfig := currentConfig

	// the join config documents are added once the machine runs a version which supports them
	if previousConfig.SideroLink() == nil && currentConfig.SideroLink() != nil {
		var err error

		comparedConfig, err = container.New(xslices.Filter(currentConfig.Documents(), func(document configconfig.Document) bool {
			return !siderolinkpkg.IsJoinConfigDocument(document)
		})...)
		require.NoError(t, err)
	}

	assertConfigsAreEqual(t, previousConfig, comparedConfig)

	return currentConfig
}

// assertOmniOwnsInstall asserts that the config carries no installation instructions. Omni installs
// over the LifecycleService API, and UnattendedInstallConfig is meant for standalone Talos.
func assertOmniOwnsInstall(t *testing.T, cfg config.Provider) {
	assert.Nil(t, cfg.RawV1Alpha1().MachineConfig.MachineInstall, ".machine.install must not be generated for Talos 1.14+") //nolint:staticcheck
	assert.Nil(t, cfg.UnattendedInstallConfig(), "UnattendedInstallConfig must not be generated, Omni performs the install itself")
}

func assertFinalConfigFeatures(t *testing.T, finalConfig config.Provider, initialVersion string, omniOwnsInstall bool) {
	// initialize the default feature values for assertions
	manifestDirectoryDisabled := true
	legacyMirrorRemoved := true
	diskQuotaSupportEnabled := true
	kubePrismEnabled := true
	hostDNSEnabled := true
	hostDNSForwardKubeDNSToHost := true
	nodeHasLabelsSet := true
	grubUseUkiCmdlineSet := true

	// invert the features which were not available/default at the time of the initial version
	switch initialVersion {
	case "1.2.1":
		manifestDirectoryDisabled = false
		legacyMirrorRemoved = false

		fallthrough
	case "1.3.1":
		fallthrough
	case "1.4.1":
		diskQuotaSupportEnabled = false
		kubePrismEnabled = false // kubeprism gets special treatment - even though it is enabled by default only for >=1.6, we enable it explicitly for >=1.5 in Omni

		fallthrough
	case "1.5.1":
		fallthrough
	case "1.6.1":
		hostDNSEnabled = false

		fallthrough
	case "1.7.1":
		hostDNSForwardKubeDNSToHost = false
		nodeHasLabelsSet = false

		fallthrough
	case "1.8.1":
		fallthrough
	case "1.9.1":
		fallthrough
	case "1.10.1":
		fallthrough
	case "1.11.1":
		grubUseUkiCmdlineSet = false

		fallthrough
	case "1.12.1":
	case "1.13.1":
	case "1.14.1":
	case "1.15.1":
	default:
		t.Fatalf("untested initial version: %s", initialVersion)
	}

	assert.Equal(t, manifestDirectoryDisabled, finalConfig.K8sKubeletConfig().DisableManifestsDirectory(), "disableManifestsDirectory value has changed unexpectedly")
	assert.Equal(t, legacyMirrorRemoved, len(finalConfig.RegistryMirrorConfigs()) == 0, "legacy registry mirror value has changed unexpectedly")
	assert.Equal(t, diskQuotaSupportEnabled, finalConfig.Machine().Features().DiskQuotaSupportEnabled(), "diskQuotaSupport feature value has changed unexpectedly")

	hostDNSConfig := finalConfig.NetworkHostDNSConfig()
	assert.Equal(t, hostDNSEnabled, hostDNSConfig != nil && hostDNSConfig.HostDNSEnabled(), "hostDNS feature value has changed unexpectedly")
	assert.Equal(t, hostDNSForwardKubeDNSToHost, hostDNSConfig != nil && hostDNSConfig.ForwardKubeDNSToHost(), "hostDNS.forwardKubeDNSToHost value has changed unexpectedly")

	kubePrismConfig := finalConfig.K8sKubePrismConfig()
	assert.Equal(t, kubePrismEnabled, kubePrismConfig != nil, "kubePrism feature value has changed unexpectedly")

	// the control-plane role label is always derived for control-plane nodes (v1alpha1 shim and the
	// multidoc KubeNodeConfig alike), so exclude it to check only the labels Omni actually sets in the config.
	nodeLabels := maps.Clone(finalConfig.K8sNodeConfig().Labels())
	delete(nodeLabels, talosconstants.LabelNodeRoleControlPlane)
	assert.Equal(t, nodeHasLabelsSet, len(nodeLabels) > 0, "node labels value has changed unexpectedly")

	if omniOwnsInstall {
		assertOmniOwnsInstall(t, finalConfig)

		return
	}

	assert.Equal(t, grubUseUkiCmdlineSet, finalConfig.Machine().Install().GrubUseUKICmdline(), "grubUseUkiCmdline value has changed unexpectedly")
}

func assertConfigsAreEqual(t *testing.T, first, second config.Provider) {
	// clone both configs to:
	// - avoid modifying the original ones
	// - be able to overwrite the install images, as the original ones are read-only
	first = first.Clone()
	second = second.Clone()

	first.RawV1Alpha1().MachineConfig.MachineInstall.InstallImage = ""  //nolint:staticcheck
	second.RawV1Alpha1().MachineConfig.MachineInstall.InstallImage = "" //nolint:staticcheck

	firstData, err := first.EncodeString(encoder.WithComments(encoder.CommentsDisabled))
	require.NoError(t, err)

	secondData, err := second.EncodeString(encoder.WithComments(encoder.CommentsDisabled))
	require.NoError(t, err)

	assert.Equal(t, firstData, secondData)
}

func createJoinParams(ctx context.Context, st state.State, t *testing.T) {
	params := siderolink.NewDefaultJoinToken()
	params.TypedSpec().Value.TokenId = "testtoken"

	require.NoError(t, st.Create(ctx, params))
	require.NoError(t, st.Create(ctx, siderolink.NewConfig()))
}

// TestClusterMachineConfigInstallDiskSync verifies the install disk staleness check. No config is
// generated while the install disk resolution is stale (i.e., the selection hash on the status
// does not match the selection), and the very first generated config version already carries the
// disk of the caught-up resolution. A config generated from the stale resolution would show up as
// an extra version carrying the stale disk.
func TestClusterMachineConfigInstallDiskSync(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	t.Cleanup(cancel)

	testutils.WithRuntime(
		ctx, t, testutils.TestOptions{}, registerClusterMachineConfigControllers(t),
		func(ctx context.Context, tc testutils.TestContext) {
			const (
				selector = `disk.dev_path == "/dev/vdz"`

				// the machine IDs of createConfigTestCluster are deterministic
				machineID = "talos-default-disk-sync-node-0"
			)

			// The user's selection exists BEFORE anything of the cluster. The fixture then mocks
			// the install disk resolution with an empty selection hash, so there is no moment at
			// which the controller could generate a config from the selection-less resolution
			// without the staleness check stopping it.
			installDiskConfig := omni.NewMachineInstallDiskConfig(machineID)
			installDiskConfig.TypedSpec().Value.DiskSelector = selector
			require.NoError(t, tc.State.Create(ctx, installDiskConfig))

			_, machines := createConfigTestCluster(ctx, t, tc.State, "talos-default-disk-sync", 0, "1.10.0")

			require.Equal(t, machineID, machines[0].Metadata().ID())

			// The install disk resolution catches up. Re-mock the status with the matching
			// selection hash and the disk the selector picks.
			rmock.Mock[*omni.MachineInstallDiskStatus](ctx, t, tc.State, options.WithID(machineID), options.Modify(func(res *omni.MachineInstallDiskStatus) error {
				res.TypedSpec().Value.Disk = "/dev/vdz"
				res.TypedSpec().Value.SelectionHash = installdisk.SelectionHash(installDiskConfig)

				return nil
			}))

			rtestutils.AssertResource(ctx, t, tc.State, machineID, func(res *omni.ClusterMachineConfig, assertions *assert.Assertions) {
				assertions.Equal("/dev/vdz", machineConfigOf(t, res).Machine().Install().Disk())
				assertions.Equal("/dev/vdz", res.TypedSpec().Value.InstallDisk)

				// The skipped reconciles must not have produced a config from the stale install
				// disk resolution, so the caught-up disk must be there from the very first version.
				assertions.Equal("1", res.Metadata().Version().String())
			})
		},
	)
}

// TestClusterMachineConfigInstallDiskOverride verifies that a config patch cannot make the
// config data carry a different install disk than the one recorded on the config resource.
// Creating new patches with .machine.install.disk is not allowed, but the patches created before
// that restriction still flow through the patch collection, and the disk the config generation
// produced must win over them in both directions. A patch deleting the whole install section is
// the accepted exception. The section stays deleted, and such a config cannot install anywhere.
func TestClusterMachineConfigInstallDiskOverride(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name         string
		cluster      string
		talosVersion string
		patch        string
		expectedDisk string
	}{
		{
			// the patch overrides the generated disk, so the generated disk must win
			name:         "override",
			cluster:      "talos-default-disk-override-override",
			talosVersion: "1.10.0",
			patch: `machine:
  install:
    disk: /dev/not-the-verified-disk
  network:
    hostname: override-marker`,
			expectedDisk: testInstallDisk,
		},
		{
			// the patch deletes the install section, so it stays deleted, and there is nothing to disagree with
			name:         "section deleted",
			cluster:      "talos-default-disk-override-deleted",
			talosVersion: "1.10.0",
			patch: `machine:
  install:
    $patch: delete
  network:
    hostname: override-marker`,
			expectedDisk: "",
		},
		{
			// a 1.14+ contract config has no install section, and a patch must not bring one in
			name:         "injected into a section-less contract",
			cluster:      "talos-default-disk-override-injected",
			talosVersion: "1.14.1",
			patch: `machine:
  install:
    disk: /dev/not-the-verified-disk
  network:
    hostname: override-marker`,
			expectedDisk: "",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			t.Cleanup(cancel)

			testutils.WithRuntime(
				ctx, t, testutils.TestOptions{}, registerClusterMachineConfigControllers(t),
				func(ctx context.Context, tc testutils.TestContext) {
					_, machines := createConfigTestCluster(ctx, t, tc.State, tt.cluster, 0, tt.talosVersion)

					machineID := machines[0].Metadata().ID()

					appendPatch(ctx, t, tc.State, machineID, tt.patch)

					rtestutils.AssertResource(ctx, t, tc.State, machineID, func(res *omni.ClusterMachineConfig, assertions *assert.Assertions) {
						assertions.Empty(res.TypedSpec().Value.GenerationError)

						cfg := machineConfigOf(t, res)

						// the hostname proves this generated config consumed the patch
						assertions.Equal("override-marker", cfg.RawV1Alpha1().MachineConfig.MachineNetwork.NetworkHostname) //nolint:staticcheck
						assertions.Equal(tt.expectedDisk, cfg.Machine().Install().Disk())

						// the recorded disk always carries the resolved value, whatever the config data says
						assertions.Equal(testInstallDisk, res.TypedSpec().Value.InstallDisk)
					})
				},
			)
		})
	}
}

// TestClusterMachineConfigInstallImageFollowsLifecycleSupport checks that the config carries no install image once Talos is installed, or
// when the machine is installed over the LifecycleService, i.e., when both the Talos version it runs and the one it installs support it.
func TestClusterMachineConfigInstallImageFollowsLifecycleSupport(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	t.Cleanup(cancel)

	testutils.WithRuntime(
		ctx, t, testutils.TestOptions{}, registerClusterMachineConfigControllers(t),
		func(ctx context.Context, tc testutils.TestContext) {
			// created at 1.11, so the config has an install section
			_, machines := createConfigTestCluster(ctx, t, tc.State, "install-image-lifecycle", 0, "1.11.0")
			machineID := machines[0].Metadata().ID()

			setVersions := func(running, target string, installed bool) {
				rmock.Mock[*omni.MachineConfigGenOptions](ctx, t, tc.State, options.WithID(machineID), options.Modify(func(res *omni.MachineConfigGenOptions) error {
					res.TypedSpec().Value.TalosVersion = running
					res.TypedSpec().Value.InstallImage.TalosVersion = target
					res.TypedSpec().Value.TalosInstalled = installed

					return nil
				}))

				rmock.Mock[*omni.ClusterMachineTalosVersion](ctx, t, tc.State, options.WithID(machineID))
			}

			// imageVersion is the Talos version of the expected install image, empty when no image is expected
			assertImage := func(imageVersion string) {
				rtestutils.AssertResource(ctx, t, tc.State, machineID, func(res *omni.ClusterMachineConfig, assertions *assert.Assertions) {
					image := machineConfigOf(t, res).Machine().Install().Image()

					if imageVersion == "" {
						assertions.Empty(image)

						return
					}

					assertions.Contains(image, "/"+defaultSchematic+":v"+imageVersion)
				})
			}

			for _, tt := range []struct {
				running, target string
				imageVersion    string
				installed       bool
			}{
				// every case expects a different image than the one before it, so each assertion waits for a regenerated config
				{running: "1.12.0", target: "1.12.0", imageVersion: "1.12.0"},            // not installed yet, the install comes from the config
				{running: "1.12.0", target: "1.12.0", imageVersion: "", installed: true}, // installed
				{running: "1.12.0", target: "1.12.0", imageVersion: "1.12.0"},            // wiped, the image comes back
				{running: "", target: "1.13.0", imageVersion: "1.13.0"},                  // the running version is not known yet
				{running: "1.13.0", target: "1.13.0", imageVersion: ""},                  // installed over the LifecycleService
				{running: "1.12.0", target: "1.13.0", imageVersion: "1.13.0"},            // the machine runs a version without the LifecycleService
				{running: "1.13.0", target: "1.12.0", imageVersion: "1.12.0"},            // the target version has no LifecycleService
			} {
				setVersions(tt.running, tt.target, tt.installed)
				assertImage(tt.imageVersion)
			}
		},
	)
}

// TestClusterMachineConfigRegistryAuthFollowsRunningVersion checks that the image factory registry auth
// document is generated when both the Talos version the machine runs and the one it installs support it,
// regardless of the version the cluster was created with.
func TestClusterMachineConfigRegistryAuthFollowsRunningVersion(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	t.Cleanup(cancel)

	testutils.WithRuntime(
		ctx, t, testutils.TestOptions{}, registerClusterMachineConfigControllers(t),
		func(ctx context.Context, tc testutils.TestContext) {
			const factoryHost = "factory.example.com"

			auth := omni.NewImageFactoryAuth("https://" + factoryHost)
			auth.TypedSpec().Value.Username = "omni"
			auth.TypedSpec().Value.Password = "secret"
			require.NoError(t, tc.State.Create(ctx, auth))

			// created at 1.11, which does not know the registry auth document
			_, machines := createConfigTestCluster(ctx, t, tc.State, "registry-auth", 0, "1.11.0")
			machineID := machines[0].Metadata().ID()

			setVersions := func(running, target string) {
				rmock.Mock[*omni.MachineConfigGenOptions](ctx, t, tc.State, options.WithID(machineID), options.Modify(func(res *omni.MachineConfigGenOptions) error {
					res.TypedSpec().Value.TalosVersion = running
					res.TypedSpec().Value.InstallImage.TalosVersion = target

					return nil
				}))

				rmock.Mock[*omni.ClusterMachineTalosVersion](ctx, t, tc.State, options.WithID(machineID))
			}

			assertRegistryAuth := func(installVersion string, expectDocument bool) {
				rtestutils.AssertResource(ctx, t, tc.State, machineID, func(res *omni.ClusterMachineConfig, assertions *assert.Assertions) {
					cfg := machineConfigOf(t, res)

					assertions.Contains(cfg.Machine().Install().Image(), ":v"+installVersion)

					registryAuth, ok := cfg.RegistryAuthConfigs()[factoryHost]
					if !expectDocument {
						assertions.False(ok, "unexpected registry auth for %q", factoryHost)

						return
					}

					if assertions.True(ok, "no registry auth for %q", factoryHost) {
						assertions.Equal("omni", registryAuth.Username())
						assertions.Equal("secret", registryAuth.Password())
					}
				})
			}

			assertRegistryAuth("1.11.0", false)

			// not installed yet, the target version decides
			setVersions("", "1.12.0")
			assertRegistryAuth("1.12.0", true)

			// upgrade to 1.12: the machine still runs 1.11, no document yet
			setVersions("1.11.0", "1.12.0")
			assertRegistryAuth("1.12.0", false)

			// the machine runs 1.12 now, the document is added although the cluster was created at 1.11
			setVersions("1.12.0", "1.12.0")
			assertRegistryAuth("1.12.0", true)

			// downgrade back to 1.11: the document must not reach the 1.11 install
			setVersions("1.12.0", "1.11.0")
			assertRegistryAuth("1.11.0", false)
		},
	)
}

func TestClusterMachineConfigJoinConfigFollowsRunningVersion(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	t.Cleanup(cancel)

	testutils.WithRuntime(
		ctx, t, testutils.TestOptions{}, registerClusterMachineConfigControllers(t),
		func(ctx context.Context, tc testutils.TestContext) {
			// created at 1.4, which does not know the join config documents
			_, machines := createConfigTestCluster(ctx, t, tc.State, "join-config", 0, "1.4.8")
			machineID := machines[0].Metadata().ID()

			setVersions := func(running, target string) {
				rmock.Mock[*omni.MachineConfigGenOptions](ctx, t, tc.State, options.WithID(machineID), options.Modify(func(res *omni.MachineConfigGenOptions) error {
					res.TypedSpec().Value.TalosVersion = running
					res.TypedSpec().Value.InstallImage.TalosVersion = target

					return nil
				}))

				rmock.Mock[*omni.ClusterMachineTalosVersion](ctx, t, tc.State, options.WithID(machineID))
			}

			assertJoinConfig := func(installVersion string, expectDocument bool) {
				rtestutils.AssertResource(ctx, t, tc.State, machineID, func(res *omni.ClusterMachineConfig, assertions *assert.Assertions) {
					cfg := machineConfigOf(t, res)

					// a machine installed over the LifecycleService gets no install image
					if installVersion == "" {
						assertions.Empty(cfg.Machine().Install().Image())
					} else {
						assertions.Contains(cfg.Machine().Install().Image(), ":v"+installVersion)
					}

					assertions.Equal(expectDocument, cfg.SideroLink() != nil)
				})
			}

			assertJoinConfig("1.4.8", false)

			// upgrade to 1.13: the machine still runs 1.4, no documents yet
			setVersions("1.4.8", "1.13.10")
			assertJoinConfig("1.13.10", false)

			// the machine runs 1.13 now, the documents are added although the cluster was created at 1.4
			setVersions("1.13.10", "1.13.10")
			assertJoinConfig("", true)

			// not installed yet, the target version decides
			setVersions("", "1.4.8")
			assertJoinConfig("1.4.8", false)
		},
	)
}

func TestClusterMachineConfigFollowsContractBump(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	t.Cleanup(cancel)

	testutils.WithRuntime(
		ctx, t, testutils.TestOptions{}, registerClusterMachineConfigControllers(t),
		func(ctx context.Context, tc testutils.TestContext) {
			cluster, machines := createConfigTestCluster(ctx, t, tc.State, "contract-bump", 0, "1.14.6")
			machineID := machines[0].Metadata().ID()

			setVersion := func(version string) {
				_, err := safe.StateUpdateWithConflicts(ctx, tc.State, omni.NewClusterConfigVersion(cluster.Metadata().ID()).Metadata(),
					func(res *omni.ClusterConfigVersion) error {
						res.TypedSpec().Value.Version = version

						return nil
					})
				require.NoError(t, err)
			}

			// the 1.14 contract moves the kubelet settings into their own document
			assertKubeletDocument := func(expected bool, contract string) {
				rtestutils.AssertResource(ctx, t, tc.State, machineID, func(res *omni.ClusterMachineConfig, assertions *assert.Assertions) {
					hasDocument := slices.ContainsFunc(machineConfigOf(t, res).Documents(), func(document configconfig.Document) bool {
						return document.Kind() == "KubeletConfig"
					})

					assertions.Equal(expected, hasDocument)
					assertions.Equal(contract, res.TypedSpec().Value.VersionContract)
				})
			}

			assertKubeletDocument(true, "v1.14")

			setVersion("v1.13")
			assertKubeletDocument(false, "v1.13")

			setVersion("v1.14")
			assertKubeletDocument(true, "v1.14")
		},
	)
}
