// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package siderolink

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"fmt"
	"net/netip"

	"github.com/siderolabs/gen/channel"
	"github.com/siderolabs/siderolink/pkg/wireguard"
	"go.uber.org/zap"
	"golang.zx2c4.com/wireguard/wgctrl/wgtypes"

	"github.com/siderolabs/omni/client/api/omni/specs"
	"github.com/siderolabs/omni/internal/backend/logging"
)

// noKnownEndpointError is what wireguard-go reports when it has to send to a peer it has never heard from.
//
// It comes from an inline errors.New, so there is no sentinel to compare against.
const noKnownEndpointError = "no known endpoint for peer"

// wireguardLogger builds the logger for the WireGuard device.
//
// A peer keeps its configuration while its machine is offline, so every keepalive-triggered handshake
// attempt fails until that machine dials in, and wireguard-go reports each failure. That works out to
// about one warning every four seconds per offline machine, which buries everything else once a few of
// them pile up. Nothing is lost by dropping them, since the Link resource already reports whether a
// machine is connected.
func wireguardLogger(logger *zap.Logger) *zap.Logger {
	return logging.DropMessagesContaining(logging.IncreaseLevel(logger, zap.InfoLevel), noKnownEndpointError)
}

// WireguardHandler abstraction around peer handler and wgDevice.
type WireguardHandler interface {
	SetupDevice(wireguard.DeviceConfig) error
	Shutdown() error
	Run(context.Context, *zap.Logger) error
	PeerEvent(context.Context, *specs.SiderolinkSpec, wgtypes.Key, bool) error
	Peers() ([]wgtypes.Peer, error)
}

// PhysicalWireguardHandler implements WireguardHandler interface.
type PhysicalWireguardHandler struct {
	wgDevice *wireguard.Device
	events   chan wireguard.PeerEvent
}

// DefaultWireguardHandler is a default wireguard handler to be used with the siderolink manager.
var DefaultWireguardHandler = &PhysicalWireguardHandler{events: make(chan wireguard.PeerEvent, 500)}

// PeerEvent implements WireguardHandler.
func (handler *PhysicalWireguardHandler) PeerEvent(ctx context.Context, spec *specs.SiderolinkSpec, presharedKey wgtypes.Key, deleted bool) error {
	address, err := netip.ParsePrefix(spec.NodeSubnet)
	if err != nil {
		return err
	}

	pubKey, err := wgtypes.ParseKey(spec.NodePublicKey)
	if err != nil {
		return err
	}

	var virtualAddrPort netip.AddrPort

	if spec.VirtualAddrport != "" {
		virtualAddrPort, err = netip.ParseAddrPort(spec.VirtualAddrport)
		if err != nil {
			return err
		}
	}

	channel.SendWithContext(ctx, handler.events, wireguard.PeerEvent{
		PubKey:                      pubKey,
		Remove:                      deleted,
		Endpoint:                    spec.LastEndpoint,
		Address:                     address.Addr(),
		PersistentKeepAliveInterval: new(wireguard.RecommendedPersistentKeepAliveInterval),
		VirtualAddr:                 virtualAddrPort.Addr(),
		PresharedKey:                &presharedKey,
	})

	return nil
}

// PresharedKey derives the WireGuard pre-shared key of the peer with the given public key from the pre-shared key seed.
func PresharedKey(seed, nodePublicKey string) (wgtypes.Key, error) {
	seedKey, err := wgtypes.ParseKey(seed)
	if err != nil {
		return wgtypes.Key{}, fmt.Errorf("failed to parse the pre-shared key seed: %w", err)
	}

	publicKey, err := wgtypes.ParseKey(nodePublicKey)
	if err != nil {
		return wgtypes.Key{}, fmt.Errorf("failed to parse the node public key: %w", err)
	}

	mac := hmac.New(sha256.New, seedKey[:])
	mac.Write(publicKey[:])

	return wgtypes.NewKey(mac.Sum(nil))
}

// EventCh implements the wireguard.PeerSource interface.
func (handler *PhysicalWireguardHandler) EventCh() <-chan wireguard.PeerEvent {
	return handler.events
}

// SetupDevice implements WireguardHandler.
func (handler *PhysicalWireguardHandler) SetupDevice(cfg wireguard.DeviceConfig) error {
	var err error

	handler.wgDevice, err = wireguard.NewDevice(cfg)
	if err != nil {
		return fmt.Errorf("error initializing wgDevice: %w", err)
	}

	return nil
}

// Shutdown implements WireguardHandler.
func (handler *PhysicalWireguardHandler) Shutdown() error {
	return handler.wgDevice.Close()
}

// Run implements WireguardHandler.
func (handler *PhysicalWireguardHandler) Run(ctx context.Context, logger *zap.Logger) error {
	return handler.wgDevice.Run(ctx, logger, handler)
}

// Peers implements WireguardHandler.
func (handler *PhysicalWireguardHandler) Peers() ([]wgtypes.Peer, error) {
	if handler.wgDevice == nil {
		return []wgtypes.Peer{}, nil
	}

	return handler.wgDevice.Peers()
}
