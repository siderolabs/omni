// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at http://mozilla.org/MPL/2.0/.

package template_test

import (
	"bytes"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cosi-project/runtime/pkg/resource"
	"github.com/cosi-project/runtime/pkg/state"
	"github.com/cosi-project/runtime/pkg/state/impl/inmem"
	"github.com/siderolabs/gen/xslices"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v4"

	"github.com/siderolabs/omni/client/api/omni/specs"
	"github.com/siderolabs/omni/client/pkg/compression"
	"github.com/siderolabs/omni/client/pkg/omni/resources"
	"github.com/siderolabs/omni/client/pkg/omni/resources/omni"
	"github.com/siderolabs/omni/client/pkg/template"
)

//go:embed testdata/cluster1.yaml
var cluster1 []byte

//go:embed testdata/cluster2.yaml
var cluster2 []byte

//go:embed testdata/cluster3.yaml
var cluster3 []byte

//go:embed testdata/cluster-with-kernel-args.yaml
var clusterWithKernelArgs []byte

//go:embed testdata/cluster-with-manifests.yaml
var clusterWithManifests []byte

//go:embed testdata/cluster-with-healthchecks.yaml
var clusterWithKubernetesHealthChecks []byte

//go:embed testdata/cluster-inline-bytes.yaml
var clusterInlineBytes []byte

//go:embed testdata/cluster-invalid-manifests1.yaml
var clusterInvalidManifests1 []byte

//go:embed testdata/cluster-invalid-manifests2.yaml
var clusterInvalidManifests2 []byte

//go:embed testdata/cluster-invalid-manifests3.yaml
var clusterInvalidManifests3 []byte

//go:embed testdata/cluster-valid-bootstrapspec.yaml
var clusterValidBootstrapSpec []byte

//go:embed testdata/cluster-bad-yaml1.yaml
var clusterBadYAML1 []byte

//go:embed testdata/cluster-bad-yaml2.yaml
var clusterBadYAML2 []byte

//go:embed testdata/cluster-bad-yaml3.yaml
var clusterBadYAML3 []byte

//go:embed testdata/cluster-invalid1.yaml
var clusterInvalid1 []byte

//go:embed testdata/cluster-invalid2.yaml
var clusterInvalid2 []byte

//go:embed testdata/cluster-invalid3.yaml
var clusterInvalid3 []byte

//go:embed testdata/cluster-invalid4.yaml
var clusterInvalid4 []byte

//go:embed testdata/cluster-invalid-bootstrapspec.yaml
var clusterInvalidBootstrapSpec []byte

//go:embed testdata/cluster1-resources.yaml
var cluster1Resources []byte

//go:embed testdata/cluster2-resources.yaml
var cluster2Resources []byte

//go:embed testdata/cluster3-resources.yaml
var cluster3Resources []byte

//go:embed testdata/cluster-autoscaled.yaml
var clusterAutoscaled []byte

//go:embed testdata/cluster-autoscaled-resources.yaml
var clusterAutoscaledResources []byte

//go:embed testdata/cluster-valid-bootstrapspec-resources.yaml
var clusterValidBootstrapSpecResources []byte

//go:embed testdata/cluster-with-kernel-args-resources.yaml
var clusterWithKernelArgsResources []byte

//go:embed testdata/cluster-with-manifests-resources.yaml
var clusterWithManifestsResources []byte

// clusterWithParentDirPatch is a minimal template that references a patch file outside
// the testdata directory, at client/pkg/testdata/parent-patch.yaml.
var clusterWithParentDirPatch = []byte(`kind: Cluster
name: parent-dir-test
kubernetes:
  version: v1.30.0
talos:
  version: v1.7.0
patches:
  - file: ../../testdata/parent-patch.yaml
---
kind: ControlPlane
machines:
  - aaaaaaaa-1111-2222-3333-444444444444
---
kind: Workers
machines:
  - bbbbbbbb-1111-2222-3333-444444444444
`)

func TestLoad(t *testing.T) {
	for _, tt := range []struct { //nolint:govet
		name          string
		data          []byte
		expectedError string
	}{
		{
			name: "cluster1",
			data: cluster1,
		},
		{
			name: "cluster2",
			data: cluster2,
		},
		{
			name: "clusterWithManifests",
			data: clusterWithManifests,
		},
		{
			name: "clusterWithKubernetesHealthChecks",
			data: clusterWithKubernetesHealthChecks,
		},
		{
			name: "clusterInlineBytes",
			data: clusterInlineBytes,
		},
		{
			name:          "clusterBadYAML1",
			data:          clusterBadYAML1,
			expectedError: "error decoding document at line 1:1: yaml: construct errors: line 7: field containerd not found in type models.Cluster",
		},
		{
			name:          "clusterBadYAML2",
			data:          clusterBadYAML2,
			expectedError: "error in document at line 1:1: unknown model kind \"FunnyCluster\"",
		},
		{
			name:          "clusterBadYAML3",
			data:          clusterBadYAML3,
			expectedError: "error in document at line 1:1: kind field not found",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := template.Load(bytes.NewReader(tt.data))
			if tt.expectedError == "" {
				require.NoError(t, err)
			} else {
				require.EqualError(t, err, tt.expectedError)
			}
		})
	}
}

func TestValidate(t *testing.T) {
	t.Chdir("testdata")

	root, err := os.OpenRoot(".")
	require.NoError(t, err)

	t.Cleanup(func() { root.Close() }) //nolint:errcheck

	for _, tt := range []struct { //nolint:govet
		name          string
		data          []byte
		expectedError string
	}{
		{
			name: "cluster1",
			data: cluster1,
		},
		{
			name: "cluster2",
			data: cluster2,
		},
		{
			name: "cluster3",
			data: cluster3,
		},
		{
			name: "clusterWithKernelArgs",
			data: clusterWithKernelArgs,
		},
		{
			name: "clusterWithManifests",
			data: clusterWithManifests,
		},
		{
			name: "clusterWithKubernetesHealthChecks",
			data: clusterWithKubernetesHealthChecks,
		},
		{
			name: "clusterInlineBytes",
			data: clusterInlineBytes,
		},
		{
			name: "clusterInvalidManifests1",
			data: clusterInvalidManifests1,
			expectedError: `1 error occurred:
	* error validating cluster "bad-manifest-cluster": 1 error occurred:
	* kubernetes manifest "missing-mode" mode is not set`,
		},
		{
			name: "clusterInvalidManifests2",
			data: clusterInvalidManifests2,
			expectedError: `1 error occurred:
	* error validating cluster "bad-manifest-cluster": 1 error occurred:
	* path and inline are mutually exclusive`,
		},
		{
			name: "clusterInvalidManifests3",
			data: clusterInvalidManifests3,
			expectedError: `1 error occurred:
	* error validating cluster "bad-manifest-cluster": 1 error occurred:
	* kubernetes manifest name is empty`,
		},
		{
			name: "clusterInvalid1",
			data: clusterInvalid1,
			expectedError: `5 errors occurred:
	* error validating cluster "my first cluster": 5 errors occurred:
	* name should only contain letters, digits, dashes and underscores
	* error validating Kubernetes version: 1 error occurred:
	* version should be in semver format: Invalid character(s) found in major number "N"


	* error validating Talos version: 1 error occurred:
	* version should be in semver format: Invalid character(s) found in patch number "0gamma.0"


	* patch "does-not-exist.yaml" is invalid: 1 error occurred:
	* failed to access "does-not-exist.yaml": openat does-not-exist.yaml: no such file or directory


	* patch "" is invalid: 1 error occurred:
	* either name or idOverride is required for inline patches




	* controlplane is invalid: 4 errors occurred:
	* updateStrategy is not allowed in the controlplane
	* deleteStrategy is not allowed in the controlplane
	* patch "patches/invalid.yaml" is invalid: 1 error occurred:
	* failed to validate patch "patches/invalid.yaml": error decoding document /v1alpha1/ (line 1): missing kind


	* patch "kubespan-enabled" is invalid: 1 error occurred:
	* failed to validate inline patch "kubespan-enabled": error decoding document /v1alpha1/ (line 1): unknown keys found during decoding:
machine:
    network:
        kubespan:
            running: true





	* machines [4aed1106-6f44-4be9-9796-d4b5b0b5b0b0] are used in both controlplane and workers
	* machine "630d882a-51a8-48b3-ae00-90c5b0b5b0b0" is not used in controlplane or workers
	* machine "430d882a-51a8-48b3-ae00-90c5b0b5b0b0" is locked and used in controlplane

`,
		},
		{
			name: "clusterInvalid2",
			data: clusterInvalid2,
			expectedError: `3 errors occurred:
	* error validating cluster "": 4 errors occurred:
	* name is required
	* error validating Kubernetes version: 1 error occurred:
	* version is required


	* error validating Talos version: 1 error occurred:
	* version is required


	* patch "" is invalid: 1 error occurred:
	* path or inline is required




	* controlplane is invalid: 1 error occurred:
	* patch "patches/prohibited.yaml" is invalid: 1 error occurred:
	* failed to validate patch "patches/prohibited.yaml": 1 error occurred:
	* overriding "machine.token" is not allowed in the config patch






	* template should contain 1 controlplane, got 2

`,
		},
		{
			name: "clusterInvalid3",
			data: clusterInvalid3,
			expectedError: `3 errors occurred:
	* controlplane is invalid: 1 error occurred:
	* custom name is not allowed in the controlplane


	* duplicate workers with name "additional-1"
	* machine "b1ed45d8-4e79-4a07-a29a-b1b075843d41" is used in multiple workers: ["additional-1" "additional-2"]

`,
		},
		{
			name: "clusterInvalid4",
			data: clusterInvalid4,
			expectedError: `2 errors occurred:
	* error validating cluster "my-first-cluster": 1 error occurred:
	* disk encryption is supported only for Talos version >= 1.5.0


	* workers is invalid: 1 error occurred:
	* machine set can not have both machines and machine class defined`,
		},
		{
			name: "clusterInvalidBootstrapSpec",
			data: clusterInvalidBootstrapSpec,
			expectedError: `2 errors occurred:
	* controlplane is invalid: 2 errors occurred:
	* clusterUUID is required in bootstrapSpec
	* snapshot is required in bootstrapSpec


	* workers is invalid: 1 error occurred:
	* bootstrapSpec is not allowed in workers`,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			templ, err := template.Load(bytes.NewReader(tt.data), template.WithRoot(root))
			require.NoError(t, err)

			err = templ.Validate()
			if tt.expectedError == "" {
				require.NoError(t, err)

				return
			}

			printMode := false
			if printMode {
				fmt.Printf("ACTUAL ERROR:\n%s\n", err.Error())

				return
			}

			require.Equal(t, strings.TrimSpace(tt.expectedError), strings.TrimSpace(err.Error()), err.Error())
		})
	}
}

func TestTranslate(t *testing.T) {
	// DO NOT ADD t.Parallel() HERE, as this test modifies global compression config.
	// Replace the global compression config temporarily to disable compression.
	originalCompressionConfig := specs.GetCompressionConfig()

	compressionConfig, err := compression.BuildConfig(false, false, false)
	require.NoError(t, err)

	specs.SetCompressionConfig(compressionConfig)
	defer specs.SetCompressionConfig(originalCompressionConfig)

	t.Chdir("testdata")

	root, err := os.OpenRoot(".")
	require.NoError(t, err)

	t.Cleanup(func() { root.Close() }) //nolint:errcheck

	for _, tt := range []struct {
		name     string
		template []byte
		expected []byte
	}{
		{
			name:     "cluster1",
			template: cluster1,
			expected: cluster1Resources,
		},
		{
			name:     "cluster2",
			template: cluster2,
			expected: cluster2Resources,
		},
		{
			name:     "cluster3",
			template: cluster3,
			expected: cluster3Resources,
		},
		{
			name:     "clusterValidBootstrapSpec",
			template: clusterValidBootstrapSpec,
			expected: clusterValidBootstrapSpecResources,
		},
		{
			name:     "clusterWithKernelArgs",
			template: clusterWithKernelArgs,
			expected: clusterWithKernelArgsResources,
		},
		{
			name:     "clusterWithManifests",
			template: clusterWithManifests,
			expected: clusterWithManifestsResources,
		},
		{
			name:     "clusterAutoscaled",
			template: clusterAutoscaled,
			expected: clusterAutoscaledResources,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			templ, err := template.Load(bytes.NewReader(tt.template), template.WithRoot(root))
			require.NoError(t, err)

			require.NoError(t, templ.Validate())

			resources, err := templ.Translate()
			require.NoError(t, err)

			var actual bytes.Buffer

			enc := yaml.NewEncoder(&actual)

			for _, r := range resources {
				// zero timestamps for reproducibility
				r.Metadata().SetCreated(time.Time{})
				r.Metadata().SetUpdated(time.Time{})

				m, err := resource.MarshalYAML(r)
				require.NoError(t, err)

				require.NoError(t, enc.Encode(m))
			}

			printMode := false
			if printMode {
				fmt.Printf("ACTUAL:\n%s\n", actual.String())

				return
			}

			require.Equal(t, string(tt.expected), actual.String())
		})
	}
}

func TestTranslate_InlineBytes(t *testing.T) {
	// DO NOT ADD t.Parallel() HERE, as this test modifies global compression config.
	originalCompressionConfig := specs.GetCompressionConfig()

	compressionConfig, err := compression.BuildConfig(false, false, false)
	require.NoError(t, err)

	specs.SetCompressionConfig(compressionConfig)
	defer specs.SetCompressionConfig(originalCompressionConfig)

	t.Chdir("testdata")

	root := openTestRoot(t)

	templ, err := template.Load(bytes.NewReader(clusterInlineBytes), template.WithRoot(root))
	require.NoError(t, err)

	require.NoError(t, templ.Validate())

	resources, err := templ.Translate()
	require.NoError(t, err)

	var (
		patchData    []byte
		manifestData []byte
	)

	for _, r := range resources {
		switch r.Metadata().Type() {
		case omni.ConfigPatchType:
			cp, ok := r.(*omni.ConfigPatch)
			require.True(t, ok)

			if cp.Metadata().ID() != "200-cluster-inline-bytes-cluster-kubespan-enabled-bytes" {
				continue
			}

			buf, getErr := cp.TypedSpec().Value.GetUncompressedData()
			require.NoError(t, getErr)

			patchData = append([]byte(nil), buf.Data()...)

			buf.Free()
		case omni.KubernetesManifestGroupType:
			mg, ok := r.(*omni.KubernetesManifestGroup)
			require.True(t, ok)

			buf, getErr := mg.TypedSpec().Value.GetUncompressedData()
			require.NoError(t, getErr)

			manifestData = append([]byte(nil), buf.Data()...)

			buf.Free()
		}
	}

	expectedPatch := "machine:\n  network:\n    kubespan:\n      enabled: true\n"
	require.Equal(t, expectedPatch, string(patchData))

	require.Contains(t, string(manifestData), "name: my-config")
	require.Contains(t, string(manifestData), "name: other-config")
	require.Contains(t, string(manifestData), "---")
}

func TestSync(t *testing.T) {
	t.Chdir("testdata")

	root := openTestRoot(t)

	st := state.WrapCore(inmem.NewState())

	ctx := t.Context()

	templ1, err := template.Load(bytes.NewReader(cluster1), template.WithRoot(root))
	require.NoError(t, err)

	sync1, err := templ1.Sync(ctx, st)
	require.NoError(t, err)

	assert.Equal(t, [][]resource.Resource{nil, nil}, sync1.Destroy)
	assert.Empty(t, sync1.Update)
	assert.Len(t, sync1.Create, 12)

	for _, r := range sync1.Create {
		require.NoError(t, st.Create(ctx, r))
	}

	templ2, err := template.Load(bytes.NewReader(cluster2), template.WithRoot(root))
	require.NoError(t, err)

	sync2, err := templ2.Sync(ctx, st)
	require.NoError(t, err)

	assert.Equal(t, [][]string{
		{
			"MachineSetNodes.omni.sidero.dev(default/4aed1106-6f44-4be9-9796-d4b5b0b5b0b0)",
		},
		{
			"ConfigPatches.omni.sidero.dev(default/400-my-first-cluster-control-planes-patches/my-cp-patch.yaml)",
			"ConfigPatches.omni.sidero.dev(default/401-my-first-cluster-control-planes-kubespan-enabled)",
		},
	}, xslices.Map(sync2.Destroy, func(x []resource.Resource) []string { return xslices.Map(x, resource.String) }))

	assert.Equal(t, []string{
		"Clusters.omni.sidero.dev(default/my-first-cluster)",
		"MachineInstallDiskConfigs.omni.sidero.dev(default/430d882a-51a8-48b3-ae00-90c5b0b5b0b0)",
		"MachineSetNodes.omni.sidero.dev(default/430d882a-51a8-48b3-ab00-d4b5b0b5b0b0)",
	}, xslices.Map(sync2.Update, func(u template.UpdateChange) string { return resource.String(u.New) }))

	assert.Equal(t, []string{
		"ConfigPatches.omni.sidero.dev(default/400-my-first-cluster-control-planes-kubespan-enabled)",
	}, xslices.Map(sync2.Create, resource.String))
}

func TestSync_KubernetesHealthChecks(t *testing.T) {
	t.Chdir("testdata")

	root := openTestRoot(t)

	st := state.WrapCore(inmem.NewState())
	ctx := t.Context()

	templ, err := template.Load(bytes.NewReader(clusterWithKubernetesHealthChecks), template.WithRoot(root))
	require.NoError(t, err)

	syncRes, err := templ.Sync(ctx, st)
	require.NoError(t, err)

	assert.Empty(t, syncRes.Update)
	assert.Equal(t, [][]resource.Resource{nil, nil}, syncRes.Destroy)

	healthcheckIDs := xslices.Map(
		xslices.Filter(syncRes.Create, func(r resource.Resource) bool {
			return r.Metadata().Type() == omni.KubernetesHealthCheckType
		}),
		func(r resource.Resource) string { return r.Metadata().ID() },
	)

	assert.ElementsMatch(t, []string{
		"cluster-hc-test-cluster-nodes-ready",
		"cluster-hc-test-cluster-from-file",
	}, healthcheckIDs)

	// the job.yaml fixture file's full Job manifest should make it into the resource for the file-backed healthcheck
	for _, r := range syncRes.Create {
		if r.Metadata().ID() != "cluster-hc-test-cluster-from-file" {
			continue
		}

		hc, ok := r.(*omni.KubernetesHealthCheck)
		require.True(t, ok)

		job := hc.TypedSpec().Value.Job
		assert.Contains(t, job, "apiVersion: batch/v1")
		assert.Contains(t, job, "kind: Job")
		assert.Contains(t, job, "healthcheck-fixture: from-file")
	}

	for _, r := range syncRes.Create {
		require.NoError(t, st.Create(ctx, r))
	}

	syncRes2, err := templ.Sync(ctx, st)
	require.NoError(t, err)

	assert.Empty(t, syncRes2.Create)
	assert.Empty(t, syncRes2.Update)
	assert.Equal(t, [][]resource.Resource{nil, nil}, syncRes2.Destroy)
}

func TestSync_KubernetesManifests(t *testing.T) {
	t.Chdir("testdata")

	root := openTestRoot(t)

	st := state.WrapCore(inmem.NewState())
	ctx := t.Context()

	templ, err := template.Load(bytes.NewReader(clusterWithManifests), template.WithRoot(root))
	require.NoError(t, err)

	syncRes, err := templ.Sync(ctx, st)
	require.NoError(t, err)

	assert.Empty(t, syncRes.Update)
	assert.Equal(t, [][]resource.Resource{nil, nil}, syncRes.Destroy)

	// Expect: 1 cluster + 2 manifests + 2 machine sets + 2 machine set nodes = 7
	assert.Len(t, syncRes.Create, 7)

	// Verify KubernetesManifestGroup resources are in the create list
	manifestCount := 0

	for _, r := range syncRes.Create {
		if r.Metadata().Type() == omni.KubernetesManifestGroupType {
			manifestCount++
		}
	}

	assert.Equal(t, 2, manifestCount, "expected 2 KubernetesManifestGroup resources")

	// Apply all creates
	for _, r := range syncRes.Create {
		require.NoError(t, st.Create(ctx, r))
	}

	// Re-sync should be a no-op
	syncRes2, err := templ.Sync(ctx, st)
	require.NoError(t, err)

	assert.Empty(t, syncRes2.Create)
	assert.Empty(t, syncRes2.Update)
	assert.Equal(t, [][]resource.Resource{nil, nil}, syncRes2.Destroy)
}

func TestDelete(t *testing.T) {
	t.Chdir("testdata")

	root := openTestRoot(t)

	st := state.WrapCore(inmem.NewState())

	ctx := t.Context()

	templ1, err := template.Load(bytes.NewReader(cluster1), template.WithRoot(root))
	require.NoError(t, err)

	sync1, err := templ1.Sync(ctx, st)
	require.NoError(t, err)

	for _, r := range sync1.Create {
		require.NoError(t, st.Create(ctx, r))
	}

	templ2, err := template.Load(bytes.NewReader(cluster2), template.WithRoot(root))
	require.NoError(t, err)

	syncDelete, err := templ2.Delete(ctx, st)
	require.NoError(t, err)

	assert.Empty(t, syncDelete.Create)

	// Deleting the template releases the machine-scoped install disk config instead of
	// destroying it, as the selection is a machine property that survives the cluster membership.
	assert.Equal(t, []string{
		"MachineInstallDiskConfigs.omni.sidero.dev(default/430d882a-51a8-48b3-ae00-90c5b0b5b0b0)",
	}, xslices.Map(syncDelete.Update, func(u template.UpdateChange) string { return resource.String(u.New) }))

	for _, u := range syncDelete.Update {
		_, managed := u.New.Metadata().Annotations().Get(omni.ResourceManagedByClusterTemplates)
		assert.False(t, managed, "the released install disk config must lose the managed-by-template annotation")
	}

	assert.Len(t, syncDelete.Destroy, 2)
	assert.Len(t, syncDelete.Destroy[0], 0)
	assert.Len(t, syncDelete.Destroy[1], 1)
}

func TestSync_KernelArgs_Lifecycle(t *testing.T) {
	t.Chdir("testdata")

	root := openTestRoot(t)

	st := state.WrapCore(inmem.NewState())
	ctx := t.Context()

	// 1. Initial Sync: Apply the template with KernelArgs
	templ, err := template.Load(bytes.NewReader(clusterWithKernelArgs), template.WithRoot(root))
	require.NoError(t, err)

	syncRes, err := templ.Sync(ctx, st)
	require.NoError(t, err)

	// Apply initial creation
	for _, r := range syncRes.Create {
		require.NoError(t, st.Create(ctx, r))
	}

	// Verify KernelArgs exist and have the managed annotation
	// Using machine "dba8..." which inherits from Cluster level in your test data
	kaID := resource.NewMetadata(resources.DefaultNamespace, omni.KernelArgsType, "dba84301-9a87-40f6-b775-0480aa3ce704", resource.VersionUndefined)
	ka, err := st.Get(ctx, kaID)
	require.NoError(t, err)
	require.NotNil(t, ka)
	_, ok := ka.Metadata().Annotations().Get(omni.ResourceManagedByClusterTemplates)
	assert.True(t, ok, "KernelArgs should initially be managed by template")

	clusterWithKernelArgsRemoved := removeKernelArgs(t, clusterWithKernelArgs)

	templRemoved, err := template.Load(bytes.NewReader(clusterWithKernelArgsRemoved), template.WithRoot(root))
	require.NoError(t, err)

	syncResRemoved, err := templRemoved.Sync(ctx, st)
	require.NoError(t, err)

	// CRITICAL CHECK: The operation should be an UPDATE (to remove annotation), NOT a DESTROY
	foundUpdate := false

	for _, u := range syncResRemoved.Update {
		if u.New.Metadata().ID() == "dba84301-9a87-40f6-b775-0480aa3ce704" && u.New.Metadata().Type() == omni.KernelArgsType {
			foundUpdate = true
			_, ok := u.New.Metadata().Annotations().Get(omni.ResourceManagedByClusterTemplates)
			assert.False(t, ok, "Managed annotation should be removed on orphan")
		}
	}

	assert.True(t, foundUpdate, "KernelArgs should be updated (orphaned), not destroyed")

	// Ensure it is NOT in the Destroy list
	for _, phase := range syncResRemoved.Destroy {
		for _, r := range phase {
			if r.Metadata().Type() == omni.KernelArgsType {
				assert.Fail(t, "KernelArgs should never be in the Destroy list")
			}
		}
	}

	// Apply the update to state for the next step
	for _, u := range syncResRemoved.Update {
		require.NoError(t, st.Update(ctx, u.New))
	}

	// 3. Delete Template (Full Deletion Logic)
	// First, restore the managed state so we can test deletion behavior
	// Re-sync original template
	syncResRestore, err := templ.Sync(ctx, st)
	require.NoError(t, err)

	for _, u := range syncResRestore.Update {
		require.NoError(t, st.Update(ctx, u.New))
	}

	// Now perform the delete
	deleteRes, err := templ.Delete(ctx, st)
	require.NoError(t, err)

	// CRITICAL CHECK: Deleting the template should UPDATE (orphan) KernelArgs, not destroy them
	foundUpdateDelete := false

	for _, u := range deleteRes.Update {
		if u.New.Metadata().ID() == "dba84301-9a87-40f6-b775-0480aa3ce704" && u.New.Metadata().Type() == omni.KernelArgsType {
			foundUpdateDelete = true
			_, ok := u.New.Metadata().Annotations().Get(omni.ResourceManagedByClusterTemplates)
			assert.False(t, ok, "Managed annotation should be removed on template delete")
		}
	}

	assert.True(t, foundUpdateDelete, "KernelArgs should be orphaned on template delete")

	// Ensure it is NOT in the Destroy list
	for _, phase := range deleteRes.Destroy {
		for _, r := range phase {
			if r.Metadata().Type() == omni.KernelArgsType {
				assert.Fail(t, "KernelArgs should not be destroyed on template delete")
			}
		}
	}
}

func TestValidate_RootRestriction(t *testing.T) {
	t.Chdir("testdata")

	for _, tt := range []struct { //nolint:govet
		name        string
		data        []byte
		rootPath    string
		expectError bool
	}{
		{
			name:     "patches allowed under current dir",
			data:     cluster1,
			rootPath: ".",
		},
		{
			name:     "manifests file allowed",
			data:     clusterWithManifests,
			rootPath: ".",
		},
		{
			name:     "patches allowed by specific subdirectory",
			data:     cluster1,
			rootPath: "patches",
		},
		{
			name:        "manifests file blocked by patches-only root",
			data:        clusterWithManifests,
			rootPath:    "patches",
			expectError: true,
		},
		{
			name:     "manifests file allowed by specific dir",
			data:     clusterWithManifests,
			rootPath: "manifests",
		},
		{
			name:     "nil root skips restriction",
			data:     cluster1,
			rootPath: "", // will pass nil root
		},
		{
			name:        "parent dir patch blocked by current dir root",
			data:        clusterWithParentDirPatch,
			rootPath:    ".",
			expectError: true,
		},
		{
			name:     "parent dir patch allowed by widened root",
			data:     clusterWithParentDirPatch,
			rootPath: "../..",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var opts []template.Option

			if tt.rootPath != "" {
				root, rootErr := os.OpenRoot(tt.rootPath)
				require.NoError(t, rootErr)

				t.Cleanup(func() { root.Close() }) //nolint:errcheck

				opts = append(opts, template.WithRoot(root))
			}

			templ, err := template.Load(bytes.NewReader(tt.data), opts...)
			require.NoError(t, err)

			err = templ.Validate()
			if !tt.expectError {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
			}
		})
	}
}

func openTestRoot(t *testing.T) *os.Root {
	t.Helper()

	root, err := os.OpenRoot(".")
	require.NoError(t, err)

	t.Cleanup(func() { root.Close() }) //nolint:errcheck

	return root
}

// TestLoad_DirRelativeFiles verifies that relative file paths in the template
// are resolved against the directory containing the template file, regardless
// of the current working directory.
func TestLoad_DirRelativeFiles(t *testing.T) {
	cwd, err := os.Getwd()
	require.NoError(t, err)

	t.Chdir(t.TempDir())

	templatePath := filepath.Join(cwd, "testdata", "cluster1.yaml")

	f, err := os.Open(templatePath)
	require.NoError(t, err)

	t.Cleanup(func() { f.Close() }) //nolint:errcheck

	root, err := os.OpenRoot(filepath.Join(cwd, "testdata"))
	require.NoError(t, err)

	t.Cleanup(func() { root.Close() }) //nolint:errcheck

	templ, err := template.Load(f, template.WithRoot(root))
	require.NoError(t, err)

	require.NoError(t, templ.Validate())
}

func removeKernelArgs(t *testing.T, in []byte) []byte {
	t.Helper()

	var out bytes.Buffer

	dec := yaml.NewDecoder(bytes.NewReader(in))
	enc := yaml.NewEncoder(&out)
	enc.SetIndent(2)

	for {
		var doc yaml.Node
		if err := dec.Decode(&doc); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}

			require.NoError(t, err)
		}

		if len(doc.Content) > 0 && doc.Content[0].Kind == yaml.MappingNode {
			mapNode := doc.Content[0]

			var newContent []*yaml.Node

			for i := 0; i < len(mapNode.Content); i += 2 {
				if mapNode.Content[i].Value == "kernelArgs" {
					continue
				}

				newContent = append(newContent, mapNode.Content[i], mapNode.Content[i+1])
			}

			mapNode.Content = newContent
		}

		err := enc.Encode(&doc)
		require.NoError(t, err)
	}

	return out.Bytes()
}

func TestSync_InstallDisk_Lifecycle(t *testing.T) {
	t.Chdir("testdata")

	root := openTestRoot(t)

	st := state.WrapCore(inmem.NewState())
	ctx := t.Context()

	templ, err := template.Load(bytes.NewReader(cluster1), template.WithRoot(root))
	require.NoError(t, err)

	syncRes, err := templ.Sync(ctx, st)
	require.NoError(t, err)

	for _, r := range syncRes.Create {
		require.NoError(t, st.Create(ctx, r))
	}

	const machineID = "430d882a-51a8-48b3-ae00-90c5b0b5b0b0"

	installDiskConfigMD := resource.NewMetadata(resources.DefaultNamespace, omni.MachineInstallDiskConfigType, machineID, resource.VersionUndefined)

	installDiskConfig, err := st.Get(ctx, installDiskConfigMD)
	require.NoError(t, err)

	_, managed := installDiskConfig.Metadata().Annotations().Get(omni.ResourceManagedByClusterTemplates)
	assert.True(t, managed, "the install disk config should be managed by the template")

	// Removing the install section while the machine stays in the template destroys the config,
	// as that is the only way the template author can return the machine to automatic selection.
	clusterWithoutInstall := removeMachineInstall(t, cluster1)

	templRemoved, err := template.Load(bytes.NewReader(clusterWithoutInstall), template.WithRoot(root))
	require.NoError(t, err)

	syncResRemoved, err := templRemoved.Sync(ctx, st)
	require.NoError(t, err)

	destroyed := false

	for _, phase := range syncResRemoved.Destroy {
		for _, r := range phase {
			if r.Metadata().Type() == omni.MachineInstallDiskConfigType && r.Metadata().ID() == machineID {
				destroyed = true
			}
		}
	}

	assert.True(t, destroyed, "removing the install stanza while the machine stays must destroy the install disk config")

	// a user-created config (no managed-by-template annotation) is never touched by the template sync
	require.NoError(t, st.Destroy(ctx, installDiskConfigMD))

	userConfig := omni.NewMachineInstallDiskConfig(machineID)
	userConfig.TypedSpec().Value.DiskSelector = `disk.serial == "user-choice"`
	require.NoError(t, st.Create(ctx, userConfig))

	syncResUser, err := templRemoved.Sync(ctx, st)
	require.NoError(t, err)

	for _, phase := range syncResUser.Destroy {
		for _, r := range phase {
			assert.NotEqual(t, omni.MachineInstallDiskConfigType, r.Metadata().Type(), "a user-created install disk config must not be destroyed")
		}
	}

	for _, u := range syncResUser.Update {
		assert.NotEqual(t, omni.MachineInstallDiskConfigType, u.New.Metadata().Type(), "a user-created install disk config must not be updated")
	}
}

func removeMachineInstall(t *testing.T, in []byte) []byte {
	t.Helper()

	var out bytes.Buffer

	dec := yaml.NewDecoder(bytes.NewReader(in))
	enc := yaml.NewEncoder(&out)
	enc.SetIndent(2)

	for {
		var doc yaml.Node
		if err := dec.Decode(&doc); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}

			require.NoError(t, err)
		}

		if len(doc.Content) > 0 && doc.Content[0].Kind == yaml.MappingNode {
			mapNode := doc.Content[0]

			var newContent []*yaml.Node

			for i := 0; i < len(mapNode.Content); i += 2 {
				if mapNode.Content[i].Value == "install" {
					continue
				}

				newContent = append(newContent, mapNode.Content[i], mapNode.Content[i+1])
			}

			mapNode.Content = newContent
		}

		require.NoError(t, enc.Encode(&doc))
	}

	require.NoError(t, enc.Close())

	return out.Bytes()
}

func lockTestTemplate(locked bool, workers ...string) string {
	var sb strings.Builder

	sb.WriteString("kind: Cluster\nname: lock-test\nkubernetes:\n  version: v1.33.0\ntalos:\n  version: v1.10.0\n")

	if locked {
		sb.WriteString("locked: true\n")
	}

	sb.WriteString("---\nkind: ControlPlane\nmachines:\n  - 4b9797ae-55d7-4717-a19e-b322a2d83d39\n")

	if len(workers) > 0 {
		sb.WriteString("---\nkind: Workers\nmachines:\n")

		for _, w := range workers {
			sb.WriteString("  - " + w + "\n")
		}
	}

	return sb.String()
}

func syncLockTestTemplate(t *testing.T, st state.State, tmpl string) (*template.SyncResult, error) {
	templ, err := template.Load(strings.NewReader(tmpl))
	require.NoError(t, err)

	require.NoError(t, templ.Validate())

	syncResult, err := templ.Sync(t.Context(), st)
	require.NoError(t, err)

	return syncResult, templ.CheckClusterLock(syncResult)
}

func applyLockTestTemplate(t *testing.T, st state.State, tmpl string) {
	syncResult, err := syncLockTestTemplate(t, st, tmpl)
	require.NoError(t, err)

	for _, r := range syncResult.Create {
		require.NoError(t, st.Create(t.Context(), r))
	}

	for _, u := range syncResult.Update {
		require.NoError(t, st.Update(t.Context(), u.New))
	}
}

func TestSync_ClusterLock(t *testing.T) {
	const (
		worker1 = "947f7a99-0f46-4a9e-ab02-205f4e1b7009"
		worker2 = "b1ed45d8-4e79-4a07-a29a-b1b075843d41"
	)

	t.Run("create locked", func(t *testing.T) {
		st := state.WrapCore(inmem.NewState())

		_, err := syncLockTestTemplate(t, st, lockTestTemplate(true))
		require.ErrorContains(t, err, `the cluster "lock-test" cannot be created locked`)
	})

	t.Run("lock", func(t *testing.T) {
		st := state.WrapCore(inmem.NewState())

		applyLockTestTemplate(t, st, lockTestTemplate(false, worker1))

		syncResult, err := syncLockTestTemplate(t, st, lockTestTemplate(true, worker1))
		require.NoError(t, err)

		require.Len(t, syncResult.Update, 1)

		_, locked := syncResult.Update[0].New.Metadata().Annotations().Get(omni.ClusterLocked)
		assert.True(t, locked)
	})

	t.Run("lock and add a machine", func(t *testing.T) {
		st := state.WrapCore(inmem.NewState())

		applyLockTestTemplate(t, st, lockTestTemplate(false, worker1))

		_, err := syncLockTestTemplate(t, st, lockTestTemplate(true, worker1, worker2))
		require.ErrorContains(t, err, "MachineSetNodes.omni.sidero.dev(default/"+worker2+")")
	})

	t.Run("stay locked and remove a machine", func(t *testing.T) {
		st := state.WrapCore(inmem.NewState())

		applyLockTestTemplate(t, st, lockTestTemplate(false, worker1, worker2))
		applyLockTestTemplate(t, st, lockTestTemplate(true, worker1, worker2))

		_, err := syncLockTestTemplate(t, st, lockTestTemplate(true, worker1))
		require.ErrorContains(t, err, "MachineSetNodes.omni.sidero.dev(default/"+worker2+")")
	})

	t.Run("stay locked and update the cluster", func(t *testing.T) {
		st := state.WrapCore(inmem.NewState())

		applyLockTestTemplate(t, st, lockTestTemplate(false, worker1))
		applyLockTestTemplate(t, st, lockTestTemplate(true, worker1))

		_, err := syncLockTestTemplate(t, st, strings.Replace(lockTestTemplate(true, worker1), "v1.33.0", "v1.33.1", 1))
		require.ErrorContains(t, err, "Clusters.omni.sidero.dev(default/lock-test)")
	})

	t.Run("unlock and add a machine", func(t *testing.T) {
		st := state.WrapCore(inmem.NewState())

		applyLockTestTemplate(t, st, lockTestTemplate(false, worker1))
		applyLockTestTemplate(t, st, lockTestTemplate(true, worker1))

		syncResult, err := syncLockTestTemplate(t, st, lockTestTemplate(false, worker1, worker2))
		require.NoError(t, err)

		assert.Contains(t, xslices.Map(syncResult.Create, resource.String), "MachineSetNodes.omni.sidero.dev(default/"+worker2+")")
	})
}

func TestSync_VersionContract(t *testing.T) {
	withContract := func(tmpl, contract string) string {
		return strings.Replace(tmpl, "version: v1.10.0\n", "version: v1.10.0\n  configContract: "+contract+"\n", 1)
	}

	versionContractID := resource.String(omni.NewClusterConfigVersionContract("lock-test"))

	createVersionContract := func(t *testing.T, st state.State, version string) {
		versionContract := omni.NewClusterConfigVersionContract("lock-test")
		versionContract.TypedSpec().Value.Version = version

		require.NoError(t, st.Create(t.Context(), versionContract))
	}

	t.Run("created before the cluster", func(t *testing.T) {
		st := state.WrapCore(inmem.NewState())

		syncResult, err := syncLockTestTemplate(t, st, withContract(lockTestTemplate(false), "v1.9"))
		require.NoError(t, err)

		require.NotEmpty(t, syncResult.Create)
		assert.Equal(t, versionContractID, resource.String(syncResult.Create[0]))
		assert.Equal(t, resource.String(omni.NewCluster("lock-test")), resource.String(syncResult.Create[1]))
	})

	t.Run("set", func(t *testing.T) {
		st := state.WrapCore(inmem.NewState())

		applyLockTestTemplate(t, st, lockTestTemplate(false))

		syncResult, err := syncLockTestTemplate(t, st, withContract(lockTestTemplate(false), "v1.10"))
		require.NoError(t, err)
		assert.Equal(t, []string{versionContractID}, xslices.Map(syncResult.Create, resource.String))
		assert.Empty(t, syncResult.Update)
	})

	t.Run("changed", func(t *testing.T) {
		st := state.WrapCore(inmem.NewState())

		applyLockTestTemplate(t, st, withContract(lockTestTemplate(false), "v1.9"))

		syncResult, err := syncLockTestTemplate(t, st, withContract(lockTestTemplate(false), "v1.10"))
		require.NoError(t, err)
		require.Len(t, syncResult.Update, 1)

		versionContract, ok := syncResult.Update[0].New.(*omni.ClusterConfigVersionContract)
		require.True(t, ok)
		assert.Equal(t, "v1.10", versionContract.TypedSpec().Value.Version)
	})

	t.Run("removed from the template", func(t *testing.T) {
		st := state.WrapCore(inmem.NewState())

		applyLockTestTemplate(t, st, withContract(lockTestTemplate(false), "v1.9"))

		syncResult, err := syncLockTestTemplate(t, st, lockTestTemplate(false))
		require.NoError(t, err)
		assert.Equal(t, [][]string{nil, {versionContractID}}, xslices.Map(syncResult.Destroy, func(phase []resource.Resource) []string {
			return xslices.Map(phase, resource.String)
		}))
	})

	t.Run("set outside the template", func(t *testing.T) {
		st := state.WrapCore(inmem.NewState())

		applyLockTestTemplate(t, st, lockTestTemplate(false))
		createVersionContract(t, st, "v1.10")

		syncResult, err := syncLockTestTemplate(t, st, lockTestTemplate(false))
		require.NoError(t, err)
		assert.Equal(t, []string{versionContractID}, xslices.Map(syncResult.Destroy[1], resource.String))
	})

	t.Run("locked", func(t *testing.T) {
		st := state.WrapCore(inmem.NewState())

		applyLockTestTemplate(t, st, lockTestTemplate(false))
		applyLockTestTemplate(t, st, lockTestTemplate(true))

		syncResult, err := syncLockTestTemplate(t, st, withContract(lockTestTemplate(true), "v1.10"))
		require.NoError(t, err)
		assert.Equal(t, []string{versionContractID}, xslices.Map(syncResult.Create, resource.String))
	})

	t.Run("left to Omni when the template is deleted", func(t *testing.T) {
		st := state.WrapCore(inmem.NewState())

		applyLockTestTemplate(t, st, withContract(lockTestTemplate(false), "v1.9"))

		templ, err := template.Load(strings.NewReader(withContract(lockTestTemplate(false), "v1.9")))
		require.NoError(t, err)

		syncResult, err := templ.Delete(t.Context(), st)
		require.NoError(t, err)

		for _, phase := range syncResult.Destroy {
			assert.NotContains(t, xslices.Map(phase, resource.String), versionContractID)
		}
	})
}

func TestValidate_VersionContract(t *testing.T) {
	for _, tt := range []struct {
		name        string
		contract    string
		expectedErr string
	}{
		{name: "talos minor", contract: "v1.10"},
		{name: "older", contract: "v1.8"},
		{name: "patch version", contract: "v1.10.0", expectedErr: "it must be a Talos minor"},
		{name: "without the v prefix", contract: "1.10", expectedErr: "it must be a Talos minor"},
		{name: "not a version", contract: "abc", expectedErr: `invalid Talos config contract "abc": error parsing version`},
		{name: "newer than talos", contract: "v1.11", expectedErr: "cannot be newer than the Talos version"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			tmpl, err := template.Load(strings.NewReader(strings.Replace(lockTestTemplate(false), "version: v1.10.0\n",
				"version: v1.10.0\n  configContract: \""+tt.contract+"\"\n", 1)))
			require.NoError(t, err)

			err = tmpl.Validate()
			if tt.expectedErr == "" {
				require.NoError(t, err)

				return
			}

			require.ErrorContains(t, err, tt.expectedErr)
		})
	}
}

func TestDelete_LockedCluster(t *testing.T) {
	st := state.WrapCore(inmem.NewState())

	applyLockTestTemplate(t, st, lockTestTemplate(false))
	applyLockTestTemplate(t, st, lockTestTemplate(true))

	clusterStatus := omni.NewClusterStatus("lock-test")
	clusterStatus.Metadata().Labels().Set(omni.LabelClusterTaintedByImporting, "")

	require.NoError(t, st.Create(t.Context(), clusterStatus))

	_, err := template.WithCluster("lock-test").Delete(t.Context(), st)
	require.ErrorContains(t, err, `the cluster "lock-test" is locked`)

	applyLockTestTemplate(t, st, lockTestTemplate(false))

	_, err = template.WithCluster("lock-test").Delete(t.Context(), st)
	require.NoError(t, err)
}
