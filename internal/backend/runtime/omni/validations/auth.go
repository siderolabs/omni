// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package validations

import (
	"context"
	"errors"
	"fmt"
	"net/mail"
	"strings"
	"unicode"

	"github.com/cosi-project/runtime/pkg/resource"
	"github.com/cosi-project/runtime/pkg/safe"
	"github.com/cosi-project/runtime/pkg/state"
	"github.com/hashicorp/go-multierror"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/siderolabs/omni/client/pkg/access/role"
	"github.com/siderolabs/omni/client/pkg/cosi/labels"
	authres "github.com/siderolabs/omni/client/pkg/omni/resources/auth"
	"github.com/siderolabs/omni/client/pkg/omni/resources/omni"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/validated"
	"github.com/siderolabs/omni/internal/pkg/auth"
	"github.com/siderolabs/omni/internal/pkg/auth/accesspolicy"
	"github.com/siderolabs/omni/internal/pkg/authz"
	"github.com/siderolabs/omni/internal/pkg/authz/grants"
	"github.com/siderolabs/omni/internal/pkg/config"
	"github.com/siderolabs/omni/internal/pkg/dnslabel"
)

// accessPolicyValidationOptions returns the validation options for the access policy resource.
func accessPolicyValidationOptions() []validated.StateOption {
	return []validated.StateOption{
		validated.WithCreateValidations(validated.NewCreateValidationForType(func(_ context.Context, res *authres.AccessPolicy, _ ...state.CreateOption) error {
			return accesspolicy.Validate(res)
		})),
		validated.WithUpdateValidations(validated.NewUpdateValidationForType(func(_ context.Context, _ *authres.AccessPolicy, newRes *authres.AccessPolicy, _ ...state.UpdateOption) error {
			return accesspolicy.Validate(newRes)
		})),
	}
}

// roleResourceValidationOptions returns the validation options for the Role resource.
//
// They check the name and the rules of a custom Role, and reject an update or a destroy of a built-in Role.
// A built-in Role is written by its controller, bypassing them.
func roleResourceValidationOptions() []validated.StateOption {
	validate := func(res *authres.Role) error {
		_, err := authz.RoleFromSpec(res.Metadata().ID(), res.TypedSpec().Value)

		return err
	}

	// If a Role does not have the custom prefix, it is a built-in Role of Omni (e.g., reader, operator).
	checkNotBuiltIn := func(id resource.ID) error {
		if !strings.HasPrefix(id, authz.CustomRolePrefix) {
			return status.Errorf(codes.PermissionDenied, "a role without the %q prefix is built-in and cannot be changed or deleted", authz.CustomRolePrefix)
		}

		return nil
	}

	return []validated.StateOption{
		validated.WithCreateValidations(validated.NewCreateValidationForType(func(_ context.Context, res *authres.Role, _ ...state.CreateOption) error {
			name, ok := strings.CutPrefix(res.Metadata().ID(), authz.CustomRolePrefix)
			if !ok {
				return fmt.Errorf("the name of a role must start with %q", authz.CustomRolePrefix)
			}

			if err := dnslabel.Validate(name); err != nil {
				return fmt.Errorf("invalid role name after %q: %w", authz.CustomRolePrefix, err)
			}

			return validate(res)
		})),
		validated.WithUpdateValidations(validated.NewUpdateValidationForType(func(_ context.Context, _ *authres.Role, newRes *authres.Role, _ ...state.UpdateOption) error {
			if err := checkNotBuiltIn(newRes.Metadata().ID()); err != nil {
				return err
			}

			return validate(newRes)
		})),
		validated.WithDestroyValidations(validated.NewDestroyValidationForType(func(_ context.Context, ptr resource.Pointer, _ *authres.Role, _ ...state.DestroyOption) error {
			return checkNotBuiltIn(ptr.ID())
		})),
	}
}

// roleBindingValidationOptions returns the validation options for the RoleBinding resource.
//
// It does not check whether the referenced role exists: a binding to a missing role grants nothing.
func roleBindingValidationOptions() []validated.StateOption {
	return []validated.StateOption{
		validated.WithCreateValidations(validated.NewCreateValidationForType(func(_ context.Context, res *authres.RoleBinding, _ ...state.CreateOption) error {
			return authz.ValidateRoleBinding(res.Metadata().ID(), res.TypedSpec().Value)
		})),
		validated.WithUpdateValidations(validated.NewUpdateValidationForType(func(_ context.Context, _ *authres.RoleBinding, newRes *authres.RoleBinding, _ ...state.UpdateOption) error {
			return authz.ValidateRoleBinding(newRes.Metadata().ID(), newRes.TypedSpec().Value)
		})),
	}
}

// ownAccessValidationOptions returns the validation options which refuse a write to a RoleBinding or to a custom Role
// when the write would remove the caller's own access to manage access control.
func ownAccessValidationOptions(st state.State) []validated.StateOption {
	return []validated.StateOption{
		validated.WithUpdateValidations(
			validated.NewUpdateValidationForType(func(ctx context.Context, _ *authres.RoleBinding, newRes *authres.RoleBinding, _ ...state.UpdateOption) error {
				return grants.CheckRoleBindingWrite(ctx, st, newRes.Metadata().ID(), newRes)
			}),
			validated.NewUpdateValidationForType(func(ctx context.Context, _ *authres.Role, newRes *authres.Role, _ ...state.UpdateOption) error {
				return grants.CheckRoleWrite(ctx, st, newRes.Metadata().ID(), newRes)
			}),
		),
		validated.WithDestroyValidations(
			validated.NewDestroyValidationForType(func(ctx context.Context, ptr resource.Pointer, _ *authres.RoleBinding, _ ...state.DestroyOption) error {
				return grants.CheckRoleBindingWrite(ctx, st, ptr.ID(), nil)
			}),
			validated.NewDestroyValidationForType(func(ctx context.Context, ptr resource.Pointer, _ *authres.Role, _ ...state.DestroyOption) error {
				return grants.CheckRoleWrite(ctx, st, ptr.ID(), nil)
			}),
		),
	}
}

// roleValidationOptions returns the validation options for the user and public key resources, ensuring that their roles are valid.
//
// The InfraProvider role belongs to infra provider service accounts only and never changes after creation.
func roleValidationOptions() []validated.StateOption {
	validateRole := func(roleStr string) error {
		_, err := role.Parse(roleStr)

		return err
	}

	validateRoleChange := func(oldRole, newRole string) error {
		if err := validateRole(newRole); err != nil {
			return err
		}

		if oldRole != newRole && (oldRole == string(role.InfraProvider) || newRole == string(role.InfraProvider)) {
			return fmt.Errorf("the infra provider role cannot be assigned to or removed from an existing identity")
		}

		return nil
	}

	return []validated.StateOption{
		validated.WithCreateValidations(validated.NewCreateValidationForType(func(_ context.Context, res *authres.User, _ ...state.CreateOption) error {
			if err := validateRole(res.TypedSpec().Value.GetRole()); err != nil {
				return err
			}

			_, isInfraProvider := res.Metadata().Labels().Get(authres.LabelInfraProvider)
			if res.TypedSpec().Value.GetRole() == string(role.InfraProvider) && !isInfraProvider {
				return fmt.Errorf("the infra provider role can only be assigned to infra provider service accounts")
			}

			return nil
		})),
		validated.WithUpdateValidations(validated.NewUpdateValidationForType(func(_ context.Context, oldRes *authres.User, newRes *authres.User, _ ...state.UpdateOption) error {
			return validateRoleChange(oldRes.TypedSpec().Value.GetRole(), newRes.TypedSpec().Value.GetRole())
		})),
	}
}

func hasUppercaseLetters(s string) bool {
	for _, r := range s {
		if unicode.IsUpper(r) && unicode.IsLetter(r) {
			return true
		}
	}

	return false
}

func identityValidationOptions(samlConfig config.SAML) []validated.StateOption {
	return []validated.StateOption{
		validated.WithCreateValidations(validated.NewCreateValidationForType(func(_ context.Context, res *authres.Identity, _ ...state.CreateOption) error {
			var errs error

			if hasUppercaseLetters(res.Metadata().ID()) {
				errs = multierror.Append(errs, errors.New("must be lowercase"))
			}

			// allow non-email identities for service accounts and for users coming from the SAML provider
			_, isServiceAccount := res.Metadata().Labels().Get(authres.LabelIdentityTypeServiceAccount)
			if samlConfig.GetEnabled() || isServiceAccount {
				return errs
			}

			if _, err := mail.ParseAddress(res.Metadata().ID()); err != nil {
				errs = multierror.Append(errs, fmt.Errorf("not a valid email address: %s", res.Metadata().ID()))
			}

			return errs
		})),
	}
}

func accountLimitsValidationOptions(st state.State, limits config.AuthLimits) []validated.StateOption {
	return []validated.StateOption{
		validated.WithCreateValidations(validated.NewCreateValidationForType(func(ctx context.Context, res *authres.Identity, _ ...state.CreateOption) error {
			_, isServiceAccount := res.Metadata().Labels().Get(authres.LabelIdentityTypeServiceAccount)

			if isServiceAccount {
				maxServiceAccounts := limits.GetMaxServiceAccounts()
				if maxServiceAccounts == 0 {
					return nil
				}

				existing, err := safe.StateListAll[*authres.Identity](
					ctx, st,
					state.WithLabelQuery(
						resource.LabelExists(authres.LabelIdentityTypeServiceAccount),
						// the service accounts of the cluster workloads are not created by the users
						resource.LabelExists(omni.LabelClusterServiceAccount, resource.NotMatches),
					),
				)
				if err != nil {
					return fmt.Errorf("failed to list service accounts: %w", err)
				}

				if uint32(existing.Len()) >= maxServiceAccounts {
					return fmt.Errorf("maximum number of service accounts (%d) reached", maxServiceAccounts)
				}

				return nil
			}

			maxUsers := limits.GetMaxUsers()
			if maxUsers == 0 {
				return nil
			}

			existing, err := safe.StateListAll[*authres.Identity](
				ctx, st,
				state.WithLabelQuery(resource.LabelExists(authres.LabelIdentityTypeServiceAccount, resource.NotMatches)),
			)
			if err != nil {
				return fmt.Errorf("failed to list users: %w", err)
			}

			if uint32(existing.Len()) >= maxUsers {
				return fmt.Errorf("maximum number of users (%d) reached", maxUsers)
			}

			return nil
		})),
	}
}

func identityLabelRuleValidationOptions() []validated.StateOption {
	validate := func(res *authres.IdentityLabelRule) error {
		var multiErr error

		parsedRole, err := role.Parse(res.TypedSpec().Value.AssignRole)
		if err != nil {
			multiErr = multierror.Append(multiErr, err)
		} else if !auth.RoleAssignableByPolicy(parsedRole) {
			multiErr = multierror.Append(multiErr, fmt.Errorf("role %q cannot be assigned by an identity label rule", parsedRole))
		}

		if _, err := labels.ParseSelectors(res.TypedSpec().Value.GetMatchLabels()); err != nil {
			multiErr = multierror.Append(multiErr, fmt.Errorf("invalid match labels: %w", err))
		}

		return multiErr
	}

	return []validated.StateOption{
		validated.WithCreateValidations(validated.NewCreateValidationForType(func(_ context.Context, res *authres.IdentityLabelRule, _ ...state.CreateOption) error {
			return validate(res)
		})),
		validated.WithUpdateValidations(validated.NewUpdateValidationForType(func(_ context.Context, _ *authres.IdentityLabelRule, newRes *authres.IdentityLabelRule, _ ...state.UpdateOption) error {
			return validate(newRes)
		})),
	}
}
