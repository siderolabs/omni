// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package omni

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"
	"time"

	cosiruntime "github.com/cosi-project/runtime/pkg/controller/runtime"
	"github.com/cosi-project/runtime/pkg/resource"
	"github.com/cosi-project/runtime/pkg/resource/meta"
	"github.com/cosi-project/runtime/pkg/state"
	"github.com/cosi-project/runtime/pkg/state/impl/inmem"
	"github.com/cosi-project/runtime/pkg/state/impl/namespaced"
	"github.com/cosi-project/runtime/pkg/state/registry"
	"github.com/cosi-project/state-sqlite/pkg/sqlitexx"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/stripe/stripe-go/v87"
	"go.uber.org/zap"

	"github.com/siderolabs/omni/client/pkg/omni/resources"
	resourceregistry "github.com/siderolabs/omni/client/pkg/omni/resources/registry"
	"github.com/siderolabs/omni/client/pkg/omni/resources/system"
	"github.com/siderolabs/omni/internal/backend/logging"
	"github.com/siderolabs/omni/internal/backend/ratelimit"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/audit"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/audit/auditlog"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/audit/hooks"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/omni/etcdbackup/store"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/external"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/infraprovider"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/migration"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/sqlite"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/validated"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/validations"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/virtual"
	"github.com/siderolabs/omni/internal/pkg/auth/actor"
	"github.com/siderolabs/omni/internal/pkg/config"
	"github.com/siderolabs/omni/internal/version"
)

// PersistentState keeps the state and the close function.
type PersistentState struct {
	State  state.CoreState
	Close  func() error
	errors <-chan error
}

// State wraps virtual and default cosi states.
type State struct {
	virtualState  *virtual.State
	defaultState  state.State
	auditWrap     *AuditWrap
	storeFactory  store.FactoryWithMetrics
	sqliteMetrics *sqlite.Metrics

	logger *zap.Logger

	defaultPersistentState   *PersistentState
	secondaryPersistentState *PersistentState
	secondaryStorageDB       *sqlitexx.Pool
}

// Default returns the default state.
func (s *State) Default() state.State {
	return s.defaultState
}

// SecondaryStorageDB returns the secondary storage database.
func (s *State) SecondaryStorageDB() *sqlitexx.Pool {
	return s.secondaryStorageDB
}

// SQLiteMetrics returns the SQLite metrics collector.
func (s *State) SQLiteMetrics() *sqlite.Metrics {
	return s.sqliteMetrics
}

// Virtual returns the virtual state.
func (s *State) Virtual() *virtual.State {
	return s.virtualState
}

// Auditor returns the state auditor.
func (s *State) Auditor() *AuditWrap {
	return s.auditWrap
}

// StoreFactory returns the etcd backup store factory.
func (s *State) StoreFactory() store.FactoryWithMetrics {
	return s.storeFactory
}

// RunAuditCleanup runs the audit cleanup.
func (s *State) RunAuditCleanup(ctx context.Context) error {
	return s.auditWrap.RunCleanup(ctx)
}

// RunSQLiteMetrics runs the SQLite metrics collector.
func (s *State) RunSQLiteMetrics(ctx context.Context) error {
	s.sqliteMetrics.Run(ctx)

	return nil
}

// Close closes the state.
func (s *State) Close() error {
	var secondaryPersistentStateErr, defaultPersistentStateErr, secondaryStorageDBErr error

	if err := s.secondaryPersistentState.Close(); err != nil {
		secondaryPersistentStateErr = fmt.Errorf("failed to close secondary persistent state: %w", err)
	}

	if err := s.defaultPersistentState.Close(); err != nil {
		defaultPersistentStateErr = fmt.Errorf("failed to close default persistent state: %w", err)
	}

	if err := sqlite.CloseDB(s.secondaryStorageDB, 5*time.Second); err != nil {
		secondaryStorageDBErr = fmt.Errorf("failed to close secondary storage database: %w", err)
	}

	return errors.Join(secondaryPersistentStateErr, defaultPersistentStateErr, secondaryStorageDBErr)
}

// HandleErrors must be called by the Omni server to be able to handle state errors that happen asynchronously.
func (s *State) HandleErrors(ctx context.Context) error {
	select {
	case err := <-s.defaultPersistentState.errors:
		s.logger.Error("state failed", zap.Error(err))

		return err
	case <-ctx.Done():
	}

	return nil
}

// NewState creates a production Omni state.
func NewState(ctx context.Context, params *config.Params, logger *zap.Logger, metricsRegistry prometheus.Registerer) (*State, error) {
	logger.Info("using sqlite", zap.String("path", params.Storage.Sqlite.GetPath()))

	secondaryStorageDB, err := sqlite.OpenDB(params.Storage.Sqlite)
	if err != nil {
		return nil, fmt.Errorf("failed to open sqlite database for secondary storage: %w", err)
	}

	var defaultPersistentState *PersistentState

	switch params.Storage.Default.GetKind() {
	case config.StorageDefaultKindBoltdb:
		logger.Warn("the boltdb storage backend is deprecated and will be removed in a future release, migrate to etcd")

		defaultPersistentState, err = newBoltPersistentState(params.Storage.Default.Boltdb.GetPath(), nil, false, logger) //nolint:staticcheck
	case config.StorageDefaultKindEtcd:
		etcdMetrics := newEtcdMetrics()
		metricsRegistry.MustRegister(etcdMetrics)
		throttler := ratelimit.New(params.Storage.RateLimits.Etcd, metricsRegistry)
		defaultPersistentState, err = newEtcdPersistentState(ctx, params, etcdMetrics.Observe, throttler, logger)
	default:
		return nil, fmt.Errorf("unknown storage kind %q", params.Storage.Default.GetKind())
	}

	if err != nil {
		return nil, err
	}

	stripeAPIKey, _ := os.LookupEnv("STRIPE_API_KEY")
	stripeSubscriptionItemID, _ := os.LookupEnv("STRIPE_SUBSCRIPTION_ITEM_ID")

	var stripeClient *stripe.Client
	if stripeAPIKey != "" {
		stripeClient = stripe.NewClient(stripeAPIKey)
	}

	virtualState := virtual.NewState(
		state.WrapCore(defaultPersistentState.State),
		stripeClient,
		params.Services.Api.URL(),
		stripeSubscriptionItemID,
		params.Registries,
		params.Support,
	)

	secondaryPersistentState, err := newSQLitePersistentState(ctx, secondaryStorageDB, logger)
	if err != nil {
		return nil, fmt.Errorf("failed to create SQLite state for secondary storage: %w", err)
	}

	storeFactory, err := store.NewStoreFactory(params.EtcdBackup)
	if err != nil {
		return nil, fmt.Errorf("failed to create etcd backup store factory: %w", err)
	}

	namespacedState := newNamespacedState(
		defaultPersistentState.State,
		secondaryPersistentState.State,
		virtualState,
		logger,
		storeFactory,
	)

	measuredState := stateWithMetrics(namespacedState, metricsRegistry)
	defaultState := state.WrapCore(measuredState)

	if err = initResources(ctx, defaultState, logger, params.Account.GetName()); err != nil {
		return nil, err
	}

	sqliteMetrics := sqlite.NewMetrics(
		secondaryStorageDB,
		secondaryPersistentState.State,
		logger,
		sqlite.WithRefreshInterval(params.Storage.Sqlite.Metrics.GetRefreshInterval()),
		sqlite.WithRefreshTimeout(params.Storage.Sqlite.Metrics.GetRefreshTimeout()),
	)
	metricsRegistry.MustRegister(sqliteMetrics)

	auditWrap, err := NewAuditWrap(ctx, defaultState, params, secondaryStorageDB, logger, sqliteMetrics.CleanupCallback(sqlite.SubsystemAuditLogs))
	if err != nil {
		return nil, err
	}

	defaultState = auditWrap.WrapState(defaultState)

	return &State{
		defaultState:  defaultState,
		virtualState:  virtualState,
		auditWrap:     auditWrap,
		storeFactory:  storeFactory,
		sqliteMetrics: sqliteMetrics,

		defaultPersistentState:   defaultPersistentState,
		secondaryPersistentState: secondaryPersistentState,
		secondaryStorageDB:       secondaryStorageDB,
	}, nil
}

// newCachedState returns the cached state of the controller runtime, except for the infra provider namespaces,
// which are served by the state itself.
//
// The infra provider state decides which resources an infra provider gets. A read which is answered from the cache
// does not reach it, so a request for those namespaces must never be answered from the cache.
func newCachedState(st state.CoreState, controllerRuntime *cosiruntime.Runtime) state.CoreState {
	cached := controllerRuntime.CachedState()

	return namespaced.NewState(func(ns resource.Namespace) state.CoreState {
		// never the cache here: the infra provider state has to see every request for its namespaces
		if infraprovider.IsInfraProviderNamespace(ns) {
			return st
		}

		return cached
	})
}

// newRuntimeStates returns the two states which the runtime serves the requests from outside with: the state itself,
// and the cached one which the reads of the resource APIs use. Both have the same checks on top.
//
// This is the single place which puts them together. Production and the tests both call it, so that the tests check
// the composition which runs, and not a copy of it.
func newRuntimeStates(st state.State, controllerRuntime *cosiruntime.Runtime, options []validated.StateOption) (validatedState, cachedState state.State) {
	return state.WrapCore(validated.NewState(st, options...)),
		state.WrapCore(validated.NewState(newCachedState(st, controllerRuntime), options...))
}

func newNamespacedState(
	defaultCoreState state.CoreState,
	secondaryCoreState state.CoreState,
	virtualState *virtual.State,
	logger *zap.Logger,
	storeFactory store.Factory,
) *namespaced.State {
	ephemeralState := inmem.NewStateWithOptions(inmem.WithHistoryGap(20), inmem.WithHistoryMaxCapacity(40960), inmem.WithHistoryInitialCapacity(1024))
	infraProviderState := infraprovider.NewState(defaultCoreState, ephemeralState, logger.With(logging.Component("infraprovider_state")))

	return namespaced.NewState(func(ns resource.Namespace) state.CoreState {
		switch ns {
		case resources.VirtualNamespace:
			return virtualState
		case resources.MetricsNamespace:
			return secondaryCoreState
		case meta.NamespaceName, resources.EphemeralNamespace:
			return ephemeralState
		case resources.ExternalNamespace:
			return &external.State{
				CoreState:    defaultCoreState,
				StoreFactory: storeFactory,
				Logger:       logger,
			}
		default:
			if infraprovider.IsInfraProviderNamespace(ns) {
				return infraProviderState
			}

			return defaultCoreState
		}
	})
}

func initResources(ctx context.Context, resourceState state.State, logger *zap.Logger, accountName string) error {
	namespaceRegistry := registry.NewNamespaceRegistry(resourceState)
	resourceRegistry := registry.NewResourceRegistry(resourceState)

	if err := namespaceRegistry.RegisterDefault(ctx); err != nil {
		return err
	}

	if err := resourceRegistry.RegisterDefault(ctx); err != nil {
		return err
	}

	// register Omni namespaces
	for _, ns := range []struct {
		name        string
		description string
	}{
		{resources.DefaultNamespace, "Default namespace for resources"},
		{resources.EphemeralNamespace, "Ephemeral namespace for resources"},
		{resources.VirtualNamespace, "Namespace for virtual resources"},
		{resources.ExternalNamespace, "Namespace for external resources"},
		{resources.MetricsNamespace, "Secondary storage namespace for resources"},
		{resources.InfraProviderNamespace, "Infra providers persistent namespace"},
		{resources.InfraProviderEphemeralNamespace, "Infra providers ephemeral namespace"},
	} {
		if err := namespaceRegistry.Register(ctx, ns.name, ns.description); err != nil {
			return err
		}
	}

	// register Omni resources
	for _, r := range resourceregistry.Resources {
		if err := resourceRegistry.Register(ctx, r); err != nil {
			return err
		}
	}

	sysVersion := system.NewSysVersion(system.SysVersionID)
	sysVersion.TypedSpec().Value.BackendVersion = version.Tag
	sysVersion.TypedSpec().Value.InstanceName = accountName
	sysVersion.TypedSpec().Value.BackendApiVersion = version.API

	if err := resourceState.Create(ctx, sysVersion); err != nil {
		return err
	}

	if _, err := migration.NewManager(resourceState, logger.With(logging.Component("migration"))).Run(ctx); err != nil {
		return err
	}

	return nil
}

func stateWithMetrics(namespacedState *namespaced.State, metricsRegistry prometheus.Registerer) *stateMetrics {
	measuredState := wrapStateWithMetrics(namespacedState)

	metricsRegistry.MustRegister(measuredState)

	return measuredState
}

// NewAuditWrap creates a new audit wrap.
func NewAuditWrap(ctx context.Context, resState state.State, params *config.Params, auditLogDB *sqlitexx.Pool, logger *zap.Logger, onCleanup func(int)) (*AuditWrap, error) {
	if !params.Logs.Audit.GetEnabled() {
		logger.Info("audit log disabled")

		return &AuditWrap{state: resState}, nil
	}

	logger.Info("audit log enabled")

	var logOpts []audit.LogOption
	if onCleanup != nil {
		logOpts = append(logOpts, audit.WithCleanupCallback(onCleanup))
	}

	a, err := audit.NewLog(ctx, params.Logs.Audit, auditLogDB, logger, logOpts...)
	if err != nil {
		return nil, err
	}

	hooks.Init(a)

	return &AuditWrap{state: resState, log: a}, nil
}

// AuditWrap is builder/wrapper for creating logged access to Omni and Talos nodes.
type AuditWrap struct {
	state state.State
	log   *audit.Log
}

// Reader reads the audit log file by file, oldest to newest.
func (w *AuditWrap) Reader(ctx context.Context, filters auditlog.ReadFilters) (auditlog.Reader, error) {
	if w.log == nil {
		return nil, errors.New("audit log is disabled")
	}

	return w.log.Reader(ctx, filters)
}

// FollowStart resolves the initial follow position for the given inclusive start timestamp.
func (w *AuditWrap) FollowStart(ctx context.Context, startTsMs int64) (int64, error) {
	if w.log == nil {
		return 0, errors.New("audit log is disabled")
	}

	return w.log.FollowStart(ctx, startTsMs)
}

// FollowBatch reads one batch of events after the given position.
func (w *AuditWrap) FollowBatch(ctx context.Context, afterID int64, limit int64) ([]auditlog.Entry, error) {
	if w.log == nil {
		return nil, errors.New("audit log is disabled")
	}

	return w.log.FollowBatch(ctx, afterID, limit)
}

// FollowSubscribe registers a wakeup channel signaled after every audit event write. With
// the audit log disabled it returns a nil channel: following fails before ever waiting.
func (w *AuditWrap) FollowSubscribe() (<-chan struct{}, func()) {
	if w.log == nil {
		return nil, func() {}
	}

	return w.log.FollowSubscribe()
}

// RunCleanup runs wrapped [audit.Log.RunCleanup] if the audit log is enabled. Otherwise, blocks until context is
// canceled.
func (w *AuditWrap) RunCleanup(ctx context.Context) error {
	if w.log == nil {
		<-ctx.Done()

		return nil
	}

	return w.log.RunCleanup(ctx)
}

// Wrap implements [k8sproxy.MiddlewareWrapper].
func (w *AuditWrap) Wrap(handler http.Handler) http.Handler {
	if w.log == nil {
		return handler
	}

	return w.log.Wrap(handler)
}

// AuditTalosAccess logs a Talos access event. It does nothing if the audit log is disabled.
func (w *AuditWrap) AuditTalosAccess(ctx context.Context, access auditlog.TalosAccess) error {
	if w.log == nil {
		return nil
	}

	return w.log.AuditTalosAccess(ctx, access)
}

// AuditKubeconfigIssuance logs a kubeconfig issuance event. It does nothing if the audit log is disabled.
func (w *AuditWrap) AuditKubeconfigIssuance(ctx context.Context, access auditlog.KubeconfigIssuance) error {
	if w.log == nil {
		return nil
	}

	return w.log.AuditKubeconfigIssuance(ctx, access)
}

// AuditTalosconfigIssuance logs a talosconfig issuance event. It does nothing if the audit log is disabled.
func (w *AuditWrap) AuditTalosconfigIssuance(ctx context.Context, issuance auditlog.TalosconfigIssuance) error {
	if w.log == nil {
		return nil
	}

	return w.log.AuditTalosconfigIssuance(ctx, issuance)
}

// AuditOIDCAuthentication logs an OIDC authentication event. It does nothing if the audit log is disabled.
func (w *AuditWrap) AuditOIDCAuthentication(ctx context.Context, authentication auditlog.OIDCAuthentication) error {
	if w.log == nil {
		return nil
	}

	return w.log.AuditOIDCAuthentication(ctx, authentication)
}

// AuditAuditLogAccess logs an audit log access event. It does nothing if the audit log is disabled.
func (w *AuditWrap) AuditAuditLogAccess(ctx context.Context, filters auditlog.ReadFilters) error {
	if w.log == nil {
		return nil
	}

	return w.log.AuditAuditLogAccess(ctx, filters)
}

// AuditAuditLogFollow logs an audit log access event for a follow stream. It does nothing if
// the audit log is disabled.
func (w *AuditWrap) AuditAuditLogFollow(ctx context.Context, fromID, startTsMs int64) error {
	if w.log == nil {
		return nil
	}

	return w.log.AuditAuditLogFollow(ctx, fromID, startTsMs)
}

// WrapState wraps the state with audit logging. It does nothing if the audit log is disabled.
func (w *AuditWrap) WrapState(resourceState state.State) state.State {
	if w.log == nil {
		return resourceState
	}

	return audit.WrapState(resourceState, w.log)
}

// TestStateBuilder returns an inmem state builder with history options suitable for testing.
// The history buffer prevents watch event loss when controller goroutines are slow under parallel test load.
func TestStateBuilder() state.CoreState {
	return inmem.NewState()
}

// NewTestState creates a new test state using the in-memory storage and no virtual one.
func NewTestState(logger *zap.Logger) (*State, error) {
	defaultPersistentState := &PersistentState{
		State: TestStateBuilder(),
	}

	storeFactory, err := store.NewStoreFactory(config.EtcdBackup{})
	if err != nil {
		return nil, fmt.Errorf("failed to create etcd backup store factory: %w", err)
	}

	return &State{
		defaultState:           state.WrapCore(defaultPersistentState.State),
		defaultPersistentState: defaultPersistentState,
		storeFactory:           storeFactory,
		logger:                 logger,
	}, nil
}

// NewAuthorizedState is for tests. It returns the production composition of the namespaced state over in-memory storage, with only the
// authorization checks on top. The second state is the same composition without the authorization checks.
func NewAuthorizedState(apiURL string) (authorized, unauthorized state.State, err error) {
	authorized, _, unauthorized, _, err = newTestStates(apiURL, false)

	return authorized, unauthorized, err
}

// NewValidatedState is for tests. It is NewAuthorizedState with all validations of the resource API on top, the same ones as in production.
func NewValidatedState(apiURL string) (validatedState, unauthorized state.State, err error) {
	validatedState, _, unauthorized, _, err = newTestStates(apiURL, true)

	return validatedState, unauthorized, err
}

// NewAuthorizedStates is for tests. It is NewAuthorizedState plus the cached state, which the reads of the resource APIs use.
//
// The cache is filled by the controller runtime, which runs until the context is done.
func NewAuthorizedStates(ctx context.Context, apiURL string) (authorized, cached, unauthorized state.State, err error) {
	authorized, cached, unauthorized, controllerRuntime, err := newTestStates(apiURL, false)
	if err != nil {
		return nil, nil, nil, err
	}

	go controllerRuntime.Run(actor.MarkContextAsInternalActor(ctx)) //nolint:errcheck

	return authorized, cached, unauthorized, nil
}

func newTestStates(apiURL string, allValidations bool) (checked, cached, unauthorized state.State, controllerRuntime *cosiruntime.Runtime, err error) {
	storeFactory, err := store.NewStoreFactory(config.EtcdBackup{})
	if err != nil {
		return nil, nil, nil, nil, err
	}

	defaultCoreState := inmem.NewState()
	virtualState := virtual.NewState(state.WrapCore(defaultCoreState), nil, apiURL, "", config.Registries{}, config.Support{})

	unauthorized = state.WrapCore(newNamespacedState(defaultCoreState, inmem.NewState(), virtualState, zap.NewNop(), storeFactory))

	controllerRuntime, err = cosiruntime.NewRuntime(unauthorized, zap.NewNop(), RuntimeCacheOptions()...)
	if err != nil {
		return nil, nil, nil, nil, err
	}

	options := authorizationValidationOptions(unauthorized)
	if allValidations {
		options = slices.Concat(options, validations.Options(unauthorized, storeFactory, config.Default()))
	}

	checked, cached = newRuntimeStates(unauthorized, controllerRuntime, options)

	return checked, cached, unauthorized, controllerRuntime, nil
}
