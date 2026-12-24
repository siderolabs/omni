// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package validations

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/hashicorp/go-multierror"
	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/siderolabs/omni/client/pkg/omni/resources/omni"
	"github.com/siderolabs/omni/internal/pkg/authz"
)

// validateOmniAPIAccess validates the OmniAPIAccess cluster feature.
func validateOmniAPIAccess(res *omni.Cluster) error {
	access := res.TypedSpec().Value.GetFeatures().GetOmniApiAccess()
	if access == nil {
		return nil
	}

	var multiErr error

	for _, namespace := range access.GetAllowedNamespaces() {
		if errs := validation.IsDNS1123Label(namespace); len(errs) > 0 {
			multiErr = multierror.Append(multiErr, fmt.Errorf("invalid allowed namespace %q: %s", namespace, strings.Join(errs, ", ")))
		}
	}

	allowedRoles := make([]string, 0, len(authz.ClusterServiceAccountRoles()))
	for _, role := range authz.ClusterServiceAccountRoles() {
		allowedRoles = append(allowedRoles, role.Name)
	}

	for _, role := range access.GetAllowedRoles() {
		if !slices.Contains(allowedRoles, role) {
			multiErr = multierror.Append(multiErr, fmt.Errorf("role %q can't be given to the cluster service accounts, allowed roles: %s",
				role, strings.Join(allowedRoles, ", ")))
		}
	}

	if access.GetEnabled() && (len(access.GetAllowedNamespaces()) == 0 || len(access.GetAllowedRoles()) == 0) {
		multiErr = multierror.Append(multiErr, errors.New("the Omni API access needs at least one allowed namespace and one allowed role"))
	}

	if access.GetEnabled() && !omni.IsKubernetesEnabled(res) {
		multiErr = multierror.Append(multiErr, errors.New("the Omni API access can't be enabled for a cluster without Kubernetes"))
	}

	return multiErr
}
