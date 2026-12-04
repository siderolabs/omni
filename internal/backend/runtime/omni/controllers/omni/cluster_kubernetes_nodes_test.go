// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package omni_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/suite"

	"github.com/siderolabs/omni/client/pkg/omni/resources/omni"
	omnictrl "github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/omni"
)

type ClusterKubernetesNodesSuite struct {
	OmniSuite
}

func (suite *ClusterKubernetesNodesSuite) TestReconcile() {
	suite.startRuntime()

	suite.Require().NoError(suite.runtime.RegisterQController(omnictrl.NewClusterKubernetesNodesController()))

	clusterUUID := omni.NewClusterUUID("test-cluster")

	suite.Require().NoError(suite.state.Create(suite.ctx, clusterUUID))

	assertResource[*omni.ClusterKubernetesNodes](&suite.OmniSuite, omni.NewClusterKubernetesNodes("test-cluster").Metadata(),
		func(r *omni.ClusterKubernetesNodes, assertion *assert.Assertions) {
			assertion.Empty(r.TypedSpec().Value.Nodes)
		})

	createClusterMachine := func(id string, runsKubernetes bool) {
		clusterMachine := omni.NewClusterMachine(id)
		clusterMachine.Metadata().Labels().Set(omni.LabelCluster, "test-cluster")

		if !runsKubernetes {
			clusterMachine.Metadata().Labels().Set(omni.LabelNoKubernetes, "")
		}

		suite.Require().NoError(suite.state.Create(suite.ctx, clusterMachine))
	}

	createClusterMachine("test-node1", true)
	createClusterMachine("test-node2", true)
	createClusterMachine("test-node3", false)

	// add a single node

	identity1 := omni.NewClusterMachineIdentity("test-node1")

	identity1.Metadata().Labels().Set(omni.LabelCluster, "test-cluster")

	identity1.TypedSpec().Value.Nodename = "bbb"

	suite.Require().NoError(suite.state.Create(suite.ctx, identity1))

	assertResource[*omni.ClusterKubernetesNodes](&suite.OmniSuite, omni.NewClusterKubernetesNodes("test-cluster").Metadata(),
		func(r *omni.ClusterKubernetesNodes, assertion *assert.Assertions) {
			assertion.Equal([]string{"bbb"}, r.TypedSpec().Value.Nodes)
		})

	// add another node - assert that the nodeIds are sorted

	identity2 := omni.NewClusterMachineIdentity("test-node2")

	identity2.Metadata().Labels().Set(omni.LabelCluster, "test-cluster")

	identity2.TypedSpec().Value.Nodename = "aaa"

	suite.Require().NoError(suite.state.Create(suite.ctx, identity2))

	assertResource[*omni.ClusterKubernetesNodes](&suite.OmniSuite, omni.NewClusterKubernetesNodes("test-cluster").Metadata(),
		func(r *omni.ClusterKubernetesNodes, assertion *assert.Assertions) {
			assertion.Equal([]string{"aaa", "bbb"}, r.TypedSpec().Value.Nodes) // assert that it is sorted
		})

	// a machine without Kubernetes is not a Kubernetes node, even if it has a node name

	identity3 := omni.NewClusterMachineIdentity("test-node3")

	identity3.Metadata().Labels().Set(omni.LabelCluster, "test-cluster")

	identity3.TypedSpec().Value.Nodename = "ccc"

	suite.Require().NoError(suite.state.Create(suite.ctx, identity3))

	assertResource[*omni.ClusterKubernetesNodes](&suite.OmniSuite, omni.NewClusterKubernetesNodes("test-cluster").Metadata(),
		func(r *omni.ClusterKubernetesNodes, assertion *assert.Assertions) {
			assertion.Equal([]string{"aaa", "bbb"}, r.TypedSpec().Value.Nodes)
		})
}

func TestClusterKubernetesNodesSuite(t *testing.T) {
	t.Parallel()

	suite.Run(t, new(ClusterKubernetesNodesSuite))
}
