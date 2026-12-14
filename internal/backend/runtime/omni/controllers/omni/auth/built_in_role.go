// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package auth

import (
	"context"

	"github.com/cosi-project/runtime/pkg/controller"
	"github.com/cosi-project/runtime/pkg/safe"
	"go.uber.org/zap"

	authres "github.com/siderolabs/omni/client/pkg/omni/resources/auth"
	"github.com/siderolabs/omni/internal/pkg/authz"
)

// BuiltInRoleController writes the built-in roles as Role resources, so that users can list them together with custom roles.
//
// The controller owns these resources, so users cannot change or delete them.
// The access checks use the built-in roles of the authz package, they do not read these resources.
type BuiltInRoleController struct{}

// NewBuiltInRoleController creates a new BuiltInRoleController.
func NewBuiltInRoleController() *BuiltInRoleController {
	return &BuiltInRoleController{}
}

// Name implements controller.Controller interface.
func (ctrl *BuiltInRoleController) Name() string {
	return "BuiltInRoleController"
}

// Inputs implements controller.Controller interface.
func (ctrl *BuiltInRoleController) Inputs() []controller.Input {
	return nil
}

// Outputs implements controller.Controller interface.
func (ctrl *BuiltInRoleController) Outputs() []controller.Output {
	return []controller.Output{
		{
			Type: authres.RoleType,
			// users create Role resources too
			Kind: controller.OutputShared,
		},
	}
}

// Run implements controller.Controller interface.
func (ctrl *BuiltInRoleController) Run(ctx context.Context, r controller.Runtime, _ *zap.Logger) error {
	// The built-in roles change only between versions of Omni, so writing them once at startup is enough. The controller returns after that.
	select {
	case <-ctx.Done():
		return nil
	case <-r.EventCh():
	}

	r.StartTrackingOutputs()

	for _, builtIn := range authz.Roles() {
		if err := safe.WriterModify(ctx, r, authres.NewRole(builtIn.Name), func(res *authres.Role) error {
			res.TypedSpec().Value = builtIn.Spec()

			return nil
		}); err != nil {
			return err
		}
	}

	// Only this controller can remove a built-in role which an earlier version of Omni wrote.
	return r.CleanupOutputs(ctx, authres.NewRole("").Metadata())
}
