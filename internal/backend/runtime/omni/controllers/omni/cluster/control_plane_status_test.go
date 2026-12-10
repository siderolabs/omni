// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package cluster_test

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cosi-project/runtime/pkg/resource"
	"github.com/cosi-project/runtime/pkg/resource/rtestutils"
	"github.com/siderolabs/talos/pkg/machinery/api/machine"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/emptypb"

	"github.com/siderolabs/omni/client/api/omni/specs"
	"github.com/siderolabs/omni/client/pkg/omni/resources/omni"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/omni/cluster"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/testutils"
)

// etcdMachineService answers the etcd calls of check.Etcd with a healthy single member etcd, and counts them.
type etcdMachineService struct {
	machine.UnimplementedMachineServiceServer

	statusCalls atomic.Int64
}

func (s *etcdMachineService) EtcdStatus(context.Context, *emptypb.Empty) (*machine.EtcdStatusResponse, error) {
	s.statusCalls.Add(1)

	return &machine.EtcdStatusResponse{
		Messages: []*machine.EtcdStatus{{MemberStatus: &machine.EtcdMemberStatus{MemberId: 1}}},
	}, nil
}

func (s *etcdMachineService) EtcdMemberList(context.Context, *machine.EtcdMemberListRequest) (*machine.EtcdMemberListResponse, error) {
	return &machine.EtcdMemberListResponse{
		Messages: []*machine.EtcdMembers{{Members: []*machine.EtcdMember{{Id: 1, Hostname: "cp-1"}}}},
	}, nil
}

// shortTempDir returns a temporary directory with a short path: t.TempDir() can exceed the Unix socket path limit on macOS (104 bytes).
func shortTempDir(t *testing.T) string {
	t.Helper()

	dir, err := os.MkdirTemp("", "cps-*") //nolint:usetesting // the path of t.TempDir() is too long for a socket on macOS
	require.NoError(t, err)

	t.Cleanup(func() { require.NoError(t, os.RemoveAll(dir)) })

	return dir
}

func startEtcdMachineService(t *testing.T) (*etcdMachineService, string) {
	t.Helper()

	address := filepath.Join(shortTempDir(t), "socket")

	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", address)
	require.NoError(t, err)

	svc := &etcdMachineService{}
	server := grpc.NewServer()

	machine.RegisterMachineServiceServer(server, svc)

	served := make(chan error, 1)

	go func() { served <- server.Serve(listener) }()

	t.Cleanup(func() {
		server.Stop()

		if err := <-served; err != nil && !errors.Is(err, grpc.ErrServerStopped) {
			t.Errorf("machine service failed: %v", err)
		}
	})

	return svc, "unix://" + address
}

// TestControlPlaneStatusKubernetesGate checks that the etcd check is only run for the clusters which run Kubernetes:
// a cluster without Kubernetes runs no etcd, so its control plane status has the connection condition only.
func TestControlPlaneStatusKubernetesGate(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name              string
		features          *specs.ClusterSpec_Features
		expectedCondition []specs.ConditionType
		expectEtcdCalls   bool
		withoutEtcd       bool
	}{
		{
			name:              "kubernetes",
			expectedCondition: []specs.ConditionType{specs.ConditionType_WireguardConnection, specs.ConditionType_Etcd},
			expectEtcdCalls:   true,
		},
		{
			// a control plane without etcd is unreachable: the etcd check would fail if it checked it
			name:              "control plane without etcd",
			expectedCondition: []specs.ConditionType{specs.ConditionType_WireguardConnection, specs.ConditionType_Etcd},
			expectEtcdCalls:   true,
			withoutEtcd:       true,
		},
		{
			name:              "no kubernetes",
			features:          &specs.ClusterSpec_Features{Kubernetes: specs.FeatureState_FEATURE_STATE_DISABLED},
			expectedCondition: []specs.ConditionType{specs.ConditionType_WireguardConnection},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()

			svc, address := startEtcdMachineService(t)

			testutils.WithRuntime(ctx, t, testutils.TestOptions{}, func(_ context.Context, tc testutils.TestContext) {
				require.NoError(t, tc.Runtime.RegisterQController(cluster.NewControlPlaneStatusController()))
			}, func(ctx context.Context, tc testutils.TestContext) {
				const clusterName = "cluster"

				c := omni.NewCluster(clusterName)
				c.TypedSpec().Value.Features = tt.features

				cpMachineSet := omni.NewMachineSet(omni.ControlPlanesResourceID(clusterName))
				cpMachineSet.Metadata().Labels().Set(omni.LabelCluster, clusterName)
				cpMachineSet.Metadata().Labels().Set(omni.LabelControlPlaneRole, "")

				// a connected control plane machine reachable through the fake machine service:
				// both the connection and the etcd checks pass, so the controller writes the status
				cms := omni.NewClusterMachineStatus("cp-1")
				cms.Metadata().Labels().Set(omni.LabelCluster, clusterName)
				cms.Metadata().Labels().Set(omni.LabelControlPlaneRole, "")
				cms.Metadata().Labels().Set(omni.LabelMachineSet, cpMachineSet.Metadata().ID())
				cms.Metadata().Labels().Set(omni.MachineStatusLabelConnected, "")
				cms.TypedSpec().Value.ManagementAddress = address

				resources := []resource.Resource{c, omni.NewTalosConfig(clusterName), cms, cpMachineSet}

				if tt.withoutEtcd {
					noEtcd := omni.NewClusterMachineStatus("cp-2")
					noEtcd.Metadata().Labels().Set(omni.LabelCluster, clusterName)
					noEtcd.Metadata().Labels().Set(omni.LabelControlPlaneRole, "")
					noEtcd.Metadata().Labels().Set(omni.LabelMachineSet, cpMachineSet.Metadata().ID())
					noEtcd.Metadata().Labels().Set(omni.LabelNoKubernetes, "")
					noEtcd.TypedSpec().Value.ManagementAddress = "unix://" + filepath.Join(shortTempDir(t), "missing")

					resources = append(resources, noEtcd)
				}

				for _, res := range resources {
					require.NoError(t, tc.State.Create(ctx, res))
				}

				rtestutils.AssertResources(ctx, t, tc.State, []string{cpMachineSet.Metadata().ID()}, func(r *omni.ControlPlaneStatus, assertion *assert.Assertions) {
					conditions := r.TypedSpec().Value.Conditions

					types := make([]specs.ConditionType, 0, len(conditions))

					for _, condition := range conditions {
						assertion.Equal(specs.ControlPlaneStatusSpec_Condition_Ready, condition.Status, condition.Type.String())

						types = append(types, condition.Type)
					}

					assertion.ElementsMatch(tt.expectedCondition, types)
				})

				if tt.expectEtcdCalls {
					assert.Positive(t, svc.statusCalls.Load())
				} else {
					assert.Zero(t, svc.statusCalls.Load(), "the etcd check must not run for a cluster without Kubernetes")
				}
			})
		})
	}
}
