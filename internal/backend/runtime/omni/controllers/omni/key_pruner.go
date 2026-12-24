// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package omni

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/cosi-project/runtime/pkg/controller"
	"github.com/cosi-project/runtime/pkg/safe"
	"go.uber.org/zap"

	"github.com/siderolabs/omni/client/pkg/omni/resources/auth"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/helpers"
)

// KeyPrunerController is a controller which periodically prunes expired public keys.
type KeyPrunerController struct {
	interval time.Duration
}

// NewKeyPrunerController initializes a new KeyPrunerController.
func NewKeyPrunerController(interval time.Duration) *KeyPrunerController {
	return &KeyPrunerController{interval: interval}
}

// Name implements controller.Controller interface.
func (*KeyPrunerController) Name() string {
	return "KeyPrunerController"
}

// Inputs implements controller.Controller interface.
func (k *KeyPrunerController) Inputs() []controller.Input {
	// no inputs
	return nil
}

// Outputs implements controller.Controller interface.
func (k *KeyPrunerController) Outputs() []controller.Output {
	return []controller.Output{
		{
			Type: auth.PublicKeyType,
			Kind: controller.OutputShared,
		},
	}
}

// Run implements controller.Controller interface.
func (k *KeyPrunerController) Run(ctx context.Context, runtime controller.Runtime, logger *zap.Logger) error {
	ticker := time.NewTicker(k.interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return nil
		case <-runtime.EventCh():
			logger.Info("running key pruner")

			err := k.run(ctx, runtime, logger)
			if err != nil {
				return fmt.Errorf("error running key pruner: %w", err)
			}
		case <-ticker.C:
			err := k.run(ctx, runtime, logger)
			if err != nil {
				return fmt.Errorf("error running key pruner: %w", err)
			}
		}
	}
}

func (k *KeyPrunerController) run(ctx context.Context, runtime controller.Runtime, logger *zap.Logger) error {
	list, err := safe.ReaderListAll[*auth.PublicKey](ctx, runtime)
	if err != nil {
		return err
	}

	var errs error

	for v := range list.All() {
		md := v.Metadata()

		// The keys owned by the other controllers are managed by them. The keys of the users are owned by this controller,
		// and the keys of the service accounts created by the users have no owner.
		if md.Owner() != "" && md.Owner() != k.Name() {
			continue
		}

		publicKeySpec := v.TypedSpec().Value

		if time.Now().Before(publicKeySpec.Expiration.AsTime()) {
			continue
		}

		logger.Info("removing expired public key", zap.String("id", md.ID()), zap.Time("expiration", publicKeySpec.Expiration.AsTime()))

		// The key may carry finalizers (e.g. from PublicKeyCleanupController) and may have no owner
		// (service account keys are created without an owner), so tear it down using its own owner and destroy
		// it once its finalizers are gone. Keys not yet ready are destroyed on a subsequent run.
		if _, err = helpers.TeardownAndDestroy(ctx, runtime, md, controller.WithOwner(md.Owner())); err != nil {
			errs = errors.Join(errs, fmt.Errorf("failed to remove expired public key %q: %w", md.ID(), err))
		}
	}

	return errs
}
