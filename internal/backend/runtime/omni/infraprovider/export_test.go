// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package infraprovider

import (
	"github.com/cosi-project/runtime/pkg/resource"
	"github.com/cosi-project/runtime/pkg/state"

	"github.com/siderolabs/omni/internal/pkg/authz"
)

// UserAccessGroup exposes userAccessGroup for tests.
func UserAccessGroup(ns resource.Namespace, resType resource.Type, verb state.Verb) (authz.ResourceGroup, bool) {
	return userAccessGroup(ns, resType, verb)
}
