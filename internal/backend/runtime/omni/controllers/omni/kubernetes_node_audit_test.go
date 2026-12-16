// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package omni_test

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/cosi-project/runtime/pkg/resource/rtestutils"
	"github.com/cosi-project/runtime/pkg/safe"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"

	"github.com/siderolabs/omni/client/api/omni/specs"
	"github.com/siderolabs/omni/client/pkg/omni/resources/omni"
	omnictrl "github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/omni"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/testutils"
)

type KubernetesNodeAuditSuite struct {
	OmniSuite
}

func (suite *KubernetesNodeAuditSuite) TestReconcile() {
	suite.startRuntime()

	kubernetesClient := &kubernetesClientMock{}
	getKubernetesClient := func(context.Context, string) (omnictrl.KubernetesClient, error) {
		return kubernetesClient, nil
	}

	kubernetesNodeAuditController := omnictrl.NewKubernetesNodeAuditController(getKubernetesClient, 2*time.Second)

	suite.Require().NoError(suite.runtime.RegisterQController(kubernetesNodeAuditController))

	// create cluster1 that has a Kubernetes node mismatch

	cluster1KubernetesNodes := omni.NewClusterKubernetesNodes("cluster1")
	cluster1KubernetesStatus := omni.NewKubernetesStatus("cluster1")

	cluster1KubernetesNodes.TypedSpec().Value.Nodes = []string{"cluster1-node1", "cluster1-node2", "cluster1-node3"}
	cluster1KubernetesStatus.TypedSpec().Value.Nodes = []*specs.KubernetesStatusSpec_NodeStatus{
		{Nodename: "cluster1-node1"},
		{Nodename: "cluster1-node2"},
		{Nodename: "cluster1-node3"},
		{Nodename: "cluster1-node4"},
		{Nodename: "cluster1-node5", Ready: true},
	}

	// create cluster2 that has no Kubernetes node mismatch

	cluster2KubernetesNodes := omni.NewClusterKubernetesNodes("cluster2")
	cluster2KubernetesStatus := omni.NewKubernetesStatus("cluster2")

	cluster2KubernetesNodes.TypedSpec().Value.Nodes = []string{"cluster2-node1", "cluster2-node2", "cluster2-node3"}
	cluster2KubernetesStatus.TypedSpec().Value.Nodes = []*specs.KubernetesStatusSpec_NodeStatus{
		{Nodename: "cluster2-node1"},
		{Nodename: "cluster2-node2"},
		{Nodename: "cluster2-node3"},
	}

	suite.Require().NoError(suite.state.Create(suite.ctx, cluster1KubernetesNodes))
	suite.Require().NoError(suite.state.Create(suite.ctx, cluster2KubernetesNodes))
	suite.Require().NoError(suite.state.Create(suite.ctx, cluster1KubernetesStatus))
	suite.Require().NoError(suite.state.Create(suite.ctx, cluster2KubernetesStatus))

	// assert the audit results

	assertResource[*omni.KubernetesNodeAuditResult](&suite.OmniSuite, omni.NewKubernetesNodeAuditResult("cluster1").Metadata(),
		func(res *omni.KubernetesNodeAuditResult, assertion *assert.Assertions) {
			assertion.Equal([]string{"cluster1-node4"}, res.TypedSpec().Value.DeletedNodes)
		})

	// cluster2 has no mismatch so the controller returns SkipReconcileTag — no result resource is created
	assertNoResource[*omni.KubernetesNodeAuditResult](&suite.OmniSuite, omni.NewKubernetesNodeAuditResult("cluster2"))

	// assert the Kubernetes state - only cluster1-node4 should be deleted, no cluster2 nodes
	require.ElementsMatch(suite.T(), []string{"cluster1-node4"}, kubernetesClient.getDeleted())

	// mark cluster1-node5 as not ready - auditor must delete it after this
	_, err := safe.StateUpdateWithConflicts[*omni.KubernetesStatus](suite.ctx, suite.state, cluster1KubernetesStatus.Metadata(), func(res *omni.KubernetesStatus) error {
		res.TypedSpec().Value.Nodes = []*specs.KubernetesStatusSpec_NodeStatus{
			{Nodename: "cluster1-node1"},
			{Nodename: "cluster1-node2"},
			{Nodename: "cluster1-node3"},
			{Nodename: "cluster1-node5", Ready: false},
		}

		return nil
	})
	suite.Require().NoError(err)

	// mark cluster2-node1 as the only valid node - cluster2-node2 and cluster2-node3 must be deleted after this

	_, err = safe.StateUpdateWithConflicts[*omni.ClusterKubernetesNodes](suite.ctx, suite.state, cluster2KubernetesNodes.Metadata(), func(res *omni.ClusterKubernetesNodes) error {
		res.TypedSpec().Value.Nodes = []string{"cluster2-node1"}

		return nil
	})
	suite.Require().NoError(err)

	// assert the audit results

	assertResource[*omni.KubernetesNodeAuditResult](&suite.OmniSuite, omni.NewKubernetesNodeAuditResult("cluster1").Metadata(),
		func(res *omni.KubernetesNodeAuditResult, assertion *assert.Assertions) {
			assertion.Equal([]string{"cluster1-node5"}, res.TypedSpec().Value.DeletedNodes)
		})

	assertResource[*omni.KubernetesNodeAuditResult](&suite.OmniSuite, omni.NewKubernetesNodeAuditResult("cluster2").Metadata(),
		func(res *omni.KubernetesNodeAuditResult, assertion *assert.Assertions) {
			assertion.Equal([]string{"cluster2-node2", "cluster2-node3"}, res.TypedSpec().Value.DeletedNodes)
		})

	// assert the Kubernetes state

	require.ElementsMatch(suite.T(), []string{"cluster1-node4", "cluster1-node5", "cluster2-node2", "cluster2-node3"}, kubernetesClient.getDeleted())
}

func (suite *KubernetesNodeAuditSuite) TestSkipAudit() {
	suite.startRuntime()

	kubernetesClient := &kubernetesClientMock{}
	getKubernetesClient := func(context.Context, string) (omnictrl.KubernetesClient, error) {
		return kubernetesClient, nil
	}

	kubernetesNodeAuditController := omnictrl.NewKubernetesNodeAuditController(getKubernetesClient, 2*time.Second)

	suite.Require().NoError(suite.runtime.RegisterQController(kubernetesNodeAuditController))

	// cluster has a virtual node (e.g. VirtualKubelet) that is not in the desired list but is annotated to skip the audit
	clusterID := "skip-audit-cluster"
	cluster := omni.NewCluster(clusterID)
	cluster.TypedSpec().Value.Features = &specs.ClusterSpec_Features{EnableNodeAuditSkip: true}

	clusterKubernetesNodes := omni.NewClusterKubernetesNodes(clusterID)
	clusterKubernetesStatus := omni.NewKubernetesStatus(clusterID)

	clusterKubernetesNodes.TypedSpec().Value.Nodes = []string{"node1", "node2"}
	clusterKubernetesStatus.TypedSpec().Value.Nodes = []*specs.KubernetesStatusSpec_NodeStatus{
		{Nodename: "node1"},
		{Nodename: "node2"},
		{Nodename: "virtual-node", SkipAudit: true}, // must be preserved (feature enabled)
		{Nodename: "orphan-node"},                   // must be deleted
	}

	suite.Require().NoError(suite.state.Create(suite.ctx, cluster))
	suite.Require().NoError(suite.state.Create(suite.ctx, clusterKubernetesNodes))
	suite.Require().NoError(suite.state.Create(suite.ctx, clusterKubernetesStatus))

	// only orphan-node should be deleted; virtual-node must remain
	assertResource[*omni.KubernetesNodeAuditResult](&suite.OmniSuite, omni.NewKubernetesNodeAuditResult(clusterID).Metadata(),
		func(res *omni.KubernetesNodeAuditResult, assertion *assert.Assertions) {
			assertion.Equal([]string{"orphan-node"}, res.TypedSpec().Value.DeletedNodes)
		})

	require.ElementsMatch(suite.T(), []string{"orphan-node"}, kubernetesClient.getDeleted())

	// remove deleted orphan-node from the status (simulating that it was actually removed from Kubernetes)
	_, err := safe.StateUpdateWithConflicts[*omni.KubernetesStatus](suite.ctx, suite.state, clusterKubernetesStatus.Metadata(), func(res *omni.KubernetesStatus) error {
		res.TypedSpec().Value.Nodes = []*specs.KubernetesStatusSpec_NodeStatus{
			{Nodename: "node1"},
			{Nodename: "node2"},
			{Nodename: "virtual-node", SkipAudit: true},
		}

		return nil
	})
	suite.Require().NoError(err)

	// disable the cluster feature - virtual-node must now be deleted because the annotation is no longer honored
	_, err = safe.StateUpdateWithConflicts[*omni.Cluster](suite.ctx, suite.state, cluster.Metadata(), func(res *omni.Cluster) error {
		res.TypedSpec().Value.Features = &specs.ClusterSpec_Features{EnableNodeAuditSkip: false}

		return nil
	})
	suite.Require().NoError(err)

	assertResource[*omni.KubernetesNodeAuditResult](&suite.OmniSuite, omni.NewKubernetesNodeAuditResult(clusterID).Metadata(),
		func(res *omni.KubernetesNodeAuditResult, assertion *assert.Assertions) {
			assertion.Equal([]string{"virtual-node"}, res.TypedSpec().Value.DeletedNodes)
		})

	require.ElementsMatch(suite.T(), []string{"orphan-node", "virtual-node"}, kubernetesClient.getDeleted())
}

func (suite *KubernetesNodeAuditSuite) TestSkipAuditDisabledByDefault() {
	suite.startRuntime()

	kubernetesClient := &kubernetesClientMock{}
	getKubernetesClient := func(context.Context, string) (omnictrl.KubernetesClient, error) {
		return kubernetesClient, nil
	}

	kubernetesNodeAuditController := omnictrl.NewKubernetesNodeAuditController(getKubernetesClient, 2*time.Second)

	suite.Require().NoError(suite.runtime.RegisterQController(kubernetesNodeAuditController))

	// cluster exists but has no Features set - SkipAudit annotation must NOT be honored
	clusterID := "no-feature-cluster"
	cluster := omni.NewCluster(clusterID)

	clusterKubernetesNodes := omni.NewClusterKubernetesNodes(clusterID)
	clusterKubernetesStatus := omni.NewKubernetesStatus(clusterID)

	clusterKubernetesNodes.TypedSpec().Value.Nodes = []string{"node1"}
	clusterKubernetesStatus.TypedSpec().Value.Nodes = []*specs.KubernetesStatusSpec_NodeStatus{
		{Nodename: "node1"},
		{Nodename: "rogue-node", SkipAudit: true}, // self-annotated but feature is off, must be deleted
	}

	suite.Require().NoError(suite.state.Create(suite.ctx, cluster))
	suite.Require().NoError(suite.state.Create(suite.ctx, clusterKubernetesNodes))
	suite.Require().NoError(suite.state.Create(suite.ctx, clusterKubernetesStatus))

	assertResource[*omni.KubernetesNodeAuditResult](&suite.OmniSuite, omni.NewKubernetesNodeAuditResult(clusterID).Metadata(),
		func(res *omni.KubernetesNodeAuditResult, assertion *assert.Assertions) {
			assertion.Equal([]string{"rogue-node"}, res.TypedSpec().Value.DeletedNodes)
		})

	require.ElementsMatch(suite.T(), []string{"rogue-node"}, kubernetesClient.getDeleted())
}

type kubernetesClientMock struct {
	deleted []string
	mu      sync.Mutex
}

func (k *kubernetesClientMock) DeleteNode(_ context.Context, node string) error {
	k.mu.Lock()
	defer k.mu.Unlock()

	if !slices.Contains(k.deleted, node) {
		k.deleted = append(k.deleted, node)
	}

	return nil
}

func (k *kubernetesClientMock) getDeleted() []string {
	k.mu.Lock()
	defer k.mu.Unlock()

	return slices.Clone(k.deleted)
}

func TestKubernetesNodeAuditSuite(t *testing.T) {
	t.Parallel()

	suite.Run(t, new(KubernetesNodeAuditSuite))
}

func TestKubernetesNodeAuditLocked(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	t.Cleanup(cancel)

	kubernetesClient := &kubernetesClientMock{}
	logCore, observedLogs := observer.New(zap.InfoLevel)

	clusterID := "locked-cluster"

	cluster := omni.NewCluster(clusterID)
	cluster.Metadata().Annotations().Set(omni.ClusterLocked, "")

	testutils.WithRuntime(ctx, t, testutils.TestOptions{LogCore: logCore},
		func(ctx context.Context, tc testutils.TestContext) {
			getKubernetesClient := func(context.Context, string) (omnictrl.KubernetesClient, error) {
				return kubernetesClient, nil
			}

			require.NoError(t, tc.Runtime.RegisterQController(omnictrl.NewKubernetesNodeAuditController(getKubernetesClient, 500*time.Millisecond)))

			clusterKubernetesNodes := omni.NewClusterKubernetesNodes(clusterID)
			clusterKubernetesNodes.TypedSpec().Value.Nodes = []string{"node1"}

			clusterKubernetesStatus := omni.NewKubernetesStatus(clusterID)
			clusterKubernetesStatus.TypedSpec().Value.Nodes = []*specs.KubernetesStatusSpec_NodeStatus{
				{Nodename: "node1"},
				{Nodename: "orphan-node"},
			}

			require.NoError(t, tc.State.Create(ctx, cluster))
			require.NoError(t, tc.State.Create(ctx, clusterKubernetesNodes))
			require.NoError(t, tc.State.Create(ctx, clusterKubernetesStatus))
		},
		func(ctx context.Context, tc testutils.TestContext) {
			skipReason := zap.String("reason", "cluster is locked")

			require.Eventually(t, func() bool {
				return observedLogs.FilterMessage("reconcile skipped").FilterField(skipReason).Len() > 0
			}, 20*time.Second, 100*time.Millisecond)

			require.Empty(t, kubernetesClient.getDeleted())

			_, err := safe.StateUpdateWithConflicts[*omni.Cluster](ctx, tc.State, cluster.Metadata(), func(res *omni.Cluster) error {
				res.Metadata().Annotations().Delete(omni.ClusterLocked)

				return nil
			})
			require.NoError(t, err)

			rtestutils.AssertResource(ctx, t, tc.State, clusterID, func(res *omni.KubernetesNodeAuditResult, assertion *assert.Assertions) {
				assertion.Equal([]string{"orphan-node"}, res.TypedSpec().Value.DeletedNodes)
			})
		},
	)
}
