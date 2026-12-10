// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at http://mozilla.org/MPL/2.0/.

// Package constants contains global backend constants.
package constants

import "time"

// SecureBoot defines query parameter for enabling secure boot for the generated image.
// tsgen:SecureBoot
const SecureBoot = "secureboot"

// DefaultTalosVersion is pre-selected in the UI, default image and used in the integration tests.
// tsgen:DefaultTalosVersion
const DefaultTalosVersion = "1.15.0-rc.0"

// MinTalosVersion allowed to be used when creating the cluster.
// tsgen:MinTalosVersion
const MinTalosVersion = "1.10.0"

// TalosVersionFloor is the lowest Talos version which can connect to Omni when disconnecting below the floor is on.
const TalosVersionFloor = "1.6.0"

// LatestSupportedTalosVersion is the highest Talos release Omni officially supports as an upgrade target.
// tsgen:LatestSupportedTalosVersion
const LatestSupportedTalosVersion = "1.15"

// TalosEnterpriseVersionName is the version name reported by Talos Enterprise builds.
const TalosEnterpriseVersionName = "Talos Enterprise"

const (
	// ImageFactoryBaseURL is the default Image Factory base URL.
	ImageFactoryBaseURL = "https://factory.talos.dev"

	// KubernetesRegistry is the default kubernetes repository URL.
	KubernetesRegistry = "ghcr.io/siderolabs/kubelet"
)

const (
	// PatchBaseWeightCluster is the base weight for cluster patches.
	// tsgen:PatchBaseWeightCluster
	PatchBaseWeightCluster = 200
	// PatchBaseWeightMachineSet is the base weight for machine set patches.
	// tsgen:PatchBaseWeightMachineSet
	PatchBaseWeightMachineSet = 400
	// PatchBaseWeightClusterMachine is the base weight for cluster machine patches.
	// tsgen:PatchBaseWeightClusterMachine
	PatchBaseWeightClusterMachine = 400
)

const (
	// DefaultAccessGroup specifies the default Kubernetes group asserted in the token claims if the user has modify access to the clusters.
	//
	// If not, the user will only have the groups specified in the ACLs (AccessPolicies) in the token claims (will be empty if there is no matching ACL).
	DefaultAccessGroup = "system:masters"

	// KeyCodeRedirectURL is the OIDC redirect URL of the keycode authentication method, where the user copies the code from the browser.
	KeyCodeRedirectURL = "urn:ietf:wg:oauth:2.0:oob"
)

// GRPCMaxMessageSize is the maximum message size for gRPC server.
const GRPCMaxMessageSize = 32 * 1024 * 1024

// DisableValidation force disable resource validation on the Omni runtime for a particular resource (only for debug build).
const DisableValidation = "disable-validation"

const (
	// EncryptionPatchPrefix is the prefix of the encryption config patch.
	EncryptionPatchPrefix = "950"
)

const (
	// EncryptionConfigName human-readable encryption config patch name annotation.
	EncryptionConfigName = "disk encryption config"

	// EncryptionConfigDescription description of the encryption config patch.
	EncryptionConfigDescription = "Makes machine encrypt disks using Omni as a KMS server"
)

// CertificateValidityTime is the default validity time for certificates.
const CertificateValidityTime = time.Hour * 24 * 365 // 1 year

// KubernetesAdminCertCommonName is the common name of the Kubernetes admin certificate.
const KubernetesAdminCertCommonName = "omni:admin"

// InfraProviderMetadataKey is the id of the key which is set by the infrastructure provider when it establishes client connection
// to the Omni instance.
const InfraProviderMetadataKey = "providerID"

// CompressionThresholdBytes is the minimum marshaled size of the data to be considered for compression.
const CompressionThresholdBytes = 2048

// MaxDecompressedSize is the maximum uncompressed size accepted when decompressing resource specs.
const MaxDecompressedSize = 64 * 1024 * 1024

// InfraProviderHealthCheckInterval is the default interval of the infra provider health checks.
const InfraProviderHealthCheckInterval = 30 * time.Second
