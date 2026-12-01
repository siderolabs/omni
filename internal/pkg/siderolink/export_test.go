// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package siderolink

import (
	"context"
	"net"

	"go.uber.org/zap"

	"github.com/siderolabs/omni/internal/pkg/errgroup"
)

var DisconnectedBelowFloor = disconnectedBelowFloor

// StartEventsGRPC starts the events gRPC server on lis for testing.
func StartEventsGRPC(ctx context.Context, eg *errgroup.Group, lis net.Listener, logger *zap.Logger) {
	(&Manager{logger: logger}).startEventsGRPC(ctx, eg, lis)
}
