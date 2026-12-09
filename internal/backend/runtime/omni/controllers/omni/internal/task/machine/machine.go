// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

// Package machine implements a task which collects information from a Machine (either joined to a cluster or not).
package machine

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/cosi-project/runtime/pkg/resource"
	"github.com/cosi-project/runtime/pkg/state"
	cosiclient "github.com/cosi-project/runtime/pkg/state/protobuf/client"
	"github.com/siderolabs/gen/channel"
	"github.com/siderolabs/gen/maps"
	"github.com/siderolabs/go-pointer"
	"github.com/siderolabs/talos/pkg/machinery/client"
	"github.com/siderolabs/talos/pkg/machinery/imager/quirks"
	"github.com/siderolabs/talos/pkg/machinery/resources/block"
	"github.com/siderolabs/talos/pkg/machinery/resources/hardware"
	"github.com/siderolabs/talos/pkg/machinery/resources/network"
	"github.com/siderolabs/talos/pkg/machinery/resources/runtime"
	"go.uber.org/zap"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/status"

	"github.com/siderolabs/omni/client/api/omni/specs"
	"github.com/siderolabs/omni/client/pkg/omni/resources/infra"
	"github.com/siderolabs/omni/client/pkg/omni/resources/omni"
	talosschematic "github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/omni/internal/talos"
	"github.com/siderolabs/omni/internal/backend/runtime/talos"
)

// Info contains information gathered about a machine.
type Info struct { //nolint:govet
	TalosVersion       *string
	TalosVersionName   *string
	Arch               *string
	MachineLabels      *omni.MachineLabels
	InfraMachineStatus *infra.MachineStatus

	Hostname        *string
	Domainname      *string
	Addresses       []string
	DefaultGateways []string
	NetworkLinks    []*specs.MachineStatusSpec_NetworkStatus_NetworkLinkStatus
	ImageLabels     map[string]string

	Processors    []*specs.MachineStatusSpec_HardwareStatus_Processor
	MemoryModules []*specs.MachineStatusSpec_HardwareStatus_MemoryModule
	Blockdevices  []*specs.MachineStatusSpec_HardwareStatus_BlockDevice

	MemoryTotalBytes *uint64

	PlatformMetadata *specs.MachineStatusSpec_PlatformMetadata
	Schematic        *talosschematic.SchematicInfo

	LastError       error
	MachineID       string
	MaintenanceMode bool
	NoAccess        bool

	DefaultKernelArgs []string
	SecurityState     *specs.SecurityState

	Diagnostics []*specs.MachineStatusSpec_Diagnostic

	KernelCmdline *string
}

// InfoChan is a channel for sending machine info from tasks back to the controller.
type InfoChan chan<- Info

// CollectTaskSpec describes a task to collect machine information.
type CollectTaskSpec struct {
	_ [0]func() // make uncomparable

	TalosConfig                *omni.TalosConfig
	MachineLabels              *omni.MachineLabels
	InfraMachineStatus         *infra.MachineStatus
	Endpoint                   string
	MachineID                  string
	DefaultSchematicKernelArgs []string
	MaintenanceMode            bool
}

func resourceEqual[T any, S interface {
	resource.Resource
	*T
}](a, b S) bool {
	if a == nil && b == nil {
		return true
	}

	if a == nil || b == nil {
		return false
	}

	return resource.Equal(a, b)
}

// Equal compares two task specs for the same machine.
//
// If the task spec changes, the task will be restarted.
func (spec CollectTaskSpec) Equal(other CollectTaskSpec) bool {
	if spec.Endpoint != other.Endpoint || spec.MaintenanceMode != other.MaintenanceMode {
		return false
	}

	if !resourceEqual(spec.TalosConfig, other.TalosConfig) {
		return false
	}

	return resourceEqual(spec.MachineLabels, other.MachineLabels)
}

// ID returns the task ID.
func (spec CollectTaskSpec) ID() string {
	return spec.MachineID
}

func (spec CollectTaskSpec) sendInfo(ctx context.Context, info Info, notifyCh InfoChan, err error) bool {
	info.MaintenanceMode = spec.MaintenanceMode
	info.MachineID = spec.MachineID
	info.DefaultKernelArgs = spec.DefaultSchematicKernelArgs

	if err != nil {
		switch {
		case spec.MaintenanceMode && status.Code(err) == codes.Unavailable && strings.Contains(err.Error(), "tls: bad certificate") ||
			strings.Contains(err.Error(), "tls: certificate required") ||
			strings.Contains(err.Error(), "x509: certificate signed by unknown authority"):
			info.NoAccess = true
			info.LastError = errors.New("service expects the machine to run the maintenance mode, but the machine requires a certificate")
		case strings.Contains(err.Error(), "transport: authentication handshake failed: tls: failed to verify certificate: x509: certificate has expired"):
			info.NoAccess = true

			info.LastError = errors.New("the machine time is out of sync")
		case strings.Contains(err.Error(), "connect: network is unreachable") ||
			strings.Contains(err.Error(), "connect: no route to host"):
			// skip these types of errors as they are most likely caused by Wireguard not being ready
		default:
			info.LastError = errors.New("unknown error")
		}
	}

	return channel.SendWithContext(ctx, notifyCh, info)
}

// RunTask runs the machine info collect task.
//
// It creates either a maintenance Talos API client or a regular one (depends on the spec).
//
// It subscribes to resource updates and polls for resources that can't be watched.
//
//nolint:gocyclo,cyclop,gocognit,maintidx
func (spec CollectTaskSpec) RunTask(ctx context.Context, logger *zap.Logger, notifyCh InfoChan) error {
	var (
		c              *client.Client
		err            error
		diskTickerChan <-chan time.Time
	)

	opts := talos.GetSocketOptions(spec.Endpoint)
	opts = append(opts, client.WithGRPCDialOptions(grpc.WithKeepaliveParams(keepalive.ClientParameters{
		Time:    320 * time.Second,
		Timeout: 6 * time.Minute,
	})))

	// a broken watch ends the task, which restarts with the client that matches the machine's current mode
	opts = append(opts, client.WithStateOptions(cosiclient.WithDisableWatchRetry()))

	if spec.MaintenanceMode {
		opts = append(opts, client.WithTLSConfig(&tls.Config{InsecureSkipVerify: true}), client.WithEndpoints(spec.Endpoint))

		c, err = client.New(ctx, opts...)
	} else {
		if spec.TalosConfig == nil {
			return errors.New("no talosconfig, and not in maintenance mode")
		}

		config := omni.NewTalosClientConfig(spec.TalosConfig, spec.Endpoint)

		opts = append(opts, client.WithConfig(config))

		c, err = client.New(ctx, opts...)
	}

	if err != nil {
		return fmt.Errorf("error building Talos API client: %w", err)
	}

	defer c.Close() //nolint:errcheck

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	const (
		disksPollInterval = 5 * time.Minute
		minPolInterval    = time.Second
	)

	pollTicker := time.NewTicker(minPolInterval)
	defer pollTicker.Stop()

	watchCh := make(chan state.Event)

	registeredTypes, err := QueryRegisteredTypes(ctx, c.State())
	if err != nil {
		return err
	}

	// as Talos < 1.3.0 doesn't support Bootstrapped event, we use a mixed approach:
	// watch is used to trigger polling on changes to the resources
	watchers := map[resource.Type]struct {
		filterFunc func(r resource.Resource) bool
		namespace  resource.Namespace
	}{
		// NB: keep in sync with machinePollers
		network.HostnameStatusType: {
			namespace: network.NamespaceName,
		},
		network.LinkStatusType: {
			namespace:  network.NamespaceName,
			filterFunc: typedFilter(filterNetworkLinks),
		},
		network.RouteStatusType: {
			namespace:  network.NamespaceName,
			filterFunc: typedFilter(filterRoutes),
		},
		network.NodeAddressType: {
			namespace:  network.NamespaceName,
			filterFunc: typedFilter(filterAddresses(spec.MaintenanceMode)),
		},
		hardware.ProcessorType: {
			namespace: hardware.NamespaceName,
		},
		hardware.CPUCoreType: {
			namespace: hardware.NamespaceName,
		},
		hardware.MemoryModuleType: {
			namespace: hardware.NamespaceName,
		},
		hardware.NUMATopologyType: {
			namespace: hardware.NamespaceName,
		},
		runtime.PlatformMetadataType: {
			namespace: runtime.NamespaceName,
		},
		runtime.MetaKeyType: {
			namespace: runtime.NamespaceName,
		},
		runtime.ExtensionStatusType: {
			namespace: runtime.NamespaceName,
		},
		runtime.MachineStatusType: {
			namespace: runtime.NamespaceName,
		},
		runtime.VersionType: {
			namespace: runtime.NamespaceName,
		},
		runtime.SecurityStateType: {
			namespace: runtime.NamespaceName,
		},
		runtime.DiagnosticType: {
			namespace: runtime.NamespaceName,
		},
		block.DiskType: {
			namespace: block.NamespaceName,
		},
	}

	for resourceType, watcher := range watchers {
		if _, registered := registeredTypes[resourceType]; !registered {
			continue
		}

		if err = c.State().WatchKind(ctx, resource.NewMetadata(watcher.namespace, resourceType, "", resource.VersionUndefined), watchCh); err != nil {
			return fmt.Errorf("error watching COSI resource: %w", err)
		}
	}

	info := Info{}

	if err = poll(ctx, "version", c, &info); err != nil {
		return err
	}

	skipPollers := map[string]struct{}{}

	// the Linux kernel view of the CPUs is more accurate than the SMBIOS one, prefer it when Talos provides it
	if _, ok := registeredTypes[hardware.CPUCoreType]; ok {
		skipPollers[hardware.ProcessorType] = struct{}{}
	}

	if _, ok := registeredTypes[runtime.KernelCmdlineType]; ok {
		skipPollers["kernelCmdlineFile"] = struct{}{}
	}

	if _, ok := registeredTypes[hardware.NUMATopologyType]; ok {
		skipPollers["memoryTotalLegacy"] = struct{}{}
	}

	if quirks.New(pointer.SafeDeref(info.TalosVersion)).SkipDataPartitions() {
		skipPollers["disks"] = struct{}{}
	} else {
		// initialize poller for get disks call
		disksTicker := time.NewTicker(disksPollInterval)
		defer disksTicker.Stop()

		diskTickerChan = disksTicker.C
	}

	dirtyPollers := map[string]struct{}{}

	markPollerDirty := func(name string) {
		if _, skip := skipPollers[name]; skip {
			return
		}

		dirtyPollers[name] = struct{}{}
	}

	// mark everything as dirty on start
	for k := range machinePollers {
		markPollerDirty(k)
	}

	for k := range resourcePollers {
		if _, ok := registeredTypes[k]; !ok {
			continue
		}

		markPollerDirty(k)
	}

	for {
		if len(dirtyPollers) > 0 {
			info, err := spec.poll(ctx, c, maps.Keys(dirtyPollers))
			if !spec.sendInfo(ctx, info, notifyCh, err) {
				return nil
			}

			if err != nil {
				return fmt.Errorf("poll failed: %w", err)
			}

			dirtyPollers = map[string]struct{}{}
		}

	waitLoop:
		for {
			select {
			case <-ctx.Done():
				return nil
			case <-diskTickerChan:
				// poll disks as we have no way to watch for changes
				markPollerDirty("disks")
			case <-pollTicker.C:
				break waitLoop
			case event := <-watchCh:
				switch event.Type {
				case state.Errored:
					return fmt.Errorf("error watching COSI resource: %w", event.Error)
				case state.Bootstrapped, state.Noop:
					// ignore
				case state.Created, state.Updated, state.Destroyed:
					// poll machine version on each machine status or version update
					if event.Resource.Metadata().Type() == runtime.MachineStatusType ||
						event.Resource.Metadata().Type() == runtime.VersionType {
						markPollerDirty("version")

						break waitLoop
					}

					// the security state has its own poller, as the FIPS state follows the installed image
					if event.Resource.Metadata().Type() == runtime.SecurityStateType {
						markPollerDirty("securityState")

						break waitLoop
					}

					markAsDirty := true

					if watchers[event.Resource.Metadata().Type()].filterFunc != nil && !resource.IsTombstone(event.Resource) { // can't run filter for tombstones
						markAsDirty = watchers[event.Resource.Metadata().Type()].filterFunc(event.Resource)
					}

					if markAsDirty {
						markPollerDirty(event.Resource.Metadata().Type())
					}
				}
			}
		}
	}
}

func (spec CollectTaskSpec) poll(ctx context.Context, c talosClient, pollers []string) (Info, error) {
	info := Info{
		// set this early to make pollers act on the maintenance/normal mode
		MaintenanceMode: spec.MaintenanceMode,
		// set this early to make pollers act on the machine labels
		MachineLabels: spec.MachineLabels,
		// set this early to allow machine schematic collector to be able to fall back to the default kernel args if they cannot be read from the Talos API
		DefaultKernelArgs:  spec.DefaultSchematicKernelArgs,
		InfraMachineStatus: spec.InfraMachineStatus,
	}

	for _, poller := range pollers {
		if err := poll(ctx, poller, c, &info); err != nil {
			return info, err
		}
	}

	return info, nil
}

func typedFilter[T resource.Resource](fn func(T) bool) func(r resource.Resource) bool {
	return func(r resource.Resource) bool {
		arg, ok := r.(T)
		if !ok {
			return false
		}

		return fn(arg)
	}
}
