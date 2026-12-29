// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package cluster_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/cosi-project/runtime/pkg/resource/rtestutils"
	"github.com/cosi-project/runtime/pkg/safe"
	"github.com/cosi-project/runtime/pkg/state"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	"k8s.io/apimachinery/pkg/util/yaml"

	"github.com/siderolabs/omni/client/api/omni/specs"
	"github.com/siderolabs/omni/client/pkg/omni/resources/omni"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/omni/cluster"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/testutils"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/testutils/rmock"
)

func TestClusterAutoscalerController(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Second*10)
	defer cancel()

	testutils.WithRuntime(ctx, t, testutils.TestOptions{}, func(_ context.Context, testContext testutils.TestContext) {
		ctrl, err := cluster.NewClusterAutoscalerController("ghcr.io/siderolabs/omni-node-autoscaler:v1.2.3")
		require.NoError(t, err)

		require.NoError(t, testContext.Runtime.RegisterQController(ctrl))
	}, func(ctx context.Context, testContext testutils.TestContext) {
		st := testContext.State

		clusterRes := rmock.Mock[*omni.Cluster](ctx, t, st)
		clusterID := clusterRes.Metadata().ID()
		manifestID := cluster.ClusterAutoscalerManifestGroupID(clusterID)

		_, err := safe.StateUpdateWithConflicts(ctx, st, clusterRes.Metadata(), func(r *omni.Cluster) error {
			r.TypedSpec().Value.KubernetesVersion = "1.35.1"

			return nil
		})
		require.NoError(t, err)

		staticMachineSet := omni.NewMachineSet(omni.WorkersResourceID(clusterID))
		staticMachineSet.Metadata().Labels().Set(omni.LabelCluster, clusterID)
		staticMachineSet.Metadata().Labels().Set(omni.LabelWorkerRole, "")
		staticMachineSet.TypedSpec().Value.MachineAllocation = &specs.MachineSetSpec_MachineAllocation{
			Name:           "static",
			MachineCount:   1,
			AllocationType: specs.MachineSetSpec_MachineAllocation_Static,
		}

		require.NoError(t, st.Create(ctx, staticMachineSet))

		// no autoscaled machine sets, no cluster autoscaler
		rtestutils.AssertNoResource[*omni.KubernetesManifestGroup](ctx, t, st, manifestID)

		autoMachineSet := omni.NewMachineSet(omni.AdditionalWorkersResourceID(clusterID, "auto"))
		autoMachineSet.Metadata().Labels().Set(omni.LabelCluster, clusterID)
		autoMachineSet.Metadata().Labels().Set(omni.LabelWorkerRole, "")
		autoMachineSet.TypedSpec().Value.MachineAllocation = &specs.MachineSetSpec_MachineAllocation{
			Name:           "auto",
			AllocationType: specs.MachineSetSpec_MachineAllocation_Auto,
			Autoscaling: &specs.MachineSetSpec_MachineAllocation_Autoscaling{
				MinCount: 1,
				MaxCount: 3,
			},
		}

		require.NoError(t, st.Create(ctx, autoMachineSet))

		assertManifests := func(contains []string, notContains ...string) {
			rtestutils.AssertResources(ctx, t, st, []string{manifestID}, func(res *omni.KubernetesManifestGroup, assertion *assert.Assertions) {
				clusterLabel, _ := res.Metadata().Labels().Get(omni.LabelCluster)
				assertion.Equal(clusterID, clusterLabel)

				_, system := res.Metadata().Labels().Get(omni.LabelSystemManifest)
				assertion.True(system)

				assertion.Equal(specs.KubernetesManifestGroupSpec_FULL, res.TypedSpec().Value.Mode)

				buffer, bufferErr := res.TypedSpec().Value.GetUncompressedData()
				assertion.NoError(bufferErr)

				defer buffer.Free()

				data := string(buffer.Data())

				for _, s := range contains {
					assertion.Contains(data, s)
				}

				for _, s := range notContains {
					assertion.NotContains(data, s)
				}
			})
		}

		assertManifests(
			[]string{
				"registry.k8s.io/autoscaling/cluster-autoscaler:v1.35.3",
				"--cloud-provider=externalgrpc",
				// the cloud provider runs in the same pod
				`address: "127.0.0.1:8086"`,
				"image: ghcr.io/siderolabs/omni-node-autoscaler:v1.2.3",
				"--cluster=" + clusterID,
				"--listen-address=127.0.0.1:8086",
				// it uses the key of a service account which can only scale this cluster
				"apiVersion: omni.sidero.dev/v1alpha1\nkind: ServiceAccount\nmetadata:\n  name: omni-cluster-autoscaler\n  namespace: kube-system",
				"    - cluster-autoscaler\n",
				"secretName: omni-cluster-autoscaler",
				"node-role.kubernetes.io/control-plane",
			},
			"hostNetwork",
			"fdae:",
		)

		assertKubernetesTokenMounts(ctx, t, st, manifestID)

		// a Kubernetes upgrade changes the cluster autoscaler version
		_, err = safe.StateUpdateWithConflicts(ctx, st, clusterRes.Metadata(), func(r *omni.Cluster) error {
			r.TypedSpec().Value.KubernetesVersion = "1.36.0"

			return nil
		})
		require.NoError(t, err)

		assertManifests([]string{"registry.k8s.io/autoscaling/cluster-autoscaler:v1.36.2"})

		// the autoscaling is turned off
		_, err = safe.StateUpdateWithConflicts(ctx, st, autoMachineSet.Metadata(), func(r *omni.MachineSet) error {
			r.TypedSpec().Value.MachineAllocation = &specs.MachineSetSpec_MachineAllocation{
				Name:           "auto",
				MachineCount:   2,
				AllocationType: specs.MachineSetSpec_MachineAllocation_Static,
			}

			return nil
		})
		require.NoError(t, err)

		rtestutils.AssertNoResource[*omni.KubernetesManifestGroup](ctx, t, st, manifestID)
	})
}

// assertKubernetesTokenMounts asserts that only the cluster-autoscaler container gets the Kubernetes service account token.
func assertKubernetesTokenMounts(ctx context.Context, t *testing.T, st state.State, manifestID string) {
	res, err := safe.StateGetByID[*omni.KubernetesManifestGroup](ctx, st, manifestID)
	require.NoError(t, err)

	buffer, err := res.TypedSpec().Value.GetUncompressedData()
	require.NoError(t, err)

	defer buffer.Free()

	var deployment appsv1.Deployment

	for doc := range strings.SplitSeq(string(buffer.Data()), "\n---\n") {
		if strings.Contains(doc, "\nkind: Deployment\n") {
			require.NoError(t, yaml.UnmarshalStrict([]byte(doc), &deployment))
		}
	}

	podSpec := deployment.Spec.Template.Spec

	require.NotNil(t, podSpec.AutomountServiceAccountToken)
	assert.False(t, *podSpec.AutomountServiceAccountToken)

	tokenVolumes := map[string]struct{}{}

	for _, volume := range podSpec.Volumes {
		if volume.Projected == nil {
			continue
		}

		for _, source := range volume.Projected.Sources {
			if source.ServiceAccountToken != nil {
				tokenVolumes[volume.Name] = struct{}{}
			}
		}
	}

	tokenMounts := map[string]string{}

	for _, container := range podSpec.Containers {
		for _, mount := range container.VolumeMounts {
			if _, ok := tokenVolumes[mount.Name]; ok {
				tokenMounts[container.Name] = mount.MountPath
			}
		}
	}

	assert.Equal(t, map[string]string{"cluster-autoscaler": "/var/run/secrets/kubernetes.io/serviceaccount"}, tokenMounts)
}
