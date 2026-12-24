// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

// Package clusterserviceaccount implements the Omni API access of the cluster workloads.
//
// A workload asks for an Omni service account by creating a ServiceAccount.omni.sidero.dev resource in its namespace.
// Omni mirrors the resources into ClusterServiceAccount resources, creates an Omni service account with the requested
// roles bound only to the cluster, and writes its key to the Secret with the same name as the ServiceAccount resource.
// Omni rotates the key, the private key is never stored in Omni.
package clusterserviceaccount

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"
	k8s "k8s.io/client-go/kubernetes"

	"github.com/siderolabs/omni/internal/backend/runtime/kubernetes"
)

// ServiceAccountGVR is the Kubernetes resource of the ServiceAccount.omni.sidero.dev custom resources.
var ServiceAccountGVR = schema.GroupVersionResource{Group: "omni.sidero.dev", Version: "v1alpha1", Resource: "serviceaccounts"}

// serviceAccountKind is the kind of the ServiceAccount.omni.sidero.dev custom resources.
const serviceAccountKind = "ServiceAccount"

const (
	// managedByLabel is the recommended Kubernetes label of the tool which manages a resource, the Kubernetes API packages have no constant for it.
	managedByLabel = "app.kubernetes.io/managed-by"
	managedByOmni  = "omni"
)

// PublicKeyIDAnnotation is set on the Secret to the ID of the public key of the private key in it.
const PublicKeyIDAnnotation = "omni.sidero.dev/public-key-id"

// ClusterClient is the Kubernetes API of a cluster.
type ClusterClient interface {
	Clientset() k8s.Interface
	Dynamic() dynamic.Interface
	// Wait returns a channel which is closed when the client is closed, e.g., because the credentials of Omni were rotated.
	Wait() <-chan struct{}
}

// ClientFactory returns the Kubernetes API clients of the clusters.
type ClientFactory interface {
	GetClient(ctx context.Context, cluster string) (ClusterClient, error)
}

// KubernetesRuntime is the part of the Kubernetes runtime of Omni which gives the clients of the clusters.
type KubernetesRuntime interface {
	GetClient(ctx context.Context, cluster string) (*kubernetes.Client, error)
}

// NewClientFactory returns a ClientFactory backed by the Kubernetes runtime of Omni.
func NewClientFactory(runtime KubernetesRuntime) ClientFactory {
	return runtimeClientFactory{runtime: runtime}
}

type runtimeClientFactory struct {
	runtime KubernetesRuntime
}

func (f runtimeClientFactory) GetClient(ctx context.Context, cluster string) (ClusterClient, error) { //nolint:ireturn
	client, err := f.runtime.GetClient(ctx, cluster)
	if err != nil {
		return nil, err
	}

	return runtimeClient{client: client}, nil
}

type runtimeClient struct {
	client *kubernetes.Client
}

func (c runtimeClient) Clientset() k8s.Interface { //nolint:ireturn
	return c.client.Clientset()
}

func (c runtimeClient) Dynamic() dynamic.Interface { //nolint:ireturn
	return c.client.Dynamic()
}

func (c runtimeClient) Wait() <-chan struct{} {
	return c.client.Wait()
}

// secretOwner is the ServiceAccount resource which owns the Secret, the Secret is removed with it.
type secretOwner struct {
	name string
	uid  string
}

// writeSecret creates or replaces the Secret of the service account.
//
// A Secret which was not written by Omni is never replaced: the one who creates the ServiceAccount resource may have no access to it.
func writeSecret(ctx context.Context, client ClusterClient, namespace string, owner secretOwner, publicKeyID string, data map[string][]byte) error {
	ctx, cancel := context.WithTimeout(ctx, kubernetesCallTimeout)
	defer cancel()

	secret := &corev1.Secret{
		Name:      owner.name,
		Namespace: namespace,
		Labels: map[string]string{
			managedByLabel: managedByOmni,
		},
		Annotations: map[string]string{
			PublicKeyIDAnnotation: publicKeyID,
		},
		Type: corev1.SecretTypeOpaque,
		Data: data,
	}

	if owner.uid != "" {
		secret.OwnerReferences = []metav1.OwnerReference{
			{
				APIVersion: ServiceAccountGVR.GroupVersion().String(),
				Kind:       serviceAccountKind,
				Name:       owner.name,
				UID:        types.UID(owner.uid),
			},
		}
	}

	secrets := client.Clientset().CoreV1().Secrets(namespace)

	existing, err := secrets.Get(ctx, owner.name, metav1.GetOptions{})

	switch {
	case apierrors.IsNotFound(err):
		if _, err = secrets.Create(ctx, secret, metav1.CreateOptions{}); err != nil {
			return fmt.Errorf("failed to create the secret %s/%s: %w", namespace, owner.name, err)
		}

		return nil
	case err != nil:
		return fmt.Errorf("failed to get the secret %s/%s: %w", namespace, owner.name, err)
	}

	if !isManagedSecret(existing) {
		return errors.New(foreignSecretMessage(owner.name))
	}

	secret.ResourceVersion = existing.ResourceVersion

	if _, err = secrets.Update(ctx, secret, metav1.UpdateOptions{}); err != nil {
		return fmt.Errorf("failed to update the secret %s/%s: %w", namespace, owner.name, err)
	}

	return nil
}

// isManagedSecret reports whether the Secret was written by Omni.
func isManagedSecret(secret *corev1.Secret) bool {
	return secret.Labels[managedByLabel] == managedByOmni && secret.Annotations[PublicKeyIDAnnotation] != ""
}

func foreignSecretMessage(name string) string {
	return fmt.Sprintf("the Secret %q already exists and was not created by Omni", name)
}

// getSecret returns the Secret with the name of the service account, nil if it doesn't exist.
func getSecret(ctx context.Context, client ClusterClient, namespace, name string) (*corev1.Secret, error) {
	ctx, cancel := context.WithTimeout(ctx, kubernetesCallTimeout)
	defer cancel()

	secret, err := client.Clientset().CoreV1().Secrets(namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		if apierrors.IsNotFound(err) {
			return nil, nil //nolint:nilnil
		}

		return nil, fmt.Errorf("failed to get the secret %s/%s: %w", namespace, name, err)
	}

	return secret, nil
}

// deleteSecret removes the Secret of the service account, if Omni wrote it.
func deleteSecret(ctx context.Context, client ClusterClient, namespace, name string) error {
	ctx, cancel := context.WithTimeout(ctx, kubernetesCallTimeout)
	defer cancel()

	secret, err := getSecret(ctx, client, namespace, name)
	if err != nil {
		return err
	}

	if secret == nil || !isManagedSecret(secret) {
		return nil
	}

	if err = client.Clientset().CoreV1().Secrets(namespace).Delete(ctx, name, metav1.DeleteOptions{
		Preconditions: &metav1.Preconditions{UID: &secret.UID},
	}); err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("failed to delete the secret %s/%s: %w", namespace, name, err)
	}

	return nil
}

// setStatusMessage sets the status message of the ServiceAccount resource.
func setStatusMessage(ctx context.Context, client ClusterClient, namespace, name, message string) error {
	ctx, cancel := context.WithTimeout(ctx, kubernetesCallTimeout)
	defer cancel()

	patch, err := json.Marshal(map[string]any{
		"status": map[string]any{
			"message": message,
		},
	})
	if err != nil {
		return err
	}

	if _, err = client.Dynamic().Resource(ServiceAccountGVR).Namespace(namespace).Patch(ctx, name, types.MergePatchType, patch, metav1.PatchOptions{}, "status"); err != nil {
		if apierrors.IsNotFound(err) {
			return nil
		}

		return fmt.Errorf("failed to set the status of the service account %s/%s: %w", namespace, name, err)
	}

	return nil
}
