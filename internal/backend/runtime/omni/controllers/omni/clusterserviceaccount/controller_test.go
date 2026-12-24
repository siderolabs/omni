// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package clusterserviceaccount_test

import (
	"context"
	"errors"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cosi-project/runtime/pkg/resource"
	"github.com/cosi-project/runtime/pkg/resource/rtestutils"
	"github.com/cosi-project/runtime/pkg/safe"
	"github.com/cosi-project/runtime/pkg/state"
	"github.com/siderolabs/go-api-signature/pkg/serviceaccount"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	k8stypes "k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8s "k8s.io/client-go/kubernetes"
	k8sfake "k8s.io/client-go/kubernetes/fake"

	"github.com/siderolabs/omni/client/api/omni/specs"
	"github.com/siderolabs/omni/client/pkg/access"
	"github.com/siderolabs/omni/client/pkg/client/incluster"
	authres "github.com/siderolabs/omni/client/pkg/omni/resources/auth"
	"github.com/siderolabs/omni/client/pkg/omni/resources/omni"
	omnictrl "github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/omni"
	authctrl "github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/omni/auth"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/omni/clusterserviceaccount"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/testutils"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/testutils/rmock"
	"github.com/siderolabs/omni/internal/pkg/authz"
)

const endpoint = "https://omni.example.org"

type fakeCluster struct {
	clientset *k8sfake.Clientset
	dynamic   *dynamicfake.FakeDynamicClient
	closed    chan struct{}
}

func (c *fakeCluster) Clientset() k8s.Interface { return c.clientset } //nolint:ireturn

func (c *fakeCluster) Dynamic() dynamic.Interface { return c.dynamic } //nolint:ireturn

func (c *fakeCluster) Wait() <-chan struct{} { return c.closed }

type fakeClientFactory struct {
	cluster     atomic.Pointer[fakeCluster]
	unavailable atomic.Bool
	calls       atomic.Int32
}

func newFakeClientFactory(cluster *fakeCluster) *fakeClientFactory {
	factory := &fakeClientFactory{}
	factory.cluster.Store(cluster)

	return factory
}

func (f *fakeClientFactory) GetClient(context.Context, string) (clusterserviceaccount.ClusterClient, error) { //nolint:ireturn
	f.calls.Add(1)

	if f.unavailable.Load() {
		return nil, errors.New("the cluster is not available")
	}

	return f.cluster.Load(), nil
}

type clock struct {
	now time.Time
	mu  sync.Mutex
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.now
}

func (c *clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.now = c.now.Add(d)
}

func serviceAccountCR(namespace, name, uid string, roles ...string) *unstructured.Unstructured {
	u := &unstructured.Unstructured{}
	u.SetAPIVersion(clusterserviceaccount.ServiceAccountGVR.GroupVersion().String())
	u.SetKind("ServiceAccount")
	u.SetNamespace(namespace)
	u.SetName(name)
	u.SetUID(k8stypes.UID("uid-" + uid))

	rolesAny := make([]any, 0, len(roles))
	for _, role := range roles {
		rolesAny = append(rolesAny, role)
	}

	u.Object["spec"] = map[string]any{"roles": rolesAny}

	return u
}

func previousKeyIDs(res *omni.ClusterServiceAccountStatus) []string {
	ids := make([]string, 0, len(res.TypedSpec().Value.PreviousKeys))
	for _, key := range res.TypedSpec().Value.PreviousKeys {
		ids = append(ids, key.PublicKeyId)
	}

	return ids
}

func setReachable(ctx context.Context, t *testing.T, st state.State, clusterID string, reachable bool) {
	t.Helper()

	lbStatus := omni.NewLoadBalancerStatus(clusterID)
	lbStatus.TypedSpec().Value.Healthy = reachable

	err := st.Create(ctx, lbStatus)
	if state.IsConflictError(err) {
		_, err = safe.StateUpdateWithConflicts(ctx, st, lbStatus.Metadata(), func(res *omni.LoadBalancerStatus) error {
			res.TypedSpec().Value.Healthy = reachable

			return nil
		})
	}

	require.NoError(t, err)
}

func TestClusterServiceAccountController(t *testing.T) { //nolint:maintidx
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()

	cl := &clock{now: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}

	cluster := &fakeCluster{
		clientset: k8sfake.NewClientset(),
		dynamic: dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
			map[schema.GroupVersionResource]string{clusterserviceaccount.ServiceAccountGVR: "ServiceAccountList"},
			serviceAccountCR("monitoring", "reader", "1", "cluster-viewer"),
			serviceAccountCR("other", "reader", "2", "cluster-viewer"),
		),
	}

	testutils.WithRuntime(ctx, t, testutils.TestOptions{}, func(_ context.Context, testContext testutils.TestContext) {
		require.NoError(t, testContext.Runtime.RegisterQController(clusterserviceaccount.NewController(newFakeClientFactory(cluster),
			clusterserviceaccount.Options{Endpoint: endpoint, Now: cl.Now})))

		// they keep finalizers on the identities and the keys
		require.NoError(t, testContext.Runtime.RegisterQController(omnictrl.NewServiceAccountStatusController()))
		require.NoError(t, testContext.Runtime.RegisterController(authctrl.NewIdentityCleanupController()))
		require.NoError(t, testContext.Runtime.RegisterController(authctrl.NewPublicKeyCleanupController()))
	}, func(ctx context.Context, testContext testutils.TestContext) {
		st := testContext.State

		clusterRes := rmock.Mock[*omni.Cluster](ctx, t, st)
		clusterID := clusterRes.Metadata().ID()

		setReachable(ctx, t, st, clusterID, true)

		_, err := safe.StateUpdateWithConflicts(ctx, st, clusterRes.Metadata(), func(res *omni.Cluster) error {
			res.TypedSpec().Value.Features = &specs.ClusterSpec_Features{
				OmniApiAccess: &specs.ClusterSpec_OmniAPIAccess{
					Enabled:           true,
					AllowedNamespaces: []string{"monitoring"},
					AllowedRoles:      []string{"cluster-viewer"},
				},
			}

			return nil
		})
		require.NoError(t, err)

		allowedID := clusterserviceaccount.ID(clusterID, "monitoring", "reader")
		deniedID := clusterserviceaccount.ID(clusterID, "other", "reader")
		saName := clusterserviceaccount.ServiceAccountName(allowedID)
		identityID := access.ParseServiceAccountFromName(saName).FullID()

		for _, request := range []struct {
			id, namespace, uid string
		}{
			{allowedID, "monitoring", "uid-1"},
			{deniedID, "other", "uid-2"},
		} {
			res := omni.NewClusterServiceAccount(request.id)
			res.Metadata().Labels().Set(omni.LabelCluster, clusterID)
			res.TypedSpec().Value.Namespace = request.namespace
			res.TypedSpec().Value.Name = "reader"
			res.TypedSpec().Value.Uid = request.uid
			res.TypedSpec().Value.Roles = []string{"cluster-viewer"}

			require.NoError(t, st.Create(ctx, res))
		}

		var firstKeyID string

		rtestutils.AssertResources(ctx, t, st, []string{allowedID}, func(res *omni.ClusterServiceAccountStatus, assertion *assert.Assertions) {
			assertion.Equal(saName, res.TypedSpec().Value.ServiceAccount)
			assertion.NotEmpty(res.TypedSpec().Value.PublicKeyId)
			assertion.Empty(res.TypedSpec().Value.Error)

			label, _ := res.Metadata().Labels().Get(omni.LabelCluster)
			assertion.Equal(clusterID, label)

			firstKeyID = res.TypedSpec().Value.PublicKeyId
		})

		// the Omni service account with the role bound only to the cluster
		identity, err := safe.StateGetByID[*authres.Identity](ctx, st, identityID)
		require.NoError(t, err)

		label, _ := identity.Metadata().Labels().Get(omni.LabelClusterServiceAccount)
		assert.Equal(t, allowedID, label)

		user, err := safe.StateGetByID[*authres.User](ctx, st, identity.TypedSpec().Value.UserId)
		require.NoError(t, err)
		assert.Equal(t, "None", user.TypedSpec().Value.Role)

		binding, err := safe.StateGetByID[*authres.RoleBinding](ctx, st, saName+"-cluster-viewer")
		require.NoError(t, err)
		assert.Equal(t, "cluster-viewer", binding.TypedSpec().Value.Role)
		assert.Equal(t, []string{clusterID}, binding.TypedSpec().Value.Scope.Clusters)
		assert.False(t, binding.TypedSpec().Value.Scope.Global)
		require.Len(t, binding.TypedSpec().Value.Subjects, 1)
		assert.Equal(t, saName, binding.TypedSpec().Value.Subjects[0].ServiceAccount)

		// the Secret with the key
		secret, err := cluster.clientset.CoreV1().Secrets("monitoring").Get(ctx, "reader", metav1.GetOptions{})
		require.NoError(t, err)

		// the Secret has a single config, like the Secret of a Talos service account
		require.Len(t, secret.Data, 1)

		cfg, err := incluster.Parse(secret.Data[incluster.ServiceAccountConfigKey])
		require.NoError(t, err)
		assert.Equal(t, endpoint, cfg.Endpoint)
		assert.False(t, cfg.InsecureSkipTLSVerify)

		assert.Equal(t, firstKeyID, secret.Annotations[clusterserviceaccount.PublicKeyIDAnnotation])

		require.Len(t, secret.OwnerReferences, 1)
		assert.Equal(t, "uid-1", string(secret.OwnerReferences[0].UID))
		assert.Equal(t, "ServiceAccount", secret.OwnerReferences[0].Kind)

		key, err := serviceaccount.Decode(cfg.ServiceAccountKey)
		require.NoError(t, err)
		assert.Equal(t, saName, key.Name)
		assert.Equal(t, firstKeyID, key.Key.Fingerprint())
		assert.True(t, key.Key.IsPrivate(), "the workload signs the requests with the private key")

		assertKeys := func(expected ...string) {
			t.Helper()

			assert.EventuallyWithT(t, func(collect *assert.CollectT) {
				keys, listErr := safe.StateListAll[*authres.PublicKey](ctx, st,
					state.WithLabelQuery(resource.LabelEqual(authres.LabelPublicKeyUserID, identity.TypedSpec().Value.UserId)))
				require.NoError(collect, listErr)

				ids := make([]string, 0, keys.Len())
				for k := range keys.All() {
					ids = append(ids, k.Metadata().ID())
				}

				assert.ElementsMatch(collect, expected, ids)
			}, 5*time.Second, 50*time.Millisecond)
		}

		assertKeys(firstKeyID)

		// the users can't change or remove the resources of the service account
		publicKey, err := safe.StateGetByID[*authres.PublicKey](ctx, st, firstKeyID)
		require.NoError(t, err)

		for _, res := range []resource.Resource{identity, user, binding, publicKey} {
			assert.Equal(t, clusterserviceaccount.ControllerName, res.Metadata().Owner())

			_, err = st.Teardown(ctx, res.Metadata())
			assert.True(t, state.IsOwnerConflictError(err), "%s: %v", res.Metadata(), err)
		}

		// the denied one
		rtestutils.AssertResources(ctx, t, st, []string{deniedID}, func(res *omni.ClusterServiceAccountStatus, assertion *assert.Assertions) {
			assertion.Empty(res.TypedSpec().Value.ServiceAccount)
			assertion.Contains(res.TypedSpec().Value.Error, `not allowed in the namespace "other"`)
		})

		cr, err := cluster.dynamic.Resource(clusterserviceaccount.ServiceAccountGVR).Namespace("other").Get(ctx, "reader", metav1.GetOptions{})
		require.NoError(t, err)

		message, _, _ := unstructured.NestedString(cr.Object, "status", "message") //nolint:errcheck
		assert.Contains(t, message, `not allowed in the namespace "other"`)

		_, err = safe.StateGetByID[*authres.Identity](ctx, st, access.ParseServiceAccountFromName(clusterserviceaccount.ServiceAccountName(deniedID)).FullID())
		require.True(t, state.IsNotFoundError(err))

		_, err = cluster.clientset.CoreV1().Secrets("other").Get(ctx, "reader", metav1.GetOptions{})
		require.True(t, apierrors.IsNotFound(err))

		touches := 0

		// touch triggers a reconcile, the controller requeues the rotation in the real time
		touch := func(id string) {
			t.Helper()

			touches++

			_, touchErr := safe.StateUpdateWithConflicts(ctx, st, omni.NewClusterServiceAccount(id).Metadata(), func(res *omni.ClusterServiceAccount) error {
				res.Metadata().Annotations().Set("touched", strconv.Itoa(touches))

				return nil
			})
			require.NoError(t, touchErr)
		}

		// the key is rotated, the previous key stays valid
		cl.Advance(clusterserviceaccount.KeyRotationInterval + time.Minute)
		touch(allowedID)

		var secondKeyID string

		rtestutils.AssertResources(ctx, t, st, []string{allowedID}, func(res *omni.ClusterServiceAccountStatus, assertion *assert.Assertions) {
			assertion.NotEqual(firstKeyID, res.TypedSpec().Value.PublicKeyId)
			assertion.Equal([]string{firstKeyID}, previousKeyIDs(res))

			secondKeyID = res.TypedSpec().Value.PublicKeyId
		})

		assertKeys(firstKeyID, secondKeyID)

		secret, err = cluster.clientset.CoreV1().Secrets("monitoring").Get(ctx, "reader", metav1.GetOptions{})
		require.NoError(t, err)
		assert.Equal(t, secondKeyID, secret.Annotations[clusterserviceaccount.PublicKeyIDAnnotation])

		// the next rotation revokes the first key
		cl.Advance(clusterserviceaccount.KeyRotationInterval + time.Minute)
		touch(allowedID)

		var thirdKeyID string

		rtestutils.AssertResources(ctx, t, st, []string{allowedID}, func(res *omni.ClusterServiceAccountStatus, assertion *assert.Assertions) {
			assertion.NotEqual(secondKeyID, res.TypedSpec().Value.PublicKeyId)
			assertion.Equal([]string{secondKeyID}, previousKeyIDs(res))

			thirdKeyID = res.TypedSpec().Value.PublicKeyId
		})

		assertKeys(secondKeyID, thirdKeyID)

		// a lost Secret is written again with a new key
		require.NoError(t, cluster.clientset.CoreV1().Secrets("monitoring").Delete(ctx, "reader", metav1.DeleteOptions{}))
		touch(allowedID)

		rtestutils.AssertResources(ctx, t, st, []string{allowedID}, func(res *omni.ClusterServiceAccountStatus, assertion *assert.Assertions) {
			assertion.NotEqual(thirdKeyID, res.TypedSpec().Value.PublicKeyId)
		})

		// a lost key is replaced
		var lostKeyID string

		rtestutils.AssertResources(ctx, t, st, []string{allowedID}, func(res *omni.ClusterServiceAccountStatus, _ *assert.Assertions) {
			lostKeyID = res.TypedSpec().Value.PublicKeyId
		})

		// the controller destroys it when the other controllers remove their finalizers
		_, err = st.Teardown(ctx, authres.NewPublicKey(lostKeyID).Metadata(), state.WithTeardownOwner(clusterserviceaccount.ControllerName))
		require.NoError(t, err)

		rtestutils.AssertNoResource[*authres.PublicKey](ctx, t, st, lostKeyID)
		touch(allowedID)

		rtestutils.AssertResources(ctx, t, st, []string{allowedID}, func(res *omni.ClusterServiceAccountStatus, assertion *assert.Assertions) {
			assertion.NotEqual(lostKeyID, res.TypedSpec().Value.PublicKeyId)
		})

		secret, err = cluster.clientset.CoreV1().Secrets("monitoring").Get(ctx, "reader", metav1.GetOptions{})
		require.NoError(t, err)

		var fourthKeyID string

		rtestutils.AssertResources(ctx, t, st, []string{allowedID}, func(res *omni.ClusterServiceAccountStatus, _ *assert.Assertions) {
			fourthKeyID = res.TypedSpec().Value.PublicKeyId
		})

		// a Secret with an outdated config, e.g., written before the endpoint changed, gets a new key with the current config
		secret.Data = map[string][]byte{"endpoint": []byte("https://old.example.org")}

		_, err = cluster.clientset.CoreV1().Secrets("monitoring").Update(ctx, secret, metav1.UpdateOptions{})
		require.NoError(t, err)

		touch(allowedID)

		rtestutils.AssertResources(ctx, t, st, []string{allowedID}, func(res *omni.ClusterServiceAccountStatus, assertion *assert.Assertions) {
			assertion.NotEqual(fourthKeyID, res.TypedSpec().Value.PublicKeyId)
		})

		assert.EventuallyWithT(t, func(collect *assert.CollectT) {
			updated, getErr := cluster.clientset.CoreV1().Secrets("monitoring").Get(ctx, "reader", metav1.GetOptions{})
			if !assert.NoError(collect, getErr) {
				return
			}

			cfg, parseErr := incluster.Parse(updated.Data[incluster.ServiceAccountConfigKey])
			if !assert.NoError(collect, parseErr) {
				return
			}

			assert.Equal(collect, endpoint, cfg.Endpoint)
			assert.Len(collect, updated.Data, 1)
		}, 10*time.Second, 100*time.Millisecond)

		// the role is no longer allowed: the service account and the Secret are removed
		_, err = safe.StateUpdateWithConflicts(ctx, st, clusterRes.Metadata(), func(res *omni.Cluster) error {
			res.TypedSpec().Value.Features.OmniApiAccess.AllowedRoles = []string{"talos-upgrader"}

			return nil
		})
		require.NoError(t, err)

		rtestutils.AssertResources(ctx, t, st, []string{allowedID}, func(res *omni.ClusterServiceAccountStatus, assertion *assert.Assertions) {
			assertion.Empty(res.TypedSpec().Value.ServiceAccount)
			assertion.Contains(res.TypedSpec().Value.Error, "cluster-viewer are not allowed")
		})

		rtestutils.AssertNoResource[*authres.Identity](ctx, t, st, identityID)
		rtestutils.AssertNoResource[*authres.RoleBinding](ctx, t, st, saName+"-cluster-viewer")

		_, err = cluster.clientset.CoreV1().Secrets("monitoring").Get(ctx, "reader", metav1.GetOptions{})
		require.True(t, apierrors.IsNotFound(err))

		// allowed again, then removed
		_, err = safe.StateUpdateWithConflicts(ctx, st, clusterRes.Metadata(), func(res *omni.Cluster) error {
			res.TypedSpec().Value.Features.OmniApiAccess.AllowedRoles = []string{"cluster-viewer"}

			return nil
		})
		require.NoError(t, err)

		rtestutils.AssertResources(ctx, t, st, []string{identityID}, func(*authres.Identity, *assert.Assertions) {})

		rtestutils.Destroy[*omni.ClusterServiceAccount](ctx, t, st, []string{allowedID})

		rtestutils.AssertNoResource[*authres.Identity](ctx, t, st, identityID)
		rtestutils.AssertNoResource[*authres.RoleBinding](ctx, t, st, saName+"-cluster-viewer")
		rtestutils.AssertNoResource[*omni.ClusterServiceAccountStatus](ctx, t, st, allowedID)
	})
}

// TestCollision checks that the resources which were not created for the service account are never taken over or removed.
func TestCollision(t *testing.T) {
	t.Parallel()

	const clusterID = "talos-default"

	id := clusterserviceaccount.ID(clusterID, "monitoring", "reader")
	name := clusterserviceaccount.ServiceAccountName(id)

	// the same name, but for another ClusterServiceAccount
	otherAccount := authres.NewIdentity(access.ParseServiceAccountFromName(name).FullID())
	otherAccount.Metadata().Labels().Set(omni.LabelClusterServiceAccount, "other")

	userAccount := authres.NewIdentity(access.ParseServiceAccountFromName(name).FullID())
	userAccount.TypedSpec().Value.UserId = "user"

	// the label doesn't make it ours
	userBinding := authres.NewRoleBinding(name + "-cluster-viewer")
	userBinding.Metadata().Labels().Set(omni.LabelClusterServiceAccount, id)
	userBinding.TypedSpec().Value.Role = "admin"

	for _, tt := range []struct {
		existing resource.Resource
		name     string
		owner    string
	}{
		{name: "user service account", existing: userAccount},
		{name: "user role binding", existing: userBinding},
		{name: "hash collision", existing: otherAccount, owner: clusterserviceaccount.ControllerName},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()

			cluster := &fakeCluster{
				clientset: k8sfake.NewClientset(),
				dynamic: dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
					map[schema.GroupVersionResource]string{clusterserviceaccount.ServiceAccountGVR: "ServiceAccountList"},
					serviceAccountCR("monitoring", "reader", "1", "cluster-viewer"),
				),
			}

			testutils.WithRuntime(ctx, t, testutils.TestOptions{}, func(_ context.Context, testContext testutils.TestContext) {
				require.NoError(t, testContext.Runtime.RegisterQController(clusterserviceaccount.NewController(newFakeClientFactory(cluster),
					clusterserviceaccount.Options{Endpoint: endpoint})))

				// they keep finalizers on the identities, so the controller is notified when a removed identity is gone
				require.NoError(t, testContext.Runtime.RegisterQController(omnictrl.NewServiceAccountStatusController()))
				require.NoError(t, testContext.Runtime.RegisterController(authctrl.NewIdentityCleanupController()))
			}, func(ctx context.Context, testContext testutils.TestContext) {
				st := testContext.State

				require.NoError(t, st.Create(ctx, tt.existing, state.WithCreateOwner(tt.owner)))

				before, err := st.Get(ctx, tt.existing.Metadata())
				require.NoError(t, err)

				clusterRes := omni.NewCluster(clusterID)
				clusterRes.TypedSpec().Value.Features = &specs.ClusterSpec_Features{
					OmniApiAccess: &specs.ClusterSpec_OmniAPIAccess{
						Enabled:           true,
						AllowedNamespaces: []string{"monitoring"},
						AllowedRoles:      []string{"cluster-viewer"},
					},
				}
				require.NoError(t, st.Create(ctx, clusterRes))
				setReachable(ctx, t, st, clusterID, true)

				identityEvents := make(chan state.Event)

				require.NoError(t, st.WatchKind(ctx, authres.NewIdentity("").Metadata(), identityEvents))

				request := omni.NewClusterServiceAccount(id)
				request.Metadata().Labels().Set(omni.LabelCluster, clusterID)
				request.TypedSpec().Value.Namespace = "monitoring"
				request.TypedSpec().Value.Name = "reader"
				request.TypedSpec().Value.Roles = []string{"cluster-viewer"}
				require.NoError(t, st.Create(ctx, request))

				rtestutils.AssertResources(ctx, t, st, []string{id}, func(res *omni.ClusterServiceAccountStatus, assertion *assert.Assertions) {
					assertion.Empty(res.TypedSpec().Value.ServiceAccount)
					assertion.Contains(res.TypedSpec().Value.Error, "already exists")
				})

				cr, err := cluster.dynamic.Resource(clusterserviceaccount.ServiceAccountGVR).Namespace("monitoring").Get(ctx, "reader", metav1.GetOptions{})
				require.NoError(t, err)

				message, _, _ := unstructured.NestedString(cr.Object, "status", "message") //nolint:errcheck
				assert.Contains(t, message, "already exists")

				_, err = cluster.clientset.CoreV1().Secrets("monitoring").Get(ctx, "reader", metav1.GetOptions{})
				assert.True(t, apierrors.IsNotFound(err))

				// nothing is created for a rejected service account: removing it would trigger the controller again, in a loop
				created := 0

				for timeout := time.After(time.Second); timeout != nil; {
					select {
					case event := <-identityEvents:
						if event.Type == state.Created {
							created++
						}
					case <-timeout:
						timeout = nil
					}
				}

				assert.Zero(t, created, "the identity must not be created")

				rtestutils.Destroy[*omni.ClusterServiceAccount](ctx, t, st, []string{id})

				after, err := st.Get(ctx, tt.existing.Metadata())
				require.NoError(t, err)
				assert.Equal(t, before.Spec(), after.Spec(), "the existing resource must be left untouched")
				assert.Equal(t, before.Metadata().Labels().Raw(), after.Metadata().Labels().Raw())
				assert.Equal(t, before.Metadata().Owner(), after.Metadata().Owner())
				assert.Equal(t, resource.PhaseRunning, after.Metadata().Phase())

				// the service account is created when the other resource is gone
				request = omni.NewClusterServiceAccount(id)
				request.Metadata().Labels().Set(omni.LabelCluster, clusterID)
				request.TypedSpec().Value.Namespace = "monitoring"
				request.TypedSpec().Value.Name = "reader"
				request.TypedSpec().Value.Roles = []string{"cluster-viewer"}
				require.NoError(t, st.Create(ctx, request))

				rtestutils.AssertResources(ctx, t, st, []string{id}, func(res *omni.ClusterServiceAccountStatus, assertion *assert.Assertions) {
					assertion.Contains(res.TypedSpec().Value.Error, "already exists")
				})

				require.NoError(t, st.TeardownAndDestroy(ctx, tt.existing.Metadata(), state.WithTeardownAndDestroyOwner(tt.owner)))

				rtestutils.AssertResources(ctx, t, st, []string{id}, func(res *omni.ClusterServiceAccountStatus, assertion *assert.Assertions) {
					assertion.Equal(name, res.TypedSpec().Value.ServiceAccount)
					assertion.Empty(res.TypedSpec().Value.Error)
				})
			})
		})
	}
}

// TestSecret checks that the Secrets of the users are never replaced, and that the Secret of a service account is restored.
func TestSecret(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()

	const clusterID = "talos-default"

	id := clusterserviceaccount.ID(clusterID, "monitoring", "reader")

	userSecret := &corev1.Secret{
		Name: "reader", Namespace: "monitoring",
		Data: map[string][]byte{"password": []byte("secret")},
	}

	cluster := &fakeCluster{
		clientset: k8sfake.NewClientset(userSecret),
		dynamic: dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
			map[schema.GroupVersionResource]string{clusterserviceaccount.ServiceAccountGVR: "ServiceAccountList"},
			serviceAccountCR("monitoring", "reader", "1", "cluster-viewer"),
		),
	}
	factory := newFakeClientFactory(cluster)
	secrets := cluster.clientset.CoreV1().Secrets("monitoring")

	testutils.WithRuntime(ctx, t, testutils.TestOptions{}, func(_ context.Context, testContext testutils.TestContext) {
		require.NoError(t, testContext.Runtime.RegisterQController(clusterserviceaccount.NewController(factory, clusterserviceaccount.Options{Endpoint: endpoint})))
	}, func(ctx context.Context, testContext testutils.TestContext) {
		st := testContext.State

		clusterRes := omni.NewCluster(clusterID)
		clusterRes.TypedSpec().Value.Features = &specs.ClusterSpec_Features{
			OmniApiAccess: &specs.ClusterSpec_OmniAPIAccess{
				Enabled:           true,
				AllowedNamespaces: []string{"monitoring"},
				AllowedRoles:      []string{"cluster-viewer"},
			},
		}
		require.NoError(t, st.Create(ctx, clusterRes))
		setReachable(ctx, t, st, clusterID, true)

		request := omni.NewClusterServiceAccount(id)
		request.Metadata().Labels().Set(omni.LabelCluster, clusterID)
		request.TypedSpec().Value.Namespace = "monitoring"
		request.TypedSpec().Value.Name = "reader"
		request.TypedSpec().Value.Uid = "uid-1"
		request.TypedSpec().Value.Roles = []string{"cluster-viewer"}
		require.NoError(t, st.Create(ctx, request))

		touch := func() {
			t.Helper()

			_, err := safe.StateUpdateWithConflicts(ctx, st, request.Metadata(), func(res *omni.ClusterServiceAccount) error {
				res.Metadata().Annotations().Set("touched", time.Now().String())

				return nil
			})
			require.NoError(t, err)
		}

		// the Secret of the user is there
		rtestutils.AssertResources(ctx, t, st, []string{id}, func(res *omni.ClusterServiceAccountStatus, assertion *assert.Assertions) {
			assertion.Contains(res.TypedSpec().Value.Error, "was not created by Omni")
			assertion.Empty(res.TypedSpec().Value.ServiceAccount)
		})

		secret, err := secrets.Get(ctx, "reader", metav1.GetOptions{})
		require.NoError(t, err)
		assert.Equal(t, userSecret.Data, secret.Data)
		assert.Empty(t, secret.OwnerReferences)
		assert.Empty(t, secret.Labels)

		identities, err := safe.StateListAll[*authres.Identity](ctx, st)
		require.NoError(t, err)
		assert.Zero(t, identities.Len(), "nothing is created for a rejected service account")

		// it is gone
		require.NoError(t, secrets.Delete(ctx, "reader", metav1.DeleteOptions{}))
		touch()

		var keyID string

		assertNewKey := func(message string) {
			t.Helper()

			previous := keyID

			rtestutils.AssertResources(ctx, t, st, []string{id}, func(res *omni.ClusterServiceAccountStatus, assertion *assert.Assertions) {
				keyID = res.TypedSpec().Value.PublicKeyId

				assertion.Empty(res.TypedSpec().Value.Error)
				assertion.NotEmpty(keyID)
				assertion.NotEqual(previous, keyID, message)
			})

			secret, err = secrets.Get(ctx, "reader", metav1.GetOptions{})
			require.NoError(t, err)
			assert.Equal(t, keyID, secret.Annotations[clusterserviceaccount.PublicKeyIDAnnotation])
			require.Len(t, secret.OwnerReferences, 1)
			assert.EqualValues(t, "uid-1", secret.OwnerReferences[0].UID)
		}

		assertNewKey("the Secret is created")

		require.NoError(t, secrets.Delete(ctx, "reader", metav1.DeleteOptions{}))
		touch()
		assertNewKey("a removed Secret is restored")

		secret.OwnerReferences[0].UID = "uid-0"
		_, err = secrets.Update(ctx, secret, metav1.UpdateOptions{})
		require.NoError(t, err)
		touch()
		assertNewKey("a Secret owned by the previous ServiceAccount resource is replaced")

		// the service account is removed when it is not allowed anymore, even if the cluster is not available
		factory.unavailable.Store(true)

		_, err = safe.StateUpdateWithConflicts(ctx, st, clusterRes.Metadata(), func(res *omni.Cluster) error {
			res.TypedSpec().Value.Features.OmniApiAccess.AllowedNamespaces = []string{"other"}

			return nil
		})
		require.NoError(t, err)

		rtestutils.AssertNoResource[*authres.Identity](ctx, t, st, access.ParseServiceAccountFromName(clusterserviceaccount.ServiceAccountName(id)).FullID())
		rtestutils.AssertNoResource[*authres.PublicKey](ctx, t, st, keyID)
	})
}

// TestRoleBindingIDs checks that the role binding IDs are valid with all roles, they have a limited length.
func TestRoleBindingIDs(t *testing.T) {
	t.Parallel()

	name := clusterserviceaccount.ServiceAccountName(clusterserviceaccount.ID("cluster", "namespace", "name"))

	for _, role := range authz.ClusterServiceAccountRoles() {
		assert.NoError(t, authz.ValidateRoleBinding(name+"-"+role.Name, &specs.RoleBindingSpec{
			Role:     role.Name,
			Subjects: []*specs.RoleBindingSpec_Subject{{ServiceAccount: name}},
			Scope:    &specs.RoleBindingSpec_Scope{Clusters: []string{"cluster"}},
		}))
	}
}
