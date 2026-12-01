// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package kms_test

import (
	"context"
	"net"
	"strings"
	"testing"

	"github.com/cosi-project/runtime/pkg/state"
	"github.com/cosi-project/runtime/pkg/state/impl/inmem"
	kmsapi "github.com/siderolabs/kms-client/api/kms"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	"github.com/siderolabs/omni/internal/pkg/kms"
)

func TestManagerRejectsOversizedNodeUUID(t *testing.T) {
	t.Parallel()

	core, logs := observer.New(zap.ErrorLevel)
	st := state.WrapCore(inmem.NewState())
	manager := kms.NewManager(st, zap.New(core))

	lis, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { lis.Close() }) //nolint:errcheck

	srv := grpc.NewServer()
	manager.Register(srv)

	go func() { srv.Serve(lis) }() //nolint:errcheck

	t.Cleanup(srv.Stop)

	conn, err := grpc.NewClient(lis.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	t.Cleanup(func() { conn.Close() }) //nolint:errcheck

	client := kmsapi.NewKMSServiceClient(conn)

	oversized := strings.Repeat("a", 1025)

	_, err = client.Seal(context.Background(), &kmsapi.Request{
		NodeUuid: oversized,
		Data:     []byte("secret"),
	})
	require.Equal(t, codes.InvalidArgument, status.Code(err))
	assert.Zero(t, logs.Len())

	_, err = client.Unseal(context.Background(), &kmsapi.Request{
		NodeUuid: oversized,
		Data:     []byte("secret"),
	})
	require.Equal(t, codes.InvalidArgument, status.Code(err))
	assert.Zero(t, logs.Len())
}
