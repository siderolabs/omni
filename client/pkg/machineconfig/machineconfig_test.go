// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at http://mozilla.org/MPL/2.0/.

package machineconfig_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/siderolabs/talos/pkg/machinery/config"
	"github.com/siderolabs/talos/pkg/machinery/config/generate/secrets"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/siderolabs/omni/client/pkg/machineconfig"
)

type runtimeMode struct{}

func (runtimeMode) String() string { return "test" }

func (runtimeMode) RequiresInstall() bool { return false }

func (runtimeMode) InContainer() bool { return false }

func TestGenerateKubernetesDisabled(t *testing.T) {
	t.Parallel()

	versionContract, err := config.ParseContractFromVersion("v1.15.0")
	require.NoError(t, err)

	secretsBundle, err := secrets.NewBundle(secrets.NewClock(), versionContract)
	require.NoError(t, err)

	for _, tt := range []struct {
		name               string
		controlPlane       bool
		kubernetesDisabled bool
	}{
		{name: "control plane", controlPlane: true},
		{name: "worker"},
		{name: "control plane without kubernetes", controlPlane: true, kubernetesDisabled: true},
		{name: "worker without kubernetes", kubernetesDisabled: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			// a cluster without Kubernetes has no Kubernetes version
			kubernetesVersion := "1.35.0"
			if tt.kubernetesDisabled {
				kubernetesVersion = ""
			}

			out, err := machineconfig.Generate(machineconfig.GenerateInput{
				Secrets:                  secretsBundle,
				ClusterID:                "cluster",
				MachineID:                "machine",
				InitialTalosVersion:      "v1.15.0",
				InitialKubernetesVersion: kubernetesVersion,
				SiderolinkEndpoint:       "https://omni.example.org:8090",
				IsControlPlane:           tt.controlPlane,
				KubernetesDisabled:       tt.kubernetesDisabled,
			})
			require.NoError(t, err)

			_, err = out.Config.ValidateAsClient(runtimeMode{})
			require.NoError(t, err)

			kinds := make([]string, 0, len(out.Config.Documents()))

			for _, doc := range out.Config.Documents() {
				kinds = append(kinds, doc.Kind())
			}

			hasKubernetes := slices.ContainsFunc(kinds, func(kind string) bool { return strings.HasPrefix(kind, "Kube") })

			assert.Equal(t, !tt.kubernetesDisabled, hasKubernetes, "documents: %v", kinds)

			if tt.kubernetesDisabled {
				cluster := out.Config.RawV1Alpha1().ClusterConfig //nolint:staticcheck

				assert.True(t, cluster == nil || cluster.EtcdConfig == nil, "etcd config must be absent") //nolint:staticcheck
			}
		})
	}
}
