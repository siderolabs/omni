// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at http://mozilla.org/MPL/2.0/.

package output_test

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/cosi-project/runtime/api/v1alpha1"
	"github.com/cosi-project/runtime/pkg/resource/protobuf"
	"github.com/cosi-project/runtime/pkg/state"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/durationpb"

	"github.com/siderolabs/omni/client/api/omni/specs"
	"github.com/siderolabs/omni/client/pkg/omni/resources/omni"
	"github.com/siderolabs/omni/client/pkg/omnictl/output"
)

// TestNoFormatRendersControlCharacters pins the decision in NewWriter about which
// output formats are filtered.
//
// A resource comes from the API, so its ID is untrusted. The JSON and YAML encoders
// escape control characters themselves, the table and jsonpath writers render values
// verbatim and need the filter. Every format has to come out inert, however it gets there.
func TestNoFormatRendersControlCharacters(t *testing.T) {
	t.Parallel()

	// OSC 52 writes the operator's clipboard, the bare CR overwrites the line omnictl printed itself.
	const payload = "machine\x1b]52;c;RjM=\x07\x1b[2Jjunk\rOVERWRITTEN"

	for _, format := range []string{"table", "yaml", "json", "jsonpath={.metadata.id}"} {
		t.Run(format, func(t *testing.T) {
			t.Parallel()

			var buf bytes.Buffer

			out, err := output.NewWriter(format, &buf, false)
			require.NoError(t, err)

			require.NoError(t, out.WriteResource(omni.NewMachine(payload), state.Created))
			require.NoError(t, out.Flush())

			assert.NotEmpty(t, buf.String())

			for _, r := range buf.String() {
				assert.True(t, r == '\n' || r == '\t' || unicode.IsPrint(r), "rune %U reached the terminal in %s output", r, format)
			}
		})
	}
}

// TestJSONPathScalarEscaped covers the scalar branch of the jsonpath writer, which prints
// the value with no encoder in front of it.
func TestJSONPathScalarEscaped(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer

	out, err := output.NewWriter("jsonpath={.metadata.id}", &buf, false)
	require.NoError(t, err)

	require.NoError(t, out.WriteResource(omni.NewMachine("machine\x1b[2Jwiped"), state.Created))
	require.NoError(t, out.Flush())

	assert.Equal(t, `machine\x1b[2Jwiped`+"\n", buf.String())
}

// TestJSONPathPassthrough makes sure an ordinary value is untouched, so `-o jsonpath=` stays usable from a script.
func TestJSONPathPassthrough(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer

	out, err := output.NewWriter("jsonpath={.metadata.id}", &buf, false)
	require.NoError(t, err)

	require.NoError(t, out.WriteResource(omni.NewMachine("machine-1"), state.Created))
	require.NoError(t, out.Flush())

	assert.Equal(t, "machine-1\n", buf.String())
}

func TestPrettySpec(t *testing.T) {
	t.Parallel()

	cluster := omni.NewCluster("cluster-1")
	cluster.TypedSpec().Value.KubernetesVersion = "1.35.0"
	cluster.TypedSpec().Value.Features = &specs.ClusterSpec_Features{EnableWorkloadProxy: true}
	cluster.TypedSpec().Value.BackupConfiguration = &specs.EtcdBackupConf{Interval: durationpb.New(time.Hour), Enabled: true}

	fromAPI, err := protobuf.FromResource(cluster)
	require.NoError(t, err)

	t.Run("yaml", func(t *testing.T) {
		t.Parallel()

		var buf bytes.Buffer

		out, err := output.NewWriter("yaml", &buf, true)
		require.NoError(t, err)

		require.NoError(t, out.WriteResource(fromAPI, state.Created))
		require.NoError(t, out.Flush())

		_, spec, found := strings.Cut(buf.String(), "\nspec:\n")
		require.True(t, found, buf.String())

		assert.Equal(t, `    kubernetesVersion: 1.35.0
    talosVersion: ""
    features:
        enableWorkloadProxy: true
        diskEncryption: false
        useEmbeddedDiscoveryService: false
        enableNodeAuditSkip: false
        disablePublicDiscoveryService: false
        kubernetes: FEATURE_STATE_UNSPECIFIED
    backupConfiguration:
        interval: 3600s
        enabled: true
`, spec)
	})

	t.Run("json", func(t *testing.T) {
		t.Parallel()

		var buf bytes.Buffer

		out, err := output.NewWriter("json", &buf, true)
		require.NoError(t, err)

		require.NoError(t, out.WriteResource(fromAPI, state.Created))
		require.NoError(t, out.Flush())

		var written struct {
			Spec json.RawMessage `json:"spec"`
		}

		require.NoError(t, json.Unmarshal(buf.Bytes(), &written))

		assert.JSONEq(t,
			`{"kubernetesVersion":"1.35.0","talosVersion":"","features":{"enableWorkloadProxy":true,"diskEncryption":false,"useEmbeddedDiscoveryService":false,`+
				`"enableNodeAuditSkip":false,"disablePublicDiscoveryService":false,"kubernetes":"FEATURE_STATE_UNSPECIFIED"},"backupConfiguration":{"interval":"3600s","enabled":true}}`,
			string(written.Spec),
		)
	})

	t.Run("enum", func(t *testing.T) {
		t.Parallel()

		status := omni.NewClusterMachineStatus("machine-1")
		status.TypedSpec().Value.Stage = specs.ClusterMachineStatusSpec_RUNNING

		var buf bytes.Buffer

		out, err := output.NewWriter("jsonpath={.spec.stage}", &buf, true)
		require.NoError(t, err)

		require.NoError(t, out.WriteResource(status, state.Created))
		require.NoError(t, out.Flush())

		assert.Equal(t, "RUNNING\n", buf.String())
	})
}

func TestPrettySpecNewerOmni(t *testing.T) {
	t.Parallel()

	cluster := omni.NewCluster("cluster-1")
	cluster.TypedSpec().Value.Features = &specs.ClusterSpec_Features{EnableWorkloadProxy: true}

	fromAPI, err := protobuf.FromResource(cluster)
	require.NoError(t, err)

	marshaled, err := fromAPI.Marshal()
	require.NoError(t, err)

	// field 99 of the features, varint 1
	marshaled.Spec.ProtoSpec = append(marshaled.Spec.ProtoSpec, 0x22, 0x05, 0x08, 0x01, 0x98, 0x06, 0x01)
	marshaled.Spec.YamlSpec = strings.Replace(marshaled.Spec.YamlSpec, "enableworkloadproxy: true\n", "enableworkloadproxy: true\n    newfield: 1\n", 1)

	newerOmni, err := protobuf.Unmarshal(marshaled)
	require.NoError(t, err)

	var buf bytes.Buffer

	out, err := output.NewWriter("yaml", &buf, true)
	require.NoError(t, err)

	require.NoError(t, out.WriteResource(newerOmni, state.Created))
	require.NoError(t, out.Flush())

	assert.Contains(t, buf.String(), "    newfield: 1\n")
}

func TestPrettySpecUnregisteredType(t *testing.T) {
	t.Parallel()

	res, err := protobuf.Unmarshal(&v1alpha1.Resource{
		Metadata: &v1alpha1.Metadata{
			Namespace: "infra-provider:test",
			Type:      "Machines.test.provider.sidero.dev",
			Id:        "machine-1",
			Version:   "1",
			Phase:     "running",
		},
		Spec: &v1alpha1.Spec{
			YamlSpec:  "power_state: 1\n",
			ProtoSpec: []byte{0x08, 0x01},
		},
	})
	require.NoError(t, err)

	write := func(prettySpec bool) string {
		var buf bytes.Buffer

		out, err := output.NewWriter("yaml", &buf, prettySpec)
		require.NoError(t, err)

		require.NoError(t, out.WriteResource(res, state.Created))
		require.NoError(t, out.Flush())

		return buf.String()
	}

	assert.Contains(t, write(true), "spec:\n    power_state: 1\n")
	assert.Equal(t, write(false), write(true))
}
