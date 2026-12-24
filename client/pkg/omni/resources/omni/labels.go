// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at http://mozilla.org/MPL/2.0/.

package omni

import (
	"fmt"
	"strings"
	"unicode"
)

const (
	// SystemLabelPrefix is the prefix of all labels which are managed by the COSI controllers.
	// tsgen:SystemLabelPrefix.
	SystemLabelPrefix = "omni.sidero.dev/"
)

const (
	// Global Labels.

	// LabelControlPlaneRole indicates that the machine is a control plane.
	// tsgen:LabelControlPlaneRole
	LabelControlPlaneRole = SystemLabelPrefix + "role-controlplane"

	// LabelWorkerRole indicates that the machine is a worker.
	// tsgen:LabelWorkerRole
	LabelWorkerRole = SystemLabelPrefix + "role-worker"

	// LabelNoKubernetes indicates that the machine doesn't run Kubernetes.
	//
	// It is set on the ClusterMachine and copied to the ClusterMachineStatus. A machine without the label runs Kubernetes.
	// tsgen:LabelNoKubernetes
	LabelNoKubernetes = SystemLabelPrefix + "no-kubernetes"

	// LabelCluster defines the cluster relation label.
	// tsgen:LabelCluster
	LabelCluster = SystemLabelPrefix + LabelSuffixCluster

	// LabelClusterUUID defines the cluster UUID relation label.
	// tsgen:LabelClusterUUID
	LabelClusterUUID = SystemLabelPrefix + "cluster-uuid"

	// LabelClusterServiceAccount is set on the Identity, User, PublicKey and RoleBinding resources of the Omni service account
	// created for a ClusterServiceAccount, to the ID of the ClusterServiceAccount.
	LabelClusterServiceAccount = SystemLabelPrefix + "cluster-service-account"

	// LabelHostname defines machine hostname.
	// tsgen:LabelHostname
	LabelHostname = SystemLabelPrefix + LabelSuffixHostname

	// LabelMachineSet defines the machine set relation label.
	// tsgen:LabelMachineSet
	LabelMachineSet = SystemLabelPrefix + "machine-set"

	// LabelClusterMachine defines the cluster machine relation label.
	// tsgen:LabelClusterMachine
	LabelClusterMachine = SystemLabelPrefix + "cluster-machine"

	// LabelMachine defines the machine relation label.
	// tsgen:LabelMachine
	LabelMachine = SystemLabelPrefix + "machine"

	// LabelSystemPatch marks the patch as the system patch, so it shouldn't be editable by the user.
	// tsgen:LabelSystemPatch
	LabelSystemPatch = SystemLabelPrefix + "system-patch"

	// LabelDisabled marks a config patch as disabled, so it is skipped when the config patches are applied to the machines.
	// tsgen:LabelDisabled
	LabelDisabled = SystemLabelPrefix + "disabled"

	// LabelSystemManifest marks the manifest as the system manifest, so it shouldn't be editable by the user.
	// tsgen:LabelSystemManifest
	LabelSystemManifest = SystemLabelPrefix + "system-manifest"

	// LabelExposedServiceAlias is the alias of the exposed service.
	// tsgen:LabelExposedServiceAlias
	LabelExposedServiceAlias = SystemLabelPrefix + "exposed-service-alias"

	// LabelHasGeneratedExposedServiceAlias is set on the machine to indicate that the machine has generated exposed service alias.
	// tsgen:LabelHasGeneratedExposedServiceAlias
	LabelHasGeneratedExposedServiceAlias = SystemLabelPrefix + "has-generated-exposed-service-alias"

	// LabelInfraProviderID is the infra provider ID for the resources managed by infra providers, e.g., infra.MachineRequest, infra.MachineRequestStatus.
	// tsgen:LabelInfraProviderID
	LabelInfraProviderID = SystemLabelPrefix + "infra-provider-id"

	// LabelIsStaticInfraProvider is set on the infra.ProviderStatus resources to mark them as static providers - they do not work with MachineRequests to
	// allocate and de-allocate machines, but rather work with a static set of machines (e.g., bare-metal machines).
	// tsgen:LabelIsStaticInfraProvider
	LabelIsStaticInfraProvider = SystemLabelPrefix + "is-static-infra-provider"

	// LabelMachineClassName is the name of the machine class.
	LabelMachineClassName = SystemLabelPrefix + "machine-class-name"

	// LabelMachineRequest is the machine request label.
	// tsgen:LabelMachineRequest
	LabelMachineRequest = SystemLabelPrefix + "machine-request"

	// LabelMachineRequestSet is the machine request set label.
	// tsgen:LabelMachineRequestSet
	LabelMachineRequestSet = SystemLabelPrefix + "machine-request-set"

	// LabelMachineInfraID is the ID of the machine specific to an infra provider.
	LabelMachineInfraID = SystemLabelPrefix + "infra-id"

	// LabelNoManualAllocation is set on the machines which were automatically created by the infra provisioner for a
	// specific machine request set.
	// Setting this label will make MachineSetNode controller ignore such machines for the manual label selectors.
	// tsgen:LabelNoManualAllocation
	LabelNoManualAllocation = SystemLabelPrefix + "no-manual-allocation"

	// LabelManagedByMachineSetNodeController is set on the MachineSetNode resources which were dynamically created
	// for a MachineSet which is using machine classes.
	// It means that the MachineSetNode can be updated/removed by the controller too.
	// tsgen:LabelManagedByMachineSetNodeController
	LabelManagedByMachineSetNodeController = SystemLabelPrefix + "managed-by-machine-set-node-controller"

	// LabelIsManagedByStaticInfraProvider is set on the machines managed by static infra providers.
	// tsgen:LabelIsManagedByStaticInfraProvider
	LabelIsManagedByStaticInfraProvider = SystemLabelPrefix + "is-managed-by-static-infra-provider"

	// LabelMachinePendingAccept is added to the InfraMachine and is used to filter out the machines which are pending acceptance.
	// tsgen:LabelMachinePendingAccept
	LabelMachinePendingAccept = SystemLabelPrefix + "accept-pending"

	// InfraProviderLabelPrefix is the prefix of all labels which are managed by the infra providers.
	// tsgen:InfraProviderLabelPrefix
	InfraProviderLabelPrefix = SystemLabelPrefix + "infra-provider"

	// InfraProviderLabelPrefixFormat is the prefix of all labels which are managed by the infra providers.
	InfraProviderLabelPrefixFormat = InfraProviderLabelPrefix + "/%s/"

	// LabelClusterTaintedByImporting is added to the ClusterStatus and is used to relay that the cluster secrets are sourced from ImportedClusterSecrets.
	// tsgen:LabelClusterTaintedByImporting
	LabelClusterTaintedByImporting = SystemLabelPrefix + "tainted-by-importing"

	// LabelClusterTaintedByExporting is added to the ClusterStatus and is used to relay that admin Talos config has been generated using ClusterSecrets.
	// tsgen:LabelClusterTaintedByExporting
	LabelClusterTaintedByExporting = SystemLabelPrefix + "tainted-by-exporting"

	// LabelClusterTaintedByBreakGlass is added to the ClusterStatus and is used to signal that Talos or Kubernetes configs are no longer under full control of Omni
	// as break-glass configs that bypass Omni were generated.
	// tsgen:LabelClusterTaintedByBreakGlass
	LabelClusterTaintedByBreakGlass = SystemLabelPrefix + "tainted-by-break-glass"

	// LabelEnterprise is set if the machine runs Talos Enterprise.
	// tsgen:LabelEnterprise
	LabelEnterprise = SystemLabelPrefix + "enterprise"

	// LabelDefaultVersion is set on the TalosVersion and the KubernetesVersion that Omni uses as its default.
	LabelDefaultVersion = SystemLabelPrefix + "default-version"
)

const (
	// LabelSuffixPlatform is the suffix of the platform label.
	LabelSuffixPlatform = "platform"
	// LabelSuffixArch is the suffix of the arch label.
	LabelSuffixArch = "arch"
	// LabelSuffixHostname is the suffix of the hostname label.
	LabelSuffixHostname = "hostname"
	// LabelSuffixCluster is the suffix of the cluster label.
	LabelSuffixCluster = "cluster"
)

const (
	// MachineStatus labels.

	// MachineStatusLabelConnected is set if the machine is connected.
	// tsgen:MachineStatusLabelConnected
	MachineStatusLabelConnected = SystemLabelPrefix + "connected"

	// MachineStatusLabelReadyToUse is set if the machine is connected or is disconnected and powered off by the bare metal provider.
	// tsgen:MachineStatusLabelReadyToUse
	MachineStatusLabelReadyToUse = SystemLabelPrefix + "ready-to-use"

	// MachineStatusLabelDisconnected is set if the machine is disconnected.
	// tsgen:MachineStatusLabelDisconnected
	MachineStatusLabelDisconnected = SystemLabelPrefix + "disconnected"

	// MachineStatusLabelInvalidState is set if Omni can access Talos apid, but has no access.
	// tsgen:MachineStatusLabelInvalidState
	MachineStatusLabelInvalidState = SystemLabelPrefix + "invalid-state"

	// MachineStatusLabelReportingEvents is set if the machine is reporting events.
	// tsgen:MachineStatusLabelReportingEvents
	MachineStatusLabelReportingEvents = SystemLabelPrefix + "reporting-events"

	// MachineStatusLabelAvailable is set if the machine is available to be added to a cluster.
	// tsgen:MachineStatusLabelAvailable
	MachineStatusLabelAvailable = SystemLabelPrefix + "available"

	// MachineStatusLabelArch describes the machine architecture.
	// tsgen:MachineStatusLabelArch
	MachineStatusLabelArch = SystemLabelPrefix + LabelSuffixArch

	// MachineStatusLabelCPU describes the machine CPU.
	// tsgen:MachineStatusLabelCPU
	MachineStatusLabelCPU = SystemLabelPrefix + "cpu"

	// MachineStatusLabelCores describes the number of machine cores.
	// tsgen:MachineStatusLabelCores
	MachineStatusLabelCores = SystemLabelPrefix + "cores"

	// MachineStatusLabelMem describes the total memory available on the machine.
	// tsgen:MachineStatusLabelMem
	MachineStatusLabelMem = SystemLabelPrefix + "mem"

	// MachineStatusLabelStorage describes the total storage capacity of the machine.
	// tsgen:MachineStatusLabelStorage
	MachineStatusLabelStorage = SystemLabelPrefix + "storage"

	// MachineStatusLabelNet describes the machine network adapters speed.
	// tsgen:MachineStatusLabelNet
	MachineStatusLabelNet = SystemLabelPrefix + "net"

	// MachineStatusLabelPlatform describes the machine platform.
	// tsgen:MachineStatusLabelPlatform
	MachineStatusLabelPlatform = SystemLabelPrefix + LabelSuffixPlatform

	// MachineStatusLabelRegion describes the machine region (for machines running in the clouds).
	// tsgen:MachineStatusLabelRegion
	MachineStatusLabelRegion = SystemLabelPrefix + "region"

	// MachineStatusLabelZone describes the machine zone (for machines running in the clouds).
	// tsgen:MachineStatusLabelZone
	MachineStatusLabelZone = SystemLabelPrefix + "zone"

	// MachineStatusLabelInstance describes the machine instance type (for machines running in the clouds).
	// tsgen:MachineStatusLabelInstance
	MachineStatusLabelInstance = SystemLabelPrefix + "instance"

	// MachineStatusLabelTalosVersion describes the machine talos version.
	// tsgen:MachineStatusLabelTalosVersion
	MachineStatusLabelTalosVersion = SystemLabelPrefix + "talos-version"

	// MachineStatusLabelFIPS is set if the machine runs Talos in FIPS mode, with the value "enabled" or "strict".
	// tsgen:MachineStatusLabelFIPS
	MachineStatusLabelFIPS = SystemLabelPrefix + "fips"

	// MachineStatusLabelInstalled means that Talos is installed on the machine.
	// tsgen:MachineStatusLabelInstalled
	MachineStatusLabelInstalled = SystemLabelPrefix + "installed"

	// MachineUUID is set on the PendingMachine resource.
	MachineUUID = SystemLabelPrefix + "machine-uuid"
)

const (
	// ClusterMachineStatus labels.

	// ClusterMachineStatusLabelNodeName is set to the node name.
	// tsgen:ClusterMachineStatusLabelNodeName
	ClusterMachineStatusLabelNodeName = SystemLabelPrefix + "node-name"
)

const (
	// Machine labels.

	// MachineAddressLabel is used for faster lookup of the machine by address.
	MachineAddressLabel = SystemLabelPrefix + "address"
)

const (
	// MachineExtensions labels.

	// ExtensionsConfigurationLabel names the ExtensionsConfiguration resource
	// which currently applies to the machine of the MachineExtensions resource.
	// tsgen:ExtensionsConfigurationLabel
	ExtensionsConfigurationLabel = SystemLabelPrefix + "root-configuration"
)

const (
	// ClusterMachineRequestStatus labels.

	// LabelMachineRequestInUse is set on the ClusterMachineRequestStatus to indicate that the MachineRequest
	// has a corresponding ClusterMachineStatus created for it.
	// It is a signal to the UI to stop showing the ClusterMachineRequestStatus in the UI as it will be replaced
	// by the ClusterMachineStatus.
	// tsgen:LabelMachineRequestInUse
	LabelMachineRequestInUse = SystemLabelPrefix + "machine-request-in-use"
)

// The caps below bound the metadata a resource may carry. They are enforced by the Omni state
// layer on every resource, and by anything which produces labels before they reach it, so that a
// label is rejected where it is set instead of where it lands.
const (
	// MaxLabelKeyLength caps the byte length of a label key.
	MaxLabelKeyLength = 1024

	// MaxLabelValueLength caps the byte length of a label value.
	MaxLabelValueLength = 16 * 1024

	// MaxAnnotationKeyLength caps the byte length of an annotation key.
	MaxAnnotationKeyLength = MaxLabelKeyLength

	// MaxAnnotationValueLength caps the byte length of an annotation value.
	MaxAnnotationValueLength = MaxLabelValueLength
)

// ValidateLabel checks a single label key and value against the limits Omni enforces on resources.
func ValidateLabel(key, value string) error {
	return validateMetadataEntry("label", key, value, MaxLabelKeyLength, MaxLabelValueLength)
}

// ValidateAnnotation is ValidateLabel for annotations, differing only in the wording of the errors.
func ValidateAnnotation(key, value string) error {
	return validateMetadataEntry("annotation", key, value, MaxAnnotationKeyLength, MaxAnnotationValueLength)
}

// validateMetadataEntry carries the rule shared by the labels and the annotations; kind names the
// entry in the errors.
func validateMetadataEntry(kind, key, value string, maxKey, maxValue int) error {
	if key == "" {
		return fmt.Errorf("%s key must not be empty", kind)
	}

	if len(key) > maxKey {
		return fmt.Errorf("%s key is too long: %d bytes (max %d)", kind, len(key), maxKey)
	}

	if strings.ContainsFunc(key, unicode.IsControl) {
		return fmt.Errorf("%s key %q must not contain control characters", kind, key)
	}

	if len(value) > maxValue {
		return fmt.Errorf("%s value for key %q is too long: %d bytes (max %d)", kind, key, len(value), maxValue)
	}

	if strings.ContainsFunc(value, unicode.IsControl) {
		return fmt.Errorf("%s value for key %q must not contain control characters", kind, key)
	}

	return nil
}
