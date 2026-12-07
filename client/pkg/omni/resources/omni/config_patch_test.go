// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at http://mozilla.org/MPL/2.0/.

package omni_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/siderolabs/omni/client/pkg/omni/resources/omni"
)

func TestValidateConfigPatch(t *testing.T) {
	for _, tt := range []struct {
		name          string
		config        string
		expectedError string
	}{
		{
			name: "valid",
			config: strings.TrimSpace(`
machine:
  network:
    hostname: abcd
`),
		},
		{
			name: "token",
			config: strings.TrimSpace(`
machine:
  token: aaa
`),
			expectedError: "1 error occurred:\n\t* overriding \"machine.token\" is not allowed in the config patch\n\n",
		},
		{
			name: "cluster token",
			config: strings.TrimSpace(`
cluster:
  token: abcdef.0123456789abcdef
`),
		},
		{
			name: "several fields",
			config: strings.TrimSpace(`
machine:
  acceptedCAs:
    - crt: YWFhCg==
  token: bab
  ca:
    crt: YWFhCg==
cluster:
  acceptedCAs:
    - crt: YWFhCg==
    - crt: YmJiCg==
`),
			expectedError: `4 errors occurred:
	* overriding "cluster.acceptedCAs" is not allowed in the config patch
	* overriding "machine.token" is not allowed in the config patch
	* overriding "machine.ca" is not allowed in the config patch
	* overriding "machine.acceptedCAs" is not allowed in the config patch

`,
		},
		{
			// the install disk is managed through the MachineInstallDiskConfig resource, and a
			// patch overriding it would silently disagree with the disk recorded on the generated
			// config
			name: "install disk",
			config: strings.TrimSpace(`
machine:
  install:
    disk: /dev/sdb
`),
			expectedError: "1 error occurred:\n\t* overriding \"machine.install.disk\" is not allowed in the config patch\n\n",
		},
		{
			// Talos reads the install image only when it installs from the config, the installer image is decided by Omni
			name: "install image",
			config: strings.TrimSpace(`
machine:
  install:
    image: ghcr.io/siderolabs/installer:v1.13.0
`),
			expectedError: "1 error occurred:\n\t* overriding \"machine.install.image\" is not allowed in the config patch\n\n",
		},
		{
			name: "different configs",
			config: strings.TrimSpace(`
machine:
  ca:
    crt: YWFhCg==
cluster:
  name: default
`),
			expectedError: "error decoding document /v1alpha1/ (line 1): unknown keys found during decoding:\ncluster:\n    name: default\n",
		},
		{
			name: "os admin talos API access",
			config: strings.TrimSpace(`
machine:
  features:
    kubernetesTalosAPIAccess:
      allowedRoles:
        - os:reader
        - os:admin
        - os:operator
`),
			expectedError: "1 error occurred:\n\t* element \"os:admin\" is not allowed in field \"machine.features.kubernetesTalosAPIAccess.allowedRoles\"\n\n",
		},
		{
			// the forbidden fields live in the v1alpha1 document, which is not the first one here
			name: "forbidden fields behind another document",
			config: strings.TrimSpace(`
apiVersion: v1alpha1
kind: HostnameConfig
hostname: abcd
---
machine:
  token: aaa
`),
			expectedError: "1 error occurred:\n\t* overriding \"machine.token\" is not allowed in the config patch\n\n",
		},
		{
			name: "multi-doc patch of documents Omni does not own",
			config: strings.TrimSpace(`
machine:
  network:
    hostname: abcd
---
apiVersion: v1alpha1
kind: KubeletConfig
extraArgs:
  rotate-server-certificates: "true"
`),
		},
		{
			name: "os admin talos API access in its own document",
			config: strings.TrimSpace(`
apiVersion: v1alpha1
kind: KubeTalosAPIAccessConfig
allowedRoles:
  - os:reader
  - os:admin
allowedKubernetesNamespaces:
  - kube-system
`),
			expectedError: "1 error occurred:\n\t* element \"os:admin\" is not allowed in field \"allowedRoles\"\n\n",
		},
		{
			// the legacy spelling of KubeAPIServerCAConfig and KubeServiceAccountConfig
			name: "cluster CA and service account signing key",
			config: strings.TrimSpace(`
cluster:
  ca:
    crt: YWFhCg==
    key: YmJiCg==
  serviceAccount:
    key: YmJiCg==
`),
			expectedError: `2 errors occurred:
	* overriding "cluster.ca" is not allowed in the config patch
	* overriding "cluster.serviceAccount" is not allowed in the config patch

`,
		},
		{
			// "serviceAccount: {}" blanks the generated key on merge, so it is as forbidden as
			// spelling the key out
			name: "empty service account map",
			config: strings.TrimSpace(`
cluster:
  serviceAccount: {}
`),
			expectedError: "1 error occurred:\n\t* overriding \"cluster.serviceAccount\" is not allowed in the config patch\n\n",
		},
		{
			name: "service account signing key in its own document",
			config: strings.TrimSpace(`
apiVersion: v1alpha1
kind: KubeServiceAccountConfig
issuer:
  privateKey: LS0tCg==
  issuerURL: https://172.20.0.1:6443
`),
			expectedError: "1 error occurred:\n\t* overriding \"issuer.privateKey\" is not allowed in the config patch\n\n",
		},
		{
			// the rest of the document is the user's to set, only the signing key is Omni's
			name: "service account document without the signing key",
			config: strings.TrimSpace(`
apiVersion: v1alpha1
kind: KubeServiceAccountConfig
accepted:
  publicKeys:
    - LS0tCg==
  audiences:
    - https://172.20.0.1:6443
`),
		},
		{
			name: "etcd CA",
			config: strings.TrimSpace(`
cluster:
  etcd:
    ca:
      crt: YWFhCg==
      key: YmJiCg==
`),
			expectedError: "1 error occurred:\n\t* overriding \"cluster.etcd.ca\" is not allowed in the config patch\n\n",
		},
		{
			name: "etcd member document",
			config: strings.TrimSpace(`
apiVersion: v1alpha1
kind: EtcdMemberConfig
extraArgs:
  election-timeout: "5000"
advertisedSubnets:
  - 10.0.0.0/8
`),
		},
		{
			name: "talos API access document without the admin role",
			config: strings.TrimSpace(`
apiVersion: v1alpha1
kind: KubeTalosAPIAccessConfig
allowedRoles:
  - os:reader
allowedKubernetesNamespaces:
  - kube-system
`),
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			err := omni.ValidateConfigPatch([]byte(tt.config))
			if tt.expectedError != "" {
				require.Error(t, err, tt.expectedError)
				require.EqualError(t, err, tt.expectedError)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestForbiddenDocuments(t *testing.T) {
	for _, tt := range []struct {
		kind string
		body string
	}{
		{
			kind: "UnattendedInstallConfig",
			body: "installer:\n  image: example.com/installer:v1.14.0",
		},
		{
			kind: "DiscoveryIdentityConfig",
			body: "clusterID: YWFhCg==\nclusterSecret: YmJiCg==",
		},
		{
			kind: "KubeClusterConfig",
			body: "clusterName: talos-default\nendpoint: https://172.20.0.1:6443",
		},
		{
			kind: "KubeEtcdEncryptionConfig",
			body: "config:\n  resources:\n    - secrets",
		},
		{
			kind: "KubeAPIServerCAConfig",
			body: "issuingCA:\n  cert: YWFhCg==\n  key: YmJiCg==",
		},
		{
			kind: "KubeAggregatorCAConfig",
			body: "issuingCA:\n  cert: YWFhCg==\n  key: YmJiCg==",
		},
		{
			kind: "EtcdCAConfig",
			body: "issuingCA:\n  cert: YWFhCg==\n  key: YmJiCg==",
		},
	} {
		t.Run(tt.kind, func(t *testing.T) {
			patch := fmt.Appendf(nil, "apiVersion: v1alpha1\nkind: %s\n%s\n", tt.kind, tt.body)

			require.EqualError(t, omni.ValidateConfigPatch(patch),
				fmt.Sprintf("1 error occurred:\n\t* the %q document is not allowed in the config patch\n\n", tt.kind))

			sanitized, err := omni.SanitizeConfigPatch(patch)
			require.NoError(t, err)
			require.Empty(t, sanitized)
		})
	}
}

func TestSanitizeConfigPatch(t *testing.T) {
	for _, tt := range []struct {
		name            string
		config          string
		sanitizedConfig string
	}{
		{
			name: "valid",
			config: strings.TrimSpace(`
machine:
  network:
    hostname: abcd
`),
			sanitizedConfig: strings.TrimSpace(`
machine:
  network:
    hostname: abcd
`),
		},
		{
			// nothing survives, and an empty document would be rejected by the Talos config loader
			name: "token",
			config: strings.TrimSpace(`
machine:
  token: aaa
`),
			sanitizedConfig: "",
		},
		{
			name: "several fields",
			config: strings.TrimSpace(`
machine:
  env:
    FOO: BAR
  acceptedCAs:
    - crt: YWFhCg==
  token: bab
  ca:
    crt: YWFhCg==
cluster:
  acceptedCAs:
    - crt: YWFhCg==
    - crt: YmJiCg==
  controlPlane:
    endpoint: https://172.20.0.1:6443
`),
			sanitizedConfig: strings.TrimSpace(`
cluster:
  controlPlane: {}
machine:
  env:
    FOO: BAR
`),
		},
		{
			name: "different configs",
			config: strings.TrimSpace(`
machine:
  ca:
    crt: YWFhCg==
cluster:
  network:
    dnsDomain: cluster.local
`),
			sanitizedConfig: strings.TrimSpace(`
cluster:
  network:
    dnsDomain: cluster.local
`),
		},
		{
			name: "os admin talos API access",
			config: strings.TrimSpace(`
machine:
  features:
    kubernetesTalosAPIAccess:
      allowedRoles:
        - os:reader
        - os:admin
        - os:operator
`),
			sanitizedConfig: strings.TrimSpace(`
machine:
  features:
    kubernetesTalosAPIAccess:
      allowedRoles:
        - os:reader
        - os:operator
`),
		},
		{
			name: "forbidden documents are dropped whole",
			config: strings.TrimSpace(`
apiVersion: v1alpha1
kind: UnattendedInstallConfig
installer:
  image: example.com/installer:v1.14.0
---
machine:
  network:
    hostname: abcd
---
apiVersion: v1alpha1
kind: KubeAPIServerCAConfig
issuingCA:
  cert: YWFhCg==
  key: YmJiCg==
`),
			sanitizedConfig: strings.TrimSpace(`
machine:
  network:
    hostname: abcd
`),
		},
		{
			name: "forbidden fields behind another document",
			config: strings.TrimSpace(`
apiVersion: v1alpha1
kind: HostnameConfig
hostname: abcd
---
machine:
  token: aaa
`),
			sanitizedConfig: strings.TrimSpace(`
apiVersion: v1alpha1
hostname: abcd
kind: HostnameConfig
`),
		},
		{
			name:            "nothing but forbidden documents",
			config:          "apiVersion: v1alpha1\nkind: UnattendedInstallConfig\ninstaller:\n  image: example.com/installer:v1.14.0",
			sanitizedConfig: "",
		},
		{
			name: "cluster CA and service account signing key",
			config: strings.TrimSpace(`
cluster:
  ca:
    crt: YWFhCg==
    key: YmJiCg==
  serviceAccount:
    key: YmJiCg==
  network:
    dnsDomain: cluster.local
`),
			sanitizedConfig: strings.TrimSpace(`
cluster:
  network:
    dnsDomain: cluster.local
`),
		},
		{
			// a leftover "serviceAccount: {}" would blank the generated key on apply, so the whole
			// patch has to go
			name:            "nothing but the service account signing key",
			config:          "cluster:\n  serviceAccount:\n    key: YmJiCg==",
			sanitizedConfig: "",
		},
		{
			name:            "nothing but an empty service account map",
			config:          "cluster:\n  serviceAccount: {}",
			sanitizedConfig: "",
		},
		{
			name: "service account signing key is stripped from its document",
			config: strings.TrimSpace(`
apiVersion: v1alpha1
kind: KubeServiceAccountConfig
issuer:
  privateKey: LS0tCg==
  issuerURL: https://172.20.0.1:6443
`),
			sanitizedConfig: strings.TrimSpace(`
apiVersion: v1alpha1
issuer:
  issuerURL: https://172.20.0.1:6443
kind: KubeServiceAccountConfig
`),
		},
		{
			// nothing but the kind header would be left, which patches nothing
			name:            "document holding only the service account signing key",
			config:          "apiVersion: v1alpha1\nkind: KubeServiceAccountConfig\nissuer:\n  privateKey: LS0tCg==",
			sanitizedConfig: "",
		},
		{
			name: "os admin talos API access in its own document",
			config: strings.TrimSpace(`
apiVersion: v1alpha1
kind: KubeTalosAPIAccessConfig
allowedRoles:
  - os:reader
  - os:admin
  - os:operator
allowedKubernetesNamespaces:
  - kube-system
`),
			sanitizedConfig: strings.TrimSpace(`
allowedKubernetesNamespaces:
  - kube-system
allowedRoles:
  - os:reader
  - os:operator
apiVersion: v1alpha1
kind: KubeTalosAPIAccessConfig
`),
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			sanitizedPatch, err := omni.SanitizeConfigPatch([]byte(tt.config))
			require.NoError(t, err)
			require.Equal(t, tt.sanitizedConfig, strings.TrimSpace(string(sanitizedPatch)))

			// whatever survives has to be storable as a config patch again
			if len(sanitizedPatch) > 0 {
				require.NoError(t, omni.ValidateConfigPatch(sanitizedPatch))
			}
		})
	}
}
