// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package testutils

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net"
	"os"
	"path/filepath"
	stdruntime "runtime"
	"slices"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/cosi-project/runtime/api/v1alpha1"
	"github.com/cosi-project/runtime/pkg/resource"
	"github.com/cosi-project/runtime/pkg/safe"
	"github.com/cosi-project/runtime/pkg/state"
	"github.com/cosi-project/runtime/pkg/state/protobuf/server"
	"github.com/siderolabs/talos/pkg/machinery/api/common"
	"github.com/siderolabs/talos/pkg/machinery/api/machine"
	"github.com/siderolabs/talos/pkg/machinery/api/storage"
	"github.com/siderolabs/talos/pkg/machinery/config"
	"github.com/siderolabs/talos/pkg/machinery/config/configloader"
	configres "github.com/siderolabs/talos/pkg/machinery/resources/config"
	"github.com/siderolabs/talos/pkg/machinery/resources/etcd"
	talosruntime "github.com/siderolabs/talos/pkg/machinery/resources/runtime"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/emptypb"

	"github.com/siderolabs/omni/client/pkg/omni/resources/omni"
	"github.com/siderolabs/omni/client/pkg/panichandler"
	"github.com/siderolabs/omni/internal/pkg/constants"
)

func NewMachineServices(t *testing.T, st state.State) *MachineServices {
	return &MachineServices{
		items: map[string]*MachineServiceMock{},
		st:    st,
		t:     t,
	}
}

// MachineServices keeps the individual machine services.
type MachineServices struct {
	st    state.State
	items map[string]*MachineServiceMock
	t     *testing.T
	mu    sync.RWMutex
}

// Get returns the machine service mock.
func (ms *MachineServices) Get(id string) *MachineServiceMock {
	ms.mu.RLock()
	defer ms.mu.RUnlock()

	return ms.items[id]
}

// Create the machine service with id.
func (ms *MachineServices) Create(ctx context.Context, id string) *MachineServiceMock {
	ms.mu.Lock()
	defer ms.mu.Unlock()

	ms.items[id] = NewMachineServiceMock(ctx, ms.t, id, ms.st)

	return ms.items[id]
}

// ForEach iterates through the services and calls the function for each.
// It snapshots the current services under the read lock and releases it before
// invoking the callback, to avoid deadlocks if the callback re-enters MachineServices.
func (ms *MachineServices) ForEach(cb func(m *MachineServiceMock)) {
	ms.mu.RLock()

	services := make([]*MachineServiceMock, 0, len(ms.items))
	for _, m := range ms.items {
		services = append(services, m)
	}

	ms.mu.RUnlock()

	for _, m := range services {
		cb(m)
	}
}

// NewMachineServiceMock creates a new machine service mock.
func NewMachineServiceMock(ctx context.Context, t *testing.T, id string, omniState state.State) *MachineServiceMock {
	var socketPath string

	if stdruntime.GOOS == "darwin" {
		// check if OS is macOS, because of 108 byte limit on unix socket path
		// apply custom folder creation logic
		temp, err := os.MkdirTemp("", "test-*****")
		require.NoError(t, err)

		t.Cleanup(func() {
			require.NoError(t, os.RemoveAll(temp))
		})

		socketPath = filepath.Join(temp, "socket")
	} else {
		socketPath = filepath.Join(t.TempDir(), "socket")
	}

	address := socketPath + id

	listener, err := (&net.ListenConfig{}).Listen(ctx, "unix", address)
	require.NoError(t, err)

	machineServer := grpc.NewServer()

	st, err := newTalosState(ctx)
	require.NoError(t, err)

	bootID := talosruntime.NewBootID()
	bootID.TypedSpec().BootID = "boot-" + id

	require.NoError(t, st.Create(ctx, bootID))

	machineStatus := talosruntime.NewMachineStatus()
	machineStatus.TypedSpec().Stage = talosruntime.MachineStageRunning

	require.NoError(t, st.Create(ctx, machineStatus))

	machineService := &MachineServiceMock{
		address:                address,
		State:                  st,
		id:                     id,
		SocketConnectionString: "unix://" + address,
		omniState:              omniState,
	}
	lifecycleService := &lifecycleServiceMock{ms: machineService}
	imageService := &imageServiceMock{ms: machineService}

	resourceState := server.NewState(machineService.State)

	machine.RegisterMachineServiceServer(machineServer, machineService)
	machine.RegisterLifecycleServiceServer(machineServer, lifecycleService)
	machine.RegisterImageServiceServer(machineServer, imageService)
	storage.RegisterStorageServiceServer(machineServer, machineService)
	v1alpha1.RegisterStateServer(machineServer, resourceState)

	eg := panichandler.NewErrGroup()

	eg.Go(func() error {
		for {
			err := machineServer.Serve(listener)
			if err == nil || errors.Is(err, grpc.ErrServerStopped) {
				return nil
			}
		}
	})

	t.Cleanup(func() {
		machineServer.Stop()

		require.NoError(t, eg.Wait())
	})

	return machineService
}

//nolint:govet
type MachineServiceMock struct {
	lock sync.Mutex

	machine.UnimplementedMachineServiceServer
	storage.UnimplementedStorageServiceServer

	id string

	etcdMembers             *machine.EtcdMemberListResponse
	applyRequests           []*machine.ApplyConfigurationRequest
	bootstrapRequests       []*machine.BootstrapRequest
	upgradeRequests         []*machine.UpgradeRequest
	resetRequests           []*machine.ResetRequest
	etcdRecoverRequestCount atomic.Uint64
	files                   map[string][]string
	serviceList             *machine.ServiceListResponse
	etcdLeaveClusterHandler func(context.Context, *machine.EtcdLeaveClusterRequest) (*machine.EtcdLeaveClusterResponse, error)
	bootstrapHandler        func(context.Context, *machine.BootstrapRequest) (*machine.BootstrapResponse, error)
	versionHandler          func(ctx context.Context, _ *emptypb.Empty) (*machine.VersionResponse, error)
	etcdStatusHandler       func(ctx context.Context, _ *emptypb.Empty) (*machine.EtcdStatusResponse, error)
	readHandler             func(*machine.ReadRequest, grpc.ServerStreamingServer[common.Data]) error
	disksHandler            func(context.Context, *emptypb.Empty) (*storage.DisksResponse, error)

	lifecycleInstallHandler func(*machine.LifecycleServiceInstallRequest, grpc.ServerStreamingServer[machine.LifecycleServiceInstallResponse]) error
	lifecycleUpgradeHandler func(*machine.LifecycleServiceUpgradeRequest, grpc.ServerStreamingServer[machine.LifecycleServiceUpgradeResponse]) error
	rebootHandler           func() error
	imagePullHandler        func(*machine.ImageServicePullRequest) error

	lifecycleInstallRequests []*machine.LifecycleServiceInstallRequest
	lifecycleUpgradeRequests []*machine.LifecycleServiceUpgradeRequest
	rebootCount              int

	metaDeleteKeyToCount       map[uint32]int
	metaKeys                   map[uint32]string
	etcdForfeitLeadershipCount int

	address                string
	omniState              state.State
	State                  state.State
	SocketConnectionString string

	OnReset       func(context.Context, *machine.ResetRequest, state.State, string) (*machine.ResetResponse, error)
	OnUpdate      func(context.Context, *machine.UpgradeRequest, state.State, string) (*machine.UpgradeResponse, error)
	OnApplyConfig func(context.Context, *machine.ApplyConfigurationRequest, state.State, string) (*machine.ApplyConfigurationResponse, error)
}

func (ms *MachineServiceMock) SetEtcdLeaveHandler(callback func(context.Context, *machine.EtcdLeaveClusterRequest) (*machine.EtcdLeaveClusterResponse, error)) {
	ms.lock.Lock()
	defer ms.lock.Unlock()

	ms.etcdLeaveClusterHandler = callback
}

func (ms *MachineServiceMock) SetVersionHandler(callback func(ctx context.Context, _ *emptypb.Empty) (*machine.VersionResponse, error)) {
	ms.lock.Lock()
	defer ms.lock.Unlock()

	ms.versionHandler = callback
}

// SetEtcdStatusHandler overrides the etcd status of the machine, which is a healthy member with a leader by default.
func (ms *MachineServiceMock) SetEtcdStatusHandler(callback func(ctx context.Context, _ *emptypb.Empty) (*machine.EtcdStatusResponse, error)) {
	ms.lock.Lock()
	defer ms.lock.Unlock()

	ms.etcdStatusHandler = callback
}

func (ms *MachineServiceMock) EtcdStatus(ctx context.Context, req *emptypb.Empty) (*machine.EtcdStatusResponse, error) {
	ms.lock.Lock()
	handler := ms.etcdStatusHandler
	ms.lock.Unlock()

	if handler != nil {
		return handler(ctx, req)
	}

	return &machine.EtcdStatusResponse{
		Messages: []*machine.EtcdStatus{
			{
				MemberStatus: &machine.EtcdMemberStatus{
					MemberId: 1,
					Leader:   1,
				},
			},
		},
	}, nil
}

func (ms *MachineServiceMock) SetReadHandler(callback func(*machine.ReadRequest, grpc.ServerStreamingServer[common.Data]) error) {
	ms.lock.Lock()
	defer ms.lock.Unlock()

	ms.readHandler = callback
}

// SetBootID sets the boot ID the machine serves in its BootID resource. Setting a new one stands in for a reboot.
func (ms *MachineServiceMock) SetBootID(ctx context.Context, bootID string) error {
	_, err := safe.StateModifyWithResult(ctx, ms.State, talosruntime.NewBootID(), func(res *talosruntime.BootID) error {
		res.TypedSpec().BootID = bootID

		return nil
	})

	return err
}

func (ms *MachineServiceMock) SetDisksHandler(callback func(context.Context, *emptypb.Empty) (*storage.DisksResponse, error)) {
	ms.lock.Lock()
	defer ms.lock.Unlock()

	ms.disksHandler = callback
}

func (ms *MachineServiceMock) GetUpgradeRequests() []*machine.UpgradeRequest {
	ms.lock.Lock()
	defer ms.lock.Unlock()

	return slices.Clone(ms.upgradeRequests)
}

func (ms *MachineServiceMock) ClearUpgradeRequests() {
	ms.lock.Lock()
	defer ms.lock.Unlock()

	ms.upgradeRequests = nil
}

func (ms *MachineServiceMock) GetMetaDeleteKeyToCount() map[uint32]int {
	ms.lock.Lock()
	defer ms.lock.Unlock()

	return maps.Clone(ms.metaDeleteKeyToCount)
}

func (ms *MachineServiceMock) GetMetaKeys() map[uint32]string {
	ms.lock.Lock()
	defer ms.lock.Unlock()

	return maps.Clone(ms.metaKeys)
}

func (ms *MachineServiceMock) ID() string {
	ms.lock.Lock()
	defer ms.lock.Unlock()

	return ms.id
}

func (ms *MachineServiceMock) Address() string {
	ms.lock.Lock()
	defer ms.lock.Unlock()

	return ms.address
}

func (ms *MachineServiceMock) ApplyConfiguration(ctx context.Context, req *machine.ApplyConfigurationRequest) (*machine.ApplyConfigurationResponse, error) {
	ms.lock.Lock()
	defer ms.lock.Unlock()

	ms.applyRequests = append(ms.applyRequests, req)

	if !req.GetDryRun() {
		if err := ms.storeConfig(ctx, req); err != nil {
			return nil, err
		}
	}

	if ms.OnApplyConfig != nil {
		return ms.OnApplyConfig(ctx, req, ms.omniState, ms.id)
	}

	return &machine.ApplyConfigurationResponse{
		Messages: []*machine.ApplyConfiguration{
			{
				Mode: machine.ApplyConfigurationRequest_NO_REBOOT,
			},
		},
	}, nil
}

func (ms *MachineServiceMock) GetApplyRequests() []*machine.ApplyConfigurationRequest {
	ms.lock.Lock()
	defer ms.lock.Unlock()

	return slices.Clone(ms.applyRequests)
}

func (ms *MachineServiceMock) Bootstrap(ctx context.Context, req *machine.BootstrapRequest) (*machine.BootstrapResponse, error) {
	ms.lock.Lock()
	ms.bootstrapRequests = append(ms.bootstrapRequests, req)
	handler := ms.bootstrapHandler
	ms.lock.Unlock()

	if handler != nil {
		return handler(ctx, req)
	}

	return &machine.BootstrapResponse{}, nil
}

// SetBootstrapHandler overrides the response to the bootstrap requests.
func (ms *MachineServiceMock) SetBootstrapHandler(handler func(context.Context, *machine.BootstrapRequest) (*machine.BootstrapResponse, error)) {
	ms.lock.Lock()
	defer ms.lock.Unlock()

	ms.bootstrapHandler = handler
}

// SetEtcdRunning makes the etcd service report as running and healthy, or as still preparing.
func (ms *MachineServiceMock) SetEtcdRunning(running bool) {
	svc := &machine.ServiceInfo{
		Id:     "etcd",
		State:  "Preparing",
		Health: &machine.ServiceHealth{Unknown: true},
	}

	if running {
		svc.State = "Running"
		svc.Health = &machine.ServiceHealth{Healthy: true}
	}

	ms.SetServiceList(&machine.ServiceListResponse{
		Messages: []*machine.ServiceList{
			{
				Services: []*machine.ServiceInfo{svc},
			},
		},
	})
}

// GetEtcdRecoverRequestCount returns the number of etcd recover requests received.
func (ms *MachineServiceMock) GetEtcdRecoverRequestCount() uint64 {
	return ms.etcdRecoverRequestCount.Load()
}

func (ms *MachineServiceMock) GetBootstrapRequests() []*machine.BootstrapRequest {
	ms.lock.Lock()
	defer ms.lock.Unlock()

	return ms.bootstrapRequests
}

func (ms *MachineServiceMock) Reset(ctx context.Context, req *machine.ResetRequest) (*machine.ResetResponse, error) {
	ms.lock.Lock()
	defer ms.lock.Unlock()

	ms.resetRequests = append(ms.resetRequests, req)

	if ms.OnReset != nil {
		return ms.OnReset(ctx, req, ms.omniState, ms.id)
	}

	return &machine.ResetResponse{}, nil
}

func (ms *MachineServiceMock) GetResetRequests() []*machine.ResetRequest {
	ms.lock.Lock()
	defer ms.lock.Unlock()

	return ms.resetRequests
}

func (ms *MachineServiceMock) EtcdMemberList(context.Context, *machine.EtcdMemberListRequest) (*machine.EtcdMemberListResponse, error) {
	ms.lock.Lock()
	defer ms.lock.Unlock()

	if ms.etcdMembers == nil {
		return nil, status.Error(codes.Unavailable, "member list is not initialized yet")
	}

	return ms.etcdMembers, nil
}

func (ms *MachineServiceMock) EtcdForfeitLeadership(context.Context, *machine.EtcdForfeitLeadershipRequest) (*machine.EtcdForfeitLeadershipResponse, error) {
	ms.lock.Lock()
	defer ms.lock.Unlock()

	ms.etcdForfeitLeadershipCount++

	return &machine.EtcdForfeitLeadershipResponse{}, nil
}

func (ms *MachineServiceMock) GetEtcdForfeitLeadershipCount() int {
	ms.lock.Lock()
	defer ms.lock.Unlock()

	return ms.etcdForfeitLeadershipCount
}

func (ms *MachineServiceMock) Reboot(_ context.Context, _ *machine.RebootRequest) (*machine.RebootResponse, error) {
	ms.lock.Lock()
	ms.rebootCount++
	handler := ms.rebootHandler
	ms.lock.Unlock()

	if handler != nil {
		if err := handler(); err != nil {
			return nil, err
		}
	}

	return &machine.RebootResponse{}, nil
}

func (ms *MachineServiceMock) GetRebootCount() int {
	ms.lock.Lock()
	defer ms.lock.Unlock()

	return ms.rebootCount
}

func (ms *MachineServiceMock) SetRebootHandler(handler func() error) {
	ms.lock.Lock()
	defer ms.lock.Unlock()

	ms.rebootHandler = handler
}

type lifecycleServiceMock struct {
	machine.UnimplementedLifecycleServiceServer
	ms *MachineServiceMock
}

func (l *lifecycleServiceMock) Install(req *machine.LifecycleServiceInstallRequest, srv grpc.ServerStreamingServer[machine.LifecycleServiceInstallResponse]) error {
	l.ms.lock.Lock()
	l.ms.lifecycleInstallRequests = append(l.ms.lifecycleInstallRequests, req)
	handler := l.ms.lifecycleInstallHandler
	l.ms.lock.Unlock()

	if handler != nil {
		return handler(req, srv)
	}

	return nil
}

func (l *lifecycleServiceMock) Upgrade(req *machine.LifecycleServiceUpgradeRequest, srv grpc.ServerStreamingServer[machine.LifecycleServiceUpgradeResponse]) error {
	l.ms.lock.Lock()
	l.ms.lifecycleUpgradeRequests = append(l.ms.lifecycleUpgradeRequests, req)
	handler := l.ms.lifecycleUpgradeHandler
	l.ms.lock.Unlock()

	if handler != nil {
		return handler(req, srv)
	}

	return nil
}

type imageServiceMock struct {
	machine.UnimplementedImageServiceServer
	ms *MachineServiceMock
}

func (i *imageServiceMock) Pull(req *machine.ImageServicePullRequest, _ grpc.ServerStreamingServer[machine.ImageServicePullResponse]) error {
	i.ms.lock.Lock()
	handler := i.ms.imagePullHandler
	i.ms.lock.Unlock()

	if handler != nil {
		return handler(req)
	}

	return nil
}

// SetImagePullHandler sets the handler for ImageService.Pull.
func (ms *MachineServiceMock) SetImagePullHandler(handler func(*machine.ImageServicePullRequest) error) {
	ms.lock.Lock()
	defer ms.lock.Unlock()

	ms.imagePullHandler = handler
}

// SetLifecycleInstallHandler sets the handler for LifecycleService.Install. The handler gets the
// server stream so it can relay installer progress, including a non-zero exit code.
func (ms *MachineServiceMock) SetLifecycleInstallHandler(
	handler func(*machine.LifecycleServiceInstallRequest, grpc.ServerStreamingServer[machine.LifecycleServiceInstallResponse]) error,
) {
	ms.lock.Lock()
	defer ms.lock.Unlock()

	ms.lifecycleInstallHandler = handler
}

// SetLifecycleUpgradeHandler sets the handler for LifecycleService.Upgrade. The handler gets the
// server stream so it can relay installer progress, including a non-zero exit code.
func (ms *MachineServiceMock) SetLifecycleUpgradeHandler(
	handler func(*machine.LifecycleServiceUpgradeRequest, grpc.ServerStreamingServer[machine.LifecycleServiceUpgradeResponse]) error,
) {
	ms.lock.Lock()
	defer ms.lock.Unlock()

	ms.lifecycleUpgradeHandler = handler
}

func (ms *MachineServiceMock) GetLifecycleInstallRequests() []*machine.LifecycleServiceInstallRequest {
	ms.lock.Lock()
	defer ms.lock.Unlock()

	return slices.Clone(ms.lifecycleInstallRequests)
}

func (ms *MachineServiceMock) GetLifecycleUpgradeRequests() []*machine.LifecycleServiceUpgradeRequest {
	ms.lock.Lock()
	defer ms.lock.Unlock()

	return slices.Clone(ms.lifecycleUpgradeRequests)
}

func (ms *MachineServiceMock) EtcdLeaveCluster(ctx context.Context, req *machine.EtcdLeaveClusterRequest) (*machine.EtcdLeaveClusterResponse, error) {
	ms.lock.Lock()
	defer ms.lock.Unlock()

	if ms.etcdLeaveClusterHandler != nil {
		return ms.etcdLeaveClusterHandler(ctx, req)
	}

	return &machine.EtcdLeaveClusterResponse{}, nil
}

func (ms *MachineServiceMock) EtcdRemoveMember(_ context.Context, req *machine.EtcdRemoveMemberRequest) (*machine.EtcdRemoveMemberResponse, error) {
	ms.lock.Lock()
	defer ms.lock.Unlock()

	for _, msg := range ms.etcdMembers.Messages {
		for i, member := range msg.Members {
			if member.Hostname == req.Member {
				msg.Members = append(msg.Members[:i], msg.Members[i+1:]...)

				return &machine.EtcdRemoveMemberResponse{}, nil
			}
		}
	}

	return nil, fmt.Errorf("member with hostname %s not found", req.Member)
}

func (ms *MachineServiceMock) EtcdRemoveMemberByID(_ context.Context, req *machine.EtcdRemoveMemberByIDRequest) (*machine.EtcdRemoveMemberByIDResponse, error) {
	ms.lock.Lock()
	defer ms.lock.Unlock()

	for _, msg := range ms.etcdMembers.Messages {
		for i, member := range msg.Members {
			if member.Id == req.MemberId {
				msg.Members = append(msg.Members[:i], msg.Members[i+1:]...)

				return &machine.EtcdRemoveMemberByIDResponse{}, nil
			}
		}
	}

	return nil, fmt.Errorf("member with id %s not found", etcd.FormatMemberID(req.MemberId))
}

func (ms *MachineServiceMock) EtcdRecover(serv machine.MachineService_EtcdRecoverServer) error {
	ms.etcdRecoverRequestCount.Add(1)

	return serv.SendAndClose(&machine.EtcdRecoverResponse{})
}

func (ms *MachineServiceMock) List(req *machine.ListRequest, serv machine.MachineService_ListServer) error {
	ms.lock.Lock()
	defer ms.lock.Unlock()

	for _, f := range ms.files[req.GetRoot()] {
		if err := serv.Send(&machine.FileInfo{
			Name: f,
		}); err != nil {
			return err
		}
	}

	return nil
}

func (ms *MachineServiceMock) Upgrade(ctx context.Context, request *machine.UpgradeRequest) (*machine.UpgradeResponse, error) {
	ms.lock.Lock()
	defer ms.lock.Unlock()

	ms.upgradeRequests = append(ms.upgradeRequests, request)

	if ms.OnUpdate != nil {
		return ms.OnUpdate(ctx, request, ms.omniState, ms.id)
	}

	return &machine.UpgradeResponse{}, nil
}

func (ms *MachineServiceMock) Disks(ctx context.Context, req *emptypb.Empty) (*storage.DisksResponse, error) {
	ms.lock.Lock()
	disksHandler := ms.disksHandler
	ms.lock.Unlock()

	if disksHandler != nil {
		return disksHandler(ctx, req)
	}

	return &storage.DisksResponse{}, nil
}

func (ms *MachineServiceMock) Version(ctx context.Context, _ *emptypb.Empty) (*machine.VersionResponse, error) {
	talosVersion := constants.DefaultTalosVersion

	m, err := safe.ReaderGetByID[*omni.MachineStatus](ctx, ms.omniState, ms.id)
	if err != nil && !state.IsNotFoundError(err) {
		return nil, err
	}

	if m != nil {
		talosVersion = m.TypedSpec().Value.TalosVersion
	}

	ms.lock.Lock()
	versionHandler := ms.versionHandler
	ms.lock.Unlock()

	if versionHandler != nil {
		return versionHandler(ctx, nil)
	}

	return &machine.VersionResponse{
		Messages: []*machine.Version{
			{
				Version: &machine.VersionInfo{
					Tag: "v" + talosVersion,
				},
			},
		},
	}, nil
}

func (ms *MachineServiceMock) SetEtcdMembers(value *machine.EtcdMemberListResponse) {
	ms.lock.Lock()
	defer ms.lock.Unlock()

	// clone so that each mock owns its backing memory: callers often share a single response
	// across multiple mocks, and each mock guards it with its own lock, which would otherwise race.
	ms.etcdMembers = proto.Clone(value).(*machine.EtcdMemberListResponse) //nolint:errcheck,forcetypeassert
}

func (ms *MachineServiceMock) GetEtcdMemberCount() int {
	ms.lock.Lock()
	defer ms.lock.Unlock()

	if ms.etcdMembers == nil || len(ms.etcdMembers.Messages) == 0 {
		return 0
	}

	return len(ms.etcdMembers.Messages[0].Members)
}

func (ms *MachineServiceMock) SetServiceList(value *machine.ServiceListResponse) {
	ms.lock.Lock()
	defer ms.lock.Unlock()

	ms.serviceList = value
}

func (ms *MachineServiceMock) ServiceList(context.Context, *emptypb.Empty) (*machine.ServiceListResponse, error) {
	ms.lock.Lock()
	defer ms.lock.Unlock()

	if ms.serviceList == nil {
		return nil, status.Errorf(codes.Internal, "service list is not mocked")
	}

	return ms.serviceList, nil
}

func (ms *MachineServiceMock) MetaWrite(_ context.Context, req *machine.MetaWriteRequest) (*machine.MetaWriteResponse, error) {
	ms.lock.Lock()
	defer ms.lock.Unlock()

	if ms.metaKeys == nil {
		ms.metaKeys = map[uint32]string{}
	}

	ms.metaKeys[req.Key] = string(req.Value)

	return &machine.MetaWriteResponse{}, nil
}

func (ms *MachineServiceMock) MetaDelete(_ context.Context, req *machine.MetaDeleteRequest) (*machine.MetaDeleteResponse, error) {
	ms.lock.Lock()
	defer ms.lock.Unlock()

	if ms.metaDeleteKeyToCount == nil {
		ms.metaDeleteKeyToCount = map[uint32]int{}
	}

	ms.metaDeleteKeyToCount[req.Key]++

	delete(ms.metaKeys, req.Key)

	return &machine.MetaDeleteResponse{}, nil
}

func (ms *MachineServiceMock) Read(request *machine.ReadRequest, grpc grpc.ServerStreamingServer[common.Data]) error {
	ms.lock.Lock()
	readHandler := ms.readHandler
	ms.lock.Unlock()

	if readHandler != nil {
		return readHandler(request, grpc)
	}

	return nil
}

// storeConfig keeps the machine's config resources the way Talos does: every apply makes the config active, every apply but a try also persists it.
func (ms *MachineServiceMock) storeConfig(ctx context.Context, req *machine.ApplyConfigurationRequest) error {
	provider, err := configloader.NewFromBytes(req.GetData())
	if err != nil {
		return nil //nolint:nilerr // not every test sends a parseable config, and those do not look at the config resources
	}

	ids := []resource.ID{configres.ActiveID}
	if req.GetMode() != machine.ApplyConfigurationRequest_TRY {
		ids = append(ids, configres.PersistentID)
	}

	for _, id := range ids {
		if err = ms.SetConfig(ctx, provider, id); err != nil {
			return err
		}
	}

	return nil
}

// SetConfig sets one of the machine's config resources, the active one (configres.ActiveID) or the persisted one.
func (ms *MachineServiceMock) SetConfig(ctx context.Context, provider config.Provider, id resource.ID) error {
	res := configres.NewMachineConfigWithID(provider, id)

	existing, err := ms.State.Get(ctx, res.Metadata())
	if err != nil {
		if !state.IsNotFoundError(err) {
			return err
		}

		return ms.State.Create(ctx, res)
	}

	res.Metadata().SetVersion(existing.Metadata().Version())

	return ms.State.Update(ctx, res)
}
