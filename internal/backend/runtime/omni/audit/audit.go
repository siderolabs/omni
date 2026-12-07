// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

// Package audit provides a state wrapper that logs audit events.
package audit

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"sync"
	"time"

	"github.com/cosi-project/runtime/pkg/resource"
	"github.com/cosi-project/runtime/pkg/state"
	"github.com/cosi-project/state-sqlite/pkg/sqlitexx"
	"go.uber.org/zap"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/apiserver/pkg/endpoints/request"

	"github.com/siderolabs/omni/internal/backend/runtime/omni/audit/auditlog"
	"github.com/siderolabs/omni/internal/pkg/config"
	"github.com/siderolabs/omni/internal/pkg/ctxstore"
)

type Logger interface {
	Write(ctx context.Context, event auditlog.Event) error
	Remove(ctx context.Context, start, end time.Time) error
	Reader(ctx context.Context, filters auditlog.ReadFilters) (auditlog.Reader, error)
	FollowStart(ctx context.Context, startTsMs int64) (int64, error)
	FollowBatch(ctx context.Context, afterID int64, limit int64) ([]auditlog.Entry, error)
	FollowSubscribe() (<-chan struct{}, func())
}

// LogOption configures optional Log behavior.
type LogOption func(*logConfig)

type logConfig struct {
	onCleanup func(int)
}

// WithCleanupCallback sets a callback that is called after cleanup with the number of deleted rows.
func WithCleanupCallback(cb func(int)) LogOption {
	return func(c *logConfig) {
		c.onCleanup = cb
	}
}

// NewLog creates a new audit logger.
func NewLog(ctx context.Context, config config.LogsAudit, db *sqlitexx.Pool, logger *zap.Logger, opts ...LogOption) (*Log, error) {
	var cfg logConfig
	for _, opt := range opts {
		opt(&cfg)
	}

	auditLogger, err := initLogger(ctx, config, db, logger, cfg.onCleanup)
	if err != nil {
		return nil, err
	}

	return &Log{
		auditLogger:              auditLogger,
		retentionPeriod:          config.GetRetentionPeriod(),
		logger:                   logger,
		mu:                       sync.RWMutex{},
		createHooks:              map[resource.Type]CreateHook{},
		updateHooks:              map[resource.Type]UpdateHook{},
		destroyHooks:             map[resource.Type]DestroyHook{},
		updateWithConflictsHooks: map[resource.Type]UpdateWithConflictsHook{},
	}, nil
}

// Log logs audit events.
//
//nolint:govet
type Log struct {
	auditLogger     Logger
	retentionPeriod time.Duration
	logger          *zap.Logger

	mu                       sync.RWMutex
	createHooks              map[resource.Type]CreateHook
	updateHooks              map[resource.Type]UpdateHook
	destroyHooks             map[resource.Type]DestroyHook
	updateWithConflictsHooks map[resource.Type]UpdateWithConflictsHook
}

func (l *Log) CreateHooksResourceTypes() []resource.Type {
	return hooksResourceTypes(l, l.createHooks)
}

func (l *Log) UpdateHooksResourceTypes() []resource.Type {
	return hooksResourceTypes(l, l.updateHooks)
}

func (l *Log) DestroyHooksResourceTypes() []resource.Type {
	return hooksResourceTypes(l, l.destroyHooks)
}

func hooksResourceTypes[T any](l *Log, m map[resource.Type]T) []resource.Type {
	l.mu.RLock()
	defer l.mu.RUnlock()

	return slices.Collect(maps.Keys(m))
}

// Reader reads the audit log file by file, oldest to newest within the given time range. The time range
// is inclusive, and truncated to the day.
func (l *Log) Reader(ctx context.Context, filters auditlog.ReadFilters) (auditlog.Reader, error) {
	return l.auditLogger.Reader(ctx, filters)
}

// FollowStart resolves the initial follow position for the given inclusive start timestamp.
func (l *Log) FollowStart(ctx context.Context, startTsMs int64) (int64, error) {
	return l.auditLogger.FollowStart(ctx, startTsMs)
}

// FollowBatch reads one batch of events after the given position.
func (l *Log) FollowBatch(ctx context.Context, afterID int64, limit int64) ([]auditlog.Entry, error) {
	return l.auditLogger.FollowBatch(ctx, afterID, limit)
}

// FollowSubscribe registers a wakeup channel signaled after every audit event write.
func (l *Log) FollowSubscribe() (<-chan struct{}, func()) {
	return l.auditLogger.FollowSubscribe()
}

// LogCreate logs the resource creation if there is a hook for this type.
func (l *Log) LogCreate(r resource.Resource) CreateHook {
	l.mu.RLock()
	defer l.mu.RUnlock()

	return l.createHooks[r.Metadata().Type()]
}

// LogUpdate logs the resource update if there is a hook for this type.
func (l *Log) LogUpdate(newRes resource.Resource) UpdateHook {
	l.mu.RLock()
	defer l.mu.RUnlock()

	return l.updateHooks[newRes.Metadata().Type()]
}

// LogDestroy logs the resource destruction if there is a hook for this type.
func (l *Log) LogDestroy(ptr resource.Pointer) DestroyHook {
	l.mu.RLock()
	defer l.mu.RUnlock()

	return l.destroyHooks[ptr.Type()]
}

// LogTeardown returns the hook used to log a teardown event for this type.
// Teardowns reuse the update hook chain so per-type handlers can distinguish
// teardown from regular updates via the resource phase.
func (l *Log) LogTeardown(ptr resource.Pointer) UpdateHook {
	l.mu.RLock()
	defer l.mu.RUnlock()

	return l.updateHooks[ptr.Type()]
}

// LogUpdateWithConflicts logs the resource update with conflicts if there is a hook for this type.
func (l *Log) LogUpdateWithConflicts(ptr resource.Pointer) UpdateWithConflictsHook {
	l.mu.RLock()
	defer l.mu.RUnlock()

	return l.updateWithConflictsHooks[ptr.Type()]
}

// AuditTalosAccess logs the talos access event.
func (l *Log) AuditTalosAccess(ctx context.Context, access auditlog.TalosAccess) error {
	data := extractData(ctx, options{
		userAgent:     internalAgent,
		newDataIfNone: true,
	})
	if data == nil {
		return nil
	}

	data.TalosAccess = &access

	return l.auditLogger.Write(ctx, auditlog.Event{
		Type:       "talos_access",
		TimeMillis: time.Now().UnixMilli(),
		Data:       data,
	})
}

// AuditKubeconfigIssuance logs the kubeconfig issuance event, written when a kubeconfig is issued for a cluster.
func (l *Log) AuditKubeconfigIssuance(ctx context.Context, access auditlog.KubeconfigIssuance) error {
	data := extractData(ctx, options{
		userAgent:     internalAgent,
		newDataIfNone: true,
	})
	if data == nil {
		return nil
	}

	data.KubeconfigIssuance = &access

	return l.auditLogger.Write(ctx, auditlog.Event{
		Type:       auditlog.EventTypeKubeconfigIssuance.SQLString(),
		TimeMillis: time.Now().UnixMilli(),
		Data:       data,
	})
}

// AuditTalosconfigIssuance logs the talosconfig issuance event, written when a talosconfig is issued.
func (l *Log) AuditTalosconfigIssuance(ctx context.Context, issuance auditlog.TalosconfigIssuance) error {
	data := extractData(ctx, options{
		userAgent:     internalAgent,
		newDataIfNone: true,
	})
	if data == nil {
		return nil
	}

	data.TalosconfigIssuance = &issuance

	return l.auditLogger.Write(ctx, auditlog.Event{
		Type:       auditlog.EventTypeTalosconfigIssuance.SQLString(),
		TimeMillis: time.Now().UnixMilli(),
		Data:       data,
	})
}

// AuditOIDCAuthentication logs OIDC authentication events.
func (l *Log) AuditOIDCAuthentication(ctx context.Context, authentication auditlog.OIDCAuthentication) error {
	data := extractData(ctx, options{
		userAgent:     internalAgent,
		newDataIfNone: true,
	})
	if data == nil {
		return nil
	}

	data.OIDCAuthentication = &authentication

	return l.auditLogger.Write(ctx, auditlog.Event{
		Type:       auditlog.EventTypeOIDCAuthentication.SQLString(),
		TimeMillis: time.Now().UnixMilli(),
		Data:       data,
	})
}

// AuditAuditLogAccess logs the audit log access event.
func (l *Log) AuditAuditLogAccess(ctx context.Context, filters auditlog.ReadFilters) error {
	// the query bounds have millisecond precision, format the logged range accordingly
	return l.auditAuditLogAccess(ctx, &auditlog.AuditLogAccess{
		Start:        filters.Start.Truncate(time.Millisecond).Format(time.RFC3339Nano),
		End:          filters.End.Truncate(time.Millisecond).Format(time.RFC3339Nano),
		Search:       filters.Search,
		EventType:    filters.EventType.SQLString(),
		ResourceType: filters.ResourceType,
		ResourceID:   filters.ResourceID,
		ClusterID:    filters.ClusterID,
		Actor:        filters.Actor,
		ClientIP:     filters.ClientIP,
	})
}

// AuditAuditLogFollow logs the audit log access event for a follow stream, recording the
// mechanism that actually positions the stream: the exact id when given, the timestamp
// otherwise.
func (l *Log) AuditAuditLogFollow(ctx context.Context, fromID, startTsMs int64) error {
	access := &auditlog.AuditLogAccess{Follow: true}

	switch {
	case fromID > 0:
		access.FromID = fromID
	case startTsMs > 0:
		access.Start = time.UnixMilli(startTsMs).Format(time.RFC3339Nano)
	}

	return l.auditAuditLogAccess(ctx, access)
}

// auditAuditLogAccess writes the audit log access event with the given access description.
func (l *Log) auditAuditLogAccess(ctx context.Context, access *auditlog.AuditLogAccess) error {
	data := extractData(ctx, options{
		userAgent:     internalAgent,
		newDataIfNone: true,
	})
	if data == nil {
		return nil
	}

	data.AuditLogAccess = access

	return l.auditLogger.Write(ctx, auditlog.Event{
		Type:       auditlog.EventTypeAuditLogAccess.SQLString(),
		TimeMillis: time.Now().UnixMilli(),
		Data:       data,
	})
}

// Wrap wraps the http.Handler with audit logging.
func (l *Log) Wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if !shouldAuditK8SAccess(req) {
			next.ServeHTTP(w, req)

			return
		}

		data, ok := ctxstore.Value[*auditlog.Data](req.Context())
		if !ok {
			next.ServeHTTP(w, req)

			return
		}

		if data.K8SAccess == nil {
			data.K8SAccess = &auditlog.K8SAccess{}
		}

		err := l.auditLogger.Write(req.Context(), auditlog.Event{
			Type:       "k8s_access",
			TimeMillis: time.Now().UnixMilli(),
			Data:       data,
		})
		if err != nil {
			l.logger.Error("failed to write audit log", zap.Error(err))
		}

		next.ServeHTTP(w, req)
	})
}

// k8sRequestInfoFactory parses Kubernetes API request paths the same way kube-apiserver does.
var k8sRequestInfoFactory = &request.RequestInfoFactory{
	APIPrefixes:          sets.NewString("api", "apis"),
	GrouplessAPIPrefixes: sets.NewString("api"),
}

func shouldAuditK8SAccess(req *http.Request) bool {
	switch req.Method {
	case http.MethodGet:
		// Recent kubectl versions open exec, attach and port-forward sessions as a WebSocket upgrade on a GET request.
		if !isPodSessionRequest(req) {
			return false
		}
	case http.MethodHead, http.MethodOptions:
		return false
	}

	if slices.Contains(req.URL.Query()["dryRun"], "All") { // is a dry-run request
		return false
	}

	// This endpoint is used by kubectl auth can-i and equivalent permission checks.
	if req.Method == http.MethodPost && req.URL.Path == "/apis/authorization.k8s.io/v1/selfsubjectaccessreviews" {
		return false
	}

	return true
}

// isPodSessionRequest reports whether the request targets the exec, attach or portforward subresource of a pod.
func isPodSessionRequest(req *http.Request) bool {
	info, err := k8sRequestInfoFactory.NewRequestInfo(req)
	if err != nil || !info.IsResourceRequest || info.APIGroup != "" || info.Resource != "pods" {
		return false
	}

	switch info.Subresource {
	case "exec", "attach", "portforward":
		return true
	}

	return false
}

// RunCleanup runs [Logger.Remove] once a minute, deleting all log entries older than the configured
// retention period.
func (l *Log) RunCleanup(ctx context.Context) error {
	for {
		if err := l.auditLogger.Remove(ctx, time.Unix(0, 0), time.Now().Add(-l.retentionPeriod)); err != nil {
			l.logger.Warn("failed to cleanup old audit log entries", zap.Error(err))
		}

		select {
		case <-ctx.Done():
			return nil
		case <-time.After(time.Minute):
		}
	}
}

type (
	// CreateHook is a hook for specific type resource creation.
	CreateHook = func(ctx context.Context, res resource.Resource, option ...state.CreateOption) error
	// UpdateHook is a hook for specific type resource update.
	UpdateHook = func(ctx context.Context, oldRes, newRes resource.Resource, opts ...state.UpdateOption) error
	// UpdateWithConflictsHook is a hook for specific type resource update with conflicts.
	UpdateWithConflictsHook = func(ctx context.Context, oldRes, newRes resource.Resource, option ...state.UpdateOption) error
	// DestroyHook is a hook for specific type resource destruction.
	DestroyHook = func(ctx context.Context, ptr resource.Pointer, option ...state.DestroyOption) error
)

type (
	CreateHandler  func(ctx context.Context, data *auditlog.Data, res resource.Resource, option ...state.CreateOption) error
	UpdateHandler  func(ctx context.Context, data *auditlog.Data, oldRes, newRes resource.Resource, option ...state.UpdateOption) error
	DestroyHandler func(ctx context.Context, data *auditlog.Data, ptr resource.Pointer, option ...state.DestroyOption) error
)

// ShouldLogCreate adds a creation hook to logger which informs what resource type should be logged and how to log it.
func ShouldLogCreate(l *Log, resType resource.Type, before CreateHandler, opts ...Option) {
	o := toOptions(opts...)

	setHook(l, l.createHooks, resType, func(ctx context.Context, res resource.Resource, option ...state.CreateOption) error {
		data := extractData(ctx, o)
		if data == nil {
			return nil
		}

		if err := before(ctx, data, res, option...); err != nil {
			if errors.Is(err, ErrNoLog) {
				return nil
			}

			return err
		}

		if err := l.auditLogger.Write(ctx, auditlog.MakeEvent("create", resType, o.loggedID(res.Metadata().ID()), data)); err != nil {
			return fmt.Errorf("failed to write audit log for create event: %w", err)
		}

		return nil
	})
}

// ShouldLogUpdate adds an update hook to logger which informs what resource type should be logged and how to log it.
func ShouldLogUpdate(l *Log, resType resource.Type, before UpdateHandler, opts ...Option) {
	o := toOptions(opts...)

	setHook(l, l.updateHooks, resType, func(ctx context.Context, oldRes, newRes resource.Resource, opts ...state.UpdateOption) error {
		if oldRes.Metadata().Type() != resType {
			return fmt.Errorf("old resource type %q != expected type %q passed to update hook", oldRes.Metadata().Type(), resType)
		}

		if newRes.Metadata().Type() != resType {
			return fmt.Errorf("new resource type %q != expected type %q passed to update hook", newRes.Metadata().Type(), resType)
		}

		if isEqualResource(oldRes, newRes) {
			return nil
		}

		data := extractData(ctx, o)
		if data == nil {
			return nil
		}

		eventType := "update"
		if newRes.Metadata().Phase() == resource.PhaseTearingDown {
			eventType = "teardown"
		}

		if err := before(ctx, data, oldRes, newRes, opts...); err != nil {
			if errors.Is(err, ErrNoLog) {
				return nil
			}

			return err
		}

		if err := l.auditLogger.Write(ctx, auditlog.MakeEvent(eventType, resType, o.loggedID(newRes.Metadata().ID()), data)); err != nil {
			return fmt.Errorf("failed to write audit log for update event: %w", err)
		}

		return nil
	})
}

// ShouldLogDestroy adds a destruction hook to logger which informs what resource type should be logged and how to log it.
func ShouldLogDestroy(l *Log, resType resource.Type, before DestroyHandler, opts ...Option) {
	o := toOptions(opts...)

	setHook(l, l.destroyHooks, resType, func(ctx context.Context, ptr resource.Pointer, option ...state.DestroyOption) error {
		data := extractData(ctx, o)
		if data == nil {
			return nil
		}

		if err := before(ctx, data, ptr, option...); err != nil {
			return err
		}

		if err := l.auditLogger.Write(ctx, auditlog.MakeEvent("destroy", resType, o.loggedID(ptr.ID()), data)); err != nil {
			if errors.Is(err, ErrNoLog) {
				return nil
			}

			return fmt.Errorf("failed to write audit log for destroy event: %w", err)
		}

		return nil
	})
}

// ShouldLogUpdateWithConflicts adds an update with conflicts hook to logger which informs what resource type should be logged and how to log it.
func ShouldLogUpdateWithConflicts(l *Log, resType resource.Type, before UpdateHandler, opts ...Option) {
	o := toOptions(opts...)

	setHook(l, l.updateWithConflictsHooks, resType, func(ctx context.Context, oldRes, newRes resource.Resource, option ...state.UpdateOption) error {
		if oldRes.Metadata().Type() != resType {
			return fmt.Errorf("old resource type %q != expected type %q passed to update hook", oldRes.Metadata().Type(), resType)
		}

		if newRes.Metadata().Type() != resType {
			return fmt.Errorf("new resource type %q != expected type %q passed to update hook", newRes.Metadata().Type(), resType)
		}

		if isEqualResource(oldRes, newRes) {
			return nil
		}

		data := extractData(ctx, o)
		if data == nil {
			return nil
		}

		if err := before(ctx, data, oldRes, newRes, option...); err != nil {
			if errors.Is(err, ErrNoLog) {
				return nil
			}

			return err
		}

		if err := l.auditLogger.Write(ctx, auditlog.MakeEvent("update_with_conflicts", resType, o.loggedID(newRes.Metadata().ID()), data)); err != nil {
			return fmt.Errorf("failed to write audit log for update with conflicts events: %w", err)
		}

		return nil
	})
}

func setHook[T any](l *Log, hooks map[resource.Type]T, resType resource.Type, hook T) {
	l.mu.Lock()
	defer l.mu.Unlock()

	if _, ok := hooks[resType]; ok {
		panic(fmt.Errorf("hook for type %s already exists", resType))
	}

	hooks[resType] = hook
}

func extractData(ctx context.Context, opts options) *auditlog.Data {
	data, ok := ctxstore.Value[*auditlog.Data](ctx)
	if ok {
		return data
	}

	if !opts.newDataIfNone {
		return nil
	}

	result := &auditlog.Data{}

	if opts.userAgent != "" {
		result.Session.UserAgent = opts.userAgent
	}

	return result
}

func isEqualResource(oldRes, newRes resource.Resource) bool {
	oldMd, newMd := oldRes.Metadata(), newRes.Metadata()

	if oldMd.ID() != newMd.ID() || oldMd.Phase() != newMd.Phase() {
		return false
	}

	if !oldMd.Labels().Equal(*newMd.Labels()) ||
		!oldMd.Annotations().Equal(*newMd.Annotations()) ||
		!slices.Equal(*oldMd.Finalizers(), *newMd.Finalizers()) {
		return false
	}

	oldSpec, newSpec := oldRes.Spec(), newRes.Spec()

	if equality, ok := oldSpec.(interface{ Equal(any) bool }); ok {
		return equality.Equal(newSpec)
	}

	return reflect.DeepEqual(oldSpec, newSpec)
}

type options struct {
	resourceID    func(resource.ID) resource.ID
	userAgent     string
	newDataIfNone bool
}

// loggedID returns the resource ID to write into the audit log.
func (o options) loggedID(id resource.ID) resource.ID {
	if o.resourceID == nil {
		return id
	}

	return o.resourceID(id)
}

const internalAgent = "Omni-Internal-Agent"

// WithInternalAgent informs hook that if [audit.Data] is missing in context it should create new one with internal agent.
func WithInternalAgent() Option {
	return func(o *options) {
		o.newDataIfNone = true
		o.userAgent = internalAgent
	}
}

// WithResourceID makes the hook log the result of fn instead of the resource ID, for types whose ID is a secret.
func WithResourceID(fn func(resource.ID) resource.ID) Option {
	return func(o *options) {
		o.resourceID = fn
	}
}

// Option is a function that modifies options.
type Option func(*options)

func toOptions(o ...Option) options {
	var result options

	for _, v := range o {
		v(&result)
	}

	return result
}

// ErrNoLog is returned by hooks to indicate that the event should be ignored.
var ErrNoLog = errors.New("ignore this event")
