// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package grpc

import (
	"context"
	"time"

	"github.com/cosi-project/runtime/pkg/state"
	"go.uber.org/zap"
	"google.golang.org/grpc/metadata"

	"github.com/siderolabs/omni/client/pkg/imagefactory"
	authres "github.com/siderolabs/omni/client/pkg/omni/resources/auth"
	"github.com/siderolabs/omni/client/pkg/omni/resources/omni"
	"github.com/siderolabs/omni/internal/backend/grpc/router"
	"github.com/siderolabs/omni/internal/backend/runtime"
	"github.com/siderolabs/omni/internal/backend/talos/lifecycle"
	oidcauth "github.com/siderolabs/omni/internal/pkg/auth/oidc"
	"github.com/siderolabs/omni/internal/pkg/auth/user"
	"github.com/siderolabs/omni/internal/pkg/config"
	"github.com/siderolabs/omni/internal/pkg/siderolink"
)

type ManagementServer = managementServer

// AuditLogFollowBatchSize is exported for testing.
const AuditLogFollowBatchSize = auditLogFollowBatchSize

// EncryptedOutput is exported for testing.
var EncryptedOutput = encryptedOutput

// GenerateConfig is exported for testing.
var GenerateConfig = generateConfig

// GenerateTalosconfig is exported for testing.
var GenerateTalosconfig = generateTalosconfig

// CheckServiceAccountNotManaged is exported for testing.
var CheckServiceAccountNotManaged = checkServiceAccountNotManaged

// InstanceContextName is exported for testing.
var InstanceContextName = instanceContextName

type AuthServer = authServer

// ManagementServerOption configures a test management server.
type ManagementServerOption func(*ManagementServer)

func NewManagementServer(st state.State, imageFactoryClient *imagefactory.Client, logger *zap.Logger,
	enableBreakGlassConfigs bool, kubernetesRuntime KubernetesRuntime, talosconfigProvider TalosconfigProvider,
	opts ...ManagementServerOption,
) *ManagementServer {
	imageFactoryClients := imagefactory.NewClients(st, imageFactoryClient)

	server := &ManagementServer{
		omniState:           st,
		imageFactoryClients: imageFactoryClients,
		logger:              logger,
		cfg:                 &config.Params{Features: config.Features{EnableBreakGlassConfigs: new(enableBreakGlassConfigs)}},
		kubernetesRuntime:   kubernetesRuntime,
		talosconfigProvider: talosconfigProvider,
		auditLogFollowLease: auditLogFollowDefaultLease,
		lifecycleManager:    lifecycle.NewManager(logger, imageFactoryClients, nil, nil, nil, nil),
	}

	for _, opt := range opts {
		opt(server)
	}

	return server
}

// WithAuditLogFollowLease configures the stream lease of audit log follow streams on a test
// management server.
func WithAuditLogFollowLease(lease time.Duration) ManagementServerOption {
	return func(server *ManagementServer) {
		server.auditLogFollowLease = lease
	}
}

// WithTalosClientFactory configures the Talos client factory on a test management server.
func WithTalosClientFactory(talosClientFactory TalosClientFactory) ManagementServerOption {
	return func(server *ManagementServer) {
		server.talosClientFactory = talosClientFactory
	}
}

// WithLogHandler configures the store of the machine logs on a test management server.
func WithLogHandler(logHandler *siderolink.LogHandler) ManagementServerOption {
	return func(server *ManagementServer) {
		server.logHandler = logHandler
	}
}

// WithAuditLogger configures the audit logger on a test management server.
func WithAuditLogger(auditor AuditLogger) ManagementServerOption {
	return func(server *ManagementServer) {
		server.auditor = auditor
	}
}

// WithJWTSigningKeyProvider configures the provider of the key which signs the service account tokens on a test management server.
func WithJWTSigningKeyProvider(provider JWTSigningKeyProvider) ManagementServerOption {
	return func(server *ManagementServer) {
		server.jwtSigningKeyProvider = provider
	}
}

// WithLifecycleManager overrides the lifecycle manager on a test management server.
func WithLifecycleManager(m LifecycleManager) ManagementServerOption {
	return func(server *ManagementServer) {
		server.lifecycleManager = m
	}
}

type OIDCServer = oidcServer

// NewOIDCServer is exported for testing.
func NewOIDCServer(provider OIDCProvider, auditor OIDCAuthenticationAuditor, logger *zap.Logger) *OIDCServer {
	return &oidcServer{provider: provider, auditor: auditor, logger: logger}
}

type ImageFactoryServer = imageFactoryServer

// NewImageFactoryServer is exported for testing.
func NewImageFactoryServer(st state.State, clients *imagefactory.Clients, logger *zap.Logger) *ImageFactoryServer {
	return newImageFactoryServer(st, clients, logger)
}

func NewAuthServer(st state.State, services config.Services, logger *zap.Logger) (*AuthServer, error) {
	return newAuthServer(st, services, nil, nil, logger)
}

func NewOIDCAuthServer(st state.State, services config.Services, verifier *oidcauth.IDTokenVerifier, syncer *user.Syncer, logger *zap.Logger) (*AuthServer, error) {
	return newAuthServer(st, services, verifier, syncer, logger)
}

func NewResourceServer(st state.State, runtimes map[string]runtime.Runtime, depGrapher DependencyGrapher, nodeResolver router.NodeResolver) *ResourceServer {
	return newResourceServer(st, runtimes, depGrapher, nodeResolver)
}

// MachineOptions is exported for testing.
func (s *ResourceServer) MachineOptions(ctx context.Context, md metadata.MD) ([]runtime.QueryOption, error) {
	return s.machineOptions(ctx, md)
}

// BuildServiceAccountKubeconfig is exported for testing.
func BuildServiceAccountKubeconfig(cfg *config.Params, cluster, user, token string) ([]byte, error) {
	return (&managementServer{cfg: cfg}).buildServiceAccountKubeconfig(cluster, user, token)
}

const (
	RegistrationBurst    = registrationBurst
	RegistrationInterval = registrationInterval
)

// RegistrationLimiter is exposed for testing.
type RegistrationLimiter = SourceLimiter

// Len is the number of sources the limiter keeps.
func (l *RegistrationLimiter) Len() int {
	l.mu.Lock()
	defer l.mu.Unlock()

	return len(l.sources)
}

// SourceAddress is exposed for testing.
var SourceAddress = sourceAddress

// NewPendingKeys is exported for testing.
func NewPendingKeys() *pendingKeys {
	return &pendingKeys{keys: map[string]*authres.PublicKey{}}
}

// Add is exported for testing.
func (p *pendingKeys) Add(key *authres.PublicKey, now time.Time) {
	p.add(key, now)
}

// CanConfirm reports whether the key with the given ID can be confirmed at the given time.
func (p *pendingKeys) CanConfirm(id string, now time.Time) bool {
	_, ok := p.get(id, now)

	return ok
}

// EnsureClusterRunsKubernetes is exported for testing.
func (s *managementServer) EnsureClusterRunsKubernetes(ctx context.Context, clusterName string) error {
	return s.ensureClusterRunsKubernetes(ctx, clusterName)
}

// EnsureSchematic is exported for testing.
func (s *managementServer) EnsureSchematic(ctx context.Context, talosVersion string, machineStatus *omni.MachineStatus) (string, string, error) {
	return s.ensureSchematic(ctx, talosVersion, machineStatus)
}
