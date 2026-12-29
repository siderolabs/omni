// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at http://mozilla.org/MPL/2.0/.

package models

import (
	"fmt"
	"strings"
	"time"

	"github.com/cosi-project/runtime/pkg/resource"
	"github.com/hashicorp/go-multierror"
	"github.com/siderolabs/gen/pair"
	"github.com/siderolabs/talos/pkg/machinery/config"
	"google.golang.org/protobuf/types/known/durationpb"

	"github.com/siderolabs/omni/client/api/omni/specs"
	"github.com/siderolabs/omni/client/pkg/constants"
	"github.com/siderolabs/omni/client/pkg/omni/resources/omni"
)

// KindCluster is Cluster model kind.
const KindCluster = "Cluster"

// Cluster is a top-level template object.
type Cluster struct { //nolint:govet
	Meta `yaml:",inline"`

	// SystemExtensions are the system extensions to install on the machines of the cluster.
	SystemExtensions OptionalList `yaml:"systemExtensions,omitempty"`

	// Name is the name of the cluster.
	Name string `yaml:"name"`

	// Descriptors are the user descriptors to apply to the cluster.
	Descriptors Descriptors `yaml:",inline"`

	// Kubernetes settings.
	Kubernetes KubernetesCluster `yaml:"kubernetes"`

	// Talos settings.
	Talos TalosCluster `yaml:"talos"`

	// Features settings.
	Features Features `yaml:"features,omitempty"`

	// SecretsOptions describes how the cluster secrets are generated.
	SecretsOptions SecretsOptions `yaml:"secretsOptions,omitempty"`

	// Cluster-wide patches.
	Patches PatchList `yaml:"patches,omitempty"`

	// KernelArgs are the additional kernel arguments.
	KernelArgs OptionalList `yaml:"kernelArgs,omitempty"`

	// Locked locks the cluster, so no config updates, upgrades and downgrades will be performed on its machines.
	Locked bool `yaml:"locked,omitempty"`
}

// Features defines cluster-wide features.
type Features struct { //nolint:govet // field order matches the serialized YAML, do not reorder for alignment
	// DiskEncryption enables KMS encryption.
	DiskEncryption bool `yaml:"diskEncryption,omitempty"`
	// EnableWorkloadProxy enables workload proxy.
	EnableWorkloadProxy bool `yaml:"enableWorkloadProxy,omitempty"`
	// UseEmbeddedDiscoveryService enables the use of embedded discovery service.
	UseEmbeddedDiscoveryService bool `yaml:"useEmbeddedDiscoveryService,omitempty"`
	// DisablePublicDiscoveryService turns the public discovery service off. It is on by default (unset or false),
	// and can only be turned off for clusters on version contract 1.14+.
	DisablePublicDiscoveryService *bool `yaml:"disablePublicDiscoveryService,omitempty"`
	// EnableNodeAuditSkip allows the omni.sidero.dev/node-audit-skip annotation on Kubernetes nodes
	// to exempt them from the Kubernetes node audit.
	EnableNodeAuditSkip bool `yaml:"enableNodeAuditSkip,omitempty"`
	// BackupConfiguration contains backup configuration settings.
	BackupConfiguration BackupConfiguration `yaml:"backupConfiguration,omitempty"`
	// OmniAPIAccess lets the workloads of the cluster access the Omni API with the cluster service accounts.
	// Turning it off, or removing it, deletes all ServiceAccount.omni.sidero.dev resources in the cluster,
	// unless it has autoscaled machine sets.
	OmniAPIAccess *OmniAPIAccess `yaml:"omniAPIAccess,omitempty"`
}

// OmniAPIAccess lets the workloads of the cluster request Omni service accounts with the ServiceAccount.omni.sidero.dev
// resources. Omni binds the roles of a service account only to the cluster.
type OmniAPIAccess struct { //nolint:govet // field order matches the serialized YAML, do not reorder for alignment
	// Enabled turns the Omni API access on.
	Enabled bool `yaml:"enabled"`
	// AllowedNamespaces are the namespaces where the service accounts can be requested.
	AllowedNamespaces []string `yaml:"allowedNamespaces,omitempty"`
	// AllowedRoles are the roles the service accounts can get.
	AllowedRoles []string `yaml:"allowedRoles,omitempty"`
}

// SecretsOptions describes how the cluster secrets are generated.
type SecretsOptions struct {
	// TalosCAPostQuantum prefers a post-quantum (ML-DSA) Talos CA, it requires Talos 1.15 or newer.
	// It applies when the cluster secrets are generated, and to the Talos CA rotations which don't choose a key type.
	TalosCAPostQuantum bool `yaml:"talosCAPostQuantum,omitempty"`
}

// BackupConfiguration contains backup configuration settings.
type BackupConfiguration struct {
	// Interval configures intervals between backups. If set to 0, etcd backups for this cluster are disabled.
	Interval time.Duration `yaml:"interval,omitempty"`
}

// KubernetesCluster is a Kubernetes cluster settings.
type KubernetesCluster struct {
	// Version is the Kubernetes version.
	Version string `yaml:"version"`
	// Manifests allow defining Kubernetes manifests to be applied to the deployed Omni cluster.
	Manifests KubernetesManifestsList `yaml:"manifests,omitempty"`
	// Healthchecks are advanced healthcheck definitions deployed into the cluster.
	Healthchecks KubernetesHealthCheckList `yaml:"healthchecks,omitempty"`
}

// TalosCluster is a Talos cluster settings.
type TalosCluster struct {
	// Version is the Talos version.
	Version string `yaml:"version"`
	// ConfigContract is the Talos config contract (a Talos minor, e.g. "v1.14") the configs of the cluster are generated with.
	// Empty means the initial config contract of the cluster.
	ConfigContract string `yaml:"configContract,omitempty"`
}

func (talos TalosCluster) Validate() error {
	if talos.ConfigContract == "" {
		return nil
	}

	contract, err := config.ParseContractFromVersion(talos.ConfigContract)
	if err != nil {
		return fmt.Errorf("invalid Talos config contract %q: %w", talos.ConfigContract, err)
	}

	if contract.String() != talos.ConfigContract {
		return fmt.Errorf("invalid Talos config contract %q: it must be a Talos minor, e.g. %q", talos.ConfigContract, config.TalosVersion1_14)
	}

	talosContract, err := config.ParseContractFromVersion(talos.Version)
	if err != nil {
		return fmt.Errorf("invalid Talos version %q: %w", talos.Version, err)
	}

	if contract.Greater(talosContract) {
		return fmt.Errorf("the Talos config contract %q cannot be newer than the Talos version %q", talos.ConfigContract, talos.Version)
	}

	return nil
}

// Validate the model.
func (cluster *Cluster) Validate(opts ValidateOptions) error {
	var multiErr error

	validator := omni.ClusterValidator{
		ID:                                cluster.Name,
		KubernetesVersion:                 cluster.Kubernetes.Version,
		TalosVersion:                      cluster.Talos.Version,
		EncryptionEnabled:                 cluster.Features.DiskEncryption,
		RequireVPrefixOnTalosVersionCheck: true,
	}

	if err := validator.Validate(); err != nil {
		multiErr = multierror.Append(multiErr, err)
	}

	if err := cluster.Talos.Validate(); err != nil {
		multiErr = multierror.Append(multiErr, err)
	}

	if err := cluster.Descriptors.Validate(); err != nil {
		multiErr = multierror.Append(multiErr, err)
	}

	if err := cluster.Patches.Validate(opts); err != nil {
		multiErr = multierror.Append(multiErr, err)
	}

	if err := cluster.Kubernetes.Manifests.Validate(opts); err != nil {
		multiErr = multierror.Append(multiErr, err)
	}

	if err := cluster.Kubernetes.Healthchecks.Validate(opts); err != nil {
		multiErr = multierror.Append(multiErr, err)
	}

	if multiErr != nil {
		return fmt.Errorf("error validating cluster %q: %w", cluster.Name, multiErr)
	}

	return nil
}

// Translate into Omni resources.
func (cluster *Cluster) Translate(ctx TranslateContext) ([]resource.Resource, error) {
	clusterResource := omni.NewCluster(cluster.Name)

	clusterResource.Metadata().Annotations().Set(omni.ResourceManagedByClusterTemplates, "")

	cluster.Descriptors.Apply(clusterResource)

	if cluster.Locked {
		clusterResource.Metadata().Annotations().Set(omni.ClusterLocked, "")
	}

	clusterResource.TypedSpec().Value.Features = &specs.ClusterSpec_Features{
		EnableWorkloadProxy:           cluster.Features.EnableWorkloadProxy,
		UseEmbeddedDiscoveryService:   cluster.Features.UseEmbeddedDiscoveryService,
		DisablePublicDiscoveryService: cluster.Features.DisablePublicDiscoveryService != nil && *cluster.Features.DisablePublicDiscoveryService,
		EnableNodeAuditSkip:           cluster.Features.EnableNodeAuditSkip,
	}

	if access := cluster.Features.OmniAPIAccess; access != nil {
		clusterResource.TypedSpec().Value.Features.OmniApiAccess = &specs.ClusterSpec_OmniAPIAccess{
			Enabled:           access.Enabled,
			AllowedNamespaces: access.AllowedNamespaces,
			AllowedRoles:      access.AllowedRoles,
		}
	}

	if cluster.SecretsOptions.TalosCAPostQuantum {
		clusterResource.TypedSpec().Value.SecretsOptions = &specs.SecretsOptions{TalosCaPostQuantum: true}
	}

	clusterResource.TypedSpec().Value.KubernetesVersion = strings.TrimLeft(cluster.Kubernetes.Version, "v")
	clusterResource.TypedSpec().Value.TalosVersion = strings.TrimLeft(cluster.Talos.Version, "v")

	patches, err := cluster.Patches.Translate(ctx, fmt.Sprintf("cluster-%s", cluster.Name), constants.PatchBaseWeightCluster, pair.MakePair(omni.LabelCluster, cluster.Name))
	if err != nil {
		return nil, err
	}

	manifests, err := cluster.Kubernetes.Manifests.Translate(
		ctx, fmt.Sprintf("cluster-%s", cluster.Name),
		pair.MakePair(omni.LabelCluster, cluster.Name),
	)
	if err != nil {
		return nil, err
	}

	if clusterResource.TypedSpec().Value.Features == nil {
		clusterResource.TypedSpec().Value.Features = &specs.ClusterSpec_Features{}
	}

	clusterResource.TypedSpec().Value.Features.DiskEncryption = cluster.Features.DiskEncryption

	if interval := cluster.Features.BackupConfiguration.Interval; interval > 0 {
		clusterResource.TypedSpec().Value.BackupConfiguration = &specs.EtcdBackupConf{Interval: durationpb.New(interval), Enabled: true}
	}

	healthchecks, err := cluster.Kubernetes.Healthchecks.Translate(
		ctx,
		fmt.Sprintf("cluster-%s", cluster.Name),
		pair.MakePair(omni.LabelCluster, cluster.Name),
	)
	if err != nil {
		return nil, err
	}

	var resourceList []resource.Resource

	// before the cluster, so that applying the rendered template in order creates the cluster with it
	if cluster.Talos.ConfigContract != "" {
		versionContract := omni.NewClusterConfigVersionContract(cluster.Name)
		versionContract.TypedSpec().Value.Version = cluster.Talos.ConfigContract

		resourceList = append(resourceList, versionContract)
	}

	resourceList = append(resourceList, clusterResource)
	resourceList = append(resourceList, patches...)
	resourceList = append(resourceList, manifests...)
	resourceList = append(resourceList, healthchecks...)

	schematicConfigurations := translateExtensions(
		cluster.SystemExtensions,
		ctx,
		cluster.Name,
	)

	return append(resourceList, schematicConfigurations...), nil
}

func init() {
	register[Cluster](KindCluster)
}

func joinErrors(err error, errs ...error) error {
	for _, e := range errs {
		if e != nil {
			err = multierror.Append(err, e)
		}
	}

	return err
}
