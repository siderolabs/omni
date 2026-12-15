// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at http://mozilla.org/MPL/2.0/.

package omnictl //nolint:testpackage

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"testing"
	"time"

	"github.com/cosi-project/runtime/pkg/resource"
	"github.com/cosi-project/runtime/pkg/resource/protobuf"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v4"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/durationpb"

	"github.com/siderolabs/omni/client/api/omni/specs"
	"github.com/siderolabs/omni/client/pkg/omni/resources/common"
	"github.com/siderolabs/omni/client/pkg/omni/resources/omni"
	"github.com/siderolabs/omni/client/pkg/omnictl/output"
)

func TestDecodeSpecFormats(t *testing.T) {
	t.Parallel()

	cluster := omni.NewCluster("cluster-1")
	cluster.TypedSpec().Value.KubernetesVersion = "1.35.0"
	cluster.TypedSpec().Value.Features = &specs.ClusterSpec_Features{EnableWorkloadProxy: true}
	cluster.TypedSpec().Value.BackupConfiguration = &specs.EtcdBackupConf{Interval: durationpb.New(time.Hour), Enabled: true}

	machineStatus := omni.NewMachineStatus("machine-1")
	machineStatus.TypedSpec().Value.Role = specs.MachineStatusSpec_CONTROL_PLANE
	machineStatus.TypedSpec().Value.ImageLabels = map[string]string{"Region": "eu"}
	machineStatus.TypedSpec().Value.Hardware = &specs.MachineStatusSpec_HardwareStatus{MemoryTotalBytes: 8589934592}

	configPatch := omni.NewConfigPatch("patch-1")
	require.NoError(t, configPatch.TypedSpec().Value.SetUncompressedData([]byte("machine:\n  network: {}\n")))

	for _, res := range []resource.Resource{cluster, machineStatus, configPatch} {
		want, err := marshalResourceCanonical(res)
		require.NoError(t, err)

		for _, prettySpec := range []bool{false, true} {
			// ProtoReflect writes to the spec, so parallel subtests cannot share it
			resCopy := res.DeepCopy()

			t.Run(res.Metadata().Type()+"/pretty spec "+strconv.FormatBool(prettySpec), func(t *testing.T) {
				t.Parallel()

				yamlRes, err := output.MarshalYAML(resCopy, prettySpec)
				require.NoError(t, err)

				data, err := yaml.Marshal(yamlRes)
				require.NoError(t, err)

				decoded, err := decodeEditedResources(data, prettySpec)
				require.NoError(t, err)
				require.Len(t, decoded, 1)

				got, err := marshalResourceCanonical(decoded[0])
				require.NoError(t, err)

				assert.Equal(t, string(want), string(got))
			})
		}
	}
}

func TestDecodeSpecUserManagedTypes(t *testing.T) {
	t.Parallel()

	for _, resType := range common.UserManagedResourceTypes {
		res, err := protobuf.CreateResource(resType)
		require.NoError(t, err)

		*res.Metadata() = resource.NewMetadata("default", resType, "id-1", resource.VersionUndefined)

		require.NoError(t, json.Unmarshal([]byte("{}"), res.Spec()))

		msg, ok, err := output.ProtoSpec(res)
		require.NoError(t, err)

		// specs with a hand-written YAML format are covered by TestDecodeSpecFormats
		if ok {
			fillMessage(msg.ProtoReflect(), 0)
		}

		want, err := marshalResourceCanonical(res)
		require.NoError(t, err)

		fromAPI, err := protobuf.FromResource(res)
		require.NoError(t, err)

		for _, prettySpec := range []bool{false, true} {
			t.Run(resType+"/pretty spec "+strconv.FormatBool(prettySpec), func(t *testing.T) {
				t.Parallel()

				yamlRes, err := output.MarshalYAML(fromAPI, prettySpec)
				require.NoError(t, err)

				data, err := yaml.Marshal(yamlRes)
				require.NoError(t, err)

				decoded, err := decodeEditedResources(data, prettySpec)
				require.NoError(t, err)
				require.Len(t, decoded, 1)

				got, err := marshalResourceCanonical(decoded[0])
				require.NoError(t, err)

				assert.Equal(t, string(want), string(got))
			})
		}
	}
}

// fillMessage sets every field to a non-zero value, the first member of each oneof, and nested messages up to a depth of three.
func fillMessage(msg protoreflect.Message, depth int) {
	fields := msg.Descriptor().Fields()

	for i := range fields.Len() {
		field := fields.Get(i)

		if oneof := field.ContainingOneof(); oneof != nil && msg.WhichOneof(oneof) != nil {
			continue
		}

		if field.Message() != nil && !field.IsMap() && depth >= 3 {
			continue
		}

		switch {
		case field.IsList():
			list := msg.Mutable(field).List()
			list.Append(fillValue(field, list.NewElement(), depth))
		case field.IsMap():
			mapValue := msg.Mutable(field).Map()
			mapValue.Set(fillValue(field.MapKey(), protoreflect.Value{}, depth).MapKey(), fillValue(field.MapValue(), mapValue.NewValue(), depth))
		default:
			msg.Set(field, fillValue(field, msg.NewField(field), depth))
		}
	}
}

func fillValue(field protoreflect.FieldDescriptor, empty protoreflect.Value, depth int) protoreflect.Value {
	switch field.Kind() { //nolint:exhaustive
	case protoreflect.MessageKind, protoreflect.GroupKind:
		if depth < 3 {
			fillMessage(empty.Message(), depth+1)
		}

		return empty
	case protoreflect.BoolKind:
		return protoreflect.ValueOfBool(true)
	case protoreflect.EnumKind:
		values := field.Enum().Values()

		return protoreflect.ValueOfEnum(values.Get(values.Len() - 1).Number())
	case protoreflect.Int32Kind, protoreflect.Sint32Kind, protoreflect.Sfixed32Kind:
		return protoreflect.ValueOfInt32(7)
	case protoreflect.Int64Kind, protoreflect.Sint64Kind, protoreflect.Sfixed64Kind:
		return protoreflect.ValueOfInt64(7)
	case protoreflect.Uint32Kind, protoreflect.Fixed32Kind:
		return protoreflect.ValueOfUint32(7)
	case protoreflect.Uint64Kind, protoreflect.Fixed64Kind:
		return protoreflect.ValueOfUint64(7)
	case protoreflect.FloatKind:
		return protoreflect.ValueOfFloat32(1.5)
	case protoreflect.DoubleKind:
		return protoreflect.ValueOfFloat64(1.5)
	case protoreflect.BytesKind:
		return protoreflect.ValueOfBytes([]byte("value"))
	default:
		return protoreflect.ValueOfString("value")
	}
}

const clusterMetadataYAML = `metadata:
    namespace: default
    type: Clusters.omni.sidero.dev
    id: cluster-1
    version: 1
    owner:
    phase: running
`

func TestDecodeSpecErrors(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name        string
		spec        string
		errContains string
		prettySpec  bool
	}{
		{
			name:        "misspelled pretty field",
			spec:        "spec:\n    kubernetesVersio: 1.35.0\n    talosVersion: 1.13.0\n",
			errContains: `unknown field "kubernetesVersio" (a spec in the default format needs --pretty-spec=false)`,
			prettySpec:  true,
		},
		{
			name:        "misspelled default field",
			spec:        "spec:\n    kubernetesversio: 1.35.0\n    talosversion: 1.13.0\n",
			errContains: "field kubernetesversio not found",
		},
		{
			name:        "pretty spec without the flag",
			spec:        "spec:\n    kubernetesVersion: 1.35.0\n",
			errContains: "field kubernetesVersion not found in type specs.ClusterSpec (a spec in the pretty format needs --pretty-spec)",
		},
		{
			name:        "default spec with the flag",
			spec:        "spec:\n    kubernetesversion: 1.35.0\n",
			errContains: `unknown field "kubernetesversion" (a spec in the default format needs --pretty-spec=false)`,
			prettySpec:  true,
		},
		{
			name:        "mixed spec with the flag",
			spec:        "spec:\n    kubernetesVersion: 1.35.0\n    talosversion: 1.13.0\n",
			errContains: `unknown field "talosversion"`,
			prettySpec:  true,
		},
		{
			name:        "mixed spec without the flag",
			spec:        "spec:\n    kubernetesVersion: 1.35.0\n    talosversion: 1.13.0\n",
			errContains: "field kubernetesVersion not found",
		},
		{
			name:        "misspelled spec key",
			spec:        "spe:\n    kubernetesVersion: 1.35.0\n",
			errContains: "expected a mapping with only metadata and spec",
		},
		{
			name:        "empty spec",
			spec:        "spec:\n",
			errContains: "expected a mapping with only metadata and spec",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			_, err := decodeEditedResources([]byte(clusterMetadataYAML+tt.spec), tt.prettySpec)
			require.ErrorContains(t, err, tt.errContains)

			assert.NotContains(t, err.Error(), "\u00a0")
		})
	}
}

func TestDecodeSpecNumericMapKey(t *testing.T) {
	t.Parallel()

	decoded, err := decodeEditedResources([]byte(`metadata:
    namespace: default
    type: MachineStatuses.omni.sidero.dev
    id: machine-1
    version: 1
    owner:
    phase: running
spec:
    imageLabels:
        100: eu
`), true)
	require.NoError(t, err)
	require.Len(t, decoded, 1)

	machineStatus, ok := decoded[0].(*omni.MachineStatus)
	require.True(t, ok)

	assert.Equal(t, map[string]string{"100": "eu"}, machineStatus.TypedSpec().Value.ImageLabels)
}

func TestDecodeEmptyDocument(t *testing.T) {
	t.Parallel()

	decoded, err := decodeEditedResources([]byte(clusterMetadataYAML+"spec:\n    kubernetesversion: 1.35.0\n---\n"), false)
	require.NoError(t, err)
	require.Len(t, decoded, 1)
	require.NotNil(t, decoded[0])
}

func TestDecodeSpecDateString(t *testing.T) {
	t.Parallel()

	decoded, err := decodeEditedResources([]byte(clusterMetadataYAML+"spec:\n    kubernetesVersion: 2024-01-01\n"), true)
	require.NoError(t, err)
	require.Len(t, decoded, 1)

	cluster, ok := decoded[0].(*omni.Cluster)
	require.True(t, ok)

	assert.Equal(t, "2024-01-01", cluster.TypedSpec().Value.KubernetesVersion)
}

func TestDiscoverFiles(t *testing.T) {
	t.Parallel()

	tests := []struct {
		setupFiles    map[string]string
		name          string
		inputPath     string
		errorContains string
		expected      []string
		expectError   bool
	}{
		{
			name: "single yaml file",
			setupFiles: map[string]string{
				"config.yaml": "metadata:\n  type: test",
			},
			inputPath: "config.yaml",
			expected:  []string{"config.yaml"},
		},
		{
			name: "single yml file",
			setupFiles: map[string]string{
				"config.yml": "metadata:\n  type: test",
			},
			inputPath: "config.yml",
			expected:  []string{"config.yml"},
		},
		{
			name: "directory with multiple yaml files",
			setupFiles: map[string]string{
				"config1.yaml": "metadata:\n  type: test1",
				"config2.yaml": "metadata:\n  type: test2",
				"config3.yml":  "metadata:\n  type: test3",
			},
			inputPath: ".",
			expected:  []string{"config1.yaml", "config2.yaml", "config3.yml"},
		},
		{
			name: "directory with subdirectories",
			setupFiles: map[string]string{
				"config1.yaml":             "metadata:\n  type: test1",
				"subdir/config2.yaml":      "metadata:\n  type: test2",
				"subdir/config3.yml":       "metadata:\n  type: test3",
				"deep/nested/config4.yaml": "metadata:\n  type: test4",
			},
			inputPath: ".",
			expected: []string{
				"config1.yaml",
				"subdir/config2.yaml",
				"subdir/config3.yml",
				"deep/nested/config4.yaml",
			},
		},
		{
			name: "directory with non-yaml files",
			setupFiles: map[string]string{
				"config.yaml": "metadata:\n  type: test",
				"readme.md":   "# README",
				"script.sh":   "#!/bin/bash",
				"data.json":   "{}",
				"config.txt":  "some config",
				"Makefile":    "all:",
			},
			inputPath: ".",
			expected:  []string{"config.yaml"},
		},
		{
			name: "empty directory",
			setupFiles: map[string]string{
				".gitkeep": "",
			},
			inputPath:     ".",
			expectError:   true,
			errorContains: "no YAML files found",
		},
		{
			name: "directory with only subdirectories, no yaml files",
			setupFiles: map[string]string{
				"subdir1/.gitkeep": "",
				"subdir2/.gitkeep": "",
			},
			inputPath:     ".",
			expectError:   true,
			errorContains: "no YAML files found",
		},
		{
			name: "mixed case extensions",
			setupFiles: map[string]string{
				"config1.YAML": "metadata:\n  type: test1",
				"config2.YML":  "metadata:\n  type: test2",
				"config3.Yaml": "metadata:\n  type: test3",
				"config4.yaml": "metadata:\n  type: test4",
			},
			inputPath: ".",
			expected:  []string{"config1.YAML", "config2.YML", "config3.Yaml", "config4.yaml"},
		},
		{
			name:          "non-existent path",
			setupFiles:    map[string]string{},
			inputPath:     "does-not-exist",
			expectError:   true,
			errorContains: "no such file or directory",
		},
		{
			name: "deeply nested structure",
			setupFiles: map[string]string{
				"a/b/c/d/e/config.yaml": "metadata:\n  type: deep",
				"config.yaml":           "metadata:\n  type: root",
			},
			inputPath: ".",
			expected:  []string{"a/b/c/d/e/config.yaml", "config.yaml"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			tmpDir := t.TempDir()

			// Setup files
			for path, content := range tt.setupFiles {
				fullPath := filepath.Join(tmpDir, path)
				require.NoError(t, os.MkdirAll(filepath.Dir(fullPath), 0o755))
				require.NoError(t, os.WriteFile(fullPath, []byte(content), 0o644))
			}

			// Determine input path
			inputPath := filepath.Join(tmpDir, tt.inputPath)

			result, err := discoverFiles(inputPath)

			if tt.expectError {
				require.Error(t, err)

				if tt.errorContains != "" {
					assert.Contains(t, err.Error(), tt.errorContains)
				}

				return
			}

			require.NoError(t, err)

			// Convert result to relative paths for comparison
			var relPaths []string

			for _, absPath := range result {
				relPath, err := filepath.Rel(tmpDir, absPath)
				require.NoError(t, err)

				relPaths = append(relPaths, relPath)
			}

			sort.Strings(relPaths)
			sort.Strings(tt.expected)

			assert.Equal(t, tt.expected, relPaths)
		})
	}
}
