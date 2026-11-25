// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

//go:build integration

package integration_test

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
	"text/template"
	"time"

	"github.com/cosi-project/runtime/pkg/resource"
	"github.com/cosi-project/runtime/pkg/resource/rtestutils"
	"github.com/cosi-project/runtime/pkg/safe"
	"github.com/cosi-project/runtime/pkg/state"
	"github.com/siderolabs/gen/xslices"
	"github.com/siderolabs/go-retry/retry"
	"github.com/siderolabs/talos/pkg/machinery/api/machine"
	"github.com/siderolabs/talos/pkg/machinery/compatibility"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	kubeerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	managementpb "github.com/siderolabs/omni/client/api/omni/management"
	"github.com/siderolabs/omni/client/api/omni/specs"
	"github.com/siderolabs/omni/client/pkg/client"
	"github.com/siderolabs/omni/client/pkg/client/management"
	"github.com/siderolabs/omni/client/pkg/constants"
	"github.com/siderolabs/omni/client/pkg/omni/resources/omni"
	"github.com/siderolabs/omni/internal/integration/kubernetes"
)

//go:embed testdata/deployment.tmpl.yaml
var deploymentTmpl string

const ownedConfigMapManifest = `apiVersion: v1
kind: ConfigMap
metadata:
  name: owned
  namespace: default
data:
  owner: omni
`

const configMapsFullManifests = ownedConfigMapManifest + `---
apiVersion: v1
kind: ConfigMap
metadata:
  name: foreign
  namespace: default
data:
  owner: omni
`

// AssertKubernetesAPIAccessViaOmni verifies that cluster kubeconfig works.
//
//nolint:gocognit
func AssertKubernetesAPIAccessViaOmni(testCtx context.Context, omniClient *client.Client, clusterName string, assertAllNodesReady bool, timeout time.Duration) TestFunc {
	return func(t *testing.T) {
		ctx, cancel := context.WithTimeout(testCtx, timeout)
		defer cancel()

		ctx = kubernetes.WrapContext(ctx, t)
		k8sClient := kubernetes.GetClient(ctx, t, omniClient.Management(), clusterName)

		var (
			k8sNodes *corev1.NodeList
			err      error
		)

		require.EventuallyWithT(t, func(collect *assert.CollectT) {
			require.NoError(collect, ctx.Err())

			k8sNodes, err = k8sClient.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
			if !assert.NoError(collect, err) {
				return
			}

			nodeNamesInK8s := make([]string, 0, len(k8sNodes.Items))

			for _, k8sNode := range k8sNodes.Items {
				nodeNamesInK8s = append(nodeNamesInK8s, k8sNode.Name)
			}

			var identityList safe.List[*omni.ClusterMachineIdentity]

			identityList, err = safe.StateListAll[*omni.ClusterMachineIdentity](ctx, omniClient.Omni().State(), state.WithLabelQuery(resource.LabelEqual(omni.LabelCluster, clusterName)))
			require.NoError(collect, err)

			// only the machines which run Kubernetes are Kubernetes nodes
			kubernetesMachines, listErr := safe.StateListAll[*omni.ClusterMachine](ctx, omniClient.Omni().State(), state.WithLabelQuery(
				resource.LabelEqual(omni.LabelCluster, clusterName),
				resource.LabelExists(omni.LabelNoKubernetes, resource.NotMatches),
			))
			require.NoError(collect, listErr)

			nodeNamesInIdentities := make([]string, 0, identityList.Len())

			identityList.ForEach(func(identity *omni.ClusterMachineIdentity) {
				if _, ok := kubernetesMachines.Find(func(clusterMachine *omni.ClusterMachine) bool {
					return clusterMachine.Metadata().ID() == identity.Metadata().ID()
				}); !ok {
					return
				}

				nodeNamesInIdentities = append(nodeNamesInIdentities, identity.TypedSpec().Value.GetNodename())
			})

			assert.ElementsMatch(collect, nodeNamesInK8s, nodeNamesInIdentities, "Node names in Kubernetes (list A) and Omni machine identities (list B) do not match")
		}, 3*time.Minute, 5*time.Second)

		isNodeReady := func(node corev1.Node) bool {
			for _, condition := range node.Status.Conditions {
				if condition.Type == corev1.NodeReady {
					return true
				}
			}

			return false
		}

		for _, k8sNode := range k8sNodes.Items {
			ready := isNodeReady(k8sNode)

			if assertAllNodesReady {
				assert.True(t, ready, "node %q is not ready", k8sNode.Name)
			}

			if ready {
				var (
					label string
					ok    bool
				)

				assert.NoError(t, retry.Constant(3*time.Minute, retry.WithUnits(5*time.Second)).RetryWithContext(ctx, func(ctx context.Context) error {
					label, ok = k8sNode.Labels[nodeLabel]
					if !ok {
						var n *corev1.Node

						n, err = k8sClient.CoreV1().Nodes().Get(ctx, k8sNode.Name, metav1.GetOptions{})
						if err != nil {
							return err
						}

						k8sNode = *n

						return retry.ExpectedErrorf("the label %s is not set", nodeLabel)
					}

					return nil
				}))

				assert.True(t, ok)
				assert.NotEmpty(t, label)
			}
		}
	}
}

// AssertKubernetesUpgradeFlow verifies Kubernetes upgrade flow.
//
// TODO: machine set locking should be in a separate test.
func AssertKubernetesUpgradeFlow(testCtx context.Context, st state.State, managementClient *management.Client, clusterName string, kubernetesVersion string) TestFunc {
	return func(t *testing.T) {
		ctx, cancel := context.WithTimeout(testCtx, 15*time.Minute)
		defer cancel()

		rtestutils.AssertResources(ctx, t, st, []resource.ID{clusterName}, func(r *omni.KubernetesUpgradeStatus, assert *assert.Assertions) {
			// there is an upgrade path
			assert.Contains(r.TypedSpec().Value.UpgradeVersions, kubernetesVersion, resourceDetails(r))
		})

		t.Logf("running pre-checks for upgrade of %q to %q", clusterName, kubernetesVersion)

		require.NoError(t, managementClient.WithCluster(clusterName).KubernetesUpgradePreChecks(ctx, kubernetesVersion))

		t.Logf("upgrading cluster %q to %q", clusterName, kubernetesVersion)

		machineSetNodes, err := safe.StateListAll[*omni.MachineSetNode](ctx, st, state.WithLabelQuery(
			resource.LabelEqual(omni.LabelMachineSet, omni.WorkersResourceID(clusterName)),
		))
		require.NoError(t, err)
		require.True(t, machineSetNodes.Len() > 0)

		firstMachineSetNode := machineSetNodes.Get(0)

		// lock the first machine in the machine set
		_, err = safe.StateUpdateWithConflicts(ctx, st, firstMachineSetNode.Metadata(), func(res *omni.MachineSetNode) error {
			res.Metadata().Annotations().Set(omni.MachineLocked, "")

			return nil
		})
		require.NoError(t, err)

		cluster, err := safe.StateGet[*omni.Cluster](ctx, st, omni.NewCluster(clusterName).Metadata())
		require.NoError(t, err)

		// lock the cluster
		_, err = safe.StateUpdateWithConflicts(ctx, st, cluster.Metadata(), func(cluster *omni.Cluster) error {
			cluster.Metadata().Annotations().Set(omni.ClusterLocked, "")

			return nil
		})
		require.NoError(t, err)

		// attempt triggering an upgrade
		_, err = safe.StateUpdateWithConflicts(ctx, st, omni.NewCluster(clusterName).Metadata(), func(cluster *omni.Cluster) error {
			cluster.TypedSpec().Value.KubernetesVersion = kubernetesVersion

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

		// trigger an upgrade
		_, err = safe.StateUpdateWithConflicts(ctx, st, omni.NewCluster(clusterName).Metadata(), func(cluster *omni.Cluster) error {
			cluster.TypedSpec().Value.KubernetesVersion = kubernetesVersion

			return nil
		})
		require.NoError(t, err)

		// upgrade should start
		rtestutils.AssertResources(ctx, t, st, []resource.ID{clusterName}, func(r *omni.KubernetesUpgradeStatus, assert *assert.Assertions) {
			assert.Equal(specs.KubernetesUpgradeStatusSpec_Upgrading, r.TypedSpec().Value.Phase, resourceDetails(r))
			assert.NotEmpty(specs.KubernetesUpgradeStatusSpec_Upgrading, r.TypedSpec().Value.Step, resourceDetails(r))
			assert.NotEmpty(specs.KubernetesUpgradeStatusSpec_Upgrading, r.TypedSpec().Value.Status, resourceDetails(r))
		})

		t.Log("waiting until upgrade processes all machines except the locked machine")

		// upgrade should start
		rtestutils.AssertResources(ctx, t, st, []resource.ID{clusterName}, func(r *omni.KubernetesUpgradeStatus, assert *assert.Assertions) {
			assert.Equal(specs.KubernetesUpgradeStatusSpec_Upgrading, r.TypedSpec().Value.Phase, resourceDetails(r))
			assert.NotEmpty(specs.KubernetesUpgradeStatusSpec_Upgrading, r.TypedSpec().Value.Step, resourceDetails(r))
			assert.Contains(r.TypedSpec().Value.Status, "locked", resourceDetails(r))
		})

		totalMachines := len(rtestutils.ResourceIDs[*omni.ClusterMachine](ctx, t, st, state.WithLabelQuery(resource.LabelEqual(omni.LabelCluster, clusterName))))

		rtestutils.AssertResource(ctx, t, st, clusterName, func(r *omni.KubernetesStatus, assert *assert.Assertions) {
			upgradedKubeletCount := 0
			pendingKubeletCount := 0

			for _, status := range r.TypedSpec().Value.Nodes {
				if status.Ready && status.KubeletVersion == kubernetesVersion {
					upgradedKubeletCount++

					continue
				}

				pendingKubeletCount++
			}

			assert.Equal(1, pendingKubeletCount, "there should only one node pending upgrade for kubelet")
			assert.Equal(totalMachines-1, upgradedKubeletCount, "every node but the locked one should have upgraded kubelet")
		})

		// remove the lock from the machine in the machine set
		_, err = safe.StateUpdateWithConflicts(ctx, st, firstMachineSetNode.Metadata(), func(res *omni.MachineSetNode) error {
			res.Metadata().Annotations().Delete(omni.MachineLocked)

			return nil
		})
		require.NoError(t, err)

		t.Log("upgrade is going")

		// upgrade should finish successfully
		rtestutils.AssertResources(ctx, t, st, []resource.ID{clusterName}, func(r *omni.KubernetesUpgradeStatus, assert *assert.Assertions) {
			assert.Equal(specs.KubernetesUpgradeStatusSpec_Done, r.TypedSpec().Value.Phase, resourceDetails(r))
			assert.Equal(kubernetesVersion, r.TypedSpec().Value.LastUpgradeVersion, resourceDetails(r))
			assert.Empty(r.TypedSpec().Value.Step, resourceDetails(r))
		})

		// validate that all components are on the expected version
		rtestutils.AssertResources(ctx, t, st, []resource.ID{clusterName}, func(r *omni.KubernetesStatus, assert *assert.Assertions) {
			for _, node := range r.TypedSpec().Value.Nodes {
				assert.Equal(kubernetesVersion, node.KubeletVersion, resourceDetails(r))
				assert.True(node.Ready, resourceDetails(r))
			}

			for _, nodePods := range r.TypedSpec().Value.StaticPods {
				for _, pod := range nodePods.StaticPods {
					assert.Equal(kubernetesVersion, pod.Version, resourceDetails(r))
					assert.True(pod.Ready, resourceDetails(r))
				}
			}
		})

		KubernetesBootstrapManifestSync(ctx, managementClient, clusterName)(t)
	}
}

// KubernetesBootstrapManifestSync syncs kubernetes bootstrap manifests.
func KubernetesBootstrapManifestSync(testCtx context.Context, managementClient *management.Client, clusterName string) TestFunc {
	return func(t *testing.T) {
		ctx, cancel := context.WithTimeout(testCtx, 15*time.Minute)
		defer cancel()

		t.Logf("running bootstrap manifest sync for %q", clusterName)

		syncHandler := func(result *managementpb.KubernetesSyncManifestResponse) error { //nolint:unparam
			switch result.ResponseType { //nolint:exhaustive
			case managementpb.KubernetesSyncManifestResponse_MANIFEST:
				if result.Skipped {
					return nil
				}

				t.Logf("syncing manifest %q:\n%s\n", result.Path, result.Diff)
			case managementpb.KubernetesSyncManifestResponse_ROLLOUT:
				t.Logf("waiting for rolling out of %q", result.Path)
			}

			return nil
		}

		// a config change, e.g. a version contract bump, can restart the API server while the sync runs
		err := retry.Constant(5*time.Minute).RetryWithContext(ctx, func(ctx context.Context) error {
			err := managementClient.WithCluster(clusterName).KubernetesSyncManifests(ctx, false, syncHandler)
			if err != nil {
				return retry.ExpectedError(err)
			}

			return nil
		})

		require.NoError(t, err)
	}
}

// AssertBootstrapManifestSyncRecreatesDeletedObject deletes an object created from the bootstrap manifests,
// checks that a dry run sync reports it as to be created, then checks that a sync recreates it.
func AssertBootstrapManifestSyncRecreatesDeletedObject(testCtx context.Context, st state.State, managementClient *management.Client, clusterName string) TestFunc {
	return func(t *testing.T) {
		ctx, cancel := context.WithTimeout(testCtx, 15*time.Minute)
		defer cancel()

		if clusterUsesEmulatedMachines(ctx, t, st, clusterName) {
			t.Skip("emulated machines do not apply the bootstrap manifests")
		}

		ctx = kubernetes.WrapContext(ctx, t)
		kubeClient := kubernetes.GetClient(ctx, t, managementClient, clusterName)

		const name = "system-bootstrap-approve-node-client-csr"

		require.NoError(t, kubeClient.RbacV1().ClusterRoleBindings().Delete(ctx, name, metav1.DeleteOptions{}))

		err := retry.Constant(time.Minute).RetryWithContext(ctx, func(ctx context.Context) error {
			var found bool

			if err := managementClient.WithCluster(clusterName).KubernetesSyncManifests(ctx, true, func(result *managementpb.KubernetesSyncManifestResponse) error {
				if result.ResponseType != managementpb.KubernetesSyncManifestResponse_MANIFEST || !strings.HasSuffix(result.Path, "/"+name) {
					return nil
				}

				found = true

				assert.NotEmpty(t, result.Diff)
				assert.Empty(t, result.Object)

				return nil
			}); err != nil {
				return retry.ExpectedError(err)
			}

			if !found {
				return errors.New("deleted object is not reported by the dry run sync")
			}

			return nil
		})
		require.NoError(t, err)

		KubernetesBootstrapManifestSync(ctx, managementClient, clusterName)(t)

		_, err = kubeClient.RbacV1().ClusterRoleBindings().Get(ctx, name, metav1.GetOptions{})
		require.NoError(t, err)
	}
}

// AssertBootstrapManifestSyncPrunesReplacedToken replaces the cluster token with a config patch,
// checks that a dry run sync reports the old bootstrap token secret as to be deleted, then checks that a sync deletes it.
func AssertBootstrapManifestSyncPrunesReplacedToken(testCtx context.Context, st state.State, managementClient *management.Client, clusterName string) TestFunc {
	return func(t *testing.T) {
		ctx, cancel := context.WithTimeout(testCtx, 15*time.Minute)
		defer cancel()

		if clusterUsesEmulatedMachines(ctx, t, st, clusterName) {
			t.Skip("emulated machines do not apply the bootstrap manifests")
		}

		cluster, err := safe.StateGetByID[*omni.Cluster](ctx, st, clusterName)
		require.NoError(t, err)

		talosVersion, err := compatibility.ParseTalosVersion(&machine.VersionInfo{Tag: cluster.TypedSpec().Value.TalosVersion})
		require.NoError(t, err)

		if !talosVersion.SupportsSSAManifestSync() {
			t.Skip("the legacy bootstrap manifest sync does not prune objects")
		}

		ctx = kubernetes.WrapContext(ctx, t)
		kubeClient := kubernetes.GetClient(ctx, t, managementClient, clusterName)

		const (
			newTokenID     = "prune0"
			newTokenSecret = "bootstrap-token-" + newTokenID
		)

		secrets, err := kubeClient.CoreV1().Secrets("kube-system").List(ctx, metav1.ListOptions{FieldSelector: "type=" + string(corev1.SecretTypeBootstrapToken)})
		require.NoError(t, err)
		require.Len(t, secrets.Items, 1)

		oldTokenSecret := secrets.Items[0].Name

		machineIDs := rtestutils.ResourceIDs[*omni.ClusterMachine](ctx, t, st, state.WithLabelQuery(resource.LabelEqual(omni.LabelCluster, clusterName)))
		configHashes := make(map[resource.ID]string, len(machineIDs))

		for _, machineID := range machineIDs {
			configStatus, getErr := safe.StateGetByID[*omni.ClusterMachineConfigStatus](ctx, st, machineID)
			require.NoError(t, getErr)

			configHashes[machineID] = configStatus.TypedSpec().Value.ClusterMachineConfigSha256
		}

		// kept until the cluster is destroyed, removing it brings back the old token and leaves the new one to be pruned
		createOrUpdate(ctx, t, st, omni.NewConfigPatch("500-"+clusterName+"-cluster-token"), func(patch *omni.ConfigPatch) error {
			patch.Metadata().Labels().Set(omni.LabelCluster, clusterName)

			return patch.TypedSpec().Value.SetUncompressedData([]byte("cluster:\n  token: " + newTokenID + ".0123456789abcdef\n"))
		})

		// the sync reads the bootstrap manifests from one node, with the patch half applied it prunes the new token
		rtestutils.AssertResources(ctx, t, st, machineIDs, func(res *omni.ClusterMachineConfigStatus, assert *assert.Assertions) {
			assert.NotEqual(configHashes[res.Metadata().ID()], res.TypedSpec().Value.ClusterMachineConfigSha256, resourceDetails(res))
		})

		require.EventuallyWithT(t, func(collect *assert.CollectT) {
			_, getErr := kubeClient.CoreV1().Secrets("kube-system").Get(ctx, newTokenSecret, metav1.GetOptions{})
			assert.NoError(collect, getErr)
		}, 5*time.Minute, 5*time.Second, "the new bootstrap token secret is not created")

		// Talos generates the bootstrap manifests from the applied config shortly after it is applied
		err = retry.Constant(time.Minute, retry.WithUnits(5*time.Second)).RetryWithContext(ctx, func(ctx context.Context) error {
			var pruned bool

			if syncErr := managementClient.WithCluster(clusterName).KubernetesSyncManifests(ctx, true, func(result *managementpb.KubernetesSyncManifestResponse) error {
				if result.ResponseType == managementpb.KubernetesSyncManifestResponse_MANIFEST && strings.HasSuffix(result.Path, "/"+oldTokenSecret) && result.Diff != "" {
					pruned = true
				}

				return nil
			}); syncErr != nil {
				return retry.ExpectedError(syncErr)
			}

			if !pruned {
				return retry.ExpectedErrorf("old bootstrap token secret is not reported as pruned by the dry run sync")
			}

			return nil
		})
		require.NoError(t, err)

		KubernetesBootstrapManifestSync(ctx, managementClient, clusterName)(t)

		require.EventuallyWithT(t, func(collect *assert.CollectT) {
			_, getErr := kubeClient.CoreV1().Secrets("kube-system").Get(ctx, oldTokenSecret, metav1.GetOptions{})
			assert.True(collect, kubeerrors.IsNotFound(getErr), "old bootstrap token secret is not deleted: %v", getErr)

			_, getErr = kubeClient.CoreV1().Secrets("kube-system").Get(ctx, newTokenSecret, metav1.GetOptions{})
			assert.NoError(collect, getErr)
		}, time.Minute, 5*time.Second)
	}
}

// AssertKubernetesUpgradeIsRevertible verifies reverting a failed Kubernetes upgrade.
func AssertKubernetesUpgradeIsRevertible(testCtx context.Context, st state.State, clusterName string, currentKubernetesVersion string) TestFunc {
	return func(t *testing.T) {
		ctx, cancel := context.WithTimeout(testCtx, 5*time.Minute)
		defer cancel()

		badKubernetesVersion := currentKubernetesVersion + "-bad"

		t.Logf("attempting an upgrade of cluster %q to %q", clusterName, badKubernetesVersion)

		// trigger an upgrade to a bad version
		_, err := safe.StateUpdateWithConflicts(ctx, st, omni.NewCluster(clusterName).Metadata(), func(cluster *omni.Cluster) error {
			cluster.Metadata().Annotations().Set(constants.DisableValidation, "")

			cluster.TypedSpec().Value.KubernetesVersion = badKubernetesVersion

			return nil
		})
		if isInvalidArgumentError(err) {
			// The disable-validation annotation set above only works on debug builds of Omni. A release
			// build rejects the fake version on the update, so there is no failed upgrade to revert.
			t.Skipf("this Omni rejects the fake version, skipping the revert flow: %s", err)
		}

		require.NoError(t, err)

		// upgrade should start
		rtestutils.AssertResources(ctx, t, st, []resource.ID{clusterName}, func(r *omni.KubernetesUpgradeStatus, assert *assert.Assertions) {
			assert.Equal(specs.KubernetesUpgradeStatusSpec_Upgrading, r.TypedSpec().Value.Phase, resourceDetails(r))
			assert.NotEmpty(specs.KubernetesUpgradeStatusSpec_Upgrading, r.TypedSpec().Value.Step, resourceDetails(r))
			assert.NotEmpty(specs.KubernetesUpgradeStatusSpec_Upgrading, r.TypedSpec().Value.Status, resourceDetails(r))
			assert.Equal(currentKubernetesVersion, r.TypedSpec().Value.LastUpgradeVersion, resourceDetails(r))
		})

		rtestutils.AssertResources(ctx, t, st, []resource.ID{clusterName}, func(r *omni.ImagePullStatus, assert *assert.Assertions) {
			assert.Contains(r.TypedSpec().Value.LastProcessedError, "-bad")
		})

		t.Log("revert an upgrade")

		_, err = safe.StateUpdateWithConflicts(ctx, st, omni.NewCluster(clusterName).Metadata(), func(cluster *omni.Cluster) error {
			cluster.TypedSpec().Value.KubernetesVersion = currentKubernetesVersion

			return nil
		})
		require.NoError(t, err)

		// upgrade should be reverted
		rtestutils.AssertResources(ctx, t, st, []resource.ID{clusterName}, func(r *omni.KubernetesUpgradeStatus, assert *assert.Assertions) {
			assert.Equal(specs.KubernetesUpgradeStatusSpec_Done, r.TypedSpec().Value.Phase, resourceDetails(r))
			assert.Equal(currentKubernetesVersion, r.TypedSpec().Value.LastUpgradeVersion, resourceDetails(r))
			assert.Empty(r.TypedSpec().Value.Step, resourceDetails(r))
		})

		// validate that all components are on the expected version
		rtestutils.AssertResources(ctx, t, st, []resource.ID{clusterName}, func(r *omni.KubernetesStatus, assert *assert.Assertions) {
			for _, node := range r.TypedSpec().Value.Nodes {
				assert.Equal(currentKubernetesVersion, node.KubeletVersion, resourceDetails(r))
				assert.True(node.Ready, resourceDetails(r))
			}

			for _, nodePods := range r.TypedSpec().Value.StaticPods {
				for _, pod := range nodePods.StaticPods {
					assert.Equal(currentKubernetesVersion, pod.Version, resourceDetails(r))
					assert.True(pod.Ready, resourceDetails(r))
				}
			}
		})
	}
}

// AssertKubernetesDeploymentIsCreated verifies that a test deployment either already exists or otherwise gets created.
func AssertKubernetesDeploymentIsCreated(testCtx context.Context, managementClient *management.Client, clusterName, ns, name string) TestFunc {
	return func(t *testing.T) {
		ctx, cancel := context.WithTimeout(testCtx, 120*time.Second)
		defer cancel()

		ctx = kubernetes.WrapContext(ctx, t)
		kubeClient := kubernetes.GetClient(ctx, t, managementClient, clusterName)

		deployment := appsv1.Deployment{
			Name: name,
			Spec: appsv1.DeploymentSpec{
				Replicas: new(int32(1)),
				Selector: &metav1.LabelSelector{
					MatchLabels: map[string]string{
						"app": name,
					},
				},
				Template: corev1.PodTemplateSpec{
					ObjectMeta: metav1.ObjectMeta{
						Labels: map[string]string{
							"app": name,
						},
					},
					Spec: corev1.PodSpec{
						TerminationGracePeriodSeconds: new(int64(0)),
						Containers: []corev1.Container{{
							Name:  name,
							Image: "busybox:1",
							// sleep forever
							Command: []string{
								"sh",
								"-c",
								"while true; do echo 'hello'; sleep 1; done",
							},
						}},
					},
				},
			},
		}

		_, err := kubeClient.AppsV1().Deployments(ns).Create(ctx, &deployment, metav1.CreateOptions{})
		if !kubeerrors.IsAlreadyExists(err) {
			require.NoError(t, err)
		}
	}
}

// AssertKubernetesSecretIsCreated verifies that a test secret either already exists or otherwise gets created.
func AssertKubernetesSecretIsCreated(testCtx context.Context, managementClient *management.Client, clusterName, ns, name, testValue string) TestFunc {
	return func(t *testing.T) {
		ctx, cancel := context.WithTimeout(testCtx, 120*time.Second)
		defer cancel()

		ctx = kubernetes.WrapContext(ctx, t)
		kubeClient := kubernetes.GetClient(ctx, t, managementClient, clusterName)

		valBase64 := base64.StdEncoding.EncodeToString([]byte(testValue))

		secret := corev1.Secret{
			Name: name,
			Data: map[string][]byte{
				"test-key": []byte(valBase64),
			},
		}

		_, err := kubeClient.CoreV1().Secrets(ns).Create(ctx, &secret, metav1.CreateOptions{})
		require.NoError(t, err, "failed to create secret")
	}
}

// AssertKubernetesSecretHasValue verifies that a test secret has a specific value.
func AssertKubernetesSecretHasValue(testCtx context.Context, managementClient *management.Client, clusterName, ns, name, expectedValue string) TestFunc {
	return func(t *testing.T) {
		ctx, cancel := context.WithTimeout(testCtx, 120*time.Second)
		defer cancel()

		ctx = kubernetes.WrapContext(ctx, t)
		kubeClient := kubernetes.GetClient(ctx, t, managementClient, clusterName)

		secret, err := kubeClient.CoreV1().Secrets(ns).Get(ctx, name, metav1.GetOptions{})
		require.NoError(t, err, "failed to get secret")

		actualValBase64, ok := secret.Data["test-key"]
		require.True(t, ok, "secret does not have test-key")

		expectedValBase64 := base64.StdEncoding.EncodeToString([]byte(expectedValue))

		assert.Equal(t, expectedValBase64, string(actualValBase64))
	}
}

// AssertKubernetesNodesState asserts two things for the given new cluster name:
// 1. Omni cluster machines match exactly the Kubernetes nodes that are in Ready state
// 2. All the extra (stale) Kubernetes nodes are in NotReady state
//
// This assertion is useful to assert the expected nodes state when a cluster is created from an etcd backup.
func AssertKubernetesNodesState(testCtx context.Context, omniClient *client.Client, newClusterName string) func(t *testing.T) {
	return func(t *testing.T) {
		ctx := kubernetes.WrapContext(testCtx, t)

		identityList, err := safe.StateListAll[*omni.ClusterMachineIdentity](ctx, omniClient.Omni().State(), state.WithLabelQuery(resource.LabelEqual(omni.LabelCluster, newClusterName)))
		require.NoError(t, err)

		expectedReadyNodeNames, err := safe.Map(identityList, func(cm *omni.ClusterMachineIdentity) (string, error) {
			return cm.TypedSpec().Value.GetNodename(), nil
		})
		require.NoError(t, err)

		expectedReadyNodeNameSet := xslices.ToSet(expectedReadyNodeNames)

		nodeIsReady := func(node corev1.Node) bool {
			for _, condition := range node.Status.Conditions {
				if condition.Type == corev1.NodeReady && condition.Status == corev1.ConditionTrue {
					return true
				}
			}

			return false
		}

		kubeClient := kubernetes.GetClient(ctx, t, omniClient.Management(), newClusterName)

		require.EventuallyWithT(t, func(collect *assert.CollectT) {
			kubernetesNodes, listErr := kubeClient.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
			require.NoError(collect, listErr)

			validNotReadyNodes := make([]string, 0, len(expectedReadyNodeNames))
			extraReadyNodes := make([]string, 0, len(expectedReadyNodeNames))

			for _, kubernetesNode := range kubernetesNodes.Items {
				ready := nodeIsReady(kubernetesNode)
				_, valid := expectedReadyNodeNameSet[kubernetesNode.Name]

				if !valid && ready {
					extraReadyNodes = append(extraReadyNodes, kubernetesNode.Name)
				} else if valid && !ready {
					validNotReadyNodes = append(validNotReadyNodes, kubernetesNode.Name)
				}
			}

			if !assert.Empty(collect, extraReadyNodes, "Kubernetes has extra Ready nodes") {
				t.Logf("extra ready nodes: %q", extraReadyNodes)
			}

			if !assert.Empty(collect, validNotReadyNodes, "Kubernetes has valid NotReady nodes") {
				t.Logf("valid but not ready nodes: %q", validNotReadyNodes)
			}
		}, 2*time.Minute, 1*time.Second, "Kubernetes nodes should be in desired state")
	}
}

// AssertKubernetesDeploymentHasRunningPods verifies that a deployment has running pods.
func AssertKubernetesDeploymentHasRunningPods(testCtx context.Context, managementClient *management.Client, clusterName, ns, name string) TestFunc {
	return func(t *testing.T) {
		ctx := kubernetes.WrapContext(testCtx, t)
		kubeClient := kubernetes.GetClient(ctx, t, managementClient, clusterName)
		deps := kubeClient.AppsV1().Deployments(ns)

		// restart the deployment, in case the pod is scheduled on a NotReady node (a node that is no longer valid, which was restored from an etcd backup)
		require.EventuallyWithT(t, func(collect *assert.CollectT) {
			deployment, err := deps.Get(ctx, name, metav1.GetOptions{})
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				require.NoError(collect, err)
			}

			if !assert.NoError(collect, err) {
				t.Logf("failed to get deployment %q/%q: %q", ns, name, err)

				return
			}

			if deployment.Spec.Template.Annotations == nil {
				deployment.Spec.Template.Annotations = map[string]string{}
			}

			deployment.Spec.Template.Annotations["kubectl.kubernetes.io/restartedAt"] = time.Now().Format(time.RFC3339)

			if _, err = deps.Update(ctx, deployment, metav1.UpdateOptions{}); !assert.NoError(collect, err) {
				t.Logf("failed to update deployment %q/%q: %q", ns, name, err)
			}
		}, 2*time.Minute, 1*time.Second)

		// assert that deployment has a running (Ready) pod
		require.EventuallyWithT(t, func(collect *assert.CollectT) {
			deployment, err := deps.Get(ctx, name, metav1.GetOptions{})
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				require.NoError(collect, err)
			}

			if !assert.NoError(collect, err) {
				t.Logf("failed to get deployment %q/%q: %q", ns, name, err)

				return
			}

			if !assert.Greater(collect, deployment.Status.ReadyReplicas, int32(0)) {
				t.Logf("deployment %q/%q has no ready replicas", ns, name)
			}
		}, 2*time.Minute, 1*time.Second)
	}
}

//nolint:gocognit,maintidx
func AssertKubernetesManifestsSync(testCtx context.Context, rootClient *client.Client, clusterName string) TestFunc {
	type params struct {
		Name      string
		Image     string
		Namespace string
	}

	return func(t *testing.T) {
		renderDeployment := func(opts params) []byte {
			var b bytes.Buffer

			require.NoError(t, template.Must(template.New("cluster").Parse(deploymentTmpl)).Execute(&b, opts))

			return b.Bytes()
		}

		ctx, cancel := context.WithTimeout(testCtx, time.Minute*15)
		defer cancel()

		st := rootClient.Omni().State()

		nginxOneTime := omni.NewKubernetesManifestGroup("one-time-nginx")
		nginxOneTime.Metadata().Labels().Set(omni.LabelCluster, clusterName)
		nginxOneTime.TypedSpec().Value.Mode = specs.KubernetesManifestGroupSpec_ONE_TIME

		require.NoError(t, nginxOneTime.TypedSpec().Value.SetUncompressedData(
			renderDeployment(params{Name: "nginx", Image: "nginx:latest"}),
		))

		require.NoError(t, st.Create(ctx, nginxOneTime))

		ctx = kubernetes.WrapContext(ctx, t)
		kubeClient := kubernetes.GetClient(ctx, t, rootClient.Management(), clusterName)

		rtestutils.AssertResources(ctx, t, st, []string{clusterName}, func(r *omni.ClusterKubernetesManifestsStatus, assert *assert.Assertions) {
			group, ok := r.TypedSpec().Value.Groups["one-time-nginx"]
			assert.True(ok)

			if !ok {
				return
			}

			assert.Equal(specs.KubernetesManifestGroupSpec_ONE_TIME, group.Mode)

			status, ok := group.Manifests["Deployment/default/nginx"]
			assert.True(ok)

			if ok {
				assert.Equal(specs.ClusterKubernetesManifestsStatusSpec_ManifestStatus_APPLIED, status.Phase)
			}
		})

		_, err := kubeClient.AppsV1().Deployments(corev1.NamespaceDefault).Get(ctx, "nginx", metav1.GetOptions{})
		require.NoError(t, err)

		nginxFull := omni.NewKubernetesManifestGroup("full-nginx")
		nginxFull.Metadata().Labels().Set(omni.LabelCluster, clusterName)
		nginxFull.TypedSpec().Value.Mode = specs.KubernetesManifestGroupSpec_FULL

		nginx := renderDeployment(params{Name: "nginx-full", Image: "nginx:latest", Namespace: "nginx"})

		require.NoError(t, nginxFull.TypedSpec().Value.SetUncompressedData(
			nginx,
		))

		require.NoError(t, st.Create(ctx, nginxFull))

		rtestutils.AssertResources(ctx, t, st, []string{clusterName}, func(r *omni.ClusterKubernetesManifestsStatus, assert *assert.Assertions) {
			group, ok := r.TypedSpec().Value.Groups["full-nginx"]
			assert.True(ok, "groups should contain full-nginx, got: %v", r.TypedSpec().Value.Groups)

			if !ok {
				return
			}

			assert.Equal(specs.KubernetesManifestGroupSpec_FULL, group.Mode)

			status, ok := group.Manifests["Deployment/nginx/nginx-full"]
			assert.True(ok, "manifests should contain Deployment/nginx/nginx-full, got: %v", group.Manifests)

			if ok {
				assert.Equal(specs.ClusterKubernetesManifestsStatusSpec_ManifestStatus_APPLIED, status.Phase)
			}

			status, ok = group.Manifests["Namespace/ignored/nginx"]
			assert.True(ok, "manifests should contain Namespace/ignored/nginx, got: %v", group.Manifests)

			if ok {
				assert.Equal(specs.ClusterKubernetesManifestsStatusSpec_ManifestStatus_APPLIED, status.Phase)
			}

			assert.Len(group.Manifests, 2)
			assert.Len(r.TypedSpec().Value.Groups, 2)
		})

		_, err = safe.StateUpdateWithConflicts(ctx, st, nginxFull.Metadata(), func(r *omni.KubernetesManifestGroup) error {
			data := bytes.Join(
				[][]byte{
					nginx,
					[]byte(`apiVersion: v1
kind: Service
metadata:
  name: nginx-full
  namespace: nginx
spec:
  selector:
    app.kubernetes.io/name: nginx-full
  ports:
    - protocol: TCP
      port: 80
      targetPort: 80`),
				},
				[]byte("---\n"),
			)

			return r.TypedSpec().Value.SetUncompressedData(data)
		})

		require.NoError(t, err)

		rtestutils.AssertResources(ctx, t, st, []string{clusterName}, func(r *omni.ClusterKubernetesManifestsStatus, assert *assert.Assertions) {
			group, ok := r.TypedSpec().Value.Groups["full-nginx"]
			assert.True(ok)

			if !ok {
				return
			}

			status, ok := group.Manifests["Service/nginx/nginx-full"]
			assert.True(ok)

			if ok {
				assert.Equal(specs.ClusterKubernetesManifestsStatusSpec_ManifestStatus_APPLIED, status.Phase)
			}

			assert.Len(group.Manifests, 3)
		})

		rtestutils.Destroy[*omni.KubernetesManifestGroup](
			ctx, t, st, rtestutils.ResourceIDs[*omni.KubernetesManifestGroup](ctx, t, st,
				state.WithLabelQuery(resource.LabelEqual(omni.LabelCluster, clusterName))),
		)

		rtestutils.AssertResources(ctx, t, st, []string{clusterName}, func(r *omni.ClusterKubernetesManifestsStatus, assert *assert.Assertions) {
			assert.Empty(r.TypedSpec().Value.Groups)
		})

		// one time nginx deployment still exists
		_, err = kubeClient.AppsV1().Deployments(corev1.NamespaceDefault).Get(ctx, "nginx", metav1.GetOptions{})
		require.NoError(t, err)

		// apply the same manifest again with some modifications, the one-time manifest should be updated but not recreated
		require.NoError(t, nginxOneTime.TypedSpec().Value.SetUncompressedData(
			renderDeployment(params{Name: "nginx", Image: "nginx:alpine"}),
		))

		require.NoError(t, st.Create(ctx, nginxOneTime))

		rtestutils.AssertResources(ctx, t, st, []string{clusterName}, func(r *omni.ClusterKubernetesManifestsStatus, assert *assert.Assertions) {
			group, ok := r.TypedSpec().Value.Groups["one-time-nginx"]
			assert.True(ok)

			if !ok {
				return
			}

			assert.Equal(specs.KubernetesManifestGroupSpec_ONE_TIME, group.Mode)

			status, ok := group.Manifests["Deployment/default/nginx"]
			assert.True(ok)

			if ok {
				assert.Equal(specs.ClusterKubernetesManifestsStatusSpec_ManifestStatus_APPLIED, status.Phase)
			}
		})

		require.NoError(t, retry.Constant(time.Minute).RetryWithContext(ctx, func(ctx context.Context) error {
			deployment, getErr := kubeClient.AppsV1().Deployments(corev1.NamespaceDefault).Get(ctx, "nginx", metav1.GetOptions{})
			if getErr != nil {
				return retry.ExpectedErrorf("failed to get deployment: %q", getErr)
			}

			if len(deployment.Spec.Template.Spec.Containers) != 1 {
				return errors.New("unexpected 1 container in the deployment")
			}

			if deployment.Spec.Template.Spec.Containers[0].Image != "nginx:alpine" {
				return retry.ExpectedErrorf(
					"deployment has not been updated with the new image, expected %q but got %q",
					"nginx:alpine", deployment.Spec.Template.Spec.Containers[0].Image,
				)
			}

			return nil
		}))

		_, err = safe.StateUpdateWithConflicts(ctx, st, nginxOneTime.Metadata(), func(r *omni.KubernetesManifestGroup) error {
			data := bytes.Join(
				[][]byte{
					renderDeployment(params{Name: "nginx", Image: "nginx:latest"}),
					[]byte(`apiVersion: v1
kind: Service
metadata:
  name: nginx
  namespace: default
spec:
  selector:
    app.kubernetes.io/name: nginx
  ports:
    - protocol: TCP
      port: 80
      targetPort: 80`),
				},
				[]byte("---\n"),
			)

			return r.TypedSpec().Value.SetUncompressedData(data)
		})

		require.NoError(t, err)

		// wait a bit to ensure that the manifest group controller processes the update of the manifest group
		// we don't have a reliable signal of the config being processed unfortunately
		time.Sleep(5 * time.Second)

		// the service should not be created because group mode is one time
		_, err = kubeClient.CoreV1().Services("default").Get(ctx, "nginx", metav1.GetOptions{})
		require.Error(t, err)
		require.True(t, kubeerrors.IsNotFound(err))

		// nginx deployment should still have the old image because the manifest group is in one-time mode
		deployment, err := kubeClient.AppsV1().Deployments(corev1.NamespaceDefault).Get(ctx, "nginx", metav1.GetOptions{})
		require.NoError(t, err)

		require.Len(t, deployment.Spec.Template.Spec.Containers, 1)
		assert.Equal(t, "nginx:alpine", deployment.Spec.Template.Spec.Containers[0].Image)

		// a ConfigMap owned by another tool, Omni refuses to apply it
		foreignConfigMap := &corev1.ConfigMap{
			Name:        "foreign",
			Namespace:   corev1.NamespaceDefault,
			Annotations: map[string]string{"config.k8s.io/owning-inventory": "some-other-tool"},
		}

		_, err = kubeClient.CoreV1().ConfigMaps(corev1.NamespaceDefault).Create(ctx, foreignConfigMap, metav1.CreateOptions{})
		require.NoError(t, err)

		configMapsFull := omni.NewKubernetesManifestGroup("full-configmaps")
		configMapsFull.Metadata().Labels().Set(omni.LabelCluster, clusterName)
		configMapsFull.TypedSpec().Value.Mode = specs.KubernetesManifestGroupSpec_FULL

		require.NoError(t, configMapsFull.TypedSpec().Value.SetUncompressedData([]byte(configMapsFullManifests)))
		require.NoError(t, st.Create(ctx, configMapsFull))

		rtestutils.AssertResources(ctx, t, st, []string{clusterName}, func(r *omni.ClusterKubernetesManifestsStatus, assert *assert.Assertions) {
			group, ok := r.TypedSpec().Value.Groups["full-configmaps"]
			assert.True(ok)

			if !ok {
				return
			}

			assert.Len(group.Manifests, 2)
			assert.NotEmpty(r.TypedSpec().Value.LastError)
		})

		// remove the foreign ConfigMap from the group, its status entry should be dropped, as it is not going to be deleted by Omni
		_, err = safe.StateUpdateWithConflicts(ctx, st, configMapsFull.Metadata(), func(r *omni.KubernetesManifestGroup) error {
			return r.TypedSpec().Value.SetUncompressedData([]byte(ownedConfigMapManifest))
		})
		require.NoError(t, err)

		rtestutils.AssertResources(ctx, t, st, []string{clusterName}, func(r *omni.ClusterKubernetesManifestsStatus, assert *assert.Assertions) {
			group, ok := r.TypedSpec().Value.Groups["full-configmaps"]
			assert.True(ok)

			if !ok {
				return
			}

			assert.Len(group.Manifests, 1)

			status, ok := group.Manifests["ConfigMap/default/owned"]
			assert.True(ok)

			if ok {
				assert.Equal(specs.ClusterKubernetesManifestsStatusSpec_ManifestStatus_APPLIED, status.Phase)
			}

			assert.Zero(r.TypedSpec().Value.OutOfSync)
			assert.Empty(r.TypedSpec().Value.LastError)
		})

		_, err = kubeClient.CoreV1().ConfigMaps(corev1.NamespaceDefault).Get(ctx, "foreign", metav1.GetOptions{})
		require.NoError(t, err)

		require.NoError(t, kubeClient.CoreV1().ConfigMaps(corev1.NamespaceDefault).Delete(ctx, "foreign", metav1.DeleteOptions{}))

		rtestutils.Destroy[*omni.KubernetesManifestGroup](
			ctx, t, st, rtestutils.ResourceIDs[*omni.KubernetesManifestGroup](ctx, t, st,
				state.WithLabelQuery(resource.LabelEqual(omni.LabelCluster, clusterName))),
		)
	}
}
