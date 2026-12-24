// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package authz

import (
	"slices"

	"github.com/siderolabs/omni/client/pkg/access/role"
	"github.com/siderolabs/omni/client/pkg/constants"
)

// Rule grants either verbs on resource groups, or operations. A rule with the kubernetes-access operation can also have Kubernetes groups.
type Rule struct {
	Groups     []ResourceGroup
	Operations []Operation
	// KubernetesGroups are the Kubernetes groups which a rule with the kubernetes-access operation gives. The list can be empty.
	KubernetesGroups []string
	Verbs            Verbs
}

// Role is a named list of rules.
type Role struct {
	Name        string
	Description string
	Rules       []Rule
}

// The built-in roles which cover a single area.
//
// They are combined: a caller can have several of them, each in its own scope.
var (
	ClusterViewer = &Role{
		Name:        "cluster-viewer",
		Description: "Read clusters and the machines in them, also through the Talos API.",
		Rules: []Rule{
			{Groups: []ResourceGroup{Clusters, Machines, Talos}, Verbs: Read},
		},
	}

	ClusterManager = &Role{
		Name:        "cluster-manager",
		Description: "Create, change and delete clusters, and operate the machines in them, also through the Talos API.",
		Rules: []Rule{
			{Groups: []ResourceGroup{Clusters, Autoscaling}, Verbs: AllVerbs},
			{Groups: []ResourceGroup{Machines}, Verbs: Read},
			{Groups: []ResourceGroup{Talos}, Verbs: Read | Update},
			{Operations: []Operation{ClusterDiagnostics}},
		},
	}

	// KubernetesUser allows access to the Kubernetes API without any Kubernetes groups. The operator and admin roles also give the system:masters group.
	KubernetesUser = &Role{
		Name:        "kubernetes-user",
		Description: "Access the Kubernetes API of clusters.",
		Rules: []Rule{
			{Operations: []Operation{KubernetesAccess}},
		},
	}

	WorkloadProxyUser = &Role{
		Name:        "workload-proxy-user",
		Description: "Access the services of clusters which are exposed through the workload proxy.",
		Rules: []Rule{
			{Groups: []ResourceGroup{ExposedServices}, Verbs: Read},
		},
	}

	MachineViewer = &Role{
		Name:        "machine-viewer",
		Description: "Read all machines, their settings, join tokens and the infra providers.",
		Rules: []Rule{
			{Groups: []ResourceGroup{Machines, MachineManagement, Providers}, Verbs: Read},
		},
	}

	MachineManager = &Role{
		Name:        "machine-manager",
		Description: "Change the settings of machines, remove machines, and manage machine classes, machine requests and join tokens.",
		Rules: []Rule{
			{Groups: []ResourceGroup{Machines, MachineManagement}, Verbs: AllVerbs},
			{Groups: []ResourceGroup{Providers}, Verbs: Read},
			{Operations: []Operation{MachineMaintenance}},
		},
	}

	TalosUpgrader = &Role{
		Name:        "talos-upgrader",
		Description: "Upgrade Talos on the machines of clusters, read the Cluster resource and follow the upgrade.",
		Rules: []Rule{
			{Operations: []Operation{TalosUpgrade}},
		},
	}

	KubernetesUpgrader = &Role{
		Name:        "kubernetes-upgrader",
		Description: "Upgrade Kubernetes of clusters, run the pre-checks of the upgrade, read the Cluster resource and follow the upgrade.",
		Rules: []Rule{
			{Operations: []Operation{KubernetesUpgrade}},
		},
	}

	AuditLogViewer = &Role{
		Name:        "audit-log-viewer",
		Description: "Read the audit log.",
		Rules: []Rule{
			{Operations: []Operation{AuditLog}},
		},
	}

	// ClusterAutoscaler is the role of the cluster autoscaler which Omni deploys to a cluster.
	ClusterAutoscaler = &Role{
		Name:        "cluster-autoscaler",
		Description: "Read clusters and the machines in them, and request scaling of the autoscaled machine sets.",
		Rules: []Rule{
			{Groups: []ResourceGroup{Clusters, Machines}, Verbs: Read},
			{Groups: []ResourceGroup{Autoscaling}, Verbs: Read | Create | Update},
		},
	}

	AccessManager = &Role{
		Name:        "access-manager",
		Description: "Manage users, service accounts and their access, the infra providers and the credentials Omni stores.",
		Rules: []Rule{
			{Groups: []ResourceGroup{AccessControl, Credentials, Providers}, Verbs: AllVerbs},
			{Operations: []Operation{BreakGlass}},
		},
	}
)

// The built-in roles which span several areas.
//
// They are what Omni stores as the role of a user, see PresetRole.
var (
	Reader = &Role{
		Name:        "reader",
		Description: "Read clusters, machines, their settings, join tokens and the infra providers, and use the services exposed through the workload proxy.",
		Rules: []Rule{
			{Groups: []ResourceGroup{Clusters, ExposedServices, Machines, MachineManagement, Talos, Providers, Autoscaling}, Verbs: Read},
		},
	}

	Auditor = &Role{
		Name:        "auditor",
		Description: "Read everything a reader can read, and the audit log.",
		Rules: []Rule{
			{Groups: []ResourceGroup{Clusters, ExposedServices, Machines, MachineManagement, Talos, Providers, Autoscaling}, Verbs: Read},
			{Operations: []Operation{AuditLog}},
		},
	}

	Operator = &Role{
		Name:        "operator",
		Description: "Manage clusters and machines, with full access to the Kubernetes API of the clusters.",
		Rules: []Rule{
			{Groups: []ResourceGroup{Clusters, Machines, MachineManagement, Autoscaling}, Verbs: AllVerbs},
			{Groups: []ResourceGroup{Talos}, Verbs: Read | Update},
			{Groups: []ResourceGroup{ExposedServices, Providers}, Verbs: Read},
			{Operations: []Operation{ClusterDiagnostics, MachineMaintenance}},
			{Operations: []Operation{KubernetesAccess}, KubernetesGroups: []string{constants.DefaultAccessGroup}},
		},
	}

	Admin = &Role{
		Name: "admin",
		Description: "Do everything an operator can do, read the audit log, manage users, service accounts and their access, " +
			"the infra providers and the credentials Omni stores, and get break-glass configs.",
		Rules: []Rule{
			{Groups: []ResourceGroup{Clusters, Machines, MachineManagement, Providers, AccessControl, Credentials, Autoscaling}, Verbs: AllVerbs},
			{Groups: []ResourceGroup{Talos}, Verbs: Read | Update},
			{Groups: []ResourceGroup{ExposedServices}, Verbs: Read},
			{Operations: []Operation{AuditLog, BreakGlass, ClusterDiagnostics, MachineMaintenance}},
			{Operations: []Operation{KubernetesAccess}, KubernetesGroups: []string{constants.DefaultAccessGroup}},
		},
	}
)

// Roles returns the built-in roles.
func Roles() []*Role {
	return []*Role{
		Reader, Auditor, Operator, Admin,
		ClusterViewer, ClusterManager, KubernetesUser, WorkloadProxyUser, MachineViewer, MachineManager,
		TalosUpgrader, KubernetesUpgrader, AuditLogViewer, AccessManager, ClusterAutoscaler,
	}
}

// allows reports whether a rule of the role grants the verb on the resource group.
func (r *Role) allows(group ResourceGroup, verb Verbs) bool {
	return slices.ContainsFunc(r.Rules, func(rule Rule) bool {
		return rule.Verbs&verb != 0 && slices.Contains(rule.Groups, group)
	})
}

// allowsOperation reports whether a rule of the role grants the operation, or a verb which covers it.
func (r *Role) allowsOperation(operation Operation) bool {
	// update on clusters covers the upgrades: a caller which has it can change both versions on the Cluster resource itself
	if (operation == TalosUpgrade || operation == KubernetesUpgrade) && r.allows(Clusters, Update) {
		return true
	}

	return slices.ContainsFunc(r.Rules, func(rule Rule) bool {
		return slices.Contains(rule.Operations, operation)
	})
}

// Preset is what Omni stores as the role of a user: Reader, Auditor, Operator or Admin.
//
// It is another name for role.Role, so that it is not confused with Role in this package.
// The users and the API still call it a role.
type Preset = role.Role

// BuiltInRole returns the built-in role with the given name, or nil if it does not exist.
func BuiltInRole(name string) *Role {
	for _, r := range Roles() {
		if r.Name == name {
			return r
		}
	}

	return nil
}

// PresetRole returns the built-in role a preset stands for, nil for a preset which gives nothing.
func PresetRole(preset Preset) *Role {
	switch preset {
	case role.Reader:
		return Reader
	case role.Auditor:
		return Auditor
	case role.Operator:
		return Operator
	case role.Admin:
		return Admin
	case role.None, role.InfraProvider:
		return nil
	default:
		return nil
	}
}

// ClusterServiceAccountRoles returns the built-in roles which the service accounts requested from inside a cluster
// may get, see the OmniAPIAccess cluster feature.
//
// Omni binds them only to the cluster of the service account. The roles which grant access outside the cluster,
// or full control of the cluster, are left out: kubernetes-user gives access to the Kubernetes API, and cluster-manager
// can apply any Kubernetes manifest and machine config, and change the OmniAPIAccess feature which limits the service accounts.
func ClusterServiceAccountRoles() []*Role {
	return []*Role{ClusterViewer, TalosUpgrader, KubernetesUpgrader, ClusterAutoscaler}
}
