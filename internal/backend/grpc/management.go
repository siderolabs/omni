// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package grpc

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/blang/semver/v4"
	"github.com/cosi-project/runtime/pkg/resource"
	"github.com/cosi-project/runtime/pkg/safe"
	"github.com/cosi-project/runtime/pkg/state"
	"github.com/google/uuid"
	gateway "github.com/grpc-ecosystem/grpc-gateway/v2/runtime"
	"github.com/siderolabs/gen/optional"
	"github.com/siderolabs/go-kubernetes/kubernetes/upgrade"
	"github.com/siderolabs/talos/pkg/machinery/api/common"
	machineapi "github.com/siderolabs/talos/pkg/machinery/api/machine"
	"github.com/siderolabs/talos/pkg/machinery/client"
	clientconfig "github.com/siderolabs/talos/pkg/machinery/client/config"
	"github.com/zitadel/oidc/v3/pkg/op"
	"go.uber.org/zap"
	"go.yaml.in/yaml/v4"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"
	"k8s.io/client-go/rest"

	commonOmni "github.com/siderolabs/omni/client/api/common"
	"github.com/siderolabs/omni/client/api/omni/management"
	"github.com/siderolabs/omni/client/api/omni/specs"
	"github.com/siderolabs/omni/client/pkg/constants"
	"github.com/siderolabs/omni/client/pkg/imagefactory"
	"github.com/siderolabs/omni/client/pkg/jointoken"
	"github.com/siderolabs/omni/client/pkg/omni/resources/infra"
	omnires "github.com/siderolabs/omni/client/pkg/omni/resources/omni"
	siderolinkres "github.com/siderolabs/omni/client/pkg/omni/resources/siderolink"
	ctlcfg "github.com/siderolabs/omni/client/pkg/omnictl/config"
	"github.com/siderolabs/omni/client/pkg/siderolink"
	"github.com/siderolabs/omni/internal/backend/dns"
	"github.com/siderolabs/omni/internal/backend/grpc/router"
	imagefactoryinternal "github.com/siderolabs/omni/internal/backend/imagefactory"
	"github.com/siderolabs/omni/internal/backend/installimage"
	"github.com/siderolabs/omni/internal/backend/runtime/kubernetes"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/audit/auditlog"
	omniCtrl "github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/omni"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/validations"
	"github.com/siderolabs/omni/internal/backend/runtime/talos"
	"github.com/siderolabs/omni/internal/backend/talos/lifecycle"
	"github.com/siderolabs/omni/internal/pkg/auth"
	"github.com/siderolabs/omni/internal/pkg/auth/actor"
	"github.com/siderolabs/omni/internal/pkg/authz"
	"github.com/siderolabs/omni/internal/pkg/authz/grants"
	"github.com/siderolabs/omni/internal/pkg/config"
	siderolinkinternal "github.com/siderolabs/omni/internal/pkg/siderolink"
)

// KubernetesRuntime provides kubernetes cluster access capabilities.
type KubernetesRuntime interface {
	GetKubeconfig(ctx context.Context, cluster *commonOmni.Context) (*rest.Config, error)
	GetOIDCKubeconfig(context *commonOmni.Context, identity string, extraOptions ...string) ([]byte, error)
	BreakGlassKubeconfig(ctx context.Context, id string) ([]byte, error)
	GetClient(ctx context.Context, cluster string) (*kubernetes.Client, error)
}

// TalosClientFactory provides Talos clients for clusters and machines.
//
// The returned clients must be closed by the caller.
type TalosClientFactory interface {
	GetForCluster(ctx context.Context, clusterID string) (*talos.Client, error)
	GetForMachine(ctx context.Context, machineID string) (*talos.Client, error)
	GetMaintenance(ctx context.Context, machineID string) (*talos.Client, error)
}

// talosClientGroup obtains Talos clients and closes all of them at once.
//
// It is for the callers which hand the clients over to a library through a callback and cannot close them one by one.
type talosClientGroup struct {
	talosClientFactory TalosClientFactory
	clients            map[string]*talos.Client
	mu                 sync.Mutex
}

func newTalosClientGroup(talosClientFactory TalosClientFactory) *talosClientGroup {
	return &talosClientGroup{talosClientFactory: talosClientFactory, clients: map[string]*talos.Client{}}
}

// GetForMachine returns a Talos client for the machine, closed when the group is closed. Repeated calls for the same
// machine return the same client.
func (g *talosClientGroup) GetForMachine(ctx context.Context, machineID string) (*talos.Client, error) {
	g.mu.Lock()
	defer g.mu.Unlock()

	if c, ok := g.clients[machineID]; ok {
		return c, nil
	}

	c, err := g.talosClientFactory.GetForMachine(ctx, machineID)
	if err != nil {
		return nil, err
	}

	g.clients[machineID] = c

	return c, nil
}

// Close closes all the clients obtained through the group.
func (g *talosClientGroup) Close() {
	g.mu.Lock()
	defer g.mu.Unlock()

	for _, c := range g.clients {
		c.Close() //nolint:errcheck
	}

	g.clients = nil
}

// TalosconfigProvider provides raw and operator Talos configurations.
type TalosconfigProvider interface {
	RawTalosconfig(ctx context.Context, clusterName string) ([]byte, error)
	OperatorTalosconfig(ctx context.Context, clusterName string) ([]byte, error)
}

// JWTSigningKeyProvider is an interface for a JWT signing key provider.
type JWTSigningKeyProvider interface {
	SigningKey(ctx context.Context) (op.SigningKey, error)
}

// LifecycleManager performs maintenance-mode Talos install/upgrade operations on a single machine.
type LifecycleManager interface {
	SupportsLifecycleManagement(version string) error
	Run(ctx context.Context, op lifecycle.Operation, opts ...lifecycle.Option) error
}

func newManagementServer(cfg *config.Params, omniState state.State, jwtSigningKeyProvider JWTSigningKeyProvider, logHandler *siderolinkinternal.LogHandler, logger *zap.Logger,
	dnsService *dns.Service, imageFactoryClients *imagefactory.Clients, auditor AuditLogger, omniconfigDest string,
	kubernetesRuntime KubernetesRuntime, talosClientFactory TalosClientFactory, talosconfigProvider TalosconfigProvider,
	lifecycleManager LifecycleManager,
) *managementServer {
	return &managementServer{
		cfg:                   cfg,
		omniState:             omniState,
		jwtSigningKeyProvider: jwtSigningKeyProvider,
		logHandler:            logHandler,
		logger:                logger,
		dnsService:            dnsService,
		imageFactoryClients:   imageFactoryClients,
		auditor:               auditor,
		omniconfigDest:        omniconfigDest,
		kubernetesRuntime:     kubernetesRuntime,
		talosClientFactory:    talosClientFactory,
		talosconfigProvider:   talosconfigProvider,
		lifecycleManager:      lifecycleManager,

		auditLogFollowLease: auditLogFollowDefaultLease,
	}
}

const (
	// auditLogFollowDefaultLease bounds the lifetime of a single follow stream, forcing the
	// client to reconnect and re-authenticate to keep following.
	auditLogFollowDefaultLease = time.Hour

	// auditLogFollowBatchSize is the number of events a follow stream reads from the store
	// per batch.
	auditLogFollowBatchSize = 512
)

// managementServer implements omni management service.
type managementServer struct {
	cfg                   *config.Params
	kubernetesRuntime     KubernetesRuntime
	jwtSigningKeyProvider JWTSigningKeyProvider
	auditor               AuditLogger
	talosconfigProvider   TalosconfigProvider
	talosClientFactory    TalosClientFactory
	logHandler            *siderolinkinternal.LogHandler
	logger                *zap.Logger
	dnsService            *dns.Service
	imageFactoryClients   *imagefactory.Clients
	lifecycleManager      LifecycleManager
	management.UnimplementedManagementServiceServer
	omniState      state.State
	omniconfigDest string

	auditLogFollowLease time.Duration
}

func (s *managementServer) register(server grpc.ServiceRegistrar) {
	management.RegisterManagementServiceServer(server, s)
}

func (s *managementServer) gateway(ctx context.Context, mux *gateway.ServeMux, address string, opts []grpc.DialOption) error {
	return management.RegisterManagementServiceHandlerFromEndpoint(ctx, mux, address, opts)
}

func (s *managementServer) Kubeconfig(ctx context.Context, req *management.KubeconfigRequest) (resp *management.KubeconfigResponse, err error) {
	commonContext := router.ExtractContext(ctx)
	clusterName := commonContext.GetName()

	issuance := auditlog.KubeconfigIssuance{
		ClusterName: clusterName,
		Type:        auditlog.KubeconfigTypeOIDC,
	}

	switch {
	case req.GetBreakGlass():
		issuance.Type = auditlog.KubeconfigTypeBreakGlass
	case req.GetServiceAccount():
		issuance.Type = auditlog.KubeconfigTypeServiceAccount
		issuance.ServiceAccountUser = req.GetServiceAccountUser()
		issuance.ServiceAccountGroups = req.GetServiceAccountGroups()
	}

	// records the kubeconfig which is issued, and the request which is refused, on every return below
	defer func() {
		if err = s.auditKubeconfigIssuance(ctx, issuance, err); err != nil {
			resp = nil
		}
	}()

	if req.GetBreakGlass() {
		return s.breakGlassKubeconfig(ctx)
	}

	// every user can get a kubeconfig: it contains no credentials, and access is checked when it is used
	authResult, err := s.checkUser(ctx)
	if err != nil {
		return nil, err
	}

	// handled before the cluster name is validated, so that a caller without access always gets the same error
	if req.GetServiceAccount() {
		return s.serviceAccountKubeconfig(ctx, req, &issuance)
	}

	if clusterName == "" {
		return nil, status.Error(codes.InvalidArgument, "cluster name is not in context")
	}

	if err = s.ensureClusterRunsKubernetes(ctx, clusterName); err != nil {
		return nil, err
	}

	// not a service account, generate OIDC (user) or admin kubeconfig

	// the client validates the exact form and order of these options, so a new option needs a matching client release
	var extraOptions []string

	if req.GrantType != "" {
		switch req.GrantType {
		case "auto":
		case "authcode":
		case "authcode-keyboard":
		default:
			return nil, status.Errorf(codes.InvalidArgument, "invalid grant type %q", req.GrantType)
		}

		extraOptions = []string{
			"grant-type=" + req.GrantType,
			"oidc-redirect-url=" + constants.KeyCodeRedirectURL,
		}
	}

	// Resolve OIDC cache directory: request fields (from omnictl) take priority over server config.
	cacheDir := req.OidcCacheBaseDir
	if cacheDir == "" {
		cacheDir = s.cfg.Services.KubernetesProxy.GetOidcCacheBaseDir()
	}

	cacheIsolation := req.OidcCacheIsolation
	if !cacheIsolation {
		cacheIsolation = s.cfg.Services.KubernetesProxy.GetOidcCacheIsolation()
	}

	if cacheIsolation {
		if cacheDir == "" {
			cacheDir = filepath.Join("~", ".kube", "cache", "oidc-login")
		}

		cacheDir = filepath.Join(cacheDir, s.cfg.Account.GetName()+"-"+clusterName+"-"+authResult.Identity)
	}

	if cacheDir != "" {
		extraOptions = append(extraOptions, "token-cache-dir="+cacheDir)
	}

	kubeconfig, err := s.kubernetesRuntime.GetOIDCKubeconfig(commonContext, authResult.Identity, extraOptions...)
	if err != nil {
		return nil, err
	}

	return &management.KubeconfigResponse{
		Kubeconfig: kubeconfig,
	}, nil
}

func (s *managementServer) Talosconfig(ctx context.Context, request *management.TalosconfigRequest) (resp *management.TalosconfigResponse, err error) {
	clusterName := router.ExtractContext(ctx).GetName()

	issuance := auditlog.TalosconfigIssuance{
		ClusterName: clusterName,
		Type:        auditlog.TalosconfigTypeOmni,
	}

	switch {
	case request.Raw:
		issuance.Type = auditlog.TalosconfigTypeRaw
	case request.BreakGlass:
		issuance.Type = auditlog.TalosconfigTypeBreakGlass
	}

	// records the talosconfig which is issued, and the request which is refused, on every return below
	defer func() {
		if err = s.auditTalosconfigIssuance(ctx, issuance, err); err != nil {
			resp = nil
		}
	}()

	// a break-glass talosconfig connects to the machines directly, bypassing Omni
	if request.BreakGlass || request.Raw {
		if err = s.checkOperation(ctx, authz.BreakGlass, clusterName); err != nil {
			return nil, err
		}
	}

	// every user can get a talosconfig: it contains no credentials, and the Talos API proxy checks access when it is used
	authResult, err := s.checkUser(ctx)
	if err != nil {
		return nil, err
	}

	// this one is not low-risk, but it works only in debug mode
	switch {
	case request.Raw:
		return s.breakGlassTalosconfig(ctx, true)
	case request.BreakGlass:
		return s.breakGlassTalosconfig(ctx, false)
	}

	talosconfig, err := generateTalosconfig(instanceContextName(&s.cfg.Account), s.cfg.Services.Api.URL(), clusterName, authResult.Identity)
	if err != nil {
		return nil, err
	}

	return &management.TalosconfigResponse{
		Talosconfig: talosconfig,
	}, nil
}

// instanceContextName returns the name of the client config context of the Omni instance.
//
// The clients store their keys as <context>-<identity>.pgp, so naming the context after the account keeps
// the keys of different instances apart. omnictl falls back to the talosctl keys, so omniconfig and
// the instance talosconfig must use the same name.
func instanceContextName(account *config.Account) string {
	return account.GetName()
}

// generateTalosconfig returns a talosconfig for the cluster, or for the whole instance if clusterName is empty.
func generateTalosconfig(instanceContext, apiURL, clusterName, identity string) ([]byte, error) {
	contextName := instanceContext
	if clusterName != "" {
		contextName += "-" + clusterName
	}

	talosconfig := clientconfig.Config{
		Context: contextName,
		Contexts: map[string]*clientconfig.Context{
			contextName: {
				Endpoints: []string{apiURL},
				Auth: clientconfig.Auth{
					SideroV1: &clientconfig.SideroV1{
						Identity: identity,
					},
				},
				Cluster: clusterName,
			},
		},
	}

	return talosconfig.Bytes()
}

func (s *managementServer) Omniconfig(ctx context.Context, _ *emptypb.Empty) (*management.OmniconfigResponse, error) {
	// getting omniconfig is low risk, since it only contains parameters already known by the user
	authResult, err := auth.CheckGRPC(ctx, auth.WithValidSignature(true))
	if err != nil {
		return nil, err
	}

	cfg, err := generateConfig(authResult, s.omniconfigDest, instanceContextName(&s.cfg.Account))
	if err != nil {
		return nil, err
	}

	return &management.OmniconfigResponse{
		Omniconfig: cfg,
	}, nil
}

func (s *managementServer) MachineLogs(request *management.MachineLogsRequest, serv grpc.ServerStreamingServer[common.Data]) error {
	ctx := serv.Context()

	machineID := request.GetMachineId()
	if machineID == "" {
		return status.Error(codes.InvalidArgument, "machine id is required")
	}

	cluster, err := grants.ClusterOfMachine(ctx, s.omniState, machineID)
	if err != nil {
		return err
	}

	// check that the caller can read the machine
	if err = s.checkResourceGroup(ctx, authz.Machines, authz.Read, cluster); err != nil {
		return err
	}

	tailLines := optional.None[int32]()
	if request.TailLines >= 0 {
		tailLines = optional.Some(request.TailLines)
	}

	logReader, err := s.logHandler.GetReader(ctx, siderolinkinternal.MachineID(machineID), request.Follow, tailLines)
	if err != nil {
		return handleError(err)
	}

	defer logReader.Close() //nolint:errcheck

	for {
		line, err := logReader.ReadLine(ctx)
		if err != nil {
			return handleError(err)
		}

		if err := serv.Send(&common.Data{
			Bytes: line,
		}); err != nil {
			return err
		}
	}
}

func (s *managementServer) ValidateConfig(ctx context.Context, request *management.ValidateConfigRequest) (*emptypb.Empty, error) {
	// validating machine config is low risk, require any valid signature
	if _, err := auth.CheckGRPC(ctx, auth.WithValidSignature(true)); err != nil {
		return nil, err
	}

	if err := omnires.ValidateConfigPatch([]byte(request.Config)); err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}

	return &emptypb.Empty{}, nil
}

func (s *managementServer) markClusterAsTainted(ctx context.Context, name string) error {
	ctx = actor.MarkContextAsInternalActor(ctx)

	if _, err := safe.StateUpdateWithConflicts(
		ctx,
		s.omniState,
		omnires.NewClusterStatus(name).Metadata(),
		func(res *omnires.ClusterStatus) error {
			res.Metadata().Labels().Set(omnires.LabelClusterTaintedByBreakGlass, "")
			res.Metadata().Annotations().Set(omnires.TaintedByBreakGlassTimestamp, strconv.FormatInt(time.Now().Unix(), 10))

			return nil
		},
		state.WithUpdateOwner(omniCtrl.ClusterStatusControllerName),
	); err != nil {
		if state.IsNotFoundError(err) {
			return status.Errorf(codes.NotFound, "status of cluster %q not found", name)
		}

		return err
	}

	return nil
}

func (s *managementServer) getRaw(ctx context.Context, clusterName string) ([]byte, error) {
	if !constants.IsDebugBuild {
		return nil, status.Error(codes.PermissionDenied, "not allowed")
	}

	return s.talosconfigProvider.RawTalosconfig(ctx, clusterName)
}

func (s *managementServer) getBreakGlass(ctx context.Context, clusterName string) ([]byte, error) {
	return s.talosconfigProvider.OperatorTalosconfig(ctx, clusterName)
}

func (s *managementServer) breakGlassTalosconfig(ctx context.Context, raw bool) (*management.TalosconfigResponse, error) {
	if !constants.IsDebugBuild && !s.cfg.Features.GetEnableBreakGlassConfigs() {
		return nil, status.Error(codes.PermissionDenied, "not allowed")
	}

	clusterName := router.ExtractContext(ctx).GetName()
	if clusterName == "" {
		return nil, status.Error(codes.InvalidArgument, "cluster name is required")
	}

	var (
		data []byte
		err  error
	)

	if raw {
		data, err = s.getRaw(ctx, clusterName)
	} else {
		data, err = s.getBreakGlass(ctx, clusterName)
	}

	if err != nil {
		if state.IsNotFoundError(err) {
			return nil, status.Errorf(codes.NotFound, "failed to get the Talos config of cluster %q: %s", clusterName, err)
		}

		return nil, err
	}

	if err = s.markClusterAsTainted(ctx, clusterName); err != nil {
		return nil, err
	}

	return &management.TalosconfigResponse{
		Talosconfig: data,
	}, nil
}

func (s *managementServer) breakGlassKubeconfig(ctx context.Context) (*management.KubeconfigResponse, error) {
	// a break-glass kubeconfig connects to the Kubernetes API directly, bypassing Omni
	if err := s.checkOperation(ctx, authz.BreakGlass, router.ExtractContext(ctx).GetName()); err != nil {
		return nil, err
	}

	if !constants.IsDebugBuild && !s.cfg.Features.GetEnableBreakGlassConfigs() {
		return nil, status.Error(codes.PermissionDenied, "not allowed")
	}

	clusterName := router.ExtractContext(ctx).GetName()
	if clusterName == "" {
		return nil, status.Error(codes.InvalidArgument, "cluster name is required")
	}

	if err := s.ensureClusterRunsKubernetes(ctx, clusterName); err != nil {
		return nil, err
	}

	data, err := s.kubernetesRuntime.BreakGlassKubeconfig(ctx, clusterName)
	if err != nil {
		if state.IsNotFoundError(err) {
			return nil, status.Errorf(codes.NotFound, "failed to get the kubeconfig of cluster %q: %s", clusterName, err)
		}

		return nil, err
	}

	if err = s.markClusterAsTainted(ctx, clusterName); err != nil {
		return nil, err
	}

	return &management.KubeconfigResponse{
		Kubeconfig: data,
	}, nil
}

func (s *managementServer) KubernetesUpgradePreChecks(ctx context.Context, req *management.KubernetesUpgradePreChecksRequest) (*management.KubernetesUpgradePreChecksResponse, error) {
	requestContext := router.ExtractContext(ctx)
	if requestContext == nil || requestContext.Name == "" {
		return nil, status.Error(codes.InvalidArgument, "cluster name is required")
	}

	// the pre-checks are a step of the upgrade, so they ask for the same access as the upgrade
	if err := s.checkOperation(ctx, authz.KubernetesUpgrade, requestContext.Name); err != nil {
		return nil, err
	}

	// the rest runs as Omni itself, authCtx keeps the caller for the audit log
	authCtx, ctx := ctx, actor.MarkContextAsInternalActor(ctx)

	if err := s.ensureClusterRunsKubernetes(ctx, requestContext.Name); err != nil {
		return nil, err
	}

	upgradeStatus, err := safe.StateGet[*omnires.KubernetesUpgradeStatus](ctx, s.omniState, omnires.NewKubernetesUpgradeStatus(requestContext.Name).Metadata())
	if err != nil {
		if state.IsNotFoundError(err) {
			return nil, status.Errorf(codes.NotFound, "Kubernetes upgrade status of cluster %q not found", requestContext.Name)
		}

		return nil, err
	}

	currentVersion := upgradeStatus.TypedSpec().Value.LastUpgradeVersion
	if currentVersion == "" {
		return nil, status.Error(codes.FailedPrecondition, "current version is not known yet")
	}

	path, err := upgrade.NewPath(currentVersion, req.NewVersion)
	if err != nil {
		return nil, status.Errorf(codes.InvalidArgument, "invalid upgrade path: %v", err)
	}

	if !path.IsSupported() {
		return nil, status.Errorf(codes.InvalidArgument, "unsupported upgrade path: %s", path)
	}

	restConfig, err := s.kubernetesRuntime.GetKubeconfig(ctx, requestContext)
	if err != nil {
		return nil, fmt.Errorf("error getting kubeconfig: %w", err)
	}

	var controlplaneMachines []string

	cms, err := safe.StateListAll[*omnires.ClusterMachine](
		ctx,
		s.omniState,
		state.WithLabelQuery(
			resource.LabelEqual(omnires.LabelCluster, requestContext.Name),
			resource.LabelExists(omnires.LabelControlPlaneRole),
		),
	)
	if err != nil {
		return nil, err
	}

	for cm := range cms.All() {
		controlplaneMachines = append(controlplaneMachines, cm.Metadata().ID())
	}

	if err = s.auditTalosAccessForNodes(authCtx, management.ManagementService_KubernetesUpgradePreChecks_FullMethodName, requestContext.Name, controlplaneMachines); err != nil {
		return nil, err
	}

	s.logger.Debug("running k8s upgrade pre-checks", zap.Strings("controlplane_machines", controlplaneMachines), zap.String("cluster", requestContext.Name))

	var logBuffer strings.Builder

	// the clients are closed only after the pre-checks are done
	talosClients := newTalosClientGroup(s.talosClientFactory)
	defer talosClients.Close()

	preCheck, err := upgrade.NewChecksWithStateProvider(path, func(ctx context.Context, machineID string) (state.State, error) {
		c, clientErr := talosClients.GetForMachine(ctx, machineID)
		if clientErr != nil {
			return nil, clientErr
		}

		return c.State(), nil
	}, restConfig, controlplaneMachines, nil, func(format string, args ...any) {
		fmt.Fprintf(&logBuffer, format, args...)
		fmt.Fprintln(&logBuffer)
	})
	if err != nil {
		return nil, err
	}

	if err = preCheck.Run(ctx); err != nil {
		s.logger.Error("failed running pre-checks", zap.String("log", logBuffer.String()), zap.String("cluster", requestContext.Name), zap.Error(err))

		fmt.Fprintf(&logBuffer, "pre-checks failed: %v\n", err)

		return &management.KubernetesUpgradePreChecksResponse{
			Ok:     false,
			Reason: logBuffer.String(),
		}, nil
	}

	s.logger.Debug("k8s upgrade pre-checks successful", zap.String("log", logBuffer.String()), zap.String("cluster", requestContext.Name))

	return &management.KubernetesUpgradePreChecksResponse{
		Ok: true,
	}, nil
}

// ReadAuditLog reads the audit log from the backend.
func (s *managementServer) ReadAuditLog(req *management.ReadAuditLogRequest, srv grpc.ServerStreamingServer[management.ReadAuditLogResponse]) error {
	ctx := srv.Context()

	// a separate operation, because an Auditor can read the audit log but an Operator cannot
	err := s.checkOperation(ctx, authz.AuditLog, "")
	if err != nil {
		return err
	}

	if req.GetStartTsMs() < 0 {
		return status.Error(codes.InvalidArgument, "start_ts_ms cannot be negative")
	}

	if req.GetFromId() < 0 {
		return status.Error(codes.InvalidArgument, "from_id cannot be negative")
	}

	if req.GetFollow() {
		return s.followAuditLog(req, srv)
	}

	now := time.Now()

	filters := auditlog.ReadFilters{
		OrderByField: auditLogOrderByField(req.GetOrderByField()),
		OrderByDir:   auditLogOrderByDir(req.GetOrderByDir()),
		Search:       req.GetSearch(),
		EventType:    auditLogEventType(req.GetEventType()),
		ResourceType: req.GetResourceType(),
		ResourceID:   req.GetResourceId(),
		ClusterID:    req.GetClusterId(),
		Actor:        req.GetActor(),
	}

	if clientIP := req.GetClientIp(); clientIP != "" {
		addr, parseErr := auditlog.ParseClientAddress(clientIP)
		if parseErr != nil {
			return status.Errorf(codes.InvalidArgument, "invalid client IP: %v", parseErr)
		}

		filters.ClientIP = addr.String()
	}

	filters.Start, err = parseTime(req.GetStartTime(), now.AddDate(0, 0, -29))
	if err != nil {
		return status.Errorf(codes.InvalidArgument, "invalid start time: %v", err)
	}

	filters.End, err = parseTime(req.GetEndTime(), now)
	if err != nil {
		return status.Errorf(codes.InvalidArgument, "invalid end time: %v", err)
	}

	if req.GetFromId() != 0 {
		return status.Error(codes.InvalidArgument, "from_id requires follow")
	}

	if startTsMs := req.GetStartTsMs(); startTsMs > 0 {
		filters.Start = time.UnixMilli(startTsMs)
	}

	if err = s.auditor.AuditAuditLogAccess(ctx, filters); err != nil {
		return fmt.Errorf("failed to audit the audit log access: %w", err)
	}

	rdr, err := s.auditor.Reader(ctx, filters)
	if err != nil {
		return err
	}

	closeFn := sync.OnceValue(rdr.Close)
	defer closeFn() //nolint:errcheck

	for {
		data, err := rdr.Read()
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}

			return err
		}

		if err = srv.Send(&management.ReadAuditLogResponse{AuditLog: data}); err != nil {
			return err
		}
	}

	return closeFn()
}

// followAuditLog streams the audit log: the backlog from the requested start position first,
// then new events as they are written, until the stream lease expires. A client keeps
// following by reconnecting and resuming from the id of the last received event.
func (s *managementServer) followAuditLog(req *management.ReadAuditLogRequest, srv grpc.ServerStreamingServer[management.ReadAuditLogResponse]) error {
	ctx := srv.Context()

	if err := validateAuditLogFollowRequest(req); err != nil {
		return err
	}

	if err := s.auditor.AuditAuditLogFollow(ctx, req.GetFromId(), req.GetStartTsMs()); err != nil {
		return fmt.Errorf("failed to audit the audit log access: %w", err)
	}

	var pos int64

	if fromID := req.GetFromId(); fromID > 0 {
		// an id position resumes exactly where a previous stream left off
		pos = fromID - 1
	} else {
		var err error

		// a timestamp start needs resolving into an id position, a zero one means the tail
		if pos, err = s.auditor.FollowStart(ctx, req.GetStartTsMs()); err != nil {
			// the acknowledgment is deliberately not sent yet: a stream that cannot even
			// resolve its start position fails without ever looking like a working follow
			return err
		}
	}

	// Acknowledge the follow mode with an event-less response before any events. A server
	// unaware of the follow flag can never produce one, so receiving it as the first message
	// is how the client knows the stream will actually follow instead of ending at the
	// backlog. It carries the resolved start position, the exact resume baseline for a
	// client whose stream ends before delivering any event.
	if err := srv.Send(&management.ReadAuditLogResponse{Id: pos}); err != nil {
		return err
	}

	// The stream is bounded: it ends cleanly when the lease expires, and the client is
	// expected to reconnect and continue from the position it reached. Reconnecting re-runs
	// authentication and authorization, which are otherwise checked only at stream start,
	// so an identity that has been revoked, expired or downgraded stops being served within
	// the lease duration.
	lease := time.NewTimer(s.auditLogFollowLease)
	defer lease.Stop()

	// Written events wake the stream through the subscription instead of a poll. Subscribing
	// before the first scan means no event can slip through: one written after a scan leaves
	// a wakeup behind, and the wait after that scan returns immediately.
	wakeCh, unsubscribe := s.auditor.FollowSubscribe()
	defer unsubscribe()

	for {
		entries, err := s.auditor.FollowBatch(ctx, pos, auditLogFollowBatchSize)
		if err != nil {
			// The position points beyond every stored event, which cleanup cannot cause (it
			// spares the newest event) but a database restored from a backup can. There is
			// no safe automatic recovery from an id position, so the stream fails and the
			// operator decides how to recover.
			if errors.Is(err, auditlog.ErrFollowPositionLost) {
				return status.Error(codes.FailedPrecondition, "the follow position no longer exists")
			}

			return err
		}

		for _, entry := range entries {
			if err = srv.Send(&management.ReadAuditLogResponse{AuditLog: entry.Payload, Id: entry.ID}); err != nil {
				return err
			}

			// Honor the lease during long drains, not only while idle. The bound is soft: a
			// send blocked on a client that stopped reading is only interrupted by the
			// transport, so such a stream can overrun the lease and receives at most one
			// more event once the client resumes reading.
			select {
			case <-lease.C:
				return nil
			default:
			}
		}

		if len(entries) > 0 {
			pos = entries[len(entries)-1].ID
		}

		if int64(len(entries)) == auditLogFollowBatchSize {
			continue // keep draining the backlog
		}

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-lease.C:
			return nil
		case <-wakeCh:
		}
	}
}

// validateAuditLogFollowRequest rejects the request fields that make no sense combined with
// follow: a followed log is always whole, in insertion order and without an end.
func validateAuditLogFollowRequest(req *management.ReadAuditLogRequest) error {
	incompatible := []struct {
		name string
		set  bool
	}{
		{"start_time", req.GetStartTime() != ""},
		{"end_time", req.GetEndTime() != ""},
		{"order_by_field", req.GetOrderByField() != management.AuditLogOrderByField_AUDIT_LOG_ORDER_BY_FIELD_UNSPECIFIED},
		{"order_by_dir", req.GetOrderByDir() != management.AuditLogOrderByDir_AUDIT_LOG_ORDER_BY_DIR_UNSPECIFIED},
		{"search", req.GetSearch() != ""},
		{"event_type", req.GetEventType() != management.AuditLogEventType_AUDIT_LOG_EVENT_TYPE_UNSPECIFIED},
		{"resource_type", req.GetResourceType() != ""},
		{"resource_id", req.GetResourceId() != ""},
		{"cluster_id", req.GetClusterId() != ""},
		{"actor", req.GetActor() != ""},
		{"client_ip", req.GetClientIp() != ""},
	}

	for _, field := range incompatible {
		if field.set {
			return status.Errorf(codes.InvalidArgument, "%s cannot be combined with follow", field.name)
		}
	}

	return nil
}

func (s *managementServer) ensureSchematic(ctx context.Context, talosVersion string, machineStatus *omnires.MachineStatus) (string, string, error) {
	factoryClient, err := s.imageFactoryClients.ForTalosVersion(ctx, talosVersion)
	if err != nil {
		return "", "", fmt.Errorf("failed to get image factory client for Talos version %q: %w", talosVersion, err)
	}

	schematicSpec := machineStatus.TypedSpec().Value.GetSchematic()

	id := schematicSpec.GetFullId()

	if schematicSpec.GetFullId() != "" && schematicSpec.GetRaw() != "" && !schematicSpec.GetInAgentMode() {
		patched, patchErr := imagefactoryinternal.PatchSchematic(schematicSpec.GetRaw(), schematicSpec.GetExtensions(), schematicSpec.GetKernelArgs())
		if patchErr != nil {
			return "", "", fmt.Errorf("failed to patch schematic: %w", patchErr)
		}

		joinConfig, joinErr := safe.StateGetByID[*siderolinkres.MachineJoinConfig](ctx, s.omniState, machineStatus.Metadata().ID())
		if joinErr != nil {
			return "", "", fmt.Errorf("failed to get machine join config: %w", joinErr)
		}

		// an install without a version installs the machine's own version
		targetVersion := cmp.Or(talosVersion, machineStatus.TypedSpec().Value.TalosVersion)

		if patched, err = imagefactoryinternal.WithJoinConfig(patched, joinConfig.TypedSpec().Value.GetConfig().GetKernelArgs(),
			[]byte(joinConfig.TypedSpec().Value.GetConfig().GetConfig()), targetVersion); err != nil {
			return "", "", fmt.Errorf("failed to add the join config to the schematic: %w", err)
		}

		ensureCtx, cancel := context.WithTimeout(ctx, time.Minute)
		defer cancel()

		if id, _, err = factoryClient.EnsureSchematic(ensureCtx, patched); err != nil {
			return "", "", fmt.Errorf("failed to ensure schematic on factory %q: %w", factoryClient.URL(), err)
		}
	}

	return id, factoryClient.URL(), nil
}

// MaintenanceUpgrade performs a maintenance upgrade on a specified machine.
func (s *managementServer) MaintenanceUpgrade(ctx context.Context, req *management.MaintenanceUpgradeRequest) (*management.MaintenanceUpgradeResponse, error) {
	s.logger.Info("maintenance upgrade request received", zap.String("machine_id", req.MachineId), zap.String("version", req.Version))

	if req.MachineId == "" {
		return nil, status.Error(codes.InvalidArgument, "machine id is required")
	}

	if req.Version == "" {
		return nil, status.Error(codes.InvalidArgument, "talos version is required")
	}

	// check that the caller can manage machines, access to a cluster is not enough
	err := s.checkOperation(ctx, authz.MachineMaintenance, "")
	if err != nil {
		return nil, err
	}

	// the rest runs as Omni itself, authCtx keeps the caller for the audit log
	authCtx, ctx := ctx, actor.MarkContextAsInternalActor(ctx)

	machineStatus, err := safe.StateGetByID[*omnires.MachineStatus](ctx, s.omniState, req.MachineId)
	if err != nil {
		if state.IsNotFoundError(err) {
			return nil, status.Error(codes.NotFound, "machine not found")
		}

		return nil, fmt.Errorf("failed to get machine status: %w", err)
	}

	if !machineStatus.TypedSpec().Value.Maintenance {
		return nil, status.Error(codes.FailedPrecondition, "machine is not in maintenance mode")
	}

	if _, allocated := machineStatus.Metadata().Labels().Get(omnires.LabelCluster); allocated {
		return nil, status.Error(codes.FailedPrecondition, "machine is allocated to a cluster; its Talos lifecycle is managed by Omni")
	}

	if err = s.checkTalosUpgradeTarget(ctx, req.Version, machineStatus.TypedSpec().Value.TalosVersion, false); err != nil {
		return nil, err
	}

	if machineStatus.TypedSpec().Value.GetSchematic().GetInAgentMode() {
		return nil, status.Error(codes.FailedPrecondition, "maintenance upgrade is not allowed on machines in agent mode")
	}

	if !machineStatus.TypedSpec().Value.SchematicReady() {
		return nil, status.Error(codes.FailedPrecondition, "machine schematic is not ready yet")
	}

	platform := machineStatus.TypedSpec().Value.GetPlatformMetadata().GetPlatform()
	if platform == "" {
		return nil, status.Error(codes.FailedPrecondition, "machine platform is not known yet")
	}

	securityState := machineStatus.TypedSpec().Value.SecurityState
	if securityState == nil {
		return nil, status.Error(codes.FailedPrecondition, "machine security state is not known yet")
	}

	schematicID, factoryURL, err := s.ensureSchematic(ctx, req.Version, machineStatus)
	if err != nil {
		return nil, err
	}

	factoryURLParsed, err := url.Parse(factoryURL)
	if err != nil {
		return nil, fmt.Errorf("failed to parse factory URL %q: %w", factoryURL, err)
	}

	installImage := &specs.MachineConfigGenOptionsSpec_InstallImage{
		TalosVersion:         req.Version,
		SchematicId:          schematicID,
		SchematicInitialized: true,
		Platform:             platform,
		SecurityState:        securityState,
		ImageFactoryHost:     factoryURLParsed.Host,
	}

	installImageStr, err := installimage.Build(req.MachineId, installImage)
	if err != nil {
		return nil, fmt.Errorf("failed to build install image: %w", err)
	}

	s.logger.Info("built maintenance upgrade image", zap.String("image", installImageStr))

	talosClient, err := s.talosClientFactory.GetMaintenance(ctx, req.MachineId)
	if err != nil {
		return nil, fmt.Errorf("failed to get talos client: %w", err)
	}

	defer talosClient.Close() //nolint:errcheck

	if err = s.auditTalosAccess(authCtx, machineapi.MachineService_Upgrade_FullMethodName, "", req.MachineId); err != nil {
		return nil, err
	}

	//nolint:staticcheck
	if _, err = talosClient.UpgradeWithOptions(authCtx, client.WithUpgradeImage(installImageStr)); err != nil {
		return nil, fmt.Errorf("failed to upgrade machine: %w", err)
	}

	return &management.MaintenanceUpgradeResponse{}, nil
}

// MaintenanceLifecycle installs or upgrades Talos on disk for a machine running in maintenance mode, streaming installer progress.
//
//nolint:gocyclo,cyclop,gocognit
func (s *managementServer) MaintenanceLifecycle(
	req *management.MaintenanceLifecycleRequest,
	srv grpc.ServerStreamingServer[management.MaintenanceLifecycleResponse],
) error {
	ctx := srv.Context()

	// check that the caller can manage machines, access to a cluster is not enough
	err := s.checkOperation(ctx, authz.MachineMaintenance, "")
	if err != nil {
		return err
	}

	// the rest runs as Omni itself, authCtx keeps the caller for the audit log
	authCtx, ctx := ctx, actor.MarkContextAsInternalActor(ctx)

	s.logger.Info(
		"maintenance lifecycle request received",
		zap.String("machine_id", req.MachineId),
		zap.Stringer("operation", req.Operation),
		zap.String("version", req.Version),
		zap.String("disk", req.Disk),
	)

	if req.MachineId == "" {
		return status.Error(codes.InvalidArgument, "machine id is required")
	}

	var opKind lifecycle.Kind

	switch req.Operation {
	case management.MaintenanceLifecycleRequest_OPERATION_INSTALL:
		if req.Disk == "" {
			return status.Error(codes.InvalidArgument, "disk is required for INSTALL")
		}

		opKind = lifecycle.KindInstall
	case management.MaintenanceLifecycleRequest_OPERATION_UPGRADE:
		if req.Disk != "" {
			return status.Error(codes.InvalidArgument, "disk must not be set for UPGRADE")
		}

		if req.Version == "" {
			return status.Error(codes.InvalidArgument, "version is required for UPGRADE")
		}

		opKind = lifecycle.KindUpgrade
	case management.MaintenanceLifecycleRequest_OPERATION_UNSPECIFIED:
		fallthrough
	default:
		return status.Error(codes.InvalidArgument, "operation must be OPERATION_INSTALL or OPERATION_UPGRADE")
	}

	machineStatus, err := safe.StateGetByID[*omnires.MachineStatus](ctx, s.omniState, req.MachineId)
	if err != nil {
		if state.IsNotFoundError(err) {
			return status.Error(codes.NotFound, "machine not found")
		}

		return lifecycle.WrapErr(err, "failed to get machine status")
	}

	if !machineStatus.TypedSpec().Value.Maintenance {
		return status.Error(codes.FailedPrecondition, "machine is not in maintenance mode")
	}

	if _, allocated := machineStatus.Metadata().Labels().Get(omnires.LabelCluster); allocated {
		return status.Error(codes.FailedPrecondition, "machine is allocated to a cluster; its Talos lifecycle is managed by Omni")
	}

	if err = s.lifecycleManager.SupportsLifecycleManagement(machineStatus.TypedSpec().Value.TalosVersion); err != nil {
		return err
	}

	if req.Version != "" {
		allowSameVersion := req.Operation == management.MaintenanceLifecycleRequest_OPERATION_INSTALL
		if err = s.checkTalosUpgradeTarget(ctx, req.Version, machineStatus.TypedSpec().Value.TalosVersion, allowSameVersion); err != nil {
			return err
		}
	}

	if machineStatus.TypedSpec().Value.GetSchematic().GetInAgentMode() {
		return status.Error(codes.FailedPrecondition, "maintenance lifecycle is not allowed on machines in agent mode")
	}

	if !machineStatus.TypedSpec().Value.SchematicReady() {
		return status.Error(codes.FailedPrecondition, "machine schematic is not ready yet")
	}

	_, installed := machineStatus.Metadata().Labels().Get(omnires.MachineStatusLabelInstalled)

	switch req.Operation { //nolint:exhaustive
	case management.MaintenanceLifecycleRequest_OPERATION_INSTALL:
		if installed {
			return status.Error(codes.FailedPrecondition, "Talos is already installed on this machine; use OPERATION_UPGRADE")
		}
	case management.MaintenanceLifecycleRequest_OPERATION_UPGRADE:
		if !installed {
			return status.Error(codes.FailedPrecondition, "Talos is not installed on this machine; use OPERATION_INSTALL")
		}
	}

	// Best-effort progress send: once the client is gone we keep the operation running and just stop
	// trying to relay events. The first send failure is logged so operators can correlate disconnects;
	// subsequent failures are silently swallowed.
	var disconnectLogged bool

	send := func(msg string) {
		if srv.Context().Err() != nil {
			return
		}

		if sendErr := srv.Send(&management.MaintenanceLifecycleResponse{Message: msg}); sendErr != nil && !disconnectLogged {
			disconnectLogged = true

			s.logger.Info(
				"maintenance lifecycle client disconnected; operation continues server-side",
				zap.String("machine_id", req.MachineId),
				zap.Error(sendErr),
			)
		}
	}

	var (
		schematicID string
		factoryURL  string
	)

	// Register the machine's schematic on the factory that serves the target Talos version, so the
	// lifecycle manager (which resolves that same factory from the version) can pull the installer.
	if schematicID, factoryURL, err = s.ensureSchematic(ctx, req.Version, machineStatus); err != nil {
		return err
	}

	// Detach the operation from the client stream so it keeps running even if the client disconnects. There
	// is no overall deadline: each stage of Run bounds itself.
	runCtx := context.WithoutCancel(authCtx)

	factoryURLParsed, err := url.Parse(factoryURL)
	if err != nil {
		return fmt.Errorf("failed to parse factory URL %q: %w", factoryURL, err)
	}

	installImage := omnires.NewInstallImage(machineStatus, req.Version, schematicID, factoryURLParsed.Host, true)

	snapshot, err := safe.StateGetByID[*omnires.MachineStatusSnapshot](ctx, s.omniState, req.MachineId)
	if err != nil && !state.IsNotFoundError(err) {
		return lifecycle.WrapErr(err, "failed to get machine status snapshot")
	}

	operation := lifecycle.Operation{
		MachineID:     req.MachineId,
		MachineStatus: machineStatus,
		Kind:          opKind,
		Version:       req.Version,
		Disk:          req.Disk,
		InstallImage:  installImage,
	}

	if snapshot != nil {
		operation.BootID = snapshot.TypedSpec().Value.BootId
	}

	err = s.lifecycleManager.Run(
		runCtx, operation,
		lifecycle.WithProgress(send),
		lifecycle.WithAudit(func(auditCtx context.Context, fullMethodName, machineID string) error {
			return s.auditTalosAccess(auditCtx, fullMethodName, "", machineID)
		}),
	)
	if err != nil {
		if errors.Is(err, lifecycle.ErrAlreadyInFlight) {
			return status.Errorf(codes.FailedPrecondition, "a maintenance lifecycle operation is already in progress for machine %q", req.MachineId)
		}

		return err
	}

	return nil
}

func (s *managementServer) checkTalosUpgradeTarget(
	ctx context.Context,
	targetVersion, currentVersion string,
	allowSameVersion bool,
) error {
	targetID := strings.TrimPrefix(targetVersion, "v")

	targetTalosVersion, err := safe.StateGetByID[*omnires.TalosVersion](ctx, s.omniState, targetID)
	if err != nil {
		if state.IsNotFoundError(err) {
			return status.Errorf(codes.FailedPrecondition,
				"requested Talos version %q is not tracked by this Omni release", targetVersion)
		}

		return lifecycle.WrapErr(err, fmt.Sprintf("failed to look up Talos version %q", targetID))
	}

	if targetTalosVersion.TypedSpec().Value.Unsupported {
		return status.Errorf(codes.FailedPrecondition,
			"requested Talos version %q is not supported by this Omni release", targetVersion)
	}

	sourceID := strings.TrimPrefix(currentVersion, "v")

	if allowSameVersion && targetID == sourceID {
		return nil
	}

	sourceTalosVersion, err := safe.StateGetByID[*omnires.TalosVersion](ctx, s.omniState, sourceID)
	if err != nil {
		if state.IsNotFoundError(err) {
			return status.Errorf(codes.FailedPrecondition,
				"no upgrade targets available: machine is running an untracked Talos version %q", currentVersion)
		}

		return lifecycle.WrapErr(err, fmt.Sprintf("failed to look up TalosVersion %q", sourceID))
	}

	// deprecated targets are only reachable as upgrades from a deprecated source, so a machine stuck on an old Talos
	// can climb out through them, but is never moved back into them
	if targetTalosVersion.TypedSpec().Value.Deprecated {
		if !sourceTalosVersion.TypedSpec().Value.Deprecated {
			return status.Errorf(codes.FailedPrecondition,
				"requested Talos version %q is no longer supported", targetVersion)
		}

		if err = ensureTalosUpgrade(currentVersion, targetVersion); err != nil {
			return err
		}
	}

	if slices.Contains(sourceTalosVersion.TypedSpec().Value.UpgradableTalosVersions, targetID) {
		return nil
	}

	return status.Errorf(codes.FailedPrecondition,
		"requested Talos version %q is not a supported target from the version running in memory (%q)",
		targetVersion, currentVersion)
}

// ensureTalosUpgrade rejects a target which is not newer than the current version.
func ensureTalosUpgrade(currentVersion, targetVersion string) error {
	current, err := semver.ParseTolerant(currentVersion)
	if err != nil {
		return status.Errorf(codes.FailedPrecondition, "failed to parse the current Talos version %q: %s", currentVersion, err)
	}

	target, err := semver.ParseTolerant(targetVersion)
	if err != nil {
		return status.Errorf(codes.InvalidArgument, "failed to parse the requested Talos version %q: %s", targetVersion, err)
	}

	if target.LTE(current) {
		return status.Errorf(codes.FailedPrecondition,
			"requested Talos version %q is no longer supported, only upgrades from %q are allowed", targetVersion, currentVersion)
	}

	return nil
}

func (s *managementServer) GetMachineJoinConfig(ctx context.Context, request *management.GetMachineJoinConfigRequest) (*management.GetMachineJoinConfigResponse, error) {
	// the join config contains a join token, which everyone who can read the machines can already read
	if err := s.checkResourceGroup(ctx, authz.MachineManagement, authz.Read, ""); err != nil {
		return nil, err
	}

	ctx = actor.MarkContextAsInternalActor(ctx)

	apiConfig, err := safe.StateGetByID[*siderolinkres.APIConfig](ctx, s.omniState, siderolinkres.ConfigID)
	if err != nil {
		return nil, fmt.Errorf("failed to get APIConfig for the extra kernel arguments: %w", err)
	}

	if request.JoinToken == "" {
		var defaultToken *siderolinkres.DefaultJoinToken

		defaultToken, err = safe.StateGetByID[*siderolinkres.DefaultJoinToken](ctx, s.omniState, siderolinkres.DefaultJoinTokenID)
		if err != nil {
			return nil, fmt.Errorf("failed to get the default join token: %w", err)
		}

		request.JoinToken = defaultToken.TypedSpec().Value.TokenId
	}

	// If the tunnel is enabled instance-wide or in the request, the final state is enabled
	opts, err := siderolink.NewJoinOptions(
		siderolink.WithMachineAPIURL(apiConfig.TypedSpec().Value.MachineApiAdvertisedUrl),
		siderolink.WithTrustedRoots(apiConfig.TypedSpec().Value.TrustedRoots),
		siderolink.WithJoinToken(request.JoinToken),
		siderolink.WithGRPCTunnel(request.UseGrpcTunnel),
		siderolink.WithEventSinkPort(int(apiConfig.TypedSpec().Value.EventsPort)),
		siderolink.WithLogServerPort(int(apiConfig.TypedSpec().Value.LogsPort)),
		siderolink.WithMachineLabels(request.MachineLabels),
	)
	if err != nil {
		// NewJoinOptions also parses and encodes the join token, so only the label problems may be
		// reported as a bad request: everything else keeps its own cause
		if errors.Is(err, jointoken.ErrInvalidLabels) {
			return nil, status.Error(codes.InvalidArgument, err.Error())
		}

		return nil, err
	}

	config, err := opts.RenderJoinConfig()
	if err != nil {
		return nil, err
	}

	return &management.GetMachineJoinConfigResponse{
		Config:     string(config),
		KernelArgs: opts.GetKernelArgs(),
	}, nil
}

func (s *managementServer) CreateJoinToken(ctx context.Context, request *management.CreateJoinTokenRequest) (*management.CreateJoinTokenResponse, error) {
	// check that the caller can manage machines
	err := s.checkResourceGroup(ctx, authz.MachineManagement, authz.Create, "")
	if err != nil {
		return nil, err
	}

	token, err := jointoken.Generate()
	if err != nil {
		return nil, err
	}

	joinToken := siderolinkres.NewJoinToken(token)

	if request.Name == "" {
		return nil, status.Error(codes.InvalidArgument, "token name cannot be empty")
	}

	if len(request.Name) > validations.MaxJoinTokenNameLength {
		return nil, status.Errorf(codes.InvalidArgument, "token name cannot be longer than %d symbols", validations.MaxJoinTokenNameLength)
	}

	joinToken.TypedSpec().Value.Name = request.Name
	joinToken.TypedSpec().Value.ExpirationTime = request.ExpirationTime

	if err = s.omniState.Create(actor.MarkContextAsInternalActor(ctx), joinToken); err != nil {
		return nil, err
	}

	return &management.CreateJoinTokenResponse{
		Id: token,
	}, nil
}

func (s *managementServer) ResetNodeUniqueToken(ctx context.Context, request *management.ResetNodeUniqueTokenRequest) (*management.ResetNodeUniqueTokenResponse, error) {
	// a machine proves its identity with this token, so resetting it requires managing access control
	err := s.checkResourceGroup(ctx, authz.AccessControl, authz.Update, "")
	if err != nil {
		return nil, err
	}

	_, err = safe.StateGetByID[*omnires.MachineStatus](actor.MarkContextAsInternalActor(ctx), s.omniState, request.Id)
	if err != nil {
		if state.IsNotFoundError(err) {
			return nil, status.Error(codes.NotFound, "machine not found")
		}

		return nil, fmt.Errorf("failed to get machine status: %w", err)
	}

	if err = s.omniState.TeardownAndDestroy(actor.MarkContextAsInternalActor(ctx), siderolinkres.NewNodeUniqueToken(request.Id).Metadata()); err != nil {
		return nil, fmt.Errorf("failed to teardown and destroy node unique token: %w", err)
	}

	return &management.ResetNodeUniqueTokenResponse{}, nil
}

func (s *managementServer) MachinePowerOff(ctx context.Context, request *management.MachinePowerOffRequest) (*management.MachinePowerOffResponse, error) {
	if request.MachineId == "" {
		return nil, status.Error(codes.InvalidArgument, "machine id is required")
	}

	clusterName, err := s.checkMachinePower(ctx, request.MachineId)
	if err != nil {
		return nil, err
	}

	internalCtx := actor.MarkContextAsInternalActor(ctx)

	isManagedByStaticInfraProvider, err := s.isManagedByStaticInfraProvider(internalCtx, request.MachineId)
	if err != nil {
		return nil, err
	}

	// For machines managed by a static infra provider, update InfraMachineConfig with a new power off request ID.
	if isManagedByStaticInfraProvider {
		if err = s.setMachinePowerOffRequestID(internalCtx, request.MachineId); err != nil {
			return nil, err
		}
	}

	// Call Talos Shutdown API.
	talosClient, err := s.talosClientFactory.GetForMachine(internalCtx, request.MachineId)
	if err != nil {
		return nil, fmt.Errorf("failed to get talos client: %w", err)
	}

	defer talosClient.Close() //nolint:errcheck

	if err = s.auditTalosAccess(ctx, machineapi.MachineService_Shutdown_FullMethodName, clusterName, request.MachineId); err != nil {
		return nil, err
	}

	if err = talosClient.Shutdown(ctx); err != nil {
		return nil, fmt.Errorf("failed to shutdown machine: %w", err)
	}

	return &management.MachinePowerOffResponse{}, nil
}

func (s *managementServer) MachinePowerOn(ctx context.Context, request *management.MachinePowerOnRequest) (*management.MachinePowerOnResponse, error) {
	if request.MachineId == "" {
		return nil, status.Error(codes.InvalidArgument, "machine id is required")
	}

	_, err := s.checkMachinePower(ctx, request.MachineId)
	if err != nil {
		return nil, err
	}

	internalCtx := actor.MarkContextAsInternalActor(ctx)

	isManagedByStaticInfraProvider, err := s.isManagedByStaticInfraProvider(internalCtx, request.MachineId)
	if err != nil {
		return nil, err
	}

	if !isManagedByStaticInfraProvider {
		return nil, status.Error(codes.FailedPrecondition, "machine is not managed by a static infra provider, power on the machine manually")
	}

	if err = s.clearMachinePowerOffRequestID(internalCtx, request.MachineId); err != nil {
		return nil, err
	}

	return &management.MachinePowerOnResponse{}, nil
}

// ensureClusterRunsKubernetes returns a FailedPrecondition error if the cluster has Kubernetes disabled.
//
// The cluster is read with the given context: the one of the caller, or the one of Omni itself when the caller is already authorized.
// A missing or inaccessible cluster is not an error here: the callers authorize the request and report a missing cluster
// on their own, so this check must not change their authorization.
func (s *managementServer) ensureClusterRunsKubernetes(ctx context.Context, clusterName string) error {
	cluster, err := safe.StateGetByID[*omnires.Cluster](ctx, s.omniState, clusterName)
	if err != nil {
		if state.IsNotFoundError(err) || status.Code(err) == codes.PermissionDenied {
			return nil
		}

		return err
	}

	if !omnires.IsKubernetesEnabled(cluster) {
		return status.Errorf(codes.FailedPrecondition, "the cluster %q has Kubernetes disabled", clusterName)
	}

	return nil
}

// checkResourceGroup checks that the caller has the verb on the resource group, on the cluster when one is given.
func (s *managementServer) checkResourceGroup(ctx context.Context, group authz.ResourceGroup, verb authz.Verbs, cluster string) error {
	return grants.CheckResourceGroup(ctx, s.omniState, group, verb, authz.Target{Cluster: cluster})
}

// checkAccessControl checks that the caller has the verb on the access control resources, and returns the identity of the caller.
func (s *managementServer) checkAccessControl(ctx context.Context, verb authz.Verbs) (auth.CheckResult, error) {
	if err := s.checkResourceGroup(ctx, authz.AccessControl, verb, ""); err != nil {
		return auth.CheckResult{}, err
	}

	return s.authCheckGRPC(ctx, auth.WithValidSignature(true))
}

// checkUser checks that the caller is signed in and is not an infra provider, and returns the identity of the caller.
func (s *managementServer) checkUser(ctx context.Context) (auth.CheckResult, error) {
	if grants.Subject(ctx).Provider {
		return auth.CheckResult{}, status.Error(codes.PermissionDenied, "infra providers have no access")
	}

	return auth.CheckGRPC(ctx, auth.WithValidSignature(true))
}

// checkOperation checks that the caller can do the operation, on the cluster when one is given.
func (s *managementServer) checkOperation(ctx context.Context, operation authz.Operation, cluster string) error {
	return grants.CheckOperation(ctx, s.omniState, operation, authz.Target{Cluster: cluster})
}

// checkMachinePower checks that the caller can power the machine on and off, and returns the cluster the machine is in.
//
// Powering a machine off is a shutdown through the Talos API, which the caller can also ask for directly.
// So this is the check of the Talos API for a request which changes a machine.
func (s *managementServer) checkMachinePower(ctx context.Context, machineID string) (string, error) {
	cluster, err := grants.ClusterOfMachine(ctx, s.omniState, machineID)
	if err != nil {
		return "", err
	}

	if err = talos.CheckModify(ctx, s.omniState, cluster); err != nil {
		return "", err
	}

	return cluster, nil
}

func (s *managementServer) auditTalosAccess(ctx context.Context, fullMethodName, clusterID, nodeID string) error {
	if s.auditor == nil {
		return nil
	}

	fullMethodName = strings.TrimLeft(fullMethodName, "/")

	if err := s.auditor.AuditTalosAccess(ctx, auditlog.TalosAccess{
		FullMethodName: fullMethodName,
		ClusterName:    clusterID,
		MachineIP:      nodeID,
	}); err != nil {
		return fmt.Errorf("failed to audit talos access: %w", err)
	}

	return nil
}

// auditKubeconfigIssuance records the outcome of a kubeconfig request, and returns the error to give to the caller.
//
// A kubeconfig which was issued is recorded when requestErr is nil, and the request fails when the entry cannot be written.
// A request refused for the lack of permissions is recorded as denied, and the caller gets the refusal even when the entry
// cannot be written. A request which failed for another reason is not recorded.
func (s *managementServer) auditKubeconfigIssuance(ctx context.Context, issuance auditlog.KubeconfigIssuance, requestErr error) error {
	issuance.Denied = status.Code(requestErr) == codes.PermissionDenied

	if s.auditor == nil || (requestErr != nil && !issuance.Denied) {
		return requestErr
	}

	if err := s.auditor.AuditKubeconfigIssuance(ctx, issuance); err != nil {
		if issuance.Denied {
			s.logger.Warn("failed to audit denied kubeconfig request", zap.String("cluster", issuance.ClusterName), zap.Error(err))

			return requestErr
		}

		return fmt.Errorf("failed to audit kubeconfig issuance: %w", err)
	}

	return requestErr
}

// auditTalosconfigIssuance records the outcome of a talosconfig request, the way auditKubeconfigIssuance does for a kubeconfig.
func (s *managementServer) auditTalosconfigIssuance(ctx context.Context, issuance auditlog.TalosconfigIssuance, requestErr error) error {
	issuance.Denied = status.Code(requestErr) == codes.PermissionDenied

	if s.auditor == nil || (requestErr != nil && !issuance.Denied) {
		return requestErr
	}

	if err := s.auditor.AuditTalosconfigIssuance(ctx, issuance); err != nil {
		if issuance.Denied {
			s.logger.Warn("failed to audit denied talosconfig request", zap.String("cluster", issuance.ClusterName), zap.Error(err))

			return requestErr
		}

		return fmt.Errorf("failed to audit talosconfig issuance: %w", err)
	}

	return requestErr
}

func (s *managementServer) auditTalosAccessForNodes(ctx context.Context, fullMethodName, clusterID string, nodeIDs []string) error {
	for _, nodeID := range nodeIDs {
		if err := s.auditTalosAccess(ctx, fullMethodName, clusterID, nodeID); err != nil {
			return err
		}
	}

	return nil
}

func (s *managementServer) setMachinePowerOffRequestID(ctx context.Context, machineID string) error {
	ctx = actor.MarkContextAsInternalActor(ctx)

	_, err := safe.StateUpdateWithConflicts(
		ctx, s.omniState, omnires.NewInfraMachineConfig(machineID).Metadata(),
		func(config *omnires.InfraMachineConfig) error {
			if config.TypedSpec().Value.AcceptanceStatus != specs.InfraMachineConfigSpec_ACCEPTED {
				return fmt.Errorf("infra machine config is not accepted yet, cannot set machine power-off request")
			}

			config.TypedSpec().Value.PowerOffRequestId = uuid.NewString()

			return nil
		},
	)
	if err != nil {
		if state.IsNotFoundError(err) {
			return status.Error(codes.FailedPrecondition, "infra machine config not found, cannot set machine power-off request")
		}

		return fmt.Errorf("failed to update infra machine config: %w", err)
	}

	return nil
}

func (s *managementServer) isManagedByStaticInfraProvider(ctx context.Context, machineID string) (bool, error) {
	link, err := safe.StateGetByID[*siderolinkres.Link](ctx, s.omniState, machineID)
	if err != nil {
		if state.IsNotFoundError(err) {
			return false, status.Error(codes.NotFound, "machine not found")
		}

		return false, fmt.Errorf("failed to get machine link: %w", err)
	}

	infraProviderID, ok := link.Metadata().Labels().Get(omnires.LabelInfraProviderID)
	if !ok {
		return false, nil
	}

	providerStatus, err := safe.StateGetByID[*infra.ProviderStatus](ctx, s.omniState, infraProviderID)
	if err != nil {
		return false, status.Error(codes.FailedPrecondition, "failed to get infra provider status")
	}

	_, isStaticInfraProvider := providerStatus.Metadata().Labels().Get(omnires.LabelIsStaticInfraProvider)

	return isStaticInfraProvider, nil
}

func (s *managementServer) clearMachinePowerOffRequestID(ctx context.Context, machineID string) error {
	ctx = actor.MarkContextAsInternalActor(ctx)

	_, err := safe.StateUpdateWithConflicts(
		ctx, s.omniState, omnires.NewInfraMachineConfig(machineID).Metadata(),
		func(config *omnires.InfraMachineConfig) error {
			if config.TypedSpec().Value.AcceptanceStatus != specs.InfraMachineConfigSpec_ACCEPTED {
				return fmt.Errorf("infra machine config is not accepted yet, cannot clear machine power-off request")
			}

			config.TypedSpec().Value.PowerOffRequestId = ""

			return nil
		},
	)
	if err != nil {
		if state.IsNotFoundError(err) {
			return status.Error(codes.FailedPrecondition, "infra machine config not found, cannot clear machine power-off request")
		}

		return fmt.Errorf("failed to update infra machine config: %w", err)
	}

	return nil
}

func parseTime(date string, fallback time.Time) (time.Time, error) {
	if date == "" {
		return fallback, nil
	}

	result, err := time.ParseInLocation(time.DateOnly, date, time.Local) //nolint:gosmopolitan
	if err != nil {
		return time.Time{}, err
	}

	return result, nil
}

func (s *managementServer) triggerManifestResync(ctx context.Context, requestContext *commonOmni.Context) error {
	// trigger fake update in KubernetesUpgradeStatusType to force re-calculating the status
	// this is needed because the status is not updated when the rollout is finished
	_, err := safe.StateUpdateWithConflicts(
		ctx,
		s.omniState,
		omnires.NewKubernetesUpgradeStatus(requestContext.Name).Metadata(),
		func(res *omnires.KubernetesUpgradeStatus) error {
			res.Metadata().Annotations().Set("manifest-rollout", strconv.Itoa(int(time.Now().Unix())))

			return nil
		},
		state.WithUpdateOwner(omniCtrl.KubernetesUpgradeStatusControllerName),
	)
	if err != nil && !state.IsNotFoundError(err) {
		return fmt.Errorf("failed to update KubernetesUpgradeStatus: %w", err)
	}

	return nil
}

func (s *managementServer) authCheckGRPC(ctx context.Context, opts ...auth.CheckOption) (auth.CheckResult, error) {
	authCheckResult, err := auth.Check(ctx, opts...)
	if errors.Is(err, auth.ErrUnauthenticated) {
		return auth.CheckResult{}, status.Error(codes.Unauthenticated, err.Error())
	}

	if errors.Is(err, auth.ErrUnauthorized) {
		return auth.CheckResult{}, status.Error(codes.PermissionDenied, err.Error())
	}

	if err != nil {
		return auth.CheckResult{}, err
	}

	return authCheckResult, nil
}

func handleError(err error) error {
	switch {
	case errors.Is(err, io.EOF):
		return nil
	case errors.Is(err, siderolinkinternal.ErrLogStoreNotFound):
		return status.Error(codes.NotFound, err.Error())
	}

	return err
}

func generateConfig(authResult auth.CheckResult, contextURL, contextName string) ([]byte, error) {
	// This is safe to do, since omnictl config pkg doesn't import anything from the backend
	cfg := &ctlcfg.Config{
		Contexts: map[string]*ctlcfg.Context{
			contextName: {
				URL: contextURL,
				Auth: ctlcfg.Auth{
					SideroV1: ctlcfg.SideroV1{
						Identity: authResult.Identity,
					},
				},
			},
		},
		Context: contextName,
	}

	result, err := yaml.Marshal(cfg)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal omnicfg: %w", err)
	}

	return result, error(nil)
}

func generateDest(apiurl string) (string, error) {
	parsedDest, err := url.Parse(apiurl)
	if err != nil {
		return "", fmt.Errorf("incorrect destination: %w", err)
	}

	result := parsedDest.String()
	if result == "" {
		// This can happen if Parse actually failed but didn't return an error
		return "", fmt.Errorf("incorrect destination '%s'", parsedDest)
	}

	return result, nil
}

// AuditLogger is an interface for reading the audit log and logging access events.
type AuditLogger interface {
	Reader(ctx context.Context, filters auditlog.ReadFilters) (auditlog.Reader, error)
	FollowStart(ctx context.Context, startTsMs int64) (int64, error)
	FollowBatch(ctx context.Context, afterID int64, limit int64) ([]auditlog.Entry, error)
	FollowSubscribe() (<-chan struct{}, func())
	AuditTalosAccess(ctx context.Context, access auditlog.TalosAccess) error
	AuditKubeconfigIssuance(ctx context.Context, access auditlog.KubeconfigIssuance) error
	AuditTalosconfigIssuance(ctx context.Context, issuance auditlog.TalosconfigIssuance) error
	AuditOIDCAuthentication(ctx context.Context, authentication auditlog.OIDCAuthentication) error
	AuditAuditLogAccess(ctx context.Context, filters auditlog.ReadFilters) error
	AuditAuditLogFollow(ctx context.Context, fromID, startTsMs int64) error
}

func auditLogOrderByField(f management.AuditLogOrderByField) auditlog.OrderByField {
	switch f {
	case management.AuditLogOrderByField_AUDIT_LOG_ORDER_BY_FIELD_UNSPECIFIED:
		return auditlog.OrderByFieldDate
	case management.AuditLogOrderByField_AUDIT_LOG_ORDER_BY_FIELD_DATE:
		return auditlog.OrderByFieldDate
	case management.AuditLogOrderByField_AUDIT_LOG_ORDER_BY_FIELD_EVENT_TYPE:
		return auditlog.OrderByFieldEventType
	case management.AuditLogOrderByField_AUDIT_LOG_ORDER_BY_FIELD_RESOURCE_TYPE:
		return auditlog.OrderByFieldResourceType
	case management.AuditLogOrderByField_AUDIT_LOG_ORDER_BY_FIELD_RESOURCE_ID:
		return auditlog.OrderByFieldResourceID
	case management.AuditLogOrderByField_AUDIT_LOG_ORDER_BY_FIELD_CLUSTER_ID:
		return auditlog.OrderByFieldClusterID
	case management.AuditLogOrderByField_AUDIT_LOG_ORDER_BY_FIELD_ACTOR:
		return auditlog.OrderByFieldActor
	case management.AuditLogOrderByField_AUDIT_LOG_ORDER_BY_FIELD_CLIENT_IP:
		return auditlog.OrderByFieldClientIP
	}

	return auditlog.OrderByFieldDate
}

func auditLogOrderByDir(d management.AuditLogOrderByDir) auditlog.OrderByDir {
	switch d {
	case management.AuditLogOrderByDir_AUDIT_LOG_ORDER_BY_DIR_UNSPECIFIED:
		return auditlog.OrderByDirASC
	case management.AuditLogOrderByDir_AUDIT_LOG_ORDER_BY_DIR_ASC:
		return auditlog.OrderByDirASC
	case management.AuditLogOrderByDir_AUDIT_LOG_ORDER_BY_DIR_DESC:
		return auditlog.OrderByDirDESC
	}

	return auditlog.OrderByDirASC
}

func auditLogEventType(e management.AuditLogEventType) auditlog.EventType {
	switch e {
	case management.AuditLogEventType_AUDIT_LOG_EVENT_TYPE_UNSPECIFIED:
		return auditlog.EventTypeUnspecified
	case management.AuditLogEventType_AUDIT_LOG_EVENT_TYPE_CREATE:
		return auditlog.EventTypeCreate
	case management.AuditLogEventType_AUDIT_LOG_EVENT_TYPE_UPDATE:
		return auditlog.EventTypeUpdate
	case management.AuditLogEventType_AUDIT_LOG_EVENT_TYPE_UPDATE_WITH_CONFLICTS:
		return auditlog.EventTypeUpdateWithConflicts
	case management.AuditLogEventType_AUDIT_LOG_EVENT_TYPE_DESTROY:
		return auditlog.EventTypeDestroy
	case management.AuditLogEventType_AUDIT_LOG_EVENT_TYPE_TEARDOWN:
		return auditlog.EventTypeTeardown
	case management.AuditLogEventType_AUDIT_LOG_EVENT_TYPE_TALOS_ACCESS:
		return auditlog.EventTypeTalosAccess
	case management.AuditLogEventType_AUDIT_LOG_EVENT_TYPE_K8S_ACCESS:
		return auditlog.EventTypeK8SAccess
	case management.AuditLogEventType_AUDIT_LOG_EVENT_TYPE_AUDIT_LOG_ACCESS:
		return auditlog.EventTypeAuditLogAccess
	case management.AuditLogEventType_AUDIT_LOG_EVENT_TYPE_KUBECONFIG_ISSUANCE:
		return auditlog.EventTypeKubeconfigIssuance
	case management.AuditLogEventType_AUDIT_LOG_EVENT_TYPE_TALOSCONFIG_ISSUANCE:
		return auditlog.EventTypeTalosconfigIssuance
	case management.AuditLogEventType_AUDIT_LOG_EVENT_TYPE_OIDC_AUTHENTICATION:
		return auditlog.EventTypeOIDCAuthentication
	}

	return auditlog.EventTypeUnspecified
}
