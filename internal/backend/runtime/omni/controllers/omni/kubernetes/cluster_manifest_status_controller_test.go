// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package kubernetes_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/cosi-project/runtime/pkg/resource"
	"github.com/cosi-project/runtime/pkg/resource/rtestutils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/client-go/rest"

	"github.com/siderolabs/omni/client/api/common"
	"github.com/siderolabs/omni/client/api/omni/specs"
	"github.com/siderolabs/omni/client/pkg/omni/resources/omni"
	k8sruntime "github.com/siderolabs/omni/internal/backend/runtime/kubernetes"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/omni/kubernetes"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/testutils"
)

// recordingKubernetesRuntime records the clusters a Kubernetes client is requested for and never returns one.
type recordingKubernetesRuntime struct {
	clusters []string
	mu       sync.Mutex
}

func (r *recordingKubernetesRuntime) GetKubeconfig(_ context.Context, cluster *common.Context) (*rest.Config, error) {
	r.record(cluster.Name)

	return nil, errors.New("no kubeconfig in tests")
}

func (r *recordingKubernetesRuntime) GetClient(_ context.Context, cluster string) (*k8sruntime.Client, error) {
	r.record(cluster)

	return nil, errors.New("no kubernetes client in tests")
}

func (r *recordingKubernetesRuntime) record(cluster string) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.clusters = append(r.clusters, cluster)
}

func (r *recordingKubernetesRuntime) requested(cluster string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()

	return slices.Contains(r.clusters, cluster)
}

// TestClusterManifestsStatusKubernetesGate checks that the manifests are never applied to a cluster without Kubernetes:
// no Kubernetes client is requested for it, while it is for a cluster running Kubernetes in the same state.
func TestClusterManifestsStatusKubernetesGate(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	const (
		withKubernetes    = "with-kubernetes"
		withoutKubernetes = "without-kubernetes"
	)

	kubernetesRuntime := &recordingKubernetesRuntime{}
	ctrl := kubernetes.NewClusterManifestsStatusController(kubernetesRuntime)

	testutils.WithRuntime(ctx, t, testutils.TestOptions{}, func(_ context.Context, tc testutils.TestContext) {
		require.NoError(t, tc.Runtime.RegisterQController(ctrl))
	}, func(ctx context.Context, tc testutils.TestContext) {
		for _, clusterName := range []string{withKubernetes, withoutKubernetes} {
			// everything else the controller needs to go ahead and apply the manifests is in place before the cluster appears
			loadBalancerStatus := omni.NewLoadBalancerStatus(clusterName)
			loadBalancerStatus.TypedSpec().Value.Healthy = true

			clusterStatus := omni.NewClusterStatus(clusterName)
			clusterStatus.TypedSpec().Value.HasConnectedControlPlanes = true

			manifests := omni.NewKubernetesManifestGroup(clusterName + "-manifests")
			manifests.Metadata().Labels().Set(omni.LabelCluster, clusterName)
			require.NoError(t, manifests.TypedSpec().Value.SetUncompressedData([]byte("apiVersion: v1\nkind: Namespace\nmetadata:\n  name: test\n")))

			c := omni.NewCluster(clusterName)

			if clusterName == withoutKubernetes {
				c.TypedSpec().Value.Features = &specs.ClusterSpec_Features{Kubernetes: specs.FeatureState_FEATURE_STATE_DISABLED}
			}

			for _, res := range []resource.Resource{loadBalancerStatus, clusterStatus, manifests, c} {
				require.NoError(t, tc.State.Create(ctx, res))
			}
		}

		// the controller has reconciled both clusters: it puts its finalizer on them before the Kubernetes check
		rtestutils.AssertResources(ctx, t, tc.State, []string{withKubernetes, withoutKubernetes}, func(r *omni.Cluster, assertion *assert.Assertions) {
			assertion.True(r.Metadata().Finalizers().Has(ctrl.Name()))
		})

		// the cluster with Kubernetes gets as far as asking for a Kubernetes client
		require.EventuallyWithT(t, func(collect *assert.CollectT) {
			assert.True(collect, kubernetesRuntime.requested(withKubernetes))
		}, 10*time.Second, 50*time.Millisecond)

		// the cluster without Kubernetes doesn't: nothing is applied to it, and it gets no manifests status
		assert.False(t, kubernetesRuntime.requested(withoutKubernetes), "a Kubernetes client was requested for a cluster without Kubernetes")

		rtestutils.AssertNoResource[*omni.ClusterKubernetesManifestsStatus](ctx, t, tc.State, withoutKubernetes)
	})
}
