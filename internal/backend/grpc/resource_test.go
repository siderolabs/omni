// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package grpc_test

import (
	"context"
	"testing"

	"github.com/cosi-project/runtime/api/v1alpha1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/siderolabs/omni/client/api/common"
	"github.com/siderolabs/omni/client/api/omni/resources"
	"github.com/siderolabs/omni/internal/backend/dns"
	grpcomni "github.com/siderolabs/omni/internal/backend/grpc"
	"github.com/siderolabs/omni/internal/backend/runtime"
	k8sruntime "github.com/siderolabs/omni/internal/backend/runtime/kubernetes"
	talosruntime "github.com/siderolabs/omni/internal/backend/runtime/talos"
	"github.com/siderolabs/omni/internal/pkg/grpcutil/grpczap/ctxzap"
)

type countingNodeResolver struct {
	machineID string
	calls     int
}

func (r *countingNodeResolver) Resolve(string, string) (dns.Info, error) {
	r.calls++

	return dns.Info{ID: r.machineID}, nil
}

// TestMachineOptionsResolveOnlyForTalosRuntime checks that the node headers reach the resolver only for the runtime
// that consumes them, and that what it resolves them to is what the query targets.
func TestMachineOptionsResolveOnlyForTalosRuntime(t *testing.T) {
	const machineID = "6d0b70b0-de37-4b1d-9b5a-3f4c0a9b6f41"

	for _, test := range []struct {
		name     string
		runtime  string
		node     string
		machines []string
	}{
		{name: "omni runtime", runtime: common.Runtime_Omni.String(), node: "some-machine"},
		{name: "kubernetes runtime", runtime: common.Runtime_Kubernetes.String(), node: "some-machine"},
		{name: "no runtime header", node: "some-machine"},
		{name: "talos runtime without a node header", runtime: common.Runtime_Talos.String()},
		{
			name:     "talos runtime with a node header",
			runtime:  common.Runtime_Talos.String(),
			node:     "some-machine",
			machines: []string{machineID},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			resolver := &countingNodeResolver{machineID: machineID}
			server := grpcomni.NewResourceServer(nil, nil, nil, resolver)

			md := metadata.New(nil)
			if test.runtime != "" {
				md.Set("runtime", test.runtime)
			}

			if test.node != "" {
				md.Set("node", test.node)
			}

			opts, err := server.MachineOptions(context.Background(), md)
			require.NoError(t, err)

			require.Equal(t, test.machines, runtime.NewQueryOptions(opts...).Machines)

			if test.machines == nil {
				require.Zero(t, resolver.calls, "the node headers must not be resolved for this request")
			}
		})
	}
}

type stubRuntime struct {
	runtime.Runtime

	get    func(context.Context, ...runtime.QueryOption) (any, error)
	list   func(context.Context, ...runtime.QueryOption) (runtime.ListResult, error)
	watch  func(context.Context, chan<- runtime.WatchResponse, ...runtime.QueryOption) error
	create func(context.Context, *resources.Resource, ...runtime.QueryOption) error
	update func(context.Context, *resources.Resource, ...runtime.QueryOption) error
}

func (r stubRuntime) Get(ctx context.Context, opts ...runtime.QueryOption) (any, error) {
	return r.get(ctx, opts...)
}

func (r stubRuntime) List(ctx context.Context, opts ...runtime.QueryOption) (runtime.ListResult, error) {
	return r.list(ctx, opts...)
}

func (r stubRuntime) Watch(ctx context.Context, ch chan<- runtime.WatchResponse, opts ...runtime.QueryOption) error {
	return r.watch(ctx, ch, opts...)
}

func (r stubRuntime) Create(ctx context.Context, res *resources.Resource, opts ...runtime.QueryOption) error {
	return r.create(ctx, res, opts...)
}

func (r stubRuntime) Update(ctx context.Context, res *resources.Resource, opts ...runtime.QueryOption) error {
	return r.update(ctx, res, opts...)
}

type stubWatchServer struct {
	grpc.ServerStream

	ctx  context.Context //nolint:containedctx
	send func(*resources.WatchResponse) error
}

func (s *stubWatchServer) Context() context.Context {
	return s.ctx
}

func (s *stubWatchServer) Send(resp *resources.WatchResponse) error {
	if s.send != nil {
		return s.send(resp)
	}

	return nil
}

func TestResourceServerCreateUpdateNilChecks(t *testing.T) {
	t.Parallel()

	for _, rt := range []struct {
		runtime runtime.Runtime
		name    string
	}{
		{name: common.Runtime_Kubernetes.String(), runtime: &k8sruntime.Runtime{}},
		{name: common.Runtime_Talos.String(), runtime: &talosruntime.Runtime{}},
	} {
		t.Run(rt.name, func(t *testing.T) {
			t.Parallel()

			runtimes := map[string]runtime.Runtime{rt.name: rt.runtime}
			server := grpcomni.NewResourceServer(nil, runtimes, nil, nil)
			ctx := metadata.NewIncomingContext(t.Context(), metadata.Pairs("runtime", rt.name))

			_, err := server.Create(ctx, &resources.CreateRequest{})
			require.Equal(t, codes.InvalidArgument, status.Code(err))

			_, err = server.Create(ctx, &resources.CreateRequest{Resource: &resources.Resource{}})
			require.Equal(t, codes.InvalidArgument, status.Code(err))

			_, err = server.Update(ctx, &resources.UpdateRequest{})
			require.Equal(t, codes.InvalidArgument, status.Code(err))

			_, err = server.Update(ctx, &resources.UpdateRequest{Resource: &resources.Resource{}})
			require.Equal(t, codes.InvalidArgument, status.Code(err))

			validRes := &resources.Resource{
				Metadata: &v1alpha1.Metadata{
					Namespace: "default",
					Type:      "ConfigPatches.omni.sidero.dev",
					Id:        "test-patch",
				},
			}

			_, err = server.Create(ctx, &resources.CreateRequest{Resource: validRes})
			require.Equal(t, codes.Unimplemented, status.Code(err))

			_, err = server.Update(ctx, &resources.UpdateRequest{Resource: validRes})
			require.Equal(t, codes.Unimplemented, status.Code(err))
		})
	}
}

func TestResourceServerCreateUpdateForwardsRawResource(t *testing.T) {
	t.Parallel()

	for _, code := range []codes.Code{codes.PermissionDenied, codes.Unauthenticated} {
		t.Run(code.String(), func(t *testing.T) {
			t.Parallel()

			var gotRes *resources.Resource

			runtimes := map[string]runtime.Runtime{
				common.Runtime_Omni.String(): runtime.NewProxyRuntime(stubRuntime{
					create: func(_ context.Context, res *resources.Resource, _ ...runtime.QueryOption) error {
						gotRes = res

						return status.Error(code, "denied")
					},
					update: func(_ context.Context, res *resources.Resource, _ ...runtime.QueryOption) error {
						gotRes = res

						return status.Error(code, "denied")
					},
				}),
			}

			server := grpcomni.NewResourceServer(nil, runtimes, nil, nil)
			ctx := metadata.NewIncomingContext(t.Context(), metadata.Pairs("runtime", common.Runtime_Omni.String()))

			res := &resources.Resource{
				Metadata: &v1alpha1.Metadata{
					Namespace: "default",
					Type:      "ConfigPatches.omni.sidero.dev",
					Id:        "test-patch",
				},
				Spec: "{not-valid-json",
			}

			_, err := server.Create(ctx, &resources.CreateRequest{Resource: res})
			require.Equal(t, code, status.Code(err))
			require.Same(t, res, gotRes)

			gotRes = nil

			_, err = server.Update(ctx, &resources.UpdateRequest{Resource: res})
			require.Equal(t, code, status.Code(err))
			require.Same(t, res, gotRes)
		})
	}
}

func TestResourceServerNegativePagination(t *testing.T) {
	t.Parallel()

	called := false

	runtimes := map[string]runtime.Runtime{
		common.Runtime_Omni.String(): stubRuntime{
			watch: func(context.Context, chan<- runtime.WatchResponse, ...runtime.QueryOption) error {
				called = true

				return nil
			},
		},
	}

	server := grpcomni.NewResourceServer(nil, runtimes, nil, nil)
	ctx := metadata.NewIncomingContext(t.Context(), metadata.Pairs("runtime", common.Runtime_Omni.String()))

	for _, req := range []*resources.WatchRequest{
		{Offset: -1},
		{Limit: -1},
	} {
		err := server.Watch(req, &stubWatchServer{ctx: ctx})
		require.Equal(t, codes.InvalidArgument, status.Code(err))
	}

	require.False(t, called)
}

func TestResourceServerWatchPanicScrubbing(t *testing.T) {
	t.Parallel()

	t.Run("watch runtime panic is scrubbed", func(t *testing.T) {
		t.Parallel()

		core, logs := observer.New(zap.ErrorLevel)
		baseCtx := ctxzap.ToContext(t.Context(), zap.New(core))
		ctx := metadata.NewIncomingContext(baseCtx, metadata.Pairs("runtime", common.Runtime_Omni.String()))

		runtimes := map[string]runtime.Runtime{
			common.Runtime_Omni.String(): runtime.NewProxyRuntime(stubRuntime{
				watch: func(context.Context, chan<- runtime.WatchResponse, ...runtime.QueryOption) error {
					panic("raw runtime panic secret")
				},
			}),
		}

		server := grpcomni.NewResourceServer(nil, runtimes, nil, nil)

		err := server.Watch(&resources.WatchRequest{}, &stubWatchServer{ctx: ctx})
		require.Equal(t, codes.Internal, status.Code(err))
		assert.Equal(t, "internal error", status.Convert(err).Message())
		assert.NotContains(t, err.Error(), "raw runtime panic secret")
		assert.NotContains(t, err.Error(), "goroutine")
		require.Len(t, logs.All(), 1)
		assert.Contains(t, logs.All()[0].ContextMap()["error"], "raw runtime panic secret")
	})

	t.Run("watch send panic is scrubbed", func(t *testing.T) {
		t.Parallel()

		core, logs := observer.New(zap.ErrorLevel)
		baseCtx := ctxzap.ToContext(t.Context(), zap.New(core))
		ctx := metadata.NewIncomingContext(baseCtx, metadata.Pairs("runtime", common.Runtime_Omni.String()))

		runtimes := map[string]runtime.Runtime{
			common.Runtime_Omni.String(): runtime.NewProxyRuntime(stubRuntime{
				watch: func(ctx context.Context, ch chan<- runtime.WatchResponse, _ ...runtime.QueryOption) error {
					select {
					case ch <- new(runtime.NewBasicResponse("", "", &resources.WatchResponse{
						Event: &resources.Event{EventType: resources.EventType_BOOTSTRAPPED},
					})):
					case <-ctx.Done():
						return ctx.Err()
					}

					<-ctx.Done()

					return nil
				},
			}),
		}

		server := grpcomni.NewResourceServer(nil, runtimes, nil, nil)

		err := server.Watch(&resources.WatchRequest{}, &stubWatchServer{
			ctx: ctx,
			send: func(*resources.WatchResponse) error {
				panic("raw send panic secret")
			},
		})
		require.Equal(t, codes.Internal, status.Code(err))
		assert.Equal(t, "internal error", status.Convert(err).Message())
		assert.NotContains(t, err.Error(), "raw send panic secret")
		assert.NotContains(t, err.Error(), "goroutine")
		require.Len(t, logs.All(), 1)
		assert.Contains(t, logs.All()[0].ContextMap()["error"], "raw send panic secret")
	})
}
