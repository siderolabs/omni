// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at http://mozilla.org/MPL/2.0/.

package operations_test

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"io"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cosi-project/runtime/pkg/resource"
	"github.com/cosi-project/runtime/pkg/resource/protobuf"
	"github.com/cosi-project/runtime/pkg/safe"
	"github.com/cosi-project/runtime/pkg/state"
	"github.com/cosi-project/runtime/pkg/state/impl/inmem"
	"github.com/siderolabs/gen/maps"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v4"

	"github.com/siderolabs/omni/client/api/omni/specs"
	"github.com/siderolabs/omni/client/pkg/omni/resources/omni"
	"github.com/siderolabs/omni/client/pkg/template/internal/models"
	"github.com/siderolabs/omni/client/pkg/template/operations"
)

//go:embed testdata/export/cluster-template.yaml
var clusterTemplate string

//go:embed testdata/export/cluster-template-with-kernel-args.yaml
var clusterTemplateWithKernelArgs string

//go:embed testdata/export/cluster-resources.yaml
var clusterResources []byte

type resources struct {
	clusters         map[string]*omni.Cluster
	versionContracts map[string]*omni.ClusterConfigVersionContract
	machineSets      map[string]*omni.MachineSet
	machineSetNodes  map[string]*omni.MachineSetNode
	configPatches    map[string]*omni.ConfigPatch
	manifests        map[string]*omni.KubernetesManifestGroup
	healthchecks     map[string]*omni.KubernetesHealthCheck
}

func TestExport(t *testing.T) {
	for _, input := range []struct {
		name              string
		expectedOutput    string
		includeKernelArgs bool
	}{
		{
			name:              "without kernel args",
			includeKernelArgs: false,
			expectedOutput:    clusterTemplate,
		},
		{
			name:              "with kernel args",
			includeKernelArgs: true,
			expectedOutput:    clusterTemplateWithKernelArgs,
		},
	} {
		t.Run(input.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			t.Cleanup(cancel)

			st := buildState(ctx, t)

			// export a template from resources created via the UI
			exportedTemplate := assertTemplate(ctx, t, st, input.expectedOutput, input.includeKernelArgs)

			// sync the exported template back into the state and assert that the state is unchanged
			assertSync(ctx, t, st, exportedTemplate)

			// export a template one more time and assert that it's still the same as the first exported template
			assertTemplate(ctx, t, st, input.expectedOutput, input.includeKernelArgs)
		})
	}
}

// assertSync asserts that the state is unchanged after syncing back the exported template.
func assertSync(ctx context.Context, t *testing.T, st state.State, exportedTemplate string) {
	var sb strings.Builder

	resourcesBeforeSync := readResources(ctx, t, st)

	err := operations.SyncTemplate(ctx, strings.NewReader(exportedTemplate), &sb, st, operations.SyncOptions{}, nil)
	require.NoError(t, err)

	resourcesAfterSync := readResources(ctx, t, st)

	assert.ElementsMatch(t, maps.Keys(resourcesBeforeSync.clusters), maps.Keys(resourcesAfterSync.clusters))
	assert.ElementsMatch(t, maps.Keys(resourcesBeforeSync.versionContracts), maps.Keys(resourcesAfterSync.versionContracts))
	assert.ElementsMatch(t, maps.Keys(resourcesBeforeSync.machineSets), maps.Keys(resourcesAfterSync.machineSets))
	assert.ElementsMatch(t, maps.Keys(resourcesBeforeSync.machineSetNodes), maps.Keys(resourcesAfterSync.machineSetNodes))
	assert.ElementsMatch(t, maps.Keys(resourcesBeforeSync.configPatches), maps.Keys(resourcesAfterSync.configPatches))
	assert.ElementsMatch(t, maps.Keys(resourcesBeforeSync.manifests), maps.Keys(resourcesAfterSync.manifests))
	assert.ElementsMatch(t, maps.Keys(resourcesBeforeSync.healthchecks), maps.Keys(resourcesAfterSync.healthchecks))

	// we expect everything other than config patches and manifests to be completely unchanged
	assertVersionsUnchanged(t, resourcesBeforeSync.clusters, resourcesAfterSync.clusters)
	assertVersionsUnchanged(t, resourcesBeforeSync.versionContracts, resourcesAfterSync.versionContracts)
	assertVersionsUnchanged(t, resourcesBeforeSync.machineSets, resourcesAfterSync.machineSets)
	assertVersionsUnchanged(t, resourcesBeforeSync.machineSetNodes, resourcesAfterSync.machineSetNodes)
	assertVersionsUnchanged(t, resourcesBeforeSync.healthchecks, resourcesAfterSync.healthchecks)

	// config patches might be updated due to discrepancies between how the cluster templates and the frontend generate them, e.g.:
	// they might differ in the indentation/comments of the patch data, so we do a yaml-equality check on data instead of byte-equality.
	assertConfigPatches(t, resourcesBeforeSync.configPatches, resourcesAfterSync.configPatches)
}

func assertVersionsUnchanged[T resource.Resource](t *testing.T, before map[resource.ID]T, after map[resource.ID]T) {
	for _, beforeResource := range before {
		afterResource := after[beforeResource.Metadata().ID()]

		assert.Equal(t, beforeResource.Metadata().Version(), afterResource.Metadata().Version(), "resource version changed for resource: %q", beforeResource.Metadata())
	}
}

func assertConfigPatches(t *testing.T, before map[string]*omni.ConfigPatch, after map[string]*omni.ConfigPatch) {
	getPatchData := func(patch *omni.ConfigPatch) string {
		buffer, err := patch.TypedSpec().Value.GetUncompressedData()
		require.NoError(t, err)

		defer buffer.Free()

		return string(buffer.Data())
	}

	for _, beforeConfigPatch := range before {
		afterConfigPatch := after[beforeConfigPatch.Metadata().ID()]

		if beforeConfigPatch.Metadata().Version().Equal(afterConfigPatch.Metadata().Version()) {
			continue
		}

		assert.Equal(t, beforeConfigPatch.Metadata().Labels(), afterConfigPatch.Metadata().Labels(), "labels changed for resource: %q", beforeConfigPatch.Metadata())
		assert.Equal(t, beforeConfigPatch.Metadata().Annotations(), afterConfigPatch.Metadata().Annotations(), "annotations changed for resource: %q", beforeConfigPatch.Metadata())

		beforeData := getPatchData(beforeConfigPatch)
		afterData := getPatchData(afterConfigPatch)

		assert.YAMLEq(t, beforeData, afterData,
			"config patch data changed for resource: %q", beforeConfigPatch.Metadata())
	}
}

func readResources(ctx context.Context, t *testing.T, st state.State) resources {
	clusterList, err := safe.StateListAll[*omni.Cluster](ctx, st)
	require.NoError(t, err)

	versionContractList, err := safe.StateListAll[*omni.ClusterConfigVersionContract](ctx, st)
	require.NoError(t, err)

	machineSetList, err := safe.StateListAll[*omni.MachineSet](ctx, st)
	require.NoError(t, err)

	machineSetNodeList, err := safe.StateListAll[*omni.MachineSetNode](ctx, st)
	require.NoError(t, err)

	configPatchList, err := safe.StateListAll[*omni.ConfigPatch](ctx, st)
	require.NoError(t, err)

	manifestList, err := safe.StateListAll[*omni.KubernetesManifestGroup](ctx, st)
	require.NoError(t, err)

	healthcheckList, err := safe.StateListAll[*omni.KubernetesHealthCheck](ctx, st)
	require.NoError(t, err)

	return resources{
		clusters:         listToMap(clusterList),
		versionContracts: listToMap(versionContractList),
		machineSets:      listToMap(machineSetList),
		machineSetNodes:  listToMap(machineSetNodeList),
		configPatches:    listToMap(configPatchList),
		manifests:        listToMap(manifestList),
		healthchecks:     listToMap(healthcheckList),
	}
}

func assertTemplate(ctx context.Context, t *testing.T, st state.State, expected string, includeKernelArgs bool) string {
	var sb strings.Builder

	modelList, err := operations.ExportTemplate(ctx, st, "export-test", includeKernelArgs, &sb)
	require.NoError(t, err)

	assertAllFieldsSet(t, modelList, includeKernelArgs)

	exportedTemplate := sb.String()

	t.Logf("exported template: %q", exportedTemplate)

	assert.Equal(t, expected, exportedTemplate)

	return exportedTemplate
}

// assertAllFieldsSet asserts that all fields of the models are set at least once.
// This is to ensure that the exporter is handling all fields of the models as new fields are added.
func assertAllFieldsSet(t *testing.T, modelList models.List, includeKernelArgs bool) {
	machineSetTypeName := reflect.TypeFor[models.MachineSet]().String()
	modelFieldToIsZero := make(map[string]bool)

	for _, model := range modelList {
		modelValue := reflect.ValueOf(model).Elem()
		modelType := modelValue.Type()
		remainingMachineSetFieldCount := 0

		for _, visibleField := range reflect.VisibleFields(modelType) {
			modelField := modelType.String() + "." + visibleField.Name

			// if the field belongs to the MachineSet struct, we do not want to check twice for ControlPlane and Workers types
			if visibleField.Anonymous && visibleField.Type.String() == machineSetTypeName {
				remainingMachineSetFieldCount = len(reflect.VisibleFields(visibleField.Type))
			} else {
				remainingMachineSetFieldCount--
			}

			if remainingMachineSetFieldCount >= 0 { // the field belongs to the MachineSet Anonymous field
				modelField = machineSetTypeName + "." + visibleField.Name
			}

			if isZero, ok := modelFieldToIsZero[modelField]; !ok || isZero {
				modelFieldToIsZero[modelField] = modelValue.FieldByName(visibleField.Name).IsZero()
			}
		}
	}

	excludedFields := []string{"models.Cluster.KernelArgs", "models.MachineSet.KernelArgs"}
	if !includeKernelArgs {
		excludedFields = append(excludedFields, "models.Machine.KernelArgs")
	}

	for modelField, isZero := range modelFieldToIsZero {
		if slices.Contains(excludedFields, modelField) {
			continue
		}

		assert.False(t, isZero, "field %q was never set, is the field handled by the exporter?", modelField)
	}
}

func buildState(ctx context.Context, t *testing.T) state.State {
	st := state.WrapCore(inmem.NewState())
	dec := yaml.NewDecoder(bytes.NewReader(clusterResources))

	for {
		var res protobuf.YAMLResource

		err := dec.Decode(&res)
		if errors.Is(err, io.EOF) {
			break
		}

		require.NoError(t, err)

		require.NoError(t, st.Create(ctx, res.Resource(), state.WithCreateOwner(res.Resource().Metadata().Owner())))
	}

	return st
}

func listToMap[T resource.Resource](list safe.List[T]) map[resource.ID]T {
	result := make(map[resource.ID]T, list.Len())

	for value := range list.All() {
		result[value.Metadata().ID()] = value
	}

	return result
}

func TestExportWithoutKubernetes(t *testing.T) {
	t.Parallel()

	disabled := specs.FeatureState_FEATURE_STATE_DISABLED

	for _, tt := range []struct {
		modify      func(cluster *omni.Cluster, machineSet *omni.MachineSet, node *omni.MachineSetNode)
		name        string
		expectedErr string
	}{
		{
			name: "cluster",
			modify: func(cluster *omni.Cluster, _ *omni.MachineSet, _ *omni.MachineSetNode) {
				cluster.TypedSpec().Value.KubernetesVersion = ""
				cluster.TypedSpec().Value.Features = &specs.ClusterSpec_Features{Kubernetes: disabled}
			},
			expectedErr: `exporting the cluster "no-k8s" without Kubernetes is not supported yet`,
		},
		{
			name: "machine set",
			modify: func(_ *omni.Cluster, machineSet *omni.MachineSet, _ *omni.MachineSetNode) {
				machineSet.TypedSpec().Value.Kubernetes = disabled
			},
			expectedErr: `exporting the machine set "no-k8s-workers" without Kubernetes is not supported yet`,
		},
		{
			name: "machine",
			modify: func(_ *omni.Cluster, _ *omni.MachineSet, node *omni.MachineSetNode) {
				node.TypedSpec().Value.Kubernetes = disabled
			},
			expectedErr: `exporting the machine "worker-1" without Kubernetes is not supported yet`,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			t.Cleanup(cancel)

			st := state.WrapCore(inmem.NewState())

			cluster := omni.NewCluster("no-k8s")
			cluster.TypedSpec().Value.TalosVersion = "1.15.0"
			cluster.TypedSpec().Value.KubernetesVersion = "1.35.0"

			controlPlanes := omni.NewMachineSet(omni.ControlPlanesResourceID("no-k8s"))
			controlPlanes.Metadata().Labels().Set(omni.LabelCluster, "no-k8s")
			controlPlanes.Metadata().Labels().Set(omni.LabelControlPlaneRole, "")

			workers := omni.NewMachineSet(omni.WorkersResourceID("no-k8s"))
			workers.Metadata().Labels().Set(omni.LabelCluster, "no-k8s")
			workers.Metadata().Labels().Set(omni.LabelWorkerRole, "")

			node := omni.NewMachineSetNode("worker-1", workers)

			tt.modify(cluster, workers, node)

			for _, res := range []resource.Resource{cluster, controlPlanes, workers, node} {
				require.NoError(t, st.Create(ctx, res))
			}

			_, err := operations.ExportTemplate(ctx, st, "no-k8s", false, io.Discard)
			require.EqualError(t, err, tt.expectedErr)
		})
	}
}
