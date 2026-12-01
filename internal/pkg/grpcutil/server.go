// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

// Package grpcutil provides utility functions for gRPC servers and clients.
package grpcutil

import (
	"context"
	"errors"
	"net"
	"time"

	grpc_recovery "github.com/grpc-ecosystem/go-grpc-middleware/v2/interceptors/recovery"
	"go.uber.org/zap"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/siderolabs/omni/client/pkg/panichandler"
	"github.com/siderolabs/omni/internal/pkg/errgroup"
)

// RecoveryOption returns a gRPC recovery option that logs the panic stack and returns a generic internal error.
func RecoveryOption(logger *zap.Logger) grpc_recovery.Option {
	return grpc_recovery.WithRecoveryHandler(func(p any) error {
		if logger != nil {
			logger.Error("grpc panic", zap.Any("panic", p), zap.Stack("stack"))
		}

		return status.Error(codes.Internal, "internal error")
	})
}

// RunServer starts gRPC server on top of the provided listener, stops it when the context is done.
func RunServer(ctx context.Context, server *grpc.Server, lis net.Listener, eg *errgroup.Group, logger *zap.Logger) {
	eg.Go(func() error {
		err := server.Serve(lis)
		if !errors.Is(err, grpc.ErrServerStopped) {
			return err
		}

		return nil
	})

	eg.Go(func() error {
		serverGracefulStop(server, ctx, logger)

		return nil
	})
}

func serverGracefulStop(server *grpc.Server, ctx context.Context, logger *zap.Logger) {
	<-ctx.Done()

	stopped := make(chan struct{})

	shutdownCtx, cancel := context.WithTimeout(context.Background(), time.Second*5)
	defer cancel()

	panichandler.Go(func() {
		server.GracefulStop()
		close(stopped)
	}, logger)

	select {
	case <-shutdownCtx.Done():
		server.Stop()
	case <-stopped:
		server.Stop()
	}
}
