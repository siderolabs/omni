// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package omni_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/cosi-project/runtime/pkg/resource/rtestutils"
	"github.com/cosi-project/runtime/pkg/safe"
	"github.com/siderolabs/go-retry/retry"
	machineapi "github.com/siderolabs/talos/pkg/machinery/api/machine"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/suite"

	"github.com/siderolabs/omni/client/api/omni/specs"
	"github.com/siderolabs/omni/client/pkg/omni/resources/omni"
	omnictrl "github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/omni"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/testutils/rmock"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/testutils/rmock/options"
)

type ClusterMachineStatusSuite struct {
	OmniSuite
}

func (suite *ClusterMachineStatusSuite) setup() {
	suite.startRuntime()

	suite.Require().NoError(suite.runtime.RegisterQController(omnictrl.NewClusterMachineStatusController()))
}

func (suite *ClusterMachineStatusSuite) TearDownTest() {
	rtestutils.DestroyAll[*omni.ClusterMachine](suite.ctx, suite.T(), suite.state)
	rtestutils.DestroyAll[*omni.Machine](suite.ctx, suite.T(), suite.state)
	rtestutils.DestroyAll[*omni.MachineStatus](suite.ctx, suite.T(), suite.state)
	rtestutils.DestroyAll[*omni.MachineSetNode](suite.ctx, suite.T(), suite.state)
	rtestutils.DestroyAll[*omni.ClusterMachineConfigStatus](suite.ctx, suite.T(), suite.state)
	rtestutils.DestroyAll[*omni.MachineStatusSnapshot](suite.ctx, suite.T(), suite.state)
	rtestutils.DestroyAll[*omni.MachinePendingUpdates](suite.ctx, suite.T(), suite.state)

	suite.OmniSuite.TearDownTest()
}

func (suite *ClusterMachineStatusSuite) TestNoMachineStatusSnapShotClusterStatusZeroValue() {
	suite.setupStageTest(&machineapi.MachineStatusEvent{Stage: machineapi.MachineStatusEvent_RUNNING}, true)

	// when
	rtestutils.Destroy[*omni.MachineStatus](suite.ctx, suite.T(), suite.state, []string{testID})

	// then
	suite.assertStage(specs.ClusterMachineStatusSpec_UNKNOWN, false)
}

func (suite *ClusterMachineStatusSuite) TestApplyConfigErrorPropagation() {
	suite.setupStageTest(&machineapi.MachineStatusEvent{Stage: machineapi.MachineStatusEvent_RUNNING}, true)

	rmock.Mock[*omni.ClusterMachineConfigStatus](
		suite.ctx, suite.T(), suite.state, options.WithID(testID),
		options.Modify(func(s *omni.ClusterMachineConfigStatus) error {
			s.TypedSpec().Value.LastConfigError = "TestApplyConfigErrorPropagation error"
			s.TypedSpec().Value.VersionContract = "v1.13"

			return nil
		}),
	)

	clusterMachineStatus := omni.NewClusterMachineStatus(testID)

	err := retry.Constant(5*time.Second, retry.WithUnits(100*time.Millisecond)).RetryWithContext(suite.ctx, func(ctx context.Context) error {
		res, resErr := safe.StateGet[*omni.ClusterMachineStatus](ctx, suite.state, clusterMachineStatus.Metadata())
		if resErr != nil {
			return retry.ExpectedError(resErr)
		}

		if res.TypedSpec().Value.LastConfigError != "TestApplyConfigErrorPropagation error" {
			return retry.ExpectedErrorf("error not set")
		}

		if res.TypedSpec().Value.ConfigUpToDate {
			return retry.ExpectedErrorf("config is up to date")
		}

		if res.TypedSpec().Value.ConfigApplyStatus != specs.ConfigApplyStatus_FAILED {
			return retry.ExpectedErrorf("config apply status is not failed")
		}

		if res.TypedSpec().Value.VersionContract != "v1.13" {
			return retry.ExpectedErrorf("version contract not set")
		}

		return nil
	})
	suite.Require().NoError(err)

	rmock.Destroy[*omni.ClusterMachineConfigStatus](suite.ctx, suite.T(), suite.state, []string{testID})

	err = retry.Constant(5*time.Second, retry.WithUnits(100*time.Millisecond)).RetryWithContext(suite.ctx, func(ctx context.Context) error {
		res, resErr := safe.StateGet[*omni.ClusterMachineStatus](ctx, suite.state, clusterMachineStatus.Metadata())
		if resErr != nil {
			return retry.ExpectedError(resErr)
		}

		if res.TypedSpec().Value.LastConfigError != "" {
			return retry.ExpectedErrorf("error not cleared")
		}

		if res.TypedSpec().Value.VersionContract != "v1.13" {
			return fmt.Errorf("version contract changed to %q", res.TypedSpec().Value.VersionContract)
		}

		return nil
	})
	suite.Assert().NoError(err)
}

func (suite *ClusterMachineStatusSuite) TestOutdatedConfig() {
	suite.setupStageTest(&machineapi.MachineStatusEvent{Stage: machineapi.MachineStatusEvent_RUNNING}, true)

	rmock.Mock[*omni.MachinePendingUpdates](
		suite.ctx, suite.T(), suite.state, options.WithID(testID),
		options.Modify(func(res *omni.MachinePendingUpdates) error {
			return res.TypedSpec().Value.SetUncompressedData([]byte("config diff"))
		}),
	)

	clusterMachineStatus := omni.NewClusterMachineStatus(testID)

	err := retry.Constant(5*time.Second, retry.WithUnits(100*time.Millisecond)).RetryWithContext(suite.ctx, func(ctx context.Context) error {
		res, resErr := safe.StateGet[*omni.ClusterMachineStatus](ctx, suite.state, clusterMachineStatus.Metadata())
		if resErr != nil {
			return retry.ExpectedError(resErr)
		}

		if res.TypedSpec().Value.ConfigUpToDate {
			return retry.ExpectedErrorf("config is up to date")
		}

		if res.TypedSpec().Value.ConfigApplyStatus != specs.ConfigApplyStatus_PENDING {
			return retry.ExpectedErrorf("config apply status is not pending")
		}

		return nil
	})
	suite.Assert().NoError(err)
}

func (suite *ClusterMachineStatusSuite) TestPendingUpgradeOnly() {
	suite.setupStageTest(&machineapi.MachineStatusEvent{Stage: machineapi.MachineStatusEvent_RUNNING}, true)

	rmock.Mock[*omni.MachinePendingUpdates](
		suite.ctx, suite.T(), suite.state, options.WithID(testID),
		options.Modify(func(res *omni.MachinePendingUpdates) error {
			res.TypedSpec().Value.Upgrade = &specs.MachinePendingUpdatesSpec_Upgrade{
				FromVersion: "1.13.0",
				ToVersion:   "1.14.0",
			}

			return nil
		}),
	)

	rtestutils.AssertResource(suite.ctx, suite.T(), suite.state, testID, func(res *omni.ClusterMachineStatus, assertion *assert.Assertions) {
		assertion.True(res.TypedSpec().Value.ConfigUpToDate)
		assertion.Equal(specs.ConfigApplyStatus_APPLIED, res.TypedSpec().Value.ConfigApplyStatus)
	})
}

func (suite *ClusterMachineStatusSuite) TestKubernetesEnabled() {
	suite.setupStageTest(&machineapi.MachineStatusEvent{Stage: machineapi.MachineStatusEvent_RUNNING}, true)

	assertFeatures := func(expectedKubernetes, expectedEtcd bool) {
		rtestutils.AssertResource(suite.ctx, suite.T(), suite.state, testID, func(res *omni.ClusterMachineStatus, assertion *assert.Assertions) {
			_, noKubernetes := res.Metadata().Labels().Get(omni.LabelNoKubernetes)

			assertion.Equal(!expectedKubernetes, noKubernetes)
			assertion.Equal(expectedKubernetes, res.TypedSpec().Value.KubernetesEnabled)
			assertion.Equal(expectedEtcd, res.TypedSpec().Value.EtcdEnabled)
		})
	}

	// the machine is a worker, so it never runs etcd
	assertKubernetesEnabled := func(expected bool) { assertFeatures(expected, false) }

	// the machine without the label runs Kubernetes
	assertKubernetesEnabled(true)

	// the label is propagated to the status, and the status reports that the machine doesn't run Kubernetes
	rmock.Mock[*omni.ClusterMachine](
		suite.ctx, suite.T(), suite.state,
		options.WithID(testID),
		options.EmptyLabel(omni.LabelNoKubernetes),
	)

	assertKubernetesEnabled(false)

	// the label is removed from the status once it is removed from the cluster machine
	rmock.Mock[*omni.ClusterMachine](
		suite.ctx, suite.T(), suite.state,
		options.WithID(testID),
		options.Modify(func(res *omni.ClusterMachine) error {
			res.Metadata().Labels().Delete(omni.LabelNoKubernetes)

			return nil
		}),
	)

	assertKubernetesEnabled(true)

	// a control plane runs etcd, unless it doesn't run Kubernetes
	rmock.Mock[*omni.ClusterMachine](
		suite.ctx, suite.T(), suite.state,
		options.WithID(testID),
		options.Modify(func(res *omni.ClusterMachine) error {
			res.Metadata().Labels().Delete(omni.LabelWorkerRole)
			res.Metadata().Labels().Set(omni.LabelControlPlaneRole, "")

			return nil
		}),
	)

	assertFeatures(true, true)

	rmock.Mock[*omni.ClusterMachine](
		suite.ctx, suite.T(), suite.state,
		options.WithID(testID),
		options.EmptyLabel(omni.LabelNoKubernetes),
	)

	assertFeatures(false, false)
}

func (suite *ClusterMachineStatusSuite) setupStageTest(machineStatusEvent *machineapi.MachineStatusEvent, connected bool) {
	suite.setup()

	testID := "testID"

	cluster := rmock.Mock[*omni.Cluster](suite.ctx, suite.T(), suite.state)
	rmock.Mock[*omni.ClusterSecrets](suite.ctx, suite.T(), suite.state, options.WithID(cluster.Metadata().ID()))

	machine := omni.NewMachine(testID)
	machine.TypedSpec().Value.Connected = connected
	machineStatus := omni.NewMachineStatus(testID)

	rmock.Mock[*omni.MachineSetNode](
		suite.ctx, suite.T(), suite.state,
		options.WithID(testID),
		options.LabelCluster(cluster),
		options.EmptyLabel(omni.LabelWorkerRole),
	)

	rmock.Mock[*omni.ClusterMachine](
		suite.ctx, suite.T(), suite.state,
		options.WithID(testID),
	)

	statusSnapshot := omni.NewMachineStatusSnapshot(testID)
	statusSnapshot.TypedSpec().Value.MachineStatus = machineStatusEvent

	rmock.Mock[*omni.MachineConfigGenOptions](
		suite.ctx, suite.T(), suite.state,
		options.WithID(testID),
	)

	rmock.Mock[*omni.ClusterMachineConfig](
		suite.ctx, suite.T(), suite.state,
		options.WithID(testID),
	)

	rmock.Mock[*omni.ClusterMachineConfigStatus](
		suite.ctx, suite.T(), suite.state,
		options.WithID(testID),
	)

	suite.Assert().NoError(suite.state.Create(suite.ctx, machine))
	suite.Assert().NoError(suite.state.Create(suite.ctx, machineStatus))
	suite.Assert().NoError(suite.state.Create(suite.ctx, statusSnapshot))
}

func (suite *ClusterMachineStatusSuite) assertStage(expectedStage specs.ClusterMachineStatusSpec_Stage, expectedReadiness bool) {
	assertResource(
		&suite.OmniSuite,
		*omni.NewClusterMachineStatus("testID").Metadata(),
		func(status *omni.ClusterMachineStatus, assertions *assert.Assertions) {
			statusVal := status.TypedSpec().Value

			assertions.Equal(expectedReadiness, statusVal.Ready)
			assertions.Equal(expectedStage, statusVal.Stage)
		},
	)
}

func (suite *ClusterMachineStatusSuite) TestDestroying() {
	suite.setupStageTest(&machineapi.MachineStatusEvent{Stage: machineapi.MachineStatusEvent_RESETTING}, true)

	suite.assertStage(specs.ClusterMachineStatusSpec_DESTROYING, false)
}

func (suite *ClusterMachineStatusSuite) TestInstalling() {
	suite.setupStageTest(&machineapi.MachineStatusEvent{Stage: machineapi.MachineStatusEvent_INSTALLING}, true)

	suite.assertStage(specs.ClusterMachineStatusSpec_INSTALLING, false)
}

func (suite *ClusterMachineStatusSuite) TestBoot() {
	suite.setupStageTest(&machineapi.MachineStatusEvent{Stage: machineapi.MachineStatusEvent_BOOTING}, true)

	suite.assertStage(specs.ClusterMachineStatusSpec_BOOTING, false)
}

func (suite *ClusterMachineStatusSuite) TestReboot() {
	suite.setupStageTest(&machineapi.MachineStatusEvent{Stage: machineapi.MachineStatusEvent_REBOOTING}, true)

	suite.assertStage(specs.ClusterMachineStatusSpec_REBOOTING, false)
}

func (suite *ClusterMachineStatusSuite) TestRunning() {
	suite.setupStageTest(&machineapi.MachineStatusEvent{
		Stage:  machineapi.MachineStatusEvent_RUNNING,
		Status: &machineapi.MachineStatusEvent_MachineStatus{Ready: true},
	}, true)

	suite.assertStage(specs.ClusterMachineStatusSpec_RUNNING, true)
}

func (suite *ClusterMachineStatusSuite) TestRunningNotConnected() {
	suite.setupStageTest(&machineapi.MachineStatusEvent{
		Stage:  machineapi.MachineStatusEvent_RUNNING,
		Status: &machineapi.MachineStatusEvent_MachineStatus{Ready: true},
	}, false)

	suite.assertStage(specs.ClusterMachineStatusSpec_RUNNING, false)
}

func (suite *ClusterMachineStatusSuite) TestRunningNotReady() {
	suite.setupStageTest(&machineapi.MachineStatusEvent{Stage: machineapi.MachineStatusEvent_RUNNING}, true)

	suite.assertStage(specs.ClusterMachineStatusSpec_RUNNING, false)
}

func TestClusterMachineStatusSuite(t *testing.T) {
	t.Parallel()

	suite.Run(t, new(ClusterMachineStatusSuite))
}
