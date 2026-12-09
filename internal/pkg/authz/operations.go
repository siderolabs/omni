// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package authz

import (
	"github.com/cosi-project/runtime/pkg/resource"

	"github.com/siderolabs/omni/client/pkg/omni/resources/omni"
)

// Operation is an action a role can allow, which is not a verb on a resource group.
type Operation string

// The operations.
const (
	// AuditLog is reading the audit log.
	AuditLog Operation = "audit-log"
	// BreakGlass is getting the configs which connect to the machines and the Kubernetes API of a cluster directly, bypassing Omni.
	BreakGlass Operation = "break-glass"
	// ClusterDiagnostics is collecting the support bundle of a cluster.
	// It is read-only, but Omni collects the bundle with its own access, so read access to the cluster is not enough for it.
	ClusterDiagnostics Operation = "cluster-diagnostics"
	// MachineMaintenance is using the Talos API of a machine which is in no cluster, e.g., to install or upgrade Talos.
	// The Talos API has no roles in maintenance mode, so this operation also covers reading.
	MachineMaintenance Operation = "machine-maintenance"
	// KubernetesAccess is using the Kubernetes API of a cluster through Omni, e.g., with kubectl.
	// The Kubernetes groups of the caller come from the grant which allows it, see Grant.KubernetesGroups.
	KubernetesAccess Operation = "kubernetes-access"
	// TalosUpgrade is changing the Talos version of a cluster, and reading its Cluster resource and the state of its Talos upgrade.
	// It allows an update of the Cluster resource which changes only that version, see fieldOperations.
	// Update access to clusters also allows it, as it allows any update of the Cluster resource.
	TalosUpgrade Operation = "talos-upgrade"
	// KubernetesUpgrade is changing the Kubernetes version of a cluster, running the pre-checks of the upgrade,
	// and reading its Cluster resource and the state of its Kubernetes upgrade.
	// It allows an update of the Cluster resource which changes only that version, see fieldOperations.
	// Update access to clusters also allows it, as it allows any update of the Cluster resource.
	KubernetesUpgrade Operation = "kubernetes-upgrade"
)

// readOnlyOperations are the operations which change nothing, so they stay allowed on a suspended instance.
var readOnlyOperations = []Operation{AuditLog, ClusterDiagnostics}

// fieldOperation is an operation which allows an update of a resource when the update changes only these fields of its spec.
type fieldOperation struct {
	operation Operation
	// fields are top-level fields of the spec, by their name in the proto.
	fields []string
}

// fieldOperations are the operations which allow changing single fields of a resource of a type.
//
// Update access to the group of a type allows any update of its resources. A field operation is narrower:
// it is for a caller without that access, and it allows an update which changes nothing but its fields.
// It never hides a field, reading is always decided for the resource as a whole.
var fieldOperations = map[resource.Type][]fieldOperation{
	omni.ClusterType: {
		{operation: TalosUpgrade, fields: []string{"talos_version"}},
		{operation: KubernetesUpgrade, fields: []string{"kubernetes_version"}},
	},
}

// HasFieldOperations reports whether any operation allows changing single fields of a resource of the type.
func HasFieldOperations(typ resource.Type) bool {
	return len(fieldOperations[typ]) > 0
}

// WritableFields returns the fields of the spec of the target which the operations of the subject allow changing.
//
// It is for an update which CheckResource refused with ErrNoGrant. The caller of this function compares the stored
// and the updated resource, as the access checks of this package do not see the resources themselves.
func WritableFields(subject Subject, target Target) []string {
	var fields []string

	for _, fieldOperation := range fieldOperations[target.Type] {
		if CheckOperation(subject, fieldOperation.operation, target) == nil {
			fields = append(fields, fieldOperation.fields...)
		}
	}

	return fields
}
