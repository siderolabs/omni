// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

//go:build integration

package integration_test

import (
	"context"
	"net"
	"net/url"
	"testing"
	"time"

	"github.com/cosi-project/runtime/pkg/resource"
	"github.com/cosi-project/runtime/pkg/safe"
	"github.com/cosi-project/runtime/pkg/state"
	"github.com/siderolabs/go-retry/retry"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/siderolabs/omni/client/api/omni/specs"
	"github.com/siderolabs/omni/client/pkg/client"
	"github.com/siderolabs/omni/client/pkg/client/incluster"
	authres "github.com/siderolabs/omni/client/pkg/omni/resources/auth"
	"github.com/siderolabs/omni/client/pkg/omni/resources/omni"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/omni/clusterserviceaccount"
)

// assertClusterServiceAccounts checks the Omni API access of the cluster workloads:
//
//   - a workload gets a service account in an allowed namespace, it can read only its cluster
//   - a pod with the mounted service account becomes ready when it can call the Omni API
//   - a workload gets no service account in a namespace which is not allowed, the reason is in the resource status
//   - removing the ServiceAccount resource removes the Omni service account
func assertClusterServiceAccounts(t *testing.T, st state.State, clusterName string, kubeClient *kubernetes.Clientset, restConfig *rest.Config) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()

	dynamicClient, err := dynamic.NewForConfig(restConfig)
	require.NoError(t, err)

	t.Run("OmniAPIAccessShouldBeEnabled", func(t *testing.T) {
		_, err := safe.StateUpdateWithConflicts(ctx, st, omni.NewCluster(clusterName).Metadata(), func(res *omni.Cluster) error {
			if res.TypedSpec().Value.Features == nil {
				res.TypedSpec().Value.Features = &specs.ClusterSpec_Features{}
			}

			res.TypedSpec().Value.Features.OmniApiAccess = &specs.ClusterSpec_OmniAPIAccess{
				Enabled:           true,
				AllowedNamespaces: []string{corev1.NamespaceDefault},
				AllowedRoles:      []string{"cluster-viewer"},
			}

			return nil
		})
		require.NoError(t, err)
	})

	const name = "integration-reader"

	serviceAccounts := dynamicClient.Resource(clusterserviceaccount.ServiceAccountGVR)

	createServiceAccount := func(t *testing.T, namespace string) {
		t.Helper()

		u := &unstructured.Unstructured{}
		u.SetAPIVersion(clusterserviceaccount.ServiceAccountGVR.GroupVersion().String())
		u.SetKind("ServiceAccount")
		u.SetNamespace(namespace)
		u.SetName(name)
		u.Object["spec"] = map[string]any{"roles": []any{"cluster-viewer"}}

		// the custom resource definition is applied with the manifests, which may take a moment
		require.NoError(t, retry.Constant(2*time.Minute, retry.WithUnits(5*time.Second)).RetryWithContext(ctx, func(ctx context.Context) error {
			_, createErr := serviceAccounts.Namespace(namespace).Create(ctx, u, metav1.CreateOptions{})
			if createErr != nil && !apierrors.IsAlreadyExists(createErr) {
				return retry.ExpectedError(createErr)
			}

			return nil
		}))
	}

	t.Run("WorkloadShouldGetServiceAccount", func(t *testing.T) {
		// the pod waits for the Secret, so the workload can be created together with its service account
		createServiceAccountWorkload(ctx, t, kubeClient, clusterName, name)

		createServiceAccount(t, corev1.NamespaceDefault)

		assertWorkloadReady(ctx, t, kubeClient, name)

		cfg := waitForServiceAccountConfig(ctx, t, kubeClient, corev1.NamespaceDefault, name)

		workloadClient, err := client.NewInCluster(cfg)
		require.NoError(t, err)

		t.Cleanup(func() { require.NoError(t, workloadClient.Close()) })

		workloadState := workloadClient.Omni().State()

		// the role binding may take a moment to show up in the access checks
		require.EventuallyWithT(t, func(collect *assert.CollectT) {
			_, getErr := safe.StateGetByID[*omni.Cluster](ctx, workloadState, clusterName)
			assert.NoError(collect, getErr)
		}, time.Minute, time.Second)

		// the cluster only
		_, err = safe.StateListAll[*omni.Cluster](ctx, workloadState)
		assert.Equal(t, codes.PermissionDenied, grpcstatus.Code(err), "listing all clusters must be denied: %v", err)

		_, err = safe.StateListAll[*omni.MachineStatus](ctx, workloadState)
		assert.Equal(t, codes.PermissionDenied, grpcstatus.Code(err), "listing all machines must be denied: %v", err)

		// read-only
		_, err = safe.StateUpdateWithConflicts(ctx, workloadState, omni.NewCluster(clusterName).Metadata(), func(res *omni.Cluster) error {
			res.Metadata().Annotations().Set("integration", "")

			return nil
		})
		// the update path wraps the authz error, the code is only kept in the message
		if assert.Error(t, err, "updating the cluster must be denied") {
			assert.Contains(t, err.Error(), "code = PermissionDenied", "updating the cluster must be denied: %v", err)
		}
	})

	t.Run("WorkloadShouldNotGetServiceAccountInDisallowedNamespace", func(t *testing.T) {
		createServiceAccount(t, metav1.NamespacePublic)

		require.EventuallyWithT(t, func(collect *assert.CollectT) {
			res, getErr := serviceAccounts.Namespace(metav1.NamespacePublic).Get(ctx, name, metav1.GetOptions{})
			if !assert.NoError(collect, getErr) {
				return
			}

			message, _, _ := unstructured.NestedString(res.Object, "status", "message") //nolint:errcheck
			assert.Contains(collect, message, "not allowed")
		}, 2*time.Minute, time.Second)

		_, err := kubeClient.CoreV1().Secrets(metav1.NamespacePublic).Get(ctx, name, metav1.GetOptions{})
		assert.True(t, apierrors.IsNotFound(err), "no secret must be written: %v", err)

		require.NoError(t, serviceAccounts.Namespace(metav1.NamespacePublic).Delete(ctx, name, metav1.DeleteOptions{}))
	})

	t.Run("ServiceAccountShouldBeRemoved", func(t *testing.T) {
		id := clusterserviceaccount.ID(clusterName, corev1.NamespaceDefault, name)

		require.NoError(t, serviceAccounts.Namespace(corev1.NamespaceDefault).Delete(ctx, name, metav1.DeleteOptions{}))

		require.EventuallyWithT(t, func(collect *assert.CollectT) {
			identities, listErr := safe.StateListAll[*authres.Identity](ctx, st, state.WithLabelQuery(
				resource.LabelEqual(omni.LabelClusterServiceAccount, id),
			))
			if assert.NoError(collect, listErr) {
				assert.Zero(collect, identities.Len())
			}
		}, 2*time.Minute, time.Second)
	})

	t.Run("OmniAPIAccessShouldBeDisabled", func(t *testing.T) {
		_, err := safe.StateUpdateWithConflicts(ctx, st, omni.NewCluster(clusterName).Metadata(), func(res *omni.Cluster) error {
			res.TypedSpec().Value.Features.OmniApiAccess = nil

			return nil
		})
		require.NoError(t, err)
	})
}

// waitForServiceAccountConfig waits for the Secret of the service account and returns the config in it.
func waitForServiceAccountConfig(ctx context.Context, t *testing.T, kubeClient *kubernetes.Clientset, namespace, name string) incluster.Config {
	t.Helper()

	var cfg incluster.Config

	require.EventuallyWithT(t, func(collect *assert.CollectT) {
		secret, err := kubeClient.CoreV1().Secrets(namespace).Get(ctx, name, metav1.GetOptions{})
		if !assert.NoError(collect, err) {
			return
		}

		cfg, err = incluster.Parse(secret.Data[incluster.ServiceAccountConfigKey])
		assert.NoError(collect, err)
	}, 3*time.Minute, time.Second)

	return cfg
}

// createServiceAccountWorkload creates a Deployment which mounts the Secret of the service account, its pod is ready
// only when omnictl can read the cluster with it.
//
// omnictl is downloaded from Omni, so it is always the version under test.
func createServiceAccountWorkload(ctx context.Context, t *testing.T, kubeClient *kubernetes.Clientset, clusterName, name string) {
	t.Helper()

	const (
		image    = "busybox:1"
		toolsDir = "/tools"
	)

	labels := map[string]string{"app": name}
	toolsMount := corev1.VolumeMount{Name: "tools", MountPath: toolsDir}
	configMount := corev1.VolumeMount{Name: "omni", MountPath: incluster.ServiceAccountMountPath, ReadOnly: true}

	deployment := &appsv1.Deployment{
		Name: name, Namespace: corev1.NamespaceDefault,
		Spec: appsv1.DeploymentSpec{
			Selector: &metav1.LabelSelector{MatchLabels: labels},
			Template: corev1.PodTemplateSpec{
				Labels: labels,
				Spec: corev1.PodSpec{
					HostAliases: omniHostAliases(ctx, t),
					InitContainers: []corev1.Container{
						{
							Name:  "download-omnictl",
							Image: image,
							Command: []string{
								"sh", "-ec",
								`endpoint="$(sed -n 's/^ *url: *//p' "$OMNICONFIG" | tr -d '"' | sed 's,/$,,')"
arch="$(uname -m | sed 's/x86_64/amd64/;s/aarch64/arm64/')"
wget --no-check-certificate -O "$TOOLS/omnictl" "$endpoint/api/omnictl/omnictl-linux-$arch"
chmod +x "$TOOLS/omnictl"`,
							},
							Env: []corev1.EnvVar{
								{Name: "OMNICONFIG", Value: incluster.DefaultPath},
								{Name: "TOOLS", Value: toolsDir},
							},
							VolumeMounts: []corev1.VolumeMount{toolsMount, configMount},
						},
					},
					Containers: []corev1.Container{
						{
							Name:    "workload",
							Image:   image,
							Command: []string{"sleep", "infinity"},
							ReadinessProbe: &corev1.Probe{
								Exec:           &corev1.ExecAction{Command: []string{toolsDir + "/omnictl", "get", "cluster", clusterName}},
								PeriodSeconds:  5,
								TimeoutSeconds: 10,
							},
							VolumeMounts: []corev1.VolumeMount{toolsMount, configMount},
						},
					},
					Volumes: []corev1.Volume{
						{Name: toolsMount.Name, EmptyDir: &corev1.EmptyDirVolumeSource{}},
						{Name: configMount.Name, Secret: &corev1.SecretVolumeSource{SecretName: name}},
					},
					TerminationGracePeriodSeconds: new(int64(0)),
				},
			},
		},
	}

	_, err := kubeClient.AppsV1().Deployments(corev1.NamespaceDefault).Create(ctx, deployment, metav1.CreateOptions{})
	require.NoError(t, err)

	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()

		require.NoError(t, kubeClient.AppsV1().Deployments(corev1.NamespaceDefault).Delete(cleanupCtx, name, metav1.DeleteOptions{}))
	})
}

// omniHostAliases lets the pods resolve the host of Omni the same way as the test does: in the test setups
// the host is often only in /etc/hosts. There is nothing to resolve if Omni is accessed by its IP address.
func omniHostAliases(ctx context.Context, t *testing.T) []corev1.HostAlias {
	t.Helper()

	endpoint, err := url.Parse(omniEndpoint)
	require.NoError(t, err)

	host := endpoint.Hostname()

	if net.ParseIP(host) != nil {
		return nil
	}

	addrs, err := net.DefaultResolver.LookupNetIP(ctx, "ip4", host)
	require.NoError(t, err)

	for _, addr := range addrs {
		if !addr.IsLoopback() {
			return []corev1.HostAlias{{IP: addr.Unmap().String(), Hostnames: []string{host}}}
		}
	}

	return nil
}

func assertWorkloadReady(ctx context.Context, t *testing.T, kubeClient *kubernetes.Clientset, name string) {
	t.Helper()

	require.EventuallyWithT(t, func(collect *assert.CollectT) {
		deployment, err := kubeClient.AppsV1().Deployments(corev1.NamespaceDefault).Get(ctx, name, metav1.GetOptions{})
		if assert.NoError(collect, err) {
			assert.EqualValues(collect, 1, deployment.Status.ReadyReplicas, "the workload must be able to call the Omni API")
		}
	}, 3*time.Minute, time.Second)
}
