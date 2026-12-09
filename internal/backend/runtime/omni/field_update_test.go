// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package omni_test

import (
	"testing"
	"time"

	"github.com/cosi-project/runtime/pkg/resource"
	"github.com/cosi-project/runtime/pkg/state"
	"github.com/cosi-project/runtime/pkg/state/impl/inmem"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protowire"

	"github.com/siderolabs/omni/client/api/omni/specs"
	omnires "github.com/siderolabs/omni/client/pkg/omni/resources/omni"
	"github.com/siderolabs/omni/internal/backend/runtime/omni"
	"github.com/siderolabs/omni/internal/pkg/authz"
)

// TestCheckFieldUpdate checks which updates of a Cluster a caller with only upgrade operations can do:
// the ones which change nothing but the version of its operation.
func TestCheckFieldUpdate(t *testing.T) {
	t.Parallel()

	const cluster = "cluster-a"

	on := func(role *authz.Role, clusters ...string) authz.Grant {
		return authz.Grant{Role: role, Scope: authz.Scope{Clusters: clusters}}
	}

	talosUpgrader := authz.Subject{Authenticated: true, Grants: []authz.Grant{on(authz.TalosUpgrader, cluster)}}
	kubernetesUpgrader := authz.Subject{Authenticated: true, Grants: []authz.Grant{on(authz.KubernetesUpgrader, cluster)}}
	bothUpgrader := authz.Subject{Authenticated: true, Grants: []authz.Grant{on(authz.TalosUpgrader, cluster), on(authz.KubernetesUpgrader, cluster)}}

	// refusal is the error of the access check which refused the update before the fields were looked at
	refusal := authz.CheckResource(authz.Subject{Authenticated: true}, authz.Target{Type: omnires.ClusterType, Verb: state.Update, Cluster: cluster})
	require.ErrorIs(t, refusal, authz.ErrNoGrant)

	for _, tt := range []struct {
		// change is what the caller changes in the Cluster it read, before it sends it back
		change  func(t *testing.T, updated *omnires.Cluster)
		name    string
		subject authz.Subject
		want    codes.Code
	}{
		{
			name: "the Talos version", subject: talosUpgrader, want: codes.OK,
			change: func(_ *testing.T, c *omnires.Cluster) { c.TypedSpec().Value.TalosVersion = "1.14.7" },
		},
		{
			name: "nothing", subject: talosUpgrader, want: codes.OK,
			change: func(*testing.T, *omnires.Cluster) {},
		},
		{
			name: "the Kubernetes version, with the Talos operation", subject: talosUpgrader, want: codes.PermissionDenied,
			change: func(_ *testing.T, c *omnires.Cluster) { c.TypedSpec().Value.KubernetesVersion = "1.37.3" },
		},
		{
			name: "both versions, with the Talos operation", subject: talosUpgrader, want: codes.PermissionDenied,
			change: func(_ *testing.T, c *omnires.Cluster) {
				c.TypedSpec().Value.TalosVersion = "1.14.7"
				c.TypedSpec().Value.KubernetesVersion = "1.37.3"
			},
		},
		{
			name: "both versions, with both operations", subject: bothUpgrader, want: codes.OK,
			change: func(_ *testing.T, c *omnires.Cluster) {
				c.TypedSpec().Value.TalosVersion = "1.14.7"
				c.TypedSpec().Value.KubernetesVersion = "1.37.3"
			},
		},
		{
			name: "the Kubernetes version, with the Kubernetes operation", subject: kubernetesUpgrader, want: codes.OK,
			change: func(_ *testing.T, c *omnires.Cluster) { c.TypedSpec().Value.KubernetesVersion = "1.37.3" },
		},
		{
			name: "the Talos version, with the Kubernetes operation", subject: kubernetesUpgrader, want: codes.PermissionDenied,
			change: func(_ *testing.T, c *omnires.Cluster) { c.TypedSpec().Value.TalosVersion = "1.14.7" },
		},
		{
			// whether a version can be empty is decided by the validation of the Cluster, not by the access check
			name: "the Talos version removed", subject: talosUpgrader, want: codes.OK,
			change: func(_ *testing.T, c *omnires.Cluster) { c.TypedSpec().Value.TalosVersion = "" },
		},
		{
			name: "the Talos version and a field which this version of Omni does not know", subject: talosUpgrader, want: codes.PermissionDenied,
			change: func(_ *testing.T, c *omnires.Cluster) {
				c.TypedSpec().Value.TalosVersion = "1.14.7"
				c.TypedSpec().Value.ProtoReflect().SetUnknown(protowire.AppendVarint(protowire.AppendTag(nil, 1000, protowire.VarintType), 1))
			},
		},
		{
			name: "the Talos version and a feature", subject: talosUpgrader, want: codes.PermissionDenied,
			change: func(_ *testing.T, c *omnires.Cluster) {
				c.TypedSpec().Value.TalosVersion = "1.14.7"
				c.TypedSpec().Value.Features.EnableWorkloadProxy = true
			},
		},
		{
			name: "the Talos version and the backup configuration removed", subject: talosUpgrader, want: codes.PermissionDenied,
			change: func(_ *testing.T, c *omnires.Cluster) {
				c.TypedSpec().Value.TalosVersion = "1.14.7"
				c.TypedSpec().Value.BackupConfiguration = nil
			},
		},
		{
			name: "the Talos version and a label", subject: talosUpgrader, want: codes.PermissionDenied,
			change: func(_ *testing.T, c *omnires.Cluster) {
				c.TypedSpec().Value.TalosVersion = "1.14.7"
				c.Metadata().Labels().Set("extra", "")
			},
		},
		{
			name: "the Talos version and the lock annotation", subject: talosUpgrader, want: codes.PermissionDenied,
			change: func(_ *testing.T, c *omnires.Cluster) {
				c.TypedSpec().Value.TalosVersion = "1.14.7"
				c.Metadata().Annotations().Set(omnires.ClusterLocked, "")
			},
		},
		{
			name: "the Talos version and the finalizers removed", subject: talosUpgrader, want: codes.PermissionDenied,
			change: func(_ *testing.T, c *omnires.Cluster) {
				c.TypedSpec().Value.TalosVersion = "1.14.7"
				*c.Metadata().Finalizers() = nil
			},
		},
		{
			name: "the Talos version and the phase", subject: talosUpgrader, want: codes.PermissionDenied,
			change: func(_ *testing.T, c *omnires.Cluster) {
				c.TypedSpec().Value.TalosVersion = "1.14.7"
				c.Metadata().SetPhase(resource.PhaseTearingDown)
			},
		},
		{
			name: "the Talos version and the owner", subject: talosUpgrader, want: codes.PermissionDenied,
			change: func(t *testing.T, c *omnires.Cluster) {
				c.TypedSpec().Value.TalosVersion = "1.14.7"
				require.NoError(t, c.Metadata().SetOwner("SomeController"))
			},
		},
		{
			// the store replaces only the version it is given, so an update for another version is a conflict, which a client retries
			name: "the Talos version, for another version of the resource", subject: talosUpgrader, want: codes.FailedPrecondition,
			change: func(_ *testing.T, c *omnires.Cluster) {
				c.TypedSpec().Value.TalosVersion = "1.14.7"
				c.Metadata().SetVersion(c.Metadata().Version().Next())
			},
		},
		{
			// the store keeps its own timestamps, so they do not count
			name: "the Talos version and the timestamps", subject: talosUpgrader, want: codes.OK,
			change: func(_ *testing.T, c *omnires.Cluster) {
				c.TypedSpec().Value.TalosVersion = "1.14.7"
				c.Metadata().SetCreated(time.Unix(1, 0))
				c.Metadata().SetUpdated(time.Unix(1, 0))
			},
		},
		{
			name: "the Talos version, with the operation on another cluster", want: codes.PermissionDenied,
			subject: authz.Subject{Authenticated: true, Grants: []authz.Grant{on(authz.TalosUpgrader, "cluster-b")}},
			change:  func(_ *testing.T, c *omnires.Cluster) { c.TypedSpec().Value.TalosVersion = "1.14.7" },
		},
		{
			name: "nothing, without an operation", want: codes.PermissionDenied,
			subject: authz.Subject{Authenticated: true, Grants: []authz.Grant{on(authz.ClusterViewer, cluster)}},
			change:  func(*testing.T, *omnires.Cluster) {},
		},
		{
			name: "the Talos version, on a suspended instance", want: codes.PermissionDenied,
			subject: authz.Subject{Authenticated: true, Suspended: true, Grants: []authz.Grant{on(authz.TalosUpgrader, cluster)}},
			change:  func(_ *testing.T, c *omnires.Cluster) { c.TypedSpec().Value.TalosVersion = "1.14.7" },
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			st := state.WrapCore(inmem.NewState())

			stored := omnires.NewCluster(cluster)
			stored.TypedSpec().Value = &specs.ClusterSpec{
				TalosVersion:        "1.14.6",
				KubernetesVersion:   "1.37.2",
				Features:            &specs.ClusterSpec_Features{},
				BackupConfiguration: &specs.EtcdBackupConf{Enabled: true},
			}

			require.NoError(t, st.Create(t.Context(), stored))
			require.NoError(t, st.AddFinalizer(t.Context(), stored.Metadata(), "ClusterController"))

			read, err := st.Get(t.Context(), stored.Metadata())
			require.NoError(t, err)

			updated := read.DeepCopy().(*omnires.Cluster) //nolint:forcetypeassert,errcheck
			tt.change(t, updated)

			err = omni.CheckFieldUpdateAs(t.Context(), st, tt.subject, updated, refusal)
			assert.Equal(t, tt.want, status.Code(err))

			if tt.want == codes.PermissionDenied {
				assert.ErrorIs(t, err, authz.ErrNoGrant)
			}
		})
	}

	t.Run("a stored cluster whose spec has no value", func(t *testing.T) {
		t.Parallel()

		st := state.WrapCore(inmem.NewState())

		stored := omnires.NewCluster(cluster)
		stored.TypedSpec().Value = nil

		require.NoError(t, st.Create(t.Context(), stored))

		updated := stored.DeepCopy().(*omnires.Cluster) //nolint:forcetypeassert,errcheck
		updated.TypedSpec().Value = &specs.ClusterSpec{TalosVersion: "1.14.7"}

		err := omni.CheckFieldUpdateAs(t.Context(), st, talosUpgrader, updated, refusal)
		assert.ErrorIs(t, err, authz.ErrNoGrant)
	})

	t.Run("a cluster which does not exist", func(t *testing.T) {
		t.Parallel()

		err := omni.CheckFieldUpdateAs(t.Context(), state.WrapCore(inmem.NewState()), talosUpgrader, omnires.NewCluster(cluster), refusal)
		assert.ErrorIs(t, err, refusal)
	})
}
