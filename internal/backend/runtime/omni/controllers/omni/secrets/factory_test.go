// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package secrets_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"

	talosconstants "github.com/siderolabs/talos/pkg/machinery/constants"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/omni/internal/secretrotation"
)

type fakeKubernetesClientFactory struct {
	// apiServerPods holds the etcd CA fingerprint of the kube-apiserver pod of each node, using the node name as the key.
	apiServerPods *sync.Map
}

func (f fakeKubernetesClientFactory) NewClient(config *rest.Config) (secretrotation.KubernetesClient, error) {
	// Create a test server that returns ready nodes
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/pods") {
			w.Header().Set("Content-Type", "application/json")

			if err := json.NewEncoder(w).Encode(f.podList(strings.TrimPrefix(r.URL.Query().Get("fieldSelector"), "spec.nodeName="))); err != nil {
				w.WriteHeader(http.StatusInternalServerError)
			}

			return
		}

		// Return a list of ready nodes for the /api/v1/nodes endpoint
		nodeList := &corev1.NodeList{
			Kind:       "NodeList",
			APIVersion: "v1",
			Items: []corev1.Node{
				{
					Name: "node-1",
					Status: corev1.NodeStatus{
						Conditions: []corev1.NodeCondition{
							{
								Type:   corev1.NodeReady,
								Status: corev1.ConditionTrue,
							},
						},
					},
				},
				{
					Name: "node-2",
					Status: corev1.NodeStatus{
						Conditions: []corev1.NodeCondition{
							{
								Type:   corev1.NodeReady,
								Status: corev1.ConditionTrue,
							},
						},
					},
				},
			},
		}

		w.Header().Set("Content-Type", "application/json")

		err := json.NewEncoder(w).Encode(nodeList)
		if err != nil {
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))

	// Configure the REST client to use the test server
	config.Host = server.URL
	config.TLSClientConfig = rest.TLSClientConfig{
		Insecure: true,
	}

	clientSet, err := kubernetes.NewForConfig(config)
	if err != nil {
		server.Close()

		return nil, err
	}

	return kubernetesClient{clientSet: clientSet, server: server}, nil
}

type kubernetesClient struct {
	clientSet *kubernetes.Clientset
	server    *httptest.Server
}

func (k kubernetesClient) Clientset() *kubernetes.Clientset {
	return k.clientSet
}

func (k kubernetesClient) Close() {
	if k.server != nil {
		k.server.Close()
	}
}

func (f fakeKubernetesClientFactory) podList(nodeName string) *corev1.PodList {
	podList := &corev1.PodList{}

	if f.apiServerPods == nil {
		return podList
	}

	value, ok := f.apiServerPods.Load(nodeName)
	if !ok {
		return podList
	}

	fingerprint, _ := value.(string) //nolint:errcheck

	podList.Items = append(podList.Items, corev1.Pod{
		Name:        "kube-apiserver-" + nodeName,
		Annotations: map[string]string{talosconstants.AnnotationStaticPodEtcdCAFingerprint: fingerprint},
		Spec:        corev1.PodSpec{NodeName: nodeName},
		Status: corev1.PodStatus{
			Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}},
		},
	})

	return podList
}
