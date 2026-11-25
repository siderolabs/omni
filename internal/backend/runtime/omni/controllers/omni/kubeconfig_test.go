// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package omni_test

import (
	"context"
	"testing"
	"time"

	"github.com/cosi-project/runtime/pkg/resource"
	"github.com/cosi-project/runtime/pkg/resource/rtestutils"
	"github.com/cosi-project/runtime/pkg/safe"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/siderolabs/omni/client/api/omni/specs"
	"github.com/siderolabs/omni/client/pkg/omni/resources/omni"
	"github.com/siderolabs/omni/client/pkg/omni/resources/siderolink"
	"github.com/siderolabs/omni/client/pkg/omni/resources/system"
	omnictrl "github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/omni"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/omni/secrets"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/testutils"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/testutils/rmock"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/testutils/rmock/options"
)

type KubeconfigSuite struct {
	OmniSuite
}

func (suite *KubeconfigSuite) TestReconcile() {
	require := suite.Require()

	suite.startRuntime()

	suite.Require().NoError(suite.runtime.RegisterQController(secrets.NewSecretsController(nil, false)))
	suite.Require().NoError(suite.runtime.RegisterController(omnictrl.NewClusterLoadBalancerController(1000, 2000)))
	suite.Require().NoError(suite.runtime.RegisterQController(omnictrl.NewKubeconfigController(2 * time.Second)))

	siderolinkConfig := siderolink.NewConfig()
	siderolinkConfig.TypedSpec().Value.ServerAddress = "fa87::1"
	require.NoError(suite.state.Create(suite.ctx, siderolinkConfig))

	clusterName := "talos-default-3"

	cluster := omni.NewCluster(clusterName)
	cluster.TypedSpec().Value.TalosVersion = "1.2.0"
	require.NoError(suite.state.Create(suite.ctx, cluster))

	machineSet := omni.NewMachineSet(omni.ControlPlanesResourceID(cluster.Metadata().ID()))

	machineSet.Metadata().Labels().Set(omni.LabelControlPlaneRole, "")
	machineSet.Metadata().Labels().Set(omni.LabelCluster, clusterName)

	require.NoError(suite.state.Create(suite.ctx, machineSet))

	var firstKubeconfig []byte

	config := omni.NewKubeconfig(clusterName)
	assertResource(
		&suite.OmniSuite,
		*config.Metadata(),
		func(res *omni.Kubeconfig, _ *assert.Assertions) {
			spec := res.TypedSpec().Value

			_, err := clientcmd.RESTConfigFromKubeConfig(spec.Data)
			suite.Require().NoError(err)

			firstKubeconfig = spec.Data
		},
	)

	// wait 1 second so that the certificate is 50% stale
	time.Sleep(1 * time.Second)

	// issue a refresh tick
	suite.Require().NoError(suite.state.Create(suite.ctx, system.NewCertRefreshTick("refresh")))

	assertResource(
		&suite.OmniSuite,
		*config.Metadata(),
		func(res *omni.Kubeconfig, assertions *assert.Assertions) {
			spec := res.TypedSpec().Value

			// cert should be refreshed
			assertions.NotEqual(firstKubeconfig, spec.Data)
		},
	)

	rtestutils.Destroy[*omni.Cluster](suite.ctx, suite.T(), suite.state, []resource.ID{cluster.Metadata().ID()})
	assertNoResource(&suite.OmniSuite, config)
}

func TestKubeconfigSuite(t *testing.T) {
	t.Parallel()

	suite.Run(t, new(KubeconfigSuite))
}

func TestKubeconfigKubernetesDisabled(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	testutils.WithRuntime(
		ctx,
		t,
		testutils.TestOptions{},
		func(_ context.Context, testContext testutils.TestContext) {
			require.NoError(t, testContext.Runtime.RegisterQController(omnictrl.NewKubeconfigController(time.Hour)))
		},
		func(ctx context.Context, testContext testutils.TestContext) {
			st := testContext.State

			const (
				enabledCluster  = "with-kubernetes"
				disabledCluster = "no-kubernetes"
			)

			rmock.Mock[*omni.Cluster](ctx, t, st, options.WithID(enabledCluster))
			rmock.Mock[*omni.Cluster](ctx, t, st, options.WithID(disabledCluster), options.Modify(func(res *omni.Cluster) error {
				res.TypedSpec().Value.Features = &specs.ClusterSpec_Features{Kubernetes: specs.FeatureState_FEATURE_STATE_DISABLED}

				return nil
			}))

			for _, id := range []string{enabledCluster, disabledCluster} {
				rmock.Mock[*omni.LoadBalancerConfig](ctx, t, st, options.WithID(id))
				rmock.Mock[*omni.ClusterSecrets](ctx, t, st, options.WithID(id))
			}

			// the secrets of the cluster without Kubernetes really have no Kubernetes CA
			disabledSecrets, err := safe.StateGetByID[*omni.ClusterSecrets](ctx, st, disabledCluster)
			require.NoError(t, err)

			bundle, err := omni.ToSecretsBundle(disabledSecrets.TypedSpec().Value.Data)
			require.NoError(t, err)
			require.Nil(t, bundle.Certs.K8s)
			require.True(t, disabledSecrets.TypedSpec().Value.GetKubernetesDisabled())

			rtestutils.AssertResources(ctx, t, st, []resource.ID{enabledCluster}, func(res *omni.Kubeconfig, a *assert.Assertions) {
				_, err := clientcmd.RESTConfigFromKubeConfig(res.TypedSpec().Value.Data)
				a.NoError(err)
			})

			rtestutils.AssertNoResource[*omni.Kubeconfig](ctx, t, st, disabledCluster)
		},
	)
}
