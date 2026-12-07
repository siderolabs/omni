// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package omni

import (
	"bytes"
	"context"
	"fmt"

	"github.com/cosi-project/runtime/pkg/controller"
	"github.com/cosi-project/runtime/pkg/controller/generic/qtransform"
	"github.com/cosi-project/runtime/pkg/resource"
	"github.com/cosi-project/runtime/pkg/safe"
	"github.com/cosi-project/runtime/pkg/state"
	"github.com/siderolabs/gen/xerrors"
	"github.com/siderolabs/talos/pkg/machinery/config"
	"go.uber.org/zap"

	"github.com/siderolabs/omni/client/api/omni/specs"
	"github.com/siderolabs/omni/client/pkg/omni/resources/omni"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/omni/internal/kubernetes"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/omni/internal/mappers"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/uncached"
)

// KubernetesUpgradeStatusController manages KubernetesUpgradeStatus performing a Kubernetes upgrade.
//
// KubernetesUpgradeStatusController upgrades Kubernetes component versions in the cluster.
type KubernetesUpgradeStatusController = qtransform.QController[*omni.Cluster, *omni.KubernetesUpgradeStatus]

// KubernetesUpgradeStatusControllerName is the name of KubernetesUpgradeStatusController.
const KubernetesUpgradeStatusControllerName = "KubernetesUpgradeStatusController"

// NewKubernetesUpgradeStatusController initializes KubernetesUpgradeStatusController.
//
//nolint:gocognit,cyclop,gocyclo,maintidx
func NewKubernetesUpgradeStatusController() *KubernetesUpgradeStatusController {
	return qtransform.NewQController(
		qtransform.Settings[*omni.Cluster, *omni.KubernetesUpgradeStatus]{
			Name: KubernetesUpgradeStatusControllerName,
			MapMetadataFunc: func(cluster *omni.Cluster) *omni.KubernetesUpgradeStatus {
				return omni.NewKubernetesUpgradeStatus(cluster.Metadata().ID())
			},
			UnmapMetadataFunc: func(upgradeStatus *omni.KubernetesUpgradeStatus) *omni.Cluster {
				return omni.NewCluster(upgradeStatus.Metadata().ID())
			},
			TransformExtraOutputFunc: func(ctx context.Context, r controller.ReaderWriter, logger *zap.Logger, cluster *omni.Cluster, upgradeStatus *omni.KubernetesUpgradeStatus) error {
				if !omni.IsKubernetesEnabled(cluster) {
					return xerrors.NewTaggedf[qtransform.SkipReconcileTag]("the cluster %q has Kubernetes disabled", cluster.Metadata().ID())
				}

				clusterConfigVersion, err := safe.ReaderGet[*omni.ClusterConfigVersion](ctx, r, omni.NewClusterConfigVersion(cluster.Metadata().ID()).Metadata())
				if err != nil {
					if state.IsNotFoundError(err) {
						return xerrors.NewTagged[qtransform.SkipReconcileTag](err)
					}

					return err
				}

				vc, err := config.ParseContractFromVersion(clusterConfigVersion.TypedSpec().Value.Version)
				if err != nil {
					return fmt.Errorf("failed to parse Talos config contract: %w", err)
				}

				// before the lock check, so the dry runs of a locked cluster see the patches after a contract bump
				if err = rebuildUpgradePatches(ctx, r, cluster, vc, upgradeStatus.TypedSpec().Value.LastUpgradeVersion); err != nil {
					return err
				}

				if _, locked := cluster.Metadata().Annotations().Get(omni.ClusterLocked); locked {
					logger.Warn("cluster is locked, skip reconcile", zap.String("cluster", cluster.Metadata().ID()))

					return xerrors.NewTaggedf[qtransform.SkipReconcileTag]("kubernetes upgrades are not allowed: the cluster is locked")
				}

				upgradeStatus.TypedSpec().Value.PauseReason = specs.OperationPauseReason_OPERATION_PAUSE_REASON_NONE

				kubernetesStatus, err := safe.ReaderGet[*omni.KubernetesStatus](ctx, r, omni.NewKubernetesStatus(cluster.Metadata().ID()).Metadata())
				if err != nil {
					if state.IsNotFoundError(err) {
						return xerrors.NewTagged[qtransform.SkipReconcileTag](err)
					}

					return err
				}

				// if not reverting to the previous successful version, perform pre-checks on each step
				versionMismatch := cluster.TypedSpec().Value.KubernetesVersion != upgradeStatus.TypedSpec().Value.LastUpgradeVersion

				if versionMismatch {
					// set the status to 'upgrading' if there is a version mismatch
					upgradeStatus.TypedSpec().Value.Phase = specs.KubernetesUpgradeStatusSpec_Upgrading
					upgradeStatus.TypedSpec().Value.CurrentUpgradeVersion = cluster.TypedSpec().Value.KubernetesVersion
				} else {
					upgradeStatus.TypedSpec().Value.CurrentUpgradeVersion = ""
				}

				clusterStatus, err := safe.ReaderGet[*omni.ClusterStatus](ctx, r, omni.NewClusterStatus(cluster.Metadata().ID()).Metadata())
				if err != nil {
					if state.IsNotFoundError(err) {
						return xerrors.NewTagged[qtransform.SkipReconcileTag](err)
					}

					return err
				}

				if clusterStatus.TypedSpec().Value.Phase != specs.ClusterStatusSpec_RUNNING || !clusterStatus.TypedSpec().Value.Ready {
					// if the cluster is not ready, and doing "normal" upgrade, set the status to 'waiting for the cluster to be ready'
					if versionMismatch {
						if upgradeStatus.TypedSpec().Value.Phase == specs.KubernetesUpgradeStatusSpec_Upgrading {
							upgradeStatus.TypedSpec().Value.Status = "waiting for the cluster to be ready"
						}

						return nil
					}

					// if performing a revert while a cluster is not ready, force all components to be not ready, as Kubernetes status might not be correctly gathered
					for _, node := range kubernetesStatus.TypedSpec().Value.Nodes {
						node.Ready = false
					}

					for _, nodePods := range kubernetesStatus.TypedSpec().Value.StaticPods {
						for _, pod := range nodePods.StaticPods {
							pod.Ready = false
						}
					}
				}

				// build a mapping of nodenames to machine IDs
				nodenameToMachineMap, err := kubernetes.NewMachineMap(ctx, r, cluster)
				if err != nil {
					return fmt.Errorf("failed to build nodename to machine map: %w", err)
				}

				// check if all Kubernetes components are ready
				upgradePath, err := kubernetes.CalculateUpgradePath(nodenameToMachineMap, kubernetesStatus, cluster.TypedSpec().Value.KubernetesVersion, vc)
				if err != nil {
					return fmt.Errorf("failed to calculate upgrade path: %w", err)
				}

				upgradeStatus.Metadata().Labels().Set(omni.LabelCluster, cluster.Metadata().ID())

				switch {
				case len(upgradePath.Steps) == 0 && upgradePath.AllComponentsReady:
					// upgrade fully completed
					upgradeStatus.TypedSpec().Value.Phase = specs.KubernetesUpgradeStatusSpec_Done
					upgradeStatus.TypedSpec().Value.Step = ""
					upgradeStatus.TypedSpec().Value.Status = ""
					upgradeStatus.TypedSpec().Value.Error = ""
					upgradeStatus.TypedSpec().Value.LastUpgradeVersion = cluster.TypedSpec().Value.KubernetesVersion
					upgradeStatus.TypedSpec().Value.CurrentUpgradeVersion = ""
				case len(upgradePath.Steps) > 0 && !versionMismatch && upgradeStatus.TypedSpec().Value.Phase != specs.KubernetesUpgradeStatusSpec_Done:
					// reverting an upgrade (?)
					var applied bool

					applied, err = applyUpgradePatches(ctx, r, cluster, vc, upgradePath.Steps...)
					if err != nil {
						return err
					}

					if applied {
						upgradeStatus.TypedSpec().Value.Phase = specs.KubernetesUpgradeStatusSpec_Reverting
						upgradeStatus.TypedSpec().Value.Step = "reverting the change"
						upgradeStatus.TypedSpec().Value.Status = ""
						upgradeStatus.TypedSpec().Value.Error = ""
					}
				case len(upgradePath.Steps) > 0 && upgradePath.AllComponentsReady:
					prePullStatus, prePullDone, prePullErr := updateImagePullRequest(ctx, r, upgradePath)
					if prePullErr != nil {
						return prePullErr
					}

					if !prePullDone {
						if prePullStatus == nil {
							return nil // there is no ImagePullStatus for the current version of the ImagePullRequest yet
						}

						processedError := prePullStatus.TypedSpec().Value.GetLastProcessedError()
						if processedError != "" {
							upgradeStatus.TypedSpec().Value.Step = fmt.Sprintf("failed to pull %q", prePullStatus.TypedSpec().Value.GetLastProcessedImage())
						} else {
							upgradeStatus.TypedSpec().Value.Step = fmt.Sprintf("pulled %q", prePullStatus.TypedSpec().Value.GetLastProcessedImage())
						}

						upgradeStatus.TypedSpec().Value.Phase = specs.KubernetesUpgradeStatusSpec_Upgrading
						upgradeStatus.TypedSpec().Value.Status = fmt.Sprintf("pre-pulling images (%d/%d)",
							prePullStatus.TypedSpec().Value.GetProcessedCount(),
							prePullStatus.TypedSpec().Value.GetTotalCount())
						upgradeStatus.TypedSpec().Value.Error = processedError

						return nil
					}

					// ready to apply the next patch
					patch := upgradePath.Steps[0]

					if _, locked := nodenameToMachineMap.Locked[patch.Node]; locked {
						upgradeStatus.TypedSpec().Value.Phase = specs.KubernetesUpgradeStatusSpec_Upgrading
						upgradeStatus.TypedSpec().Value.Step = fmt.Sprintf("updating %s to %s", kubernetes.Kubelet, cluster.TypedSpec().Value.KubernetesVersion)
						upgradeStatus.TypedSpec().Value.Status = fmt.Sprintf("waiting for a machine from %q to be unlocked", upgradePath.BlockedNodes())
						upgradeStatus.TypedSpec().Value.Error = ""
						upgradeStatus.TypedSpec().Value.PauseReason = specs.OperationPauseReason_OPERATION_PAUSE_REASON_MACHINES_LOCKED

						return nil
					}

					upgradeStatus.TypedSpec().Value.Phase = specs.KubernetesUpgradeStatusSpec_Upgrading
					upgradeStatus.TypedSpec().Value.Step = patch.Description
					upgradeStatus.TypedSpec().Value.Status = "waiting for a restart"
					upgradeStatus.TypedSpec().Value.Error = ""

					if _, err = applyUpgradePatches(ctx, r, cluster, vc, patch); err != nil {
						return err
					}
				case !upgradePath.AllComponentsReady:
					upgradeStatus.TypedSpec().Value.Status = upgradePath.NotReadyStatus
					upgradeStatus.TypedSpec().Value.Error = ""
				default:
					upgradeStatus.TypedSpec().Value.Phase = specs.KubernetesUpgradeStatusSpec_Unknown
				}

				if upgradeStatus.TypedSpec().Value.Phase == specs.KubernetesUpgradeStatusSpec_Done {
					// upgrade is done, so calculate the upgrade versions
					upgradeStatus.TypedSpec().Value.UpgradeVersions, err = kubernetes.CalculateUpgradeVersions(
						ctx, r, upgradeStatus.TypedSpec().Value.LastUpgradeVersion, cluster.TypedSpec().Value.TalosVersion,
					)
					if err != nil {
						return err
					}
				} else {
					// upgrade is going, or failed, so clear the upgrade versions
					upgradeStatus.TypedSpec().Value.UpgradeVersions = nil
				}

				return nil
			},
			FinalizerRemovalExtraOutputFunc: func(ctx context.Context, r controller.ReaderWriter, _ *zap.Logger, cluster *omni.Cluster) error {
				// drop any config patches created by this controller
				configPatches, err := safe.ReaderListAll[*omni.ConfigPatch](ctx, r, state.WithLabelQuery(
					resource.LabelEqual(omni.LabelCluster, cluster.Metadata().ID()),
				))
				if err != nil {
					return err
				}

				for cp := range configPatches.All() {
					if cp.Metadata().Owner() == KubernetesUpgradeStatusControllerName {
						if err = r.Destroy(ctx, cp.Metadata()); err != nil {
							return err
						}
					}
				}

				// drop any ImagePullRequests created by this controller
				imagePullRequests, err := safe.ReaderListAll[*omni.ImagePullRequest](ctx, r, state.WithLabelQuery(
					resource.LabelEqual(omni.LabelCluster, cluster.Metadata().ID()),
				))
				if err != nil {
					return err
				}

				for ipr := range imagePullRequests.All() {
					if ipr.Metadata().Owner() == KubernetesUpgradeStatusControllerName {
						if err = r.Destroy(ctx, ipr.Metadata()); err != nil {
							return err
						}
					}
				}

				return nil
			},
		},
		qtransform.WithExtraMappedInput[*omni.ClusterStatus](
			qtransform.MapperSameID[*omni.Cluster](),
		),
		qtransform.WithExtraMappedInput[*omni.ClusterConfigVersion](
			qtransform.MapperSameID[*omni.Cluster](),
		),
		qtransform.WithExtraMappedInput[*omni.KubernetesStatus](
			qtransform.MapperSameID[*omni.Cluster](),
		),
		qtransform.WithExtraMappedInput[*omni.ImagePullStatus](
			qtransform.MapperSameID[*omni.Cluster](),
		),
		qtransform.WithExtraMappedInput[*omni.TalosVersion](
			// if TalosVersion changes, it might be that CompatibleKubernetesVersions field changed
			// as the new Kubernetes version was released
			//
			// we reconcile clusters which run this Talos version, as it might change Kubernetes upgrade candidates
			func(ctx context.Context, _ *zap.Logger, r controller.QRuntime, md controller.ReducedResourceMetadata) ([]resource.Pointer, error) {
				clusters, err := safe.ReaderListAll[*omni.Cluster](ctx, r)
				if err != nil {
					return nil, err
				}

				var affectedClusters []resource.Pointer

				for cluster := range clusters.All() {
					if cluster.TypedSpec().Value.TalosVersion == md.ID() {
						affectedClusters = append(affectedClusters, cluster.Metadata())
					}
				}

				return affectedClusters, nil
			},
		),
		qtransform.WithExtraMappedInput[*omni.ClusterMachineStatus](
			mappers.MapByClusterLabel[*omni.Cluster](),
		),
		qtransform.WithExtraOutputs(
			controller.Output{
				Type: omni.ConfigPatchType,
				Kind: controller.OutputShared,
			},
			controller.Output{
				Type: omni.ImagePullRequestType,
				Kind: controller.OutputShared,
			},
		),
		qtransform.WithConcurrency(2),
	)
}

func updateImagePullRequest(ctx context.Context, r controller.ReaderWriter, upgradePath *kubernetes.UpgradePath) (sts *omni.ImagePullStatus, done bool, err error) {
	request, err := safe.WriterModifyWithResult[*omni.ImagePullRequest](ctx, r, omni.NewImagePullRequest(upgradePath.ClusterID), func(r *omni.ImagePullRequest) error {
		var nodeImageList []*specs.ImagePullRequestSpec_NodeImageList

		for _, node := range upgradePath.AllNodes {
			nodeImageList = append(
				nodeImageList,
				&specs.ImagePullRequestSpec_NodeImageList{
					Node:   node,
					Images: upgradePath.AllNodesToRequiredImages[node],
				},
			)
		}

		r.Metadata().Labels().Set(omni.LabelCluster, upgradePath.ClusterID)

		r.TypedSpec().Value.NodeImageList = nodeImageList

		return nil
	})
	if err != nil {
		return nil, false, fmt.Errorf("failed to update ImagePullRequest: %w", err)
	}

	sts, err = safe.ReaderGet[*omni.ImagePullStatus](ctx, r, omni.NewImagePullStatus(upgradePath.ClusterID).Metadata())
	if err != nil {
		if state.IsNotFoundError(err) {
			return nil, false, nil
		}

		return nil, false, fmt.Errorf("failed to get ImagePullStatus: %w", err)
	}

	versionMatch := request.Metadata().Version().String() == sts.TypedSpec().Value.GetRequestVersion()
	if !versionMatch {
		return nil, false, nil
	}

	done = sts.TypedSpec().Value.GetProcessedCount() == sts.TypedSpec().Value.GetTotalCount()

	return sts, done, nil
}

// rebuildUpgradePatches regenerates the upgrade patches that were generated with another version contract, setting every
// component to the last completed upgrade version.
func rebuildUpgradePatches(ctx context.Context, r controller.ReaderWriter, cluster *omni.Cluster, vc *config.VersionContract, lastUpgradeVersion string) error {
	configPatches, err := safe.ReaderListAll[*omni.ConfigPatch](ctx, r, state.WithLabelQuery(
		resource.LabelEqual(omni.LabelCluster, cluster.Metadata().ID()),
	))
	if err != nil {
		return err
	}

	for configPatch := range configPatches.All() {
		if configPatch.Metadata().Owner() != KubernetesUpgradeStatusControllerName {
			continue
		}

		if patchContract, _ := configPatch.Metadata().Annotations().Get(omni.VersionContract); patchContract == vc.String() {
			continue
		}

		if err = rebuildUpgradePatch(ctx, r, configPatch.Metadata().ID(), vc, lastUpgradeVersion); err != nil {
			return err
		}
	}

	return nil
}

func rebuildUpgradePatch(ctx context.Context, r controller.ReaderWriter, id resource.ID, vc *config.VersionContract, lastUpgradeVersion string) error {
	configPatch, err := safe.ReaderGetByID[*omni.ConfigPatch](ctx, uncached.Reader(r), id)
	if err != nil {
		if state.IsNotFoundError(err) {
			return nil
		}

		return err
	}

	patchContract, hasContract := configPatch.Metadata().Annotations().Get(omni.VersionContract)
	if patchContract == vc.String() || configPatch.Metadata().Phase() == resource.PhaseTearingDown {
		return nil
	}

	var data []byte

	// a patch without the annotation was created before this change with the current contract, so it only gets the annotation
	if hasContract {
		// a contract bump is refused during an upgrade, so every component runs the last completed upgrade version
		if lastUpgradeVersion == "" {
			return nil
		}

		machineID, _ := configPatch.Metadata().Labels().Get(omni.LabelClusterMachine)

		var (
			clusterMachineStatus *omni.ClusterMachineStatus
			patch                kubernetes.Patcher
		)

		clusterMachineStatus, err = safe.ReaderGetByID[*omni.ClusterMachineStatus](ctx, r, machineID)
		if err != nil {
			if state.IsNotFoundError(err) {
				return nil
			}

			return err
		}

		_, controlPlane := clusterMachineStatus.Metadata().Labels().Get(omni.LabelControlPlaneRole)

		patch, err = kubernetes.MachinePatch(vc, lastUpgradeVersion, controlPlane)
		if err != nil {
			return fmt.Errorf("failed to build kubernetes upgrade patch for machine %q: %w", machineID, err)
		}

		data = patch.Patch
	}

	configPatch.Metadata().Annotations().Set(omni.VersionContract, vc.String())

	if data != nil {
		if err = configPatch.TypedSpec().Value.SetUncompressedData(data); err != nil {
			return err
		}
	}

	// an update, not a modify, so a patch destroyed meanwhile is not created again
	if err = r.Update(ctx, configPatch); err != nil && !state.IsNotFoundError(err) {
		return err
	}

	return nil
}

func applyUpgradePatches(ctx context.Context, r controller.Writer, cluster *omni.Cluster, vc *config.VersionContract, patches ...kubernetes.UpgradeStep) (bool, error) {
	anyPatchApplied := false

	for _, patch := range patches {
		if err := safe.WriterModify(ctx, r,
			omni.NewConfigPatch(fmt.Sprintf("900-cm-%s-kubernetes-upgrade", patch.MachineID)),
			func(configPatch *omni.ConfigPatch) error {
				buffer, err := configPatch.TypedSpec().Value.GetUncompressedData()
				if err != nil {
					return err
				}

				defer buffer.Free()

				merged, err := kubernetes.MergePatch(buffer.Data(), patch.Patch.Patch)
				if err != nil {
					return fmt.Errorf("failed to merge kubernetes upgrade patch: %w", err)
				}

				// patch is already applied, skip it
				if bytes.Equal(buffer.Data(), merged) {
					return nil
				}

				configPatch.Metadata().Labels().Set(omni.LabelCluster, cluster.Metadata().ID())
				configPatch.Metadata().Labels().Set(omni.LabelClusterMachine, patch.MachineID)
				configPatch.Metadata().Labels().Set(omni.LabelSystemPatch, "")
				configPatch.Metadata().Annotations().Set(omni.VersionContract, vc.String())

				if err = configPatch.TypedSpec().Value.SetUncompressedData(merged); err != nil {
					return err
				}

				anyPatchApplied = true

				return nil
			}); err != nil {
			return false, err
		}
	}

	return anyPatchApplied, nil
}
