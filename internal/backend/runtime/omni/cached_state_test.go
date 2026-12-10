// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package omni_test

import (
	"context"
	"testing"

	cosiruntime "github.com/cosi-project/runtime/pkg/controller/runtime"
	"github.com/cosi-project/runtime/pkg/resource"
	"github.com/cosi-project/runtime/pkg/safe"
	"github.com/cosi-project/runtime/pkg/state"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/siderolabs/omni/client/pkg/omni/resources/infra"
	omnires "github.com/siderolabs/omni/client/pkg/omni/resources/omni"
	"github.com/siderolabs/omni/client/pkg/omni/resources/siderolink"
	"github.com/siderolabs/omni/internal/backend/runtime/omni"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/validated"
	"github.com/siderolabs/omni/internal/pkg/auth/actor"
	"github.com/siderolabs/omni/internal/pkg/authz/authztest"
)

// TestCachedStateInfraProviderNamespace checks that the reads through the cached state in the infra provider namespaces
// get the same answers as through the state itself, also for the types which the controller runtime keeps in its cache.
func TestCachedStateInfraProviderNamespace(t *testing.T) {
	t.Parallel()

	keys := authztest.GenerateKeys(t)

	_, st, err := omni.NewAuthorizedState("https://omni.example.org")
	require.NoError(t, err)

	authztest.Seed(t, st, keys)

	internalCtx := actor.MarkContextAsInternalActor(t.Context())

	// both types are in the cache of the controller runtime
	for _, providerID := range []string{authztest.OwnProvider, authztest.OtherProvider} {
		for _, res := range []resource.Resource{siderolink.NewProviderJoinConfig(providerID), infra.NewConfigPatchRequest(providerID)} {
			res.Metadata().Labels().Set(omnires.LabelInfraProviderID, providerID)

			require.NoError(t, st.Create(internalCtx, res))
		}
	}

	controllerRuntime, err := cosiruntime.NewRuntime(st, zaptest.NewLogger(t), omni.RuntimeCacheOptions()...)
	require.NoError(t, err)

	runCtx, stop := context.WithCancel(internalCtx)
	stopped := make(chan struct{})

	go func() {
		defer close(stopped)

		controllerRuntime.Run(runCtx) //nolint:errcheck
	}()

	t.Cleanup(func() {
		stop()
		<-stopped
	})

	// the same composition as the cached state of the runtime, with the access checks only
	cachedState := state.WrapCore(validated.NewState(
		omni.NewCachedState(st, controllerRuntime),
		omni.AuthorizationValidationOptions(st)...,
	))

	for _, tt := range []struct {
		subject string
		// get is the result of a get of a resource of the other provider
		get codes.Code
		// list is the result of a list, and listed is the number of the resources it returns
		list   codes.Code
		listed int
	}{
		{subject: "none", get: codes.PermissionDenied, list: codes.PermissionDenied},
		{subject: "reader", get: codes.OK, list: codes.OK, listed: 2},
		{subject: "infra-provider", get: codes.NotFound, list: codes.OK, listed: 1}, // an infra provider reads only its own resources
	} {
		t.Run(tt.subject, func(t *testing.T) {
			t.Parallel()

			ctx := authztest.SignIn(t, st, keys, subject(t, tt.subject))

			_, err := safe.StateGetByID[*siderolink.ProviderJoinConfig](ctx, cachedState, authztest.OtherProvider)
			assert.Equal(t, tt.get.String(), status.Code(err).String(), "get ProviderJoinConfig")

			_, err = safe.StateGetByID[*infra.ConfigPatchRequest](ctx, cachedState, authztest.OtherProvider)
			assert.Equal(t, tt.get.String(), status.Code(err).String(), "get ConfigPatchRequest")

			joinConfigs, err := safe.StateListAll[*siderolink.ProviderJoinConfig](ctx, cachedState)
			assert.Equal(t, tt.list.String(), status.Code(err).String(), "list ProviderJoinConfig")
			assert.Equal(t, tt.listed, joinConfigs.Len(), "list ProviderJoinConfig")

			patchRequests, err := safe.StateListAll[*infra.ConfigPatchRequest](ctx, cachedState)
			assert.Equal(t, tt.list.String(), status.Code(err).String(), "list ConfigPatchRequest")
			assert.Equal(t, tt.listed, patchRequests.Len(), "list ConfigPatchRequest")

			// a watch is checked like a list
			watchCtx, cancel := context.WithCancel(ctx)
			defer cancel()

			err = cachedState.WatchKind(watchCtx, siderolink.NewProviderJoinConfig("").Metadata(), make(chan state.Event, 4))
			assert.Equal(t, tt.list.String(), status.Code(err).String(), "watch ProviderJoinConfig")
		})
	}
}

func subject(t *testing.T, name string) authztest.Subject {
	t.Helper()

	for _, s := range authztest.Subjects {
		if s.Name == name {
			return s
		}
	}

	require.FailNow(t, "no such subject", name)

	return authztest.Subject{}
}
