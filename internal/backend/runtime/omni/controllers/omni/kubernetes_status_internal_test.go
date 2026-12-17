// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package omni

import (
	"context"
	"testing"
	"testing/synctest"

	"github.com/cosi-project/runtime/pkg/controller"
	"github.com/cosi-project/runtime/pkg/resource"
	"github.com/cosi-project/runtime/pkg/state"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"k8s.io/client-go/informers"

	"github.com/siderolabs/omni/client/api/omni/specs"
)

type kubernetesStatusRuntime struct {
	controller.Runtime

	events chan controller.ReconcileEvent
	writes int
}

func (r *kubernetesStatusRuntime) EventCh() <-chan controller.ReconcileEvent {
	return r.events
}

func (*kubernetesStatusRuntime) ResetRestartBackoff() {}

func (*kubernetesStatusRuntime) List(context.Context, resource.Kind, ...state.ListOption) (resource.List, error) {
	return resource.List{}, nil
}

func (r *kubernetesStatusRuntime) Modify(_ context.Context, res resource.Resource, update func(resource.Resource) error, _ ...controller.ModifyOption) error {
	r.writes++

	return update(res)
}

type blockingInformerFactory struct {
	informers.SharedInformerFactory

	release chan struct{}
	stopped bool
}

func (f *blockingInformerFactory) Shutdown() {
	<-f.release

	f.stopped = true
}

func TestKubernetesWatcherShutdown(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		ctrl := &KubernetesStatusController{}
		r := &kubernetesStatusRuntime{events: make(chan controller.ReconcileEvent)}
		notifyCh := make(chan kubernetesWatcherNotify)
		done := make(chan error, 1)

		go func() {
			done <- ctrl.run(ctx, r, zap.NewNop(), notifyCh)
		}()

		synctest.Wait()

		release := make(chan struct{})
		nodes := &blockingInformerFactory{release: release}
		pods := &blockingInformerFactory{release: release}
		services := &blockingInformerFactory{release: release}
		watchCtx, stop := context.WithCancel(ctx)
		old := &kubernetesWatcher{cluster: "recreated", ctxCancel: stop, nodeFactory: nodes, podFactory: pods, serviceFactory: services}
		ctrl.watchers[old.cluster] = old

		r.events <- controller.ReconcileEvent{}

		synctest.Wait()
		require.ErrorIs(t, watchCtx.Err(), context.Canceled)
		require.Empty(t, ctrl.watchers, "reconciliation waited for informer shutdown")

		ready := make(chan struct{})
		close(ready)

		current := &kubernetesWatcher{
			cluster:     old.cluster,
			ctxCancel:   func() {},
			nodeFactory: &blockingInformerFactory{release: ready},
			podFactory:  &blockingInformerFactory{release: ready},
		}
		ctrl.watchers[current.cluster] = current

		notifyCh <- kubernetesWatcherNotify{watcher: old, status: &specs.KubernetesStatusSpec{}}

		synctest.Wait()
		require.Zero(t, r.writes)

		notifyCh <- kubernetesWatcherNotify{watcher: current, status: &specs.KubernetesStatusSpec{}}

		synctest.Wait()
		require.Equal(t, 1, r.writes)

		cancel()
		synctest.Wait()
		require.Empty(t, done, "controller exited before retired informers stopped")

		close(release)
		require.NoError(t, <-done)
		require.True(t, nodes.stopped && pods.stopped && services.stopped)
	})
}
