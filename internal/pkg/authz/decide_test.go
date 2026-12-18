// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package authz_test

import (
	"testing"

	"github.com/cosi-project/runtime/pkg/resource"
	"github.com/cosi-project/runtime/pkg/state"
	"github.com/stretchr/testify/assert"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/siderolabs/omni/client/pkg/access/role"
	"github.com/siderolabs/omni/client/pkg/constants"
	authres "github.com/siderolabs/omni/client/pkg/omni/resources/auth"
	"github.com/siderolabs/omni/client/pkg/omni/resources/omni"
	"github.com/siderolabs/omni/internal/pkg/authz"
)

func authenticated(grants ...authz.Grant) authz.Subject {
	return authz.Subject{Authenticated: true, Grants: grants}
}

func on(r *authz.Role, clusters ...string) authz.Grant {
	if len(clusters) == 0 {
		return authz.Grant{Role: r, Scope: authz.Scope{Global: true}}
	}

	return authz.Grant{Role: r, Scope: authz.Scope{Clusters: clusters}}
}

func TestCheckResource(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name    string
		subject authz.Subject
		target  authz.Target
		code    codes.Code
	}{
		{
			name:   "not authenticated",
			target: authz.Target{Type: omni.ClusterType, Verb: state.Get, Cluster: "a"},
			code:   codes.Unauthenticated,
		},
		{
			name:   "type no caller can access, not authenticated",
			target: authz.Target{Type: omni.ClusterSecretsType, Verb: state.Get, Cluster: "a"},
			code:   codes.Unauthenticated,
		},
		{
			name:   "public type without a signature",
			target: authz.Target{Type: authres.AuthConfigType, Verb: state.Get},
		},
		{
			name:    "type no caller can access",
			subject: authenticated(authz.PresetGrants(role.Admin)...),
			target:  authz.Target{Type: omni.ClusterSecretsType, Verb: state.Get, Cluster: "a"},
			code:    codes.PermissionDenied,
		},
		{
			name:    "omni itself",
			subject: authz.Subject{Internal: true},
			target:  authz.Target{Type: omni.ClusterSecretsType, Verb: state.Update, Cluster: "a"},
		},
		{
			name:    "authenticated without grants reads a type which needs none",
			subject: authenticated(),
			target:  authz.Target{Type: omni.TalosVersionType, Verb: state.List},
		},
		{
			name:    "authenticated without grants",
			subject: authenticated(),
			target:  authz.Target{Type: omni.ClusterType, Verb: state.Get, Cluster: "a"},
			code:    codes.PermissionDenied,
		},
		{
			name:    "verb the type never allows",
			subject: authenticated(authz.PresetGrants(role.Admin)...),
			target:  authz.Target{Type: omni.ClusterStatusType, Verb: state.Update, Cluster: "a"},
			code:    codes.PermissionDenied,
		},
		{
			name:    "viewer of the cluster reads it",
			subject: authenticated(on(authz.ClusterViewer, "a")),
			target:  authz.Target{Type: omni.ClusterType, Verb: state.Get, Cluster: "a"},
		},
		{
			name:    "viewer of the cluster does not change it",
			subject: authenticated(on(authz.ClusterViewer, "a")),
			target:  authz.Target{Type: omni.ClusterType, Verb: state.Update, Cluster: "a"},
			code:    codes.PermissionDenied,
		},
		{
			name:    "viewer of another cluster",
			subject: authenticated(on(authz.ClusterViewer, "b")),
			target:  authz.Target{Type: omni.ClusterType, Verb: state.Get, Cluster: "a"},
			code:    codes.PermissionDenied,
		},
		{
			name:    "cluster pattern",
			subject: authenticated(on(authz.ClusterManager, "prod-*")),
			target:  authz.Target{Type: omni.MachineSetType, Verb: state.Create, Cluster: "prod-1"},
		},
		{
			name:    "exact cluster is not a pattern",
			subject: authenticated(on(authz.ClusterViewer, authz.ExactPattern("prod-*"))),
			target:  authz.Target{Type: omni.ClusterType, Verb: state.Get, Cluster: "prod-1"},
			code:    codes.PermissionDenied,
		},
		{
			name:    "list of all clusters needs more than one cluster",
			subject: authenticated(on(authz.ClusterViewer, "a", "b*")),
			target:  authz.Target{Type: omni.ClusterType, Verb: state.List, AllClusters: true},
			code:    codes.PermissionDenied,
		},
		{
			name:    "list of all clusters with the all clusters pattern",
			subject: authenticated(on(authz.ClusterViewer, authz.AllClustersPattern)),
			target:  authz.Target{Type: omni.ClusterType, Verb: state.List, AllClusters: true},
		},
		{
			name:    "cluster grant does not reach a resource in no cluster",
			subject: authenticated(on(authz.ClusterManager, authz.AllClustersPattern)),
			target:  authz.Target{Type: omni.MachineSetType, Verb: state.Create},
			code:    codes.PermissionDenied,
		},
		{
			name:    "viewer of the cluster reads a machine in it",
			subject: authenticated(on(authz.ClusterViewer, "a")),
			target:  authz.Target{Type: omni.MachineStatusType, Verb: state.Get, Cluster: "a"},
		},
		{
			name:    "viewer of all clusters does not read a machine in no cluster",
			subject: authenticated(on(authz.ClusterViewer, authz.AllClustersPattern)),
			target:  authz.Target{Type: omni.MachineStatusType, Verb: state.Get},
			code:    codes.PermissionDenied,
		},
		{
			name:    "viewer of all clusters does not list the machines",
			subject: authenticated(on(authz.ClusterViewer, authz.AllClustersPattern)),
			target:  authz.Target{Type: omni.MachineStatusType, Verb: state.List},
			code:    codes.PermissionDenied,
		},
		{
			name:    "viewer everywhere reads a machine in no cluster",
			subject: authenticated(on(authz.ClusterViewer)),
			target:  authz.Target{Type: omni.MachineStatusType, Verb: state.Get},
		},
		{
			name:    "machine viewer reads a machine in no cluster",
			subject: authenticated(on(authz.MachineViewer)),
			target:  authz.Target{Type: omni.MachineStatusType, Verb: state.Get},
		},
		{
			name:    "manager everywhere changes a config patch of a cluster",
			subject: authenticated(on(authz.ClusterManager)),
			target:  authz.Target{Type: omni.ConfigPatchType, Verb: state.Update, Cluster: "a"},
		},
		{
			name:    "manager everywhere does not change a config patch of a machine",
			subject: authenticated(on(authz.ClusterManager)),
			target:  authz.Target{Type: omni.ConfigPatchType, Verb: state.Update},
			code:    codes.PermissionDenied,
		},
		{
			name:    "machine manager changes a config patch of a machine",
			subject: authenticated(on(authz.MachineManager)),
			target:  authz.Target{Type: omni.ConfigPatchType, Verb: state.Update},
		},
		{
			name:    "machine manager does not change a config patch of a cluster",
			subject: authenticated(on(authz.MachineManager)),
			target:  authz.Target{Type: omni.ConfigPatchType, Verb: state.Update, Cluster: "a"},
			code:    codes.PermissionDenied,
		},
		{
			name:    "manager of every cluster does not list all config patches",
			subject: authenticated(on(authz.ClusterManager, authz.AllClustersPattern)),
			target:  authz.Target{Type: omni.ConfigPatchType, Verb: state.List, AllClusters: true},
			code:    codes.PermissionDenied,
		},
		{
			name:    "manager of every cluster who also views the settings of machines lists all config patches",
			subject: authenticated(on(authz.ClusterManager, authz.AllClustersPattern), on(authz.MachineViewer)),
			target:  authz.Target{Type: omni.ConfigPatchType, Verb: state.List, AllClusters: true},
		},
		{
			name:    "viewer of every cluster does not list all machine upgrade statuses",
			subject: authenticated(on(authz.ClusterViewer, authz.AllClustersPattern)),
			target:  authz.Target{Type: omni.MachineUpgradeStatusType, Verb: state.List, AllClusters: true},
			code:    codes.PermissionDenied,
		},
		{
			name:    "machine viewer lists all machine upgrade statuses",
			subject: authenticated(on(authz.MachineViewer)),
			target:  authz.Target{Type: omni.MachineUpgradeStatusType, Verb: state.List, AllClusters: true},
		},
		{
			name:    "suspended instance allows reads",
			subject: authz.Subject{Authenticated: true, Suspended: true, Grants: authz.PresetGrants(role.Admin)},
			target:  authz.Target{Type: omni.ClusterType, Verb: state.Get, Cluster: "a"},
		},
		{
			name:    "suspended instance refuses writes",
			subject: authz.Subject{Authenticated: true, Suspended: true, Grants: authz.PresetGrants(role.Admin)},
			target:  authz.Target{Type: omni.ClusterType, Verb: state.Update, Cluster: "a"},
			code:    codes.PermissionDenied,
		},
		{
			name:    "infra provider reads machines",
			subject: authz.Subject{Authenticated: true, Provider: true},
			target:  authz.Target{Type: omni.MachineType, Verb: state.List},
		},
		{
			name:    "infra provider reads nothing else",
			subject: authz.Subject{Authenticated: true, Provider: true},
			target:  authz.Target{Type: omni.MachineStatusType, Verb: state.List},
			code:    codes.PermissionDenied,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := authz.CheckResource(tt.subject, tt.target)

			assert.Equal(t, tt.code, status.Code(err), "%v", err)
		})
	}
}

func TestPresetGrants(t *testing.T) {
	t.Parallel()

	assert.Empty(t, authz.PresetGrants(role.None))
	assert.Empty(t, authz.PresetGrants(role.InfraProvider))

	// a stored role is one grant: the built-in role of the same name, on the whole instance
	for preset, expected := range map[role.Role]*authz.Role{
		role.Reader:   authz.Reader,
		role.Auditor:  authz.Auditor,
		role.Operator: authz.Operator,
		role.Admin:    authz.Admin,
	} {
		assert.Equal(t, []authz.Grant{{Role: expected, Scope: authz.Scope{Global: true}}}, authz.PresetGrants(preset), "%s", preset)
		assert.Contains(t, authz.Roles(), expected)
	}
}

// kubernetesRole returns a role, not a built-in one, which gives access to the Kubernetes API with the given Kubernetes groups.
func kubernetesRole(groups ...string) *authz.Role {
	return &authz.Role{
		Name: "kubernetes",
		Rules: []authz.Rule{
			{Operations: []authz.Operation{authz.KubernetesAccess}, KubernetesGroups: groups},
		},
	}
}

// TestKubernetesGroupsOfUserWrittenRoles checks that the Kubernetes groups depend only on the rules of a role,
// with roles which are not built-in.
func TestKubernetesGroupsOfUserWrittenRoles(t *testing.T) {
	t.Parallel()

	// the groups of a rule which does not allow the access to the Kubernetes API do not count, also in a role which allows it
	developer := &authz.Role{
		Name: "developer",
		Rules: []authz.Rule{
			{Operations: []authz.Operation{authz.KubernetesAccess}, KubernetesGroups: []string{"developers", "deployers"}},
			{Groups: []authz.ResourceGroup{authz.Clusters}, Verbs: authz.Read, KubernetesGroups: []string{"viewers"}},
		},
	}

	viewer := &authz.Role{
		Name: "viewer",
		Rules: []authz.Rule{
			{Groups: []authz.ResourceGroup{authz.Clusters}, Verbs: authz.Read, KubernetesGroups: []string{"viewers"}},
		},
	}

	grants := []authz.Grant{
		on(developer, "cluster-a"),
		on(viewer, "cluster-a"),
		// the same group from a second grant is returned once
		on(kubernetesRole("developers", "sre"), "cluster-a"),
		on(kubernetesRole("developers"), "cluster-b"),
		// access with no groups
		on(kubernetesRole(), "cluster-b"),
		on(kubernetesRole(), "cluster-d"),
	}

	assert.Equal(t, []string{"deployers", "developers", "sre"}, authz.KubernetesGroups(grants, "cluster-a"))
	assert.Equal(t, []string{"developers"}, authz.KubernetesGroups(grants, "cluster-b"))
	assert.Empty(t, authz.KubernetesGroups(grants, "cluster-c"))
	assert.Equal(t, []string{authz.AuthenticatedKubernetesGroup}, authz.KubernetesGroups(grants, "cluster-d"))
}

// TestCheckKubernetesGroups checks that a subject can issue a token only with Kubernetes groups it has on the cluster itself.
func TestCheckKubernetesGroups(t *testing.T) {
	t.Parallel()

	// roles written by a user: the check reads only their rules
	developerOnA := authenticated(on(kubernetesRole("developers", "deployers"), "a"))
	adminOnA := authenticated(on(kubernetesRole(constants.DefaultAccessGroup), "a"))
	userWithoutGroupsOnA := authenticated(on(authz.KubernetesUser, "a"))

	for _, tt := range []struct {
		name    string
		cluster string
		groups  []string
		subject authz.Subject
		code    codes.Code
	}{
		{name: "not signed in", cluster: "a", code: codes.Unauthenticated},
		{name: "no access to the Kubernetes API", cluster: "a", subject: authenticated(on(authz.ClusterManager, "a")), code: codes.PermissionDenied},
		{name: "no access to the Kubernetes API, no groups asked", cluster: "a", subject: authenticated(on(authz.ClusterViewer, "a")), code: codes.PermissionDenied},
		{
			name:    "no access to the Kubernetes API, system:authenticated asked",
			cluster: "a",
			subject: authenticated(on(authz.ClusterViewer, "a")),
			groups:  []string{authz.AuthenticatedKubernetesGroup},
			code:    codes.PermissionDenied,
		},
		{name: "own groups", cluster: "a", subject: developerOnA, groups: []string{"deployers", "developers"}},
		{name: "one of its own groups", cluster: "a", subject: developerOnA, groups: []string{"developers"}},
		{name: "no groups", cluster: "a", subject: developerOnA},
		{name: "own groups and system:authenticated", cluster: "a", subject: developerOnA, groups: []string{authz.AuthenticatedKubernetesGroup, "developers"}},
		{name: "kubernetes-user with no groups", cluster: "a", subject: userWithoutGroupsOnA},
		{name: "kubernetes-user with system:authenticated", cluster: "a", subject: userWithoutGroupsOnA, groups: []string{authz.AuthenticatedKubernetesGroup}},
		{name: "kubernetes-user with another group", cluster: "a", subject: userWithoutGroupsOnA, groups: []string{"developers"}, code: codes.PermissionDenied},
		{
			name:    "kubernetes-user with system:authenticated and another group",
			cluster: "a",
			subject: userWithoutGroupsOnA,
			groups:  []string{authz.AuthenticatedKubernetesGroup, "developers"},
			code:    codes.PermissionDenied,
		},
		{name: "a group it does not have", cluster: "a", subject: developerOnA, groups: []string{"developers", "viewers"}, code: codes.PermissionDenied},
		{name: "system:masters without having it", cluster: "a", subject: developerOnA, groups: []string{constants.DefaultAccessGroup}, code: codes.PermissionDenied},
		{name: "own groups on another cluster", cluster: "b", subject: developerOnA, groups: []string{"developers"}, code: codes.PermissionDenied},
		{name: "system:masters gives any group", cluster: "a", subject: adminOnA, groups: []string{"anything"}},
		{name: "system:masters on another cluster", cluster: "b", subject: adminOnA, groups: []string{"anything"}, code: codes.PermissionDenied},
		{name: "Operator preset gives any group", cluster: "a", subject: authenticated(authz.PresetGrants(role.Operator)...), groups: []string{"anything"}},
		{name: "Reader preset", cluster: "a", subject: authenticated(authz.PresetGrants(role.Reader)...), code: codes.PermissionDenied},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			assert.Equal(t, tt.code, status.Code(authz.CheckKubernetesGroups(tt.subject, tt.cluster, tt.groups)))
		})
	}
}

func TestErrNoGrant(t *testing.T) {
	t.Parallel()

	target := authz.Target{Type: omni.ClusterType, Verb: state.Update, Cluster: "a"}

	// no grant covers the request: more grants can change the answer
	err := authz.CheckResource(authenticated(on(authz.ClusterViewer, "a")), target)
	assert.Equal(t, codes.PermissionDenied, status.Code(err))
	assert.ErrorIs(t, err, authz.ErrNoGrant)

	// a suspended instance is read-only, whatever the grants are
	err = authz.CheckResource(authz.Subject{Authenticated: true, Suspended: true, Grants: []authz.Grant{on(authz.ClusterManager, "a")}}, target)
	assert.Equal(t, codes.PermissionDenied, status.Code(err))
	assert.NotErrorIs(t, err, authz.ErrNoGrant)

	// a request without a signature
	assert.NotErrorIs(t, authz.CheckResource(authz.Subject{}, target), authz.ErrNoGrant)

	// an infra provider has no grants, and more grants are not what it lacks
	assert.NotErrorIs(t, authz.CheckResource(authz.Subject{Authenticated: true, Provider: true}, target), authz.ErrNoGrant)

	// the checks of a resource group and of an operation mark a missing grant the same way
	assert.ErrorIs(t, authz.CheckResourceGroup(authenticated(on(authz.ClusterViewer, "a")), authz.Clusters, authz.Update, target), authz.ErrNoGrant)
	assert.ErrorIs(t, authz.CheckOperation(authenticated(on(authz.ClusterViewer, "a")), authz.ClusterDiagnostics, target), authz.ErrNoGrant)
}

func TestCheckOperation(t *testing.T) {
	t.Parallel()

	suspended := func(grants ...authz.Grant) authz.Subject {
		return authz.Subject{Authenticated: true, Suspended: true, Grants: grants}
	}

	for _, tt := range []struct {
		name      string
		operation authz.Operation
		subject   authz.Subject
		target    authz.Target
		code      codes.Code
	}{
		{name: "not signed in", operation: authz.AuditLog, code: codes.Unauthenticated},
		{name: "omni itself", operation: authz.BreakGlass, subject: authz.Subject{Internal: true}},
		{name: "infra provider", operation: authz.MachineMaintenance, subject: authz.Subject{Authenticated: true, Provider: true}, code: codes.PermissionDenied},
		{name: "no grants", operation: authz.AuditLog, subject: authenticated(), code: codes.PermissionDenied},
		{name: "role without the operation", operation: authz.AuditLog, subject: authenticated(on(authz.ClusterManager)), code: codes.PermissionDenied},
		{name: "role with the operation", operation: authz.AuditLog, subject: authenticated(on(authz.AuditLogViewer))},
		{
			name: "cluster manager gets the diagnostics of its cluster", operation: authz.ClusterDiagnostics,
			subject: authenticated(on(authz.ClusterManager, "a")), target: authz.Target{Cluster: "a"},
		},
		{
			name: "cluster manager gets the diagnostics of another cluster", operation: authz.ClusterDiagnostics,
			subject: authenticated(on(authz.ClusterManager, "a")), target: authz.Target{Cluster: "b"}, code: codes.PermissionDenied,
		},
		{
			name: "cluster viewer gets no diagnostics", operation: authz.ClusterDiagnostics,
			subject: authenticated(on(authz.ClusterViewer, "a")), target: authz.Target{Cluster: "a"}, code: codes.PermissionDenied,
		},
		{
			name: "cluster manager of all clusters gets no diagnostics without a cluster", operation: authz.ClusterDiagnostics,
			subject: authenticated(on(authz.ClusterManager, authz.AllClustersPattern)), code: codes.PermissionDenied,
		},
		{
			name: "machine manager has maintenance", operation: authz.MachineMaintenance,
			subject: authenticated(on(authz.MachineManager)),
		},
		{
			name: "cluster manager has no maintenance", operation: authz.MachineMaintenance,
			subject: authenticated(on(authz.ClusterManager)), code: codes.PermissionDenied,
		},
		{
			name: "suspended, operation which only reads", operation: authz.ClusterDiagnostics,
			subject: suspended(on(authz.ClusterManager, "a")), target: authz.Target{Cluster: "a"},
		},
		{
			name: "suspended, any other operation", operation: authz.MachineMaintenance,
			subject: suspended(on(authz.MachineManager)), code: codes.PermissionDenied,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			assert.Equal(t, tt.code, status.Code(authz.CheckOperation(tt.subject, tt.operation, tt.target)))
		})
	}
}

// TestCheckUpgradeOperations checks who can do the two upgrade operations: a role which lists the operation,
// and a role with update access to clusters, each only in its scope.
func TestCheckUpgradeOperations(t *testing.T) {
	t.Parallel()

	talosUpgrader, kubernetesUpgrader := authz.TalosUpgrader, authz.KubernetesUpgrader
	// a role written by a user, with update access to clusters and without the operations
	clusterEditor := &authz.Role{Name: "cluster-editor", Rules: []authz.Rule{{Groups: []authz.ResourceGroup{authz.Clusters}, Verbs: authz.Update}}}

	for _, tt := range []struct {
		name      string
		operation authz.Operation
		cluster   string
		subject   authz.Subject
		code      codes.Code
	}{
		{name: "talos upgrader, its cluster", operation: authz.TalosUpgrade, subject: authenticated(on(talosUpgrader, "a")), cluster: "a"},
		{name: "talos upgrader, another cluster", operation: authz.TalosUpgrade, subject: authenticated(on(talosUpgrader, "a")), cluster: "b", code: codes.PermissionDenied},
		{name: "talos upgrader, no cluster", operation: authz.TalosUpgrade, subject: authenticated(on(talosUpgrader, "a")), code: codes.PermissionDenied},
		{name: "talos upgrader, the Kubernetes upgrade", operation: authz.KubernetesUpgrade, subject: authenticated(on(talosUpgrader, "a")), cluster: "a", code: codes.PermissionDenied},
		{name: "kubernetes upgrader, its cluster", operation: authz.KubernetesUpgrade, subject: authenticated(on(kubernetesUpgrader, "a")), cluster: "a"},
		{name: "kubernetes upgrader, the Talos upgrade", operation: authz.TalosUpgrade, subject: authenticated(on(kubernetesUpgrader, "a")), cluster: "a", code: codes.PermissionDenied},
		{name: "update on clusters, the Talos upgrade", operation: authz.TalosUpgrade, subject: authenticated(on(clusterEditor, "a")), cluster: "a"},
		{name: "update on clusters, the Kubernetes upgrade", operation: authz.KubernetesUpgrade, subject: authenticated(on(clusterEditor, "a")), cluster: "a"},
		{name: "update on clusters, another cluster", operation: authz.TalosUpgrade, subject: authenticated(on(clusterEditor, "a")), cluster: "b", code: codes.PermissionDenied},
		{name: "cluster manager", operation: authz.KubernetesUpgrade, subject: authenticated(on(authz.ClusterManager, "a")), cluster: "a"},
		{name: "read on clusters", operation: authz.TalosUpgrade, subject: authenticated(on(authz.ClusterViewer, "a")), cluster: "a", code: codes.PermissionDenied},
		{
			name: "suspended, talos upgrader", operation: authz.TalosUpgrade,
			subject: authz.Subject{Authenticated: true, Suspended: true, Grants: []authz.Grant{on(talosUpgrader, "a")}}, cluster: "a", code: codes.PermissionDenied,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			assert.Equal(t, tt.code, status.Code(authz.CheckOperation(tt.subject, tt.operation, authz.Target{Cluster: tt.cluster})))
		})
	}

	assert.Contains(t, authz.Roles(), talosUpgrader)
	assert.Contains(t, authz.Roles(), kubernetesUpgrader)

	// the operations give nothing else: no access to the resources of the cluster, and no access to its Kubernetes API
	upgrader := authenticated(on(talosUpgrader, "a"), on(kubernetesUpgrader, "a"))

	assert.Equal(t, codes.PermissionDenied, status.Code(authz.CheckResourceGroup(upgrader, authz.Clusters, authz.Read, authz.Target{Cluster: "a"})))
	assert.Equal(t, codes.PermissionDenied, status.Code(authz.CheckResourceGroup(upgrader, authz.Talos, authz.Read, authz.Target{Cluster: "a"})))
	assert.Equal(t, codes.PermissionDenied, status.Code(authz.CheckOperation(upgrader, authz.KubernetesAccess, authz.Target{Cluster: "a"})))
	assert.Equal(t, codes.PermissionDenied, status.Code(authz.CheckOperation(upgrader, authz.ClusterDiagnostics, authz.Target{Cluster: "a"})))
}

// TestWritableFields checks which fields of a Cluster the upgrade operations allow changing, and where.
func TestWritableFields(t *testing.T) {
	t.Parallel()

	cluster := func(id string) authz.Target {
		return authz.Target{Type: omni.ClusterType, Verb: state.Update, Cluster: id}
	}

	talosUpgrader, kubernetesUpgrader := on(authz.TalosUpgrader, "a"), on(authz.KubernetesUpgrader, "a")

	assert.Equal(t, []string{"talos_version"}, authz.WritableFields(authenticated(talosUpgrader), cluster("a")))
	assert.Equal(t, []string{"kubernetes_version"}, authz.WritableFields(authenticated(kubernetesUpgrader), cluster("a")))
	assert.Equal(t, []string{"talos_version", "kubernetes_version"}, authz.WritableFields(authenticated(talosUpgrader, kubernetesUpgrader), cluster("a")))

	// the scope of the grant
	assert.Empty(t, authz.WritableFields(authenticated(talosUpgrader), cluster("b")))
	// another type
	assert.Empty(t, authz.WritableFields(authenticated(talosUpgrader), authz.Target{Type: omni.MachineSetType, Verb: state.Update, Cluster: "a"}))
	// read access gives no field
	assert.Empty(t, authz.WritableFields(authenticated(on(authz.ClusterViewer, "a")), cluster("a")))
	// a suspended instance is read-only
	assert.Empty(t, authz.WritableFields(authz.Subject{Authenticated: true, Suspended: true, Grants: []authz.Grant{talosUpgrader}}, cluster("a")))
}

// TestReadWithOperation checks that an upgrade operation allows reading the Cluster and the status of its own upgrade, and nothing else.
func TestReadWithOperation(t *testing.T) {
	t.Parallel()

	read := func(subject authz.Subject, typ resource.Type, cluster string) codes.Code {
		return status.Code(authz.CheckResource(subject, authz.Target{Type: typ, Verb: state.Get, Cluster: cluster}))
	}

	talosUpgrader := authenticated(on(authz.TalosUpgrader, "a"))

	assert.Equal(t, codes.OK, read(talosUpgrader, omni.ClusterType, "a"))
	assert.Equal(t, codes.OK, read(talosUpgrader, omni.TalosUpgradeStatusType, "a"))
	assert.Equal(t, codes.PermissionDenied, read(talosUpgrader, omni.KubernetesUpgradeStatusType, "a"))
	assert.Equal(t, codes.PermissionDenied, read(talosUpgrader, omni.ClusterStatusType, "a"))
	assert.Equal(t, codes.PermissionDenied, read(talosUpgrader, omni.ConfigPatchType, "a"))
	assert.Equal(t, codes.PermissionDenied, read(talosUpgrader, omni.ClusterType, "b"))

	kubernetesUpgrader := authenticated(on(authz.KubernetesUpgrader, "a"))

	assert.Equal(t, codes.OK, read(kubernetesUpgrader, omni.ClusterType, "a"))
	assert.Equal(t, codes.OK, read(kubernetesUpgrader, omni.KubernetesUpgradeStatusType, "a"))
	assert.Equal(t, codes.PermissionDenied, read(kubernetesUpgrader, omni.TalosUpgradeStatusType, "a"))

	// a list of all clusters needs a grant on all clusters
	listAll := authz.Target{Type: omni.ClusterType, Verb: state.List, AllClusters: true}

	assert.Equal(t, codes.PermissionDenied, status.Code(authz.CheckResource(talosUpgrader, listAll)))
	assert.Equal(t, codes.OK, status.Code(authz.CheckResource(authenticated(on(authz.TalosUpgrader, authz.AllClustersPattern)), listAll)))

	// reading works on a suspended instance, as every read does
	suspended := authz.Subject{Authenticated: true, Suspended: true, Grants: []authz.Grant{on(authz.TalosUpgrader, "a")}}

	assert.Equal(t, codes.OK, read(suspended, omni.ClusterType, "a"))

	// the operation allows no write by itself: an update is decided by the fields it changes, outside of CheckResource
	assert.ErrorIs(t, authz.CheckResource(talosUpgrader, authz.Target{Type: omni.ClusterType, Verb: state.Update, Cluster: "a"}), authz.ErrNoGrant)
	assert.Equal(t, codes.PermissionDenied, status.Code(authz.CheckResource(talosUpgrader, authz.Target{Type: omni.ClusterType, Verb: state.Destroy, Cluster: "a"})))
}

func TestCheckResourceGroup(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name    string
		group   authz.ResourceGroup
		subject authz.Subject
		target  authz.Target
		verb    authz.Verbs
		code    codes.Code
	}{
		{name: "not signed in", group: authz.Clusters, verb: authz.Read, code: codes.Unauthenticated},
		{name: "omni itself", group: authz.AccessControl, verb: authz.Destroy, subject: authz.Subject{Internal: true}},
		{
			name: "infra provider", group: authz.Providers, verb: authz.Read,
			subject: authz.Subject{Authenticated: true, Provider: true}, code: codes.PermissionDenied,
		},
		{
			name: "verb of the role on a cluster of the grant", group: authz.Clusters, verb: authz.Update,
			subject: authenticated(on(authz.ClusterManager, "a")), target: authz.Target{Cluster: "a"},
		},
		{
			name: "verb of the role on another cluster", group: authz.Clusters, verb: authz.Update,
			subject: authenticated(on(authz.ClusterManager, "a")), target: authz.Target{Cluster: "b"}, code: codes.PermissionDenied,
		},
		{
			name: "verb the role does not have", group: authz.Clusters, verb: authz.Update,
			subject: authenticated(on(authz.ClusterViewer)), target: authz.Target{Cluster: "a"}, code: codes.PermissionDenied,
		},
		{
			name: "grant on clusters does not reach the instance", group: authz.MachineManagement, verb: authz.Create,
			subject: authenticated(on(authz.ClusterManager, "a")), code: codes.PermissionDenied,
		},
		{
			name: "cluster viewer reads the machines of a cluster", group: authz.Machines, verb: authz.Read,
			subject: authenticated(on(authz.ClusterViewer)), target: authz.Target{Cluster: "a"},
		},
		{
			name: "viewer of all clusters does not read the machines in no cluster", group: authz.Machines, verb: authz.Read,
			subject: authenticated(on(authz.ClusterViewer, authz.AllClustersPattern)), code: codes.PermissionDenied,
		},
		{
			name: "suspended, read", group: authz.Clusters, verb: authz.Read,
			subject: authz.Subject{Authenticated: true, Suspended: true, Grants: authz.PresetGrants(role.Admin)},
		},
		{
			name: "suspended, write", group: authz.Clusters, verb: authz.Update,
			subject: authz.Subject{Authenticated: true, Suspended: true, Grants: authz.PresetGrants(role.Admin)}, code: codes.PermissionDenied,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			assert.Equal(t, tt.code, status.Code(authz.CheckResourceGroup(tt.subject, tt.group, tt.verb, tt.target)))
		})
	}
}

func TestCheckResourceGroupOnAnyCluster(t *testing.T) {
	t.Parallel()

	// a role written by a user, which can only create clusters
	clusterCreator := &authz.Role{Name: "cluster-creator", Rules: []authz.Rule{{Groups: []authz.ResourceGroup{authz.Clusters}, Verbs: authz.Create}}}

	for _, tt := range []struct {
		name    string
		subject authz.Subject
		verb    authz.Verbs
		code    codes.Code
	}{
		{name: "not signed in", verb: authz.Create, code: codes.Unauthenticated},
		{name: "omni itself", verb: authz.Create, subject: authz.Subject{Internal: true}},
		{name: "infra provider", verb: authz.Create, subject: authz.Subject{Authenticated: true, Provider: true}, code: codes.PermissionDenied},
		{name: "no grants", verb: authz.Create, subject: authenticated(), code: codes.PermissionDenied},
		{name: "everywhere", verb: authz.Create, subject: authenticated(on(authz.ClusterManager))},
		{name: "on some clusters", verb: authz.Create, subject: authenticated(on(authz.ClusterManager, "team-a-*"))},
		{name: "role written by a user, on some clusters", verb: authz.Create, subject: authenticated(on(clusterCreator, "team-a-*"))},
		{name: "role written by a user, another verb", verb: authz.Update, subject: authenticated(on(clusterCreator, "team-a-*")), code: codes.PermissionDenied},
		{name: "role without the verb", verb: authz.Create, subject: authenticated(on(authz.ClusterViewer, "team-a-*")), code: codes.PermissionDenied},
		{name: "role about another group", verb: authz.Create, subject: authenticated(on(authz.MachineManager)), code: codes.PermissionDenied},
		{
			name: "suspended, write", verb: authz.Create,
			subject: authz.Subject{Authenticated: true, Suspended: true, Grants: authz.PresetGrants(role.Admin)}, code: codes.PermissionDenied,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := authz.CheckResourceGroupOnAnyCluster(tt.subject, authz.Clusters, tt.verb)

			assert.Equal(t, tt.code, status.Code(err))
		})
	}

	assert.ErrorIs(t, authz.CheckResourceGroupOnAnyCluster(authenticated(), authz.Clusters, authz.Create), authz.ErrNoGrant)
}

func TestCheckInstallDiskConfig(t *testing.T) {
	t.Parallel()

	// a role written by a user, which can only create in clusters
	creator := &authz.Role{Name: "creator", Rules: []authz.Rule{{Groups: []authz.ResourceGroup{authz.Clusters}, Verbs: authz.Create}}}

	for _, tt := range []struct {
		name    string
		cluster string
		subject authz.Subject
		verb    state.Verb
		code    codes.Code
	}{
		{name: "no grants", verb: state.Get, subject: authenticated(), code: codes.PermissionDenied},
		{name: "machine in no cluster, manager of some cluster", verb: state.Create, subject: authenticated(on(authz.ClusterManager, "a"))},
		{name: "machine in no cluster, manager of every cluster", verb: state.Create, subject: authenticated(authz.Grant{Role: authz.ClusterManager, Scope: authz.Scope{Global: true}})},
		{name: "machine in no cluster, viewer of some cluster", verb: state.Get, subject: authenticated(on(authz.ClusterViewer, "a")), code: codes.PermissionDenied},
		{
			name: "machine in no cluster, manager of no cluster", verb: state.Create,
			subject: authenticated(authz.Grant{Role: authz.ClusterManager}), code: codes.PermissionDenied,
		},
		{name: "machine in no cluster, a role with only create creates", verb: state.Create, subject: authenticated(on(creator, "a"))},
		{name: "machine in no cluster, a role with only create does not destroy", verb: state.Destroy, subject: authenticated(on(creator, "a")), code: codes.PermissionDenied},
		{name: "machine in a cluster, manager of that cluster", cluster: "a", verb: state.Destroy, subject: authenticated(on(authz.ClusterManager, "a"))},
		{name: "machine in a cluster, manager of another cluster", cluster: "b", verb: state.Update, subject: authenticated(on(authz.ClusterManager, "a")), code: codes.PermissionDenied},
		{name: "machine in a cluster, viewer of that cluster reads", cluster: "a", verb: state.Get, subject: authenticated(on(authz.ClusterViewer, "a"))},
		{name: "machine in a cluster, viewer of that cluster writes", cluster: "a", verb: state.Update, subject: authenticated(on(authz.ClusterViewer, "a")), code: codes.PermissionDenied},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := authz.CheckInstallDiskConfig(tt.subject, tt.verb, tt.cluster)

			assert.Equal(t, tt.code, status.Code(err))

			// a refusal is always for a missing grant, so the access policy is tried after it
			if err != nil {
				assert.ErrorIs(t, err, authz.ErrNoGrant)
			}
		})
	}
}
