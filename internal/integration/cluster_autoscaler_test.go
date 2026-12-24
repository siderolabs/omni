// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

//go:build integration

package integration_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cosi-project/runtime/pkg/resource"
	"github.com/cosi-project/runtime/pkg/resource/rtestutils"
	"github.com/cosi-project/runtime/pkg/safe"
	"github.com/cosi-project/runtime/pkg/state"
	"github.com/siderolabs/go-retry/retry"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/durationpb"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apiresource "k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/siderolabs/omni/client/api/omni/specs"
	"github.com/siderolabs/omni/client/pkg/omni/resources/infra"
	"github.com/siderolabs/omni/client/pkg/omni/resources/omni"
	integrationkube "github.com/siderolabs/omni/internal/integration/kubernetes"
)

const (
	clusterAutoscalerNamespace  = "kube-system"
	clusterAutoscalerDeployment = "cluster-autoscaler"
	clusterAutoscalerLoad       = "cluster-autoscaler-load"
	clusterAutoscalerLoadLabel  = "integration.omni.sidero.dev/cluster-autoscaler-load"

	// clusterAutoscalerToBeDeletedTaint is set by the cluster autoscaler on the node it removes, before draining it.
	clusterAutoscalerToBeDeletedTaint = "ToBeDeletedByClusterAutoscaler"
)

// testClusterAutoscaler checks that the cluster autoscaler deployed by Omni scales an autoscaled worker machine set.
//
// It needs an infra provider which creates real machines: the cluster autoscaler runs in the cluster and schedules pods.
func testClusterAutoscaler(options *TestOptions) TestFunc {
	return func(t *testing.T) {
		t.Log(`
Tests the cluster autoscaler integration with an auto provisioned machine set:

- create a 1+0 cluster, switch the workers machine set to the Auto allocation type with min 1, max 2
- assert that Omni deploys the cluster autoscaler, and that it scales the workers to the min size
- assert that the worker node has the omni://<machine-request-id> provider ID
- assert the Omni API access of the cluster workloads with the cluster service accounts, see assertClusterServiceAccounts
- deploy a workload which needs two workers, assert that the cluster autoscaler adds the second worker
- remove the workload, assert that the cluster autoscaler removes exactly the node it added and nothing replaces it

The scale down takes over 10 minutes: the cluster autoscaler waits 10 minutes before it removes an unneeded node,
and 10 minutes after the last scale up.`)

		if options.defaultInfraProvider() == "" {
			t.Skip("the cluster autoscaler test needs an infra provider")
		}

		t.Parallel()

		options.claimMachines(t, 3)

		clusterName := "integration-cluster-autoscaler"
		st := options.omniClient.Omni().State()
		workersID := omni.WorkersResourceID(clusterName)

		t.Run(
			"ClusterShouldBeCreated",
			CreateClusterWithMachineClass(t.Context(), st, ClusterOptions{
				Name:          clusterName,
				ControlPlanes: 1,
				Workers:       0,
				InfraProvider: options.defaultInfraProvider(),

				MachineOptions: options.MachineOptions,
				ProviderData:   options.defaultProviderData(),
				ScalingTimeout: options.ScalingTimeout,

				SkipExtensionCheckOnCreate: options.SkipExtensionsCheckOnCreate,
			}),
		)

		assertClusterAndAPIReady(t, clusterName, options)

		t.Run("WorkersShouldBeAutoscaled", func(t *testing.T) {
			_, err := safe.StateUpdateWithConflicts(t.Context(), st, omni.NewMachineSet(workersID).Metadata(), func(res *omni.MachineSet) error {
				res.TypedSpec().Value.MachineAllocation = &specs.MachineSetSpec_MachineAllocation{
					Name:           clusterName,
					AllocationType: specs.MachineSetSpec_MachineAllocation_Auto,
					Autoscaling: &specs.MachineSetSpec_MachineAllocation_Autoscaling{
						MinCount: 1,
						MaxCount: 2,
						// served to the cluster autoscaler through NodeGroupGetOptions instead of its default 10m
						ScaleDownUnneededTime: durationpb.New(time.Minute),
					},
				}

				return nil
			})
			require.NoError(t, err)
		})

		kubeClient := integrationkube.GetClient(t.Context(), t, options.omniClient.Management(), clusterName)

		t.Run("ClusterAutoscalerShouldBeDeployed", func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Minute)
			defer cancel()

			waitForDeploymentReady(ctx, t, kubeClient, clusterAutoscalerNamespace, clusterAutoscalerDeployment)
		})

		var firstWorker string

		t.Run("WorkersShouldBeScaledToMinSize", func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), options.ScalingTimeout+10*time.Minute)
			defer cancel()

			assertScaleRequestTarget(ctx, t, st, workersID, 1)

			workers := waitForReadyWorkers(ctx, t, st, kubeClient, workersID, 1)
			firstWorker = workers[0]

			// the test framework labels the nodes it adds, the ones the autoscaler adds are labeled here
			createNodeLabelPatches(ctx, t, st, clusterName, options.MachineOptions.TalosVersion)
		})

		// the workload with the service account needs a worker: the control plane is tainted
		assertClusterServiceAccounts(t, st, clusterName, kubeClient, integrationkube.GetRESTConfig(t.Context(), t, options.omniClient.Management(), clusterName))

		assertClusterAndAPIReady(t, clusterName, options)

		t.Run("ClusterAutoscalerShouldScaleUp", func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), options.ScalingTimeout+15*time.Minute)
			defer cancel()

			createAutoscalerLoad(ctx, t, kubeClient, 2)

			assertScaleRequestTarget(ctx, t, st, workersID, 2)

			workers := waitForReadyWorkers(ctx, t, st, kubeClient, workersID, 2)
			require.Contains(t, workers, firstWorker)

			createNodeLabelPatches(ctx, t, st, clusterName, options.MachineOptions.TalosVersion)

			waitForDeploymentReady(ctx, t, kubeClient, corev1.NamespaceDefault, clusterAutoscalerLoad)
		})

		assertClusterAndAPIReady(t, clusterName, options)

		t.Run("ClusterAutoscalerShouldScaleDown", func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Minute)
			defer cancel()

			err := kubeClient.AppsV1().Deployments(corev1.NamespaceDefault).Delete(ctx, clusterAutoscalerLoad, metav1.DeleteOptions{})
			require.NoError(t, err)

			// the cluster autoscaler may pick any of the unneeded nodes, Omni must remove exactly the one it picked
			removed := waitForScaleDownNode(ctx, t, kubeClient)

			assertScaleRequestTarget(ctx, t, st, workersID, 1)

			workers := waitForReadyWorkers(ctx, t, st, kubeClient, workersID, 1)
			require.NotContains(t, workers, removed.Name, "the node picked by the cluster autoscaler must be removed")

			removedRequestID, _ := strings.CutPrefix(removed.Spec.ProviderID, omni.AutoscalerProviderIDPrefix)

			rtestutils.AssertNoResource[*infra.MachineRequest](ctx, t, st, removedRequestID)

			assertMachineRequestsNotReplaced(ctx, t, st, workersID, 1, 30*time.Second)

			assertScaleRequestTarget(ctx, t, st, workersID, 1)
		})

		assertClusterAndAPIReady(t, clusterName, options)

		t.Run(
			"ClusterShouldBeDestroyed",
			AssertDestroyCluster(t.Context(), st, clusterName, true, false),
		)
	}
}

// assertMachineRequestsNotReplaced checks that the machine set never gets more than count machine requests during the period.
//
// It fails as soon as an extra request shows up, so a request which is created and removed again is caught too.
func assertMachineRequestsNotReplaced(ctx context.Context, t *testing.T, st state.State, machineSetID string, count int, period time.Duration) {
	t.Helper()

	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()

	for deadline := time.Now().Add(period); time.Now().Before(deadline); {
		requests, err := safe.StateListAll[*infra.MachineRequest](ctx, st, state.WithLabelQuery(resource.LabelEqual(omni.LabelMachineRequestSet, machineSetID)))
		require.NoError(t, err)
		require.Equal(t, count, requests.Len(), "the removed machine must not be replaced")

		select {
		case <-ctx.Done():
			require.NoError(t, ctx.Err())
		case <-ticker.C:
		}
	}
}

// waitForScaleDownNode waits until the cluster autoscaler starts removing a worker node and returns it.
func waitForScaleDownNode(ctx context.Context, t *testing.T, kubeClient *kubernetes.Clientset) corev1.Node {
	t.Helper()

	var picked corev1.Node

	err := retry.Constant(time.Until(deadlineOf(ctx)), retry.WithUnits(2*time.Second)).RetryWithContext(ctx, func(ctx context.Context) error {
		nodes, err := kubeClient.CoreV1().Nodes().List(ctx, metav1.ListOptions{LabelSelector: "!node-role.kubernetes.io/control-plane"})
		if err != nil {
			return retry.ExpectedError(err)
		}

		for _, node := range nodes.Items {
			if slices.ContainsFunc(node.Spec.Taints, func(taint corev1.Taint) bool { return taint.Key == clusterAutoscalerToBeDeletedTaint }) {
				picked = node

				return nil
			}
		}

		return retry.ExpectedErrorf("no worker node has the %s taint", clusterAutoscalerToBeDeletedTaint)
	})
	require.NoError(t, err)

	t.Logf("the cluster autoscaler is removing the node %q (%s)", picked.Name, picked.Spec.ProviderID)

	return picked
}

// assertScaleRequestTarget waits until the cluster autoscaler requests the given size of the machine set.
func assertScaleRequestTarget(ctx context.Context, t *testing.T, st state.State, machineSetID string, target int32) {
	t.Helper()

	err := retry.Constant(time.Until(deadlineOf(ctx)), retry.WithUnits(5*time.Second)).RetryWithContext(ctx, func(ctx context.Context) error {
		scaleRequest, err := safe.StateGetByID[*omni.MachineSetScaleRequest](ctx, st, machineSetID)
		if err != nil {
			if state.IsNotFoundError(err) {
				return retry.ExpectedErrorf("the scale request of %q doesn't exist yet", machineSetID)
			}

			return err
		}

		if actual := scaleRequest.TypedSpec().Value.TargetCount; actual != target {
			return retry.ExpectedErrorf("the scale request of %q has target %d, expected %d", machineSetID, actual, target)
		}

		return nil
	})
	require.NoError(t, err)
}

// waitForReadyWorkers waits until the machine set has exactly count Ready Kubernetes nodes, and returns their names.
//
// It also checks that every node has the provider ID of its machine request.
func waitForReadyWorkers(ctx context.Context, t *testing.T, st state.State, kubeClient *kubernetes.Clientset, machineSetID string, count int) []string {
	t.Helper()

	var names []string

	err := retry.Constant(time.Until(deadlineOf(ctx)), retry.WithUnits(5*time.Second)).RetryWithContext(ctx, func(ctx context.Context) error {
		requests, err := safe.StateListAll[*infra.MachineRequest](ctx, st, state.WithLabelQuery(resource.LabelEqual(omni.LabelMachineRequestSet, machineSetID)))
		if err != nil {
			return err
		}

		requestIDs := make(map[string]struct{}, requests.Len())
		for request := range requests.All() {
			requestIDs[request.Metadata().ID()] = struct{}{}
		}

		nodes, err := kubeClient.CoreV1().Nodes().List(ctx, metav1.ListOptions{LabelSelector: "!node-role.kubernetes.io/control-plane"})
		if err != nil {
			return retry.ExpectedError(err)
		}

		names = names[:0]

		for _, node := range nodes.Items {
			if !isNodeReady(&node) {
				continue
			}

			requestID, ok := strings.CutPrefix(node.Spec.ProviderID, omni.AutoscalerProviderIDPrefix)
			if !ok {
				return retry.ExpectedErrorf("node %q has the provider ID %q, expected the %q prefix", node.Name, node.Spec.ProviderID, omni.AutoscalerProviderIDPrefix)
			}

			if _, ok = requestIDs[requestID]; !ok {
				return retry.ExpectedErrorf("node %q has the provider ID %q of a machine request which is not in the machine set", node.Name, node.Spec.ProviderID)
			}

			names = append(names, node.Name)
		}

		if len(names) != count {
			return retry.ExpectedErrorf("expected %d ready worker nodes, got %d: %v", count, len(names), names)
		}

		return nil
	})
	require.NoError(t, err)

	slices.Sort(names)

	return names
}

// createAutoscalerLoad creates a deployment which can run only one replica per node, so it needs replicas workers.
func createAutoscalerLoad(ctx context.Context, t *testing.T, kubeClient *kubernetes.Clientset, replicas int32) {
	t.Helper()

	labels := map[string]string{clusterAutoscalerLoadLabel: ""}

	deployment := &appsv1.Deployment{
		Name:      clusterAutoscalerLoad,
		Namespace: corev1.NamespaceDefault,
		Spec: appsv1.DeploymentSpec{
			Replicas: &replicas,
			Selector: &metav1.LabelSelector{MatchLabels: labels},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: labels},
				Spec: corev1.PodSpec{
					Affinity: &corev1.Affinity{
						PodAntiAffinity: &corev1.PodAntiAffinity{
							RequiredDuringSchedulingIgnoredDuringExecution: []corev1.PodAffinityTerm{
								{
									LabelSelector: &metav1.LabelSelector{MatchLabels: labels},
									TopologyKey:   corev1.LabelHostname,
								},
							},
						},
					},
					Containers: []corev1.Container{
						{
							Name:  "pause",
							Image: "registry.k8s.io/pause:3.10",
							Resources: corev1.ResourceRequirements{
								Requests: corev1.ResourceList{
									corev1.ResourceCPU:    apiresource.MustParse("10m"),
									corev1.ResourceMemory: apiresource.MustParse("16Mi"),
								},
							},
						},
					},
				},
			},
		},
	}

	_, err := kubeClient.AppsV1().Deployments(corev1.NamespaceDefault).Create(ctx, deployment, metav1.CreateOptions{})
	if apierrors.IsAlreadyExists(err) {
		err = nil
	}

	require.NoError(t, err)
}

// waitForDeploymentReady waits until all replicas of the deployment are available.
func waitForDeploymentReady(ctx context.Context, t *testing.T, kubeClient *kubernetes.Clientset, namespace, name string) {
	t.Helper()

	err := retry.Constant(time.Until(deadlineOf(ctx)), retry.WithUnits(5*time.Second)).RetryWithContext(ctx, func(ctx context.Context) error {
		deployment, err := kubeClient.AppsV1().Deployments(namespace).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return retry.ExpectedError(err)
		}

		want := int32(1)
		if deployment.Spec.Replicas != nil {
			want = *deployment.Spec.Replicas
		}

		if deployment.Status.AvailableReplicas != want {
			return retry.ExpectedErrorf("deployment %s/%s has %d available replicas, expected %d", namespace, name, deployment.Status.AvailableReplicas, want)
		}

		return nil
	})
	require.NoError(t, err)
}

func isNodeReady(node *corev1.Node) bool {
	for _, condition := range node.Status.Conditions {
		if condition.Type == corev1.NodeReady {
			return condition.Status == corev1.ConditionTrue
		}
	}

	return false
}

func deadlineOf(ctx context.Context) time.Time {
	if deadline, ok := ctx.Deadline(); ok {
		return deadline
	}

	return time.Now().Add(time.Hour)
}
