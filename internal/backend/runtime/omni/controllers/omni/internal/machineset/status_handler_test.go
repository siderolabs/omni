// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package machineset_test

import (
	"reflect"
	"slices"
	"testing"

	"github.com/cosi-project/runtime/pkg/resource"
	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	"github.com/siderolabs/gen/ensure"
	"github.com/siderolabs/gen/pair"
	"github.com/siderolabs/gen/xslices"
	"github.com/stretchr/testify/require"

	"github.com/siderolabs/omni/client/api/omni/specs"
	"github.com/siderolabs/omni/client/pkg/omni/resources/omni"
	"github.com/siderolabs/omni/client/pkg/omni/resources/system"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/omni/internal/machineset"
)

func newMachinePendingUpdatesWithConfigDiff(id, configDiff string) *omni.MachinePendingUpdates {
	res := omni.NewMachinePendingUpdates(id)

	ensure.NoError(res.TypedSpec().Value.SetUncompressedData([]byte(configDiff)))

	return res
}

func newClusterMachineStatus(id string, stage specs.ClusterMachineStatusSpec_Stage, ready, connected bool) *omni.ClusterMachineStatus {
	res := omni.NewClusterMachineStatus(id)
	res.TypedSpec().Value.Ready = ready
	res.TypedSpec().Value.Stage = stage

	if connected {
		res.Metadata().Labels().Set(omni.MachineStatusLabelConnected, "")
	}

	return res
}

func newMachineSet(machineCount int) *omni.MachineSet {
	res := omni.NewMachineSet("test")
	res.TypedSpec().Value.MachineAllocation = &specs.MachineSetSpec_MachineAllocation{
		MachineCount: uint32(machineCount),
	}

	return res
}

//nolint:maintidx
func TestStatusHandler(t *testing.T) {
	ms := omni.NewMachineSet("")

	var patches []*omni.ConfigPatch

	//nolint:govet
	for _, tt := range []struct {
		name                         string
		machineSet                   *omni.MachineSet
		machineSetNodes              []*omni.MachineSetNode
		clusterMachines              []*omni.ClusterMachine
		machineStatuses              []*system.ResourceLabels[*omni.MachineStatus]
		clusterMachineStatuses       []*omni.ClusterMachineStatus
		clusterMachineConfigStatuses []*omni.ClusterMachineConfigStatus
		pendingMachineUpdates        []*omni.MachinePendingUpdates
		expectedStatus               *specs.MachineSetStatusSpec
	}{
		{
			name: "running no machines",
			expectedStatus: &specs.MachineSetStatusSpec{
				Phase:      specs.MachineSetPhase_Running,
				Ready:      true,
				Machines:   &specs.Machines{},
				ConfigHash: "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
			},
		},
		{
			name: "running 2 machines",
			machineSetNodes: []*omni.MachineSetNode{
				omni.NewMachineSetNode("a", ms),
				omni.NewMachineSetNode("b", ms),
			},
			machineStatuses: []*system.ResourceLabels[*omni.MachineStatus]{
				system.NewResourceLabels[*omni.MachineStatus]("a"),
				system.NewResourceLabels[*omni.MachineStatus]("b"),
			},
			clusterMachines: []*omni.ClusterMachine{
				withUpdateInputVersions(omni.NewClusterMachine("a"), patches...),
				withUpdateInputVersions(omni.NewClusterMachine("b"), patches...),
			},
			clusterMachineStatuses: []*omni.ClusterMachineStatus{
				newClusterMachineStatus("a", specs.ClusterMachineStatusSpec_RUNNING, true, true),
				newClusterMachineStatus("b", specs.ClusterMachineStatusSpec_RUNNING, true, true),
			},
			expectedStatus: &specs.MachineSetStatusSpec{
				Phase: specs.MachineSetPhase_Running,
				Ready: true,
				Machines: &specs.Machines{
					Total:     2,
					Healthy:   2,
					Connected: 2,
					Requested: 2,
				},
				ConfigHash: "fb8e20fc2e4c3f248c60c39bd652f3c1347298bb977b8b4d5903b85055620603",
			},
		},
		{
			name: "pending update 2 machines",
			machineSetNodes: []*omni.MachineSetNode{
				omni.NewMachineSetNode("a", ms),
				omni.NewMachineSetNode("b", ms),
			},
			machineStatuses: []*system.ResourceLabels[*omni.MachineStatus]{
				system.NewResourceLabels[*omni.MachineStatus]("a"),
				system.NewResourceLabels[*omni.MachineStatus]("b"),
			},
			clusterMachines: []*omni.ClusterMachine{
				omni.NewClusterMachine("a"),
				omni.NewClusterMachine("b"),
			},
			clusterMachineStatuses: []*omni.ClusterMachineStatus{
				newClusterMachineStatus("a", specs.ClusterMachineStatusSpec_RUNNING, true, true),
				newClusterMachineStatus("b", specs.ClusterMachineStatusSpec_RUNNING, true, true),
			},
			clusterMachineConfigStatuses: []*omni.ClusterMachineConfigStatus{
				omni.NewClusterMachineConfigStatus("a"),
				omni.NewClusterMachineConfigStatus("b"),
			},
			pendingMachineUpdates: []*omni.MachinePendingUpdates{
				newMachinePendingUpdatesWithConfigDiff("a", "-"),
				newMachinePendingUpdatesWithConfigDiff("b", "-"),
			},
			expectedStatus: &specs.MachineSetStatusSpec{
				Phase: specs.MachineSetPhase_Reconfiguring,
				Ready: false,
				Machines: &specs.Machines{
					Total:     2,
					Healthy:   2,
					Connected: 2,
					Requested: 2,
				},
				ConfigHash: "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
			},
		},
		{
			name: "config generation error 2 machines",
			machineSetNodes: []*omni.MachineSetNode{
				omni.NewMachineSetNode("a", ms),
				omni.NewMachineSetNode("b", ms),
			},
			machineStatuses: []*system.ResourceLabels[*omni.MachineStatus]{
				system.NewResourceLabels[*omni.MachineStatus]("a"),
				system.NewResourceLabels[*omni.MachineStatus]("b"),
			},
			clusterMachines: []*omni.ClusterMachine{
				omni.NewClusterMachine("a"),
				omni.NewClusterMachine("b"),
			},
			clusterMachineStatuses: []*omni.ClusterMachineStatus{
				newClusterMachineStatus("a", specs.ClusterMachineStatusSpec_RUNNING, true, true),
				newClusterMachineStatus("b", specs.ClusterMachineStatusSpec_RUNNING, true, true),
			},
			clusterMachineConfigStatuses: []*omni.ClusterMachineConfigStatus{
				withSpecSetter(omni.NewClusterMachineConfigStatus("a"), func(r *omni.ClusterMachineConfigStatus) {
					r.TypedSpec().Value.LastConfigError = "failed to apply config patch"
				}),
				omni.NewClusterMachineConfigStatus("b"),
			},
			expectedStatus: &specs.MachineSetStatusSpec{
				Phase: specs.MachineSetPhase_Reconfiguring,
				Ready: false,
				Machines: &specs.Machines{
					Total:     2,
					Healthy:   2,
					Connected: 2,
					Requested: 2,
				},
				ConfigHash: "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
			},
		},
		{
			name: "scaling down",
			machineSetNodes: []*omni.MachineSetNode{
				omni.NewMachineSetNode("a", ms),
			},
			machineStatuses: []*system.ResourceLabels[*omni.MachineStatus]{
				system.NewResourceLabels[*omni.MachineStatus]("a"),
			},
			clusterMachines: []*omni.ClusterMachine{
				withUpdateInputVersions(omni.NewClusterMachine("a"), patches...),
				withUpdateInputVersions(omni.NewClusterMachine("b"), patches...),
			},
			clusterMachineStatuses: []*omni.ClusterMachineStatus{
				newClusterMachineStatus("a", specs.ClusterMachineStatusSpec_RUNNING, true, true),
				newClusterMachineStatus("b", specs.ClusterMachineStatusSpec_RUNNING, true, true),
			},
			expectedStatus: &specs.MachineSetStatusSpec{
				Phase: specs.MachineSetPhase_ScalingDown,
				Ready: false,
				Machines: &specs.Machines{
					Total:     2,
					Healthy:   2,
					Connected: 2,
					Requested: 1,
				},
				ConfigHash: "fb8e20fc2e4c3f248c60c39bd652f3c1347298bb977b8b4d5903b85055620603",
			},
		},
		{
			name: "scaling up",
			machineSetNodes: []*omni.MachineSetNode{
				omni.NewMachineSetNode("a", ms),
				omni.NewMachineSetNode("b", ms),
			},
			machineStatuses: []*system.ResourceLabels[*omni.MachineStatus]{
				system.NewResourceLabels[*omni.MachineStatus]("a"),
				system.NewResourceLabels[*omni.MachineStatus]("b"),
			},
			clusterMachines: []*omni.ClusterMachine{
				withUpdateInputVersions(omni.NewClusterMachine("a"), patches...),
			},
			clusterMachineStatuses: []*omni.ClusterMachineStatus{
				newClusterMachineStatus("a", specs.ClusterMachineStatusSpec_RUNNING, true, true),
			},
			expectedStatus: &specs.MachineSetStatusSpec{
				Phase: specs.MachineSetPhase_ScalingUp,
				Ready: false,
				Machines: &specs.Machines{
					Total:     1,
					Healthy:   1,
					Connected: 1,
					Requested: 2,
				},
				ConfigHash: "ca978112ca1bbdcafac231b39a23dc4da786eff8147c4e72b9807785afee48bb",
			},
		},
		{
			name: "running 2 machines, not ready",
			machineSetNodes: []*omni.MachineSetNode{
				omni.NewMachineSetNode("a", ms),
				omni.NewMachineSetNode("b", ms),
			},
			machineStatuses: []*system.ResourceLabels[*omni.MachineStatus]{
				system.NewResourceLabels[*omni.MachineStatus]("a"),
				system.NewResourceLabels[*omni.MachineStatus]("b"),
			},
			clusterMachines: []*omni.ClusterMachine{
				withUpdateInputVersions(omni.NewClusterMachine("a"), patches...),
				withUpdateInputVersions(omni.NewClusterMachine("b"), patches...),
			},
			clusterMachineStatuses: []*omni.ClusterMachineStatus{
				newClusterMachineStatus("a", specs.ClusterMachineStatusSpec_RUNNING, false, true),
				newClusterMachineStatus("b", specs.ClusterMachineStatusSpec_RUNNING, true, true),
			},
			expectedStatus: &specs.MachineSetStatusSpec{
				Phase: specs.MachineSetPhase_Running,
				Ready: false,
				Machines: &specs.Machines{
					Total:     2,
					Healthy:   1,
					Connected: 2,
					Requested: 2,
				},
				ConfigHash: "fb8e20fc2e4c3f248c60c39bd652f3c1347298bb977b8b4d5903b85055620603",
			},
		},
		{
			name: "running 2 machines, not connected",
			machineSetNodes: []*omni.MachineSetNode{
				omni.NewMachineSetNode("a", ms),
				omni.NewMachineSetNode("b", ms),
			},
			machineStatuses: []*system.ResourceLabels[*omni.MachineStatus]{
				system.NewResourceLabels[*omni.MachineStatus]("a"),
				system.NewResourceLabels[*omni.MachineStatus]("b"),
			},
			clusterMachines: []*omni.ClusterMachine{
				withUpdateInputVersions(omni.NewClusterMachine("a"), patches...),
				withUpdateInputVersions(omni.NewClusterMachine("b"), patches...),
			},
			clusterMachineStatuses: []*omni.ClusterMachineStatus{
				newClusterMachineStatus("a", specs.ClusterMachineStatusSpec_RUNNING, true, true),
				newClusterMachineStatus("b", specs.ClusterMachineStatusSpec_RUNNING, true, false),
			},
			expectedStatus: &specs.MachineSetStatusSpec{
				Phase: specs.MachineSetPhase_Running,
				Ready: false,
				Machines: &specs.Machines{
					Total:     2,
					Healthy:   2,
					Connected: 1,
					Requested: 2,
				},
				ConfigHash: "fb8e20fc2e4c3f248c60c39bd652f3c1347298bb977b8b4d5903b85055620603",
			},
		},
		{
			name: "scaling down and scaling up",
			machineSetNodes: []*omni.MachineSetNode{
				omni.NewMachineSetNode("b", ms),
			},
			machineStatuses: []*system.ResourceLabels[*omni.MachineStatus]{
				system.NewResourceLabels[*omni.MachineStatus]("b"),
			},
			clusterMachines: []*omni.ClusterMachine{
				withUpdateInputVersions(omni.NewClusterMachine("a"), patches...),
			},
			clusterMachineStatuses: []*omni.ClusterMachineStatus{
				newClusterMachineStatus("a", specs.ClusterMachineStatusSpec_RUNNING, true, true),
			},
			expectedStatus: &specs.MachineSetStatusSpec{
				Phase: specs.MachineSetPhase_ScalingUp,
				Ready: false,
				Machines: &specs.Machines{
					Total:     1,
					Healthy:   1,
					Connected: 1,
					Requested: 1,
				},
				ConfigHash: "ca978112ca1bbdcafac231b39a23dc4da786eff8147c4e72b9807785afee48bb",
			},
		},
		{
			name: "scaling up machine class",
			machineSetNodes: []*omni.MachineSetNode{
				omni.NewMachineSetNode("a", ms),
			},
			machineStatuses: []*system.ResourceLabels[*omni.MachineStatus]{
				system.NewResourceLabels[*omni.MachineStatus]("a"),
			},
			machineSet: newMachineSet(4),
			clusterMachines: []*omni.ClusterMachine{
				withUpdateInputVersions(omni.NewClusterMachine("a"), patches...),
			},
			clusterMachineStatuses: []*omni.ClusterMachineStatus{
				newClusterMachineStatus("a", specs.ClusterMachineStatusSpec_RUNNING, true, true),
			},
			expectedStatus: &specs.MachineSetStatusSpec{
				Phase: specs.MachineSetPhase_ScalingUp,
				Ready: false,
				Machines: &specs.Machines{
					Total:     1,
					Healthy:   1,
					Connected: 1,
					Requested: 4,
				},
				MachineAllocation: &specs.MachineSetSpec_MachineAllocation{
					MachineCount: 4,
				},
				ConfigHash: "ca978112ca1bbdcafac231b39a23dc4da786eff8147c4e72b9807785afee48bb",
			},
		},
		{
			name: "scaling down machine class",
			machineSetNodes: []*omni.MachineSetNode{
				omni.NewMachineSetNode("a", ms),
			},
			machineStatuses: []*system.ResourceLabels[*omni.MachineStatus]{
				system.NewResourceLabels[*omni.MachineStatus]("a"),
			},
			machineSet: newMachineSet(0),
			clusterMachines: []*omni.ClusterMachine{
				withUpdateInputVersions(omni.NewClusterMachine("a"), patches...),
			},
			clusterMachineStatuses: []*omni.ClusterMachineStatus{
				newClusterMachineStatus("a", specs.ClusterMachineStatusSpec_RUNNING, true, true),
			},
			expectedStatus: &specs.MachineSetStatusSpec{
				Phase: specs.MachineSetPhase_ScalingDown,
				Ready: false,
				Machines: &specs.Machines{
					Total:     1,
					Healthy:   1,
					Connected: 1,
					Requested: 0,
				},
				MachineAllocation: &specs.MachineSetSpec_MachineAllocation{
					MachineCount: 0,
				},
				ConfigHash: "ca978112ca1bbdcafac231b39a23dc4da786eff8147c4e72b9807785afee48bb",
			},
		},
		{
			name: "unready 2 machines",
			machineSetNodes: []*omni.MachineSetNode{
				omni.NewMachineSetNode("a", ms),
				omni.NewMachineSetNode("b", ms),
			},
			machineStatuses: []*system.ResourceLabels[*omni.MachineStatus]{
				system.NewResourceLabels[*omni.MachineStatus]("a"),
				system.NewResourceLabels[*omni.MachineStatus]("b"),
			},
			clusterMachines: []*omni.ClusterMachine{
				withUpdateInputVersions(omni.NewClusterMachine("a"), patches...),
				withUpdateInputVersions(omni.NewClusterMachine("b"), patches...),
			},
			clusterMachineStatuses: []*omni.ClusterMachineStatus{
				newClusterMachineStatus("a", specs.ClusterMachineStatusSpec_BOOTING, true, true),
				newClusterMachineStatus("b", specs.ClusterMachineStatusSpec_RUNNING, true, true),
			},
			expectedStatus: &specs.MachineSetStatusSpec{
				Phase: specs.MachineSetPhase_Running,
				Ready: false,
				Machines: &specs.Machines{
					Total:     2,
					Healthy:   1,
					Connected: 2,
					Requested: 2,
				},
				ConfigHash: "fb8e20fc2e4c3f248c60c39bd652f3c1347298bb977b8b4d5903b85055620603",
			},
		},
		{
			name: "locked update 2 machines",
			machineSetNodes: []*omni.MachineSetNode{
				withLabels(omni.NewMachineSetNode("a", ms), pair.MakePair(omni.MachineLocked, "")),
				withLabels(omni.NewMachineSetNode("b", ms), pair.MakePair(omni.MachineLocked, "")),
			},
			machineStatuses: []*system.ResourceLabels[*omni.MachineStatus]{
				system.NewResourceLabels[*omni.MachineStatus]("a"),
				system.NewResourceLabels[*omni.MachineStatus]("b"),
			},
			clusterMachines: []*omni.ClusterMachine{
				omni.NewClusterMachine("a"),
				omni.NewClusterMachine("b"),
			},
			clusterMachineStatuses: []*omni.ClusterMachineStatus{
				newClusterMachineStatus("a", specs.ClusterMachineStatusSpec_RUNNING, true, true),
				newClusterMachineStatus("b", specs.ClusterMachineStatusSpec_RUNNING, true, true),
			},
			clusterMachineConfigStatuses: []*omni.ClusterMachineConfigStatus{
				omni.NewClusterMachineConfigStatus("a"),
				omni.NewClusterMachineConfigStatus("b"),
			},
			pendingMachineUpdates: []*omni.MachinePendingUpdates{
				newMachinePendingUpdatesWithConfigDiff("a", "something"),
				newMachinePendingUpdatesWithConfigDiff("b", "something"),
			},
			expectedStatus: &specs.MachineSetStatusSpec{
				Phase: specs.MachineSetPhase_Reconfiguring,
				Ready: false,
				Machines: &specs.Machines{
					Total:     2,
					Healthy:   2,
					Connected: 2,
					Requested: 2,
				},
				ConfigHash: "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			machineSet := tt.machineSet
			if machineSet == nil {
				machineSet = omni.NewMachineSet("test")
			}

			machineSet.Metadata().Labels().Set(omni.LabelCluster, "test")

			require := require.New(t)

			clusterMachineConfigStatuses := make([]*omni.ClusterMachineConfigStatus, 0, len(tt.clusterMachines))

			for _, cm := range tt.clusterMachines {
				version := resource.VersionUndefined.Next()

				cm.Metadata().SetVersion(version)

				clusterMachineConfigStatuses = append(clusterMachineConfigStatuses, withSpecSetter(
					withClusterMachineConfigVersionSetter(omni.NewClusterMachineConfigStatus(cm.Metadata().ID()), version),
					func(r *omni.ClusterMachineConfigStatus) {
						r.TypedSpec().Value.ClusterMachineConfigSha256 = cm.Metadata().ID()
					},
				))
			}

			if tt.clusterMachineConfigStatuses != nil {
				clusterMachineConfigStatuses = tt.clusterMachineConfigStatuses
			}

			rc, err := machineset.NewReconciliationContext(
				omni.NewCluster("test"),
				machineSet,
				newHealthyLB("test"),
				tt.machineSetNodes,
				tt.machineStatuses,
				tt.clusterMachines,
				clusterMachineConfigStatuses,
				tt.pendingMachineUpdates,
				tt.clusterMachineStatuses,
			)

			require.NoError(err)

			machineSetStatus := omni.NewMachineSetStatus("doesn't matter")
			machineSetConfigStatus := omni.NewMachineSetConfigStatus("doesn't matter")

			machineset.ReconcileStatus(rc, machineSetStatus, machineSetConfigStatus)

			// the cluster runs Kubernetes
			tt.expectedStatus.KubernetesEnabled = true

			require.True(tt.expectedStatus.EqualVT(machineSetStatus.TypedSpec().Value), "machine set status doesn't match %s", cmp.Diff(
				tt.expectedStatus,
				machineSetStatus.TypedSpec().Value,
				IgnoreUnexported(tt.expectedStatus, &specs.Machines{}, &specs.MachineSetSpec_MachineAllocation{}),
			))

			expectedConfigStatus := &specs.MachineSetConfigStatusSpec{
				ConfigUpdatesAllowed: true,
				ShouldResetGraceful:  true,
			}

			require.True(expectedConfigStatus.EqualVT(machineSetConfigStatus.TypedSpec().Value), "machine set config status doesn't match %s", cmp.Diff(
				expectedConfigStatus,
				machineSetConfigStatus.TypedSpec().Value,
				IgnoreUnexported(expectedConfigStatus, &specs.Machines{}, &specs.MachineSetSpec_MachineAllocation{}),
			))
		})
	}
}

func TestStatusHandlerEnterpriseLabel(t *testing.T) {
	ms := omni.NewMachineSet("")

	for _, tt := range []struct {
		name        string
		ids         []string
		enterprise  []string
		staleLabel  bool
		expectLabel bool
	}{
		{
			name:        "no enterprise machines",
			ids:         []string{"a", "b"},
			expectLabel: false,
		},
		{
			name:        "some enterprise machines",
			ids:         []string{"a", "b"},
			enterprise:  []string{"b"},
			expectLabel: false,
		},
		{
			name:        "all enterprise machines",
			ids:         []string{"a", "b"},
			enterprise:  []string{"a", "b"},
			expectLabel: true,
		},
		{
			name:        "no machines",
			expectLabel: false,
		},
		{
			name:        "stale label is removed",
			ids:         []string{"a", "b"},
			enterprise:  []string{"a"},
			staleLabel:  true,
			expectLabel: false,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			require := require.New(t)

			machineSet := omni.NewMachineSet("test")
			machineSet.Metadata().Labels().Set(omni.LabelCluster, "test")

			ids := tt.ids

			machineSetNodes := xslices.Map(ids, func(id string) *omni.MachineSetNode {
				return omni.NewMachineSetNode(id, ms)
			})

			machineStatuses := xslices.Map(ids, system.NewResourceLabels[*omni.MachineStatus])

			clusterMachines := xslices.Map(ids, omni.NewClusterMachine)

			clusterMachineStatuses := xslices.Map(ids, func(id string) *omni.ClusterMachineStatus {
				cms := newClusterMachineStatus(id, specs.ClusterMachineStatusSpec_RUNNING, true, true)

				if slices.Contains(tt.enterprise, id) {
					cms.Metadata().Labels().Set(omni.LabelEnterprise, "")
				}

				return cms
			})

			clusterMachineConfigStatuses := xslices.Map(clusterMachines, func(cm *omni.ClusterMachine) *omni.ClusterMachineConfigStatus {
				version := resource.VersionUndefined.Next()

				cm.Metadata().SetVersion(version)

				return withSpecSetter(
					withClusterMachineConfigVersionSetter(omni.NewClusterMachineConfigStatus(cm.Metadata().ID()), version),
					func(r *omni.ClusterMachineConfigStatus) {
						r.TypedSpec().Value.ClusterMachineConfigSha256 = cm.Metadata().ID()
					},
				)
			})

			rc, err := machineset.NewReconciliationContext(
				omni.NewCluster("test"),
				machineSet,
				newHealthyLB("test"),
				machineSetNodes,
				machineStatuses,
				clusterMachines,
				clusterMachineConfigStatuses,
				nil,
				clusterMachineStatuses,
			)
			require.NoError(err)

			machineSetStatus := omni.NewMachineSetStatus("test")

			if tt.staleLabel {
				machineSetStatus.Metadata().Labels().Set(omni.LabelEnterprise, "")
			}

			machineset.ReconcileStatus(rc, machineSetStatus, omni.NewMachineSetConfigStatus("test"))

			_, ok := machineSetStatus.Metadata().Labels().Get(omni.LabelEnterprise)
			require.Equal(tt.expectLabel, ok)
		})
	}
}

func IgnoreUnexported(vals ...any) cmp.Option {
	return cmpopts.IgnoreUnexported(xslices.Map(vals, func(v any) any {
		val := reflect.ValueOf(v)
		if val.Kind() == reflect.Pointer {
			val = val.Elem()
		}

		return val.Interface()
	})...)
}

func TestStatusHandlerKubernetesFeature(t *testing.T) {
	for _, tt := range []struct {
		name         string
		role         string
		cluster      specs.FeatureState
		machineSet   specs.FeatureState
		expected     bool
		expectedEtcd bool
	}{
		{name: "default", role: omni.LabelWorkerRole, expected: true},
		{name: "machine set disabled", role: omni.LabelWorkerRole, machineSet: specs.FeatureState_FEATURE_STATE_DISABLED},
		{name: "cluster disabled", role: omni.LabelWorkerRole, cluster: specs.FeatureState_FEATURE_STATE_DISABLED},
		{name: "control planes", role: omni.LabelControlPlaneRole, expected: true, expectedEtcd: true},
		{name: "control planes in a cluster without Kubernetes", role: omni.LabelControlPlaneRole, cluster: specs.FeatureState_FEATURE_STATE_DISABLED},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cluster := omni.NewCluster("test")
			cluster.TypedSpec().Value.Features = &specs.ClusterSpec_Features{Kubernetes: tt.cluster}

			machineSet := omni.NewMachineSet("test-machines")
			machineSet.Metadata().Labels().Set(omni.LabelCluster, "test")
			machineSet.Metadata().Labels().Set(tt.role, "")
			machineSet.TypedSpec().Value.Kubernetes = tt.machineSet

			rc, err := machineset.NewReconciliationContext(cluster, machineSet, newHealthyLB("test"), nil, nil, nil, nil, nil, nil)
			require.NoError(t, err)

			machineSetStatus := omni.NewMachineSetStatus("test-machines")

			machineset.ReconcileStatus(rc, machineSetStatus, omni.NewMachineSetConfigStatus("test-machines"))

			require.Equal(t, tt.expected, machineSetStatus.TypedSpec().Value.KubernetesEnabled)
			require.Equal(t, tt.expectedEtcd, machineSetStatus.TypedSpec().Value.EtcdEnabled)
		})
	}
}
