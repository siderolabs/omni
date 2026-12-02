// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package validated_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/cosi-project/runtime/pkg/resource"
	"github.com/cosi-project/runtime/pkg/safe"
	"github.com/cosi-project/runtime/pkg/state"
	"github.com/cosi-project/runtime/pkg/state/impl/inmem"
	"github.com/hashicorp/go-multierror"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/siderolabs/omni/client/pkg/omni/resources/omni"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/validated"
)

func TestValidations(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()

	innerSt := state.WrapCore(inmem.NewState())

	testMgmtAddress := "test-mgmt-address"
	testTalosVersion := "test-talos-version"

	st := validated.NewState(
		innerSt,
		validated.WithCreateValidations(
			// generic create validator
			func(_ context.Context, res resource.Resource, _ ...state.CreateOption) error {
				val, _ := res.Metadata().Labels().Get("foo")

				if val != "bar" {
					return errors.New("expected label foo to be bar")
				}

				return nil
			},

			// type-specific create validator 1
			validated.NewCreateValidationForType(func(_ context.Context, res *omni.Cluster, _ ...state.CreateOption) error {
				if res.TypedSpec().Value.TalosVersion != testTalosVersion {
					return fmt.Errorf("expected talos version to be %s", testTalosVersion)
				}

				return nil
			}),

			// type-specific create validator 2
			validated.NewCreateValidationForType(func(_ context.Context, res *omni.Machine, _ ...state.CreateOption) error {
				if res.TypedSpec().Value.ManagementAddress != testMgmtAddress {
					return fmt.Errorf("expected management address to be %s", testMgmtAddress)
				}

				return nil
			}),
		),
		validated.WithUpdateValidations(
			// generic update validator
			func(_ context.Context, existingRes resource.Resource, newRes resource.Resource, _ ...state.UpdateOption) error {
				if newRes.Metadata().Labels().Len() != existingRes.Metadata().Labels().Len()+1 {
					return errors.New("every update should add a new label")
				}

				return nil
			},
			// type-specific update validator 1
			validated.NewUpdateValidationForType(func(_ context.Context, _ *omni.Cluster, newRes *omni.Cluster, option ...state.UpdateOption) error {
				var errs error

				if newRes.TypedSpec().Value.TalosVersion != "test-update" {
					errs = multierror.Append(errs, errors.New("expected talos version to be test-update"))
				}

				var opts state.UpdateOptions

				for _, opt := range option {
					opt(&opts)
				}

				if opts.ExpectedPhase == nil || *opts.ExpectedPhase != resource.PhaseRunning {
					errs = multierror.Append(errs, errors.New("expected ExpectedPhase to be PhaseRunning"))
				}

				return errs
			}),
		),
		validated.WithDestroyValidations(
			// generic destroy validator
			func(_ context.Context, _ resource.Pointer, existingRes resource.Resource, _ ...state.DestroyOption) error {
				if _, exists := existingRes.Metadata().Labels().Get("foo3"); !exists {
					return errors.New("cannot delete a resource without label foo3")
				}

				return nil
			},
			// type-specific destroy validator 1
			validated.NewDestroyValidationForType(func(_ context.Context, _ resource.Pointer, existingRes *omni.Machine, _ ...state.DestroyOption) error {
				if existingRes.TypedSpec().Value.ManagementAddress == testMgmtAddress {
					return fmt.Errorf("cannot delete a machine with management address %s", testMgmtAddress)
				}

				return nil
			}),
		),
	)

	// prepare resources
	cluster := omni.NewCluster("something")
	machine := omni.NewMachine("something")
	machine.Metadata().Labels().Set("foo", "bar")

	// try to create cluster
	err := st.Create(ctx, cluster)
	assert.True(t, validated.IsValidationError(err))
	assert.ErrorContains(t, err, "expected label foo to be bar")
	assert.ErrorContains(t, err, "expected talos version to be test")
	assert.NotContains(t, err.Error(), "expected management address to be test")

	// meet one of the creation requirements but not all and try again
	cluster.Metadata().Labels().Set("foo", "bar")
	err = st.Create(ctx, cluster)
	assert.True(t, validated.IsValidationError(err))
	assert.NotContains(t, err.Error(), "expected label foo to be bar")

	// meet remaining creation requirements and try again
	cluster.TypedSpec().Value.TalosVersion = testTalosVersion
	assert.NoError(t, st.Create(ctx, cluster))

	// try to create machine
	err = st.Create(ctx, machine)
	assert.True(t, validated.IsValidationError(err))
	assert.ErrorContains(t, err, "expected management address to be test")

	// meet all creation requirements and try again
	machine.TypedSpec().Value.ManagementAddress = testMgmtAddress
	err = st.Create(ctx, machine)
	assert.NoError(t, err)

	// try to update cluster
	err = st.Update(ctx, cluster)
	assert.True(t, validated.IsValidationError(err))
	assert.ErrorContains(t, err, "every update should add a new label")
	assert.ErrorContains(t, err, "expected talos version to be test")
	assert.ErrorContains(t, err, "expected ExpectedPhase to be PhaseRunning")

	// meet all update requirements and try again
	cluster.Metadata().Labels().Set("foo1", "bar")

	cluster.TypedSpec().Value.TalosVersion = "test-update"

	assert.NoError(t, st.Update(ctx, cluster, state.WithExpectedPhase(resource.PhaseRunning)))

	// try to update machine one more time
	cluster.TypedSpec().Value.KubernetesVersion = "foobar"

	err = st.Update(ctx, cluster, state.WithExpectedPhase(resource.PhaseRunning))
	assert.True(t, validated.IsValidationError(err))
	assert.ErrorContains(t, err, "every update should add a new label")

	// meet all update requirements and try again
	cluster.Metadata().Labels().Set("foo2", "bar")
	assert.NoError(t, st.Update(ctx, cluster, state.WithExpectedPhase(resource.PhaseRunning)))

	// try to destroy cluster
	err = st.Destroy(ctx, cluster.Metadata())
	assert.True(t, validated.IsValidationError(err))
	assert.ErrorContains(t, err, "cannot delete a resource without label foo3")

	// meet the delete conditions
	cluster.Metadata().Labels().Set("foo3", "bar")
	assert.NoError(t, st.Update(ctx, cluster, state.WithExpectedPhase(resource.PhaseRunning)))

	// try to destroy cluster again
	assert.NoError(t, st.Destroy(ctx, cluster.Metadata()))

	// try to destroy machine
	err = st.Destroy(ctx, machine.Metadata())
	assert.True(t, validated.IsValidationError(err))
	assert.ErrorContains(t, err, "cannot delete a machine with management address test")

	// meet the delete conditions
	machine.Metadata().Labels().Set("foo3", "bar")

	machine.TypedSpec().Value.ManagementAddress = "test2"

	assert.NoError(t, st.Update(ctx, machine, state.WithExpectedPhase(resource.PhaseRunning)))

	// try to destroy machine again
	assert.NoError(t, st.Destroy(ctx, machine.Metadata()))

	// ensure that both resources are destroyed
	_, err = innerSt.Get(ctx, cluster.Metadata())
	assert.True(t, state.IsNotFoundError(err))

	_, err = innerSt.Get(ctx, machine.Metadata())
	assert.True(t, state.IsNotFoundError(err))
}

func TestTeardownDestroyValidations(t *testing.T) {
	innerSt := state.WrapCore(inmem.NewState())
	st := state.WrapCore(
		validated.NewState(
			innerSt,
			validated.WithUpdateValidations(func(context.Context, resource.Resource, resource.Resource, ...state.UpdateOption) error {
				return errors.New("update")
			}), validated.WithDestroyValidations(func(_ context.Context, _ resource.Pointer, _ resource.Resource, option ...state.DestroyOption) error {
				opts := state.DestroyOptions{}

				for _, opt := range option {
					opt(&opts)
				}

				return errors.New("destroy by " + opts.Owner)
			}),
		),
	)

	res := omni.NewCluster("something")

	require.NoError(t, st.Create(t.Context(), res))

	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	t.Cleanup(cancel)

	_, err := safe.StateUpdateWithConflicts(ctx, st, res.Metadata(), func(res *omni.Cluster) error {
		res.TypedSpec().Value.TalosVersion = "1234"

		return nil
	})
	require.EqualError(t, err, "failed to validate: 1 error occurred:\n\t* update\n\n")

	const teardownOwner = "foobar-controller"

	// Teardown takes the fast path through validated.State and runs only the
	// destroy validations, not the Update validations.
	_, err = st.Teardown(ctx, res.Metadata(), state.WithTeardownOwner(teardownOwner))
	require.EqualError(t, err, fmt.Sprintf("failed to validate: 1 error occurred:\n\t* destroy by %s\n\n", teardownOwner))
}

func TestTeardownAndDestroyValidations(t *testing.T) {
	innerSt := state.WrapCore(inmem.NewState())
	st := state.WrapCore(
		validated.NewState(
			innerSt,
			validated.WithUpdateValidations(func(context.Context, resource.Resource, resource.Resource, ...state.UpdateOption) error {
				return errors.New("update")
			}), validated.WithDestroyValidations(func(_ context.Context, _ resource.Pointer, _ resource.Resource, option ...state.DestroyOption) error {
				opts := state.DestroyOptions{}

				for _, opt := range option {
					opt(&opts)
				}

				return errors.New("destroy by " + opts.Owner)
			}),
		),
	)

	res := omni.NewCluster("something")

	require.NoError(t, st.Create(t.Context(), res))

	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	t.Cleanup(cancel)

	const owner = "foobar-controller"

	// TeardownAndDestroy takes the fast path through validated.State and runs
	// only the destroy validations, not the Update validations.
	err := st.TeardownAndDestroy(ctx, res.Metadata(), state.WithTeardownAndDestroyOwner(owner))
	require.EqualError(t, err, fmt.Sprintf("failed to validate: 1 error occurred:\n\t* destroy by %s\n\n", owner))
}

func TestRefusalShortCircuitsValidations(t *testing.T) {
	t.Parallel()

	for _, code := range []codes.Code{codes.PermissionDenied, codes.Unauthenticated} {
		t.Run(code.String(), func(t *testing.T) {
			t.Parallel()

			testMethodRefusalShortCircuits(t, code)
			testTearingDownUpdateRefusalShortCircuits(t, code)
		})
	}
}

func testMethodRefusalShortCircuits(t *testing.T, code codes.Code) {
	t.Helper()

	refusalErr := status.Error(code, "refused")
	unexpectedErr := errors.New("downstream validation ran")
	res := omni.NewCluster("test")

	cases := []struct {
		opts func(first, second func() error) []validated.StateOption
		call func(context.Context, state.State) error
		name string
	}{
		{
			name: "Get",
			opts: func(first, second func() error) []validated.StateOption {
				return []validated.StateOption{validated.WithGetValidations(
					func(context.Context, resource.Pointer, resource.Resource, ...state.GetOption) error { return first() },
					func(context.Context, resource.Pointer, resource.Resource, ...state.GetOption) error { return second() },
				)}
			},
			call: func(ctx context.Context, st state.State) error {
				_, err := st.Get(ctx, res.Metadata())

				return err
			},
		},
		{
			name: "List",
			opts: func(first, second func() error) []validated.StateOption {
				return []validated.StateOption{validated.WithListValidations(
					func(context.Context, resource.Kind, ...state.ListOption) error { return first() },
					func(context.Context, resource.Kind, ...state.ListOption) error { return second() },
				)}
			},
			call: func(ctx context.Context, st state.State) error {
				_, err := st.List(ctx, res.Metadata())

				return err
			},
		},
		{
			name: "Create",
			opts: func(first, second func() error) []validated.StateOption {
				return []validated.StateOption{validated.WithCreateValidations(
					func(context.Context, resource.Resource, ...state.CreateOption) error { return first() },
					func(context.Context, resource.Resource, ...state.CreateOption) error { return second() },
				)}
			},
			call: func(ctx context.Context, st state.State) error {
				return st.Create(ctx, res)
			},
		},
		{
			name: "Update",
			opts: func(first, second func() error) []validated.StateOption {
				return []validated.StateOption{validated.WithUpdateValidations(
					func(context.Context, resource.Resource, resource.Resource, ...state.UpdateOption) error {
						return first()
					},
					func(context.Context, resource.Resource, resource.Resource, ...state.UpdateOption) error {
						return second()
					},
				)}
			},
			call: func(ctx context.Context, st state.State) error {
				return st.Update(ctx, res)
			},
		},
		{
			name: "Destroy",
			opts: func(first, second func() error) []validated.StateOption {
				return []validated.StateOption{validated.WithDestroyValidations(
					func(context.Context, resource.Pointer, resource.Resource, ...state.DestroyOption) error {
						return first()
					},
					func(context.Context, resource.Pointer, resource.Resource, ...state.DestroyOption) error {
						return second()
					},
				)}
			},
			call: func(ctx context.Context, st state.State) error {
				return st.Destroy(ctx, res.Metadata())
			},
		},
		{
			name: "Teardown",
			opts: func(first, second func() error) []validated.StateOption {
				return []validated.StateOption{validated.WithDestroyValidations(
					func(context.Context, resource.Pointer, resource.Resource, ...state.DestroyOption) error {
						return first()
					},
					func(context.Context, resource.Pointer, resource.Resource, ...state.DestroyOption) error {
						return second()
					},
				)}
			},
			call: func(ctx context.Context, st state.State) error {
				_, err := st.Teardown(ctx, res.Metadata())

				return err
			},
		},
		{
			name: "TeardownAndDestroy",
			opts: func(first, second func() error) []validated.StateOption {
				return []validated.StateOption{validated.WithDestroyValidations(
					func(context.Context, resource.Pointer, resource.Resource, ...state.DestroyOption) error {
						return first()
					},
					func(context.Context, resource.Pointer, resource.Resource, ...state.DestroyOption) error {
						return second()
					},
				)}
			},
			call: func(ctx context.Context, st state.State) error {
				return st.TeardownAndDestroy(ctx, res.Metadata())
			},
		},
		{
			name: "Watch",
			opts: func(first, second func() error) []validated.StateOption {
				return []validated.StateOption{validated.WithWatchValidations(
					func(context.Context, resource.Pointer, ...state.WatchOption) error { return first() },
					func(context.Context, resource.Pointer, ...state.WatchOption) error { return second() },
				)}
			},
			call: func(ctx context.Context, st state.State) error {
				return st.Watch(ctx, res.Metadata(), make(chan state.Event))
			},
		},
		{
			name: "WatchKind",
			opts: func(first, second func() error) []validated.StateOption {
				return []validated.StateOption{validated.WithWatchKindValidations(
					func(context.Context, resource.Kind, ...state.WatchKindOption) error { return first() },
					func(context.Context, resource.Kind, ...state.WatchKindOption) error { return second() },
				)}
			},
			call: func(ctx context.Context, st state.State) error {
				return st.WatchKind(ctx, res.Metadata(), make(chan state.Event))
			},
		},
		{
			name: "WatchKindAggregated",
			opts: func(first, second func() error) []validated.StateOption {
				return []validated.StateOption{validated.WithWatchKindValidations(
					func(context.Context, resource.Kind, ...state.WatchKindOption) error { return first() },
					func(context.Context, resource.Kind, ...state.WatchKindOption) error { return second() },
				)}
			},
			call: func(ctx context.Context, st state.State) error {
				return st.WatchKindAggregated(ctx, res.Metadata(), make(chan []state.Event))
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			downstreamCalled := false
			first := func() error { return refusalErr }
			second := func() error {
				downstreamCalled = true

				return unexpectedErr
			}

			st := state.WrapCore(validated.NewState(inmem.NewState(), tc.opts(first, second)...))
			err := tc.call(t.Context(), st)
			require.Equal(t, code, status.Code(err))
			assert.False(t, downstreamCalled)
		})
	}
}

func testTearingDownUpdateRefusalShortCircuits(t *testing.T, code codes.Code) {
	t.Helper()

	refusalErr := status.Error(code, "refused")
	unexpectedErr := errors.New("downstream validation ran")
	tearingDown := omni.NewCluster("tearing-down")
	tearingDown.Metadata().SetPhase(resource.PhaseTearingDown)

	t.Run("Update tearing down skips destroy validations", func(t *testing.T) {
		t.Parallel()

		downstreamUpdateCalled := false
		downstreamDestroyCalled := false

		st := state.WrapCore(validated.NewState(
			inmem.NewState(),
			validated.WithUpdateValidations(
				func(context.Context, resource.Resource, resource.Resource, ...state.UpdateOption) error {
					return refusalErr
				},
				func(context.Context, resource.Resource, resource.Resource, ...state.UpdateOption) error {
					downstreamUpdateCalled = true

					return unexpectedErr
				},
			),
			validated.WithDestroyValidations(
				func(context.Context, resource.Pointer, resource.Resource, ...state.DestroyOption) error {
					downstreamDestroyCalled = true

					return unexpectedErr
				},
			),
		))

		err := st.Update(t.Context(), tearingDown)
		require.Equal(t, code, status.Code(err))
		assert.False(t, downstreamUpdateCalled)
		assert.False(t, downstreamDestroyCalled)
	})

	t.Run("Update tearing down destroy refusal after update error", func(t *testing.T) {
		t.Parallel()

		downstreamDestroyCalled := false

		st := state.WrapCore(validated.NewState(
			inmem.NewState(),
			validated.WithUpdateValidations(
				func(context.Context, resource.Resource, resource.Resource, ...state.UpdateOption) error {
					return errors.New("non-refusal update error")
				},
			),
			validated.WithDestroyValidations(
				func(context.Context, resource.Pointer, resource.Resource, ...state.DestroyOption) error {
					return refusalErr
				},
				func(context.Context, resource.Pointer, resource.Resource, ...state.DestroyOption) error {
					downstreamDestroyCalled = true

					return unexpectedErr
				},
			),
		))

		err := st.Update(t.Context(), tearingDown)
		require.Equal(t, code, status.Code(err))
		assert.NotContains(t, err.Error(), "non-refusal update error")
		assert.False(t, downstreamDestroyCalled)
	})
}

func TestNonRefusalValidationErrorsAccumulate(t *testing.T) {
	t.Parallel()

	tearingDown := omni.NewCluster("tearing-down")
	tearingDown.Metadata().SetPhase(resource.PhaseTearingDown)

	st := state.WrapCore(validated.NewState(
		inmem.NewState(),
		validated.WithUpdateValidations(
			func(context.Context, resource.Resource, resource.Resource, ...state.UpdateOption) error {
				return status.Error(codes.InvalidArgument, "first invalid")
			},
			func(context.Context, resource.Resource, resource.Resource, ...state.UpdateOption) error {
				return errors.New("second invalid")
			},
		),
		validated.WithDestroyValidations(
			func(context.Context, resource.Pointer, resource.Resource, ...state.DestroyOption) error {
				return errors.New("third destroy error")
			},
		),
	))

	err := st.Update(t.Context(), tearingDown)
	require.Error(t, err)
	assert.True(t, validated.IsValidationError(err))
	assert.Equal(t, codes.InvalidArgument, status.Code(err))
	assert.ErrorContains(t, err, "3 errors occurred:")
	assert.ErrorContains(t, err, "first invalid")
	assert.ErrorContains(t, err, "second invalid")
	assert.ErrorContains(t, err, "third destroy error")
}
