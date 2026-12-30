// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at http://mozilla.org/MPL/2.0/.

package omni

const (
	// MachineLocked locks any updates on a machine set node.
	// tsgen:MachineLocked
	MachineLocked = SystemLabelPrefix + "locked"

	// UpdateLocked machine is locked and has pending update.
	// tsgen:UpdateLocked
	UpdateLocked = SystemLabelPrefix + "locked-update"

	// ResourceManagedByClusterTemplates is an annotation which indicates that a resource is managed by cluster templates.
	// tsgen:ResourceManagedByClusterTemplates
	ResourceManagedByClusterTemplates = SystemLabelPrefix + "managed-by-cluster-templates"

	// ResourceManagedByGitopsTools is an annotation which indicates that a resource is managed by GitOps.
	// tsgen:ResourceManagedByGitopsTools
	ResourceManagedByGitopsTools = SystemLabelPrefix + "managed-by-gitops-tools"

	// ConfigPatchName human readable patch name.
	// tsgen:ConfigPatchName
	ConfigPatchName = "name"

	// ConfigPatchDescription human readable patch description.
	// tsgen:ConfigPatchDescription
	ConfigPatchDescription = "description"

	// KubernetesManifestName is the human readable manifest name.
	// tsgen:KubernetesManifestName
	KubernetesManifestName = "name"

	// PreserveDiskQuotaSupport marks the cluster machine to alter the config generation for it.
	// It forces the config patch that enables diskQuotaSupport feature.
	PreserveDiskQuotaSupport = SystemLabelPrefix + "preserve-disk-quota-support"

	// PreserveApidCheckExtKeyUsage marks the cluster machine to alter the config generation for it.
	// It forces the config patch that enables apidCheckExtkeyUsage feature.
	PreserveApidCheckExtKeyUsage = SystemLabelPrefix + "preserve-apid-check-ext-key-usage"

	// CreatedWithUniqueToken is set on the link resource when it was created with the provision request
	// that has node unique token set.
	CreatedWithUniqueToken = SystemLabelPrefix + "created-with-unique-token"

	// ClusterLocked locks any updates on a cluster.
	// tsgen:ClusterLocked
	ClusterLocked = SystemLabelPrefix + "cluster-locked"

	// VersionContract is set on the config patches Omni generates, and records the version contract they were generated with.
	VersionContract = SystemLabelPrefix + "version-contract"

	// ClusterImportIsInProgress indicates that the cluster import process is in progress.
	// This annotation is temporarily set on the cluster during initial import to allow resource creation that's normally blocked by ClusterLocked.
	// tsgen:ClusterImportIsInProgress
	ClusterImportIsInProgress = SystemLabelPrefix + "cluster-import-is-in-progress"

	// ClusterImportInitialTalosVersion is the Talos version the imported cluster was created with.
	//
	// It is used only while ClusterImportIsInProgress is set.
	// tsgen:ClusterImportInitialTalosVersion
	ClusterImportInitialTalosVersion = SystemLabelPrefix + "cluster-import-initial-talos-version"

	// ClusterImportInitialKubernetesVersion is the Kubernetes version the imported cluster was created with.
	//
	// It is used only while ClusterImportIsInProgress is set.
	// tsgen:ClusterImportInitialKubernetesVersion
	ClusterImportInitialKubernetesVersion = SystemLabelPrefix + "cluster-import-initial-kubernetes-version"

	// KernelArgsInitialized indicates that KernelArgs resource has been initialized for the machine.
	//
	// This annotation is set on MachineStatus resource.
	//
	// tsgen:KernelArgsInitialized
	KernelArgsInitialized = SystemLabelPrefix + "kernel-args-initialized"

	// PlatformTagLabelsInitialized indicates that user labels have been initialized from PlatformMetadata tags.
	//
	// This annotation is set on MachineStatus resource.
	//
	// tsgen:PlatformTagLabelsInitialized
	PlatformTagLabelsInitialized = SystemLabelPrefix + "platform-tag-labels-initialized"

	// TaintedByBreakGlassTimestamp is set on the ClusterStatus when it was tainted by break glass.
	// The presence of the taint is determined by the label LabelClusterTaintedByBreakGlass on the ClusterStatus resource.
	TaintedByBreakGlassTimestamp = SystemLabelPrefix + "tainted-by-break-glass-timestamp"

	// RotateTalosCAVersion is the version of RotateTalosCA resource.
	// This annotation is set on the ClusterSecretsRotationStatus resource when CA rotation is initiated.
	RotateTalosCAVersion = SystemLabelPrefix + "rotate-talos-ca-version"

	// RotateTalosCATimestamp indicates the time when CA rotation was completed.
	// This annotation is set on the ClusterSecrets resource.
	RotateTalosCATimestamp = SystemLabelPrefix + "rotate-talos-ca-timestamp"

	// SecretRotationVersion is the version of a SecretRotation resource. It's used to determine whether ClusterSecrets need to be updated for rotation.
	// This annotation is set on the ClusterSecrets resource.
	SecretRotationVersion = SystemLabelPrefix + "secret-rotation-version"

	// RotateKubernetesCAVersion is the version of RotateKubernetesCA resource.
	// This annotation is set on the ClusterSecretsRotationStatus resource when Kubernetes CA rotation is initiated.
	RotateKubernetesCAVersion = SystemLabelPrefix + "rotate-kubernetes-ca-version"

	// RotateKubernetesCATimestamp indicates the time when CA rotation was completed.
	// This annotation is set on the ClusterSecrets resource.
	RotateKubernetesCATimestamp = SystemLabelPrefix + "rotate-kubernetes-ca-timestamp"

	// RotateJoinToken requests join token rotation on an infra.Provider. Set a fresh, nonempty value
	// (such as a UUID) for each rotation. ProviderJoinConfig records the last applied value.
	RotateJoinToken = SystemLabelPrefix + "rotate-join-token"

	// RotateEtcdCAVersion is the version of RotateEtcdCA resource.
	// This annotation is set on the ClusterSecretsRotationStatus resource when etcd CA rotation is initiated.
	RotateEtcdCAVersion = SystemLabelPrefix + "rotate-etcd-ca-version"

	// RotateEtcdCATimestamp indicates the time when CA rotation was completed.
	// This annotation is set on the ClusterSecrets resource.
	RotateEtcdCATimestamp = SystemLabelPrefix + "rotate-etcd-ca-timestamp"

	// KubernetesManifestOwner is added to the kubernetes resources which are created by a KubernetesManifest resource.
	KubernetesManifestOwner = SystemLabelPrefix + "owned-by-kubernetes-manifest"

	// KubernetesNodeAuditSkip is an annotation set on a Kubernetes node object to request exemption from Omni's node audit.
	// When present (with any value) and ClusterSpec.Features.EnableNodeAuditSkip is enabled for the cluster, the node will
	// not be deleted by the KubernetesNodeAuditController even if it has no corresponding ClusterMachine.
	// Use this for virtual nodes such as those created by VirtualKubelet.
	KubernetesNodeAuditSkip = SystemLabelPrefix + "node-audit-skip"

	// KubernetesNodeCordoned is set on a Kubernetes node cordoned by Omni before a reboot.
	// Omni uncordons only the nodes carrying it, so that a cordon set by someone else survives the reboot.
	KubernetesNodeCordoned = SystemLabelPrefix + "cordoned"
)
