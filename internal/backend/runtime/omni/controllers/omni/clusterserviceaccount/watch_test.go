// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package clusterserviceaccount_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cosi-project/runtime/pkg/resource"
	"github.com/cosi-project/runtime/pkg/resource/rtestutils"
	"github.com/cosi-project/runtime/pkg/safe"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/watch"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/siderolabs/omni/client/api/omni/specs"
	"github.com/siderolabs/omni/client/pkg/omni/resources/omni"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/omni/clusterserviceaccount"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/testutils"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/testutils/rmock"
)

func TestWatchController(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()

	fakeClusterWith := func(uid string) *fakeCluster {
		return &fakeCluster{
			clientset: k8sfake.NewClientset(),
			dynamic: dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
				map[schema.GroupVersionResource]string{clusterserviceaccount.ServiceAccountGVR: "ServiceAccountList"},
				serviceAccountCR("monitoring", "reader", uid, "cluster-viewer", "cluster-viewer"),
			),
			closed: make(chan struct{}),
		}
	}

	cluster, newCluster := fakeClusterWith("1"), fakeClusterWith("5")

	factory := newFakeClientFactory(cluster)

	testutils.WithRuntime(ctx, t, testutils.TestOptions{}, func(_ context.Context, testContext testutils.TestContext) {
		require.NoError(t, testContext.Runtime.RegisterQController(clusterserviceaccount.NewWatchController(factory)))
	}, func(ctx context.Context, testContext testutils.TestContext) {
		st := testContext.State

		clusterRes := rmock.Mock[*omni.Cluster](ctx, t, st)
		clusterID := clusterRes.Metadata().ID()

		lbStatus := omni.NewLoadBalancerStatus(clusterID)
		lbStatus.TypedSpec().Value.Healthy = true

		require.NoError(t, st.Create(ctx, lbStatus))

		readerID := clusterserviceaccount.ID(clusterID, "monitoring", "reader")

		// the access is off: nothing is watched
		time.Sleep(200 * time.Millisecond)
		rtestutils.AssertNoResource[*omni.ClusterServiceAccount](ctx, t, st, readerID)

		setAccess := func(enabled bool) {
			t.Helper()

			_, err := safe.StateUpdateWithConflicts(ctx, st, clusterRes.Metadata(), func(res *omni.Cluster) error {
				res.TypedSpec().Value.Features = &specs.ClusterSpec_Features{
					OmniApiAccess: &specs.ClusterSpec_OmniAPIAccess{
						Enabled:           enabled,
						AllowedNamespaces: []string{"monitoring"},
						AllowedRoles:      []string{"cluster-viewer"},
					},
				}

				return nil
			})
			require.NoError(t, err)
		}

		setAccess(true)

		rtestutils.AssertResources(ctx, t, st, []string{readerID}, func(res *omni.ClusterServiceAccount, assertion *assert.Assertions) {
			label, _ := res.Metadata().Labels().Get(omni.LabelCluster)
			assertion.Equal(clusterID, label)

			assertion.Equal("monitoring", res.TypedSpec().Value.Namespace)
			assertion.Equal("reader", res.TypedSpec().Value.Name)
			assertion.Equal("uid-1", res.TypedSpec().Value.Uid)
			assertion.Equal([]string{"cluster-viewer"}, res.TypedSpec().Value.Roles, "the roles are deduplicated")
		})

		assertWatching := func(expected bool) {
			t.Helper()

			rtestutils.AssertResources(ctx, t, st, []string{clusterID}, func(res *omni.ClusterServiceAccountWatchStatus, assertion *assert.Assertions) {
				assertion.Equal(expected, res.TypedSpec().Value.Watching)
				assertion.Empty(res.TypedSpec().Value.Error)
			})
		}

		assertWatching(true)

		// a new one
		_, err := cluster.dynamic.Resource(clusterserviceaccount.ServiceAccountGVR).Namespace("monitoring").
			Create(ctx, serviceAccountCR("monitoring", "writer", "2", "cluster-manager"), metav1.CreateOptions{})
		require.NoError(t, err)

		writerID := clusterserviceaccount.ID(clusterID, "monitoring", "writer")

		rtestutils.AssertResources(ctx, t, st, []string{writerID}, func(res *omni.ClusterServiceAccount, assertion *assert.Assertions) {
			assertion.Equal([]string{"cluster-manager"}, res.TypedSpec().Value.Roles)
		})

		// removed in the cluster
		require.NoError(t, cluster.dynamic.Resource(clusterserviceaccount.ServiceAccountGVR).Namespace("monitoring").Delete(ctx, "writer", metav1.DeleteOptions{}))

		rtestutils.AssertNoResource[*omni.ClusterServiceAccount](ctx, t, st, writerID)
		rtestutils.AssertResources(ctx, t, st, []string{readerID}, func(*omni.ClusterServiceAccount, *assert.Assertions) {})

		// another controller still uses the service account: it is created again only after that controller is done with it
		const finalizer = "test"

		readerMD := omni.NewClusterServiceAccount(readerID).Metadata()

		require.NoError(t, st.AddFinalizer(ctx, readerMD, finalizer))
		require.NoError(t, cluster.dynamic.Resource(clusterserviceaccount.ServiceAccountGVR).Namespace("monitoring").Delete(ctx, "reader", metav1.DeleteOptions{}))

		rtestutils.AssertResources(ctx, t, st, []string{readerID}, func(res *omni.ClusterServiceAccount, assertion *assert.Assertions) {
			assertion.Equal(resource.PhaseTearingDown, res.Metadata().Phase())
		})

		_, err = cluster.dynamic.Resource(clusterserviceaccount.ServiceAccountGVR).Namespace("monitoring").
			Create(ctx, serviceAccountCR("monitoring", "reader", "3", "cluster-viewer"), metav1.CreateOptions{})
		require.NoError(t, err)

		require.NoError(t, st.RemoveFinalizer(ctx, readerMD, finalizer))

		rtestutils.AssertResources(ctx, t, st, []string{readerID}, func(res *omni.ClusterServiceAccount, assertion *assert.Assertions) {
			assertion.Equal("uid-3", res.TypedSpec().Value.Uid)
			assertion.Equal(resource.PhaseRunning, res.Metadata().Phase())
		})

		// deleted and created again before Omni noticed: the old one is still removed, to revoke its keys
		require.NoError(t, st.AddFinalizer(ctx, readerMD, finalizer))

		_, err = cluster.dynamic.Resource(clusterserviceaccount.ServiceAccountGVR).Namespace("monitoring").
			Update(ctx, serviceAccountCR("monitoring", "reader", "4", "cluster-viewer"), metav1.UpdateOptions{})
		require.NoError(t, err)

		rtestutils.AssertResources(ctx, t, st, []string{readerID}, func(res *omni.ClusterServiceAccount, assertion *assert.Assertions) {
			assertion.Equal(resource.PhaseTearingDown, res.Metadata().Phase())
			assertion.Equal("uid-3", res.TypedSpec().Value.Uid)
		})

		require.NoError(t, st.RemoveFinalizer(ctx, readerMD, finalizer))

		rtestutils.AssertResources(ctx, t, st, []string{readerID}, func(res *omni.ClusterServiceAccount, assertion *assert.Assertions) {
			assertion.Equal(resource.PhaseRunning, res.Metadata().Phase())
			assertion.Equal("uid-4", res.TypedSpec().Value.Uid)
		})

		// the client is closed, e.g., the credentials were rotated: the watch is restarted with a new one
		factory.cluster.Store(newCluster)
		close(cluster.closed)

		_, err = safe.StateUpdateWithConflicts(ctx, st, lbStatus.Metadata(), func(res *omni.LoadBalancerStatus) error {
			res.Metadata().Annotations().Set("touched", "true")

			return nil
		})
		require.NoError(t, err)

		rtestutils.AssertResources(ctx, t, st, []string{readerID}, func(res *omni.ClusterServiceAccount, assertion *assert.Assertions) {
			assertion.Equal("uid-5", res.TypedSpec().Value.Uid, "it comes from the new client")
		})
		assertWatching(true)

		// the resources are kept while the cluster is unreachable
		setHealthy := func(healthy bool) {
			t.Helper()

			_, updateErr := safe.StateUpdateWithConflicts(ctx, st, lbStatus.Metadata(), func(res *omni.LoadBalancerStatus) error {
				res.TypedSpec().Value.Healthy = healthy

				return nil
			})
			require.NoError(t, updateErr)
		}

		setHealthy(false)
		assertWatching(false)
		rtestutils.AssertResources(ctx, t, st, []string{readerID}, func(res *omni.ClusterServiceAccount, assertion *assert.Assertions) {
			assertion.Equal(resource.PhaseRunning, res.Metadata().Phase())
		})

		setHealthy(true)
		assertWatching(true)

		// the access is turned off: all service accounts of the cluster are removed
		setAccess(false)

		rtestutils.AssertNoResource[*omni.ClusterServiceAccount](ctx, t, st, readerID)
		rtestutils.AssertNoResource[*omni.ClusterServiceAccountWatchStatus](ctx, t, st, clusterID)

		// the cluster is removed
		setAccess(true)
		rtestutils.AssertResources(ctx, t, st, []string{readerID}, func(*omni.ClusterServiceAccount, *assert.Assertions) {})

		rtestutils.Destroy[*omni.Cluster](ctx, t, st, []string{clusterID})

		rtestutils.AssertNoResource[*omni.ClusterServiceAccount](ctx, t, st, readerID)
		rtestutils.AssertNoResource[*omni.ClusterServiceAccountWatchStatus](ctx, t, st, clusterID)
	})
}

// TestWatchFailures checks that the watch is restarted when it stops working, but not because of the errors before it started to work.
func TestWatchFailures(t *testing.T) {
	t.Parallel()

	t.Run("before it works", func(t *testing.T) {
		t.Parallel()

		testWatchFailures(t, true)
	})

	t.Run("after it worked", func(t *testing.T) {
		t.Parallel()

		testWatchFailures(t, false)
	})
}

// testWatchFailures uses a new watch for each case, as the informer waits longer after each failure.
func testWatchFailures(t *testing.T, brokenFromStart bool) {
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Second)
	defer cancel()

	cluster := &fakeCluster{
		clientset: k8sfake.NewClientset(),
		dynamic: dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
			map[schema.GroupVersionResource]string{clusterserviceaccount.ServiceAccountGVR: "ServiceAccountList"},
		),
		closed: make(chan struct{}),
	}

	var (
		broken   atomic.Bool
		failures atomic.Int32
	)

	broken.Store(brokenFromStart)

	fakeWatch := watch.NewFake()

	cluster.dynamic.PrependReactor("list", "serviceaccounts", func(k8stesting.Action) (bool, runtime.Object, error) {
		if broken.Load() {
			failures.Add(1)

			return true, nil, errors.New("the watch is broken")
		}

		return false, nil, nil
	})
	cluster.dynamic.PrependWatchReactor("serviceaccounts", func(k8stesting.Action) (bool, watch.Interface, error) {
		if broken.Load() {
			failures.Add(1)

			return true, nil, errors.New("the watch is broken")
		}

		return true, fakeWatch, nil
	})

	factory := newFakeClientFactory(cluster)

	testutils.WithRuntime(ctx, t, testutils.TestOptions{}, func(_ context.Context, testContext testutils.TestContext) {
		require.NoError(t, testContext.Runtime.RegisterQController(clusterserviceaccount.NewWatchController(factory)))
	}, func(ctx context.Context, testContext testutils.TestContext) {
		st := testContext.State

		clusterRes := omni.NewCluster("talos-default")
		clusterRes.TypedSpec().Value.Features = &specs.ClusterSpec_Features{
			OmniApiAccess: &specs.ClusterSpec_OmniAPIAccess{
				Enabled:           true,
				AllowedNamespaces: []string{"monitoring"},
				AllowedRoles:      []string{"cluster-viewer"},
			},
		}

		lbStatus := omni.NewLoadBalancerStatus("talos-default")
		lbStatus.TypedSpec().Value.Healthy = true

		require.NoError(t, st.Create(ctx, lbStatus))
		require.NoError(t, st.Create(ctx, clusterRes))

		assertWatching := func(watching bool) {
			t.Helper()

			rtestutils.AssertResources(ctx, t, st, []string{"talos-default"}, func(res *omni.ClusterServiceAccountWatchStatus, assertion *assert.Assertions) {
				assertion.Equal(watching, res.TypedSpec().Value.Watching)
			})
		}

		touch := func() {
			t.Helper()

			_, err := safe.StateUpdateWithConflicts(ctx, st, lbStatus.Metadata(), func(res *omni.LoadBalancerStatus) error {
				res.Metadata().Annotations().Set("touched", time.Now().String())

				return nil
			})
			require.NoError(t, err)
		}

		if brokenFromStart {
			// the custom resource definition is not there yet
			assertWatching(false)
			require.Eventually(t, func() bool { return failures.Load() > 3 }, 30*time.Second, 50*time.Millisecond)
			broken.Store(false)
			assertWatching(true)

			touch()
			time.Sleep(300 * time.Millisecond)
			require.EqualValues(t, 1, factory.calls.Load(), "a watch which works is not restarted")

			return
		}

		assertWatching(true)
		broken.Store(true)
		fakeWatch.Stop()

		// the events of the cluster don't hide the failures
		require.Eventually(t, func() bool {
			touch()

			return factory.calls.Load() > 1
		}, 30*time.Second, 50*time.Millisecond, "the watch is restarted")
		assertWatching(false)
	})
}

// TestWatcherBroken checks that also a watch which never worked is replaced: it may use a client with outdated credentials.
func TestWatcherBroken(t *testing.T) {
	t.Parallel()

	client := &fakeCluster{closed: make(chan struct{})}

	assert.False(t, clusterserviceaccount.WatcherBroken(client, time.Second, false, 10), "the custom resource definition is not applied yet")
	assert.True(t, clusterserviceaccount.WatcherBroken(client, clusterserviceaccount.WatchCheckInterval, false, 1), "it doesn't work for too long")
	assert.False(t, clusterserviceaccount.WatcherBroken(client, clusterserviceaccount.WatchCheckInterval, false, 0), "it is just slow")
	assert.False(t, clusterserviceaccount.WatcherBroken(client, 24*time.Hour, true, 1), "it reconnected")

	close(client.closed)

	assert.True(t, clusterserviceaccount.WatcherBroken(client, time.Second, false, 0), "the client is closed")
}

// TestWatchAutoscaledCluster checks that the service accounts are watched for the cluster autoscaler, even when the feature is off.
func TestWatchAutoscaledCluster(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()

	cluster := &fakeCluster{
		clientset: k8sfake.NewClientset(),
		dynamic: dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
			map[schema.GroupVersionResource]string{clusterserviceaccount.ServiceAccountGVR: "ServiceAccountList"},
			serviceAccountCR("kube-system", "omni-cluster-autoscaler", "1", "cluster-autoscaler"),
		),
		closed: make(chan struct{}),
	}

	testutils.WithRuntime(ctx, t, testutils.TestOptions{}, func(_ context.Context, testContext testutils.TestContext) {
		factory := newFakeClientFactory(cluster)

		require.NoError(t, testContext.Runtime.RegisterQController(clusterserviceaccount.NewWatchController(factory)))
		require.NoError(t, testContext.Runtime.RegisterQController(clusterserviceaccount.NewController(factory, clusterserviceaccount.Options{Endpoint: endpoint})))
	}, func(ctx context.Context, testContext testutils.TestContext) {
		const clusterID = "talos-default"

		st := testContext.State

		lbStatus := omni.NewLoadBalancerStatus(clusterID)
		lbStatus.TypedSpec().Value.Healthy = true

		require.NoError(t, st.Create(ctx, lbStatus))
		require.NoError(t, st.Create(ctx, omni.NewCluster(clusterID)))

		machineSet := omni.NewMachineSet(omni.WorkersResourceID(clusterID))
		machineSet.Metadata().Labels().Set(omni.LabelCluster, clusterID)
		machineSet.Metadata().Labels().Set(omni.LabelWorkerRole, "")
		machineSet.TypedSpec().Value.MachineAllocation = &specs.MachineSetSpec_MachineAllocation{
			Name:           "auto",
			AllocationType: specs.MachineSetSpec_MachineAllocation_Auto,
			Autoscaling:    &specs.MachineSetSpec_MachineAllocation_Autoscaling{MinCount: 1, MaxCount: 3},
		}

		require.NoError(t, st.Create(ctx, machineSet))

		id := clusterserviceaccount.ID(clusterID, "kube-system", "omni-cluster-autoscaler")

		rtestutils.AssertResources(ctx, t, st, []string{id}, func(res *omni.ClusterServiceAccountStatus, assertion *assert.Assertions) {
			assertion.Empty(res.TypedSpec().Value.Error)
			assertion.NotEmpty(res.TypedSpec().Value.PublicKeyId)
		})

		rtestutils.Destroy[*omni.MachineSet](ctx, t, st, []string{machineSet.Metadata().ID()})

		rtestutils.AssertNoResource[*omni.ClusterServiceAccount](ctx, t, st, id)
		rtestutils.AssertNoResource[*omni.ClusterServiceAccountWatchStatus](ctx, t, st, clusterID)
	})
}
