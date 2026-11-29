// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

//go:build integration

package integration_test

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"slices"
	"strings"
	"testing"
	"time"

	"filippo.io/age"
	"filippo.io/age/agessh"
	"github.com/blang/semver/v4"
	"github.com/cosi-project/runtime/pkg/resource"
	"github.com/cosi-project/runtime/pkg/resource/rtestutils"
	"github.com/cosi-project/runtime/pkg/safe"
	"github.com/cosi-project/runtime/pkg/state"
	"github.com/siderolabs/gen/maps"
	"github.com/siderolabs/gen/xslices"
	"github.com/siderolabs/go-retry/retry"
	"github.com/siderolabs/talos/pkg/machinery/api/machine"
	talosclient "github.com/siderolabs/talos/pkg/machinery/client"
	"github.com/siderolabs/talos/pkg/machinery/resources/cluster"
	"github.com/siderolabs/talos/pkg/machinery/resources/etcd"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/ssh"
	"golang.org/x/sync/errgroup"
	"google.golang.org/grpc/backoff"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/emptypb"
	corev1 "k8s.io/api/core/v1"
	kubeerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/siderolabs/omni/client/api/omni/management"
	"github.com/siderolabs/omni/client/api/omni/specs"
	"github.com/siderolabs/omni/client/pkg/client"
	clientmanagement "github.com/siderolabs/omni/client/pkg/client/management"
	"github.com/siderolabs/omni/client/pkg/constants"
	"github.com/siderolabs/omni/client/pkg/omni/resources/omni"
	integrationkube "github.com/siderolabs/omni/internal/integration/kubernetes"
)

// clearConnectionRefused clears cached gRPC 'connection refused' error from Talos controlplane apid instances.
//
// When some node is unavailable, gRPC "caches" the error for backoff.DefaultConfig.MaxDelay.
func clearConnectionRefused(ctx context.Context, t *testing.T, c *talosclient.Client, numControlplanes int, nodes ...string) {
	ctx, cancel := context.WithTimeout(ctx, backoff.DefaultConfig.MaxDelay)
	defer cancel()

	doRequest := func(node string) error {
		innerCtx, innerCancel := context.WithTimeout(ctx, time.Second)
		defer innerCancel()

		_, err := c.Version(talosclient.WithNode(innerCtx, node))

		return err
	}

	require.NoError(t, retry.Constant(backoff.DefaultConfig.MaxDelay, retry.WithUnits(time.Second)).RetryWithContext(ctx, func(ctx context.Context) error {
		for _, node := range nodes {
			for range numControlplanes {
				err := doRequest(node)
				if err == nil {
					continue
				}

				if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
					return retry.ExpectedError(err)
				}

				if strings.Contains(err.Error(), "connection refused") {
					return retry.ExpectedError(err)
				}

				if strings.Contains(err.Error(), "connection reset by peer") {
					return retry.ExpectedError(err)
				}

				//nolint:exhaustive
				switch status.Code(err) {
				case codes.DeadlineExceeded,
					codes.Unavailable,
					codes.Canceled:
					return retry.ExpectedError(err)
				case codes.NotFound:
					// node no longer resolves (removed during scale-down); drop it and keep retrying the rest.
					nodes = slices.DeleteFunc(nodes, func(n string) bool { return n == node })

					return retry.ExpectedError(err)
				}

				t.Logf("clear connection refused failed, error: %s", err)

				return err
			}
		}

		return nil
	}))
}

// AssertTalosMaintenanceAPIAccessViaOmni verifies that cluster-wide `talosconfig` gives access to Talos nodes running in maintenance mode.
func AssertTalosMaintenanceAPIAccessViaOmni(testCtx context.Context, options *TestOptions) TestFunc {
	return func(t *testing.T) {
		ctx, cancel := context.WithTimeout(testCtx, backoff.DefaultConfig.MaxDelay+10*time.Second)
		t.Cleanup(cancel)

		omniClient := options.omniClient
		maintenanceClient := getTalosClient(ctx, t, options)

		t.Cleanup(func() {
			require.NoError(t, maintenanceClient.Close())
		})

		machines, err := safe.ReaderListAll[*omni.MachineStatus](
			ctx, omniClient.Omni().State(),
			state.WithLabelQuery(resource.LabelExists(omni.MachineStatusLabelAvailable)),
		)
		require.NoError(t, err)
		require.Greater(t, machines.Len(), 0)

		_, err = maintenanceClient.MachineService().Version(talosclient.WithNode(ctx, machines.Get(0).Metadata().ID()), &emptypb.Empty{})
		require.NoError(t, err)
	}
}

// AssertTalosAPIAccessViaOmni verifies that both instance-wide and cluster-wide `talosconfig`s work with Omni Talos API proxy.
func AssertTalosAPIAccessViaOmni(testCtx context.Context, options *TestOptions, cluster string) TestFunc {
	return func(t *testing.T) {
		omniClient := options.omniClient

		ms, err := safe.ReaderListAll[*omni.MachineStatus](
			testCtx,
			omniClient.Omni().State(),
			state.WithLabelQuery(resource.LabelEqual(omni.LabelCluster, cluster)),
		)
		require.NoError(t, err)

		cms, err := safe.StateListAll[*omni.ClusterMachineIdentity](
			testCtx,
			omniClient.Omni().State(),
			state.WithLabelQuery(resource.LabelEqual(omni.LabelCluster, cluster)),
		)
		require.NoError(t, err)

		cpms, err := safe.StateListAll[*omni.ClusterMachine](
			testCtx,
			omniClient.Omni().State(),
			state.WithLabelQuery(
				resource.LabelEqual(omni.LabelCluster, cluster),
				resource.LabelExists(omni.LabelControlPlaneRole),
			),
		)
		require.NoError(t, err)

		machineNames, err := safe.Map(ms, func(m *omni.MachineStatus) (string, error) {
			return m.TypedSpec().Value.Network.Hostname, nil
		})
		require.NoError(t, err)

		machineIPs, err := safe.Map(cms, func(m *omni.ClusterMachineIdentity) (string, error) {
			return m.TypedSpec().Value.GetNodeIps()[0], nil
		})
		require.NoError(t, err)

		assert.Equal(t, len(machineNames), len(machineIPs))

		numControlPlanes := cpms.Len()

		// This test exists specifically to exercise both the deprecated and current APIs side by side, so the
		// deprecated calls should stay until WithNodes/common.Metadata are actually removed upstream.
		assertTalosAPI := func(ctx context.Context, t *testing.T, c *talosclient.Client) {
			clearConnectionRefused(ctx, t, c, numControlPlanes, machineIPs...)

			// WithNodes - using IPs
			version, err := c.Version(talosclient.WithNodes(ctx, machineIPs...)) //nolint:staticcheck
			assert.NoError(t, err)
			assert.Len(t, version.Messages, len(machineNames))

			assert.Equal(
				t,
				xslices.ToSet(machineIPs),
				xslices.ToSet(xslices.Map(version.Messages, func(m *machine.Version) string {
					return m.GetMetadata().GetHostname() //nolint:staticcheck
				})),
			)

			// WithNodes - using node names
			version, err = c.Version(talosclient.WithNodes(ctx, machineNames...)) //nolint:staticcheck
			assert.NoError(t, err)
			assert.Len(t, version.Messages, len(machineNames))

			assert.Equal(
				t,
				xslices.ToSet(machineIPs),
				xslices.ToSet(xslices.Map(version.Messages, func(m *machine.Version) string {
					return m.GetMetadata().GetHostname() //nolint:staticcheck
				})),
			)

			// WithNode - using IP
			hostname, err := c.MachineService().Hostname(talosclient.WithNode(ctx, machineIPs[0]), &emptypb.Empty{})
			assert.NoError(t, err)
			assert.Equal(t, machineNames[0], hostname.Messages[0].Hostname)
			assert.Empty(t, hostname.Messages[0].GetMetadata().GetHostname()) //nolint:staticcheck

			// WithNode - using node name
			hostname, err = c.MachineService().Hostname(talosclient.WithNode(ctx, machineNames[0]), &emptypb.Empty{})
			assert.NoError(t, err)
			assert.Equal(t, machineNames[0], hostname.Messages[0].Hostname)
			assert.Empty(t, hostname.Messages[0].GetMetadata().GetHostname()) //nolint:staticcheck
		}

		t.Run("InstanceWideTalosconfig", func(t *testing.T) {
			ctx, cancel := context.WithTimeout(testCtx, backoff.DefaultConfig.MaxDelay+10*time.Second)
			t.Cleanup(cancel)

			data, err := omniClient.Management().Talosconfig(ctx)
			require.NoError(t, err)
			assert.NotEmpty(t, data)

			c := getTalosClientForCluster(ctx, t, options, cluster)

			t.Cleanup(func() {
				require.NoError(t, c.Close())
			})

			assertTalosAPI(ctx, t, c)
		})

		t.Run("InstanceWideTalosconfigWithoutCluster", func(t *testing.T) {
			ctx, cancel := context.WithTimeout(testCtx, backoff.DefaultConfig.MaxDelay+10*time.Second)
			t.Cleanup(cancel)

			data, err := omniClient.Management().Talosconfig(ctx)
			require.NoError(t, err)
			assert.NotEmpty(t, data)

			talosClient := getTalosClient(ctx, t, options)

			t.Cleanup(func() {
				require.NoError(t, talosClient.Close())
			})

			assertTalosAPI(ctx, t, talosClient)
		})

		t.Run("ClusterWideTalosconfig", func(t *testing.T) {
			ctx, cancel := context.WithTimeout(testCtx, backoff.DefaultConfig.MaxDelay+10*time.Second)
			t.Cleanup(cancel)

			talosClient := getTalosClient(ctx, t, options)

			t.Cleanup(func() {
				require.NoError(t, talosClient.Close())
			})

			assertTalosAPI(ctx, t, talosClient)
		})
	}
}

// AssertEtcdMembershipMatchesOmniResources checks that etcd members are in sync with the Omni MachineStatus information.
func AssertEtcdMembershipMatchesOmniResources(testCtx context.Context, options *TestOptions, cluster string) TestFunc {
	return func(t *testing.T) {
		ctx, cancel := context.WithTimeout(testCtx, 5*time.Minute)
		defer cancel()

		omniClient := options.omniClient
		talosClient := getTalosClientForCluster(ctx, t, options, cluster)

		t.Cleanup(func() {
			require.NoError(t, talosClient.Close())
		})

		machineIDs := rtestutils.ResourceIDs[*omni.ClusterMachine](
			ctx, t, omniClient.Omni().State(),
			state.WithLabelQuery(
				resource.LabelEqual(omni.LabelCluster, cluster),
				resource.LabelExists(omni.LabelControlPlaneRole),
			),
		)

		clearConnectionRefused(ctx, t, talosClient, len(machineIDs), machineIDs...)

		require.EventuallyWithT(t, func(collect *assert.CollectT) {
			require.NoError(t, ctx.Err())

			resp, err := talosClient.EtcdMemberList(ctx, &machine.EtcdMemberListRequest{})
			require.NoError(collect, err)

			clusterMachines := map[string]any{}

			for _, machineID := range machineIDs {
				var machineStatus *omni.MachineStatus

				machineStatus, err = safe.StateGet[*omni.MachineStatus](ctx, omniClient.Omni().State(), omni.NewMachineStatus(machineID).Metadata())
				require.NoError(collect, err)

				clusterMachines[machineStatus.TypedSpec().Value.Network.Hostname] = struct{}{}
			}

			for _, m := range resp.Messages {
				if !assert.True(collect, len(clusterMachines) == len(m.Members)) {
					memberIDs := xslices.Map(m.Members, func(m *machine.EtcdMember) string { return etcd.FormatMemberID(m.Id) })

					t.Logf("the count of members doesn't match the count of machines, expected %d, got: %d, members list: %s", len(clusterMachines), len(m.Members), memberIDs)

					return
				}

				for _, member := range m.Members {
					_, ok := clusterMachines[member.Hostname]

					if !assert.True(collect, ok) {
						t.Logf("found etcd member which doesn't have associated machine status")

						return
					}
				}
			}
		}, 5*time.Minute, 20*time.Second)
	}
}

// AssertTalosMembersMatchOmni checks that Talos discovery service members are in sync with the machines attached to the cluster.
func AssertTalosMembersMatchOmni(testCtx context.Context, options *TestOptions, clusterName string) TestFunc {
	return func(t *testing.T) {
		require := require.New(t)

		ctx, cancel := context.WithTimeout(testCtx, backoff.DefaultConfig.BaseDelay+120*time.Second)
		defer cancel()

		omniClient := options.omniClient
		talosClient := getTalosClientForCluster(ctx, t, options, clusterName)

		t.Cleanup(func() {
			require.NoError(talosClient.Close())
		})

		machineIDs := rtestutils.ResourceIDs[*omni.ClusterMachine](
			ctx, t, omniClient.Omni().State(),
			state.WithLabelQuery(
				resource.LabelEqual(omni.LabelCluster, clusterName),
			),
		)

		// map of Nodenames to Node Identities
		clusterMachines := map[string]string{}

		for _, machineID := range machineIDs {
			var clusterMachineIdentity *omni.ClusterMachineIdentity

			clusterMachineIdentity, err := safe.StateGet[*omni.ClusterMachineIdentity](
				ctx, omniClient.Omni().State(),
				omni.NewClusterMachineIdentity(machineID).Metadata(),
			)

			require.NoError(err)

			machineStatus := clusterMachineIdentity.TypedSpec().Value

			clusterMachines[machineStatus.Nodename] = machineStatus.NodeIdentity
		}

		// check that every Omni machine is in Talos as a member
		rtestutils.AssertResources(ctx, t, talosClient.State(), maps.Keys(clusterMachines), func(member *cluster.Member, asrt *assert.Assertions) {
			asrt.Equal(clusterMachines[member.Metadata().ID()], member.TypedSpec().NodeID, resourceDetails(member))
		})

		// check that length of resources matches expectations (i.e. there are no extra members)
		rtestutils.AssertLength[*cluster.Member](ctx, t, talosClient.State(), len(clusterMachines))
	}
}

// AssertTalosVersion verifies Talos version on the nodes.
func AssertTalosVersion(testCtx context.Context, options *TestOptions, clusterName, expectedVersion string) TestFunc {
	return func(t *testing.T) {
		require := require.New(t)
		omniClient := options.omniClient

		ctx, cancel := context.WithTimeout(testCtx, backoff.DefaultConfig.BaseDelay+90*time.Second)
		defer cancel()

		st := omniClient.Omni().State()

		clusterMachineIPs := func() ([]string, error) {
			cms, err := safe.StateListAll[*omni.ClusterMachineIdentity](
				ctx,
				st,
				state.WithLabelQuery(resource.LabelEqual(omni.LabelCluster, clusterName)),
			)
			if err != nil {
				return nil, err
			}

			return safe.Map(cms, func(m *omni.ClusterMachineIdentity) (string, error) {
				if len(m.TypedSpec().Value.GetNodeIps()) == 0 {
					return "", fmt.Errorf("no ips discovered")
				}

				return m.TypedSpec().Value.GetNodeIps()[0], nil
			})
		}

		machineIDs := rtestutils.ResourceIDs[*omni.ClusterMachine](ctx, t, st, state.WithLabelQuery(resource.LabelEqual(omni.LabelCluster, clusterName)))

		machineIPs, err := clusterMachineIPs()
		require.NoError(err)

		// assert using Omni MachineStatus resource
		rtestutils.AssertResources(ctx, t, st, machineIDs, func(r *omni.MachineStatus, asrt *assert.Assertions) {
			asrt.Equal(expectedVersion, strings.TrimLeft(r.TypedSpec().Value.TalosVersion, "v"), resourceDetails(r))
		})

		data, err := omniClient.Management().Talosconfig(ctx)
		require.NoError(err)
		require.NotEmpty(data)

		c := getTalosClientForCluster(ctx, t, options, clusterName)

		t.Cleanup(func() {
			require.NoError(c.Close())
		})

		clearConnectionRefused(ctx, t, c, len(machineIPs), machineIPs...)

		require.NoError(retry.Constant(time.Minute, retry.WithUnits(time.Second)).RetryWithContext(ctx, func(ctx context.Context) error {
			// Re-fetch machine IPs to exclude machines removed during scale-down.
			currentIPs, ipErr := clusterMachineIPs()
			if ipErr != nil {
				return retry.ExpectedError(ipErr)
			}

			expected := "v" + expectedVersion

			for _, ip := range currentIPs {
				resp, err := c.Version(talosclient.WithNode(ctx, ip))
				if err != nil {
					return retry.ExpectedError(err)
				}

				for _, m := range resp.Messages {
					if expected != m.Version.Tag {
						return retry.ExpectedErrorf("actual version doesn't match expected: %q != %q", m.Version.Tag, expected)
					}
				}
			}

			return nil
		}))

		// assert using Talos upgrade controller status
		rtestutils.AssertResources(ctx, t, st, []resource.ID{clusterName}, func(r *omni.TalosUpgradeStatus, asrt *assert.Assertions) {
			asrt.Equal(specs.TalosUpgradeStatusSpec_Done, r.TypedSpec().Value.Phase, resourceDetails(r))
			asrt.Equal(expectedVersion, r.TypedSpec().Value.LastUpgradeVersion, resourceDetails(r))
		})
	}
}

// upgradeGateConfigMapName is the workload ConfigMap whose "healthy" label the gating healthcheck Job reads.
const upgradeGateConfigMapName = "omni-upgrade-gate"

// upgradeGateRunnerSA is the service account (created via KubernetesManifests) the gating healthcheck Job runs
// under, so its kubectl has permission to read the gate ConfigMap.
const upgradeGateRunnerSA = "omni-upgrade-gate-runner"

// healthCheckRunnerSelector matches the healthcheck runner pods Omni creates in the workload cluster. It
// mirrors the app.kubernetes.io/name label set by the talosupgrade controller, which the integration tests
// cannot import.
const healthCheckRunnerSelector = "app.kubernetes.io/name=omni-health-checker"

// upgradeGateClosedMessage is what the gating healthcheck Job prints to stderr when the workload is unhealthy.
// The container exits non-zero and the kubelet captures this output as the pod's termination message, which Omni
// surfaces in the upgrade status step (rather than the opaque "BackoffLimitExceeded" Job condition reason). The
// test asserts it bubbles up.
const upgradeGateClosedMessage = "upgrade gate is closed: cluster is not marked healthy"

// talemuInfraProviderID is the ID of the talemu infra provider, which emulates machines without a real
// Kubernetes cluster.
const talemuInfraProviderID = "talemu"

// talemuKernelArg is the kernel arg every talemu-emulated machine reports, in both the infra provider
// and the static mode. Machines of the static mode join on their own and have no infra provider label,
// so the kernel args are the only way to detect them.
const talemuKernelArg = "talemu=1"

// clusterUsesEmulatedMachines reports whether the cluster's machines are provided by the talemu emulator.
// Emulated machines don't run a real Kubernetes cluster, so workload-based healthchecks can't be exercised.
func clusterUsesEmulatedMachines(ctx context.Context, t *testing.T, st state.State, clusterName string) bool {
	machines, err := safe.StateListAll[*omni.MachineStatus](ctx, st, state.WithLabelQuery(resource.LabelEqual(omni.LabelCluster, clusterName)))
	require.NoError(t, err)

	for machine := range machines.All() {
		if machineIsEmulated(machine) {
			return true
		}
	}

	return false
}

func machineIsEmulated(machine *omni.MachineStatus) bool {
	if providerID, _ := machine.Metadata().Labels().Get(omni.LabelInfraProviderID); providerID == talemuInfraProviderID {
		return true
	}

	return slices.Contains(strings.Fields(machine.TypedSpec().Value.KernelCmdline), talemuKernelArg)
}

// applyUpgradeGate creates or updates the upgrade-gate workload ConfigMap, setting its "healthy" label.
func applyUpgradeGate(ctx context.Context, t *testing.T, kubeClient *kubernetes.Clientset, healthy string) {
	configMaps := kubeClient.CoreV1().ConfigMaps(corev1.NamespaceDefault)

	// the request can reach a control plane that is rebooting for the upgrade
	require.EventuallyWithT(t, func(collect *assert.CollectT) {
		_, err := configMaps.Create(ctx, &corev1.ConfigMap{
			Name:   upgradeGateConfigMapName,
			Labels: map[string]string{"healthy": healthy},
		}, metav1.CreateOptions{})
		if err == nil {
			return
		}

		require.True(collect, kubeerrors.IsAlreadyExists(err), "unexpected error creating upgrade gate configmap: %s", err)

		configMap, err := configMaps.Get(ctx, upgradeGateConfigMapName, metav1.GetOptions{})
		require.NoError(collect, err)

		if configMap.Labels == nil {
			configMap.Labels = map[string]string{}
		}

		configMap.Labels["healthy"] = healthy

		_, err = configMaps.Update(ctx, configMap, metav1.UpdateOptions{})
		require.NoError(collect, err)
	}, 2*time.Minute, 2*time.Second, "failed to update the healthcheck configmap")
}

// applyUpgradeGateRBAC creates - via a KubernetesManifestGroup that Omni syncs into the workload cluster, as a
// user would - the service account and read-only ClusterRoleBinding the gating healthcheck Job runs under, and
// waits until the service account is present in the cluster.
func applyUpgradeGateRBAC(ctx context.Context, t *testing.T, st state.State, kubeClient *kubernetes.Clientset, clusterName string) {
	manifest := fmt.Sprintf(`apiVersion: v1
kind: ServiceAccount
metadata:
  name: %[1]s
  namespace: %[2]s
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRoleBinding
metadata:
  name: %[1]s
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: ClusterRole
  name: view
subjects:
  - kind: ServiceAccount
    name: %[1]s
    namespace: %[2]s
`, upgradeGateRunnerSA, corev1.NamespaceDefault)

	group := omni.NewKubernetesManifestGroup("omni-upgrade-gate-rbac")
	group.Metadata().Labels().Set(omni.LabelCluster, clusterName)
	group.TypedSpec().Value.Mode = specs.KubernetesManifestGroupSpec_FULL
	require.NoError(t, group.TypedSpec().Value.SetUncompressedData([]byte(manifest)))
	require.NoError(t, st.Create(ctx, group))

	t.Cleanup(func() { //nolint:contextcheck
		cleanupCtx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()

		if err := st.Destroy(cleanupCtx, group.Metadata()); err != nil && !state.IsNotFoundError(err) {
			t.Logf("failed to clean up upgrade gate RBAC manifest group: %v", err)
		}
	})

	// wait until Omni has synced the service account into the workload cluster
	require.Eventually(t, func() bool {
		_, err := kubeClient.CoreV1().ServiceAccounts(corev1.NamespaceDefault).Get(ctx, upgradeGateRunnerSA, metav1.GetOptions{})

		return err == nil
	}, 2*time.Minute, 2*time.Second, "expected the upgrade gate service account to be synced into the cluster")
}

// upgradeGateJobManifest returns the full Kubernetes Job manifest for the gating healthcheck: a kubectl pod that
// exits 0 only when the gate ConfigMap's "healthy" label is "true", otherwise it prints upgradeGateClosedMessage
// to stderr and fails (so Omni can surface that message in the upgrade status).
func upgradeGateJobManifest() string {
	return fmt.Sprintf(`apiVersion: batch/v1
kind: Job
metadata:
  namespace: %[1]s
spec:
  backoffLimit: 0
  template:
    spec:
      serviceAccountName: %[2]s
      restartPolicy: Never
      containers:
        - name: check
          image: alpine/kubectl:latest
          command: ["sh", "-c", "if [ \"$(kubectl get configmap %[3]s -n %[1]s -o jsonpath='{.metadata.labels.healthy}')\" = \"true\" ]; then exit 0; fi; echo '%[4]s' >&2; exit 1"]
`, corev1.NamespaceDefault, upgradeGateRunnerSA, upgradeGateConfigMapName, upgradeGateClosedMessage)
}

// assertUpgradeHeldByHealthCheck asserts that the cluster's Talos upgrade is currently held by the given
// healthcheck, with the holding healthcheck surfaced in the upgrade status step.
func assertUpgradeHeldByHealthCheck(ctx context.Context, t *testing.T, st state.State, clusterName, healthCheckID string) {
	rtestutils.AssertResources(ctx, t, st, []resource.ID{clusterName}, func(r *omni.TalosUpgradeStatus, assert *assert.Assertions) {
		assert.Equal(specs.TalosUpgradeStatusSpec_Upgrading, r.TypedSpec().Value.Phase, resourceDetails(r))
		assert.Contains(r.TypedSpec().Value.Step, "waiting for healthchecks to pass", resourceDetails(r))
		assert.Contains(r.TypedSpec().Value.Step, healthCheckID, resourceDetails(r))
		// the failing healthcheck container's stderr must bubble up into the upgrade status step
		assert.Contains(r.TypedSpec().Value.Step, upgradeGateClosedMessage, resourceDetails(r))
	})

	// the failure output must also be captured in the healthcheck's own status, so it stays readable in the UI
	// after the runner job and its pod are deleted
	rtestutils.AssertResources(ctx, t, st, []resource.ID{healthCheckID}, func(r *omni.KubernetesHealthCheckStatus, assert *assert.Assertions) {
		assert.Equal(specs.KubernetesHealthCheckStatusSpec_FAILED, r.TypedSpec().Value.State, resourceDetails(r))
		assert.Contains(r.TypedSpec().Value.Output, upgradeGateClosedMessage, resourceDetails(r))
		assert.Equal(corev1.NamespaceDefault, r.TypedSpec().Value.JobNamespace, resourceDetails(r))
		assert.NotEmpty(r.TypedSpec().Value.JobName, resourceDetails(r))
	})
}

// upgradedMachineCount returns how many of the cluster's machines currently report the given Talos version.
func upgradedMachineCount(ctx context.Context, t *testing.T, st state.State, clusterName, version string) int {
	machines, err := safe.StateListAll[*omni.MachineStatus](ctx, st, state.WithLabelQuery(resource.LabelEqual(omni.LabelCluster, clusterName)))
	require.NoError(t, err)

	count := 0

	for machine := range machines.All() {
		if strings.TrimLeft(machine.TypedSpec().Value.TalosVersion, "v") == version {
			count++
		}
	}

	return count
}

// AssertTalosUpgradeFlow verifies Talos upgrade flow to the new Talos version, including that an advanced
// cluster healthcheck holds the rollout until the workload it checks becomes healthy.
func AssertTalosUpgradeFlow(testCtx context.Context, st state.State, managementClient *clientmanagement.Client, clusterName, newTalosVersion string) TestFunc {
	return func(t *testing.T) {
		ctx, cancel := context.WithTimeout(testCtx, 25*time.Minute)
		defer cancel()

		// assert next version is in the list of upgrade candidate version
		rtestutils.AssertResources(ctx, t, st, []resource.ID{clusterName}, func(r *omni.TalosUpgradeStatus, asrt *assert.Assertions) {
			asrt.Contains(r.TypedSpec().Value.UpgradeVersions, newTalosVersion, resourceDetails(r))
		})

		cluster, err := safe.StateGet[*omni.Cluster](ctx, st, omni.NewCluster(clusterName).Metadata())
		require.NoError(t, err)

		// lock the cluster
		_, err = safe.StateUpdateWithConflicts(ctx, st, cluster.Metadata(), func(cluster *omni.Cluster) error {
			cluster.Metadata().Annotations().Set(omni.ClusterLocked, "")

			return nil
		})
		require.NoError(t, err)

		_, err = safe.StateUpdateWithConflicts(ctx, st, omni.NewCluster(clusterName).Metadata(), func(cluster *omni.Cluster) error {
			cluster.TypedSpec().Value.TalosVersion = newTalosVersion

			return nil
		})
		require.Error(t, err)
		require.Contains(t, err.Error(), "locked")

		// unlock the cluster
		_, err = safe.StateUpdateWithConflicts(ctx, st, cluster.Metadata(), func(cluster *omni.Cluster) error {
			cluster.Metadata().Annotations().Delete(omni.ClusterLocked)

			return nil
		})
		require.NoError(t, err)

		// Set up an advanced cluster healthcheck that gates the upgrade on a workload being "healthy", to
		// verify Omni holds the rollout and reports the healthcheck status until the workload reports healthy.
		// This needs a real Kubernetes cluster, so it is skipped when the machines are emulated by talemu.
		var (
			releaseUpgradeGate     func()
			assertRunnersCleanedUp func()
		)

		if clusterUsesEmulatedMachines(ctx, t, st, clusterName) {
			t.Log("machines are emulated, skipping the advanced healthcheck gating")
		} else {
			kubeCtx := integrationkube.WrapContext(ctx, t)
			kubeClient := integrationkube.GetClient(kubeCtx, t, managementClient, clusterName)

			// the workload starts out "unhealthy" so the upgrade is held as soon as it starts
			applyUpgradeGate(kubeCtx, t, kubeClient, "false")

			// the healthcheck job runs kubectl, so provide it a service account + read-only binding via
			// KubernetesManifests (Omni no longer creates RBAC itself)
			applyUpgradeGateRBAC(ctx, t, st, kubeClient, clusterName)

			healthCheck := omni.NewKubernetesHealthCheck(clusterName + "-upgrade-gate")
			healthCheck.Metadata().Labels().Set(omni.LabelCluster, clusterName)
			healthCheck.TypedSpec().Value.Interval = durationpb.New(5 * time.Second)
			// the job exits 0 only while the gate ConfigMap is healthy; otherwise it fails and holds the upgrade
			healthCheck.TypedSpec().Value.Job = upgradeGateJobManifest()

			require.NoError(t, st.Create(ctx, healthCheck))

			// remove the gate after this sub-test so it doesn't affect the later revert/cancel upgrades;
			// the cleanup intentionally uses a fresh context so it still runs after the test context is done
			t.Cleanup(func() { //nolint:contextcheck
				cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), time.Minute)
				defer cleanupCancel()

				if destroyErr := st.Destroy(cleanupCtx, healthCheck.Metadata()); destroyErr != nil && !state.IsNotFoundError(destroyErr) {
					t.Logf("failed to clean up upgrade gate healthcheck: %v", destroyErr)
				}
			})

			totalMachines := len(rtestutils.ResourceIDs[*omni.ClusterMachine](ctx, t, st, state.WithLabelQuery(resource.LabelEqual(omni.LabelCluster, clusterName))))

			releaseUpgradeGate = func() {
				// the upgrade must be held by the failing healthcheck right away, and the status must surface
				// which healthcheck is holding it
				t.Log("upgrade should be held by the advanced healthcheck before any machine is upgraded")
				assertUpgradeHeldByHealthCheck(ctx, t, st, clusterName, healthCheck.Metadata().ID())

				// let the rollout proceed and wait until at least one (but not all) machine has been upgraded,
				// so the next healthcheck failure lands in the middle of the upgrade sequence, not at the start
				t.Log("marking the workload healthy to let the upgrade make some progress")
				applyUpgradeGate(kubeCtx, t, kubeClient, "true")

				t.Log("waiting for at least one machine to be upgraded")
				require.Eventually(t, func() bool {
					upgraded := upgradedMachineCount(ctx, t, st, clusterName, newTalosVersion)

					return upgraded > 0 && upgraded < totalMachines
				}, 15*time.Minute, 2*time.Second, "expected at least one (but not all) machine to be upgraded")

				// fail the healthcheck again mid-sequence: Omni must hold the rollout before upgrading the
				// remaining machines, not just at the very beginning of the upgrade
				t.Log("marking the workload unhealthy again to hold the upgrade mid-sequence")
				applyUpgradeGate(kubeCtx, t, kubeClient, "false")

				t.Log("upgrade should be held again by the advanced healthcheck mid-sequence")
				assertUpgradeHeldByHealthCheck(ctx, t, st, clusterName, healthCheck.Metadata().ID())

				require.Less(t, upgradedMachineCount(ctx, t, st, clusterName, newTalosVersion), totalMachines,
					"the upgrade must still be incomplete while held mid-sequence")

				// mark the workload healthy to release the gate and let the upgrade finish
				t.Log("marking the workload healthy to release the upgrade gate")
				applyUpgradeGate(kubeCtx, t, kubeClient, "true")
			}

			// Omni deletes each runner job as soon as it reaches a terminal state, and its pods with it, so
			// nothing is left behind in the workload cluster once the upgrade is done.
			assertRunnersCleanedUp = func() {
				t.Log("healthcheck runner pods should be cleaned up after the upgrade")

				require.Eventually(t, func() bool {
					pods, listErr := kubeClient.CoreV1().Pods(corev1.NamespaceAll).List(ctx, metav1.ListOptions{
						LabelSelector: healthCheckRunnerSelector,
					})
					if listErr != nil {
						t.Logf("failed to list healthcheck runner pods: %v", listErr)

						return false
					}

					if len(pods.Items) > 0 {
						t.Logf("still waiting for %d healthcheck runner pod(s) to be cleaned up", len(pods.Items))
					}

					return len(pods.Items) == 0
				}, time.Minute, 2*time.Second, "expected no healthcheck runner pods to be left in the cluster")
			}
		}

		t.Logf("upgrading cluster %q to %q", clusterName, newTalosVersion)

		// trigger an upgrade
		_, err = safe.StateUpdateWithConflicts(ctx, st, omni.NewCluster(clusterName).Metadata(), func(cluster *omni.Cluster) error {
			cluster.TypedSpec().Value.TalosVersion = newTalosVersion

			return nil
		})
		require.NoError(t, err)

		// upgrade should start
		rtestutils.AssertResources(ctx, t, st, []resource.ID{clusterName}, func(r *omni.TalosUpgradeStatus, assert *assert.Assertions) {
			assert.Equal(specs.TalosUpgradeStatusSpec_Upgrading, r.TypedSpec().Value.Phase, resourceDetails(r))
			assert.NotEmpty(specs.TalosUpgradeStatusSpec_Upgrading, r.TypedSpec().Value.Step, resourceDetails(r))
			assert.NotEmpty(specs.TalosUpgradeStatusSpec_Upgrading, r.TypedSpec().Value.Status, resourceDetails(r))
		})

		// on a real cluster, verify the healthcheck holds the rollout (and is reported), then release it
		if releaseUpgradeGate != nil {
			releaseUpgradeGate()
		}

		t.Log("upgrade is going")

		// upgrade should finish successfully
		rtestutils.AssertResources(ctx, t, st, []resource.ID{clusterName}, func(r *omni.TalosUpgradeStatus, assert *assert.Assertions) {
			assert.Equal(specs.TalosUpgradeStatusSpec_Done, r.TypedSpec().Value.Phase, resourceDetails(r))
			assert.Equal(newTalosVersion, r.TypedSpec().Value.LastUpgradeVersion, resourceDetails(r))
			assert.Empty(r.TypedSpec().Value.Step, resourceDetails(r))
		})

		if assertRunnersCleanedUp != nil {
			assertRunnersCleanedUp()
		}
	}
}

// AssertTalosExtensionsUpdateFlow verifies Talos schematic update flow.
func AssertTalosExtensionsUpdateFlow(testCtx context.Context, client *client.Client, clusterName string, extensions []string) TestFunc {
	return func(t *testing.T) {
		ctx, cancel := context.WithTimeout(testCtx, 15*time.Minute)
		defer cancel()

		res := omni.NewExtensionsConfiguration(clusterName)

		res.Metadata().Labels().Set(omni.LabelCluster, clusterName)

		res.TypedSpec().Value.Extensions = extensions

		t.Logf("upgrading cluster schematic %q to have extensions %#v", clusterName, res.TypedSpec().Value.Extensions)

		err := client.Omni().State().Create(ctx, res)
		require.NoError(t, err)

		// upgrade should start
		rtestutils.AssertResources(ctx, t, client.Omni().State(), []resource.ID{clusterName}, func(r *omni.TalosUpgradeStatus, assert *assert.Assertions) {
			assert.Equal(specs.TalosUpgradeStatusSpec_UpdatingMachineSchematics, r.TypedSpec().Value.Phase, resourceDetails(r))
			assert.NotEmpty(r.TypedSpec().Value.Step, resourceDetails(r))
			assert.NotEmpty(r.TypedSpec().Value.Status, resourceDetails(r))
		})

		t.Log("upgrade is going")

		// upgrade should finish successfully
		rtestutils.AssertResources(ctx, t, client.Omni().State(), []resource.ID{clusterName}, func(r *omni.TalosUpgradeStatus, assert *assert.Assertions) {
			assert.Equal(specs.TalosUpgradeStatusSpec_Done, r.TypedSpec().Value.Phase, resourceDetails(r))
			assert.Empty(r.TypedSpec().Value.Step, resourceDetails(r))
		})
	}
}

// isInvalidArgumentError checks if the error has the gRPC code InvalidArgument. The state client loses
// the gRPC status when it wraps server errors, so as a fallback, the code is matched in the error message.
func isInvalidArgumentError(err error) bool {
	if err == nil {
		return false
	}

	var grpcStatus interface{ GRPCStatus() *status.Status }
	if errors.As(err, &grpcStatus) {
		return grpcStatus.GRPCStatus().Code() == codes.InvalidArgument
	}

	return strings.Contains(err.Error(), "rpc error: code = "+codes.InvalidArgument.String())
}

// AssertTalosUpgradeIsRevertible tries to upgrade to invalid Talos version, and verifies that upgrade starts, fails, and can be reverted.
func AssertTalosUpgradeIsRevertible(testCtx context.Context, st state.State, clusterName, currentTalosVersion string) TestFunc {
	return func(t *testing.T) {
		ctx, cancel := context.WithTimeout(testCtx, 15*time.Minute)
		defer cancel()

		badTalosVersion := currentTalosVersion + "-bad"

		t.Logf("attempting an upgrade of cluster %q to %q", clusterName, badTalosVersion)

		// trigger an upgrade to a bad version
		_, err := safe.StateUpdateWithConflicts(ctx, st, omni.NewCluster(clusterName).Metadata(), func(cluster *omni.Cluster) error {
			cluster.Metadata().Annotations().Set(constants.DisableValidation, "")

			cluster.TypedSpec().Value.TalosVersion = badTalosVersion

			return nil
		})
		if isInvalidArgumentError(err) {
			// The disable-validation annotation set above only works on debug builds of Omni. A release
			// build rejects the fake version on the update, so there is no failed upgrade to revert.
			t.Skipf("this Omni rejects the fake version, skipping the revert flow: %s", err)
		}

		require.NoError(t, err)

		// upgrade should start
		rtestutils.AssertResources(ctx, t, st, []resource.ID{clusterName}, func(r *omni.TalosUpgradeStatus, assert *assert.Assertions) {
			assert.Equal(specs.TalosUpgradeStatusSpec_Upgrading, r.TypedSpec().Value.Phase, resourceDetails(r))
			assert.NotEmpty(r.TypedSpec().Value.Step, resourceDetails(r))
			assert.NotEmpty(r.TypedSpec().Value.Status, resourceDetails(r))
			assert.Equal(currentTalosVersion, r.TypedSpec().Value.LastUpgradeVersion, resourceDetails(r))
		})

		t.Log("revert an upgrade")

		_, err = safe.StateUpdateWithConflicts(ctx, st, omni.NewCluster(clusterName).Metadata(), func(cluster *omni.Cluster) error {
			cluster.TypedSpec().Value.TalosVersion = currentTalosVersion

			return nil
		})
		require.NoError(t, err)

		// upgrade should be reverted
		rtestutils.AssertResources(ctx, t, st, []resource.ID{clusterName}, func(r *omni.TalosUpgradeStatus, assert *assert.Assertions) {
			assert.Equal(specs.TalosUpgradeStatusSpec_Done, r.TypedSpec().Value.Phase, resourceDetails(r))
			assert.Equal(currentTalosVersion, r.TypedSpec().Value.LastUpgradeVersion, resourceDetails(r))
			assert.Empty(r.TypedSpec().Value.Step, resourceDetails(r))
		})
	}
}

// skipUncancelableUpgrade skips the upgrade cancellation test on the clusters where canceling an
// upgrade cannot work.
func skipUncancelableUpgrade(ctx context.Context, t *testing.T, st state.State, clusterName, currentTalosVersion, newTalosVersion string) {
	// Canceling an upgrade means catching it mid-flight and redirecting it. That needs a stable
	// in-flight window: on real hardware a reboot takes long enough that exactly one machine is
	// upgrading when the revert lands and the rollout stays serialized. Emulated machines complete an
	// upgrade in a couple of seconds, faster than the rollout loop and this test's watch-then-revert
	// react, so the revert never catches a clean mid-flight state and the per-machine targets churn
	// instead of settling.
	if clusterUsesEmulatedMachines(ctx, t, st, clusterName) {
		t.Skip("upgrade cancellation needs real (slow) reboots to catch an upgrade mid-flight; emulated machines complete upgrades before the revert can take effect")
	}

	// Canceling an in-flight upgrade downgrades the machine that already took the new version, and a
	// control plane cannot be downgraded across a Talos minor: the etcd of the older Talos refuses a
	// data directory written by the newer one, and pinning the newer etcd instead fails because the
	// older Talos writes a configuration that etcd no longer accepts. The same cancellation behavior
	// is covered by the suite that stays within a single minor.
	if minorOf(t, currentTalosVersion) != minorOf(t, newTalosVersion) {
		t.Skipf("upgrade cancellation would downgrade %s to %s across a Talos minor, which a control plane cannot survive", currentTalosVersion, newTalosVersion)
	}
}

// minorOf returns the major.minor of a Talos version, so that two versions can be compared for being
// in the same minor release.
func minorOf(t *testing.T, version string) string {
	parsed, err := semver.ParseTolerant(version)
	require.NoError(t, err)

	return fmt.Sprintf("%d.%d", parsed.Major, parsed.Minor)
}

// AssertTalosUpgradeIsCancelable tries to upgrade Talos version, and verifies that upgrade starts on one of the nodes and immediately reverts it back.
func AssertTalosUpgradeIsCancelable(testCtx context.Context, st state.State, clusterName, currentTalosVersion, newTalosVersion string) TestFunc {
	return func(t *testing.T) {
		ctx, cancel := context.WithTimeout(testCtx, 15*time.Minute)
		defer cancel()

		skipUncancelableUpgrade(ctx, t, st, clusterName, currentTalosVersion, newTalosVersion)

		t.Logf("apply upgrade to %s", newTalosVersion)

		_, err := safe.StateUpdateWithConflicts(ctx, st, omni.NewCluster(clusterName).Metadata(), func(cluster *omni.Cluster) error {
			cluster.TypedSpec().Value.TalosVersion = newTalosVersion

			return nil
		})
		require.NoError(t, err)

		events := make(chan state.Event)

		t.Logf("watching for the machines in cluster %q", clusterName)

		require.NoError(t, st.WatchKind(
			ctx, omni.NewClusterMachineStatus("").Metadata(), events,
			state.WatchWithLabelQuery(resource.LabelEqual(omni.LabelCluster, clusterName)),
		))

		ids := []string{}

		// wait until any of the machines' state changes to not running
	outer:
		for {
			select {
			case <-ctx.Done():
				require.NoError(t, ctx.Err())
			case ev := <-events:
				//nolint:exhaustive
				switch ev.Type {
				case state.Errored:
					require.NoError(t, ev.Error)
				case state.Updated,
					state.Created:
					res := ev.Resource.(*omni.ClusterMachineStatus) //nolint:forcetypeassert,errcheck

					if res.TypedSpec().Value.Stage != specs.ClusterMachineStatusSpec_RUNNING {
						var cmtv *omni.ClusterMachineTalosVersion

						cmtv, err = safe.ReaderGet[*omni.ClusterMachineTalosVersion](ctx, st, omni.NewClusterMachineTalosVersion(
							res.Metadata().ID(),
						).Metadata())

						// no information about the Talos version for the machine, continue looking
						if state.IsNotFoundError(err) {
							continue
						}

						require.NoError(t, err)

						// this machine is not running, but it wasn't updated, continue looking
						if cmtv.TypedSpec().Value.TalosVersion != newTalosVersion {
							continue
						}

						ids = append(ids, res.Metadata().ID())

						t.Logf("found machine %q, labels %#v", res.Metadata().ID(), res.Metadata().Labels())

						break outer
					}
				}
			}
		}

		// wait until the upgraded machine reports the new version
		rtestutils.AssertResources(ctx, t, st, ids, func(r *omni.MachineStatus, assert *assert.Assertions) {
			assert.Equal(newTalosVersion, strings.TrimLeft(r.TypedSpec().Value.TalosVersion, "v"), resourceDetails(r))
		})

		// revert the update
		_, err = safe.StateUpdateWithConflicts(ctx, st, omni.NewCluster(clusterName).Metadata(), func(cluster *omni.Cluster) error {
			cluster.TypedSpec().Value.TalosVersion = currentTalosVersion

			return nil
		})
		require.NoError(t, err)

		rtestutils.AssertResources(ctx, t, st, ids, func(r *omni.ClusterMachineStatus, assert *assert.Assertions) {
			assert.Equal(specs.ClusterMachineStatusSpec_RUNNING, r.TypedSpec().Value.Stage, resourceDetails(r))
		})

		// the upgraded machine version should be reverted back
		rtestutils.AssertResources(ctx, t, st, ids, func(r *omni.MachineStatus, assert *assert.Assertions) {
			assert.Equal(currentTalosVersion, strings.TrimLeft(r.TypedSpec().Value.TalosVersion, "v"), resourceDetails(r))
		})

		// the upgrade should be not running
		rtestutils.AssertResources(ctx, t, st, []resource.ID{clusterName}, func(r *omni.TalosUpgradeStatus, assert *assert.Assertions) {
			assert.Equal(specs.TalosUpgradeStatusSpec_Done, r.TypedSpec().Value.Phase, resourceDetails(r))
		})

		q := state.WithLabelQuery(resource.LabelEqual(omni.LabelCluster, clusterName))

		// ensure all machines now have the right version
		rtestutils.AssertResources(ctx, t, st, rtestutils.ResourceIDs[*omni.ClusterMachine](ctx, t, st, q), func(r *omni.MachineStatus, assert *assert.Assertions) {
			assert.Equal(currentTalosVersion, strings.TrimLeft(r.TypedSpec().Value.TalosVersion, "v"), resourceDetails(r))
		})
	}
}

// AssertMachineShouldBeUpgradedInMaintenanceMode verifies machine upgrade in maintenance mode.
func AssertMachineShouldBeUpgradedInMaintenanceMode(
	testCtx context.Context,
	options *TestOptions,
	clusterName, kubernetesVersion, talosVersion1, talosVersion2 string,
) TestFunc {
	return func(t *testing.T) {
		ctx, cancel := context.WithTimeout(testCtx, 15*time.Minute)
		defer cancel()

		require := require.New(t)

		require.NotEqual(talosVersion1, talosVersion2, "versions should be different")

		t.Logf("test maintenance upgrade flow from version %q to %q", talosVersion1, talosVersion2)

		omniClient := options.omniClient
		omniState := omniClient.Omni().State()

		t.Logf("creating a cluster on version %q", talosVersion1)

		allocatedMachineIDs := pickUnallocatedMachines(ctx, t, omniState, 1, nil)

		cluster := omni.NewCluster(clusterName)
		cluster.TypedSpec().Value.TalosVersion = talosVersion1
		cluster.TypedSpec().Value.KubernetesVersion = kubernetesVersion

		require.NoError(omniState.Create(ctx, cluster))

		t.Logf("Adding machine %q to control plane (cluster %q, version %q)", allocatedMachineIDs[0], clusterName, talosVersion1)
		bindMachine(ctx, t, omniState, bindMachineOptions{
			clusterName:  clusterName,
			role:         omni.LabelControlPlaneRole,
			machineID:    allocatedMachineIDs[0],
			talosVersion: talosVersion1,
		})

		// assert that machines got allocated (label available is removed)
		rtestutils.AssertResources(ctx, t, omniState, allocatedMachineIDs, func(machineStatus *omni.MachineStatus, assert *assert.Assertions) {
			assert.True(machineStatus.Metadata().Labels().Matches(
				resource.LabelTerm{
					Key:    omni.MachineStatusLabelAvailable,
					Op:     resource.LabelOpExists,
					Invert: true,
				},
			), resourceDetails(machineStatus))
		})

		assertClusterReady := func(expectedVersion string) {
			AssertClusterMachinesStage(ctx, omniClient.Omni().State(), clusterName, specs.ClusterMachineStatusSpec_RUNNING)(t)
			AssertClusterMachinesReady(ctx, omniClient.Omni().State(), clusterName)(t)
			AssertClusterStatusReady(ctx, omniState, clusterName)(t)
			AssertTalosVersion(ctx, options, clusterName, expectedVersion)
		}

		// wait for the initial cluster on talosVersion1 to be ready
		assertClusterReady(talosVersion1)

		// destroy the cluster
		AssertDestroyCluster(ctx, omniClient.Omni().State(), clusterName, false, false)(t)

		t.Logf("creating a cluster on version %q using same machines", talosVersion2)

		// re-create the cluster on talosVersion2
		cluster = omni.NewCluster(clusterName)
		cluster.TypedSpec().Value.TalosVersion = talosVersion2
		cluster.TypedSpec().Value.KubernetesVersion = kubernetesVersion

		require.NoError(omniState.Create(ctx, cluster))

		t.Logf("Adding machine %q to control plane (cluster %q, version %q)", allocatedMachineIDs[0], clusterName, talosVersion2)
		bindMachine(ctx, t, omniState, bindMachineOptions{
			clusterName:  clusterName,
			role:         omni.LabelControlPlaneRole,
			machineID:    allocatedMachineIDs[0],
			talosVersion: talosVersion2,
		})

		// wait for cluster on talosVersion2 to be ready
		assertClusterReady(talosVersion2)

		AssertDestroyCluster(ctx, omniClient.Omni().State(), clusterName, false, false)(t)
	}
}

// maintenanceLifecycleMinTalosVersion is the minimum Talos version that exposes the LifecycleService APIs used by MaintenanceLifecycle.
var maintenanceLifecycleMinTalosVersion, _ = semver.ParseTolerant(omni.LifecycleServiceMinTalosVersion) //nolint:errcheck

// AssertMachineShouldBeInstalledInMaintenanceMode verifies that Talos can be installed to disk on a
// machine running in maintenance mode (in memory) via the MaintenanceLifecycle management API with
// OPERATION_INSTALL.

// outMachineID is set to the ID of the machine that was installed to be used later on AssertMachineShouldBeUpgradedViaMaintenanceLifecycle test.
func AssertMachineShouldBeInstalledInMaintenanceMode(testCtx context.Context, options *TestOptions, talosVersion string, outMachineID *resource.ID) TestFunc {
	return func(t *testing.T) {
		parsedVersion, err := semver.ParseTolerant(talosVersion)
		require.NoError(t, err)

		parsedVersion.Pre = nil
		parsedVersion.Build = nil

		if parsedVersion.LT(maintenanceLifecycleMinTalosVersion) {
			t.Skipf("maintenance lifecycle requires Talos %s or newer, test runs on %q", maintenanceLifecycleMinTalosVersion, talosVersion)
		}

		ctx, cancel := context.WithTimeout(testCtx, 15*time.Minute)
		defer cancel()

		omniClient := options.omniClient
		omniState := omniClient.Omni().State()

		// pick a machine in maintenance mode and does not yet have Talos installed on disk.
		notInstalledMaintenance := func(machineStatus *omni.MachineStatus, _ []*omni.MachineStatus) bool {
			_, installed := machineStatus.Metadata().Labels().Get(omni.MachineStatusLabelInstalled)

			return machineStatus.TypedSpec().Value.Maintenance && !installed && installDisk(machineStatus) != ""
		}

		machineID := pickUnallocatedMachines(ctx, t, omniState, 1, notInstalledMaintenance)[0]

		machineStatus, err := safe.StateGetByID[*omni.MachineStatus](ctx, omniState, machineID)
		require.NoError(t, err)

		require.True(t, machineStatus.TypedSpec().Value.Maintenance, "machine %q should be in maintenance mode", machineID)

		_, installed := machineStatus.Metadata().Labels().Get(omni.MachineStatusLabelInstalled)
		require.False(t, installed, "machine %q should not have Talos installed yet", machineID)

		disk := installDisk(machineStatus)
		require.NotEmpty(t, disk, "machine %q has no installable disk", machineID)

		var bootID string

		rtestutils.AssertResource[*omni.MachineStatusSnapshot](ctx, t, omniState, machineID, func(snapshot *omni.MachineStatusSnapshot, assertion *assert.Assertions) {
			bootID = snapshot.TypedSpec().Value.BootId

			assertion.NotEmpty(bootID, "machine %q reports no boot ID", machineID)
		})

		var rebootCount uint32

		rtestutils.AssertResource[*omni.MachineRebootStatus](ctx, t, omniState, machineID, func(status *omni.MachineRebootStatus, assertion *assert.Assertions) {
			rebootCount = status.TypedSpec().Value.RebootCount

			assertion.Equal(bootID, status.TypedSpec().Value.BootId, "machine %q reboot status does not track the current boot ID", machineID)
		})

		t.Logf("installing Talos version %q (in-memory version %q) to %q on maintenance machine %q", talosVersion, machineStatus.TypedSpec().Value.TalosVersion, disk, machineID)

		lifecycle := omniClient.Management().MaintenanceLifecycle(
			ctx,
			machineID,
			management.MaintenanceLifecycleRequest_OPERATION_INSTALL,
			talosVersion,
			disk,
		)

		for resp, installErr := range lifecycle {
			require.NoError(t, installErr, "install failed on machine %q", machineID)

			if msg := resp.GetMessage(); msg != "" {
				t.Logf("install progress (%s): %s", machineID, msg)
			}
		}

		rtestutils.AssertResource[*omni.MachineStatus](ctx, t, omniState, machineID, func(ms *omni.MachineStatus, assertion *assert.Assertions) {
			assertion.True(ms.Metadata().Labels().Matches(resource.LabelTerm{
				Key: omni.MachineStatusLabelInstalled,
				Op:  resource.LabelOpExists,
			}), "machine %q should report Talos installed after maintenance install", machineID)
		})

		rtestutils.AssertResource[*omni.MachineStatusSnapshot](ctx, t, omniState, machineID, func(snapshot *omni.MachineStatusSnapshot, assertion *assert.Assertions) {
			// An empty boot ID means the collect task could not read it yet, so it does not prove a reboot.
			assertion.NotEmpty(snapshot.TypedSpec().Value.BootId, "machine %q has no boot ID after the maintenance install", machineID)
			assertion.NotEqual(bootID, snapshot.TypedSpec().Value.BootId, "machine %q has not rebooted after the maintenance install", machineID)
		})

		rtestutils.AssertResource[*omni.MachineRebootStatus](ctx, t, omniState, machineID, func(status *omni.MachineRebootStatus, assertion *assert.Assertions) {
			assertion.NotEqual(bootID, status.TypedSpec().Value.BootId, "machine %q reboot status has not seen the reboot of the maintenance install", machineID)
			assertion.Greater(status.TypedSpec().Value.RebootCount, rebootCount, "machine %q reboot status has not counted the reboot of the maintenance install", machineID)
			assertion.NotNil(status.TypedSpec().Value.LastRebootDetectedAt, "machine %q reboot status has no last reboot time", machineID)
		})

		if outMachineID != nil {
			*outMachineID = machineID
		}
	}
}

// AssertMachineShouldBeUpgradedViaMaintenanceLifecycle verifies that the on-disk Talos on a machine
// that is in maintenance mode and already has Talos installed can be upgraded to a different version
// via the MaintenanceLifecycle management API with OPERATION_UPGRADE.
func AssertMachineShouldBeUpgradedViaMaintenanceLifecycle(
	testCtx context.Context,
	options *TestOptions,
	machineID *resource.ID,
	targetVersion string,
) TestFunc {
	return func(t *testing.T) {
		parsedVersion, err := semver.ParseTolerant(targetVersion)
		require.NoError(t, err)

		parsedVersion.Pre = nil
		parsedVersion.Build = nil

		if parsedVersion.LT(maintenanceLifecycleMinTalosVersion) {
			t.Skipf("maintenance lifecycle requires Talos %s or newer, upgrade target is %q", maintenanceLifecycleMinTalosVersion, targetVersion)
		}

		require.NotNil(t, machineID, "machineID must be set by a preceding install assertion")
		require.NotEmpty(t, *machineID, "machineID must be set by a preceding install assertion")

		ctx, cancel := context.WithTimeout(testCtx, 15*time.Minute)
		defer cancel()

		omniClient := options.omniClient
		omniState := omniClient.Omni().State()

		machineStatus, err := safe.StateGetByID[*omni.MachineStatus](ctx, omniState, *machineID)
		require.NoError(t, err)

		require.True(t, machineStatus.TypedSpec().Value.Maintenance, "machine %q should still be in maintenance mode after install", *machineID)

		_, installed := machineStatus.Metadata().Labels().Get(omni.MachineStatusLabelInstalled)
		require.True(t, installed, "machine %q should have Talos installed before upgrade", *machineID)

		target := strings.TrimPrefix(targetVersion, "v")
		currentVersion := strings.TrimPrefix(machineStatus.TypedSpec().Value.TalosVersion, "v")
		require.NotEqual(t, target, currentVersion, "upgrade target %q must differ from current in-memory version %q", target, currentVersion)

		t.Logf("upgrading Talos on maintenance machine %q from %q to %q", *machineID, currentVersion, target)

		lifecycle := omniClient.Management().MaintenanceLifecycle(
			ctx,
			*machineID,
			management.MaintenanceLifecycleRequest_OPERATION_UPGRADE,
			target,
			"",
		)

		for resp, upgradeErr := range lifecycle {
			require.NoError(t, upgradeErr, "upgrade failed on machine %q", *machineID)

			if msg := resp.GetMessage(); msg != "" {
				t.Logf("upgrade progress (%s): %s", *machineID, msg)
			}
		}

		rtestutils.AssertResource[*omni.MachineStatus](ctx, t, omniState, *machineID, func(ms *omni.MachineStatus, assertion *assert.Assertions) {
			got := strings.TrimPrefix(ms.TypedSpec().Value.TalosVersion, "v")
			assertion.Equal(target, got, "machine %q should report Talos %q after maintenance upgrade", *machineID, target)
			assertion.True(ms.Metadata().Labels().Matches(resource.LabelTerm{
				Key: omni.MachineStatusLabelInstalled,
				Op:  resource.LabelOpExists,
			}), "machine %q should still report Talos installed after maintenance upgrade", *machineID)
		})
	}
}

func installDisk(machineStatus *omni.MachineStatus) string {
	for _, dev := range machineStatus.TypedSpec().Value.GetHardware().GetBlockdevices() {
		if dev.GetReadonly() || dev.GetType() == "CD" || omni.IsCompositeBlockDevice(dev) {
			continue
		}

		if name := dev.GetLinuxName(); name != "" {
			return name
		}
	}

	return ""
}

// AssertTalosServiceIsRestarted verifies that Talos service is restarted on the nodes that match given cluster machine label query options.
func AssertTalosServiceIsRestarted(testCtx context.Context, options *TestOptions, clusterName string,
	service string, labelQueryOpts ...resource.LabelQueryOption,
) TestFunc {
	return func(t *testing.T) {
		ctx, cancel := context.WithTimeout(testCtx, 1*time.Minute)
		defer cancel()

		omniClient := options.omniClient
		talosClient := getTalosClientForCluster(ctx, t, options, clusterName)

		labelQueryOpts = append(labelQueryOpts, resource.LabelEqual(omni.LabelCluster, clusterName))

		clusterMachineList, err := safe.StateListAll[*omni.ClusterMachine](ctx, omniClient.Omni().State(), state.WithLabelQuery(labelQueryOpts...))
		require.NoError(t, err)

		for clusterMachine := range clusterMachineList.All() {
			nodeID := clusterMachine.Metadata().ID()

			t.Logf("Restarting service %q on node %q", service, nodeID)

			_, err = talosClient.MachineService().ServiceRestart(talosclient.WithNode(ctx, nodeID), &machine.ServiceRestartRequest{
				Id: service,
			})
			require.NoError(t, err)
		}
	}
}

// AssertSupportBundleContents tries to upgrade get Talos/Omni support bundle, and verifies that it has some contents.
func AssertSupportBundleContents(testCtx context.Context, cli *client.Client, clusterName string) TestFunc {
	return func(t *testing.T) {
		ctx, cancel := context.WithTimeout(testCtx, 30*time.Second)
		defer cancel()

		require := require.New(t)

		// check that all machines have logs using Omni API
		machines, err := safe.ReaderListAll[*omni.ClusterMachine](ctx, cli.Omni().State(), state.WithLabelQuery(resource.LabelEqual(omni.LabelCluster, clusterName)))
		require.NoError(err)

		progress := make(chan *management.GetSupportBundleResponse_Progress)

		var eg errgroup.Group

		eg.Go(func() error {
			for {
				select {
				case p := <-progress:
					if p == nil {
						return nil
					}

					if p.Error != "" {
						continue
					}
				case <-ctx.Done():
					return ctx.Err()
				}
			}
		})

		data, err := cli.Management().GetSupportBundle(ctx, clusterName, progress)
		require.NoError(err)

		require.NoError(eg.Wait())

		assertSupportBundleContents(t, data, clusterName, machines)
	}
}

// assertSupportBundleContents checks that a support bundle archive holds the Omni resources, machine
// logs, Kubernetes manifests and Talos data it is meant to collect.
func assertSupportBundleContents(t *testing.T, data []byte, clusterName string, machines safe.List[*omni.ClusterMachine]) {
	require := require.New(t)

	archive, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	require.NoError(err)

	readArchiveFile := func(path string) []byte {
		var (
			f    fs.File
			data []byte
		)

		f, err = archive.Open(path)
		require.NoError(err)

		defer f.Close() //nolint:errcheck

		data, err = io.ReadAll(f)
		require.NoError(err)

		return data
	}

	// check some resource that always exists
	require.NotEmpty(readArchiveFile(fmt.Sprintf("omni/resources/Clusters.omni.sidero.dev-%s.yaml", clusterName)))

	machines.ForEach(func(cm *omni.ClusterMachine) {
		require.NotEmpty(readArchiveFile(fmt.Sprintf("omni/machine-logs/%s.log", cm.Metadata().ID())))
	})

	// check kubernetes resources
	require.NotEmpty(readArchiveFile("kubernetesResources/systemPods.yaml"))
	require.NotEmpty(readArchiveFile("kubernetesResources/nodes.yaml"))

	nodes := map[string]struct{}{}

	for _, file := range archive.File {
		if strings.HasPrefix(file.Name, "omni/") || strings.HasPrefix(file.Name, "kubernetesResources/") {
			continue
		}

		base, _, ok := strings.Cut(file.Name, "/")
		if !ok {
			continue
		}

		nodes[base] = struct{}{}
	}

	// check some Talos resources
	for n := range nodes {
		require.NotEmpty(readArchiveFile(fmt.Sprintf("%s/dmesg.log", n)))
		require.NotEmpty(readArchiveFile(fmt.Sprintf("%s/service-logs/machined.log", n)))
		require.NotEmpty(readArchiveFile(fmt.Sprintf("%s/resources/nodenames.kubernetes.talos.dev.yaml", n)))
	}
}

// AssertEncryptedSupportBundle gets an encrypted Omni support bundle, decrypts it with a generated
// SSH key passed as an extra recipient, and checks the archive inside.
func AssertEncryptedSupportBundle(testCtx context.Context, cli *client.Client, clusterName string) TestFunc {
	return func(t *testing.T) {
		ctx, cancel := context.WithTimeout(testCtx, 30*time.Second)
		defer cancel()

		require := require.New(t)

		machines, err := safe.ReaderListAll[*omni.ClusterMachine](ctx, cli.Omni().State(), state.WithLabelQuery(resource.LabelEqual(omni.LabelCluster, clusterName)))
		require.NoError(err)

		publicKey, privateKey, err := ed25519.GenerateKey(rand.Reader)
		require.NoError(err)

		sshPublicKey, err := ssh.NewPublicKey(publicKey)
		require.NoError(err)

		identity, err := agessh.NewEd25519Identity(privateKey)
		require.NoError(err)

		recipient := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sshPublicKey)))

		bundle, err := cli.Management().GetSupportBundleWithRequest(ctx, &management.GetSupportBundleRequest{
			Cluster:              clusterName,
			Encrypt:              true,
			EncryptionRecipients: []string{recipient},
		}, nil)
		require.NoError(err)

		require.True(bytes.HasPrefix(bundle.Data, []byte("age-encryption.org/v1")), "support bundle is not age-encrypted")

		// the reported recipients are the Sidero Labs defaults plus the key we asked for.
		require.Greater(len(bundle.EncryptionRecipients), 1)
		require.Contains(bundle.EncryptionRecipients, recipient)

		decrypted, err := age.Decrypt(bytes.NewReader(bundle.Data), identity)
		require.NoError(err)

		data, err := io.ReadAll(decrypted)
		require.NoError(err)

		assertSupportBundleContents(t, data, clusterName, machines)
	}
}
