// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at http://mozilla.org/MPL/2.0/.

package constants

import (
	"github.com/siderolabs/talos/pkg/machinery/constants"
	"github.com/siderolabs/talos/pkg/machinery/resources/block"
	"github.com/siderolabs/talos/pkg/machinery/resources/cluster"
	"github.com/siderolabs/talos/pkg/machinery/resources/config"
	"github.com/siderolabs/talos/pkg/machinery/resources/containers"
	"github.com/siderolabs/talos/pkg/machinery/resources/hardware"
	"github.com/siderolabs/talos/pkg/machinery/resources/hypervisor"
	"github.com/siderolabs/talos/pkg/machinery/resources/k8s"
	"github.com/siderolabs/talos/pkg/machinery/resources/kubespan"
	"github.com/siderolabs/talos/pkg/machinery/resources/network"
	"github.com/siderolabs/talos/pkg/machinery/resources/perf"
	"github.com/siderolabs/talos/pkg/machinery/resources/runtime"
	"github.com/siderolabs/talos/pkg/machinery/resources/storage"
	"github.com/siderolabs/talos/pkg/machinery/resources/v1alpha1"
)

// Copy Talos constants to generate them for Typescript.
const (
	// Types.
	// tsgen:PlatformMetalID
	_ = constants.PlatformMetal
	// tsgen:TalosServiceType
	_ = v1alpha1.ServiceType
	// tsgen:TalosCPUType
	_ = perf.CPUType
	// tsgen:TalosDiscoveredVolumeType
	_ = block.DiscoveredVolumeType
	// tsgen:TalosDiskType
	_ = block.DiskType
	// tsgen:TalosBlockDeviceType
	_ = block.DeviceType
	// tsgen:TalosLVMLogicalVolumeStatusType
	_ = storage.LVMLogicalVolumeStatusType
	// tsgen:TalosLVMVolumeGroupStatusType
	_ = storage.LVMVolumeGroupStatusType
	// tsgen:TalosMDArrayStatusType
	_ = storage.MDArrayStatusType
	// tsgen:TalosMemoryType
	_ = perf.MemoryType
	// tsgen:TalosNodenameType
	_ = k8s.NodenameType
	// tsgen:TalosMemberType
	_ = cluster.MemberType
	// tsgen:TalosPCIDeviceType
	_ = hardware.PCIDeviceType
	// tsgen:TalosNodeAddressType
	_ = network.NodeAddressType
	// tsgen:TalosMountStatusType
	_ = runtime.MountStatusType
	// tsgen:TalosMachineStatusType
	_ = runtime.MachineStatusType
	// tsgen:TalosVolumeStatusType
	_ = block.VolumeStatusType
	// tsgen:TalosSystemDiskType
	_ = block.SystemDiskType
	// tsgen:TalosBlockMountStatusType
	_ = block.MountStatusType
	// tsgen:TalosSMARTStatusType
	_ = block.SMARTStatusType
	// tsgen:TalosSystemInformationType
	_ = hardware.SystemInformationType
	// tsgen:TalosKubeSpanPeerStatusType
	_ = kubespan.PeerStatusType
	// tsgen:TalosLinkStatusType
	_ = network.LinkStatusType
	// tsgen:TalosContainerStatusType
	_ = containers.ContainerStatusType
	// tsgen:TalosContainerImageStatusType
	_ = containers.ContainerImageStatusType
	// tsgen:TalosContainerInstanceStatusType
	_ = containers.ContainerInstanceStatusType
	// tsgen:TalosContainerSpecType
	_ = containers.ContainerSpecType
	// tsgen:TalosContainerRunStatusType
	_ = containers.ContainerRunStatusType
	// tsgen:TalosContainerMountStatusType
	_ = containers.ContainerMountStatusType
	// tsgen:TalosContainerHealthStatusType
	_ = containers.ContainerHealthStatusType
	// tsgen:TalosVirtualMachineSpecType
	_ = hypervisor.VirtualMachineSpecType
	// tsgen:TalosVirtualMachineStatusType
	_ = hypervisor.VirtualMachineStatusType
	// tsgen:TalosVirtualMachinePowerOverrideType
	_ = hypervisor.VirtualMachinePowerOverrideType
	// tsgen:TalosVirtualMachineLifecycleType
	_ = hypervisor.VirtualMachineLifecycleType

	// Resource ids.
	// tsgen:TalosNodenameID
	_ = k8s.NodenameID
	// tsgen:TalosAddressRoutedNoK8s
	_ = "routed-no-k8s"
	// tsgen:TalosCPUID
	_ = perf.CPUID
	// tsgen:TalosMemoryID
	_ = perf.MemoryID
	// tsgen:TalosMachineStatusID
	_ = runtime.MachineStatusID
	// tsgen:TalosSystemInformationID
	_ = hardware.SystemInformationID
	// tsgen:TalosVirtualMachineLifecycleID
	_ = hypervisor.VirtualMachineLifecycleID
	// tsgen:TalosKubeSpanLinkName
	_ = constants.KubeSpanLinkName

	// Namespaces.
	// tsgen:TalosConfigNamespace
	_ = config.NamespaceName
	// tsgen:TalosPerfNamespace
	_ = perf.NamespaceName
	// tsgen:TalosClusterNamespace
	_ = cluster.NamespaceName
	// tsgen:TalosHardwareNamespace
	_ = hardware.NamespaceName
	// tsgen:TalosRuntimeNamespace
	_ = v1alpha1.NamespaceName
	// tsgen:TalosK8sNamespace
	_ = k8s.NamespaceName
	// tsgen:TalosNetworkNamespace
	_ = network.NamespaceName
	// tsgen:TalosKubeSpanNamespace
	_ = kubespan.NamespaceName
	// tsgen:TalosStorageNamespace
	_ = storage.NamespaceName
	// tsgen:TalosContainersNamespace
	_ = containers.NamespaceName
	// tsgen:TalosContainersContainerdNamespace
	_ = constants.TalosContainersContainerdNamespace
	// tsgen:TalosContainersLogPrefix
	_ = constants.TalosContainersLogPrefix
	// tsgen:TalosHypervisorNamespace
	_ = hypervisor.NamespaceName
)
