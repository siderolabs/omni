// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package omni_test

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/cosi-project/runtime/pkg/controller/generic/destroy"
	"github.com/cosi-project/runtime/pkg/resource"
	"github.com/cosi-project/runtime/pkg/resource/kvutils"
	"github.com/cosi-project/runtime/pkg/resource/rtestutils"
	"github.com/cosi-project/runtime/pkg/safe"
	"github.com/cosi-project/runtime/pkg/state"
	"github.com/google/uuid"
	"github.com/siderolabs/gen/optional"
	"github.com/siderolabs/gen/xslices"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	"github.com/siderolabs/omni/client/api/omni/specs"
	"github.com/siderolabs/omni/client/pkg/omni/resources/infra"
	"github.com/siderolabs/omni/client/pkg/omni/resources/omni"
	"github.com/siderolabs/omni/client/pkg/omni/resources/system"
	omnictrl "github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/omni"
)

type MachineSetNodeSuite struct {
	OmniSuite

	machinesOffset int
}

// SetupTest restarts the machine numbering: each test gets a new state, and the tests rely on
// the machines being allocated in the order they were created, which is the order of the IDs while they have one digit.
func (suite *MachineSetNodeSuite) SetupTest() {
	suite.OmniSuite.SetupTest()

	suite.machinesOffset = 0
}

func newMachineClass(selectors ...string) *omni.MachineClass {
	id := uuid.New().String()

	cls := omni.NewMachineClass(id)
	cls.TypedSpec().Value.MatchLabels = selectors

	return cls
}

func (suite *MachineSetNodeSuite) createMachines(labels ...map[string]string) []*omni.MachineStatus {
	res := make([]*omni.MachineStatus, 0, len(labels))

	ids := make([]string, 0, len(labels))

	for i, l := range labels {
		id := fmt.Sprintf("machine%d", suite.machinesOffset+i)

		machine := omni.NewMachine(id)

		machineStatus := omni.NewMachineStatus(id)

		machineStatus.Metadata().Labels().Do(func(temp kvutils.TempKV) {
			for k, v := range l {
				temp.Set(k, v)
			}
		})

		machineStatus.TypedSpec().Value.TalosVersion = "v1.6.0"
		machineStatus.Metadata().Labels().Set(omni.MachineStatusLabelTalosVersion, "v1.6.0")

		res = append(res, machineStatus)

		suite.Require().NoError(suite.state.Create(suite.ctx, machineStatus))
		suite.Require().NoError(suite.state.Create(suite.ctx, machine))

		ids = append(ids, machineStatus.Metadata().ID())
	}

	suite.machinesOffset += len(res)

	rtestutils.AssertResources(suite.ctx, suite.T(), suite.state, ids, func(*system.ResourceLabels[*omni.MachineStatus], *assert.Assertions) {})

	return res
}

func (suite *MachineSetNodeSuite) TestReconcile() {
	suite.startRuntime()

	ctx, cancel := context.WithTimeout(suite.ctx, time.Second*5)
	defer cancel()

	suite.Require().NoError(suite.runtime.RegisterQController(omnictrl.NewMachineSetNodeController()))
	suite.Require().NoError(suite.runtime.RegisterQController(omnictrl.NewMachineSetStatusController()))
	suite.Require().NoError(suite.runtime.RegisterQController(omnictrl.NewLabelsExtractorController[*omni.MachineStatus]()))
	suite.Require().NoError(suite.runtime.RegisterQController(destroy.NewController[*omni.MachineSetNode](optional.Some[uint](4))))

	machines := suite.createMachines(
		map[string]string{
			omni.MachineStatusLabelArch:            "amd64",
			omni.MachineStatusLabelAvailable:       "",
			omni.MachineStatusLabelConnected:       "",
			omni.MachineStatusLabelReadyToUse:      "",
			omni.MachineStatusLabelReportingEvents: "",
		},
		map[string]string{
			omni.MachineStatusLabelArch:            "amd64",
			omni.MachineStatusLabelAvailable:       "",
			omni.MachineStatusLabelConnected:       "",
			omni.MachineStatusLabelReadyToUse:      "",
			omni.MachineStatusLabelReportingEvents: "",
		},
		map[string]string{},
		map[string]string{
			omni.MachineStatusLabelCPU:             "AMD",
			omni.MachineStatusLabelAvailable:       "",
			"userlabel":                            "value",
			omni.MachineStatusLabelConnected:       "",
			omni.MachineStatusLabelReadyToUse:      "",
			omni.MachineStatusLabelReportingEvents: "",
		},
	)

	machineSet := omni.NewMachineSet("auto")

	assertMachineSetNode := func(machine *omni.MachineStatus) {
		rtestutils.AssertResources(
			ctx,
			suite.T(),
			suite.state,
			[]string{
				machine.Metadata().ID(),
			},
			func(n *omni.MachineSetNode, assert *assert.Assertions) {
				assert.Empty(n.Metadata().Owner())
			},
		)
	}

	assertNoMachineSetNode := func(machine *omni.MachineStatus) {
		rtestutils.AssertNoResource[*omni.MachineSetNode](
			ctx,
			suite.T(),
			suite.state,
			machine.Metadata().ID(),
		)
	}

	cluster := omni.NewCluster("cluster1")
	cluster.TypedSpec().Value.TalosVersion = "1.6.0"

	suite.Require().NoError(suite.state.Create(ctx, cluster))

	machineSet.Metadata().Labels().Set(omni.LabelCluster, cluster.Metadata().ID())
	machineSet.Metadata().Labels().Set(omni.LabelWorkerRole, "")

	machineClass := newMachineClass(fmt.Sprintf("%s==amd64", omni.MachineStatusLabelArch), "userlabel=value")

	machineSet.TypedSpec().Value.MachineAllocation = &specs.MachineSetSpec_MachineAllocation{
		Name:         machineClass.Metadata().ID(),
		MachineCount: 1,
	}

	suite.Require().NoError(suite.state.Create(ctx, machineClass))
	suite.Require().NoError(suite.state.Create(ctx, machineSet))

	assertMachineSetNode(machines[0])
	assertNoMachineSetNode(machines[1])
	assertNoMachineSetNode(machines[2])
	assertNoMachineSetNode(machines[3])

	machineClass = newMachineClass(fmt.Sprintf("%s==AMD", omni.MachineStatusLabelCPU))

	suite.Require().NoError(suite.state.Create(ctx, machineClass))

	_, err := safe.StateUpdateWithConflicts(ctx, suite.state, machineSet.Metadata(), func(ms *omni.MachineSet) error {
		ms.TypedSpec().Value.MachineAllocation.Name = machineClass.Metadata().ID()

		return nil
	})

	suite.Require().NoError(err)

	// no changes after updating machine set machine class
	// even though the node no longer matches the selector.
	// Omni should not automatically remove nodes.
	assertNoMachineSetNode(machines[3])
	assertMachineSetNode(machines[0])

	_, err = safe.StateUpdateWithConflicts(ctx, suite.state, machineSet.Metadata(), func(ms *omni.MachineSet) error {
		ms.TypedSpec().Value.MachineAllocation.MachineCount = 0

		return nil
	})

	suite.Require().NoError(err)

	// scale down to 0 should remove machine set node
	assertNoMachineSetNode(machines[0])

	_, err = safe.StateUpdateWithConflicts(ctx, suite.state, machineSet.Metadata(), func(ms *omni.MachineSet) error {
		ms.TypedSpec().Value.MachineAllocation.MachineCount = 3

		return nil
	})

	suite.Require().NoError(err)

	// scale back up to 3 after changing the machine class
	// should create a machine set node for the 3rd machine
	assertMachineSetNode(machines[3])
	assertNoMachineSetNode(machines[0])

	// add more machines and wait for the controller to scale up
	machines = append(machines, suite.createMachines(
		map[string]string{
			omni.MachineStatusLabelCPU:             "AMD",
			omni.MachineStatusLabelAvailable:       "",
			omni.MachineStatusLabelConnected:       "",
			omni.MachineStatusLabelReadyToUse:      "",
			omni.MachineStatusLabelReportingEvents: "",
		},
		map[string]string{
			omni.MachineStatusLabelCPU:             "AMD",
			omni.MachineStatusLabelConnected:       "",
			omni.MachineStatusLabelReadyToUse:      "",
			omni.MachineStatusLabelReportingEvents: "",
		},
		map[string]string{
			omni.MachineStatusLabelCPU:             "AMD",
			omni.MachineStatusLabelAvailable:       "",
			omni.MachineStatusLabelConnected:       "",
			omni.MachineStatusLabelReadyToUse:      "",
			omni.MachineStatusLabelReportingEvents: "",
		},
	)...)

	assertMachineSetNode(machines[4])
	assertMachineSetNode(machines[6])
	assertNoMachineSetNode(machines[5])

	// remove machine4 from Omni and see it being removed from the machine set
	rtestutils.Destroy[*omni.MachineStatus](ctx, suite.T(), suite.state, []string{machines[4].Metadata().ID()})
	rtestutils.Teardown[*omni.Machine](ctx, suite.T(), suite.state, []string{machines[4].Metadata().ID()})

	assertNoMachineSetNode(machines[4])

	// test machine request delete handling
	machineRequest := infra.NewMachineRequest("machine-request-1")

	suite.Require().NoError(suite.state.Create(ctx, machineRequest))

	machine := omni.NewMachine(machines[3].Metadata().ID()).Metadata()

	_, err = safe.StateUpdateWithConflicts(
		ctx, suite.state, machine,
		func(res *omni.Machine) error {
			res.Metadata().Labels().Set(omni.LabelMachineRequest, machineRequest.Metadata().ID())

			return nil
		},
	)

	suite.Require().NoError(err)

	rtestutils.Destroy[*infra.MachineRequest](ctx, suite.T(), suite.state, []string{machineRequest.Metadata().ID()})

	assertNoMachineSetNode(machines[3])

	rtestutils.Destroy[*omni.MachineSet](ctx, suite.T(), suite.state, []string{machineSet.Metadata().ID()})
}

func (suite *MachineSetNodeSuite) TestNoRaceBetweenCleanupAndMachineSetNodeController() {
	suite.startRuntime()

	ctx, cancel := context.WithTimeout(suite.ctx, time.Second*10)
	defer cancel()

	suite.Require().NoError(suite.runtime.RegisterQController(omnictrl.NewMachineSetNodeController()))
	suite.Require().NoError(suite.runtime.RegisterQController(omnictrl.NewLabelsExtractorController[*omni.MachineStatus]()))
	suite.Require().NoError(suite.runtime.RegisterController(omnictrl.NewMachineRequestStatusCleanupController()))
	suite.Require().NoError(suite.runtime.RegisterQController(destroy.NewController[*omni.MachineSetNode](optional.Some[uint](4))))

	cluster := omni.NewCluster("cluster-race")
	cluster.TypedSpec().Value.TalosVersion = "1.6.4"
	suite.Require().NoError(suite.state.Create(ctx, cluster))

	machineClass := newMachineClass(fmt.Sprintf("%s==amd64", omni.MachineStatusLabelArch))
	suite.Require().NoError(suite.state.Create(ctx, machineClass))

	machineRequest := infra.NewMachineRequest("request-race")
	suite.Require().NoError(suite.state.Create(ctx, machineRequest))

	machines := suite.createMachines(map[string]string{
		omni.MachineStatusLabelArch:            "amd64",
		omni.MachineStatusLabelAvailable:       "",
		omni.MachineStatusLabelConnected:       "",
		omni.MachineStatusLabelReadyToUse:      "",
		omni.MachineStatusLabelReportingEvents: "",
		omni.LabelMachineRequest:               machineRequest.Metadata().ID(),
	})
	machineID := machines[0].Metadata().ID()

	machineRequestStatus := infra.NewMachineRequestStatus(machineRequest.Metadata().ID())
	machineRequestStatus.TypedSpec().Value.Id = machineID
	suite.Require().NoError(suite.state.Create(ctx, machineRequestStatus))

	machineSet := omni.NewMachineSet("set-race")
	machineSet.Metadata().Labels().Set(omni.LabelCluster, cluster.Metadata().ID())
	machineSet.Metadata().Labels().Set(omni.LabelWorkerRole, "")
	machineSet.TypedSpec().Value.MachineAllocation = &specs.MachineSetSpec_MachineAllocation{
		Name:         machineClass.Metadata().ID(),
		MachineCount: 1,
	}
	suite.Require().NoError(suite.state.Create(ctx, machineSet))

	rtestutils.AssertResources(
		ctx, suite.T(), suite.state, []string{machineID},
		func(n *omni.MachineSetNode, assert *assert.Assertions) {},
	)

	initialMSN, err := safe.StateGetByID[*omni.MachineSetNode](ctx, suite.state, machineID)
	suite.Require().NoError(err)

	initialCreated := initialMSN.Metadata().Created()

	_, err = suite.state.Teardown(ctx, machineRequest.Metadata())
	suite.Require().NoError(err)

	_, err = suite.state.Teardown(ctx, machineRequestStatus.Metadata())
	suite.Require().NoError(err)

	// Under the bug, the cleanup handler destroys the MSN and MachineSetNodeController
	// immediately creates a new one for the same machine (new Created() timestamp).
	// Either keeping the original MSN or leaving it destroyed is acceptable, recreating is not.
	//
	// Capture the state into a local so the orphan tick goroutine that testify.Never may leave
	// running after timeout does not race with the next test's SetupTest overwriting suite.state.
	st := suite.state
	suite.Require().Never(func() bool {
		msn, getErr := safe.StateGetByID[*omni.MachineSetNode](ctx, st, machineID)
		if getErr != nil {
			return false
		}

		return msn.Metadata().Created().After(initialCreated)
	}, time.Second*2, time.Millisecond*50,
		"MachineSetNode should not be recreated by MachineSetNodeController after MachineRequestStatus cleanup destroyed it")
}

func (suite *MachineSetNodeSuite) TestScaleDownSkipsLockedMachines() {
	suite.startRuntime()

	ctx, cancel := context.WithTimeout(suite.ctx, time.Second*10)
	defer cancel()

	suite.Require().NoError(suite.runtime.RegisterQController(omnictrl.NewMachineSetNodeController()))
	suite.Require().NoError(suite.runtime.RegisterQController(omnictrl.NewLabelsExtractorController[*omni.MachineStatus]()))
	suite.Require().NoError(suite.runtime.RegisterQController(destroy.NewController[*omni.MachineSetNode](optional.Some[uint](4))))

	cluster := omni.NewCluster("cluster-locked")
	cluster.TypedSpec().Value.TalosVersion = "1.6.0"
	suite.Require().NoError(suite.state.Create(ctx, cluster))

	machineClass := newMachineClass(fmt.Sprintf("%s==amd64", omni.MachineStatusLabelArch))
	suite.Require().NoError(suite.state.Create(ctx, machineClass))

	machines := suite.createMachines(
		map[string]string{
			omni.MachineStatusLabelArch:            "amd64",
			omni.MachineStatusLabelAvailable:       "",
			omni.MachineStatusLabelDisconnected:    "",
			omni.MachineStatusLabelReadyToUse:      "",
			omni.MachineStatusLabelReportingEvents: "",
		},
		map[string]string{
			omni.MachineStatusLabelArch:            "amd64",
			omni.MachineStatusLabelAvailable:       "",
			omni.MachineStatusLabelConnected:       "",
			omni.MachineStatusLabelReadyToUse:      "",
			omni.MachineStatusLabelReportingEvents: "",
		},
	)

	// the disconnected machine is the first one to be removed on scale down, so it is the one to lock
	lockedID := machines[0].Metadata().ID()
	unlockedID := machines[1].Metadata().ID()

	machineSet := omni.NewMachineSet("set-locked")
	machineSet.Metadata().Labels().Set(omni.LabelCluster, cluster.Metadata().ID())
	machineSet.Metadata().Labels().Set(omni.LabelWorkerRole, "")
	machineSet.TypedSpec().Value.MachineAllocation = &specs.MachineSetSpec_MachineAllocation{
		Name:         machineClass.Metadata().ID(),
		MachineCount: 2,
	}
	suite.Require().NoError(suite.state.Create(ctx, machineSet))

	rtestutils.AssertResources(ctx, suite.T(), suite.state, []string{lockedID, unlockedID}, func(*omni.MachineSetNode, *assert.Assertions) {})

	_, err := safe.StateUpdateWithConflicts(ctx, suite.state, omni.NewMachineSetNode(lockedID, machineSet).Metadata(), func(res *omni.MachineSetNode) error {
		res.Metadata().Annotations().Set(omni.MachineLocked, "")

		return nil
	})
	suite.Require().NoError(err)

	_, err = safe.StateUpdateWithConflicts(ctx, suite.state, machineSet.Metadata(), func(ms *omni.MachineSet) error {
		ms.TypedSpec().Value.MachineAllocation.MachineCount = 0

		return nil
	})
	suite.Require().NoError(err)

	rtestutils.AssertNoResource[*omni.MachineSetNode](ctx, suite.T(), suite.state, unlockedID)
	rtestutils.AssertResource(ctx, suite.T(), suite.state, lockedID, func(res *omni.MachineSetNode, assert *assert.Assertions) {
		assert.Equal(resource.PhaseRunning, res.Metadata().Phase())
	})

	_, err = safe.StateUpdateWithConflicts(ctx, suite.state, omni.NewMachineSetNode(lockedID, machineSet).Metadata(), func(res *omni.MachineSetNode) error {
		res.Metadata().Annotations().Delete(omni.MachineLocked)

		return nil
	})
	suite.Require().NoError(err)

	rtestutils.AssertNoResource[*omni.MachineSetNode](ctx, suite.T(), suite.state, lockedID)
}

func (suite *MachineSetNodeSuite) TestAutoscaled() {
	suite.startRuntime()

	ctx, cancel := context.WithTimeout(suite.ctx, time.Second*10)
	defer cancel()

	suite.Require().NoError(suite.runtime.RegisterQController(omnictrl.NewMachineSetNodeController()))
	suite.Require().NoError(suite.runtime.RegisterQController(omnictrl.NewLabelsExtractorController[*omni.MachineStatus]()))
	suite.Require().NoError(suite.runtime.RegisterQController(destroy.NewController[*omni.MachineSetNode](optional.Some[uint](4))))

	cluster := omni.NewCluster("cluster-autoscaled")
	cluster.TypedSpec().Value.TalosVersion = "1.6.0"
	suite.Require().NoError(suite.state.Create(ctx, cluster))

	machineClass := omni.NewMachineClass("autoscaled")
	machineClass.TypedSpec().Value.AutoProvision = &specs.MachineClassSpec_Provision{ProviderId: "test"}
	suite.Require().NoError(suite.state.Create(ctx, machineClass))

	const machineSetID = "set-autoscaled"

	machineLabels := func(requestID string) map[string]string {
		return map[string]string{
			omni.LabelMachineRequestSet:            machineSetID,
			omni.LabelMachineRequest:               requestID,
			omni.MachineStatusLabelAvailable:       "",
			omni.MachineStatusLabelConnected:       "",
			omni.MachineStatusLabelReadyToUse:      "",
			omni.MachineStatusLabelReportingEvents: "",
		}
	}

	requestIDs := []string{"request-0", "request-1", "request-2"}

	for _, id := range requestIDs {
		suite.Require().NoError(suite.state.Create(ctx, infra.NewMachineRequest(id)))
	}

	machines := suite.createMachines(machineLabels(requestIDs[0]), machineLabels(requestIDs[1]), machineLabels(requestIDs[2]))

	machineIDs := make([]string, 0, len(machines))
	for _, machine := range machines {
		machineIDs = append(machineIDs, machine.Metadata().ID())
	}

	machineSet := omni.NewMachineSet(machineSetID)
	machineSet.Metadata().Labels().Set(omni.LabelCluster, cluster.Metadata().ID())
	machineSet.Metadata().Labels().Set(omni.LabelWorkerRole, "")
	machineSet.TypedSpec().Value.MachineAllocation = &specs.MachineSetSpec_MachineAllocation{
		Name:           machineClass.Metadata().ID(),
		AllocationType: specs.MachineSetSpec_MachineAllocation_Auto,
		Autoscaling: &specs.MachineSetSpec_MachineAllocation_Autoscaling{
			MinCount: 1,
			MaxCount: 2,
		},
	}
	suite.Require().NoError(suite.state.Create(ctx, machineSet))

	countNodes := func() int {
		list, err := safe.StateListAll[*omni.MachineSetNode](ctx, suite.state, state.WithLabelQuery(resource.LabelEqual(omni.LabelMachineSet, machineSetID)))
		suite.Require().NoError(err)

		return list.Len()
	}

	// no scale request yet: nothing is allocated
	time.Sleep(200 * time.Millisecond)
	suite.Require().Zero(countNodes())

	// the requested count is clamped to the max
	scaleRequest := omni.NewMachineSetScaleRequest(machineSetID)
	scaleRequest.TypedSpec().Value.TargetCount = 5
	suite.Require().NoError(suite.state.Create(ctx, scaleRequest))

	suite.Require().EventuallyWithT(func(collect *assert.CollectT) {
		assert.Equal(collect, 2, countNodes())
	}, 5*time.Second, 50*time.Millisecond)

	time.Sleep(200 * time.Millisecond)
	suite.Require().Equal(2, countNodes())

	nodes, err := safe.StateListAll[*omni.MachineSetNode](ctx, suite.state, state.WithLabelQuery(resource.LabelEqual(omni.LabelMachineSet, machineSetID)))
	suite.Require().NoError(err)

	nodeIDs := xslices.Map(slices.Collect(nodes.All()), func(n *omni.MachineSetNode) string { return n.Metadata().ID() })

	// the machine request ID is copied to the machine set node, it becomes the provider ID of the node
	for node := range nodes.All() {
		requestID, ok := node.Metadata().Labels().Get(omni.LabelMachineRequest)
		suite.Require().True(ok)
		suite.Require().Equal(requestIDs[slices.Index(machineIDs, node.Metadata().ID())], requestID)
	}

	// the cluster autoscaler picks the newest node for the removal: exactly that node is removed
	picked := nodeIDs[len(nodeIDs)-1]
	kept := nodeIDs[0]

	pickedRequest := requestIDs[slices.Index(machineIDs, picked)]

	_, err = safe.StateUpdateWithConflicts(ctx, suite.state, scaleRequest.Metadata(), func(res *omni.MachineSetScaleRequest) error {
		res.TypedSpec().Value.TargetCount = 1
		res.TypedSpec().Value.DeleteRequestIds = []string{pickedRequest}

		return nil
	})
	suite.Require().NoError(err)

	rtestutils.AssertNoResource[*omni.MachineSetNode](ctx, suite.T(), suite.state, picked)
	rtestutils.AssertResource(ctx, suite.T(), suite.state, kept, func(res *omni.MachineSetNode, assert *assert.Assertions) {
		assert.Equal(resource.PhaseRunning, res.Metadata().Phase())
	})

	time.Sleep(200 * time.Millisecond)
	suite.Require().Equal(1, countNodes(), "the removed node must not be replaced")

	// the locked node is kept, even though it is picked
	keptRequest := requestIDs[slices.Index(machineIDs, kept)]

	setLocked := func(locked bool) {
		_, err = safe.StateUpdateWithConflicts(ctx, suite.state, omni.NewMachineSetNode(kept, machineSet).Metadata(), func(res *omni.MachineSetNode) error {
			if locked {
				res.Metadata().Annotations().Set(omni.MachineLocked, "")
			} else {
				res.Metadata().Annotations().Delete(omni.MachineLocked)
			}

			return nil
		})
		suite.Require().NoError(err)
	}

	setLocked(true)

	_, err = safe.StateUpdateWithConflicts(ctx, suite.state, scaleRequest.Metadata(), func(res *omni.MachineSetScaleRequest) error {
		res.TypedSpec().Value.DeleteRequestIds = []string{pickedRequest, keptRequest}

		return nil
	})
	suite.Require().NoError(err)

	time.Sleep(200 * time.Millisecond)

	rtestutils.AssertResource(ctx, suite.T(), suite.state, kept, func(res *omni.MachineSetNode, assert *assert.Assertions) {
		assert.Equal(resource.PhaseRunning, res.Metadata().Phase())
	})

	// once unlocked, it is removed even though the machine set is not above the target count,
	// and it is replaced by the only machine which was not picked
	setLocked(false)

	rtestutils.AssertNoResource[*omni.MachineSetNode](ctx, suite.T(), suite.state, kept)

	replacement := machineIDs[slices.IndexFunc(machineIDs, func(id string) bool { return id != kept && id != picked })]

	rtestutils.AssertResource(ctx, suite.T(), suite.state, replacement, func(res *omni.MachineSetNode, assert *assert.Assertions) {
		assert.Equal(resource.PhaseRunning, res.Metadata().Phase())
	})

	time.Sleep(200 * time.Millisecond)
	suite.Require().Equal(1, countNodes(), "the picked machines must not be added back")
}

func TestSortFunction(t *testing.T) {
	machineStatuses := map[resource.ID]*system.ResourceLabels[*omni.MachineStatus]{}
	machineSetNodes := make([]*omni.MachineSetNode, 0, 10)

	for i := range 10 {
		id := strconv.Itoa(i)

		machineStatuses[id] = system.NewResourceLabels[*omni.MachineStatus](id)

		machineSetNode := omni.NewMachineSetNode(id, omni.NewMachineSet("ms"))
		machineSetNode.Metadata().SetCreated(time.Now())

		machineSetNodes = append(machineSetNodes, machineSetNode)
	}

	slices.SortStableFunc(machineSetNodes, omnictrl.GetMachineSetNodeSortFunction(machineStatuses))

	require := require.New(t)

	for i := range len(machineSetNodes) - 1 {
		require.Equal(-1, machineSetNodes[i].Metadata().Created().Compare(machineSetNodes[i+1].Metadata().Created()))
	}

	machineStatuses["9"].Metadata().Labels().Set(omni.MachineStatusLabelDisconnected, "")

	slices.SortStableFunc(machineSetNodes, omnictrl.GetMachineSetNodeSortFunction(machineStatuses))

	machineStatuses["2"].Metadata().Labels().Set(omni.MachineStatusLabelDisconnected, "")

	slices.SortStableFunc(machineSetNodes, omnictrl.GetMachineSetNodeSortFunction(machineStatuses))

	require.Equal("2", machineSetNodes[0].Metadata().ID())
	require.Equal("9", machineSetNodes[1].Metadata().ID())
}

func TestMachineSetNodeSuite(t *testing.T) {
	suite.Run(t, new(MachineSetNodeSuite))
}
