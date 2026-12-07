// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

// Package grpc implements gRPC server.
package grpc

import (
	"compress/gzip"
	"context"
	"fmt"
	"iter"
	"math"
	"net"
	"net/http"

	gateway "github.com/grpc-ecosystem/grpc-gateway/v2/runtime"
	"github.com/prometheus/client_golang/prometheus"
	"go.uber.org/zap"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	"github.com/siderolabs/omni/client/api/talos/machine"
	"github.com/siderolabs/omni/client/pkg/constants"
	"github.com/siderolabs/omni/client/pkg/imagefactory"
	"github.com/siderolabs/omni/internal/backend/dns"
	"github.com/siderolabs/omni/internal/backend/grpc/cookies"
	"github.com/siderolabs/omni/internal/backend/logging"
	"github.com/siderolabs/omni/internal/backend/monitoring"
	"github.com/siderolabs/omni/internal/backend/runtime"
	"github.com/siderolabs/omni/internal/backend/runtime/omni"
	"github.com/siderolabs/omni/internal/backend/talos/lifecycle"
	"github.com/siderolabs/omni/internal/memconn"
	oidcauth "github.com/siderolabs/omni/internal/pkg/auth/oidc"
	"github.com/siderolabs/omni/internal/pkg/auth/user"
	"github.com/siderolabs/omni/internal/pkg/compress"
	"github.com/siderolabs/omni/internal/pkg/config"
	"github.com/siderolabs/omni/internal/pkg/siderolink"
)

const maxGatewayRequestBodyBytes = 2 * constants.GRPCMaxMessageSize

// ServiceServer is a gRPC service server.
type ServiceServer interface {
	register(grpc.ServiceRegistrar)
	gateway(context.Context, *gateway.ServeMux, string, []grpc.DialOption) error
}

// MakeServiceServers creates a list of service servers.
func MakeServiceServers(
	omniRuntime *omni.Runtime,
	logHandler *siderolink.LogHandler,
	oidcProvider OIDCProvider,
	jwtSigningKeyProvider JWTSigningKeyProvider,
	dnsService *dns.Service,
	imageFactoryClients *imagefactory.Clients,
	oidcVerifier *oidcauth.IDTokenVerifier,
	logger *zap.Logger,
	auditor AuditLogger,
	cfg *config.Params,
	kubernetesRuntime KubernetesRuntime,
	talosClientFactory TalosClientFactory,
	runtimes map[string]runtime.Runtime,
	lifecycleManager *lifecycle.Manager,
) iter.Seq2[ServiceServer, error] {
	dest, err := generateDest(cfg.Services.Api.URL())
	if err != nil {
		return func(yield func(ServiceServer, error) bool) {
			yield(nil, fmt.Errorf("error generating destination: %w", err))
		}
	}

	var oidcSyncer *user.Syncer

	if oidcVerifier != nil {
		oidcSyncer = user.NewSyncer(omniRuntime.ValidatedState(), logger, cfg.Auth.GetRecoveryAdmin(), cfg.Auth.Oidc.GetAutoCreateUsers())
	}

	auth, err := newAuthServer(
		omniRuntime.ValidatedState(),
		cfg.Services,
		oidcVerifier,
		oidcSyncer,
		logger.With(logging.Component("auth_server")),
	)
	if err != nil {
		return func(yield func(ServiceServer, error) bool) {
			yield(nil, fmt.Errorf("error creating auth server: %w", err))
		}
	}

	servers := []ServiceServer{
		newResourceServer(
			omniRuntime.ValidatedState(),
			runtimes,
			omniRuntime.GetCOSIRuntime(),
			dnsService,
		),
		&oidcServer{
			provider: oidcProvider,
			auditor:  auditor,
			logger:   logger.With(logging.Component("oidc_server")),
		},
		newImageFactoryServer(omniRuntime.ValidatedState(), imageFactoryClients, logger.With(logging.Component("image_factory_server"))),
		newManagementServer(
			cfg,
			omniRuntime.ValidatedState(),
			jwtSigningKeyProvider,
			logHandler,
			logger.With(logging.Component("management_server")),
			dnsService,
			imageFactoryClients,
			auditor,
			dest,
			kubernetesRuntime,
			talosClientFactory,
			omniRuntime,
			lifecycleManager,
		),
		auth,
		&COSIResourceServer{
			State: omniRuntime.CachedState(),
		},
		&machineService{},
	}

	return func(yield func(ServiceServer, error) bool) {
		for _, server := range servers {
			if !yield(server, err) {
				break
			}
		}
	}
}

// RegisterGateway registers all routes and returns connection fwhich gRPC server should listen on.
func RegisterGateway(
	ctx context.Context,
	servers iter.Seq2[ServiceServer, error],
	registerTo *http.ServeMux,
	logger *zap.Logger,
) (*memconn.Transport, error) {
	marshaller := &gateway.JSONPb{
		UseProtoNames:  true,
		UseEnumNumbers: true,
	}
	runtimeMux := gateway.NewServeMux(
		gateway.WithMarshalerOption(gateway.MIMEWildcard, marshaller),
		gateway.WithForwardResponseOption(cookies.Handler),
		// The frontend sends its gRPC metadata (the runtime, the request signature, the context) as `Grpc-Metadata-*`
		// headers, which grpc-gateway forwards as metadata only with the legacy header matching.
		gateway.WithLegacyHeaderMatching(),
	)
	memtrans := memconn.NewTransport("gateway-conn")
	opts := []grpc.DialOption{
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		// we are proxying requests to ourselves, so we don't need to impose a limit
		grpc.WithDefaultCallOptions(grpc.MaxCallRecvMsgSize(math.MaxInt32)),
		grpc.WithContextDialer(func(dctx context.Context, _ string) (net.Conn, error) {
			return memtrans.DialContext(dctx)
		}),
		// Disable idle mode: this is a permanent in-process loopback connection,
		// so there is nothing to reclaim by going idle, and it avoids the
		// first-request latency of re-establishing the connection after a quiet
		// period.
		grpc.WithIdleTimeout(0),
	}

	for srv, err := range servers {
		if err != nil {
			return nil, fmt.Errorf("error creating service server: %w", err)
		}

		err = srv.gateway(ctx, runtimeMux, memtrans.Address(), opts)
		if err != nil {
			return nil, fmt.Errorf("error registering gateway: %w", err)
		}
	}

	registerTo.Handle(
		"/api/",
		http.MaxBytesHandler(
			compress.Handler(
				monitoring.NewHandler(
					logging.NewHandler(
						http.StripPrefix("/api", runtimeMux),
						logger.With(zap.String("handler", "grpc_gateway")),
					),
					prometheus.Labels{"handler": "grpc_gateway"},
				),
				gzip.DefaultCompression,
			),
			maxGatewayRequestBodyBytes,
		),
	)

	return memtrans, nil
}

// NewServer creates new grpc server.
func NewServer(servers iter.Seq2[ServiceServer, error], options ...grpc.ServerOption) (*grpc.Server, error) {
	server := grpc.NewServer(options...)

	for srv, err := range servers {
		if err != nil {
			return nil, fmt.Errorf("error creating service server: %w", err)
		}

		srv.register(server)
	}

	return server, nil
}

type machineService struct{}

func (*machineService) register(grpc.ServiceRegistrar) {}

func (*machineService) gateway(ctx context.Context, runtimeMux *gateway.ServeMux, addr string, opts []grpc.DialOption) error {
	if err := machine.RegisterMachineServiceHandlerFromEndpoint(ctx, runtimeMux, addr, opts); err != nil {
		return fmt.Errorf("error registering gateway: %w", err)
	}

	if err := machine.RegisterStorageServiceHandlerFromEndpoint(ctx, runtimeMux, addr, opts); err != nil {
		return fmt.Errorf("error registering storage service gateway: %w", err)
	}

	if err := machine.RegisterHypervisorServiceHandlerFromEndpoint(ctx, runtimeMux, addr, opts); err != nil {
		return fmt.Errorf("error registering hypervisor service gateway: %w", err)
	}

	return nil
}
