// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package clusterserviceaccount

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cosi-project/runtime/pkg/controller"
	"github.com/cosi-project/runtime/pkg/controller/generic/qtransform"
	"github.com/cosi-project/runtime/pkg/resource"
	"github.com/cosi-project/runtime/pkg/safe"
	"github.com/cosi-project/runtime/pkg/state"
	"github.com/siderolabs/gen/xerrors"
	"go.uber.org/zap"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/client-go/dynamic/dynamicinformer"
	"k8s.io/client-go/tools/cache"

	"github.com/siderolabs/omni/client/pkg/omni/resources/omni"
	"github.com/siderolabs/omni/client/pkg/panichandler"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/helpers"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/omni/cluster"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/uncached"
)

const (
	// watchRetryInterval is how often starting a failed watch is retried.
	watchRetryInterval = 10 * time.Second

	// watchCheckInterval is how often a running watch is checked.
	watchCheckInterval = 5 * time.Minute

	// maxWatchFailures is how many watch errors in the check interval mean that the watch doesn't work:
	// the informer retries at least once a minute.
	maxWatchFailures = 3
)

// WatchController mirrors the ServiceAccount.omni.sidero.dev resources of the clusters into the ClusterServiceAccount resources.
//
// It watches only the clusters where the workloads may request service accounts. When the access is turned off
// for a cluster, or the cluster is removed, its ClusterServiceAccount resources are removed, which removes
// the Omni service accounts. The resources are kept while the cluster is just unreachable.
type WatchController struct {
	*qtransform.QController[*omni.Cluster, *omni.ClusterServiceAccountWatchStatus]

	clientFactory ClientFactory
	notifyCh      chan *watcher
	watchers      map[string]*watcher
	workers       sync.WaitGroup
	mu            sync.Mutex
}

// NewWatchController creates a new WatchController.
func NewWatchController(clientFactory ClientFactory) *WatchController {
	ctrl := &WatchController{
		clientFactory: clientFactory,
		notifyCh:      make(chan *watcher),
		watchers:      map[string]*watcher{},
	}

	ctrl.QController = qtransform.NewQController(
		qtransform.Settings[*omni.Cluster, *omni.ClusterServiceAccountWatchStatus]{
			Name: "ClusterServiceAccountWatchController",
			MapMetadataFunc: func(res *omni.Cluster) *omni.ClusterServiceAccountWatchStatus {
				return omni.NewClusterServiceAccountWatchStatus(res.Metadata().ID())
			},
			UnmapMetadataFunc: func(res *omni.ClusterServiceAccountWatchStatus) *omni.Cluster {
				return omni.NewCluster(res.Metadata().ID())
			},
			TransformExtraOutputFunc:        ctrl.transform,
			FinalizerRemovalExtraOutputFunc: ctrl.finalizerRemoval,
		},
		qtransform.WithExtraMappedInput[*omni.LoadBalancerStatus](qtransform.MapperSameID[*omni.Cluster]()),
		// a cluster with autoscaled machine sets allows the service account of the cluster autoscaler
		qtransform.WithExtraMappedInput[*omni.MachineSet](
			qtransform.MapExtractLabelValue[*omni.Cluster](omni.LabelCluster),
		),
		qtransform.WithExtraMappedDestroyReadyInput[*omni.ClusterServiceAccount](
			qtransform.MapExtractLabelValue[*omni.Cluster](omni.LabelCluster),
		),
		qtransform.WithExtraOutputs(controller.Output{
			Type: omni.ClusterServiceAccountType,
			Kind: controller.OutputExclusive,
		}),
		qtransform.WithConcurrency(4),
	)

	return ctrl
}

// Settings implements controller.QController interface.
//
// The events of the Kubernetes informers are not resource events, they are handled in the run hook.
func (ctrl *WatchController) Settings() controller.QSettings {
	settings := ctrl.QController.Settings()
	settings.RunHook = ctrl.run
	settings.ShutdownHook = ctrl.shutdown

	return settings
}

func (ctrl *WatchController) run(ctx context.Context, _ *zap.Logger, r controller.QRuntime) error {
	// the hook is restarted after an error, so catch up with what was missed
	ctrl.mu.Lock()
	watchers := make([]*watcher, 0, len(ctrl.watchers))

	for _, w := range ctrl.watchers {
		watchers = append(watchers, w)
	}

	ctrl.mu.Unlock()

	for _, w := range watchers {
		if err := w.reconcile(ctx, r); err != nil {
			return err
		}
	}

	for {
		select {
		case <-ctx.Done():
			return nil
		case w := <-ctrl.notifyCh:
			if err := w.reconcile(ctx, r); err != nil {
				return err
			}
		}
	}
}

func (ctrl *WatchController) shutdown() {
	ctrl.mu.Lock()

	for clusterID, w := range ctrl.watchers {
		w.stop()

		delete(ctrl.watchers, clusterID)
	}

	ctrl.mu.Unlock()

	ctrl.workers.Wait()
}

func (ctrl *WatchController) transform(ctx context.Context, r controller.ReaderWriter, logger *zap.Logger, clusterRes *omni.Cluster,
	status *omni.ClusterServiceAccountWatchStatus,
) error {
	clusterID := clusterRes.Metadata().ID()

	status.Metadata().Labels().Set(omni.LabelCluster, clusterID)

	policy, err := cluster.LoadOmniAPIAccessPolicy(ctx, r, clusterRes)
	if err != nil {
		return err
	}

	if !policy.Active() {
		ctrl.stopWatcher(clusterID, logger)

		var done bool

		done, err = destroyServiceAccounts(ctx, r, clusterID, func(*omni.ClusterServiceAccount) bool { return true })
		if err != nil {
			return err
		}

		if done {
			return xerrors.NewTaggedf[qtransform.DestroyOutputTag]("the workloads of the cluster %q have no access to Omni", clusterID)
		}

		status.TypedSpec().Value.Watching = false
		status.TypedSpec().Value.Error = ""

		return nil
	}

	reachable, err := isReachable(ctx, r, clusterID)
	if err != nil {
		return err
	}

	if !reachable {
		ctrl.stopWatcher(clusterID, logger)

		status.TypedSpec().Value.Watching = false
		status.TypedSpec().Value.Error = ""

		// the service accounts removed before the cluster became unreachable
		_, err = destroyServiceAccounts(ctx, r, clusterID, func(res *omni.ClusterServiceAccount) bool {
			return res.Metadata().Phase() == resource.PhaseTearingDown
		})

		return err
	}

	w, err := ctrl.ensureWatcher(ctx, clusterID, logger)
	if err != nil {
		logger.Warn("failed to watch the cluster service accounts", zap.String("cluster", clusterID), zap.Error(err))

		status.TypedSpec().Value.Watching = false
		status.TypedSpec().Value.Error = err.Error()

		return controller.NewRequeueInterval(watchRetryInterval)
	}

	w.mu.Lock()
	defer w.mu.Unlock()

	if err = w.sync(ctx, r); err != nil {
		return err
	}

	w.updateStatus(status)

	// check that the watch still works
	return controller.NewRequeueInterval(watchCheckInterval)
}

func (ctrl *WatchController) finalizerRemoval(ctx context.Context, r controller.ReaderWriter, logger *zap.Logger, clusterRes *omni.Cluster) error {
	ctrl.stopWatcher(clusterRes.Metadata().ID(), logger)

	done, err := destroyServiceAccounts(ctx, r, clusterRes.Metadata().ID(), func(*omni.ClusterServiceAccount) bool { return true })
	if err != nil {
		return err
	}

	if !done {
		return xerrors.NewTaggedf[qtransform.SkipReconcileTag]("the service accounts of the cluster %q are still being destroyed", clusterRes.Metadata().ID())
	}

	return nil
}

func isReachable(ctx context.Context, r controller.Reader, clusterID string) (bool, error) {
	lbStatus, err := safe.ReaderGetByID[*omni.LoadBalancerStatus](ctx, r, clusterID)
	if err != nil {
		if state.IsNotFoundError(err) {
			return false, nil
		}

		return false, err
	}

	return lbStatus.TypedSpec().Value.Healthy && !lbStatus.TypedSpec().Value.Stopped, nil
}

// destroyServiceAccounts removes the matching ClusterServiceAccount resources of the cluster.
//
// It returns false if some of them still have finalizers, the controller is notified when they are gone.
func destroyServiceAccounts(ctx context.Context, r controller.ReaderWriter, clusterID string, match func(*omni.ClusterServiceAccount) bool) (bool, error) {
	// the cache may miss a resource which was just created, and nothing would trigger its removal later
	serviceAccounts, err := safe.ReaderListAll[*omni.ClusterServiceAccount](ctx, uncached.Reader(r), state.WithLabelQuery(resource.LabelEqual(omni.LabelCluster, clusterID)))
	if err != nil {
		return false, err
	}

	var pointers []resource.Pointer

	for serviceAccount := range serviceAccounts.All() {
		if match(serviceAccount) {
			pointers = append(pointers, serviceAccount.Metadata())
		}
	}

	return helpers.TeardownAndDestroyAll(ctx, r, slices.Values(pointers))
}

func (ctrl *WatchController) stopWatcher(clusterID string, logger *zap.Logger) {
	ctrl.mu.Lock()
	w := ctrl.watchers[clusterID]
	delete(ctrl.watchers, clusterID)
	ctrl.mu.Unlock()

	if w == nil {
		return
	}

	w.stop()

	logger.Info("stopped watching the cluster service accounts", zap.String("cluster", clusterID))
}

// ensureWatcher returns the running watcher of the cluster, or starts a new one if there is none, or it doesn't work anymore.
//
// It is never called concurrently for the same cluster.
func (ctrl *WatchController) ensureWatcher(ctx context.Context, clusterID string, logger *zap.Logger) (*watcher, error) {
	ctrl.mu.Lock()
	w := ctrl.watchers[clusterID]
	ctrl.mu.Unlock()

	if w != nil {
		if !w.broken() {
			return w, nil
		}

		logger.Info("restarting the watch of the cluster service accounts", zap.String("cluster", clusterID))

		ctrl.stopWatcher(clusterID, logger)
	}

	w, err := ctrl.startWatcher(ctx, clusterID, logger)
	if err != nil {
		return nil, err
	}

	ctrl.mu.Lock()
	ctrl.watchers[clusterID] = w
	ctrl.mu.Unlock()

	logger.Info("started watching the cluster service accounts", zap.String("cluster", clusterID))

	return w, nil
}

func (ctrl *WatchController) startWatcher(ctx context.Context, clusterID string, logger *zap.Logger) (*watcher, error) {
	client, err := ctrl.clientFactory.GetClient(ctx, clusterID)
	if err != nil {
		return nil, fmt.Errorf("failed to get the Kubernetes client: %w", err)
	}

	now := time.Now()
	factory := dynamicinformer.NewDynamicSharedInformerFactory(client.Dynamic(), 0)
	informer := factory.ForResource(ServiceAccountGVR)

	w := &watcher{
		cluster:         clusterID,
		client:          client,
		startedAt:       now,
		failuresResetAt: now,
		factory:         factory,
		lister:          informer.Lister(),
		notifyCh:        ctrl.notifyCh,
		workers:         &ctrl.workers,
		logger:          logger,
	}

	if err = informer.Informer().SetWatchErrorHandlerWithContext(func(ctx context.Context, reflector *cache.Reflector, watchErr error) {
		cache.DefaultWatchErrorHandler(ctx, reflector, watchErr)

		w.failures.Add(1)

		// once the watch works, a few errors are just the reconnects, see broken
		if !w.synced.Load() {
			w.watchError.Store(new(watchErr.Error()))
			w.notify(ctx)
		}
	}); err != nil {
		return nil, err
	}

	// the watcher runs until it is stopped, not until the end of the reconcile
	ctx, w.cancel = context.WithCancel(context.WithoutCancel(ctx))

	if _, err = informer.Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc:    func(any) { w.notify(ctx) },
		UpdateFunc: func(_, _ any) { w.notify(ctx) },
		DeleteFunc: func(any) { w.notify(ctx) },
	}); err != nil {
		w.cancel()

		return nil, err
	}

	factory.Start(ctx.Done())

	ctrl.workers.Add(1)

	panichandler.Go(func() {
		defer ctrl.workers.Done()

		// the custom resource definition may not be applied yet, the informer retries until it is
		for _, ok := range factory.WaitForCacheSync(ctx.Done()) {
			if !ok {
				return
			}
		}

		// only the errors of a watch which worked count, see broken
		w.failures.Store(0)
		w.synced.Store(true)
		w.watchError.Store(nil)
		w.notify(ctx)
	}, logger)

	return w, nil
}

// watcher watches the ServiceAccount.omni.sidero.dev resources of a cluster.
type watcher struct {
	startedAt time.Time
	// failuresResetAt is used only by broken, which is never called concurrently
	failuresResetAt time.Time
	client          ClusterClient
	factory         dynamicinformer.DynamicSharedInformerFactory
	lister          cache.GenericLister
	logger          *zap.Logger
	cancel          context.CancelFunc
	notifyCh        chan<- *watcher
	workers         *sync.WaitGroup
	watchError      atomic.Pointer[string]
	cluster         string
	synced          atomic.Bool
	notified        atomic.Bool
	// failures is the number of the watch errors since failuresResetAt
	failures atomic.Int32

	// mu is held while the resources of the cluster are updated: it is done both on the resource and on the Kubernetes events
	mu      sync.Mutex
	stopped bool
}

// broken reports whether the watcher has to be replaced by a new one, which gets a new Kubernetes client.
//
// The informer keeps the client it was created with. The client is closed when the credentials of Omni are rotated,
// but only if the Kubernetes runtime still has it in the cache, so the watch errors are checked too.
func (w *watcher) broken() bool {
	select {
	case <-w.client.Wait():
		return true
	default:
	}

	if w.synced.Load() && w.failures.Load() >= maxWatchFailures {
		return true
	}

	// it may be just the custom resource definition which is not applied yet, but a new watcher costs nothing then
	if !w.synced.Load() && w.failures.Load() > 0 && time.Since(w.startedAt) >= watchCheckInterval {
		return true
	}

	// this is also called on the events of the cluster, so the failures are dropped only after the whole interval
	if now := time.Now(); now.Sub(w.failuresResetAt) >= watchCheckInterval {
		w.failures.Store(0)
		w.failuresResetAt = now
	}

	return false
}

// notify schedules a reconcile of the watcher, the events which come before it starts are handled together.
func (w *watcher) notify(ctx context.Context) {
	if w.notified.Swap(true) {
		return
	}

	select {
	case w.notifyCh <- w:
	case <-ctx.Done():
	}
}

// stop returns when the watcher doesn't update the resources anymore.
func (w *watcher) stop() {
	w.cancel()

	w.mu.Lock()
	w.stopped = true
	w.mu.Unlock()

	w.workers.Add(1)

	panichandler.Go(func() {
		defer w.workers.Done()

		w.factory.Shutdown()
	}, w.logger)
}

// reconcile handles the Kubernetes events.
func (w *watcher) reconcile(ctx context.Context, r controller.ReaderWriter) error {
	w.mu.Lock()
	defer w.mu.Unlock()

	// the events which come from now on need another reconcile
	w.notified.Store(false)

	if w.stopped {
		return nil
	}

	if err := w.sync(ctx, r); err != nil {
		return err
	}

	if err := safe.WriterModify(ctx, r, omni.NewClusterServiceAccountWatchStatus(w.cluster), func(res *omni.ClusterServiceAccountWatchStatus) error {
		res.Metadata().Labels().Set(omni.LabelCluster, w.cluster)
		w.updateStatus(res)

		return nil
	}); err != nil && !state.IsPhaseConflictError(err) {
		return fmt.Errorf("failed to update the watch status of the cluster %q: %w", w.cluster, err)
	}

	return nil
}

func (w *watcher) updateStatus(status *omni.ClusterServiceAccountWatchStatus) {
	status.TypedSpec().Value.Watching = w.synced.Load()
	status.TypedSpec().Value.Error = ""

	if watchError := w.watchError.Load(); watchError != nil && !status.TypedSpec().Value.Watching {
		status.TypedSpec().Value.Error = *watchError
	}
}

// sync updates the ClusterServiceAccount resources of the cluster to the ServiceAccount resources.
func (w *watcher) sync(ctx context.Context, r controller.ReaderWriter) error {
	if !w.synced.Load() {
		_, err := destroyServiceAccounts(ctx, r, w.cluster, func(res *omni.ClusterServiceAccount) bool {
			return res.Metadata().Phase() == resource.PhaseTearingDown
		})

		return err
	}

	objects, err := w.lister.List(labels.Everything())
	if err != nil {
		return fmt.Errorf("failed to list the service accounts of the cluster %q: %w", w.cluster, err)
	}

	wanted := make(map[resource.ID]*unstructured.Unstructured, len(objects))

	for _, obj := range objects {
		if u, ok := obj.(*unstructured.Unstructured); ok {
			wanted[ID(w.cluster, u.GetNamespace(), u.GetName())] = u
		}
	}

	if _, err = destroyServiceAccounts(ctx, r, w.cluster, func(res *omni.ClusterServiceAccount) bool {
		u := wanted[res.Metadata().ID()]

		// a ServiceAccount resource with another UID was deleted and created again: it gets a new service account,
		// as deleting the resource must revoke the keys
		return u == nil || res.TypedSpec().Value.Uid != string(u.GetUID()) || res.Metadata().Phase() == resource.PhaseTearingDown
	}); err != nil {
		return err
	}

	for id, u := range wanted {
		roles, _, _ := unstructured.NestedStringSlice(u.Object, "spec", "roles") //nolint:errcheck

		if err = safe.WriterModify(ctx, r, omni.NewClusterServiceAccount(id), func(res *omni.ClusterServiceAccount) error {
			res.Metadata().Labels().Set(omni.LabelCluster, w.cluster)

			res.TypedSpec().Value.Namespace = u.GetNamespace()
			res.TypedSpec().Value.Name = u.GetName()
			res.TypedSpec().Value.Uid = string(u.GetUID())
			res.TypedSpec().Value.Roles = slices.Compact(slices.Sorted(slices.Values(roles)))

			return nil
		}); err != nil {
			// the old one is still being torn down, the new one is created when it is gone
			if state.IsPhaseConflictError(err) {
				continue
			}

			return fmt.Errorf("failed to update the cluster service account %q: %w", id, err)
		}
	}

	return nil
}
