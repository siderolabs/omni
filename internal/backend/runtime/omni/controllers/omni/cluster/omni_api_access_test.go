// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package cluster_test

import (
	"context"
	"testing"
	"time"

	"github.com/cosi-project/runtime/pkg/resource/rtestutils"
	"github.com/cosi-project/runtime/pkg/safe"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/siderolabs/omni/client/api/omni/specs"
	"github.com/siderolabs/omni/client/pkg/omni/resources/omni"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/omni/cluster"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/testutils"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/testutils/rmock"
)

func TestOmniAPIAccessController(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	testutils.WithRuntime(ctx, t, testutils.TestOptions{}, func(_ context.Context, testContext testutils.TestContext) {
		require.NoError(t, testContext.Runtime.RegisterQController(cluster.NewOmniAPIAccessController()))
	}, func(ctx context.Context, testContext testutils.TestContext) {
		st := testContext.State

		clusterRes := rmock.Mock[*omni.Cluster](ctx, t, st)
		clusterID := clusterRes.Metadata().ID()
		manifestID := cluster.OmniAPIAccessManifestGroupID(clusterID)

		// the access is off
		time.Sleep(100 * time.Millisecond)
		rtestutils.AssertNoResource[*omni.KubernetesManifestGroup](ctx, t, st, manifestID)

		_, err := safe.StateUpdateWithConflicts(ctx, st, clusterRes.Metadata(), func(res *omni.Cluster) error {
			res.TypedSpec().Value.Features = &specs.ClusterSpec_Features{
				OmniApiAccess: &specs.ClusterSpec_OmniAPIAccess{
					Enabled:           true,
					AllowedNamespaces: []string{"monitoring"},
					AllowedRoles:      []string{"cluster-viewer"},
				},
			}

			return nil
		})
		require.NoError(t, err)

		rtestutils.AssertResources(ctx, t, st, []string{manifestID}, func(res *omni.KubernetesManifestGroup, assertion *assert.Assertions) {
			_, system := res.Metadata().Labels().Get(omni.LabelSystemManifest)
			assertion.True(system)

			manifests, manifestsErr := res.TypedSpec().Value.GetManifests()
			assertion.NoError(manifestsErr)

			// anything else could collide with the resources of the users
			if assertion.Len(manifests, 1) {
				assertion.Equal("CustomResourceDefinition", manifests[0].GetKind())
				assertion.Equal("serviceaccounts.omni.sidero.dev", manifests[0].GetName())
			}
		})

		// turned off again
		_, err = safe.StateUpdateWithConflicts(ctx, st, clusterRes.Metadata(), func(res *omni.Cluster) error {
			res.TypedSpec().Value.Features.OmniApiAccess.Enabled = false

			return nil
		})
		require.NoError(t, err)

		rtestutils.AssertNoResource[*omni.KubernetesManifestGroup](ctx, t, st, manifestID)

		// an autoscaled machine set turns the access on for the cluster autoscaler
		machineSet := omni.NewMachineSet(omni.WorkersResourceID(clusterID))
		machineSet.Metadata().Labels().Set(omni.LabelCluster, clusterID)
		machineSet.Metadata().Labels().Set(omni.LabelWorkerRole, "")
		machineSet.TypedSpec().Value.MachineAllocation = &specs.MachineSetSpec_MachineAllocation{
			Name:           "auto",
			AllocationType: specs.MachineSetSpec_MachineAllocation_Auto,
			Autoscaling:    &specs.MachineSetSpec_MachineAllocation_Autoscaling{MinCount: 1, MaxCount: 3},
		}

		require.NoError(t, st.Create(ctx, machineSet))

		rtestutils.AssertResources(ctx, t, st, []string{manifestID}, func(*omni.KubernetesManifestGroup, *assert.Assertions) {})
	})
}
