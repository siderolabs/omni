// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package omni

import (
	"context"
	"fmt"
	"strconv"

	"github.com/blang/semver/v4"
	"github.com/cosi-project/runtime/pkg/controller"
	"github.com/cosi-project/runtime/pkg/controller/generic/qtransform"
	"github.com/cosi-project/runtime/pkg/resource"
	"github.com/cosi-project/runtime/pkg/safe"
	"github.com/cosi-project/runtime/pkg/state"
	"github.com/siderolabs/gen/xerrors"
	"github.com/siderolabs/talos/pkg/machinery/config"
	"go.uber.org/zap"

	"github.com/siderolabs/omni/client/api/omni/specs"
	"github.com/siderolabs/omni/client/pkg/omni/resources"
	"github.com/siderolabs/omni/client/pkg/omni/resources/omni"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/helpers"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/omni/internal/mappers"
)

// ClusterStatusController manages ClusterStatus resource lifecycle.
//
// ClusterStatusController aggregates the cluster state based on the cluster machines states.
type ClusterStatusController struct {
	*qtransform.QController[*omni.Cluster, *omni.ClusterStatus]

	embeddedDiscoveryServiceEnabled bool
}

// ClusterStatusControllerName is the name of the ClusterStatusController.
const ClusterStatusControllerName = "ClusterStatusController"

// NewClusterStatusController initializes ClusterStatusController.
func NewClusterStatusController(embeddedDiscoveryServiceEnabled bool) *ClusterStatusController {
	ctrl := &ClusterStatusController{
		embeddedDiscoveryServiceEnabled: embeddedDiscoveryServiceEnabled,
	}

	ctrl.QController = qtransform.NewQController(
		qtransform.Settings[*omni.Cluster, *omni.ClusterStatus]{
			Name: ClusterStatusControllerName,
			MapMetadataFunc: func(cluster *omni.Cluster) *omni.ClusterStatus {
				return omni.NewClusterStatus(cluster.Metadata().ID())
			},
			UnmapMetadataFunc: func(clusterStatus *omni.ClusterStatus) *omni.Cluster {
				return omni.NewCluster(clusterStatus.Metadata().ID())
			},
			TransformExtraOutputFunc: ctrl.reconcile,
		},
		qtransform.WithExtraMappedInput[*omni.LoadBalancerStatus](
			qtransform.MapperSameID[*omni.Cluster](),
		),
		qtransform.WithExtraMappedInput[*omni.MachineSetStatus](
			mappers.MapByClusterLabel[*omni.Cluster](),
		),
		qtransform.WithExtraMappedInput[*omni.ControlPlaneStatus](
			mappers.MapByClusterLabel[*omni.Cluster](),
		),
		qtransform.WithExtraMappedInput[*omni.ClusterSecrets](
			qtransform.MapperSameID[*omni.Cluster](),
		),
		qtransform.WithExtraMappedInput[*omni.ClusterConfigVersion](
			qtransform.MapperSameID[*omni.Cluster](),
		),
		qtransform.WithIgnoreTeardownUntil(), // keep ClusterStatus alive until every other controller is done with Cluster
	)

	return ctrl
}

//nolint:gocognit,gocyclo,cyclop,maintidx
func (ctrl *ClusterStatusController) reconcile(ctx context.Context, r controller.ReaderWriter, logger *zap.Logger, cluster *omni.Cluster, clusterStatus *omni.ClusterStatus) error {
	clusterConfigVersion, err := safe.ReaderGetByID[*omni.ClusterConfigVersion](ctx, r, cluster.Metadata().ID())
	if err != nil && !state.IsNotFoundError(err) {
		return err
	}

	var configVersion, initialVersion string

	if clusterConfigVersion != nil {
		configVersion = clusterConfigVersion.TypedSpec().Value.Version
		initialVersion = clusterConfigVersion.TypedSpec().Value.InitialVersion
	}

	// InitialTalosVersion is the initial version contract, pinned once and never changed.
	initialTalosVersion := clusterStatus.TypedSpec().Value.GetInitialTalosVersion()
	if initialTalosVersion == "" {
		initialTalosVersion = initialVersion
	}

	if configVersion == "" && cluster.Metadata().Phase() == resource.PhaseRunning {
		return xerrors.NewTaggedf[qtransform.SkipReconcileTag]("config version is not set yet")
	}

	// ClusterConfigVersion is destroyed early in a cluster teardown, the last known contract is kept then
	if configVersion == "" {
		configVersion = clusterStatus.TypedSpec().Value.GetConfigVersionContract()
	}

	var (
		vc                    *config.VersionContract
		configVersionContract string
	)

	if configVersion != "" {
		if vc, err = config.ParseContractFromVersion(configVersion); err != nil {
			return fmt.Errorf("failed to parse Talos config contract: %w", err)
		}

		configVersionContract = vc.String()
	}

	list, err := safe.ReaderListAll[*omni.MachineSetStatus](
		ctx, r,
		state.WithLabelQuery(resource.LabelEqual(omni.LabelCluster, cluster.Metadata().ID())),
	)
	if err != nil {
		return err
	}

	for status := range list.All() {
		switch status.Metadata().Phase() {
		case resource.PhaseRunning:
			if !status.Metadata().Finalizers().Has(ClusterStatusControllerName) {
				if err = r.AddFinalizer(ctx, status.Metadata(), ClusterStatusControllerName); err != nil {
					return err
				}
			}
		case resource.PhaseTearingDown:
			if status.Metadata().Finalizers().Has(ClusterStatusControllerName) {
				if err = r.RemoveFinalizer(ctx, status.Metadata(), ClusterStatusControllerName); err != nil {
					return err
				}
			}
		}
	}

	lbStatus, err := safe.ReaderGetByID[*omni.LoadBalancerStatus](ctx, r, cluster.Metadata().ID())
	if err != nil && !state.IsNotFoundError(err) {
		return err
	}

	clusterSecrets, err := safe.ReaderGetByID[*omni.ClusterSecrets](ctx, r, cluster.Metadata().ID())
	if err != nil && !state.IsNotFoundError(err) {
		return err
	}

	cpStatusReady := false

	clusterIsAvailable := false
	cpMachineSetHealthy := false
	allMachineSetsReady := true
	clusterHasConnectedControlPlanes := false

	nonEmptyMachineSets := 0
	enterpriseMachineSets := 0

	machines := specs.Machines{}

	phases := map[specs.MachineSetPhase]int{}

	for mss := range list.All() {
		machineSetStatus := mss.TypedSpec().Value
		// If machineset is being destroyed or scaled down and has zero machines, treat it as if it does not exist.
		if machineSetStatus.GetMachines().Total == 0 && (machineSetStatus.Phase == specs.MachineSetPhase_Destroying || machineSetStatus.Phase == specs.MachineSetPhase_ScalingDown) {
			continue
		}

		machines.Total += machineSetStatus.GetMachines().GetTotal()
		machines.Healthy += machineSetStatus.GetMachines().GetHealthy()
		machines.Requested += machineSetStatus.GetMachines().GetRequested()
		machines.Connected += machineSetStatus.GetMachines().GetConnected()

		_, isControlPlane := mss.Metadata().Labels().Get(omni.LabelControlPlaneRole)
		if isControlPlane {
			var cpStatus *omni.ControlPlaneStatus

			cpStatus, err = safe.ReaderGet[*omni.ControlPlaneStatus](
				ctx, r,
				resource.NewMetadata(resources.DefaultNamespace, omni.ControlPlaneStatusType, mss.Metadata().ID(), resource.VersionUndefined),
			)
			if err != nil && !state.IsNotFoundError(err) {
				return err
			}

			if cpStatus != nil && len(cpStatus.TypedSpec().Value.Conditions) > 0 {
				cpStatusReady = true

				for _, condition := range cpStatus.TypedSpec().Value.Conditions {
					cpStatusReady = cpStatusReady && condition.Status == specs.ControlPlaneStatusSpec_Condition_Ready
				}
			}

			if machineSetStatus.GetMachines().GetTotal() > 0 {
				clusterIsAvailable = true
			}

			if machineSetStatus.Phase == specs.MachineSetPhase_Running && machineSetStatus.Ready {
				cpMachineSetHealthy = true
			}

			if machineSetStatus.GetMachines().GetConnected() > 0 {
				clusterHasConnectedControlPlanes = true
			}
		}

		// machine sets without machines carry no enterprise label, so they are skipped here as well,
		// otherwise a machine set scaled down to zero would drop the label from the whole cluster
		if machineSetStatus.GetMachines().GetTotal() > 0 {
			nonEmptyMachineSets++

			if _, enterprise := mss.Metadata().Labels().Get(omni.LabelEnterprise); enterprise {
				enterpriseMachineSets++
			}
		}

		phases[machineSetStatus.Phase]++

		allMachineSetsReady = allMachineSetsReady && machineSetStatus.Ready
	}

	phase := specs.ClusterStatusSpec_UNKNOWN

	switch {
	case cluster.Metadata().Phase() == resource.PhaseTearingDown:
		phase = specs.ClusterStatusSpec_DESTROYING
	case len(phases) == 1 && phases[specs.MachineSetPhase_Destroying] > 0:
		// all destroying
		phase = specs.ClusterStatusSpec_DESTROYING
	case phases[specs.MachineSetPhase_ScalingUp] > 0:
		// at least one scaling up
		phase = specs.ClusterStatusSpec_SCALING_UP
	case phases[specs.MachineSetPhase_ScalingDown] > 0 || phases[specs.MachineSetPhase_Destroying] > 0:
		// at least one scaling down
		phase = specs.ClusterStatusSpec_SCALING_DOWN
	case phases[specs.MachineSetPhase_Running] > 0 || phases[specs.MachineSetPhase_Reconfiguring] > 0 ||
		phases[specs.MachineSetPhase_Upgrading] > 0:
		// some running/reconfiguration
		phase = specs.ClusterStatusSpec_RUNNING
	}

	useEmbeddedDiscoveryService, disablePublicDiscoveryService, err := ctrl.resolveDiscoveryServices(cluster, vc)
	if err != nil {
		return fmt.Errorf("failed to determine which discovery services should be used: %w", err)
	}

	clusterStatus.TypedSpec().Value = &specs.ClusterStatusSpec{
		Available:                     clusterIsAvailable,
		Ready:                         allMachineSetsReady && phase == specs.ClusterStatusSpec_RUNNING,
		KubernetesAPIReady:            lbStatus != nil && lbStatus.TypedSpec().Value.Healthy,
		ControlplaneReady:             cpStatusReady && cpMachineSetHealthy,
		Phase:                         phase,
		Machines:                      &machines,
		HasConnectedControlPlanes:     clusterHasConnectedControlPlanes,
		UseEmbeddedDiscoveryService:   useEmbeddedDiscoveryService,
		DisablePublicDiscoveryService: disablePublicDiscoveryService,
		TalosVersion:                  cluster.TypedSpec().Value.GetTalosVersion(),
		KubernetesVersion:             cluster.TypedSpec().Value.GetKubernetesVersion(),
		InitialTalosVersion:           initialTalosVersion,
		ConfigVersionContract:         configVersionContract,
		KubernetesEnabled:             omni.IsKubernetesEnabled(cluster),
		EtcdEnabled:                   omni.IsEtcdEnabled(cluster),
	}

	helpers.CopyUserLabels(clusterStatus, cluster.Metadata().Labels().Raw())

	// the cluster is enterprise only if every one of its machines runs Talos Enterprise;
	// a cluster without machines is never enterprise
	if nonEmptyMachineSets > 0 && enterpriseMachineSets == nonEmptyMachineSets {
		clusterStatus.Metadata().Labels().Set(omni.LabelEnterprise, "")
	} else {
		clusterStatus.Metadata().Labels().Delete(omni.LabelEnterprise)
	}

	if clusterSecrets != nil {
		ctrl.handleClusterSecretsTaint(clusterSecrets, clusterStatus, vc != nil && vc.EtcdMultidocConfig() && omni.IsEtcdEnabled(cluster), logger)
	}

	if _, locked := cluster.Metadata().Annotations().Get(omni.ClusterLocked); locked {
		clusterStatus.Metadata().Annotations().Set(omni.ClusterLocked, "")
	} else {
		clusterStatus.Metadata().Annotations().Delete(omni.ClusterLocked)
	}

	return nil
}

// resolveDiscoveryServices computes the final discovery decision from the feature toggles, the cluster Talos version
// and the Omni instance configuration.
func (ctrl *ClusterStatusController) resolveDiscoveryServices(cluster *omni.Cluster, vc *config.VersionContract) (useEmbedded, disablePublic bool, err error) {
	features := cluster.TypedSpec().Value.GetFeatures()

	useEmbedded = features.GetUseEmbeddedDiscoveryService() && ctrl.embeddedDiscoveryServiceEnabled
	if useEmbedded {
		version, vErr := semver.ParseTolerant(cluster.TypedSpec().Value.GetTalosVersion())
		if vErr != nil {
			return false, false, vErr
		}

		if version.LT(semver.MustParse("1.5.0")) {
			useEmbedded = false
		}
	}

	// a nil contract means "current" to the machinery, so it is checked here
	multidoc := vc != nil && vc.DiscoveryServiceMultidocConfig()

	// The public service is only turned off alongside a resolved embedded one. The pair is validated when the
	// cluster is written, but the instance-wide embedded toggle can be turned off later without any cluster write
	// to re-validate, and dropping both would leave the cluster with no discovery service at all.
	if multidoc && useEmbedded {
		return true, features.GetDisablePublicDiscoveryService(), nil
	}

	return useEmbedded, false, nil
}

func (ctrl *ClusterStatusController) handleClusterSecretsTaint(
	clusterSecrets *omni.ClusterSecrets,
	clusterStatus *omni.ClusterStatus,
	etcdCARotationRequired bool,
	logger *zap.Logger,
) {
	talosCARotatedTimestamp, talosCARotated := clusterSecrets.Metadata().Annotations().Get(omni.RotateTalosCATimestamp)
	k8sCARotatedTimestamp, k8sCARotated := clusterSecrets.Metadata().Annotations().Get(omni.RotateKubernetesCATimestamp)

	if _, breakGlass := clusterStatus.Metadata().Annotations().Get(omni.TaintedByBreakGlassTimestamp); breakGlass {
		ctrl.handleBreakGlassTaint(clusterStatus, talosCARotatedTimestamp, talosCARotated, k8sCARotatedTimestamp, k8sCARotated, logger)
	}

	if clusterSecrets.TypedSpec().Value.Imported {
		_, etcdCARotated := clusterSecrets.Metadata().Annotations().Get(omni.RotateEtcdCATimestamp)

		if talosCARotated && k8sCARotated && (etcdCARotated || !etcdCARotationRequired) {
			clusterStatus.Metadata().Labels().Delete(omni.LabelClusterTaintedByImporting)
		} else {
			clusterStatus.Metadata().Labels().Set(omni.LabelClusterTaintedByImporting, "")
		}
	}
}

func (ctrl *ClusterStatusController) handleBreakGlassTaint(
	clusterStatus *omni.ClusterStatus,
	talosCARotatedTimestamp string, talosCARotated bool,
	k8sCARotatedTimestamp string, k8sCARotated bool,
	logger *zap.Logger,
) {
	if !talosCARotated || !k8sCARotated {
		return
	}

	breakGlassTimestamp, _ := clusterStatus.Metadata().Annotations().Get(omni.TaintedByBreakGlassTimestamp)
	if breakGlassTimestamp == "" {
		breakGlassTimestamp = "0"
	}

	breakGlassTimestampInt, err := strconv.Atoi(breakGlassTimestamp)
	if err != nil {
		logger.Warn("failed to parse break glass timestamp", zap.Error(err))

		return
	}

	talosCARotatedTimestampInt, err := strconv.Atoi(talosCARotatedTimestamp)
	if err != nil {
		logger.Warn("failed to parse Talos CA rotation timestamp", zap.Error(err))

		return
	}

	k8sCARotatedTimestampInt, err := strconv.Atoi(k8sCARotatedTimestamp)
	if err != nil {
		logger.Warn("failed to parse Kubernetes CA rotation timestamp", zap.Error(err))

		return
	}

	if talosCARotatedTimestampInt > breakGlassTimestampInt && k8sCARotatedTimestampInt > breakGlassTimestampInt {
		clusterStatus.Metadata().Labels().Delete(omni.LabelClusterTaintedByBreakGlass)
		clusterStatus.Metadata().Annotations().Delete(omni.TaintedByBreakGlassTimestamp)
	}
}
