// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

// Package talosupgrade contains controllers related to Talos upgrade process.
package talosupgrade

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/cosi-project/runtime/pkg/controller"
	"github.com/cosi-project/runtime/pkg/controller/generic/qtransform"
	"github.com/cosi-project/runtime/pkg/resource"
	"github.com/cosi-project/runtime/pkg/safe"
	"github.com/cosi-project/runtime/pkg/state"
	"github.com/gertd/go-pluralize"
	"github.com/siderolabs/gen/xerrors"
	"github.com/siderolabs/gen/xiter"
	"github.com/siderolabs/gen/xslices"
	"github.com/siderolabs/go-pointer"
	"go.uber.org/zap"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	v1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8syaml "k8s.io/apimachinery/pkg/util/yaml"

	"github.com/siderolabs/omni/client/api/omni/specs"
	"github.com/siderolabs/omni/client/pkg/omni/resources/omni"
	"github.com/siderolabs/omni/internal/backend/runtime/kubernetes"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/helpers"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/omni/internal/mappers"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/omni/internal/talos"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/omni/machineconfig"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/uncached"
	"github.com/siderolabs/omni/internal/backend/talos/lifecycle"
)

// KubernetesRuntime provides kubernetes cluster access capabilities.
type KubernetesRuntime interface {
	GetClient(ctx context.Context, cluster string) (*kubernetes.Client, error)
}

// TalosUpgradeStatusController manages TalosUpgradeStatus performing a Talos upgrade.
//
// TalosUpgradeStatusController manages Talos OS (Talos) version upgrades in the cluster.
type TalosUpgradeStatusController struct {
	*qtransform.QController[*omni.Cluster, *omni.TalosUpgradeStatus]
	kubernetesRuntime KubernetesRuntime
}

// TalosUpgradeStatusControllerName is the name of TalosUpgradeStatusController.
const TalosUpgradeStatusControllerName = "TalosUpgradeStatusController"

type outdatedMachines struct {
	all       map[string]*omni.ClusterMachine
	upgrading []string
}

// NewStatusController initializes TalosUpgradeStatusController.
func NewStatusController(kubernetesRuntime KubernetesRuntime) *TalosUpgradeStatusController {
	ctrl := &TalosUpgradeStatusController{
		kubernetesRuntime: kubernetesRuntime,
	}

	ctrl.QController = qtransform.NewQController(
		qtransform.Settings[*omni.Cluster, *omni.TalosUpgradeStatus]{
			Name: TalosUpgradeStatusControllerName,
			MapMetadataFunc: func(cluster *omni.Cluster) *omni.TalosUpgradeStatus {
				return omni.NewTalosUpgradeStatus(cluster.Metadata().ID())
			},
			UnmapMetadataFunc: func(upgradeStatus *omni.TalosUpgradeStatus) *omni.Cluster {
				return omni.NewCluster(upgradeStatus.Metadata().ID())
			},
			TransformExtraOutputFunc: ctrl.transform,
			FinalizerRemovalExtraOutputFunc: func(ctx context.Context, r controller.ReaderWriter, _ *zap.Logger, cluster *omni.Cluster) error {
				// uncached, as one written just before would be missed and left behind once the cluster is gone
				clusterMachineTalosVersions, err := safe.ReaderListAll[*omni.ClusterMachineTalosVersion](ctx, uncached.Reader(r),
					state.WithLabelQuery(resource.LabelEqual(omni.LabelCluster, cluster.Metadata().ID())))
				if err != nil {
					return err
				}

				ready, err := helpers.TeardownAndDestroyAll(ctx, r, clusterMachineTalosVersions.Pointers())
				if err != nil {
					return err
				}

				if !ready {
					return xerrors.NewTaggedf[qtransform.SkipReconcileTag]("cluster machine Talos versions are still tearing down")
				}

				ready, err = helpers.TeardownAndDestroy(ctx, r, omni.NewUpgradeRollout(cluster.Metadata().ID()).Metadata())
				if err != nil {
					return err
				}

				if !ready {
					return xerrors.NewTaggedf[qtransform.SkipReconcileTag]("upgrade rollout %q tearing down", omni.NewUpgradeRollout(cluster.Metadata().ID()).Metadata().ID())
				}

				healthCheckStatuses, err := safe.ReaderListAll[*omni.KubernetesHealthCheckStatus](ctx, r, state.WithLabelQuery(resource.LabelEqual(omni.LabelCluster, cluster.Metadata().ID())))
				if err != nil {
					return err
				}

				ready, err = helpers.TeardownAndDestroyAll(ctx, r, healthCheckStatuses.Pointers())
				if err != nil {
					return err
				}

				if !ready {
					return xerrors.NewTaggedf[qtransform.SkipReconcileTag]("healthcheck statuses are still tearing down")
				}

				return nil
			},
		},
		qtransform.WithExtraMappedInput[*omni.TalosVersion](
			func(ctx context.Context, _ *zap.Logger, r controller.QRuntime, _ controller.ReducedResourceMetadata) ([]resource.Pointer, error) {
				// reconcile all cluster TalosUpgradeStatus on TalosVersion changes
				clusters, err := safe.ReaderListAll[*omni.Cluster](ctx, r)
				if err != nil {
					return nil, err
				}

				return slices.Collect(clusters.Pointers()), nil
			},
		),
		qtransform.WithExtraMappedInput[*omni.ClusterMachineStatus](
			mappers.MapByClusterLabel[*omni.Cluster](),
		),
		qtransform.WithExtraMappedInput[*omni.MachineSetNode](
			mappers.MapByClusterLabel[*omni.Cluster](),
		),
		qtransform.WithExtraMappedInput[*omni.ClusterMachine](
			mappers.MapByClusterLabel[*omni.Cluster](),
		),
		qtransform.WithExtraMappedInput[*omni.SchematicConfiguration](
			mappers.MapByClusterLabel[*omni.Cluster](),
		),
		qtransform.WithExtraMappedInput[*omni.MachinePendingUpdates](
			mappers.MapByClusterLabel[*omni.Cluster](),
		),
		qtransform.WithExtraMappedInput[*omni.ClusterMachineConfigStatus](
			mappers.MapByClusterLabel[*omni.Cluster](),
		),
		qtransform.WithExtraMappedInput[*omni.MachineSet](
			mappers.MapByClusterLabel[*omni.Cluster](),
		),
		qtransform.WithExtraMappedInput[*omni.KubernetesHealthCheck](
			mappers.MapByClusterLabel[*omni.Cluster](),
		),
		qtransform.WithExtraOutputs(
			controller.Output{
				Type: omni.ClusterMachineTalosVersionType,
				Kind: controller.OutputExclusive,
			},
		),
		qtransform.WithExtraOutputs(
			controller.Output{
				Type: omni.UpgradeRolloutType,
				Kind: controller.OutputExclusive,
			},
		),
		qtransform.WithExtraOutputs(
			controller.Output{
				Type: omni.KubernetesHealthCheckStatusType,
				Kind: controller.OutputExclusive,
			},
		),
	)

	return ctrl
}

//nolint:gocognit,gocyclo,cyclop
func (ctrl *TalosUpgradeStatusController) reconcileStatus(ctx context.Context, r controller.ReaderWriter,
	clusterMachines safe.List[*omni.ClusterMachine], outdatedMachines *outdatedMachines,
	cluster *omni.Cluster, upgradeStatus *omni.TalosUpgradeStatus,
) error {
	machineSetNodes, err := safe.ReaderListAll[*omni.MachineSetNode](ctx, r, state.WithLabelQuery(resource.LabelEqual(omni.LabelCluster, cluster.Metadata().ID())))
	if err != nil {
		return err
	}

	machineSetNodeMap := xslices.ToMap(slices.Collect(machineSetNodes.All()), func(r *omni.MachineSetNode) (string, *omni.MachineSetNode) {
		return r.Metadata().ID(), r
	})

	talosVersion := cluster.TypedSpec().Value.TalosVersion

	// if not reverting to the previous successful version, perform pre-checks on each step
	versionMismatch := talosVersion != upgradeStatus.TypedSpec().Value.LastUpgradeVersion
	schematicUpdates := false

	pendingUpdates, err := safe.ReaderListAll[*omni.MachinePendingUpdates](ctx, r, state.WithLabelQuery(
		resource.LabelEqual(omni.LabelCluster, cluster.Metadata().ID()),
	))
	if err != nil {
		return err
	}

	clusterMachineTalosVersions, err := safe.ReaderListAll[*omni.ClusterMachineTalosVersion](ctx, uncached.Reader(r), state.WithLabelQuery(
		resource.LabelEqual(omni.LabelCluster, cluster.Metadata().ID()),
	))
	if err != nil {
		return err
	}

	acceptedIDs := xslices.ToMap(slices.Collect(clusterMachineTalosVersions.All()), func(res *omni.ClusterMachineTalosVersion) (string, []string) {
		return res.Metadata().ID(), res.TypedSpec().Value.AcceptedIds
	})

	var (
		pendingMachines       int
		lockedPendingMachines int
	)

	for pendingUpdate := range pendingUpdates.All() {
		if pendingUpdate.TypedSpec().Value.Upgrade == nil {
			continue
		}

		if pendingUpdate.TypedSpec().Value.Upgrade.FromSchematic == "" ||
			pendingUpdate.TypedSpec().Value.Upgrade.FromVersion == "" {
			continue
		}

		msn, ok := machineSetNodeMap[pendingUpdate.Metadata().ID()]
		if ok {
			_, locked := msn.Metadata().Annotations().Get(omni.MachineLocked)
			if locked {
				lockedPendingMachines++
			}
		}

		pendingMachines++

		// Going back to an older Talos version can also change the schematic, as the form of the join config differs between versions
		// (e.g., Talos 1.12 carries the SideroLink documents in the embedded machine config, while Talos 1.11 does not support it and uses kernel args).
		//
		// Since this can be a revert, such a schematic change is accepted and not counted as a schematic update.
		//
		// Counting it would treat the revert as a regular rollout, which waits for a healthy cluster, so a revert of a broken cluster would be blocked.
		upgrade := pendingUpdate.TypedSpec().Value.Upgrade
		if !lifecycle.SchematicUpToDate(upgrade.FromSchematic, upgrade.ToSchematic, acceptedIDs[pendingUpdate.Metadata().ID()]) {
			schematicUpdates = true
		}
	}

	// exit early if there are no pending machines and no machines currently upgrading, setting the status to 'done'
	if pendingMachines == 0 && len(outdatedMachines.all) == 0 {
		upgradeStatus.TypedSpec().Value.Phase = specs.TalosUpgradeStatusSpec_Done
		upgradeStatus.TypedSpec().Value.Status = ""
		upgradeStatus.TypedSpec().Value.Step = ""
		upgradeStatus.TypedSpec().Value.CurrentUpgradeVersion = ""
		upgradeStatus.TypedSpec().Value.LastUpgradeVersion = talosVersion

		return nil
	}

	if versionMismatch {
		// set the status to 'upgrading' if there is a version mismatch
		upgradeStatus.TypedSpec().Value.Phase = specs.TalosUpgradeStatusSpec_Upgrading
		upgradeStatus.TypedSpec().Value.CurrentUpgradeVersion = talosVersion
	} else {
		upgradeStatus.TypedSpec().Value.CurrentUpgradeVersion = ""
	}

	totalMachines := clusterMachines.Len()

	currentMachine := min(totalMachines-pendingMachines+1, totalMachines)

	switch {
	case !versionMismatch && schematicUpdates:
		upgradeStatus.TypedSpec().Value.Phase = specs.TalosUpgradeStatusSpec_UpdatingMachineSchematics

		fallthrough
	case versionMismatch || schematicUpdates:
		if pendingMachines == 0 {
			upgradeStatus.TypedSpec().Value.Status = "updating"
		} else {
			upgradeStatus.TypedSpec().Value.Status = fmt.Sprintf("updating machines %d/%d", currentMachine, totalMachines)
		}
	default:
		upgradeStatus.TypedSpec().Value.Phase = specs.TalosUpgradeStatusSpec_Reverting
		upgradeStatus.TypedSpec().Value.Status = fmt.Sprintf("reverting update %d/%d", currentMachine, totalMachines)
	}

	if len(outdatedMachines.upgrading) > 0 {
		step, err := currentMachinesStep(ctx, r, outdatedMachines.upgrading)
		if err != nil {
			return err
		}

		upgradeStatus.TypedSpec().Value.Step = step

		return nil
	}

	if lockedPendingMachines == pendingMachines && lockedPendingMachines > 0 {
		upgradeStatus.TypedSpec().Value.Step = "all machines are locked"
		upgradeStatus.TypedSpec().Value.Status = "waiting for machines to be unlocked"
		upgradeStatus.TypedSpec().Value.PauseReason = specs.OperationPauseReason_OPERATION_PAUSE_REASON_MACHINES_LOCKED

		return nil
	}

	upgradeStatus.TypedSpec().Value.Step = "no machines are currently upgrading"

	return nil
}

// transform reconciles the Talos upgrade status of a cluster, the upgrade rollout and the healthcheck statuses.
func (ctrl *TalosUpgradeStatusController) transform(ctx context.Context, r controller.ReaderWriter, logger *zap.Logger,
	cluster *omni.Cluster, upgradeStatus *omni.TalosUpgradeStatus,
) error {
	clusterMachines, err := safe.ReaderListAll[*omni.ClusterMachine](ctx, r, state.WithLabelQuery(resource.LabelEqual(omni.LabelCluster, cluster.Metadata().ID())))
	if err != nil {
		return err
	}

	outdatedMachines, err := ctrl.filterOutdated(ctx, r, cluster, clusterMachines)
	if err != nil {
		return err
	}

	upgradeStatus.TypedSpec().Value.PauseReason = specs.OperationPauseReason_OPERATION_PAUSE_REASON_NONE

	if err = ctrl.reconcileStatus(ctx, r, clusterMachines, outdatedMachines, cluster, upgradeStatus); err != nil {
		return err
	}

	// a rollout held on the healthchecks only asks to be requeued: the rest of the reconcile still has to happen, the
	// requeue is returned once it's done
	rolloutErr := ctrl.updateRolloutState(ctx, r, logger, clusterMachines, outdatedMachines, cluster, upgradeStatus)
	if rolloutErr != nil && !isRequeueOnly(rolloutErr) {
		return rolloutErr
	}

	if err = ctrl.reconcileTalosVersions(ctx, r, cluster, clusterMachines); err != nil {
		return err
	}

	recheckInterval, err := ctrl.reconcileHealthCheckStatuses(ctx, r, logger, cluster, upgradeStatus)
	if err != nil {
		return err
	}

	if err = ctrl.reconcileUpgradeVersions(ctx, r, logger, cluster, upgradeStatus); err != nil {
		return err
	}

	if rolloutErr != nil {
		return rolloutErr
	}

	// a healthcheck runner is still going while the gate is skipped: nothing else re-triggers the
	// controller once it finishes, so poll it
	if recheckInterval > 0 {
		return controller.NewRequeueInterval(recheckInterval)
	}

	return nil
}

// isRequeueOnly reports whether err only asks for the reconcile to be repeated later, without reporting a failure.
func isRequeueOnly(err error) bool {
	requeue, ok := errors.AsType[*controller.RequeueError](err)

	return ok && requeue.Err() == nil
}

//nolint:gocognit,gocyclo,cyclop
func (ctrl *TalosUpgradeStatusController) updateRolloutState(ctx context.Context, r controller.ReaderWriter, logger *zap.Logger,
	clusterMachines safe.List[*omni.ClusterMachine], outdatedMachines *outdatedMachines, cluster *omni.Cluster, upgradeStatus *omni.TalosUpgradeStatus,
) error {
	clusterMachineStatuses, err := safe.ReaderListAll[*omni.ClusterMachineStatus](ctx, r, state.WithLabelQuery(
		resource.LabelEqual(omni.LabelCluster, cluster.Metadata().ID()),
	))
	if err != nil {
		return err
	}

	var (
		controlPlanesUpgrading bool
		notReadyMachinesCounts int32
	)

	holdingUpgradeLock := make(map[resource.ID]struct{}, clusterMachines.Len())

	for clusterMachine := range clusterMachines.All() {
		if clusterMachine.Metadata().Finalizers().Has(machineconfig.UpgradeFinalizer) {
			holdingUpgradeLock[clusterMachine.Metadata().ID()] = struct{}{}
		}
	}

	for clusterMachineStatus := range clusterMachineStatuses.All() {
		if _, ok := holdingUpgradeLock[clusterMachineStatus.Metadata().ID()]; ok {
			continue // its upgrade lock already takes one slot of the quota
		}

		if clusterMachineStatus.TypedSpec().Value.Stage != specs.ClusterMachineStatusSpec_RUNNING ||
			!clusterMachineStatus.TypedSpec().Value.Ready {
			notReadyMachinesCounts++
		}
	}

	for _, clusterMachine := range outdatedMachines.all {
		if _, ok := clusterMachine.Metadata().Labels().Get(omni.LabelControlPlaneRole); ok {
			controlPlanesUpgrading = true

			break
		}
	}

	// Gate the rollout on the cluster-wide healthchecks in between node upgrades: only while an upgrade is
	// actually in progress, when the cluster is otherwise healthy (all machines ready) and nothing is
	// currently upgrading.
	healthChecks := healthCheckResult{ready: true}

	// a cluster without Kubernetes has no workload cluster to run the healthchecks in
	gated := omni.IsKubernetesEnabled(cluster) && gatesOnHealthChecks(upgradeStatus.TypedSpec().Value.Phase)

	var hasHealthChecks bool

	if gated {
		healthchecks, listErr := safe.ReaderListAll[*omni.KubernetesHealthCheck](ctx, r, state.WithLabelQuery(resource.LabelEqual(omni.LabelCluster, cluster.Metadata().ID())))
		if listErr != nil {
			return listErr
		}

		hasHealthChecks = healthchecks.Len() > 0
	}

	gateRan := gated && notReadyMachinesCounts == 0 && len(outdatedMachines.upgrading) == 0 && len(holdingUpgradeLock) == 0

	if gateRan {
		healthChecks, err = ctrl.runHealthChecks(ctx, r, logger, cluster)
		if err != nil {
			return err
		}
	}

	holdForHealthChecks := gated && hasHealthChecks && !gateRan

	if err = safe.WriterModify(ctx, r, omni.NewUpgradeRollout(cluster.Metadata().ID()), func(res *omni.UpgradeRollout) error {
		// Hold the rollout (no upgrade quota for any machine set) until the cluster passes its healthchecks,
		// surfacing the reason so it's visible while the upgrade is paused.
		if !healthChecks.ready {
			res.TypedSpec().Value.MachineSetsUpgradeQuota = nil
			upgradeStatus.TypedSpec().Value.Step = healthChecks.reason

			return nil
		}

		if holdForHealthChecks {
			res.TypedSpec().Value.MachineSetsUpgradeQuota = nil

			return nil
		}

		var machineSets safe.List[*omni.MachineSet]

		machineSets, err = safe.ReaderListAll[*omni.MachineSet](ctx, r, state.WithLabelQuery(resource.LabelEqual(omni.LabelCluster, cluster.Metadata().ID())))
		if err != nil {
			return err
		}

		upgradeQuotas := make(map[string]int32, machineSets.Len())

		for machineSet := range machineSets.All() {
			quota := int32(omni.GetParallelism(machineSet.TypedSpec().Value.UpgradeStrategy, machineSet.TypedSpec().Value.UpgradeStrategyConfig, 1))

			// if reverting, ignore not ready machines
			if upgradeStatus.TypedSpec().Value.Phase != specs.TalosUpgradeStatusSpec_Reverting {
				quota -= notReadyMachinesCounts
			}

			if quota <= 0 {
				continue
			}

			_, isControlPlane := machineSet.Metadata().Labels().Get(omni.LabelControlPlaneRole)
			if isControlPlane || !controlPlanesUpgrading {
				upgradeQuotas[machineSet.Metadata().ID()] = quota
			}
		}

		res.TypedSpec().Value.MachineSetsUpgradeQuota = upgradeQuotas

		if len(res.TypedSpec().Value.MachineSetsUpgradeQuota) == 0 && upgradeStatus.TypedSpec().Value.Phase != specs.TalosUpgradeStatusSpec_Done {
			upgradeStatus.TypedSpec().Value.Step = "waiting for the cluster to be ready"
		}

		return nil
	}); err != nil {
		return err
	}

	// KubernetesHealthChecks are evaluated against the workload cluster, whose state does not feed back into Omni's
	// resources, so nothing would re-trigger this controller once the cluster recovers. Requeue to re-check.
	if !healthChecks.ready {
		return controller.NewRequeueInterval(healthChecks.interval)
	}

	return nil
}

// currentMachinesStep lists the upgrading machines by their node names, or by their IDs while the node name is not known yet.
func currentMachinesStep(ctx context.Context, r controller.Reader, machineIDs []string) (string, error) {
	names := make([]string, 0, len(machineIDs))

	for _, machineID := range machineIDs {
		clusterMachineStatus, err := safe.ReaderGetByID[*omni.ClusterMachineStatus](ctx, r, machineID)
		if err != nil && !state.IsNotFoundError(err) {
			return "", err
		}

		name := machineID

		if clusterMachineStatus != nil {
			if nodeName, _ := clusterMachineStatus.Metadata().Labels().Get(omni.ClusterMachineStatusLabelNodeName); nodeName != "" {
				name = nodeName
			}
		}

		names = append(names, name)
	}

	return fmt.Sprintf("current %s: %s", pluralize.NewClient().Pluralize("machine", len(names), false), strings.Join(names, ", ")), nil
}

func (ctrl *TalosUpgradeStatusController) reconcileTalosVersions(ctx context.Context, r controller.ReaderWriter, cluster *omni.Cluster,
	clusterMachines safe.List[*omni.ClusterMachine],
) error {
	clusterMachineTalosVersions, err := safe.ReaderListAll[*omni.ClusterMachineTalosVersion](
		ctx, uncached.Reader(r),
		state.WithLabelQuery(resource.LabelEqual(omni.LabelCluster, cluster.Metadata().ID())),
	)
	if err != nil {
		return err
	}

	visited := make(map[string]struct{}, clusterMachines.Len())

	for clusterMachine := range clusterMachines.All() {
		if clusterMachine.Metadata().Phase() == resource.PhaseTearingDown {
			continue
		}

		var schematicConfiguration *omni.SchematicConfiguration

		schematicConfiguration, err = safe.ReaderGetByID[*omni.SchematicConfiguration](ctx, r, clusterMachine.Metadata().ID())
		if err != nil {
			if state.IsNotFoundError(err) {
				continue
			}

			return err
		}

		if schematicConfiguration.Metadata().Phase() == resource.PhaseTearingDown {
			continue
		}

		// the schematic configuration is computed for the cluster only once the schematic controller sees the machine allocated,
		// before that it carries the id of whatever the machine runs, which must not become the install image
		if clusterName, _ := schematicConfiguration.Metadata().Labels().Get(omni.LabelCluster); clusterName != cluster.Metadata().ID() {
			continue
		}

		visited[schematicConfiguration.Metadata().ID()] = struct{}{}

		if schematicConfiguration.TypedSpec().Value.TalosVersion != cluster.TypedSpec().Value.TalosVersion {
			continue
		}

		if err = safe.WriterModify(ctx, r, omni.NewClusterMachineTalosVersion(schematicConfiguration.Metadata().ID()), func(res *omni.ClusterMachineTalosVersion) error {
			res.TypedSpec().Value.SchematicId = schematicConfiguration.TypedSpec().Value.SchematicId
			res.TypedSpec().Value.AcceptedIds = schematicConfiguration.TypedSpec().Value.AcceptedIds
			res.TypedSpec().Value.TalosVersion = schematicConfiguration.TypedSpec().Value.TalosVersion

			helpers.CopyAllLabels(schematicConfiguration, res)

			return nil
		}); err != nil {
			return err
		}
	}

	toDestroy := xiter.Filter(func(r resource.Pointer) bool {
		_, ok := visited[r.ID()]

		return !ok
	}, clusterMachineTalosVersions.Pointers())

	if _, err = helpers.TeardownAndDestroyAll(ctx, r, toDestroy); err != nil {
		return err
	}

	return nil
}

func (ctrl *TalosUpgradeStatusController) reconcileUpgradeVersions(
	ctx context.Context,
	r controller.ReaderWriter,
	logger *zap.Logger,
	cluster *omni.Cluster,
	upgradeStatus *omni.TalosUpgradeStatus,
) error {
	if upgradeStatus.TypedSpec().Value.Phase != specs.TalosUpgradeStatusSpec_Done {
		// upgrade is going, or failed, so clear the upgrade versions
		upgradeStatus.TypedSpec().Value.UpgradeVersions = nil

		return nil
	}

	var err error

	// upgrade is done, so calculate the upgrade versions
	// a cluster without Kubernetes is not limited by the Kubernetes version compatibility
	upgradeStatus.TypedSpec().Value.UpgradeVersions, err = talos.CalculateUpgradeVersions(
		ctx, r, logger, upgradeStatus.TypedSpec().Value.LastUpgradeVersion,
		cluster.TypedSpec().Value.KubernetesVersion, omni.IsKubernetesEnabled(cluster),
	)

	return err
}

func (ctrl *TalosUpgradeStatusController) filterOutdated(ctx context.Context, r controller.ReaderWriter,
	cluster *omni.Cluster, clusterMachines safe.List[*omni.ClusterMachine],
) (*outdatedMachines, error) {
	res := &outdatedMachines{
		all: make(map[string]*omni.ClusterMachine, clusterMachines.Len()),
	}

	for clusterMachine := range clusterMachines.All() {
		schematicConfiguration, err := safe.ReaderGetByID[*omni.SchematicConfiguration](ctx, r, clusterMachine.Metadata().ID())
		if err != nil {
			// this means the machine is not yet fully added to the cluster
			if state.IsNotFoundError(err) {
				continue
			}

			return nil, err
		}

		clusterMachineConfigStatus, err := safe.ReaderGetByID[*omni.ClusterMachineConfigStatus](ctx, r, clusterMachine.Metadata().ID())
		if err != nil {
			// this means the machine is not yet fully added to the cluster
			if state.IsNotFoundError(err) {
				continue
			}

			return nil, err
		}

		// ignore machines with missing TalosVersion or SchematicId, as they are not fully configured yet
		// so it's not outdated, but rather in the process of being installed
		if clusterMachineConfigStatus.TypedSpec().Value.TalosVersion == "" || clusterMachineConfigStatus.TypedSpec().Value.SchematicId == "" {
			continue
		}

		if clusterMachine.Metadata().Finalizers().Has(machineconfig.UpgradeFinalizer) {
			res.all[clusterMachine.Metadata().ID()] = clusterMachine
			res.upgrading = append(res.upgrading, clusterMachine.Metadata().ID())

			continue
		}

		// mark the machine as outdated if the schematic was generated for the outdated Talos version
		// that happens async in the controller, so we need to make sure it's in sync before proceeding
		if schematicConfiguration.TypedSpec().Value.TalosVersion != cluster.TypedSpec().Value.TalosVersion {
			res.all[clusterMachine.Metadata().ID()] = clusterMachine

			continue
		}

		if clusterMachineConfigStatus.TypedSpec().Value.TalosVersion != schematicConfiguration.TypedSpec().Value.TalosVersion ||
			!lifecycle.SchematicUpToDate(clusterMachineConfigStatus.TypedSpec().Value.SchematicId, schematicConfiguration.TypedSpec().Value.SchematicId,
				schematicConfiguration.TypedSpec().Value.AcceptedIds) {
			res.all[clusterMachine.Metadata().ID()] = clusterMachine
		}
	}

	return res, nil
}

const (
	// DefaultHealthCheckNamespace is the namespace a healthcheck job is created in when its manifest does not
	// specify one.
	DefaultHealthCheckNamespace = "default"
	// HealthCheckRunnerName is the value of the app.kubernetes.io/name label set on the healthcheck runner
	// jobs, also used to select them for cleanup.
	HealthCheckRunnerName = "omni-health-checker"
	// HealthCheckConfigHashAnnotation stores a hash of the healthcheck job manifest, so the job is recreated
	// when the manifest changes.
	HealthCheckConfigHashAnnotation = "omni.sidero.dev/healthcheck-config-hash"
)

// HealthCheckRunnerNamePrefix is prepended to a healthcheck's resource ID to derive the name of its runner
// job. The healthcheck ID is validated on creation so that the resulting name is a valid Kubernetes object
// name (see the KubernetesHealthCheck validation in the state validator).
const HealthCheckRunnerNamePrefix = "omni-healthcheck-"

const (
	// defaultHealthCheckInterval is how often a holding healthcheck is re-evaluated when it doesn't set its own.
	defaultHealthCheckInterval = 30 * time.Second
	// healthCheckOutputLimit is the maximum number of characters of a job failure reason surfaced in the status.
	healthCheckOutputLimit = 256
	// healthCheckJobRunningDetail is the status detail reported while a healthcheck job is still running.
	healthCheckJobRunningDetail = "waiting to complete"
	// healthCheckJobUnschedulableDetail prefixes the status detail reported while the runner pod can't be scheduled.
	healthCheckJobUnschedulableDetail = "waiting to be scheduled"
)

// healthCheckRunnerSelector selects the healthcheck runner jobs for cleanup.
var healthCheckRunnerSelector = "app.kubernetes.io/name=" + HealthCheckRunnerName

// healthCheckResult is the outcome of running the cluster-wide healthchecks: whether the cluster is ready
// to proceed with the upgrade and, when it is not, a human-readable reason to surface in the upgrade status
// along with the interval after which the held rollout should re-check.
type healthCheckResult struct {
	reason   string
	interval time.Duration
	ready    bool
}

// healthCheckRunnerStatus is the result of evaluating a single healthcheck (or its runner pod): the state it is
// in and, when it isn't passing, a human-readable detail explaining why.
type healthCheckRunnerStatus struct {
	detail string
	// output is the full, untruncated output of a failed run. The runner job is deleted as soon as it fails, so
	// this is captured while its pod still exists and is the only copy that outlives it.
	output       string
	jobNamespace string
	jobName      string
	// pendingReason explains why the runner pod of a running check has not started yet.
	pendingReason string
	state         specs.KubernetesHealthCheckStatusSpec_State
}

// ready reports whether the healthcheck is passing, i.e. it does not hold the upgrade.
func (s healthCheckRunnerStatus) ready() bool {
	return s.state == specs.KubernetesHealthCheckStatusSpec_PASSED
}

// runHealthChecks runs all cluster-wide healthchecks once. A failing or still-running healthcheck holds the
// rollout; genuine errors (unreachable API, missing permissions, Omni state errors) are returned so the
// controller retries instead of being surfaced as a held state.
//
// Each healthcheck is executed in a runner pod that is created fresh on each attempt and deleted once it reaches a terminal state,
// so the next attempt runs a fresh check. A non-nil error is only returned for unexpected Kubernetes API or manifest-parsing errors.
func (ctrl *TalosUpgradeStatusController) runHealthChecks(ctx context.Context, r controller.ReaderWriter, logger *zap.Logger, cluster *omni.Cluster) (healthCheckResult, error) {
	healthchecks, err := safe.ReaderListAll[*omni.KubernetesHealthCheck](ctx, r, state.WithLabelQuery(resource.LabelEqual(omni.LabelCluster, cluster.Metadata().ID())))
	if err != nil {
		return healthCheckResult{}, err
	}

	if healthchecks.Len() == 0 {
		// tear down any runner pods left over from previously-removed healthchecks
		ctrl.cleanupHealthCheckRunners(ctx, logger, cluster)

		return healthCheckResult{ready: true}, nil
	}

	client, err := ctrl.kubernetesRuntime.GetClient(ctx, cluster.Metadata().ID())
	if err != nil {
		return healthCheckResult{}, err
	}

	var (
		failures []string
		interval time.Duration
	)

	// run all healthchecks so the status reflects every failing one, not just the first
	for healthcheck := range healthchecks.All() {
		outcome, err := runHealthCheck(ctx, client, logger, healthcheck)
		if err != nil {
			return healthCheckResult{}, err
		}

		if err = updateHealthCheckStatus(ctx, r, healthcheck, outcome); err != nil {
			return healthCheckResult{}, err
		}

		if outcome.ready() {
			continue
		}

		logger.Warn("cluster healthcheck is not passing, holding the upgrade",
			zap.String("healthcheck", healthcheck.Metadata().ID()), zap.String("detail", outcome.detail))

		failure := fmt.Sprintf("%q", healthcheck.Metadata().ID())
		if outcome.detail != "" {
			failure += ": " + truncate(outcome.detail, healthCheckOutputLimit)
		}

		failures = append(failures, failure)

		// re-check at the shortest interval requested by any failing healthcheck
		checkInterval := healthcheck.TypedSpec().Value.GetInterval().AsDuration()
		if checkInterval <= 0 {
			checkInterval = defaultHealthCheckInterval
		}

		if interval == 0 || checkInterval < interval {
			interval = checkInterval
		}
	}

	if len(failures) > 0 {
		return healthCheckResult{
			reason:   "waiting for healthchecks to pass: " + strings.Join(failures, "; "),
			interval: interval,
		}, nil
	}

	// all healthchecks passed - the runner pods are no longer needed until the next batch
	ctrl.cleanupHealthCheckRunners(ctx, logger, cluster)

	return healthCheckResult{ready: true}, nil
}

// updateHealthCheckStatus records the outcome of a healthcheck run in its KubernetesHealthCheckStatus, so it is
// visible in the UI.
//
// The runner job is deleted the moment it fails, so the status holds the only remaining copy of why the check failed.
// It is kept while the check is retried and after it passes, until a check which has passed runs again.
func updateHealthCheckStatus(ctx context.Context, r controller.Writer, healthcheck *omni.KubernetesHealthCheck, outcome healthCheckRunnerStatus) error {
	return safe.WriterModify(ctx, r, omni.NewKubernetesHealthCheckStatus(healthcheck.Metadata().ID()), func(res *omni.KubernetesHealthCheckStatus) error {
		helpers.CopyLabels(healthcheck, res, omni.LabelCluster)

		applyHealthCheckOutcome(res.TypedSpec().Value, outcome)

		return nil
	})
}

// applyHealthCheckOutcome records the outcome of a healthcheck run in its status spec.
func applyHealthCheckOutcome(spec *specs.KubernetesHealthCheckStatusSpec, outcome healthCheckRunnerStatus) {
	previousState := spec.State

	spec.State = outcome.state
	spec.JobNamespace = outcome.jobNamespace
	spec.JobName = outcome.jobName
	spec.PendingReason = outcome.pendingReason

	switch outcome.state {
	case specs.KubernetesHealthCheckStatusSpec_FAILED:
		spec.LastError = truncate(singleLine(outcome.detail), healthCheckOutputLimit)
		spec.LastOutput = outcome.output
	case specs.KubernetesHealthCheckStatusSpec_RUNNING:
		// the check has recovered since the last failure, so it is not relevant to the new run. Otherwise this is a retry:
		// keep the failure readable while it runs
		if previousState == specs.KubernetesHealthCheckStatusSpec_PASSED {
			spec.LastError = ""
			spec.LastOutput = ""
		}
	case specs.KubernetesHealthCheckStatusSpec_PASSED, specs.KubernetesHealthCheckStatusSpec_UNKNOWN:
		// keep the last failure as history
	}
}

// gatesOnHealthChecks reports whether an upgrade in the given phase is gated on the cluster healthchecks.
// Reverts and clusters already up to date skip healthchecks entirely, so a broken cluster can always be rolled
// back.
func gatesOnHealthChecks(phase specs.TalosUpgradeStatusSpec_Phase) bool {
	switch phase { //nolint:exhaustive // healthchecks only gate the in-progress upgrade phases
	case specs.TalosUpgradeStatusSpec_Upgrading, specs.TalosUpgradeStatusSpec_UpdatingMachineSchematics:
		return true
	default:
		return false
	}
}

// reconcileHealthCheckStatuses keeps the healthcheck statuses in sync with the healthchecks themselves and with
// their runner jobs. It runs on every reconcile rather than from the gate alone, which only runs between node
// upgrades:
//   - a status would otherwise outlive its healthcheck (and a healthcheck recreated under the same ID would inherit
//     the stale failure);
//   - a runner started by the gate keeps going once the gate is skipped (machines upgrading or not ready), so its
//     outcome is recorded as soon as it finishes rather than at the next gate, which may be several minutes away
//     (when the gate has just run, either no status is left RUNNING or its runner is simply read once more);
//   - once the upgrade is over or canceled, nothing gates on the runners anymore: the outcome of the finished ones is
//     kept, the ones still going are torn down and reported as UNKNOWN.
//
// It returns the interval to re-check a runner which is still going, 0 if there is none.
func (ctrl *TalosUpgradeStatusController) reconcileHealthCheckStatuses(ctx context.Context, r controller.ReaderWriter,
	logger *zap.Logger, cluster *omni.Cluster, upgradeStatus *omni.TalosUpgradeStatus,
) (time.Duration, error) {
	clusterQuery := state.WithLabelQuery(resource.LabelEqual(omni.LabelCluster, cluster.Metadata().ID()))

	healthchecks, err := safe.ReaderListAll[*omni.KubernetesHealthCheck](ctx, r, clusterQuery)
	if err != nil {
		return 0, err
	}

	statuses, err := safe.ReaderListAll[*omni.KubernetesHealthCheckStatus](ctx, r, clusterQuery)
	if err != nil {
		return 0, err
	}

	existing := make(map[resource.ID]*omni.KubernetesHealthCheck, healthchecks.Len())

	for healthcheck := range healthchecks.All() {
		existing[healthcheck.Metadata().ID()] = healthcheck
	}

	toDestroy := xiter.Filter(func(r resource.Pointer) bool {
		_, ok := existing[r.ID()]

		return !ok
	}, statuses.Pointers())

	if _, err = helpers.TeardownAndDestroyAll(ctx, r, toDestroy); err != nil {
		return 0, err
	}

	running := make([]*omni.KubernetesHealthCheckStatus, 0, statuses.Len())

	for status := range statuses.All() {
		if _, ok := existing[status.Metadata().ID()]; !ok {
			continue // destroyed above along with its healthcheck
		}

		if status.TypedSpec().Value.State == specs.KubernetesHealthCheckStatusSpec_RUNNING {
			running = append(running, status)
		}
	}

	if len(running) == 0 {
		return 0, nil
	}

	outcomes := ctrl.observeHealthCheckRunners(ctx, logger, cluster, running)

	upgradeGated := gatesOnHealthChecks(upgradeStatus.TypedSpec().Value.Phase)

	if !upgradeGated {
		// nothing gates on the runners which are still going - tear them down
		ctrl.cleanupHealthCheckRunners(ctx, logger, cluster)
	}

	var recheckInterval time.Duration

	for _, status := range running {
		outcome, observed := outcomes[status.Metadata().ID()]
		outcome = resolveRunnerOutcome(status, outcome, observed, upgradeGated)

		if outcome.state == specs.KubernetesHealthCheckStatusSpec_RUNNING {
			if interval := healthCheckInterval(existing[status.Metadata().ID()]); recheckInterval == 0 || interval < recheckInterval {
				recheckInterval = interval
			}
		}

		if err = safe.WriterModify(ctx, r, omni.NewKubernetesHealthCheckStatus(status.Metadata().ID()), func(res *omni.KubernetesHealthCheckStatus) error {
			applyHealthCheckOutcome(res.TypedSpec().Value, outcome)

			return nil
		}); err != nil {
			return 0, err
		}
	}

	return recheckInterval, nil
}

// resolveRunnerOutcome decides the state to record for a RUNNING healthcheck status from the observed outcome of its
// runner, if it could be read.
func resolveRunnerOutcome(status *omni.KubernetesHealthCheckStatus, outcome healthCheckRunnerStatus, observed, upgradeGated bool) healthCheckRunnerStatus {
	switch {
	case !upgradeGated && (!observed || outcome.state == specs.KubernetesHealthCheckStatusSpec_RUNNING):
		// torn down before it got to finish: the job reference is gone, the last failure stays readable
		return healthCheckRunnerStatus{state: specs.KubernetesHealthCheckStatusSpec_UNKNOWN}
	case !observed:
		// the runner couldn't be read this time, keep the status as it is and retry
		return healthCheckRunnerStatus{
			state:         status.TypedSpec().Value.State,
			jobNamespace:  status.TypedSpec().Value.JobNamespace,
			jobName:       status.TypedSpec().Value.JobName,
			pendingReason: status.TypedSpec().Value.PendingReason,
		}
	default:
		return outcome
	}
}

// healthCheckInterval returns how often the healthcheck is re-checked.
func healthCheckInterval(healthcheck *omni.KubernetesHealthCheck) time.Duration {
	if interval := healthcheck.TypedSpec().Value.GetInterval().AsDuration(); interval > 0 {
		return interval
	}

	return defaultHealthCheckInterval
}

// observeHealthCheckRunners reads the outcome of the runner jobs of the given RUNNING healthcheck statuses, keyed by
// the status ID. It is best-effort: a runner which can't be read is left out. A runner which is gone is reported as
// UNKNOWN, as nothing will finish it anymore.
func (ctrl *TalosUpgradeStatusController) observeHealthCheckRunners(ctx context.Context, logger *zap.Logger, cluster *omni.Cluster,
	statuses []*omni.KubernetesHealthCheckStatus,
) map[resource.ID]healthCheckRunnerStatus {
	outcomes := make(map[resource.ID]healthCheckRunnerStatus, len(statuses))

	client, err := ctrl.kubernetesRuntime.GetClient(ctx, cluster.Metadata().ID())
	if err != nil {
		logger.Warn("failed to get the kubernetes client to read the healthcheck runners", zap.Error(err))

		return outcomes
	}

	for _, status := range statuses {
		namespace, name := status.TypedSpec().Value.JobNamespace, status.TypedSpec().Value.JobName
		if namespace == "" || name == "" {
			outcomes[status.Metadata().ID()] = healthCheckRunnerStatus{state: specs.KubernetesHealthCheckStatusSpec_UNKNOWN}

			continue
		}

		job, err := client.Clientset().BatchV1().Jobs(namespace).Get(ctx, name, v1.GetOptions{})
		if err != nil {
			if apierrors.IsNotFound(err) {
				outcomes[status.Metadata().ID()] = healthCheckRunnerStatus{state: specs.KubernetesHealthCheckStatusSpec_UNKNOWN}
			} else {
				logger.Warn("failed to read the healthcheck runner", zap.String("healthcheck", status.Metadata().ID()), zap.Error(err))
			}

			continue
		}

		outcome, err := observeHealthCheckJob(ctx, client, logger, job)
		if err != nil {
			logger.Warn("failed to observe the healthcheck runner", zap.String("healthcheck", status.Metadata().ID()), zap.Error(err))

			continue
		}

		outcomes[status.Metadata().ID()] = outcome
	}

	return outcomes
}

// runHealthCheck ensures the healthcheck's Job exists and reports its outcome. The Job is created fresh on each
// attempt and deleted once it reaches a terminal state, so the next attempt runs a fresh check. A non-nil error
// is only returned for unexpected Kubernetes API or manifest-parsing errors.
func runHealthCheck(ctx context.Context, client *kubernetes.Client, logger *zap.Logger, healthcheck *omni.KubernetesHealthCheck) (healthCheckRunnerStatus, error) {
	jobName := HealthCheckRunnerNamePrefix + healthcheck.Metadata().ID()

	desiredJob, err := ComposeHealthCheckJob(jobName, healthcheck.TypedSpec().Value.GetJob())
	if err != nil {
		return healthCheckRunnerStatus{}, err
	}

	return ensureHealthCheckJob(ctx, client, logger, desiredJob)
}

// ComposeHealthCheckJob parses the user-provided Job manifest and re-asserts the fields Omni relies on to track
// the job: a deterministic name, a cleanup label, and a config-hash annotation. The namespace comes from the
// manifest (defaulting to "default"); everything else (service account, container, command, ...) is the user's.
func ComposeHealthCheckJob(jobName, manifest string) (*batchv1.Job, error) {
	manifestJSON, err := k8syaml.ToJSON([]byte(manifest))
	if err != nil {
		return nil, fmt.Errorf("failed to convert healthcheck job manifest to JSON: %w", err)
	}

	var job batchv1.Job

	if err = json.Unmarshal(manifestJSON, &job); err != nil {
		return nil, fmt.Errorf("failed to unmarshal healthcheck job manifest: %w", err)
	}

	// Omni owns the job's identity so it can track, recreate and clean it up
	job.Name = jobName
	job.GenerateName = ""

	if job.Namespace == "" {
		job.Namespace = DefaultHealthCheckNamespace
	}

	if job.Labels == nil {
		job.Labels = map[string]string{}
	}

	job.Labels["app.kubernetes.io/name"] = HealthCheckRunnerName

	// the same label goes on the pod template, so the runner pods can be found and cleaned up as well
	if job.Spec.Template.Labels == nil {
		job.Spec.Template.Labels = map[string]string{}
	}

	job.Spec.Template.Labels["app.kubernetes.io/name"] = HealthCheckRunnerName

	if job.Annotations == nil {
		job.Annotations = map[string]string{}
	}

	sum := sha256.Sum256([]byte(manifest))
	job.Annotations[HealthCheckConfigHashAnnotation] = hex.EncodeToString(sum[:])

	// default to capturing the tail of the container output as the termination message on failure, so Omni can
	// surface the check's stderr from the pod status (no log streaming) when it fails. The user can still
	// override this per-container.
	containers := job.Spec.Template.Spec.Containers
	for i := range containers {
		if containers[i].TerminationMessagePolicy == "" {
			containers[i].TerminationMessagePolicy = corev1.TerminationMessageFallbackToLogsOnError
		}
	}

	return &job, nil
}

// ensureHealthCheckJob drives the healthcheck job's lifecycle and reports its current outcome:
//   - the job isn't running yet -> create it and report "running";
//   - the job is still running -> report "running" (the caller re-checks on the next interval);
//   - the job failed -> report the failure reason from its status condition and re-create it to retry;
//   - the job succeeded -> delete it and report ready, so the upgrade can proceed.
//
// The job is also re-created when the manifest changes, and a job that is still being torn down is reported as
// "running" until it is gone.
func ensureHealthCheckJob(ctx context.Context, client *kubernetes.Client, logger *zap.Logger, desiredJob *batchv1.Job) (healthCheckRunnerStatus, error) {
	jobs := client.Clientset().BatchV1().Jobs(desiredJob.Namespace)

	running := healthCheckRunnerStatus{
		state:        specs.KubernetesHealthCheckStatusSpec_RUNNING,
		detail:       healthCheckJobRunningDetail,
		jobNamespace: desiredJob.Namespace,
		jobName:      desiredJob.Name,
	}

	job, err := jobs.Get(ctx, desiredJob.Name, v1.GetOptions{})

	switch {
	case apierrors.IsNotFound(err):
		// the job isn't running - start it
		if _, err = jobs.Create(ctx, desiredJob, v1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
			return healthCheckRunnerStatus{}, fmt.Errorf("failed to create healthcheck job: %w", err)
		}

		return running, nil
	case err != nil:
		return healthCheckRunnerStatus{}, err
	case job.DeletionTimestamp != nil:
		// the previous job is still being torn down; wait for it to disappear before re-creating
		return running, nil
	case job.Annotations[HealthCheckConfigHashAnnotation] != desiredJob.Annotations[HealthCheckConfigHashAnnotation]:
		// the job manifest changed - re-create the job to run the new check
		if err = deleteHealthCheckJob(ctx, client, logger, job.Namespace, job.Name); err != nil {
			return healthCheckRunnerStatus{}, err
		}

		return running, nil
	}

	return observeHealthCheckJob(ctx, client, logger, job)
}

// observeHealthCheckJob reports the outcome of an existing healthcheck job. A job which reached a terminal state is
// deleted, so the next run of the check starts a fresh one.
func observeHealthCheckJob(ctx context.Context, client *kubernetes.Client, logger *zap.Logger, job *batchv1.Job) (healthCheckRunnerStatus, error) {
	running := healthCheckRunnerStatus{
		state:        specs.KubernetesHealthCheckStatusSpec_RUNNING,
		detail:       healthCheckJobRunningDetail,
		jobNamespace: job.Namespace,
		jobName:      job.Name,
	}

	if job.DeletionTimestamp != nil {
		return running, nil
	}

	if JobComplete(job) {
		// the check succeeded - delete the job and let the upgrade proceed
		if err := deleteHealthCheckJob(ctx, client, logger, job.Namespace, job.Name); err != nil {
			return healthCheckRunnerStatus{}, err
		}

		return healthCheckRunnerStatus{
			state:        specs.KubernetesHealthCheckStatusSpec_PASSED,
			jobNamespace: job.Namespace,
			jobName:      job.Name,
		}, nil
	}

	if condition := JobFailedCondition(job); condition != nil {
		// the check failed - prefer the container's output (captured in the pod status), falling back to the
		// job's failure condition (e.g. "BackoffLimitExceeded") when no output is available. This has to happen
		// before the job is deleted below: once its pods are gone, the output is unrecoverable.
		output := healthCheckJobFailure(ctx, client, job, condition)

		// re-create the job to retry
		if err := deleteHealthCheckJob(ctx, client, logger, job.Namespace, job.Name); err != nil {
			return healthCheckRunnerStatus{}, err
		}

		return healthCheckRunnerStatus{
			state:        specs.KubernetesHealthCheckStatusSpec_FAILED,
			detail:       output,
			output:       output,
			jobNamespace: job.Namespace,
			jobName:      job.Name,
		}, nil
	}

	// the job is still running - re-check on the next interval, surfacing why its pod hasn't started, if it's stuck
	if reason := healthCheckJobPendingReason(ctx, client, job); reason != "" {
		running.pendingReason = reason
		running.detail = healthCheckJobUnschedulableDetail + ": " + reason
	}

	return running, nil
}

// JobComplete reports whether the job has completed successfully.
func JobComplete(job *batchv1.Job) bool {
	for _, condition := range job.Status.Conditions {
		if condition.Type == batchv1.JobComplete {
			return condition.Status == corev1.ConditionTrue
		}
	}

	return false
}

// JobFailedCondition returns the job's JobFailed condition when it is true (carrying the failure reason and
// message), or nil when the job has not failed.
func JobFailedCondition(job *batchv1.Job) *batchv1.JobCondition {
	for i, condition := range job.Status.Conditions {
		if condition.Type == batchv1.JobFailed && condition.Status == corev1.ConditionTrue {
			return &job.Status.Conditions[i]
		}
	}

	return nil
}

// healthCheckJobFailure describes why the job failed: the failed container's output (captured in the pod status),
// falling back to the job's failure condition (e.g. "BackoffLimitExceeded") when no output is available. It has to be
// called before the job is deleted: once its pods are gone, the output is unrecoverable.
func healthCheckJobFailure(ctx context.Context, client *kubernetes.Client, job *batchv1.Job, condition *batchv1.JobCondition) string {
	if output := healthCheckJobFailureOutput(ctx, client, job); output != "" {
		return output
	}

	output := "healthcheck job failed"
	if condition.Reason != "" {
		output = condition.Reason
	}

	if condition.Message != "" {
		output += ": " + condition.Message
	}

	return output
}

// healthCheckJobFailureOutput returns the output of the failed healthcheck container, read from the job's pods.
// With terminationMessagePolicy=FallbackToLogsOnError (set by composeHealthCheckJob), the kubelet records the
// tail of the container output as the termination message, so the check's stderr is available straight from the
// pod status without streaming logs. It is best-effort: an empty string is returned when nothing is available.
func healthCheckJobFailureOutput(ctx context.Context, client *kubernetes.Client, job *batchv1.Job) string {
	pods, err := client.Clientset().CoreV1().Pods(job.Namespace).List(ctx, v1.ListOptions{
		LabelSelector: jobPodSelector(job.Name),
	})
	if err != nil {
		return ""
	}

	return FailedContainerMessage(pods.Items)
}

// healthCheckJobPendingReason returns why the job's pod can't be scheduled, read from the pods' status.
// It is best-effort: an empty string is returned when the pods are scheduled or can't be listed.
func healthCheckJobPendingReason(ctx context.Context, client *kubernetes.Client, job *batchv1.Job) string {
	pods, err := client.Clientset().CoreV1().Pods(job.Namespace).List(ctx, v1.ListOptions{
		LabelSelector: jobPodSelector(job.Name),
	})
	if err != nil {
		return ""
	}

	return UnschedulablePodMessage(pods.Items)
}

// UnschedulablePodMessage returns the scheduler's message of the first pending pod which can't be scheduled, e.g.
// "0/1 nodes are available: 1 node(s) had untolerated taint(s).", or an empty string if there is none.
func UnschedulablePodMessage(pods []corev1.Pod) string {
	for i := range pods {
		if pods[i].Status.Phase != corev1.PodPending {
			continue
		}

		for _, condition := range pods[i].Status.Conditions {
			if condition.Type != corev1.PodScheduled || condition.Status != corev1.ConditionFalse || condition.Reason != corev1.PodReasonUnschedulable {
				continue
			}

			if message := singleLine(condition.Message); message != "" {
				return message
			}

			return condition.Reason
		}
	}

	return ""
}

// FailedContainerMessage picks the termination message of the most recently finished failed container across the
// given pods (the latest attempt's output).
func FailedContainerMessage(pods []corev1.Pod) string {
	var (
		message string
		latest  time.Time
	)

	for i := range pods {
		for _, status := range pods[i].Status.ContainerStatuses {
			terminated := status.State.Terminated
			if terminated == nil || terminated.ExitCode == 0 {
				continue
			}

			msg := strings.TrimSpace(terminated.Message)
			if msg == "" {
				continue
			}

			if message == "" || terminated.FinishedAt.After(latest) {
				message = msg
				latest = terminated.FinishedAt.Time
			}
		}
	}

	return message
}

// cleanupHealthCheckRunners removes all healthcheck runner jobs of the cluster, so nothing is left behind once
// no healthchecks remain. It is best-effort: failing to clean up must not block the upgrade.
func (ctrl *TalosUpgradeStatusController) cleanupHealthCheckRunners(ctx context.Context, logger *zap.Logger, cluster *omni.Cluster) {
	// a cluster without Kubernetes can't have healthchecks
	if ctrl.kubernetesRuntime == nil || !omni.IsKubernetesEnabled(cluster) {
		return
	}

	client, err := ctrl.kubernetesRuntime.GetClient(ctx, cluster.Metadata().ID())
	if err != nil {
		logger.Warn("failed to get kubernetes client to clean up healthcheck runners", zap.Error(err))

		return
	}

	deleteHealthCheckRunnerObjects(ctx, logger, client)
}

// deleteHealthCheckRunnerObjects best-effort deletes the runner jobs and their pods across all namespaces (a
// healthcheck job can pick its own namespace), selected by the runner label. All errors are swallowed (logged):
// cleanup must not block the upgrade and is retried on the next reconcile.
func deleteHealthCheckRunnerObjects(ctx context.Context, logger *zap.Logger, client *kubernetes.Client) {
	listOptions := v1.ListOptions{LabelSelector: healthCheckRunnerSelector}

	jobList, err := client.Clientset().BatchV1().Jobs(corev1.NamespaceAll).List(ctx, listOptions)
	if err != nil {
		logger.Warn("failed to list healthcheck runner jobs for cleanup", zap.Error(err))

		return
	}

	for _, job := range jobList.Items {
		if err = deleteHealthCheckJob(ctx, client, logger, job.Namespace, job.Name); err != nil {
			logger.Warn("failed to clean up healthcheck runner job",
				zap.String("namespace", job.Namespace), zap.String("job", job.Name), zap.Error(err))
		}
	}

	podList, err := client.Clientset().CoreV1().Pods(corev1.NamespaceAll).List(ctx, v1.ListOptions{LabelSelector: jobNameLabel})
	if err != nil {
		logger.Warn("failed to list healthcheck runner pods for cleanup", zap.Error(err))

		return
	}

	for _, pod := range podList.Items {
		if !strings.HasPrefix(pod.Labels[jobNameLabel], HealthCheckRunnerNamePrefix) {
			continue
		}

		if err = client.Clientset().CoreV1().Pods(pod.Namespace).Delete(ctx, pod.Name, v1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
			logger.Warn("failed to clean up healthcheck runner pod",
				zap.String("namespace", pod.Namespace), zap.String("pod", pod.Name), zap.Error(err))
		}
	}
}

// deleteHealthCheckJob deletes the healthcheck runner job and its pods; it is a no-op if the job is already gone.
//
// Only failing to delete the job itself is reported back: that leaves the runner in place, so the next attempt
// would observe the stale job. A pod that cannot be deleted is logged and swept up by
// deleteHealthCheckRunnerObjects later, rather than discarding the outcome of a check that already ran.
func deleteHealthCheckJob(ctx context.Context, client *kubernetes.Client, logger *zap.Logger, namespace, jobName string) error {
	propagation := v1.DeletePropagationBackground

	if err := client.Clientset().BatchV1().Jobs(namespace).Delete(ctx, jobName, v1.DeleteOptions{
		GracePeriodSeconds: pointer.To[int64](0),
		PropagationPolicy:  &propagation,
	}); err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("failed to delete healthcheck job: %w", err)
	}

	// Background propagation only queues the pods for garbage collection, so delete them explicitly: the job is
	// already gone at this point, so nothing re-creates them. Their own grace period applies - force deleting
	// would not help, as it's the job tracking finalizer, not the grace period, that keeps a pod around.
	if err := client.Clientset().CoreV1().Pods(namespace).DeleteCollection(ctx, v1.DeleteOptions{}, v1.ListOptions{
		LabelSelector: jobPodSelector(jobName),
	}); err != nil && !apierrors.IsNotFound(err) {
		logger.Warn("failed to delete healthcheck job pods",
			zap.String("namespace", namespace), zap.String("job", jobName), zap.Error(err))
	}

	return nil
}

// jobNameLabel is set by the job controller on every pod it creates, carrying the name of the owning job.
const jobNameLabel = "batch.kubernetes.io/job-name"

// jobPodSelector selects the pods belonging to the job with the given name.
func jobPodSelector(jobName string) string {
	return jobNameLabel + "=" + jobName
}

// singleLine collapses every run of whitespace in s into a single space, so the multi-line output of a
// healthcheck container can be stored in a one-line field without breaking the rendering of a table cell or a
// status column.
func singleLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// truncate shortens s to at most limit characters, appending an ellipsis when it was cut.
func truncate(s string, limit int) string {
	if len(s) <= limit {
		return s
	}

	return s[:limit] + "..."
}
