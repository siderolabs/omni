// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package migration

import (
	"context"

	"github.com/cosi-project/runtime/pkg/resource"
	"github.com/cosi-project/runtime/pkg/resource/kvutils"
	"github.com/cosi-project/runtime/pkg/state"
)

// changeOwner copies the resource, replaces the metadata of the copy with a new one which has the same labels, annotations,
// finalizers, phase and version, but the given owner, then runs state.Update with the copy.
// It's not possible to update the owner on the resource in the Modify methods.
func changeOwner(ctx context.Context, st state.State, r resource.Resource, owner string) error {
	updated := r.DeepCopy()

	*updated.Metadata() = resource.NewMetadata(r.Metadata().Namespace(), r.Metadata().Type(), r.Metadata().ID(), r.Metadata().Version())

	for _, fin := range *r.Metadata().Finalizers() {
		updated.Metadata().Finalizers().Add(fin)
	}

	updated.Metadata().SetPhase(r.Metadata().Phase())

	updated.Metadata().Labels().Do(func(temp kvutils.TempKV) {
		for key, value := range r.Metadata().Labels().Raw() {
			temp.Set(key, value)
		}
	})

	updated.Metadata().Annotations().Do(func(temp kvutils.TempKV) {
		for key, value := range r.Metadata().Annotations().Raw() {
			temp.Set(key, value)
		}
	})

	if err := updated.Metadata().SetOwner(owner); err != nil {
		return err
	}

	return st.Update(ctx, updated, state.WithUpdateOwner(r.Metadata().Owner()), state.WithExpectedPhaseAny())
}
