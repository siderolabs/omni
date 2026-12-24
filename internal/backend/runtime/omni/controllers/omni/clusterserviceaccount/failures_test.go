// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package clusterserviceaccount_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cosi-project/runtime/pkg/resource/rtestutils"
	"github.com/cosi-project/runtime/pkg/safe"
	"github.com/cosi-project/runtime/pkg/state"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8s "k8s.io/client-go/kubernetes"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
	k8stesting "k8s.io/client-go/testing"

	"github.com/siderolabs/omni/client/api/omni/specs"
	"github.com/siderolabs/omni/client/pkg/access"
	authres "github.com/siderolabs/omni/client/pkg/omni/resources/auth"
	"github.com/siderolabs/omni/client/pkg/omni/resources/omni"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/omni/clusterserviceaccount"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/testutils"
)

const testClusterID = "talos-default"

var readerID = clusterserviceaccount.ID(testClusterID, "monitoring", "reader")

func newFakeCluster() *fakeCluster {
	return &fakeCluster{
		clientset: k8sfake.NewClientset(),
		dynamic: dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
			map[schema.GroupVersionResource]string{clusterserviceaccount.ServiceAccountGVR: "ServiceAccountList"},
			serviceAccountCR("monitoring", "reader", "1", "cluster-viewer"),
		),
	}
}

func createCluster(ctx context.Context, t *testing.T, st state.State, clusterID string, namespaces ...string) {
	t.Helper()

	res := omni.NewCluster(clusterID)
	res.TypedSpec().Value.Features = &specs.ClusterSpec_Features{
		OmniApiAccess: &specs.ClusterSpec_OmniAPIAccess{
			Enabled:           true,
			AllowedNamespaces: namespaces,
			AllowedRoles:      []string{"cluster-viewer"},
		},
	}

	require.NoError(t, st.Create(ctx, res))
}

func allowNamespace(ctx context.Context, t *testing.T, st state.State, namespace string) {
	t.Helper()

	_, err := safe.StateUpdateWithConflicts(ctx, st, omni.NewCluster(testClusterID).Metadata(), func(res *omni.Cluster) error {
		res.TypedSpec().Value.Features.OmniApiAccess.AllowedNamespaces = []string{namespace}

		return nil
	})
	require.NoError(t, err)
}

func createRequest(ctx context.Context, t *testing.T, st state.State, clusterID, name string) {
	t.Helper()

	res := omni.NewClusterServiceAccount(clusterserviceaccount.ID(clusterID, "monitoring", name))
	res.Metadata().Labels().Set(omni.LabelCluster, clusterID)
	res.TypedSpec().Value.Namespace = "monitoring"
	res.TypedSpec().Value.Name = name
	res.TypedSpec().Value.Uid = "uid-1"
	res.TypedSpec().Value.Roles = []string{"cluster-viewer"}

	require.NoError(t, st.Create(ctx, res))
}

func publicKeyIDs(ctx context.Context, t *testing.T, st state.State) []string {
	t.Helper()

	keys, err := safe.StateListAll[*authres.PublicKey](ctx, st)
	require.NoError(t, err)

	ids := make([]string, 0, keys.Len())
	for key := range keys.All() {
		ids = append(ids, key.Metadata().ID())
	}

	return ids
}

func secretKeyID(ctx context.Context, t *testing.T, cluster *fakeCluster) string {
	t.Helper()

	secret, err := cluster.clientset.CoreV1().Secrets("monitoring").Get(ctx, "reader", metav1.GetOptions{})
	require.NoError(t, err)

	return secret.Annotations[clusterserviceaccount.PublicKeyIDAnnotation]
}

func withController(t *testing.T, factory clusterserviceaccount.ClientFactory, test func(ctx context.Context, st state.State)) {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()

	testutils.WithRuntime(ctx, t, testutils.TestOptions{}, func(_ context.Context, testContext testutils.TestContext) {
		require.NoError(t, testContext.Runtime.RegisterQController(clusterserviceaccount.NewController(factory, clusterserviceaccount.Options{Endpoint: endpoint})))
	}, func(ctx context.Context, testContext testutils.TestContext) {
		test(ctx, testContext.State)
	})
}

func assertKey(ctx context.Context, t *testing.T, st state.State, keyID string) {
	t.Helper()

	rtestutils.AssertResources(ctx, t, st, []string{readerID}, func(res *omni.ClusterServiceAccountStatus, assertion *assert.Assertions) {
		assertion.Empty(res.TypedSpec().Value.Error)
		assertion.Equal(keyID, res.TypedSpec().Value.PublicKeyId)
	})

	assert.Equal(t, []string{keyID}, publicKeyIDs(ctx, t, st))
}

// TestKeyKeptAfterFailure checks that a key which is already in the Secret is not replaced when a later step fails:
// the workload may be using it.
func TestKeyKeptAfterFailure(t *testing.T) {
	t.Parallel()

	cluster := newFakeCluster()

	var (
		failing  atomic.Bool
		attempts atomic.Int32
	)

	cluster.dynamic.PrependReactor("patch", "serviceaccounts", func(k8stesting.Action) (bool, runtime.Object, error) {
		if !failing.Load() {
			return false, nil, nil
		}

		attempts.Add(1)

		return true, nil, errors.New("the status can't be updated")
	})

	withController(t, newFakeClientFactory(cluster), func(ctx context.Context, st state.State) {
		// rejected first, so that the message has to be removed from the status later
		createCluster(ctx, t, st, testClusterID, "other")
		setReachable(ctx, t, st, testClusterID, true)
		createRequest(ctx, t, st, testClusterID, "reader")

		rtestutils.AssertResources(ctx, t, st, []string{readerID}, func(res *omni.ClusterServiceAccountStatus, assertion *assert.Assertions) {
			assertion.NotEmpty(res.TypedSpec().Value.Error)
		})

		failing.Store(true)
		allowNamespace(ctx, t, st, "monitoring")

		require.Eventually(t, func() bool { return attempts.Load() >= 1 }, 10*time.Second, time.Millisecond)

		keyID := secretKeyID(ctx, t, cluster)
		require.NotEmpty(t, keyID)

		require.Eventually(t, func() bool { return attempts.Load() >= 4 }, 20*time.Second, 10*time.Millisecond)
		assert.Equal(t, keyID, secretKeyID(ctx, t, cluster))

		failing.Store(false)

		assertKey(ctx, t, st, keyID)
	})
}

// TestSecretWriteFailure checks the keys when the write of the Secret fails, or only looks like it failed.
func TestSecretWriteFailure(t *testing.T) {
	t.Parallel()

	t.Run("written", func(t *testing.T) {
		t.Parallel()

		cluster := newFakeCluster()

		var writtenKeyID atomic.Pointer[string]

		cluster.clientset.PrependReactor("create", "secrets", func(action k8stesting.Action) (bool, runtime.Object, error) {
			createAction, ok := action.(k8stesting.CreateAction)
			if !ok || writtenKeyID.Load() != nil {
				return false, nil, nil
			}

			secret, ok := createAction.GetObject().(*corev1.Secret)
			if !ok {
				return false, nil, nil
			}

			if err := cluster.clientset.Tracker().Create(action.GetResource(), secret, action.GetNamespace()); err != nil {
				return true, nil, err
			}

			writtenKeyID.Store(new(secret.Annotations[clusterserviceaccount.PublicKeyIDAnnotation]))

			return true, nil, apierrors.NewTimeoutError("the response is lost", 1)
		})

		withController(t, newFakeClientFactory(cluster), func(ctx context.Context, st state.State) {
			createCluster(ctx, t, st, testClusterID, "monitoring")
			setReachable(ctx, t, st, testClusterID, true)
			createRequest(ctx, t, st, testClusterID, "reader")

			require.Eventually(t, func() bool { return writtenKeyID.Load() != nil }, 10*time.Second, 10*time.Millisecond)
			assertKey(ctx, t, st, *writtenKeyID.Load())
		})
	})

	t.Run("not written", func(t *testing.T) {
		t.Parallel()

		cluster := newFakeCluster()

		var (
			attempts atomic.Int32
			working  atomic.Bool
		)

		cluster.clientset.PrependReactor("create", "secrets", func(k8stesting.Action) (bool, runtime.Object, error) {
			if working.Load() {
				return false, nil, nil
			}

			attempts.Add(1)

			return true, nil, errors.New("denied by a webhook")
		})

		withController(t, newFakeClientFactory(cluster), func(ctx context.Context, st state.State) {
			createCluster(ctx, t, st, testClusterID, "monitoring")
			setReachable(ctx, t, st, testClusterID, true)
			createRequest(ctx, t, st, testClusterID, "reader")

			require.Eventually(t, func() bool { return attempts.Load() >= 4 }, 20*time.Second, 10*time.Millisecond)
			assert.LessOrEqual(t, len(publicKeyIDs(ctx, t, st)), 1, "the keys of the failed tries must not pile up")

			working.Store(true)

			require.EventuallyWithT(t, func(collect *assert.CollectT) {
				_, err := cluster.clientset.CoreV1().Secrets("monitoring").Get(ctx, "reader", metav1.GetOptions{})
				assert.NoError(collect, err)
			}, 20*time.Second, 50*time.Millisecond)

			assertKey(ctx, t, st, secretKeyID(ctx, t, cluster))
		})
	})
}

// TestUnreachableCluster checks that the controller doesn't call an unreachable cluster, and still revokes the access.
func TestUnreachableCluster(t *testing.T) {
	t.Parallel()

	cluster := newFakeCluster()
	factory := newFakeClientFactory(cluster)

	withController(t, factory, func(ctx context.Context, st state.State) {
		createCluster(ctx, t, st, testClusterID, "monitoring")
		setReachable(ctx, t, st, testClusterID, false)
		createRequest(ctx, t, st, testClusterID, "reader")

		time.Sleep(500 * time.Millisecond)
		assert.Zero(t, factory.calls.Load())

		setReachable(ctx, t, st, testClusterID, true)
		rtestutils.AssertResources(ctx, t, st, []string{readerID}, func(res *omni.ClusterServiceAccountStatus, assertion *assert.Assertions) {
			assertion.NotEmpty(res.TypedSpec().Value.PublicKeyId)
		})

		identityID := access.ParseServiceAccountFromName(clusterserviceaccount.ServiceAccountName(readerID)).FullID()
		rtestutils.AssertResources(ctx, t, st, []string{identityID}, func(*authres.Identity, *assert.Assertions) {})

		setReachable(ctx, t, st, testClusterID, false)
		time.Sleep(200 * time.Millisecond)

		calls := factory.calls.Load()

		allowNamespace(ctx, t, st, "other")
		rtestutils.AssertNoResource[*authres.Identity](ctx, t, st, identityID)
		assert.Empty(t, publicKeyIDs(ctx, t, st))
		assert.Equal(t, calls, factory.calls.Load())

		// the rest is done when the cluster is back
		setReachable(ctx, t, st, testClusterID, true)
		rtestutils.AssertResources(ctx, t, st, []string{readerID}, func(res *omni.ClusterServiceAccountStatus, assertion *assert.Assertions) {
			assertion.Contains(res.TypedSpec().Value.Error, "not allowed")
			assertion.Empty(res.TypedSpec().Value.PublicKeyId)
		})

		_, err := cluster.clientset.CoreV1().Secrets("monitoring").Get(ctx, "reader", metav1.GetOptions{})
		assert.True(t, apierrors.IsNotFound(err), "%v", err)
	})
}

type hangingCluster struct {
	*fakeCluster

	hangingClientset k8s.Interface
}

func (c *hangingCluster) Clientset() k8s.Interface { return c.hangingClientset } //nolint:ireturn

type clientFactoryFunc func(clusterID string) clusterserviceaccount.ClusterClient

func (f clientFactoryFunc) GetClient(_ context.Context, clusterID string) (clusterserviceaccount.ClusterClient, error) { //nolint:ireturn
	return f(clusterID), nil
}

// TestHangingCluster checks that a cluster which accepts the connections but never answers doesn't block the other clusters.
func TestHangingCluster(t *testing.T) {
	t.Parallel()

	const hangingID = "hanging"

	var requests atomic.Int32

	done := make(chan struct{})

	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		requests.Add(1)

		select {
		case <-r.Context().Done():
		case <-done:
		}
	}))

	t.Cleanup(func() {
		close(done)
		server.Close()
	})

	clientset, err := k8s.NewForConfig(&rest.Config{Host: server.URL})
	require.NoError(t, err)

	hanging := &hangingCluster{fakeCluster: newFakeCluster(), hangingClientset: clientset}
	working := newFakeCluster()

	withController(t, clientFactoryFunc(func(clusterID string) clusterserviceaccount.ClusterClient {
		if clusterID == hangingID {
			return hanging
		}

		return working
	}), func(ctx context.Context, st state.State) {
		createCluster(ctx, t, st, hangingID, "monitoring")
		setReachable(ctx, t, st, hangingID, true)

		// one for each worker of the controller
		for i := range 4 {
			createRequest(ctx, t, st, hangingID, fmt.Sprintf("reader-%d", i))
		}

		require.Eventually(t, func() bool { return requests.Load() >= 4 }, 10*time.Second, 10*time.Millisecond)

		createCluster(ctx, t, st, testClusterID, "monitoring")
		setReachable(ctx, t, st, testClusterID, true)
		createRequest(ctx, t, st, testClusterID, "reader")

		rtestutils.AssertResources(ctx, t, st, []string{readerID}, func(res *omni.ClusterServiceAccountStatus, assertion *assert.Assertions) {
			assertion.NotEmpty(res.TypedSpec().Value.PublicKeyId)
		})
	})
}

// TestEarlyRotation checks that a key replaced before its rotation doesn't shorten the life of the keys replaced before it.
func TestEarlyRotation(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()

	cluster := newFakeCluster()
	cl := &clock{now: time.Now()}

	testutils.WithRuntime(ctx, t, testutils.TestOptions{}, func(_ context.Context, testContext testutils.TestContext) {
		require.NoError(t, testContext.Runtime.RegisterQController(clusterserviceaccount.NewController(newFakeClientFactory(cluster),
			clusterserviceaccount.Options{Endpoint: endpoint, Now: cl.Now})))
	}, func(ctx context.Context, testContext testutils.TestContext) {
		st := testContext.State

		createCluster(ctx, t, st, testClusterID, "monitoring")
		setReachable(ctx, t, st, testClusterID, true)
		createRequest(ctx, t, st, testClusterID, "reader")

		// advance moves the clock and triggers a reconcile
		advance := func(d time.Duration) {
			t.Helper()

			cl.Advance(d)

			_, err := safe.StateUpdateWithConflicts(ctx, st, omni.NewClusterServiceAccount(readerID).Metadata(), func(res *omni.ClusterServiceAccount) error {
				res.Metadata().Annotations().Set("now", cl.Now().String())

				return nil
			})
			require.NoError(t, err)
		}

		// assertKeys waits for the previous keys, checks that all keys are valid, and returns the current key
		assertKeys := func(oldKeyID string, previous ...string) string {
			t.Helper()

			var keyID string

			rtestutils.AssertResources(ctx, t, st, []string{readerID}, func(res *omni.ClusterServiceAccountStatus, assertion *assert.Assertions) {
				keyID = res.TypedSpec().Value.PublicKeyId

				assertion.NotEmpty(keyID)
				assertion.NotEqual(oldKeyID, keyID)
				assertion.ElementsMatch(previous, previousKeyIDs(res))
			})

			assert.ElementsMatch(t, append([]string{keyID}, previous...), publicKeyIDs(ctx, t, st))

			return keyID
		}

		first := assertKeys("")

		advance(clusterserviceaccount.KeyRotationInterval)

		second := assertKeys(first, first)

		// the Secret is removed right after the rotation: the first key was replaced only an hour ago
		require.NoError(t, cluster.clientset.CoreV1().Secrets("monitoring").Delete(ctx, "reader", metav1.DeleteOptions{}))
		advance(time.Hour)

		third := assertKeys(second, first, second)

		// each key is revoked a rotation interval after it was replaced, not with the next rotation
		advance(clusterserviceaccount.KeyRotationInterval - time.Hour)
		assert.Equal(t, third, assertKeys("", second))

		advance(time.Hour)
		assertKeys(third, third)
	})
}
