// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package cluster

import (
	"context"
	"fmt"
	"net/netip"
	"slices"
	"strings"

	"github.com/cosi-project/runtime/pkg/controller"
	"github.com/cosi-project/runtime/pkg/controller/generic/qtransform"
	"github.com/cosi-project/runtime/pkg/resource"
	"github.com/cosi-project/runtime/pkg/safe"
	"github.com/cosi-project/runtime/pkg/state"
	"github.com/siderolabs/gen/xerrors"
	"github.com/siderolabs/talos/pkg/machinery/config"
	"github.com/siderolabs/talos/pkg/machinery/config/container"
	"github.com/siderolabs/talos/pkg/machinery/config/encoder"
	configcluster "github.com/siderolabs/talos/pkg/machinery/config/types/cluster"
	"go.uber.org/zap"

	"github.com/siderolabs/omni/client/pkg/omni/resources/omni"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/omni/internal/mappers"
	"github.com/siderolabs/omni/internal/pkg/siderolink"
)

// StaticEndpointsConfigPatchPrefix is the prefix for the system config patch that contains the static endpoints config.
const StaticEndpointsConfigPatchPrefix = "950-static-endpoints-"

// StaticEndpointsConfigPatchController creates the system config patch that contains the StaticEndpointsConfig document.
//
// The document lists the SideroLink address of Omni, which serves trustd, and the node addresses of the control plane machines.
// Talos uses them to reach trustd and etcd when neither the discovery service nor Kubernetes provides the endpoints.
type StaticEndpointsConfigPatchController struct {
	*qtransform.QController[*omni.ClusterStatus, *omni.ConfigPatch]
}

// NewStaticEndpointsConfigPatchController initializes StaticEndpointsConfigPatchController.
func NewStaticEndpointsConfigPatchController() *StaticEndpointsConfigPatchController {
	ctrl := &StaticEndpointsConfigPatchController{}

	ctrl.QController = qtransform.NewQController(
		qtransform.Settings[*omni.ClusterStatus, *omni.ConfigPatch]{
			Name: "StaticEndpointsConfigPatchController",
			MapMetadataFunc: func(clusterStatus *omni.ClusterStatus) *omni.ConfigPatch {
				return omni.NewConfigPatch(StaticEndpointsConfigPatchPrefix + clusterStatus.Metadata().ID())
			},
			UnmapMetadataFunc: func(configPatch *omni.ConfigPatch) *omni.ClusterStatus {
				return omni.NewClusterStatus(strings.TrimPrefix(configPatch.Metadata().ID(), StaticEndpointsConfigPatchPrefix))
			},
			TransformExtraOutputFunc: ctrl.reconcile,
		},
		// the cluster machine status is destroyed with its labels, so it also maps a control plane machine leaving the cluster
		qtransform.WithExtraMappedInput[*omni.ClusterMachineStatus](
			mappers.MapByClusterLabelOnlyControlplane[*omni.ClusterStatus](),
		),
		qtransform.WithExtraMappedInput[*omni.MachineStatus](
			mappers.MapByClusterLabelOnlyControlplane[*omni.ClusterStatus](),
		),
		qtransform.WithOutputKind(controller.OutputShared),
	)

	return ctrl
}

func (ctrl *StaticEndpointsConfigPatchController) reconcile(ctx context.Context, r controller.ReaderWriter, _ *zap.Logger, clusterStatus *omni.ClusterStatus,
	configPatch *omni.ConfigPatch,
) error {
	configVersionContract := clusterStatus.TypedSpec().Value.ConfigVersionContract
	if configVersionContract == "" {
		return xerrors.NewTaggedf[qtransform.SkipReconcileTag]("Talos config contract of the cluster is not set yet")
	}

	vc, err := config.ParseContractFromVersion(configVersionContract)
	if err != nil {
		return fmt.Errorf("failed to parse Talos config contract: %w", err)
	}

	if !vc.Greater(config.TalosVersion1_14) {
		return xerrors.NewTaggedf[qtransform.DestroyOutputTag]("Talos config contract of the cluster doesn't support the StaticEndpointsConfig document")
	}

	clusterMachineStatuses, err := safe.ReaderListAll[*omni.ClusterMachineStatus](ctx, r, state.WithLabelQuery(
		resource.LabelEqual(omni.LabelCluster, clusterStatus.Metadata().ID()),
		resource.LabelExists(omni.LabelControlPlaneRole),
	))
	if err != nil {
		return fmt.Errorf("failed to list cluster machine statuses: %w", err)
	}

	addresses := []netip.Addr{netip.MustParseAddr(siderolink.ListenHost)}

	for clusterMachineStatus := range clusterMachineStatuses.All() {
		var machineStatus *omni.MachineStatus

		machineStatus, err = safe.ReaderGetByID[*omni.MachineStatus](ctx, r, clusterMachineStatus.Metadata().ID())
		if err != nil {
			if state.IsNotFoundError(err) {
				continue
			}

			return fmt.Errorf("failed to get machine status: %w", err)
		}

		for _, address := range machineStatus.TypedSpec().Value.GetNetwork().GetAddresses() {
			prefix, parseErr := netip.ParsePrefix(address)
			if parseErr != nil {
				return fmt.Errorf("failed to parse address %q of machine %q: %w", address, machineStatus.Metadata().ID(), parseErr)
			}

			addresses = append(addresses, prefix.Addr())
		}
	}

	// sorted, so that an address moving between the nodes, e.g. a VIP, doesn't change the patch
	slices.SortFunc(addresses, netip.Addr.Compare)

	document := configcluster.NewStaticEndpointsConfigV1Alpha1()
	document.EndpointAddresses = slices.Compact(addresses)

	ctr, err := container.New(document)
	if err != nil {
		return fmt.Errorf("failed to build static endpoints config document: %w", err)
	}

	data, err := ctr.EncodeBytes(encoder.WithComments(encoder.CommentsDisabled))
	if err != nil {
		return fmt.Errorf("failed to encode static endpoints config document: %w", err)
	}

	configPatch.Metadata().Labels().Set(omni.LabelSystemPatch, "")
	configPatch.Metadata().Labels().Set(omni.LabelCluster, clusterStatus.Metadata().ID())

	return configPatch.TypedSpec().Value.SetUncompressedData(data)
}
