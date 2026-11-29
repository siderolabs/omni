// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package grpc_test

import (
	"context"
	"errors"
	"testing"

	"github.com/cosi-project/runtime/pkg/state"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"

	"github.com/siderolabs/omni/client/api/omni/management"
	"github.com/siderolabs/omni/client/api/omni/specs"
	"github.com/siderolabs/omni/client/pkg/access/role"
	authres "github.com/siderolabs/omni/client/pkg/omni/resources/auth"
	omnires "github.com/siderolabs/omni/client/pkg/omni/resources/omni"
	siderolinkres "github.com/siderolabs/omni/client/pkg/omni/resources/siderolink"
	grpcomni "github.com/siderolabs/omni/internal/backend/grpc"
	omniruntime "github.com/siderolabs/omni/internal/backend/runtime/omni"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/audit/auditlog"
	talosruntime "github.com/siderolabs/omni/internal/backend/runtime/talos"
	"github.com/siderolabs/omni/internal/pkg/auth"
	"github.com/siderolabs/omni/internal/pkg/auth/actor"
	"github.com/siderolabs/omni/internal/pkg/ctxstore"
)

func TestMachinePowerOffUsesInternalContextAfterACLAuthorization(t *testing.T) {
	const (
		clusterID  = "cluster-1"
		identityID = "user@example.com"
		machineID  = "machine-1"
	)

	st := newManagementPowerTestState(t, clusterID, identityID, machineID)
	ctx := managementPowerTestContext(t.Context(), identityID, role.Reader)

	talosClientFactory := &capturingTalosClientFactory{}
	auditor := &capturingAuditLogger{err: errors.New("stop before shutdown")}

	server := grpcomni.NewManagementServer(
		st,
		nil,
		zaptest.NewLogger(t),
		false,
		nil,
		nil,
		grpcomni.WithTalosClientFactory(talosClientFactory),
		grpcomni.WithAuditLogger(auditor),
	)

	_, err := server.MachinePowerOff(ctx, &management.MachinePowerOffRequest{MachineId: machineID})
	require.ErrorIs(t, err, auditor.err)

	require.True(t, talosClientFactory.machineCtx.captured)
	require.True(t, talosClientFactory.machineCtx.internal)
	require.True(t, talosClientFactory.machineCtx.hasRole)
	require.Equal(t, role.Reader, talosClientFactory.machineCtx.role) // the access policy allows the call, it does not change the role of the user

	require.True(t, auditor.ctx.captured)
	require.False(t, auditor.ctx.internal)
	require.True(t, auditor.ctx.hasRole)
	require.Equal(t, role.Reader, auditor.ctx.role)
	require.Equal(t, "machine.MachineService/Shutdown", auditor.fullMethod)
	require.Equal(t, clusterID, auditor.clusterID)
	require.Equal(t, machineID, auditor.nodeID)
}

func newManagementPowerTestState(t *testing.T, clusterID, identityID, machineID string) state.State {
	runtimeState, err := omniruntime.NewTestState(zaptest.NewLogger(t))
	require.NoError(t, err)

	st := runtimeState.Default()
	ctx := actor.MarkContextAsInternalActor(t.Context())

	clusterMachine := omnires.NewClusterMachine(machineID)
	clusterMachine.Metadata().Labels().Set(omnires.LabelCluster, clusterID)
	require.NoError(t, st.Create(ctx, clusterMachine))

	require.NoError(t, st.Create(ctx, siderolinkres.NewLink(machineID, &specs.SiderolinkSpec{})))
	require.NoError(t, st.Create(ctx, authres.NewIdentity(identityID)))

	accessPolicy := authres.NewAccessPolicy()
	accessPolicy.TypedSpec().Value.Rules = []*specs.AccessPolicyRule{
		{
			Users:    []string{identityID},
			Clusters: []string{clusterID},
			Role:     string(role.Operator),
		},
	}

	require.NoError(t, st.Create(ctx, accessPolicy))

	return st
}

func managementPowerTestContext(ctx context.Context, identityID string, r role.Role) context.Context {
	ctx = ctxstore.WithValue(ctx, auth.IdentityContextKey{Identity: identityID})
	ctx = ctxstore.WithValue(ctx, auth.RoleContextKey{Role: r})

	return ctx
}

type capturingTalosClientFactory struct {
	machineCtx capturedContext
}

func (c *capturingTalosClientFactory) GetForCluster(context.Context, string) (*talosruntime.Client, error) {
	return nil, errors.New("not implemented")
}

func (c *capturingTalosClientFactory) GetMaintenance(context.Context, string) (*talosruntime.Client, error) {
	return nil, errors.New("not implemented")
}

func (c *capturingTalosClientFactory) GetForMachine(ctx context.Context, _ string) (*talosruntime.Client, error) {
	c.machineCtx = captureContext(ctx)

	return talosruntime.NewClient(nil, "", ""), nil
}

type capturingAuditLogger struct {
	err                  error
	fullMethod           string
	clusterID            string
	nodeID               string
	kubeconfigIssuances  []auditlog.KubeconfigIssuance
	talosconfigIssuances []auditlog.TalosconfigIssuance
	ctx                  capturedContext
}

func (c *capturingAuditLogger) Reader(context.Context, auditlog.ReadFilters) (auditlog.Reader, error) {
	return nil, errors.New("not implemented")
}

func (c *capturingAuditLogger) AuditOIDCAuthentication(context.Context, auditlog.OIDCAuthentication) error {
	return nil
}

func (c *capturingAuditLogger) AuditAuditLogAccess(context.Context, auditlog.ReadFilters) error {
	return nil
}

func (c *capturingAuditLogger) AuditKubeconfigIssuance(_ context.Context, issuance auditlog.KubeconfigIssuance) error {
	c.kubeconfigIssuances = append(c.kubeconfigIssuances, issuance)

	return c.err
}

func (c *capturingAuditLogger) AuditTalosconfigIssuance(_ context.Context, issuance auditlog.TalosconfigIssuance) error {
	c.talosconfigIssuances = append(c.talosconfigIssuances, issuance)

	return c.err
}

func (c *capturingAuditLogger) AuditAuditLogFollow(context.Context, int64, int64) error {
	return nil
}

func (c *capturingAuditLogger) FollowStart(context.Context, int64) (int64, error) {
	return 0, errors.New("not implemented")
}

func (c *capturingAuditLogger) FollowBatch(context.Context, int64, int64) ([]auditlog.Entry, error) {
	return nil, errors.New("not implemented")
}

func (c *capturingAuditLogger) FollowSubscribe() (<-chan struct{}, func()) {
	return nil, func() {}
}

func (c *capturingAuditLogger) AuditTalosAccess(ctx context.Context, access auditlog.TalosAccess) error {
	c.ctx = captureContext(ctx)
	c.fullMethod = access.FullMethodName
	c.clusterID = access.ClusterName
	c.nodeID = access.MachineIP

	return c.err
}

type capturedContext struct {
	role     role.Role
	captured bool
	internal bool
	hasRole  bool
}

func captureContext(ctx context.Context) capturedContext {
	roleVal, ok := ctxstore.Value[auth.RoleContextKey](ctx)

	return capturedContext{
		captured: true,
		internal: actor.ContextIsInternalActor(ctx),
		hasRole:  ok,
		role:     roleVal.Role,
	}
}
