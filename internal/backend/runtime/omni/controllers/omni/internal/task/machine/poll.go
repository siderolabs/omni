// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package machine

import (
	"context"
	"fmt"
	"io"
	"maps"
	"path/filepath"
	"strings"
	"time"

	"github.com/cosi-project/runtime/pkg/resource/meta"
	"github.com/cosi-project/runtime/pkg/safe"
	"github.com/cosi-project/runtime/pkg/state"
	"github.com/siderolabs/gen/value"
	"github.com/siderolabs/gen/xslices"
	machineapi "github.com/siderolabs/talos/pkg/machinery/api/machine"
	"github.com/siderolabs/talos/pkg/machinery/api/storage"
	"github.com/siderolabs/talos/pkg/machinery/client"
	"github.com/siderolabs/talos/pkg/machinery/nethelpers"
	"github.com/siderolabs/talos/pkg/machinery/resources/block"
	"github.com/siderolabs/talos/pkg/machinery/resources/hardware"
	"github.com/siderolabs/talos/pkg/machinery/resources/k8s"
	"github.com/siderolabs/talos/pkg/machinery/resources/network"
	"github.com/siderolabs/talos/pkg/machinery/resources/runtime"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"

	"github.com/siderolabs/omni/client/api/omni/specs"
	omnimeta "github.com/siderolabs/omni/client/pkg/meta"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/omni/internal/talos"
)

type talosClient interface {
	State() state.State
	Read(ctx context.Context, path string) (io.ReadCloser, error)
	Disks(ctx context.Context, callOptions ...grpc.CallOption) (*storage.DisksResponse, error)
	Version(ctx context.Context, callOptions ...grpc.CallOption) (*machineapi.VersionResponse, error)
}

type machinePollFunction func(ctx context.Context, c talosClient, info *Info) error

var resourcePollers = map[string]machinePollFunction{
	network.HostnameStatusType:   pollHostname,
	network.RouteStatusType:      pollRoutes,
	network.NodeAddressType:      pollAddresses,
	network.LinkStatusType:       pollNetworkLinks,
	hardware.ProcessorType:       pollProcessors,
	hardware.CPUCoreType:         pollCPUCores,
	hardware.MemoryModuleType:    pollMemory,
	hardware.NUMATopologyType:    pollNUMATopology,
	runtime.PlatformMetadataType: pollPlatformMetadata,
	runtime.MetaKeyType:          pollMeta,
	runtime.ExtensionStatusType:  pollExtensions,
	runtime.DiagnosticType:       pollDiagnostics,
	runtime.KernelCmdlineType:    pollKernelCmdline,
	block.DiskType:               pollDisks,
}

var machinePollers = map[string]machinePollFunction{
	"version": pollVersion,
	"disks":   pollDisksLegacy,

	// we do not use a resource poller for the SecurityState, as we want to mark
	// secure boot / UKI explicitly to disabled (contrary to leaving it nil) if the feature is not available (i.e., older Talos versions).
	//
	// resourcePollers skip polling the resource if it is not defined on the Talos API.
	//
	// the resource is still watched: the FIPS state follows the installed image, so it changes across upgrades.
	"securityState": pollSecurityState,

	// Talos below 1.11 has no KernelCmdline resource, the file is read instead.
	"kernelCmdlineFile": pollKernelCmdlineFile,

	// Talos below 1.15 has no NUMATopology resource, so the kernel memory total is cleared instead.
	"memoryTotalLegacy": pollMemoryTotalLegacy,
}

var allPollers = merged(resourcePollers, machinePollers)

func merged[K comparable, V any](m1, m2 map[K]V) map[K]V {
	res := maps.Clone(m1)

	maps.Copy(res, m2)

	return res
}

// pollTimeout bounds one poller, which makes a few unary Talos API calls.
const pollTimeout = 30 * time.Second

func poll(ctx context.Context, poller string, c talosClient, info *Info) error {
	f, ok := allPollers[poller]
	if !ok {
		panic(fmt.Sprintf("unknown poller %q", poller))
	}

	ctx, cancel := context.WithTimeout(ctx, pollTimeout)
	defer cancel()

	return f(ctx, c, info)
}

func pollVersion(ctx context.Context, c talosClient, info *Info) error {
	versionResp, err := c.Version(ctx)
	if err != nil && client.StatusCode(err) != codes.Unimplemented {
		return err
	}

	for _, msg := range versionResp.GetMessages() {
		info.TalosVersion = new(msg.GetVersion().GetTag())
		info.Arch = new(msg.GetVersion().GetArch())
	}

	return pollVersionName(ctx, c, info)
}

// pollVersionName reads the version name (e.g. "Talos Enterprise") from the Version resource.
//
// The name is only updated on a definitive outcome, as a partially populated Info is sent even when the poll fails,
// and a transient error must not wipe the previously known name.
//
// The resource is not defined on older Talos versions, in which case the name is explicitly set to empty,
// so that the information is cleared if the machine was downgraded.
//
// If the resource is defined but not created yet (e.g. early on boot), the name is left untouched,
// as the update on the resource creation triggers another poll.
func pollVersionName(ctx context.Context, c talosClient, info *Info) error {
	if _, err := safe.StateGetByID[*meta.ResourceDefinition](ctx, c.State(), strings.ToLower(runtime.VersionType)); err != nil {
		if !state.IsNotFoundError(err) {
			return fmt.Errorf("failed to get version rd: %w", err)
		}

		info.TalosVersionName = new("")

		return nil
	}

	version, err := safe.StateGetByID[*runtime.Version](ctx, c.State(), runtime.NewVersion().Metadata().ID())
	if err != nil {
		if state.IsNotFoundError(err) {
			return nil
		}

		return fmt.Errorf("failed to get version: %w", err)
	}

	info.TalosVersionName = new(version.TypedSpec().Name)

	return nil
}

func pollHostname(ctx context.Context, c talosClient, info *Info) error {
	info.Hostname = new("")
	info.Domainname = new("")

	return forEachResource(
		ctx,
		c,
		network.NamespaceName,
		network.HostnameStatusType,
		func(r *network.HostnameStatus) error {
			info.Hostname = new(r.TypedSpec().Hostname)
			info.Domainname = new(r.TypedSpec().Domainname)

			return nil
		},
	)
}

func filterAddresses(maintenanceMode bool) func(r *network.NodeAddress) bool {
	if maintenanceMode {
		return func(r *network.NodeAddress) bool {
			return r.Metadata().ID() == network.NodeAddressCurrentID
		}
	}

	return func(r *network.NodeAddress) bool {
		return r.Metadata().ID() == network.FilteredNodeAddressID(network.NodeAddressCurrentID, k8s.NodeAddressFilterNoK8s)
	}
}

func pollAddresses(ctx context.Context, c talosClient, info *Info) error {
	return forEachResource(
		ctx,
		c,
		network.NamespaceName,
		network.NodeAddressType,
		func(r *network.NodeAddress) error {
			if info.MaintenanceMode {
				// in maintenance mode, there is no Kubernetes, and filtered addresses
				if r.Metadata().ID() != network.NodeAddressCurrentID {
					return nil
				}
			} else {
				// in normal mode, use filtered addresses (without Kubernetes)
				if r.Metadata().ID() != network.FilteredNodeAddressID(network.NodeAddressCurrentID, k8s.NodeAddressFilterNoK8s) {
					return nil
				}
			}

			info.Addresses = make([]string, 0, len(r.TypedSpec().Addresses))

			for _, addr := range r.TypedSpec().Addresses {
				// skip SideroLink addresses
				if network.IsULA(addr.Addr(), network.ULASideroLink) {
					continue
				}

				info.Addresses = append(info.Addresses, addr.String())
			}

			return nil
		},
	)
}

func filterRoutes(r *network.RouteStatus) bool {
	return value.IsZero(r.TypedSpec().Destination) && r.TypedSpec().Gateway.IsValid() && r.TypedSpec().Scope == nethelpers.ScopeGlobal
}

func pollRoutes(ctx context.Context, c talosClient, info *Info) error {
	info.DefaultGateways = nil

	return forEachResource(
		ctx,
		c,
		network.NamespaceName,
		network.RouteStatusType,
		func(r *network.RouteStatus) error {
			if value.IsZero(r.TypedSpec().Destination) && r.TypedSpec().Gateway.IsValid() && r.TypedSpec().Scope == nethelpers.ScopeGlobal {
				info.DefaultGateways = append(info.DefaultGateways, r.TypedSpec().Gateway.String())
			}

			return nil
		},
	)
}

func filterNetworkLinks(r *network.LinkStatus) bool {
	return r.TypedSpec().Physical()
}

func pollNetworkLinks(ctx context.Context, c talosClient, info *Info) error {
	info.NetworkLinks = nil

	return forEachResource(
		ctx,
		c,
		network.NamespaceName,
		network.LinkStatusType,
		func(r *network.LinkStatus) error {
			if !r.TypedSpec().Physical() {
				return nil
			}

			info.NetworkLinks = append(info.NetworkLinks, &specs.MachineStatusSpec_NetworkStatus_NetworkLinkStatus{
				LinuxName:       r.Metadata().ID(),
				HardwareAddress: r.TypedSpec().HardwareAddr.String(),
				SpeedMbps:       uint32(r.TypedSpec().SpeedMegabits),
				LinkUp:          r.TypedSpec().LinkState,
				Description:     fmt.Sprintf("%s %s", r.TypedSpec().Vendor, r.TypedSpec().Product),
			})

			return nil
		},
	)
}

func pollProcessors(ctx context.Context, c talosClient, info *Info) error {
	info.Processors = nil

	return forEachResource(
		ctx,
		c,
		hardware.NamespaceName,
		hardware.ProcessorType,
		func(r *hardware.Processor) error {
			if r.TypedSpec().CoreCount == 0 && r.TypedSpec().MaxSpeed == 0 {
				return nil
			}

			info.Processors = append(info.Processors, &specs.MachineStatusSpec_HardwareStatus_Processor{
				CoreCount:    r.TypedSpec().CoreCount,
				ThreadCount:  r.TypedSpec().ThreadCount,
				Frequency:    r.TypedSpec().MaxSpeed,
				Manufacturer: r.TypedSpec().Manufacturer,
				Description:  fmt.Sprintf("%s %s", r.TypedSpec().Manufacturer, r.TypedSpec().ProductName),
			})

			return nil
		},
	)
}

// pollCPUCores builds the processor list from the Linux kernel view of the CPUs, which is more accurate than SMBIOS and follows CPU hotplug.
//
// Talos produces one resource per physical core, so the cores are aggregated back into one entry per socket.
// The SMBIOS data still names the populated sockets, as the kernel view has no vendor or model on arm64 and never knows the rated clock speed.
func pollCPUCores(ctx context.Context, c talosClient, info *Info) error {
	if err := pollProcessors(ctx, c, info); err != nil {
		return err
	}

	populated := xslices.Filter(info.Processors, func(p *specs.MachineStatusSpec_HardwareStatus_Processor) bool { return p.CoreCount > 0 })

	info.Processors = nil

	sockets := map[string]*specs.MachineStatusSpec_HardwareStatus_Processor{}

	if err := forEachResource(
		ctx,
		c,
		hardware.NamespaceName,
		hardware.CPUCoreType,
		func(r *hardware.CPUCore) error {
			processor, ok := sockets[r.TypedSpec().Socket]
			if !ok {
				processor = &specs.MachineStatusSpec_HardwareStatus_Processor{
					Manufacturer: r.TypedSpec().VendorID,
					Description:  r.TypedSpec().ModelName,
				}

				sockets[r.TypedSpec().Socket] = processor

				info.Processors = append(info.Processors, processor)
			}

			processor.CoreCount++
			processor.ThreadCount += uint32(len(r.TypedSpec().LogicalCPUs))

			return nil
		},
	); err != nil {
		return err
	}

	for i, processor := range info.Processors {
		if i < len(populated) {
			processor.Manufacturer = populated[i].Manufacturer
			processor.Description = populated[i].Description
			processor.Frequency = populated[i].Frequency
		}
	}

	return nil
}

func pollMemory(ctx context.Context, c talosClient, info *Info) error {
	info.MemoryModules = nil

	return forEachResource(
		ctx,
		c,
		hardware.NamespaceName,
		hardware.MemoryModuleType,
		func(r *hardware.MemoryModule) error {
			if r.TypedSpec().Size == 0 {
				return nil
			}

			info.MemoryModules = append(info.MemoryModules, &specs.MachineStatusSpec_HardwareStatus_MemoryModule{
				SizeMb:      r.TypedSpec().Size,
				Description: r.TypedSpec().Manufacturer,
			})

			return nil
		},
	)
}

// pollNUMATopology reads the total memory from the Linux kernel view of the NUMA nodes, which matches MemTotal.
//
// Unlike the SMBIOS memory modules, it is reported on machines whose firmware leaves the module sizes empty (common for VMs) and follows memory hotplug.
func pollNUMATopology(ctx context.Context, c talosClient, info *Info) error {
	info.MemoryTotalBytes = new(uint64(0))

	return forEachResource(
		ctx,
		c,
		hardware.NamespaceName,
		hardware.NUMATopologyType,
		func(r *hardware.NUMATopology) error {
			info.MemoryTotalBytes = new(r.TypedSpec().MemoryTotalBytes())

			return nil
		},
	)
}

// pollMemoryTotalLegacy clears the kernel memory total on Talos without the NUMATopology resource.
//
// Without it, a total reported by a newer Talos, e.g. the maintenance ISO the machine was installed from, would stay on the machine.
func pollMemoryTotalLegacy(_ context.Context, _ talosClient, info *Info) error {
	info.MemoryTotalBytes = new(uint64(0))

	return nil
}

func pollPlatformMetadata(ctx context.Context, c talosClient, info *Info) error {
	return forEachResource(
		ctx,
		c,
		runtime.NamespaceName,
		runtime.PlatformMetadataType,
		func(r *runtime.PlatformMetadata) error {
			info.PlatformMetadata = &specs.MachineStatusSpec_PlatformMetadata{
				Platform:     r.TypedSpec().Platform,
				Hostname:     r.TypedSpec().Hostname,
				Region:       r.TypedSpec().Region,
				Zone:         r.TypedSpec().Zone,
				InstanceType: r.TypedSpec().InstanceType,
				InstanceId:   r.TypedSpec().InstanceID,
				ProviderId:   r.TypedSpec().ProviderID,
				Spot:         r.TypedSpec().Spot,
				Tags:         r.TypedSpec().Tags,
			}

			return nil
		},
	)
}

func pollSecurityState(ctx context.Context, c talosClient, info *Info) error {
	probeSecurityState := func() (isSecureBoot, bootedWithUki bool, fipsState specs.SecurityState_FIPSState, err error) {
		if _, err = safe.StateGetByID[*meta.ResourceDefinition](ctx, c.State(), strings.ToLower(runtime.SecurityStateType)); err != nil {
			if !state.IsNotFoundError(err) {
				return false, false, specs.SecurityState_FIPS_STATE_DISABLED, fmt.Errorf("failed to get security state rd: %w", err)
			}

			return false, false, specs.SecurityState_FIPS_STATE_DISABLED, nil
		}

		securityState, err := safe.StateGetByID[*runtime.SecurityState](ctx, c.State(), runtime.SecurityStateID)
		if err != nil {
			return false, false, specs.SecurityState_FIPS_STATE_DISABLED, fmt.Errorf("failed to get security state: %w", err)
		}

		isSecureBoot = securityState.TypedSpec().SecureBoot
		bootedWithUki = isSecureBoot || securityState.TypedSpec().BootedWithUKI

		switch securityState.TypedSpec().FIPSState {
		case runtime.FIPSStateDisabled:
			fipsState = specs.SecurityState_FIPS_STATE_DISABLED
		case runtime.FIPSStateEnabled:
			fipsState = specs.SecurityState_FIPS_STATE_ENABLED
		case runtime.FIPSStateStrict:
			fipsState = specs.SecurityState_FIPS_STATE_STRICT
		}

		return isSecureBoot, bootedWithUki, fipsState, nil
	}

	isSecureBoot, bootedWithUki, fipsState, err := probeSecurityState()
	if err != nil {
		return err
	}

	info.SecurityState = &specs.SecurityState{
		SecureBoot:    isSecureBoot,
		BootedWithUki: bootedWithUki,
		FipsState:     fipsState,
	}

	return nil
}

func pollDisks(ctx context.Context, c talosClient, info *Info) error {
	info.Blockdevices = nil

	systemDisk, err := safe.StateGetByID[*block.SystemDisk](ctx, c.State(), block.SystemDiskID)
	if err != nil && !state.IsNotFoundError(err) {
		return err
	}

	return forEachResource(
		ctx,
		c,
		block.NamespaceName,
		block.DiskType,
		func(disk *block.Disk) error {
			if strings.HasPrefix(disk.TypedSpec().DevPath, "/dev/loop") {
				return nil
			}

			spec := disk.TypedSpec()

			var diskType storage.Disk_DiskType

			switch {
			case spec.CDROM:
				diskType = storage.Disk_CD
			case spec.Transport == "nvme":
				diskType = storage.Disk_NVME
			case spec.Transport == "mmc":
				diskType = storage.Disk_SD
			case spec.Rotational:
				diskType = storage.Disk_HDD
			case spec.Transport != "":
				diskType = storage.Disk_SSD
			}

			if diskType == storage.Disk_UNKNOWN && spec.Modalias == "" && spec.SubSystem != "/sys/class/block" {
				return nil
			}

			// Disks built on top of other disks (md arrays and device-mapper volumes, i.e.,
			// SecondaryDisks is non-empty or the bus path is virtual) are kept on purpose, as
			// install disk selectors may target them. The resolver excludes them from the
			// automatic install disk selection instead.
			// The vendor-supplied sysfs strings are sanitized, because invalid UTF-8 in any
			// proto3 string field would fail marshaling the whole machine status.
			info.Blockdevices = append(info.Blockdevices, &specs.MachineStatusSpec_HardwareStatus_BlockDevice{
				Size:            spec.Size,
				Model:           strings.ToValidUTF8(spec.Model, ""),
				LinuxName:       filepath.Join("/dev", disk.Metadata().ID()),
				Serial:          strings.ToValidUTF8(spec.Serial, ""),
				Uuid:            spec.UUID,
				Wwid:            strings.ToValidUTF8(spec.WWID, ""),
				Type:            diskType.String(),
				BusPath:         spec.BusPath,
				SystemDisk:      systemDisk != nil && disk.Metadata().ID() == systemDisk.TypedSpec().DiskID,
				Readonly:        spec.Readonly,
				Transport:       spec.Transport,
				DevPath:         spec.DevPath,
				IoSize:          uint64(spec.IOSize),
				SectorSize:      uint64(spec.SectorSize),
				Modalias:        strings.ToValidUTF8(spec.Modalias, ""),
				SubSystem:       spec.SubSystem,
				Rotational:      spec.Rotational,
				Cdrom:           spec.CDROM,
				PrettySize:      spec.PrettySize,
				SecondaryDisks:  spec.SecondaryDisks,
				Symlinks:        xslices.Map(spec.Symlinks, func(s string) string { return strings.ToValidUTF8(s, "") }),
				FirmwareVersion: strings.ToValidUTF8(spec.FirmwareVersion, ""),
			})

			return nil
		},
	)
}

func pollDisksLegacy(ctx context.Context, c talosClient, info *Info) error {
	info.Blockdevices = nil

	disksResp, err := c.Disks(ctx)
	if err != nil {
		return err
	}

	for _, msg := range disksResp.GetMessages() {
		for _, disk := range msg.GetDisks() {
			if strings.HasPrefix(disk.GetDeviceName(), "/dev/loop") {
				continue
			}

			if disk.Type == storage.Disk_UNKNOWN && disk.Modalias == "" && disk.Subsystem != "/sys/class/block" {
				continue
			}

			info.Blockdevices = append(info.Blockdevices, &specs.MachineStatusSpec_HardwareStatus_BlockDevice{
				Size:       disk.GetSize(),
				Model:      disk.GetModel(),
				LinuxName:  disk.GetDeviceName(),
				Name:       disk.GetName(),
				Serial:     disk.GetSerial(),
				Uuid:       disk.GetUuid(),
				Wwid:       strings.ToValidUTF8(disk.GetWwid(), ""),
				Type:       disk.GetType().String(),
				BusPath:    disk.GetBusPath(),
				SystemDisk: disk.GetSystemDisk(),
				Readonly:   disk.GetReadonly(),
			})
		}
	}

	return nil
}

func pollMeta(ctx context.Context, c talosClient, info *Info) error {
	return forEachResource(
		ctx,
		c,
		runtime.NamespaceName,
		runtime.MetaKeyType,
		func(metaKey *runtime.MetaKey) error {
			if metaKey.Metadata().ID() != runtime.MetaKeyTagToID(omnimeta.LabelsMeta) {
				return nil
			}

			imageLabels, err := omnimeta.ParseLabels([]byte(metaKey.TypedSpec().Value))
			if err != nil {
				return err
			}

			labels := imageLabels.Labels

			// fallback to legacy labels
			if labels == nil {
				labels = imageLabels.LegacyLabels
			}

			// filter out labels which are already defined in the machine labels resource
			if labels != nil && info.MachineLabels != nil {
				for _, k := range info.MachineLabels.Metadata().Labels().Keys() {
					delete(labels, k)
				}
			}

			info.ImageLabels = labels

			return nil
		},
	)
}

func pollExtensions(ctx context.Context, c talosClient, info *Info) error {
	var err error

	schematicInfo, err := talos.GetSchematicInfo(ctx, c.State(), info.DefaultKernelArgs)
	if err != nil {
		return err
	}

	info.Schematic = &schematicInfo

	return nil
}

func pollDiagnostics(ctx context.Context, c talosClient, info *Info) error {
	info.Diagnostics = nil

	if err := forEachResource(
		ctx,
		c,
		runtime.NamespaceName,
		runtime.DiagnosticType,
		func(r *runtime.Diagnostic) error {
			info.Diagnostics = append(info.Diagnostics, &specs.MachineStatusSpec_Diagnostic{
				Id:      r.Metadata().ID(),
				Message: r.TypedSpec().Message,
				Details: r.TypedSpec().Details,
			})

			return nil
		},
	); err != nil {
		return err
	}

	if len(info.Diagnostics) == 0 { // polling was successful, so ensure that MachineStatus gets updated
		info.Diagnostics = []*specs.MachineStatusSpec_Diagnostic{}
	}

	return nil
}

// pollKernelCmdlineFile reads /proc/cmdline. The maintenance API does not serve file reads, so the command line of a machine
// in maintenance is unknown.
func pollKernelCmdlineFile(ctx context.Context, c talosClient, info *Info) error {
	if info.MaintenanceMode {
		info.KernelCmdline = new("")

		return nil
	}

	r, err := c.Read(ctx, "/proc/cmdline")
	if err != nil {
		return err
	}

	defer r.Close() //nolint:errcheck

	cmdline, err := io.ReadAll(r)
	if err != nil {
		return err
	}

	info.KernelCmdline = new(strings.TrimSpace(string(cmdline)))

	return nil
}

func pollKernelCmdline(ctx context.Context, c talosClient, info *Info) error {
	info.KernelCmdline = new("")

	return forEachResource(
		ctx,
		c,
		runtime.NamespaceName,
		runtime.KernelCmdlineType,
		func(r *runtime.KernelCmdline) error {
			info.KernelCmdline = new(r.TypedSpec().Cmdline)

			return nil
		},
	)
}
