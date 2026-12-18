// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package validations

import (
	"context"
	"errors"
	"fmt"

	"github.com/cosi-project/runtime/pkg/resource"
	"github.com/cosi-project/runtime/pkg/safe"
	"github.com/cosi-project/runtime/pkg/state"
	machineryconfig "github.com/siderolabs/talos/pkg/machinery/config"

	"github.com/siderolabs/omni/client/api/omni/specs"
	"github.com/siderolabs/omni/client/pkg/omni/resources/omni"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/validated"
)

func rotateSecretsValidationOptions(st state.State) []validated.StateOption {
	return []validated.StateOption{
		validated.WithCreateValidations(validated.NewCreateValidationForType(
			func(ctx context.Context, res *omni.RotateTalosCA, _ ...state.CreateOption) error {
				return validateTalosCAPostQuantum(ctx, st, res)
			},
		)),
		validated.WithCreateValidations(validated.NewCreateValidationForType(
			func(ctx context.Context, res *omni.RotateKubernetesCA, _ ...state.CreateOption) error {
				return validateClusterRunsKubernetes(ctx, st, res.Metadata().ID(), "Kubernetes CA rotation")
			},
		)),
		validated.WithCreateValidations(validated.NewCreateValidationForType(
			func(ctx context.Context, res *omni.RotateEtcdCA, _ ...state.CreateOption) error {
				return validateEtcdCARotation(ctx, st, res.Metadata().ID())
			},
		)),
		validated.WithUpdateValidations(validated.NewUpdateValidationForType(
			func(ctx context.Context, _ *omni.RotateTalosCA, newRes *omni.RotateTalosCA, _ ...state.UpdateOption) error {
				if err := validateRotateSecretModify(ctx, st, newRes); err != nil {
					return err
				}

				if newRes.Metadata().Phase() == resource.PhaseTearingDown {
					return nil
				}

				return validateTalosCAPostQuantum(ctx, st, newRes)
			},
		)),
		validated.WithUpdateValidations(validated.NewUpdateValidationForType(
			func(ctx context.Context, _ *omni.RotateKubernetesCA, newRes *omni.RotateKubernetesCA, _ ...state.UpdateOption) error {
				return validateRotateSecretModify(ctx, st, newRes)
			},
		)),
		validated.WithUpdateValidations(validated.NewUpdateValidationForType(
			func(ctx context.Context, _ *omni.RotateEtcdCA, newRes *omni.RotateEtcdCA, _ ...state.UpdateOption) error {
				if err := validateRotateSecretModify(ctx, st, newRes); err != nil {
					return err
				}

				if newRes.Metadata().Phase() == resource.PhaseTearingDown {
					return nil
				}

				return validateEtcdCARotation(ctx, st, newRes.Metadata().ID())
			},
		)),

		validated.WithDestroyValidations(validated.NewDestroyValidationForType(
			func(ctx context.Context, ptr resource.Pointer, existingRes *omni.RotateTalosCA, _ ...state.DestroyOption) error {
				return validateRotateSecretDestroy(ctx, st, existingRes)
			},
		)),
		validated.WithDestroyValidations(validated.NewDestroyValidationForType(
			func(ctx context.Context, ptr resource.Pointer, existingRes *omni.RotateKubernetesCA, _ ...state.DestroyOption) error {
				return validateRotateSecretDestroy(ctx, st, existingRes)
			},
		)),
		validated.WithDestroyValidations(validated.NewDestroyValidationForType(
			func(ctx context.Context, ptr resource.Pointer, existingRes *omni.RotateEtcdCA, _ ...state.DestroyOption) error {
				return validateRotateSecretDestroy(ctx, st, existingRes)
			},
		)),
	}
}

// validateEtcdCARotation refuses the etcd CA rotation for a cluster without etcd, or with a Talos config contract older than 1.15.
//
// Before 1.15 the etcd CA is in the legacy v1alpha1 config, which can't accept a second CA during the rotation.
func validateEtcdCARotation(ctx context.Context, st state.State, clusterID resource.ID) error {
	if err := validateClusterRunsEtcd(ctx, st, clusterID, "etcd CA rotation"); err != nil {
		return err
	}

	contract, err := clusterVersionContract(ctx, st, clusterID)
	if err != nil {
		return err
	}

	if contract == "" {
		return errors.New("etcd CA rotation is not possible until the Talos config contract of the cluster is known")
	}

	versionContract, err := machineryconfig.ParseContractFromVersion(contract)
	if err != nil {
		return fmt.Errorf("failed to parse Talos config contract: %w", err)
	}

	if !versionContract.EtcdMultidocConfig() {
		return fmt.Errorf("etcd CA rotation requires the Talos config contract 1.15 or newer, the cluster is on %s", contract)
	}

	return nil
}

func validateTalosCAPostQuantum(ctx context.Context, st state.State, res *omni.RotateTalosCA) error {
	keyType := res.TypedSpec().Value.KeyType
	if keyType == specs.RotateTalosCASpec_CLASSIC {
		return nil
	}

	cluster, err := safe.ReaderGetByID[*omni.Cluster](ctx, st, res.Metadata().ID())
	if err != nil {
		if !state.IsNotFoundError(err) {
			return err
		}

		if keyType == specs.RotateTalosCASpec_POST_QUANTUM {
			return fmt.Errorf("post-quantum Talos CA rotation requires the cluster %q to exist", res.Metadata().ID())
		}

		return nil
	}

	if keyType == specs.RotateTalosCASpec_DEFAULT && !cluster.TypedSpec().Value.GetSecretsOptions().GetTalosCaPostQuantum() {
		return nil
	}

	return validateTalosCAPostQuantumSupport(ctx, st, cluster)
}

// validateTalosCAPostQuantumSupport refuses a post-quantum Talos CA below Talos 1.15, or while a Talos upgrade is in progress,
// as its rollback would put machines without ML-DSA support on the CA.
func validateTalosCAPostQuantumSupport(ctx context.Context, st state.State, cluster *omni.Cluster) error {
	versionContract, err := machineryconfig.ParseContractFromVersion(cluster.TypedSpec().Value.GetTalosVersion())
	if err != nil {
		return fmt.Errorf("failed to parse the Talos version of the cluster: %w", err)
	}

	if !versionContract.PQCSupported() {
		return fmt.Errorf("a post-quantum Talos CA requires Talos 1.15 or newer, the cluster is on %s", cluster.TypedSpec().Value.GetTalosVersion())
	}

	inProgress, err := talosUpgradeInProgress(ctx, st, cluster)
	if err != nil {
		return err
	}

	if inProgress {
		return errors.New("a post-quantum Talos CA is not possible while a Talos upgrade is in progress")
	}

	return nil
}

func validateRotateSecretModify(ctx context.Context, st state.State, res resource.Resource) error {
	if res.Metadata().Phase() == resource.PhaseTearingDown {
		return nil
	}

	rotationStatus, err := safe.ReaderGetByID[*omni.ClusterSecretsRotationStatus](ctx, st, res.Metadata().ID())
	if err != nil {
		if state.IsNotFoundError(err) {
			return nil
		}

		return err
	}

	if rotationStatus.TypedSpec().Value.Phase != specs.SecretRotationSpec_OK {
		return fmt.Errorf("cannot modify the %s %q while a secret rotation is in progress", res.Metadata().Type(), res.Metadata().ID())
	}

	return nil
}

func validateRotateSecretDestroy(ctx context.Context, st state.State, res resource.Resource) error {
	if res == nil {
		return nil
	}

	rotationStatus, err := safe.ReaderGetByID[*omni.ClusterSecretsRotationStatus](ctx, st, res.Metadata().ID())
	if err != nil {
		if state.IsNotFoundError(err) {
			return nil
		}

		return err
	}

	if rotationStatus.TypedSpec().Value.Phase != specs.SecretRotationSpec_OK {
		return fmt.Errorf("cannot delete the %s %q while a secret rotation is in progress", res.Metadata().Type(), res.Metadata().ID())
	}

	return nil
}
