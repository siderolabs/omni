// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package omni

import (
	"context"
	"fmt"

	"github.com/cosi-project/runtime/pkg/controller"
	"github.com/cosi-project/runtime/pkg/controller/generic"
	"github.com/cosi-project/runtime/pkg/controller/generic/qtransform"
	"github.com/cosi-project/runtime/pkg/resource"
	"github.com/cosi-project/runtime/pkg/resource/protobuf"
	"github.com/cosi-project/runtime/pkg/safe"
	"github.com/cosi-project/runtime/pkg/state"
	"github.com/siderolabs/gen/xerrors"
	"go.uber.org/zap"
	"golang.zx2c4.com/wireguard/wgctrl/wgtypes"

	"github.com/siderolabs/omni/client/api/omni/specs"
	"github.com/siderolabs/omni/client/pkg/constants"
	siderolinkres "github.com/siderolabs/omni/client/pkg/omni/resources/siderolink"
	siderolinkclient "github.com/siderolabs/omni/client/pkg/siderolink"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/helpers"
	"github.com/siderolabs/omni/internal/pkg/siderolink"
)

type siderolinkSpecWrapper interface {
	generic.ResourceWithRD
	TypedSpec() *protobuf.ResourceSpec[specs.SiderolinkSpec, *specs.SiderolinkSpec]
}

// NewLinkStatusController initializes LinkStatusController.
func NewLinkStatusController[T siderolinkSpecWrapper](peers *siderolink.PeersPool, disconnectBelowTalosVersionFloor bool) *qtransform.QController[T, *siderolinkres.LinkStatus] {
	var r T

	handler := &linkStatusHandler[T]{
		peers:                            peers,
		disconnectBelowTalosVersionFloor: disconnectBelowTalosVersionFloor,
	}

	return qtransform.NewQController(
		qtransform.Settings[T, *siderolinkres.LinkStatus]{
			Name: fmt.Sprintf("LinkStatusController[%s]", r.ResourceDefinition().Type),
			MapMetadataFunc: func(res T) *siderolinkres.LinkStatus {
				return siderolinkres.NewLinkStatus(res)
			},
			UnmapMetadataFunc: func(res *siderolinkres.LinkStatus) T {
				link, err := protobuf.CreateResource(r.ResourceDefinition().Type)
				if err != nil {
					panic(err)
				}

				*link.Metadata() = resource.NewMetadata(
					r.ResourceDefinition().DefaultNamespace,
					r.ResourceDefinition().Type,
					res.TypedSpec().Value.LinkId,
					resource.VersionUndefined,
				)

				return link.(T) //nolint:forcetypeassert,errcheck
			},
			TransformFunc:        handler.reconcileRunning,
			FinalizerRemovalFunc: handler.reconcileTearingDown,
		},
		qtransform.WithExtraMappedInput[*siderolinkres.GRPCTunnelConfig](
			qtransform.MapperSameID[T](),
		),
		qtransform.WithExtraMappedInput[*siderolinkres.Config](
			qtransform.MapperNone(),
		),
		qtransform.WithOutputKind(controller.OutputShared),
		qtransform.WithConcurrency(32),
	)
}

type linkStatusHandler[T siderolinkSpecWrapper] struct {
	peers                            *siderolink.PeersPool
	disconnectBelowTalosVersionFloor bool
}

func (handler *linkStatusHandler[T]) isBelowTalosVersionFloor(logger *zap.Logger, talosVersion string) bool {
	belowFloor, err := siderolinkclient.IsBelowTalosVersionFloorOrMissing(talosVersion)
	if err != nil {
		logger.Warn("keeping the machine connected, its Talos version cannot be checked against the floor", zap.Error(err))

		return false
	}

	return belowFloor
}

func (handler *linkStatusHandler[T]) reconcileRunning(ctx context.Context, r controller.Reader, logger *zap.Logger, link T, linkStatus *siderolinkres.LinkStatus) error {
	grpcTunnelConfig, err := safe.ReaderGetByID[*siderolinkres.GRPCTunnelConfig](ctx, r, link.Metadata().ID())
	if err != nil && !state.IsNotFoundError(err) {
		return err
	}

	if grpcTunnelConfig != nil {
		// If the existing link's tunnel mode does not match grpcTunnelConfig, we remove the
		// peer without recreating it. This forces the machine to reconnect after 4 minutes
		// and 35 seconds. During that reconnect, the machine will call the provision API again,
		// this time sending the correct gRPC tunnel mode, which updates the link resource.
		// The controller will then add the new peer.
		//
		// If grpcTunnelConfig is reverted within that 4 minute 35 second window, the controller
		// will recreate the peer using the old mode, and the machine will become reachable again.
		if (link.TypedSpec().Value.VirtualAddrport != "") != grpcTunnelConfig.TypedSpec().Value.Enabled {
			if err := handler.peers.Remove(ctx, siderolink.GetPeerID(linkStatus.TypedSpec().Value), link.Metadata()); err != nil {
				return err
			}

			return xerrors.NewTaggedf[qtransform.DestroyOutputTag]("removed peer")
		}
	}

	if handler.disconnectBelowTalosVersionFloor && handler.isBelowTalosVersionFloor(logger, link.TypedSpec().Value.TalosVersion) {
		statusPeerID := siderolink.GetPeerID(linkStatus.TypedSpec().Value)
		if err := handler.peers.Remove(ctx, statusPeerID, link.Metadata()); err != nil {
			return err
		}

		if linkPeerID := siderolink.GetPeerID(link.TypedSpec().Value); linkPeerID != statusPeerID {
			if err := handler.peers.Remove(ctx, linkPeerID, link.Metadata()); err != nil {
				return err
			}
		}

		return xerrors.NewTaggedf[qtransform.DestroyOutputTag]("removed peer, Talos version %q is below %s", link.TypedSpec().Value.TalosVersion, constants.TalosVersionFloor)
	}

	if handler.needsPeerUpdate(linkStatus.TypedSpec().Value, link.TypedSpec().Value) {
		// remove the old peer to re-create it
		if err := handler.peers.Remove(ctx, siderolink.GetPeerID(linkStatus.TypedSpec().Value), link.Metadata()); err != nil {
			return err
		}
	}

	presharedKey, keyErr := handler.presharedKey(ctx, r, link.TypedSpec().Value)
	if keyErr != nil {
		return keyErr
	}

	if err := handler.peers.Add(ctx, link.TypedSpec().Value, presharedKey, link.Metadata()); err != nil {
		return err
	}

	linkStatus.TypedSpec().Value.NodePublicKey = link.TypedSpec().Value.NodePublicKey
	linkStatus.TypedSpec().Value.NodeSubnet = link.TypedSpec().Value.NodeSubnet
	linkStatus.TypedSpec().Value.VirtualAddrport = link.TypedSpec().Value.VirtualAddrport

	linkStatus.TypedSpec().Value.LinkId = link.Metadata().ID()

	helpers.CopyAllAnnotations(link, linkStatus)

	return nil
}

func (handler *linkStatusHandler[T]) presharedKey(ctx context.Context, r controller.Reader, spec *specs.SiderolinkSpec) (wgtypes.Key, error) {
	if !spec.PresharedKeySupported {
		return wgtypes.Key{}, nil
	}

	config, err := safe.ReaderGetByID[*siderolinkres.Config](ctx, r, siderolinkres.ConfigID)
	if err != nil {
		return wgtypes.Key{}, err
	}

	return siderolink.PresharedKey(config.TypedSpec().Value.PresharedKeySeed, spec.NodePublicKey)
}

func (handler *linkStatusHandler[T]) reconcileTearingDown(ctx context.Context, _ controller.Reader, _ *zap.Logger, link T) error {
	return handler.peers.Remove(ctx, siderolink.GetPeerID(link.TypedSpec().Value), link.Metadata())
}

func (handler *linkStatusHandler[T]) needsPeerUpdate(oldSpec, newSpec linkSpec) bool {
	if oldSpec.GetNodePublicKey() != "" && oldSpec.GetNodePublicKey() != newSpec.GetNodePublicKey() {
		return true
	}

	return false
}

type linkSpec interface {
	GetVirtualAddrport() string
	GetNodePublicKey() string
}
