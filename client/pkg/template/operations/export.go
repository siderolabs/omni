// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at http://mozilla.org/MPL/2.0/.

package operations

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/cosi-project/runtime/pkg/resource"
	"github.com/cosi-project/runtime/pkg/resource/meta"
	"github.com/cosi-project/runtime/pkg/safe"
	"github.com/cosi-project/runtime/pkg/state"
	"github.com/siderolabs/gen/xslices"
	"github.com/siderolabs/talos/pkg/machinery/config"
	"go.yaml.in/yaml/v4"

	"github.com/siderolabs/omni/client/api/omni/specs"
	"github.com/siderolabs/omni/client/pkg/omni/resources/omni"
	"github.com/siderolabs/omni/client/pkg/template"
	"github.com/siderolabs/omni/client/pkg/template/internal/models"
)

type clusterResources struct {
	patches      *layeredResources[*omni.ConfigPatch]
	extensions   *layeredResources[*omni.ExtensionsConfiguration]
	healthchecks *layeredResources[*omni.KubernetesHealthCheck]

	machineSetNodes    map[string][]*omni.MachineSetNode
	kernelArgs         map[string]*omni.KernelArgs
	installDiskConfigs map[string]*omni.MachineInstallDiskConfig
	manifests          []*omni.KubernetesManifestGroup

	cluster         *omni.Cluster
	versionContract *omni.ClusterConfigVersionContract

	machineSets []*omni.MachineSet
}

// ExportTemplate exports the cluster configuration as a template.
func ExportTemplate(ctx context.Context, st state.State, clusterID string, includeKernelArgs bool, writer io.Writer) (models.List, error) {
	resources, err := collectClusterResources(ctx, st, clusterID, includeKernelArgs)
	if err != nil {
		return nil, err
	}

	var configVersionContract string

	clusterStatus, err := safe.StateGetByID[*omni.ClusterStatus](ctx, st, clusterID)
	if err != nil && !state.IsNotFoundError(err) {
		return nil, err
	}

	if clusterStatus != nil {
		configVersionContract = clusterStatus.TypedSpec().Value.GetConfigVersionContract()
	}

	clusterModel, err := transformClusterToModel(resources.cluster, resources.patches.cluster, configVersionContract)
	if err != nil {
		return nil, err
	}

	if resources.versionContract != nil {
		clusterModel.Talos.ConfigContract = resources.versionContract.TypedSpec().Value.Version
	}

	clusterModel.SystemExtensions = transformExtensions(resources.extensions.cluster)

	clusterModel.Kubernetes.Healthchecks = transformKubernetesHealthChecksToModels(resources.healthchecks.cluster)

	clusterModel.Kubernetes.Manifests, err = transformManifestsToModels(resources.manifests)
	if err != nil {
		return nil, err
	}

	var controlPlaneMachineSetModel models.ControlPlane

	workerMachineSetModels := make([]models.Workers, 0, len(resources.machineSets))

	for _, machineSet := range resources.machineSets {
		machineSetModel, transformErr := transformMachineSetToModel(machineSet,
			resources.machineSetNodes[machineSet.Metadata().ID()],
			resources.patches.machineSet[machineSet.Metadata().ID()])
		if transformErr != nil {
			return nil, transformErr
		}

		machineSetModel.SystemExtensions = transformExtensions(resources.extensions.machineSet[machineSet.Metadata().ID()])

		if _, isControlPlane := machineSet.Metadata().Labels().Get(omni.LabelControlPlaneRole); isControlPlane {
			controlPlaneMachineSetModel = models.ControlPlane{MachineSet: machineSetModel}

			continue
		}

		workerMachineSetModels = append(workerMachineSetModels, models.Workers{MachineSet: machineSetModel})
	}

	machineModels := make([]models.Machine, 0, len(resources.machineSetNodes))

	for _, machineSetNodes := range resources.machineSetNodes {
		for _, machineSetNode := range machineSetNodes {
			machineModel, transformErr := transformMachineSetNodeToModel(
				machineSetNode,
				resources.kernelArgs[machineSetNode.Metadata().ID()],
				resources.patches.clusterMachine[machineSetNode.Metadata().ID()],
				resources.installDiskConfigs[machineSetNode.Metadata().ID()],
				includeKernelArgs,
			)
			if transformErr != nil {
				return nil, transformErr
			}

			machineModel.SystemExtensions = transformExtensions(resources.extensions.clusterMachine[machineSetNode.Metadata().ID()])

			machineModels = append(machineModels, machineModel)
		}
	}

	modelList := buildModelList(clusterModel, controlPlaneMachineSetModel, workerMachineSetModels, machineModels)
	if err = modelList.Validate(models.ValidateOptions{}); err != nil {
		return nil, fmt.Errorf("error validating models: %w", err)
	}

	return modelList, writeYAML(writer, modelList)
}

func buildModelList(clusterModel models.Cluster, controlPlaneMachineSetModel models.ControlPlane,
	workerMachineSetModels []models.Workers, machineModels []models.Machine,
) models.List {
	modelList := models.List{
		&clusterModel,
		&controlPlaneMachineSetModel,
	}

	slices.SortFunc(workerMachineSetModels, func(a, b models.Workers) int {
		return strings.Compare(a.Name, b.Name)
	})

	for _, workerMachineSetModel := range workerMachineSetModels {
		modelList = append(modelList, &workerMachineSetModel)
	}

	slices.SortFunc(machineModels, func(a, b models.Machine) int {
		return strings.Compare(string(a.Name), string(b.Name))
	})

	for _, machineModel := range machineModels {
		modelList = append(modelList, &machineModel)
	}

	return modelList
}

func writeYAML(writer io.Writer, modelList models.List) (err error) {
	encoder := yaml.NewEncoder(writer)

	defer func() {
		err = errors.Join(err, encoder.Close())
	}()

	encoder.SetIndent(2)

	for _, model := range modelList {
		if err = encoder.Encode(model); err != nil {
			return fmt.Errorf("error encoding model: %w", err)
		}
	}

	return nil
}

func transformConfigPatchToModel(configPatch *omni.ConfigPatch) (models.Patch, error) {
	buffer, err := configPatch.TypedSpec().Value.GetUncompressedData()
	if err != nil {
		return models.Patch{}, fmt.Errorf("failed to get patch data for patch %q: %w", configPatch.Metadata().ID(), err)
	}

	defer buffer.Free()

	raw := slices.Clone(buffer.Data())

	return models.Patch{
		Descriptors: getUserDescriptors(configPatch),
		IDOverride:  configPatch.Metadata().ID(),
		Inline:      models.NewInlineContentBytes(raw),
	}, nil
}

func transformConfigPatchesToModels(configPatches []*omni.ConfigPatch) (models.PatchList, error) {
	patchModels := make(models.PatchList, 0, len(configPatches))

	for _, configPatch := range configPatches {
		patchModel, err := transformConfigPatchToModel(configPatch)
		if err != nil {
			return nil, err
		}

		patchModels = append(patchModels, patchModel)
	}

	slices.SortFunc(patchModels, func(a, b models.Patch) int {
		return strings.Compare(a.IDOverride, b.IDOverride)
	})

	return patchModels, nil
}

// transformInstallDiskConfigToModel maps the install disk selection back into the template model.
func transformInstallDiskConfigToModel(installDiskConfig *omni.MachineInstallDiskConfig) models.MachineInstall {
	if installDiskConfig == nil {
		return models.MachineInstall{}
	}

	return models.MachineInstall{
		Disk:         installDiskConfig.TypedSpec().Value.Disk,
		DiskSelector: installDiskConfig.TypedSpec().Value.DiskSelector,
	}
}

func transformMachineSetNodeToModel(machineSetNode *omni.MachineSetNode, kernelArgsRes *omni.KernelArgs,
	patches []*omni.ConfigPatch, installDiskConfig *omni.MachineInstallDiskConfig, includeKernelArgs bool,
) (models.Machine, error) {
	if machineSetNode.TypedSpec().Value.GetKubernetes() == specs.FeatureState_FEATURE_STATE_DISABLED {
		return models.Machine{}, fmt.Errorf("exporting the machine %q without Kubernetes is not supported yet", machineSetNode.Metadata().ID())
	}

	_, locked := machineSetNode.Metadata().Annotations().Get(omni.MachineLocked)

	patchModels, err := transformConfigPatchesToModels(patches)
	if err != nil {
		return models.Machine{}, err
	}

	machine := models.Machine{
		Kind:        models.KindMachine,
		Name:        models.MachineID(machineSetNode.Metadata().ID()),
		Descriptors: getUserDescriptors(machineSetNode),
		Locked:      locked,
		Install:     transformInstallDiskConfigToModel(installDiskConfig),
		Patches:     patchModels,
	}

	if !includeKernelArgs {
		return machine, nil
	}

	var kernelArgs []string

	if kernelArgsRes != nil {
		kernelArgs = kernelArgsRes.TypedSpec().Value.Args
	}

	machine.KernelArgs.Set(kernelArgs)

	return machine, nil
}

func transformAutoscalingToModel(autoscaling *specs.MachineSetSpec_MachineAllocation_Autoscaling) *models.AutoscalingConfig {
	config := &models.AutoscalingConfig{
		Min: autoscaling.GetMinCount(),
		Max: autoscaling.GetMaxCount(),
	}

	if unneeded := autoscaling.GetScaleDownUnneededTime(); unneeded != nil {
		config.ScaleDownUnneededTime = unneeded.AsDuration()
	}

	return config
}

func transformMachineSetToModel(machineSet *omni.MachineSet, nodes []*omni.MachineSetNode, patches []*omni.ConfigPatch) (models.MachineSet, error) {
	cluster, _ := machineSet.Metadata().Labels().Get(omni.LabelCluster)
	_, isControlPlane := machineSet.Metadata().Labels().Get(omni.LabelControlPlaneRole)
	_, isWorker := machineSet.Metadata().Labels().Get(omni.LabelWorkerRole)

	if !isControlPlane && !isWorker {
		return models.MachineSet{}, fmt.Errorf("machine set %q has no role label", machineSet.Metadata().ID())
	}

	if machineSet.TypedSpec().Value.GetKubernetes() == specs.FeatureState_FEATURE_STATE_DISABLED {
		return models.MachineSet{}, fmt.Errorf("exporting the machine set %q without Kubernetes is not supported yet", machineSet.Metadata().ID())
	}

	spec := machineSet.TypedSpec().Value

	var bootstrapSpec *models.BootstrapSpec

	if spec.GetBootstrapSpec() != nil {
		bootstrapSpec = &models.BootstrapSpec{
			ClusterUUID: spec.GetBootstrapSpec().GetClusterUuid(),
			Snapshot:    spec.GetBootstrapSpec().GetSnapshot(),
		}
	}

	var (
		machineIDs        models.MachineIDList
		machineAllocation *models.MachineClassConfig
	)

	allocationConfig := omni.GetMachineAllocation(machineSet)

	if allocationConfig != nil {
		machineAllocation = &models.MachineClassConfig{
			Name: allocationConfig.Name,
			Size: models.Size{
				Value:          allocationConfig.GetMachineCount(),
				AllocationType: allocationConfig.GetAllocationType(),
			},
		}

		if omni.IsAutoscaled(allocationConfig) {
			machineAllocation.Size = models.Size{}
			machineAllocation.Autoscaling = transformAutoscalingToModel(allocationConfig.GetAutoscaling())
		}
	} else {
		machineIDs = xslices.Map(nodes, func(node *omni.MachineSetNode) models.MachineID {
			return models.MachineID(node.Metadata().ID())
		})

		slices.Sort(machineIDs)
	}

	var updateStrategyConfig *models.UpdateStrategyConfig

	if spec.GetUpdateStrategyConfig() != nil {
		updateStrategyConfig = &models.UpdateStrategyConfig{}

		if spec.GetUpdateStrategy() != specs.MachineSetSpec_Rolling { // Rolling is the default for update, so set the strategy type only when it is not Rolling.
			updateStrategyConfig.Type = new(models.UpdateStrategyType(spec.GetUpdateStrategy()))
		}

		if spec.GetUpdateStrategyConfig().GetRolling() != nil {
			updateStrategyConfig.Rolling = &models.RollingUpdateStrategyConfig{
				MaxParallelism: spec.GetUpdateStrategyConfig().GetRolling().GetMaxParallelism(),
			}
		}
	}

	var deleteStrategyConfig *models.UpdateStrategyConfig

	if spec.GetDeleteStrategyConfig() != nil {
		deleteStrategyConfig = &models.UpdateStrategyConfig{}

		if spec.GetDeleteStrategy() != specs.MachineSetSpec_Unset { // Unset is the default for delete, so set the strategy type only when it is not Unset.
			deleteStrategyConfig.Type = new(models.UpdateStrategyType(spec.GetDeleteStrategy()))
		}

		if spec.GetDeleteStrategyConfig().GetRolling() != nil {
			deleteStrategyConfig.Rolling = &models.RollingUpdateStrategyConfig{
				MaxParallelism: spec.GetDeleteStrategyConfig().GetRolling().GetMaxParallelism(),
			}
		}
	}

	var upgradeStrategyConfig *models.UpdateStrategyConfig

	if spec.GetUpgradeStrategyConfig() != nil {
		upgradeStrategyConfig = &models.UpdateStrategyConfig{}

		if spec.GetUpgradeStrategy() != specs.MachineSetSpec_Unset { // Unset is the default for upgrade, so set the strategy type only when it is not Unset.
			upgradeStrategyConfig.Type = new(models.UpdateStrategyType(spec.GetUpgradeStrategy()))
		}

		if spec.GetUpgradeStrategyConfig().GetRolling() != nil {
			upgradeStrategyConfig.Rolling = &models.RollingUpdateStrategyConfig{
				MaxParallelism: spec.GetUpgradeStrategyConfig().GetRolling().GetMaxParallelism(),
			}
		}
	}

	kind := models.KindControlPlane
	if isWorker {
		kind = models.KindWorkers
	}

	name := ""
	if isWorker && machineSet.Metadata().ID() != omni.WorkersResourceID(cluster) {
		name = strings.TrimPrefix(machineSet.Metadata().ID(), cluster+"-")
	}

	patchModels, err := transformConfigPatchesToModels(patches)
	if err != nil {
		return models.MachineSet{}, err
	}

	return models.MachineSet{
		Kind:            kind,
		Name:            name,
		Descriptors:     getUserDescriptors(machineSet),
		BootstrapSpec:   bootstrapSpec,
		Machines:        machineIDs,
		MachineClass:    machineAllocation,
		Patches:         patchModels,
		UpdateStrategy:  updateStrategyConfig,
		DeleteStrategy:  deleteStrategyConfig,
		UpgradeStrategy: upgradeStrategyConfig,
	}, nil
}

func transformClusterToModel(cluster *omni.Cluster, patches []*omni.ConfigPatch, configVersionContract string) (models.Cluster, error) {
	spec := cluster.TypedSpec().Value

	// the templates can't set the Kubernetes feature yet, so the exported template would create a cluster with Kubernetes
	if !omni.IsKubernetesEnabled(cluster) {
		return models.Cluster{}, fmt.Errorf("exporting the cluster %q without Kubernetes is not supported yet", cluster.Metadata().ID())
	}

	backupIntervalDuration := time.Duration(0)

	if spec.GetBackupConfiguration().GetInterval() != nil {
		backupIntervalDuration = spec.GetBackupConfiguration().GetInterval().AsDuration()
	}

	patchModels, err := transformConfigPatchesToModels(patches)
	if err != nil {
		return models.Cluster{}, err
	}

	features := models.Features{
		DiskEncryption:              spec.GetFeatures().GetDiskEncryption(),
		EnableWorkloadProxy:         spec.GetFeatures().GetEnableWorkloadProxy(),
		UseEmbeddedDiscoveryService: spec.GetFeatures().GetUseEmbeddedDiscoveryService(),
		EnableNodeAuditSkip:         spec.GetFeatures().GetEnableNodeAuditSkip(),
		BackupConfiguration: models.BackupConfiguration{
			Interval: backupIntervalDuration,
		},
	}

	if access := spec.GetFeatures().GetOmniApiAccess(); access != nil {
		features.OmniAPIAccess = &models.OmniAPIAccess{
			Enabled:           access.GetEnabled(),
			AllowedNamespaces: access.GetAllowedNamespaces(),
			AllowedRoles:      access.GetAllowedRoles(),
		}
	}

	// The public discovery service is only a settable option on clusters on version contract 1.14+, so emit its
	// actual value there and omit it otherwise.
	if configVersionContract != "" {
		if vc, vcErr := config.ParseContractFromVersion(configVersionContract); vcErr == nil && vc.DiscoveryServiceMultidocConfig() {
			disabled := spec.GetFeatures().GetDisablePublicDiscoveryService()
			features.DisablePublicDiscoveryService = &disabled
		}
	}

	_, locked := cluster.Metadata().Annotations().Get(omni.ClusterLocked)

	return models.Cluster{
		Kind:        models.KindCluster,
		Name:        cluster.Metadata().ID(),
		Descriptors: getUserDescriptors(cluster),
		Kubernetes: models.KubernetesCluster{
			Version: "v" + spec.GetKubernetesVersion(),
		},
		Talos: models.TalosCluster{
			Version: "v" + spec.GetTalosVersion(),
		},
		Features: features,
		SecretsOptions: models.SecretsOptions{
			TalosCAPostQuantum: spec.GetSecretsOptions().GetTalosCaPostQuantum(),
		},
		Patches: patchModels,
		Locked:  locked,
	}, nil
}

func getUserDescriptors(res resource.Resource) models.Descriptors {
	rawLabels := res.Metadata().Labels().Raw()
	labels := make(map[string]string, len(rawLabels))

	for k, v := range res.Metadata().Labels().Raw() {
		if !strings.HasPrefix(k, omni.SystemLabelPrefix) {
			labels[k] = v
		}
	}

	rawAnnotations := res.Metadata().Annotations().Raw()
	annotations := make(map[string]string, len(rawAnnotations))

	for k, v := range res.Metadata().Annotations().Raw() {
		if !strings.HasPrefix(k, omni.SystemLabelPrefix) {
			annotations[k] = v
		}
	}

	return models.Descriptors{
		Labels:      labels,
		Annotations: annotations,
	}
}

// collectInstallDiskConfigs looks up the machine-scoped install disk selection of every machine set node.
func collectInstallDiskConfigs(
	ctx context.Context, st state.State, machineSetNodes map[string][]*omni.MachineSetNode,
) (map[string]*omni.MachineInstallDiskConfig, error) {
	installDiskConfigs := map[string]*omni.MachineInstallDiskConfig{}

	for _, machineSetNodesOfSet := range machineSetNodes {
		for _, machineSetNode := range machineSetNodesOfSet {
			installDiskConfig, err := safe.StateGetByID[*omni.MachineInstallDiskConfig](ctx, st, machineSetNode.Metadata().ID())
			if err != nil && !state.IsNotFoundError(err) {
				return nil, fmt.Errorf("error getting install disk config for machine set node %q: %w", machineSetNode.Metadata().ID(), err)
			}

			if installDiskConfig != nil {
				installDiskConfigs[machineSetNode.Metadata().ID()] = installDiskConfig
			}
		}
	}

	return installDiskConfigs, nil
}

//nolint:gocyclo,cyclop
func collectClusterResources(ctx context.Context, st state.State, clusterID string, includeKernelArgs bool) (clusterResources, error) {
	cluster, err := safe.StateGetByID[*omni.Cluster](ctx, st, clusterID)
	if err != nil {
		return clusterResources{}, fmt.Errorf("error getting cluster %q: %w", clusterID, err)
	}

	// Omni before 1.15 does not know this type and refuses the read
	versionContractRes, err := template.FindResource(ctx, st, *omni.NewClusterConfigVersionContract(clusterID).Metadata())
	if err != nil {
		return clusterResources{}, fmt.Errorf("error getting Talos config contract of cluster %q: %w", clusterID, err)
	}

	versionContract, ok := versionContractRes.(*omni.ClusterConfigVersionContract)
	if versionContractRes != nil && !ok {
		return clusterResources{}, fmt.Errorf("unexpected type %T of the Talos config contract of cluster %q", versionContractRes, clusterID)
	}

	machineSetList, err := safe.StateListAll[*omni.MachineSet](ctx, st, state.WithLabelQuery(resource.LabelEqual(omni.LabelCluster, clusterID)))
	if err != nil {
		return clusterResources{}, fmt.Errorf("error listing machine sets of cluster %q: %w", clusterID, err)
	}

	machineSetIDToMachineSet := listToMap(machineSetList, func(machineSet *omni.MachineSet) resource.ID {
		return machineSet.Metadata().ID()
	})

	machineSetNodeList, err := safe.StateListAll[*omni.MachineSetNode](ctx, st, state.WithLabelQuery(resource.LabelEqual(omni.LabelCluster, clusterID)))
	if err != nil {
		return clusterResources{}, fmt.Errorf("error listing machine set nodes of cluster %q: %w", clusterID, err)
	}

	machineSetNodes := make(map[string][]*omni.MachineSetNode, machineSetNodeList.Len())
	machineKernelArgs := make(map[string]*omni.KernelArgs, machineSetNodeList.Len())

	for machineSetNode := range machineSetNodeList.All() {
		machineSetLabel, ok := machineSetNode.Metadata().Labels().Get(omni.LabelMachineSet)
		if !ok {
			return clusterResources{}, fmt.Errorf("machine set node %q has no machine set label", machineSetNode.Metadata().ID())
		}

		machineSet, ok := machineSetIDToMachineSet[machineSetLabel]
		if !ok {
			return clusterResources{}, fmt.Errorf("unexpected machine set label %q", machineSetLabel)
		}

		allocationConfig := omni.GetMachineAllocation(machineSet)

		// skip the node if its machine set picks machines automatically
		if allocationConfig != nil {
			continue
		}

		machineSetNodes[machineSetLabel] = append(machineSetNodes[machineSetLabel], machineSetNode)

		if !includeKernelArgs {
			continue
		}

		var kernelArgs *omni.KernelArgs

		if kernelArgs, err = safe.StateGetByID[*omni.KernelArgs](ctx, st, machineSetNode.Metadata().ID()); err != nil && !state.IsNotFoundError(err) {
			return clusterResources{}, fmt.Errorf("error getting kernel args for machine set node %q: %w", machineSetNode.Metadata().ID(), err)
		}

		if kernelArgs != nil {
			machineKernelArgs[machineSetNode.Metadata().ID()] = kernelArgs
		}
	}

	installDiskConfigs, err := collectInstallDiskConfigs(ctx, st, machineSetNodes)
	if err != nil {
		return clusterResources{}, err
	}

	patches, err := collectResourceLayers[*omni.ConfigPatch](ctx, st, clusterID, nil)
	if err != nil {
		return clusterResources{}, err
	}

	extensions, err := collectResourceLayers[*omni.ExtensionsConfiguration](ctx, st, clusterID, nil)
	if err != nil {
		return clusterResources{}, err
	}

	healthchecks, err := collectResourceLayers[*omni.KubernetesHealthCheck](ctx, st, clusterID, nil)
	if err != nil {
		return clusterResources{}, err
	}

	manifestList, err := safe.StateListAll[*omni.KubernetesManifestGroup](ctx, st, state.WithLabelQuery(resource.LabelEqual(omni.LabelCluster, clusterID)))
	if err != nil {
		return clusterResources{}, fmt.Errorf("error listing kubernetes manifests of cluster %q: %w", clusterID, err)
	}

	manifests := make([]*omni.KubernetesManifestGroup, 0, manifestList.Len())

	for manifest := range manifestList.All() {
		// skip manifests with an owner, as they are not user-defined
		if manifest.Metadata().Owner() != "" {
			continue
		}

		manifests = append(manifests, manifest)
	}

	return clusterResources{
		cluster:            cluster,
		versionContract:    versionContract,
		machineSets:        slices.AppendSeq(make([]*omni.MachineSet, 0, machineSetList.Len()), machineSetList.All()),
		machineSetNodes:    machineSetNodes,
		kernelArgs:         machineKernelArgs,
		patches:            patches,
		extensions:         extensions,
		healthchecks:       healthchecks,
		installDiskConfigs: installDiskConfigs,
		manifests:          manifests,
	}, nil
}

func transformManifestsToModels(manifests []*omni.KubernetesManifestGroup) (models.KubernetesManifestsList, error) {
	if len(manifests) == 0 {
		return nil, nil
	}

	// sort by resource ID (which is name-based) for a deterministic, stable export order;
	// manifest apply order doesn't depend on declaration order, so this doesn't need to match the original list order
	slices.SortFunc(manifests, func(a, b *omni.KubernetesManifestGroup) int {
		return strings.Compare(a.Metadata().ID(), b.Metadata().ID())
	})

	result := make(models.KubernetesManifestsList, 0, len(manifests))

	for _, manifest := range manifests {
		m, err := transformManifestToModel(manifest)
		if err != nil {
			return nil, err
		}

		result = append(result, m)
	}

	return result, nil
}

func transformManifestToModel(manifest *omni.KubernetesManifestGroup) (models.KubernetesManifest, error) {
	buffer, err := manifest.TypedSpec().Value.GetUncompressedData()
	if err != nil {
		return models.KubernetesManifest{}, err
	}

	defer buffer.Free()

	raw := append([]byte(nil), buffer.Data()...)

	name, ok := manifest.Metadata().Annotations().Get(omni.KubernetesManifestName)
	if !ok {
		return models.KubernetesManifest{}, fmt.Errorf("manifest %q has no name annotation", manifest.Metadata().ID())
	}

	descriptors := getUserDescriptors(manifest)

	// the "name" annotation is set internally by the manifest translator,
	// remove it as it's already extracted into the Name field.
	delete(descriptors.Annotations, omni.KubernetesManifestName)

	return models.KubernetesManifest{
		Name:        name,
		Mode:        models.KubernetesManifestMode(manifest.TypedSpec().Value.Mode),
		Inline:      models.NewInlineContentBytes(raw),
		Descriptors: descriptors,
	}, nil
}

func transformKubernetesHealthChecksToModels(healthchecks []*omni.KubernetesHealthCheck) models.KubernetesHealthCheckList {
	if len(healthchecks) == 0 {
		return nil
	}

	slices.SortFunc(healthchecks, func(a, b *omni.KubernetesHealthCheck) int {
		return strings.Compare(a.Metadata().ID(), b.Metadata().ID())
	})

	result := make(models.KubernetesHealthCheckList, 0, len(healthchecks))

	for _, h := range healthchecks {
		spec := h.TypedSpec().Value

		model := models.KubernetesHealthCheck{
			Descriptors: getUserDescriptors(h),
			IDOverride:  h.Metadata().ID(),
			Interval:    spec.GetInterval().AsDuration(),
		}

		if spec.GetJob() != "" {
			model.Job = models.NewInlineContentBytes([]byte(spec.GetJob()))
		}

		result = append(result, model)
	}

	return result
}

func transformExtensions(extensions []*omni.ExtensionsConfiguration) models.OptionalList {
	if len(extensions) == 0 {
		// No extensions configuration at this level: leave the list unset.
		return models.OptionalList{}
	}

	// An extensions configuration exists at this level: export the list explicitly, even when it
	// is empty, so that a re-applied template keeps clearing the extensions instead of falling back
	// to the machine's initially discovered set.
	return models.NewOptionalList(extensions[0].TypedSpec().Value.Extensions)
}

type layeredResources[T meta.ResourceWithRD] struct {
	machineSet     map[string][]T
	clusterMachine map[string][]T
	cluster        []T
}

func collectResourceLayers[T meta.ResourceWithRD](ctx context.Context, st state.State, clusterID string, callback func(res T) bool) (*layeredResources[T], error) {
	resources, err := safe.StateListAll[T](ctx, st, state.WithLabelQuery(resource.LabelEqual(omni.LabelCluster, clusterID)))
	if err != nil {
		return nil, fmt.Errorf("error listing config patches of cluster %q: %w", clusterID, err)
	}

	res := &layeredResources[T]{
		cluster:        make([]T, 0, resources.Len()),
		machineSet:     make(map[string][]T, resources.Len()),
		clusterMachine: make(map[string][]T, resources.Len()),
	}

	resources.ForEach(func(item T) {
		_, programmaticallyCreatedMachineSetNode := item.Metadata().Labels().Get(omni.LabelManagedByMachineSetNodeController)

		// skip the resources with an owner, as they are not user-defined
		if item.Metadata().Owner() != "" || programmaticallyCreatedMachineSetNode {
			return
		}

		if callback != nil && callback(item) {
			return
		}

		if clusterMachineLabel, ok := item.Metadata().Labels().Get(omni.LabelClusterMachine); ok {
			res.clusterMachine[clusterMachineLabel] = append(res.clusterMachine[clusterMachineLabel], item)

			return
		}

		if machineSetLabel, ok := item.Metadata().Labels().Get(omni.LabelMachineSet); ok {
			res.machineSet[machineSetLabel] = append(res.machineSet[machineSetLabel], item)

			return
		}

		res.cluster = append(res.cluster, item)
	})

	return res, nil
}

func listToMap[K comparable, T resource.Resource](list safe.List[T], keyFunc func(T) K) map[K]T {
	result := make(map[K]T, list.Len())

	for value := range list.All() {
		result[keyFunc(value)] = value
	}

	return result
}
