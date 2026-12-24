// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package omni

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/cosi-project/runtime/pkg/controller"
	"github.com/cosi-project/runtime/pkg/controller/generic/qtransform"
	"github.com/cosi-project/runtime/pkg/resource"
	"github.com/cosi-project/runtime/pkg/safe"
	"github.com/cosi-project/runtime/pkg/state"
	"github.com/siderolabs/crypto/x509"
	"github.com/siderolabs/gen/xerrors"
	"github.com/siderolabs/talos/pkg/machinery/config"
	documentconfig "github.com/siderolabs/talos/pkg/machinery/config/config"
	"github.com/siderolabs/talos/pkg/machinery/config/configloader"
	"github.com/siderolabs/talos/pkg/machinery/config/configpatcher"
	"github.com/siderolabs/talos/pkg/machinery/config/container"
	"github.com/siderolabs/talos/pkg/machinery/config/encoder"
	"github.com/siderolabs/talos/pkg/machinery/config/generate"
	"github.com/siderolabs/talos/pkg/machinery/config/generate/rotatepatcher"
	machineapi "github.com/siderolabs/talos/pkg/machinery/config/machine"
	"github.com/siderolabs/talos/pkg/machinery/config/types/k8s"
	"github.com/siderolabs/talos/pkg/machinery/config/types/v1alpha1"
	"github.com/siderolabs/talos/pkg/machinery/imager/quirks"
	talosrole "github.com/siderolabs/talos/pkg/machinery/role"
	"go.uber.org/zap"

	"github.com/siderolabs/omni/client/api/omni/specs"
	"github.com/siderolabs/omni/client/pkg/machineconfig"
	"github.com/siderolabs/omni/client/pkg/omni/resources"
	"github.com/siderolabs/omni/client/pkg/omni/resources/omni"
	"github.com/siderolabs/omni/client/pkg/omni/resources/siderolink"
	"github.com/siderolabs/omni/internal/backend/installimage"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/helpers"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/omni/installdisk"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/omni/internal/imagefactoryauth"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/omni/internal/mappers"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/uncached"
	omnicfg "github.com/siderolabs/omni/internal/pkg/config"
)

// ClusterMachineConfigControllerName is the name of the ClusterMachineConfigController.
const ClusterMachineConfigControllerName = "ClusterMachineConfigController"

// ClusterMachineConfigController manages machine configurations for each ClusterMachine.
//
// ClusterMachineConfigController generates machine configuration for each created machine.
type ClusterMachineConfigController = qtransform.QController[*omni.ClusterMachine, *omni.ClusterMachineConfig]

// NewClusterMachineConfigController initializes ClusterMachineConfigController.
func NewClusterMachineConfigController(registryMirrors []string, registries omnicfg.Registries) *ClusterMachineConfigController {
	return qtransform.NewQController(
		qtransform.Settings[*omni.ClusterMachine, *omni.ClusterMachineConfig]{
			Name: ClusterMachineConfigControllerName,
			MapMetadataFunc: func(clusterMachine *omni.ClusterMachine) *omni.ClusterMachineConfig {
				return omni.NewClusterMachineConfig(clusterMachine.Metadata().ID())
			},
			UnmapMetadataFunc: func(machineConfig *omni.ClusterMachineConfig) *omni.ClusterMachine {
				return omni.NewClusterMachine(machineConfig.Metadata().ID())
			},
			TransformFunc: func(ctx context.Context, r controller.Reader, logger *zap.Logger, clusterMachine *omni.ClusterMachine, machineConfig *omni.ClusterMachineConfig) error {
				return reconcileClusterMachineConfig(ctx, r, logger, clusterMachine, machineConfig, registryMirrors, registries)
			},
		},
		qtransform.WithExtraMappedInput[*omni.ClusterMachineConfigPatches](
			qtransform.MapperSameID[*omni.ClusterMachine](),
		),
		qtransform.WithExtraMappedInput[*omni.MachineSetNode](
			qtransform.MapperSameID[*omni.ClusterMachine](),
		),
		qtransform.WithExtraMappedInput[*omni.MachineConfigGenOptions](
			qtransform.MapperSameID[*omni.ClusterMachine](),
		),
		qtransform.WithExtraMappedInput[*omni.ClusterMachineTalosVersion](
			qtransform.MapperSameID[*omni.ClusterMachine](),
		),
		qtransform.WithExtraMappedInput[*omni.MachineInstallDiskStatus](
			qtransform.MapperSameID[*omni.ClusterMachine](),
		),
		qtransform.WithExtraMappedInput[*omni.MachineInstallDiskConfig](
			qtransform.MapperSameID[*omni.ClusterMachine](),
		),
		qtransform.WithExtraMappedInput[*omni.Cluster](
			mappers.MapClusterResourceToLabeledResources[*omni.ClusterMachine](),
		),
		qtransform.WithExtraMappedInput[*omni.ClusterMachineSecrets](
			qtransform.MapperSameID[*omni.ClusterMachine](),
		),
		qtransform.WithExtraMappedInput[*omni.ClusterConfigVersion](
			mappers.MapClusterResourceToLabeledResources[*omni.ClusterMachine](),
		),
		qtransform.WithExtraMappedInput[*omni.LoadBalancerConfig](
			mappers.MapClusterResourceToLabeledResources[*omni.ClusterMachine](),
		),
		qtransform.WithExtraMappedInput[*siderolink.MachineJoinConfig](
			qtransform.MapperSameID[*omni.ClusterMachine](),
		),
		qtransform.WithExtraMappedInput[*omni.ImageFactoryAuth](
			func(ctx context.Context, _ *zap.Logger, r controller.QRuntime, _ controller.ReducedResourceMetadata) ([]resource.Pointer, error) {
				clusterMachines, err := safe.ReaderListAll[*omni.ClusterMachine](ctx, r)
				if err != nil {
					return nil, err
				}

				return slices.Collect(clusterMachines.Pointers()), nil
			},
		),
		qtransform.WithConcurrency(2),
	)
}

// getResolvedInstallDisk returns the install disk of the machine, checked to be in sync with the
// current install disk selection. When the install disk resolution is stale, the reconcile is
// skipped, and it runs again when the resolution catches up.
//
// The selection is read without the cache, as installdisk.GetResolved requires. Note that the
// MachineInstallDiskConfig input declaration on this controller is required for that read, since
// controllers can only read their declared inputs. It is not there only to trigger the controller
// on selection edits.
//
// Running this check at config generation time keeps everything downstream simple. The checked disk is
// recorded on the ClusterMachineConfig next to the config data, so the consumers (e.g., the
// install logic) use the disk recorded on the exact config version they work on, and need no
// checks of their own.
func getResolvedInstallDisk(ctx context.Context, r controller.Reader, machineID resource.ID, installDiskStatus *omni.MachineInstallDiskStatus) (string, error) {
	installDiskConfig, err := safe.ReaderGetByID[*omni.MachineInstallDiskConfig](ctx, uncached.Reader(r), machineID)
	if err != nil && !state.IsNotFoundError(err) {
		return "", fmt.Errorf("failed to get the install disk config %q: %w", machineID, err)
	}

	disk, inSync := installdisk.GetResolved(installDiskConfig, installDiskStatus)
	if !inSync {
		return "", xerrors.NewTaggedf[qtransform.SkipReconcileTag](
			"the install disk resolution of %q is stale, waiting for it to catch up with the selection", machineID,
		)
	}

	return disk, nil
}

// checkInstallImageComputedForCluster skips the reconcile until the install image of the machine is the one computed for its cluster.
//
// MachineConfigGenOptions keeps the install image of the machine while it has no ClusterMachineTalosVersion,
// e.g. the one from the cluster it was allocated to before, and the ClusterMachineTalosVersion is only published
// once the schematic is computed for the cluster. Generating the config from any other install image
// gets it applied as is, if the machine happens to run that image, leaving only an upgrade to fix it later.
func checkInstallImageComputedForCluster(ctx context.Context, r controller.Reader, machineID resource.ID, clusterName string,
	installImage *specs.MachineConfigGenOptionsSpec_InstallImage,
) error {
	clusterMachineTalosVersion, err := safe.ReaderGetByID[*omni.ClusterMachineTalosVersion](ctx, r, machineID)
	if err != nil {
		if state.IsNotFoundError(err) {
			return xerrors.NewTaggedf[qtransform.SkipReconcileTag]("the install image of %q is not computed for the cluster yet", machineID)
		}

		return err
	}

	if clusterLabel, _ := clusterMachineTalosVersion.Metadata().Labels().Get(omni.LabelCluster); clusterLabel != clusterName {
		return xerrors.NewTaggedf[qtransform.SkipReconcileTag]("the install image of %q is not computed for the cluster %q yet", machineID, clusterName)
	}

	if clusterMachineTalosVersion.TypedSpec().Value.SchematicId != installImage.SchematicId ||
		clusterMachineTalosVersion.TypedSpec().Value.TalosVersion != installImage.TalosVersion {
		return xerrors.NewTaggedf[qtransform.SkipReconcileTag]("the install image of %q is not in sync with the cluster machine Talos version yet", machineID)
	}

	return nil
}

//nolint:gocognit,cyclop,gocyclo,maintidx
func reconcileClusterMachineConfig(
	ctx context.Context,
	r controller.Reader,
	logger *zap.Logger,
	clusterMachine *omni.ClusterMachine,
	machineConfig *omni.ClusterMachineConfig,
	registryMirrors []string,
	registries omnicfg.Registries,
) error {
	clusterName, ok := clusterMachine.Metadata().Labels().Get(omni.LabelCluster)
	if !ok {
		return fmt.Errorf("missing cluster label on %s", clusterMachine.Metadata().ID())
	}

	cluster, err := safe.ReaderGet[*omni.Cluster](ctx, r, omni.NewCluster(clusterName).Metadata())
	if err != nil {
		if state.IsNotFoundError(err) {
			return xerrors.NewTagged[qtransform.SkipReconcileTag](err)
		}

		return err
	}

	machineSetNode, err := safe.ReaderGet[*omni.MachineSetNode](ctx, r,
		resource.NewMetadata(resources.DefaultNamespace, omni.MachineSetNodeType, clusterMachine.Metadata().ID(), resource.VersionUndefined))
	if err != nil {
		if state.IsNotFoundError(err) {
			return xerrors.NewTagged[qtransform.SkipReconcileTag](err)
		}

		return err
	}

	if machineSetNode.Metadata().Phase() == resource.PhaseTearingDown {
		return xerrors.NewTagged[qtransform.SkipReconcileTag](errors.New("machine is being torn down"))
	}

	if clusterLabel, ok := machineSetNode.Metadata().Labels().Get(omni.LabelCluster); !ok || clusterLabel != clusterName {
		return xerrors.NewTaggedf[qtransform.SkipReconcileTag]("cluster label on %s doesn't match", machineSetNode.Metadata().ID())
	}

	clusterMachineSecrets, err := safe.ReaderGet[*omni.ClusterMachineSecrets](ctx, r, omni.NewClusterMachineSecrets(clusterMachine.Metadata().ID()).Metadata())
	if err != nil {
		if state.IsNotFoundError(err) {
			return xerrors.NewTagged[qtransform.SkipReconcileTag](err)
		}

		return err
	}

	loadBalancerConfig, err := safe.ReaderGet[*omni.LoadBalancerConfig](ctx, r, omni.NewLoadBalancerConfig(clusterName).Metadata())
	if err != nil {
		if state.IsNotFoundError(err) {
			return xerrors.NewTagged[qtransform.SkipReconcileTag](err)
		}

		return err
	}

	clusterConfigVersion, err := safe.ReaderGet[*omni.ClusterConfigVersion](ctx, r, omni.NewClusterConfigVersion(clusterName).Metadata())
	if err != nil {
		if state.IsNotFoundError(err) {
			return xerrors.NewTagged[qtransform.SkipReconcileTag](err)
		}

		return err
	}

	if clusterConfigVersion.TypedSpec().Value.InitialVersion == "" {
		return xerrors.NewTagged[qtransform.SkipReconcileTag](errors.New("initial config version is not set yet"))
	}

	clusterMachineConfigPatches, err := safe.ReaderGet[*omni.ClusterMachineConfigPatches](
		ctx,
		r,
		omni.NewClusterMachineConfigPatches(clusterMachine.Metadata().ID()).Metadata(),
	)
	if err != nil {
		if state.IsNotFoundError(err) {
			return xerrors.NewTagged[qtransform.SkipReconcileTag](err)
		}

		return err
	}

	machineConfigGenOptions, err := safe.ReaderGet[*omni.MachineConfigGenOptions](
		ctx,
		r,
		omni.NewMachineConfigGenOptions(clusterMachine.Metadata().ID()).Metadata(),
	)
	if err != nil {
		if state.IsNotFoundError(err) {
			return xerrors.NewTagged[qtransform.SkipReconcileTag](err)
		}

		return err
	}

	machineJoinConfig, err := safe.ReaderGetByID[*siderolink.MachineJoinConfig](ctx, r, clusterMachine.Metadata().ID())
	if err != nil {
		if state.IsNotFoundError(err) {
			return xerrors.NewTagged[qtransform.SkipReconcileTag](err)
		}

		return err
	}

	installDiskStatus, err := safe.ReaderGetByID[*omni.MachineInstallDiskStatus](ctx, r, clusterMachine.Metadata().ID())
	if err != nil {
		if state.IsNotFoundError(err) {
			return xerrors.NewTagged[qtransform.SkipReconcileTag](err)
		}

		return err
	}

	installDisk, err := getResolvedInstallDisk(ctx, r, clusterMachine.Metadata().ID(), installDiskStatus)
	if err != nil {
		return err
	}

	// Do not generate the config until the disk is resolved, on every version contract. Older
	// contracts put the disk into the config data and reject an empty one. Newer contracts do not
	// carry the disk in the config, but still need it recorded on the resource for the install
	// logic.
	if installDisk == "" {
		return xerrors.NewTaggedf[qtransform.SkipReconcileTag]("install disk is not resolved yet: %s", installDiskStatus.TypedSpec().Value.Message)
	}

	// clusterMachine is not on this list on purpose. Everything read from it to generate the
	// config is set when it is created and is never updated in place. Because of this, a new
	// version of it alone never changes the generated config.
	inputs := []resource.Resource{
		clusterMachineSecrets,
		loadBalancerConfig,
		cluster,
		clusterMachineConfigPatches,
		machineConfigGenOptions,
		machineJoinConfig,
		installDiskStatus,
	}

	// only after a contract bump, so that an Omni upgrade does not generate every config again
	if clusterConfigVersion.TypedSpec().Value.Version != clusterConfigVersion.TypedSpec().Value.InitialVersion {
		inputs = append(inputs, clusterConfigVersion)
	}

	imageFactories, err := safe.ReaderListAll[*omni.ImageFactoryAuth](ctx, r)
	if err != nil {
		return err
	}

	for imageFactory := range imageFactories.All() {
		inputs = append(inputs, imageFactory)
	}

	if !helpers.UpdateInputsVersions(machineConfig, inputs...) {
		return xerrors.NewTagged[qtransform.SkipReconcileTag](errors.New("config inputs not changed"))
	}

	helpers.CopyLabels(clusterMachine, machineConfig, omni.LabelMachineSet, omni.LabelCluster, omni.LabelControlPlaneRole, omni.LabelWorkerRole)

	installImage := machineConfigGenOptions.TypedSpec().Value.InstallImage
	if installImage == nil {
		logger.Error("install image is not set, skip reconcile")

		return xerrors.NewTagged[qtransform.SkipReconcileTag](errors.New("install image is not set yet"))
	}

	// skip if the machine schematic is not yet detected or not yet published
	if !installImage.SchematicInitialized || installImage.SchematicId == "" {
		logger.Error("machine schematic is not set, skip reconcile")

		return xerrors.NewTagged[qtransform.SkipReconcileTag](errors.New("machine schematic is not detected or not published yet"))
	}

	if err = checkInstallImageComputedForCluster(ctx, r, clusterMachine.Metadata().ID(), clusterName, installImage); err != nil {
		return err
	}

	if installImage.SecurityState == nil {
		logger.Error("secure boot status is not detected, skip reconcile")

		return xerrors.NewTaggedf[qtransform.SkipReconcileTag]("secure boot status for machine %q is not yet set", machineConfigGenOptions.Metadata().ID())
	}

	helper := clusterMachineConfigControllerHelper{
		registries: registries,
	}

	// the cluster autoscaler matches the nodes to the machine requests by the provider ID,
	// it is set only for the machine set nodes of the autoscaled machine sets.
	// The label is set when the machine set node is created and never changes, the same as the cluster machine,
	// so the machine set node is not one of the config inputs below
	if machineRequestID, ok := machineSetNode.Metadata().Labels().Get(omni.LabelMachineRequest); ok && machineRequestID != "" {
		helper.kubeletProviderID = omni.AutoscalerProviderIDPrefix + machineRequestID
	}

	configGenOptions := make([]generate.Option, 0, len(registryMirrors))

	for _, registryMirror := range registryMirrors {
		hostname, endpoint, ok := strings.Cut(registryMirror, "=")
		if !ok {
			return fmt.Errorf("invalid registry mirror spec: %q", registryMirror)
		}

		configGenOptions = append(configGenOptions, generate.WithRegistryMirror(hostname, endpoint))
	}

	conf, err := helper.generateConfig(clusterMachine, clusterMachineConfigPatches, clusterMachineSecrets, loadBalancerConfig,
		cluster, clusterConfigVersion, machineConfigGenOptions, installDisk, configGenOptions, machineJoinConfig, imageFactories)
	if err != nil {
		machineConfig.TypedSpec().Value.GenerationError = err.Error()

		return nil //nolint:nilerr
	}

	data, err := conf.EncodeBytes(encoder.WithComments(encoder.CommentsDisabled))
	if err != nil {
		machineConfig.TypedSpec().Value.GenerationError = err.Error()

		return nil //nolint:nilerr
	}

	skipUpdate := false

	// skip comparing existing config to generated config if existing config has its comments stripped to avoid unnecessary decompression/unmarshalling
	if !machineConfig.TypedSpec().Value.WithoutComments {
		if skipUpdate, err = helper.configsEqual(machineConfig, data); err != nil {
			return err
		}
	}

	// skip updating the config if the existing config is effectively equal to the generated one
	if !skipUpdate {
		if err = machineConfig.TypedSpec().Value.SetUncompressedData(data); err != nil {
			return err
		}

		machineConfig.TypedSpec().Value.WithoutComments = true
	}

	versionContract, err := config.ParseContractFromVersion(clusterConfigVersion.TypedSpec().Value.Version)
	if err != nil {
		return fmt.Errorf("failed to parse contract from version: %w", err)
	}

	machineConfig.TypedSpec().Value.GenerationError = ""
	machineConfig.TypedSpec().Value.GrubUseUkiCmdline = grubUseUKICmdline(conf, versionContract)
	machineConfig.TypedSpec().Value.VersionContract = versionContract.String()

	// The install uses this recorded value. Because it is recorded on the config itself, the disk
	// the install uses and the config data can never disagree.
	machineConfig.TypedSpec().Value.InstallDisk = installDisk

	return nil
}

func grubUseUKICmdline(cfg config.Provider, versionContract *config.VersionContract) bool {
	// Talos 1.14 onwards does not support `machine.install` and grubUseUKICmdline is always set to true.
	if versionContract.UnattendedInstallConfig() {
		return true
	}

	// without an install section, the installer uses the UKI command line
	if cfg.Machine() == nil || cfg.Machine().Install() == nil {
		return true
	}

	return cfg.Machine().Install().GrubUseUKICmdline()
}

// kubeletProviderIDPatch returns the patch which sets the Kubernetes node provider ID in the kubelet arguments.
//
// The configs generated with the multi-document Kubernetes config contract keep the kubelet settings in the KubeletConfig document.
func kubeletProviderIDPatch(configVersion, providerID string) (string, error) {
	versionContract, err := config.ParseContractFromVersion(configVersion)
	if err != nil {
		return "", fmt.Errorf("failed to parse the config version contract: %w", err)
	}

	if versionContract.MultidocKubernetesConfigSupported() {
		return fmt.Sprintf(`apiVersion: v1alpha1
kind: KubeletConfig
extraArgs:
  provider-id: %q
`, providerID), nil
	}

	return fmt.Sprintf(`machine:
  kubelet:
    extraArgs:
      provider-id: %q
`, providerID), nil
}

// addKubeletProviderIDPatch adds the patch which sets the Kubernetes node provider ID of a machine in an autoscaled machine set.
//
// It is the highest priority patch: the provider ID is the only link between the Kubernetes node and its machine request,
// so with a provider ID from a user patch the cluster autoscaler can't remove the right machine.
func (helper clusterMachineConfigControllerHelper) addKubeletProviderIDPatch(patchList []string, clusterMachine *omni.ClusterMachine, configVersion string) ([]string, error) {
	if helper.kubeletProviderID == "" || !omni.RunsKubernetes(clusterMachine) {
		return patchList, nil
	}

	providerIDPatch, err := kubeletProviderIDPatch(configVersion, helper.kubeletProviderID)
	if err != nil {
		return nil, err
	}

	return append(patchList, providerIDPatch), nil
}

type clusterMachineConfigControllerHelper struct {
	registries omnicfg.Registries

	// kubeletProviderID is the Kubernetes node provider ID of a machine in an autoscaled machine set.
	kubeletProviderID string
}

// supportsMultidoc reports whether all the given Talos versions support multi-document configs. Empty versions are not known yet and are skipped.
func supportsMultidoc(talosVersions ...string) bool {
	return !slices.ContainsFunc(talosVersions, func(talosVersion string) bool {
		return talosVersion != "" && !quirks.New(talosVersion).SupportsMultidoc()
	})
}

// buildRegistryAuthPatch builds the registry auth documents for the image factories, if all the given Talos versions support them.
func (helper clusterMachineConfigControllerHelper) buildRegistryAuthPatch(creds safe.List[*omni.ImageFactoryAuth], talosVersions ...string) (string, error) {
	if creds.Len() == 0 {
		return "", nil
	}

	for _, talosVersion := range talosVersions {
		if talosVersion == "" { // not known yet
			continue
		}

		vc, err := config.ParseContractFromVersion(talosVersion)
		if err != nil {
			return "", fmt.Errorf("failed to parse contract from version %q: %w", talosVersion, err)
		}

		if !vc.MultidocNetworkConfigSupported() {
			return "", nil
		}
	}

	authDocs, err := imagefactoryauth.BuildDocs(slices.Collect(creds.All()))
	if err != nil {
		return "", fmt.Errorf("failed to build image factory registry auth doc: %w", err)
	}

	if len(authDocs) == 0 {
		return "", nil
	}

	docs := make([]documentconfig.Document, 0, len(authDocs))
	for _, authDoc := range authDocs {
		docs = append(docs, authDoc)
	}

	authConfig, err := container.New(docs...)
	if err != nil {
		return "", err
	}

	return authConfig.EncodeString()
}

func (helper clusterMachineConfigControllerHelper) configsEqual(old *omni.ClusterMachineConfig, data []byte) (bool, error) {
	oldConfig, err := old.TypedSpec().Value.GetUncompressedData()
	if err != nil {
		return false, err
	}

	defer oldConfig.Free()

	oldConfigData := oldConfig.Data()
	if len(oldConfigData) == 0 {
		return false, nil
	}

	oldConf, err := configloader.NewFromBytes(oldConfigData)
	if err != nil {
		return false, err
	}

	oldBytes, err := oldConf.EncodeBytes(encoder.WithComments(encoder.CommentsDisabled))
	if err != nil {
		return false, err
	}

	return bytes.Equal(oldBytes, data), nil
}

//nolint:gocyclo,cyclop,gocognit
func (helper clusterMachineConfigControllerHelper) generateConfig(clusterMachine *omni.ClusterMachine, clusterMachineConfigPatches *omni.ClusterMachineConfigPatches,
	clusterMachineSecrets *omni.ClusterMachineSecrets, loadbalancer *omni.LoadBalancerConfig, cluster *omni.Cluster, clusterConfigVersion *omni.ClusterConfigVersion,
	configGenOptions *omni.MachineConfigGenOptions, installDisk string, extraGenOptions []generate.Option, machineJoinConfig *siderolink.MachineJoinConfig,
	imageFactories safe.List[*omni.ImageFactoryAuth],
) (config.Provider, error) {
	clusterName := cluster.Metadata().ID()

	// The version contract the config is generated with. It changes only when the contract of the cluster is bumped.
	//
	// The desired version of Talos for this machine (not for config generation), but for the
	// e.g. install image is stored in MachineConfigGenOptions.
	configVersion := clusterConfigVersion.TypedSpec().Value.Version

	// [NOTE]: this is the version of Kubernetes of the cluster at the moment ClusterMachine was created.
	// (i.e., the moment the Machine joined this cluster).
	// Kubernetes upgrades are handled as config patches to the cluster machines.
	initialKubernetesVersion := clusterMachine.TypedSpec().Value.KubernetesVersion

	installImageSpec := configGenOptions.TypedSpec().Value.InstallImage

	// Migration code, if the factory URL is not populated yet, use the secondary factory URL if configured
	// As the second factory should be the old one we're migrating from
	if installImageSpec.ImageFactoryHost == "" {
		primaryFactory := helper.registries.GetPrimaryFactory()
		fallbackURL := primaryFactory.GetUrl()

		if f, ok := helper.registries.GetSecondaryFactory(); ok {
			fallbackURL = f.GetUrl()
		}

		u, err := url.Parse(fallbackURL)
		if err != nil {
			return nil, fmt.Errorf("failed to parse image factory URL %q: %w", fallbackURL, err)
		}

		if u.Host == "" {
			return nil, fmt.Errorf("image factory URL %q has no host", fallbackURL)
		}

		// Clone rather than writing through the pointer into the cached MachineConfigGenOptions spec.
		installImageSpec = installImageSpec.CloneVT()
		installImageSpec.ImageFactoryHost = u.Host
	}

	installImage, err := installimage.Build(configGenOptions.Metadata().ID(), installImageSpec)
	if err != nil {
		return nil, err
	}

	// Talos reads the install image only when it installs from the config, so the config carries none once Talos is
	// installed, or when the machine is installed over the LifecycleService, which gets the image with the install request.
	runningVersion, _ := omni.ParseTalosVersionLifecycleSupport(configGenOptions.TypedSpec().Value.TalosVersion)
	targetVersion, _ := omni.ParseTalosVersionLifecycleSupport(installImageSpec.TalosVersion)

	if configGenOptions.TypedSpec().Value.TalosInstalled || omni.InstallsOverLifecycleService(runningVersion, targetVersion) {
		installImage = ""
	}

	secretsBundle, err := omni.ToSecretsBundle(clusterMachineSecrets.TypedSpec().Value.Data)
	if err != nil {
		return nil, err
	}

	machineType := machineapi.TypeWorker

	if _, ok := clusterMachine.Metadata().Labels().Get(omni.LabelControlPlaneRole); ok {
		machineType = machineapi.TypeControlPlane
	}

	genOutput, err := machineconfig.Generate(machineconfig.GenerateInput{
		ClusterID:                clusterName,
		MachineID:                clusterMachine.Metadata().ID(),
		InitialTalosVersion:      configVersion,
		InitialKubernetesVersion: initialKubernetesVersion,
		ExtraGenOptions:          extraGenOptions,
		IsControlPlane:           machineType == machineapi.TypeControlPlane,
		KubernetesDisabled:       !omni.RunsKubernetes(clusterMachine),
		SiderolinkEndpoint:       loadbalancer.TypedSpec().Value.SiderolinkEndpoint,
		InstallDisk:              installDisk,
		InstallImage:             installImage,
		Secrets:                  secretsBundle,
	})
	if err != nil {
		return nil, err
	}

	cfg := genOutput.Config

	if rotation := clusterMachineSecrets.TypedSpec().Value.GetRotation(); rotation != nil {
		cfg, err = cfg.PatchV1Alpha1(func(config *v1alpha1.Config) error {
			machineAcceptedCAs := []*x509.PEMEncodedCertificate{{Crt: secretsBundle.Certs.OS.Crt}}
			if rotation.GetExtraCerts().GetOs() != nil {
				machineAcceptedCAs = append(machineAcceptedCAs, &x509.PEMEncodedCertificate{Crt: rotation.ExtraCerts.Os.Crt})
			}

			config.MachineConfig.MachineAcceptedCAs = machineAcceptedCAs

			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("failed to patch machine config: %w", err)
		}

		// a machine without Kubernetes has no Kubernetes config to accept the CA in
		if extraK8s := rotation.GetExtraCerts().GetK8S(); extraK8s != nil && omni.RunsKubernetes(clusterMachine) {
			cfg, err = rotatepatcher.K8sAddAcceptedCA(extraK8s.Crt)(cfg)
			if err != nil {
				return nil, fmt.Errorf("failed to add the accepted Kubernetes CA: %w", err)
			}
		}

		if extraEtcd := rotation.GetExtraCerts().GetEtcd(); extraEtcd != nil && omni.RunsEtcd(clusterMachine) {
			cfg, err = rotatepatcher.EtcdAddAcceptedCA(extraEtcd.Crt)(cfg)
			if err != nil {
				return nil, fmt.Errorf("failed to add the accepted etcd CA: %w", err)
			}
		}
	}

	patchList, err := clusterMachineConfigPatches.TypedSpec().Value.GetUncompressedPatches()
	if err != nil {
		return nil, err
	}

	if _, preserveApidCheckExtKeyUsage := clusterMachine.Metadata().Annotations().Get(omni.PreserveApidCheckExtKeyUsage); preserveApidCheckExtKeyUsage {
		patchList = slices.Insert(
			patchList, 0, `machine:
  features:
    apidCheckExtKeyUsage: true
`,
		)
	}

	if _, preserveDiskQuotaSupport := clusterMachine.Metadata().Annotations().Get(omni.PreserveDiskQuotaSupport); preserveDiskQuotaSupport {
		patchList = slices.Insert(
			patchList, 0, `machine:
  features:
    diskQuotaSupport: true
`,
		)
	}

	// the version the machine runs, when known, and the one it installs must both know the documents
	if supportsMultidoc(configGenOptions.TypedSpec().Value.TalosVersion, installImageSpec.TalosVersion) {
		patchList = append(patchList, machineJoinConfig.TypedSpec().Value.Config.Config)
	}

	// the version the machine runs, when known, and the one it installs must both know the document
	authPatch, authErr := helper.buildRegistryAuthPatch(imageFactories, configGenOptions.TypedSpec().Value.TalosVersion, installImageSpec.TalosVersion)
	if authErr != nil {
		return nil, authErr
	}

	if authPatch != "" {
		patchList = append(patchList, authPatch)
	}

	if patchList, err = helper.addKubeletProviderIDPatch(patchList, clusterMachine, configVersion); err != nil {
		return nil, err
	}

	patches, err := configpatcher.LoadPatches(patchList)
	if err != nil {
		return nil, err
	}

	patched, err := configpatcher.Apply(configpatcher.WithConfig(cfg), patches)
	if err != nil {
		return nil, err
	}

	patchedConfig, err := patched.Config()
	if err != nil {
		return nil, fmt.Errorf("failed to get patched config: %w", err)
	}

	patchedConfig, err = overrideInstallDisk(cfg, patchedConfig)
	if err != nil {
		return nil, err
	}

	strippedConfig, err := stripTalosAPIAccessOSAdminRole(patchedConfig)
	if err != nil {
		return nil, fmt.Errorf("failed to build talos api access feature allowed roles patch: %w", err)
	}

	return strippedConfig, nil
}

// overrideInstallDisk sets the install disk of the patched config back to the disk the config
// generation produced. Config patches must not change the disk in either direction, otherwise
// the config data could disagree with the disk recorded on the ClusterMachineConfig.
//
// Creating new patches carrying the disk is not allowed, so this only overrides the patches
// created before that restriction. On the version contracts whose config carries an install
// section, the disk is set back. On the newer contracts whose config has no install section, a
// section brought in by a patch is removed completely, as an install section without a disk
// would not be valid.
//
// A patch deleting the whole install section is left alone. The old-style install driven by the
// config then has nothing to work with, which was the case before this restriction too. Machines
// installed over the install API are not affected, as that path uses the disk recorded on the
// resource.
func overrideInstallDisk(generatedConfig, patchedConfig config.Provider) (config.Provider, error) {
	generatedDisk := ""
	if generatedConfig.Machine() != nil && generatedConfig.Machine().Install() != nil {
		generatedDisk = generatedConfig.Machine().Install().Disk()
	}

	if patchedConfig.Machine() == nil || patchedConfig.Machine().Install() == nil || patchedConfig.Machine().Install().Disk() == generatedDisk {
		return patchedConfig, nil
	}

	patchedConfig, err := patchedConfig.PatchV1Alpha1(func(v1alpha1Config *v1alpha1.Config) error {
		// This is reachable: a patch can delete the whole machine section while the v1alpha1
		// document remains, and the accessor used above hides that by returning an empty struct.
		if v1alpha1Config.MachineConfig == nil {
			return nil
		}

		if generatedDisk == "" {
			v1alpha1Config.MachineConfig.MachineInstall = nil //nolint:staticcheck

			return nil
		}

		if v1alpha1Config.MachineConfig.MachineInstall != nil { //nolint:staticcheck
			v1alpha1Config.MachineConfig.MachineInstall.InstallDisk = generatedDisk //nolint:staticcheck
		}

		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("failed to override the install disk on the patched config: %w", err)
	}

	return patchedConfig, nil
}

// stripTalosAPIAccessOSAdminRole ensures that the OS admin role is never included in the allowed roles of the
// Kubernetes Talos API Access feature configuration.
//
// Config patches are already validated to not contain it, this is merely an additional safety measure.
func stripTalosAPIAccessOSAdminRole(cfg config.Provider) (config.Provider, error) {
	if cfg.Machine() == nil {
		return cfg, nil
	}

	talosAPIAccess := cfg.K8sTalosAPIAccessConfig()
	if talosAPIAccess == nil {
		return cfg, nil
	}

	allowedRoles := talosAPIAccess.AllowedRoles()
	if len(allowedRoles) == 0 {
		return cfg, nil
	}

	filteredAllowedRoles := make([]string, 0, len(allowedRoles))

	osAdminRole := string(talosrole.Admin)

	for _, role := range allowedRoles {
		if role != osAdminRole {
			filteredAllowedRoles = append(filteredAllowedRoles, role)
		}
	}

	// nothing is filtered out, short-circuit
	if len(filteredAllowedRoles) == len(allowedRoles) {
		return cfg, nil
	}

	// KubeTalosAPIAccessConfig is used, short-circuit
	if cfg.Has(k8s.KubeTalosAPIAccessConfig) {
		return container.PatchDocument(
			cfg,
			func(access *k8s.KubeTalosAPIAccessConfigV1Alpha1) error {
				access.AccessAllowedRoles = filteredAllowedRoles

				return nil
			},
		)
	}

	configDocs := cfg.Documents()
	updatedDocs := make([]documentconfig.Document, 0, len(configDocs))

	for _, document := range configDocs {
		if document.APIVersion() == "" && document.Kind() == v1alpha1.Version {
			v1alpha1Config := cfg.RawV1Alpha1() // this ensures that we get a writeable copy of v1alpha1 config

			v1alpha1Config.MachineConfig.MachineFeatures.KubernetesTalosAPIAccessConfig.AccessAllowedRoles = filteredAllowedRoles //nolint:staticcheck

			updatedDocs = append(updatedDocs, v1alpha1Config)

			continue
		}

		updatedDocs = append(updatedDocs, document)
	}

	return container.New(updatedDocs...)
}
