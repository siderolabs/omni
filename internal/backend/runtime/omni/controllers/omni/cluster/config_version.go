// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package cluster

import (
	"cmp"
	"context"

	"github.com/cosi-project/runtime/pkg/controller"
	"github.com/cosi-project/runtime/pkg/controller/generic/qtransform"
	"github.com/cosi-project/runtime/pkg/resource"
	"github.com/cosi-project/runtime/pkg/safe"
	"github.com/cosi-project/runtime/pkg/state"
	"github.com/siderolabs/talos/pkg/machinery/config"
	"go.uber.org/zap"

	"github.com/siderolabs/omni/client/pkg/omni/resources/omni"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/uncached"
)

// ConfigVersionController manages config version for each cluster.
type ConfigVersionController struct {
	*qtransform.QController[*omni.Cluster, *omni.ClusterConfigVersion]
}

// NewConfigVersionController initializes ConfigVersionController.
func NewConfigVersionController() *ConfigVersionController {
	ctrl := &ConfigVersionController{}

	ctrl.QController = qtransform.NewQController(
		qtransform.Settings[*omni.Cluster, *omni.ClusterConfigVersion]{
			Name: "ClusterConfigVersionController",
			MapMetadataFunc: func(cluster *omni.Cluster) *omni.ClusterConfigVersion {
				return omni.NewClusterConfigVersion(cluster.Metadata().ID())
			},
			UnmapMetadataFunc: func(clusterConfigVersion *omni.ClusterConfigVersion) *omni.Cluster {
				return omni.NewCluster(clusterConfigVersion.Metadata().ID())
			},
			TransformFunc: ctrl.transform,
		},
		qtransform.WithExtraMappedInput[*omni.ClusterConfigVersionContract](
			qtransform.MapperSameID[*omni.Cluster](),
		),
	)

	return ctrl
}

func (ctrl *ConfigVersionController) transform(ctx context.Context, r controller.Reader, _ *zap.Logger, cluster *omni.Cluster, clusterVersion *omni.ClusterConfigVersion) error {
	spec := clusterVersion.TypedSpec().Value

	reader := r

	// uncached, as the initial version is set only once and the version contract is created right before the cluster
	if spec.InitialVersion == "" {
		reader = uncached.Reader(r)
	}

	contract, err := ctrl.versionContractOf(ctx, reader, cluster.Metadata().ID())
	if err != nil {
		return err
	}

	if spec.InitialVersion == "" {
		if spec.InitialVersion, err = ctrl.initialVersionContract(cluster, contract); err != nil {
			return err
		}
	}

	spec.Version = cmp.Or(contract, spec.InitialVersion)

	return nil
}

func (*ConfigVersionController) versionContractOf(ctx context.Context, r controller.Reader, clusterID resource.ID) (string, error) {
	contract, err := safe.ReaderGetByID[*omni.ClusterConfigVersionContract](ctx, r, clusterID)
	if err != nil {
		if state.IsNotFoundError(err) {
			return "", nil
		}

		return "", err
	}

	return contract.TypedSpec().Value.Version, nil
}

func (*ConfigVersionController) initialVersionContract(cluster *omni.Cluster, contract string) (string, error) {
	if contract != "" {
		return contract, nil
	}

	if importVersion, ok := omni.GetImportInitialVersion(cluster, omni.ClusterImportInitialTalosVersion); ok {
		return VersionContract(importVersion)
	}

	if cluster.TypedSpec().Value.TalosVersion == "" {
		return "", nil
	}

	return VersionContract(cluster.TypedSpec().Value.TalosVersion)
}

// VersionContract returns the version contract (e.g. "v1.14") of the Talos version.
func VersionContract(talosVersion string) (string, error) {
	versionContract, err := config.ParseContractFromVersion(talosVersion)
	if err != nil {
		return "", err
	}

	return versionContract.String(), nil
}
