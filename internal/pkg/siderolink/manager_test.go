// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package siderolink_test

import (
	"context"
	"net"
	"testing"

	eventsapi "github.com/siderolabs/siderolink/api/events"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/protobuf/types/known/anypb"

	"github.com/siderolabs/omni/client/api/omni/specs"
	"github.com/siderolabs/omni/internal/pkg/errgroup"
	"github.com/siderolabs/omni/internal/pkg/siderolink"
)

func TestDisconnectedBelowFloor(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		spec                 *specs.SiderolinkSpec
		name                 string
		checkPeerConnection  bool
		disconnectBelowFloor bool
		expected             bool
		expectErr            bool
	}{
		{name: "dropped below floor", spec: &specs.SiderolinkSpec{Connected: true, TalosVersion: "v1.5.0"}, checkPeerConnection: true, disconnectBelowFloor: true, expected: true},
		{name: "dropped without version", spec: &specs.SiderolinkSpec{Connected: true}, checkPeerConnection: true, disconnectBelowFloor: true, expected: true},
		{name: "already disconnected", spec: &specs.SiderolinkSpec{TalosVersion: "v1.5.0"}, checkPeerConnection: true, disconnectBelowFloor: true},
		{name: "at floor", spec: &specs.SiderolinkSpec{Connected: true, TalosVersion: "v1.6.0"}, checkPeerConnection: true, disconnectBelowFloor: true},
		{name: "grace period", spec: &specs.SiderolinkSpec{Connected: true, TalosVersion: "v1.5.0"}, disconnectBelowFloor: true},
		{name: "floor not enforced", spec: &specs.SiderolinkSpec{Connected: true, TalosVersion: "v1.5.0"}, checkPeerConnection: true},
		{name: "invalid version", spec: &specs.SiderolinkSpec{Connected: true, TalosVersion: "not-a-version"}, checkPeerConnection: true, disconnectBelowFloor: true, expectErr: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			disconnected, err := siderolink.DisconnectedBelowFloor(tt.spec, tt.checkPeerConnection, tt.disconnectBelowFloor)
			if tt.expectErr {
				assert.Error(t, err)

				return
			}

			assert.NoError(t, err)
			assert.Equal(t, tt.expected, disconnected)
		})
	}
}

func TestEventSinkEmptyRequest(t *testing.T) {
	t.Parallel()

	lis, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)

	ctx, cancel := context.WithCancel(t.Context())
	eg, egCtx := errgroup.WithContext(ctx)

	t.Cleanup(func() {
		cancel()
		require.NoError(t, eg.Wait())
	})

	siderolink.StartEventsGRPC(egCtx, eg, lis, zaptest.NewLogger(t))

	conn, err := grpc.NewClient(lis.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)

	defer conn.Close() //nolint:errcheck

	client := eventsapi.NewEventSinkServiceClient(conn)

	_, err = client.Publish(t.Context(), &eventsapi.EventRequest{}, grpc.WaitForReady(true))
	require.NoError(t, err)

	_, err = client.Publish(t.Context(), &eventsapi.EventRequest{
		Data: &anypb.Any{
			TypeUrl: "unknown",
		},
	})
	require.NoError(t, err)
}
