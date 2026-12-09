// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package omni

import (
	"context"

	cosiruntime "github.com/cosi-project/runtime/pkg/controller/runtime"
	"github.com/cosi-project/runtime/pkg/resource"
	"github.com/cosi-project/runtime/pkg/state"
	"go.etcd.io/etcd/server/v3/embed"
	"go.uber.org/zap"

	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/omni/etcdbackup/store"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/validated"
	"github.com/siderolabs/omni/internal/pkg/authz"
	"github.com/siderolabs/omni/internal/pkg/config"
)

func NewMockState(st state.State) (*State, error) {
	storeFactory, err := store.NewStoreFactory(config.EtcdBackup{})
	if err != nil {
		return nil, err
	}

	return &State{
		defaultState: st,
		storeFactory: storeFactory,
	}, nil
}

func NewEtcdPersistentState(ctx context.Context, params *config.Params, logger *zap.Logger) (*PersistentState, error) {
	return newEtcdPersistentState(ctx, params, nil, nil, logger)
}

func GetEmbeddedEtcdClientWithServer(params *config.EtcdParams, logger *zap.Logger) (EtcdState, error) {
	return getEmbeddedEtcdState(params, logger)
}

// EmbeddedEtcdServer returns the embedded etcd server of the state.
func EmbeddedEtcdServer(st EtcdState) *embed.Etcd {
	return st.(*embeddedEtcd).embeddedServer //nolint:errcheck,forcetypeassert
}

// CheckForKindAccess exposes checkForKindAccess for tests.
func CheckForKindAccess(ctx context.Context, st state.State, verb state.Verb, kind resource.Kind, labelTerms []resource.LabelTerm) error {
	return checkForKindAccess(ctx, st, verb, kind, labelTerms)
}

// AuthorizationValidationOptions exposes authorizationValidationOptions for tests.
func AuthorizationValidationOptions(st state.State) []validated.StateOption {
	return authorizationValidationOptions(st)
}

// NewCachedState exposes newCachedState for tests.
func NewCachedState(st state.CoreState, controllerRuntime *cosiruntime.Runtime) state.CoreState {
	return newCachedState(st, controllerRuntime)
}

// NewRuntimeForTest creates a minimal Runtime backed by st for unit tests.
func NewRuntimeForTest(st state.State) *Runtime {
	return &Runtime{state: st}
}

// CheckFieldUpdateAs exposes checkFieldUpdateAs for tests.
func CheckFieldUpdateAs(ctx context.Context, st state.State, subject authz.Subject, updated resource.Resource, refusal error) error {
	return checkFieldUpdateAs(ctx, st, subject, updated, refusal)
}
