// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package authz

import (
	"maps"
	"slices"

	"github.com/cosi-project/runtime/pkg/resource"
)

// ResourceGroups and Operations are the resource groups and the operations which a role can refer to.
var (
	ResourceGroups = resourceGroups
	Operations     = operations
)

// ResourceTypeNames returns the resource types which are in the table of resource types.
func ResourceTypeNames() []resource.Type {
	return slices.Collect(maps.Keys(resourceTypes))
}

// FieldsOfOperations returns the fields of a resource of the type which an operation allows changing, by operation.
func FieldsOfOperations(typ resource.Type) map[Operation][]string {
	fields := map[Operation][]string{}

	for _, fieldOperation := range fieldOperations[typ] {
		fields[fieldOperation.operation] = fieldOperation.fields
	}

	return fields
}
