// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

// Package hooks define a set of hooks that can be used to audit events in the system.
package hooks

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/cosi-project/runtime/pkg/resource"
	"github.com/cosi-project/runtime/pkg/state"
	"github.com/siderolabs/gen/xslices"

	"github.com/siderolabs/omni/client/api/omni/specs"
	"github.com/siderolabs/omni/client/pkg/access/role"
	"github.com/siderolabs/omni/client/pkg/jointoken"
	"github.com/siderolabs/omni/client/pkg/omni/resources/auth"
	"github.com/siderolabs/omni/client/pkg/omni/resources/common"
	"github.com/siderolabs/omni/client/pkg/omni/resources/oidc"
	"github.com/siderolabs/omni/client/pkg/omni/resources/omni"
	"github.com/siderolabs/omni/client/pkg/omni/resources/siderolink"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/audit"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/audit/auditlog"
)

// Init initializes the audit hooks.
func Init(a *audit.Log) {
	audit.ShouldLogCreate(a, auth.PublicKeyType, publicKeyCreate, audit.WithInternalAgent())
	audit.ShouldLogUpdate(a, auth.PublicKeyType, publicKeyUpdate, audit.WithInternalAgent())
	audit.ShouldLogUpdateWithConflicts(a, auth.PublicKeyType, publicKeyUpdate, audit.WithInternalAgent())
	audit.ShouldLogDestroy(a, auth.PublicKeyType, publicKeyDestroy, audit.WithInternalAgent())

	audit.ShouldLogCreate(a, auth.UserType, userCreate, audit.WithInternalAgent())
	audit.ShouldLogUpdate(a, auth.UserType, userUpdate, audit.WithInternalAgent())
	audit.ShouldLogUpdateWithConflicts(a, auth.UserType, userUpdate, audit.WithInternalAgent())
	audit.ShouldLogDestroy(a, auth.UserType, userDestroy, audit.WithInternalAgent())

	audit.ShouldLogCreate(a, auth.IdentityType, identityCreate, audit.WithInternalAgent())
	audit.ShouldLogUpdate(a, auth.IdentityType, identityUpdate, audit.WithInternalAgent())
	audit.ShouldLogUpdateWithConflicts(a, auth.IdentityType, identityUpdate, audit.WithInternalAgent())
	audit.ShouldLogDestroy(a, auth.IdentityType, identityDestroy, audit.WithInternalAgent())

	audit.ShouldLogCreate(a, omni.MachineType, machineCreate, audit.WithInternalAgent())
	audit.ShouldLogUpdate(a, omni.MachineType, machineUpdate, audit.WithInternalAgent())
	audit.ShouldLogUpdateWithConflicts(a, omni.MachineType, machineUpdate, audit.WithInternalAgent())
	audit.ShouldLogDestroy(a, omni.MachineType, machineDestroy, audit.WithInternalAgent())

	audit.ShouldLogCreate(a, omni.MachineLabelsType, machineLabelsCreate, audit.WithInternalAgent())
	audit.ShouldLogUpdate(a, omni.MachineLabelsType, machineLabelsUpdate, audit.WithInternalAgent())
	audit.ShouldLogUpdateWithConflicts(a, omni.MachineLabelsType, machineLabelsUpdate, audit.WithInternalAgent())
	audit.ShouldLogDestroy(a, omni.MachineLabelsType, machineLabelsDestroy, audit.WithInternalAgent())

	audit.ShouldLogCreate(a, auth.AccessPolicyType, accessPolicyCreate, audit.WithInternalAgent())
	audit.ShouldLogUpdate(a, auth.AccessPolicyType, accessPolicyUpdate, audit.WithInternalAgent())
	audit.ShouldLogUpdateWithConflicts(a, auth.AccessPolicyType, accessPolicyUpdate, audit.WithInternalAgent())
	audit.ShouldLogDestroy(a, auth.AccessPolicyType, accessPolicyDestroy, audit.WithInternalAgent())

	audit.ShouldLogCreate(a, omni.ClusterType, clusterCreate, audit.WithInternalAgent())
	audit.ShouldLogUpdate(a, omni.ClusterType, clusterUpdate, audit.WithInternalAgent())
	audit.ShouldLogUpdateWithConflicts(a, omni.ClusterType, clusterUpdate, audit.WithInternalAgent())
	audit.ShouldLogDestroy(a, omni.ClusterType, clusterDestroy, audit.WithInternalAgent())

	audit.ShouldLogCreate(a, omni.MachineSetType, machineSetCreate, audit.WithInternalAgent())
	audit.ShouldLogUpdate(a, omni.MachineSetType, machineSetUpdate, audit.WithInternalAgent())
	audit.ShouldLogUpdateWithConflicts(a, omni.MachineSetType, machineSetUpdate, audit.WithInternalAgent())
	audit.ShouldLogDestroy(a, omni.MachineSetType, machineSetDestroy, audit.WithInternalAgent())

	audit.ShouldLogCreate(a, omni.MachineSetNodeType, machineSetNodeCreate, audit.WithInternalAgent())
	audit.ShouldLogUpdate(a, omni.MachineSetNodeType, machineSetNodeUpdate, audit.WithInternalAgent())
	audit.ShouldLogUpdateWithConflicts(a, omni.MachineSetNodeType, machineSetNodeUpdate, audit.WithInternalAgent())
	audit.ShouldLogDestroy(a, omni.MachineSetNodeType, machineSetNodeDestroy, audit.WithInternalAgent())

	audit.ShouldLogCreate(a, omni.ConfigPatchType, configPatchCreate, audit.WithInternalAgent())
	audit.ShouldLogUpdate(a, omni.ConfigPatchType, configPatchUpdate, audit.WithInternalAgent())
	audit.ShouldLogUpdateWithConflicts(a, omni.ConfigPatchType, configPatchUpdate, audit.WithInternalAgent())
	audit.ShouldLogDestroy(a, omni.ConfigPatchType, configPatchDestroy, audit.WithInternalAgent())

	audit.ShouldLogCreate(a, omni.MachineConfigDiffType, machineConfigDiffCreate, audit.WithInternalAgent())

	audit.ShouldLogCreate(a, auth.EulaAcceptanceType, eulaAcceptanceCreate, audit.WithInternalAgent())
	audit.ShouldLogUpdate(a, auth.EulaAcceptanceType, eulaAcceptanceUpdate, audit.WithInternalAgent())
	audit.ShouldLogUpdateWithConflicts(a, auth.EulaAcceptanceType, eulaAcceptanceUpdate, audit.WithInternalAgent())

	emptyCreateFunc := func(_ context.Context, _ *auditlog.Data, _ resource.Resource, _ ...state.CreateOption) error {
		return nil
	}
	emptyUpdateFunc := func(_ context.Context, _ *auditlog.Data, _, _ resource.Resource, _ ...state.UpdateOption) error {
		return nil
	}
	emptyDestroyFunc := func(_ context.Context, _ *auditlog.Data, _ resource.Pointer, _ ...state.DestroyOption) error {
		return nil
	}

	// ImportedClusterSecrets is not user-managed (only create and destroy are exposed),
	// so it is not covered by the user-managed loop below. Register explicit create and
	// destroy hooks so the rare manual import still appears in the audit log.
	audit.ShouldLogCreate(a, omni.ImportedClusterSecretsType, emptyCreateFunc, audit.WithInternalAgent())
	audit.ShouldLogDestroy(a, omni.ImportedClusterSecretsType, emptyDestroyFunc, audit.WithInternalAgent())

	// Link is created by Omni when a machine joins, so it is not user-managed, but users
	// can destroy it to detach a machine. Register an explicit destroy hook so user-driven
	// machine removals are audited.
	audit.ShouldLogDestroy(a, siderolink.LinkType, emptyDestroyFunc, audit.WithInternalAgent())

	// The JWT signing keys are generated by Omni itself, and users can only destroy them,
	// to invalidate the tokens signed by a key. The update hook covers teardowns: a teardown
	// alone already stops the key from being trusted, and as no controller completes the
	// destroy for this type, it would otherwise leave no audit trace. The hooks are
	// deliberately not marked to log the internal actor, so the periodic key rotation stays
	// out of the audit log.
	audit.ShouldLogUpdate(a, oidc.JWTPublicKeyType, emptyUpdateFunc)
	audit.ShouldLogDestroy(a, oidc.JWTPublicKeyType, emptyDestroyFunc)

	// JoinToken create must go through the management.CreateJoinToken API (other verbs run
	// directly against state). It is not user-managed, so register the full set of hooks
	// explicitly so all join-token operations are audited.
	//
	// The ID of a join token is the token itself, so the log carries its fingerprint instead,
	// the same value JoinTokenStatus has in its fingerprint label.
	joinTokenFingerprint := audit.WithResourceID(jointoken.Fingerprint)

	audit.ShouldLogCreate(a, siderolink.JoinTokenType, emptyCreateFunc, audit.WithInternalAgent(), joinTokenFingerprint)
	audit.ShouldLogUpdate(a, siderolink.JoinTokenType, emptyUpdateFunc, audit.WithInternalAgent(), joinTokenFingerprint)
	audit.ShouldLogUpdateWithConflicts(a, siderolink.JoinTokenType, emptyUpdateFunc, audit.WithInternalAgent(), joinTokenFingerprint)
	audit.ShouldLogDestroy(a, siderolink.JoinTokenType, emptyDestroyFunc, audit.WithInternalAgent(), joinTokenFingerprint)

	customLoggedResourceTypes := xslices.ToSet(slices.Concat(a.CreateHooksResourceTypes(), a.UpdateHooksResourceTypes(), a.DestroyHooksResourceTypes()))

	userManagedResourceTypes := common.UserManagedResourceTypes
	for _, rt := range userManagedResourceTypes {
		if _, ok := customLoggedResourceTypes[rt]; ok {
			continue
		}

		audit.ShouldLogCreate(a, rt, emptyCreateFunc, audit.WithInternalAgent())
		audit.ShouldLogUpdate(a, rt, emptyUpdateFunc, audit.WithInternalAgent())
		audit.ShouldLogUpdateWithConflicts(a, rt, emptyUpdateFunc, audit.WithInternalAgent())
		audit.ShouldLogDestroy(a, rt, emptyDestroyFunc, audit.WithInternalAgent())
	}
}

func publicKeyCreate(_ context.Context, data *auditlog.Data, res resource.Resource, _ ...state.CreateOption) error {
	return handlePublicKey(data, res)
}

func publicKeyUpdate(_ context.Context, data *auditlog.Data, _, newRes resource.Resource, _ ...state.UpdateOption) error {
	return handlePublicKey(data, newRes)
}

func publicKeyDestroy(_ context.Context, data *auditlog.Data, ptr resource.Pointer, _ ...state.DestroyOption) error {
	data.Session.Fingerprint = ptr.ID()

	return nil
}

func handlePublicKey(data *auditlog.Data, res resource.Resource) error {
	publicKey, ok := res.(*auth.PublicKey)
	if !ok {
		return fmt.Errorf("unexpected type: %q", res.Metadata().Type())
	}

	userID, ok := res.Metadata().Labels().Get(auth.LabelPublicKeyUserID)
	if !ok {
		return errors.New("missing user ID on public key creation")
	}

	data.Session.Fingerprint = res.Metadata().ID()
	data.Session.PublicKeyExpiration = publicKey.TypedSpec().Value.GetExpiration().Seconds

	// Only set actor identity fields if not already populated by the auth interceptor.
	// When an admin manages a service account, the interceptor has already set these
	// to the admin's identity; overwriting them would incorrectly attribute the action
	// to the service account being managed.
	if data.Session.Email == "" {
		data.Session.UserID = userID
		data.Session.Email = publicKey.TypedSpec().Value.GetIdentity().GetEmail()
	}

	return nil
}

func userCreate(_ context.Context, data *auditlog.Data, res resource.Resource, _ ...state.CreateOption) error {
	return handleUser(data, res)
}

func userUpdate(_ context.Context, data *auditlog.Data, _, newRes resource.Resource, _ ...state.UpdateOption) error {
	return handleUser(data, newRes)
}

func handleUser(data *auditlog.Data, res resource.Resource) error {
	user, ok := res.(*auth.User)
	if !ok {
		return fmt.Errorf("unexpected type: %q", res.Metadata().Type())
	}

	initPtrField(&data.NewUser)

	data.NewUser.Role = role.Role(user.TypedSpec().Value.Role)
	data.NewUser.UserID = user.Metadata().ID()

	return nil
}

func userDestroy(_ context.Context, data *auditlog.Data, ptr resource.Pointer, _ ...state.DestroyOption) error {
	initPtrField(&data.NewUser)

	data.NewUser.UserID = ptr.ID()

	return nil
}

func identityCreate(_ context.Context, data *auditlog.Data, res resource.Resource, _ ...state.CreateOption) error {
	return handleIdentity(data, res)
}

func identityUpdate(_ context.Context, data *auditlog.Data, _, newRes resource.Resource, _ ...state.UpdateOption) error {
	return handleIdentity(data, newRes)
}

func handleIdentity(data *auditlog.Data, res resource.Resource) error {
	identity, ok := res.(*auth.Identity)
	if !ok {
		return fmt.Errorf("unexpected type: %q", res.Metadata().Type())
	}

	initPtrField(&data.NewUser)

	data.NewUser.Email = identity.Metadata().ID()
	data.NewUser.UserID = identity.TypedSpec().Value.GetUserId()
	data.NewUser.IsServiceAccount = isServiceAccount(identity.Metadata())

	return nil
}

func identityDestroy(_ context.Context, data *auditlog.Data, ptr resource.Pointer, _ ...state.DestroyOption) error {
	initPtrField(&data.NewUser)

	data.NewUser.Email = ptr.ID()

	md, ok := ptr.(*resource.Metadata)
	if !ok {
		return nil
	}

	data.NewUser.IsServiceAccount = isServiceAccount(md)

	return nil
}

func isServiceAccount(md *resource.Metadata) bool {
	_, isServiceAccount := md.Labels().Get(auth.LabelIdentityTypeServiceAccount)

	return isServiceAccount
}

func machineCreate(_ context.Context, data *auditlog.Data, res resource.Resource, _ ...state.CreateOption) error {
	return handleMachine(data, res)
}

func machineUpdate(_ context.Context, data *auditlog.Data, _, newRes resource.Resource, _ ...state.UpdateOption) error {
	if newRes.Metadata().Phase() != resource.PhaseTearingDown {
		return audit.ErrNoLog
	}

	return handleMachine(data, newRes)
}

func handleMachine(data *auditlog.Data, res resource.Resource) error {
	machine, ok := res.(*omni.Machine)
	if !ok {
		return fmt.Errorf("unexpected type: %q", res.Metadata().Type())
	}

	initPtrField(&data.Machine)

	data.Machine.ID = machine.Metadata().ID()
	data.Machine.IsConnected = machine.TypedSpec().Value.GetConnected()
	data.Machine.ManagementAddress = machine.TypedSpec().Value.GetManagementAddress()
	data.Machine.Labels = maps.Clone(machine.Metadata().Labels().Raw())
	data.Machine.Annotations = maps.Clone(machine.Metadata().Annotations().Raw())

	return nil
}

func machineDestroy(_ context.Context, data *auditlog.Data, ptr resource.Pointer, _ ...state.DestroyOption) error {
	initPtrField(&data.Machine)

	data.Machine.ID = ptr.ID()

	md, ok := ptr.(*resource.Metadata)
	if !ok {
		return nil
	}

	data.Machine.Labels = maps.Clone(md.Labels().Raw())
	data.Machine.Annotations = maps.Clone(md.Annotations().Raw())

	return nil
}

func machineLabelsCreate(_ context.Context, data *auditlog.Data, res resource.Resource, _ ...state.CreateOption) error {
	initPtrField(&data.MachineLabels)

	data.MachineLabels.ID = res.Metadata().ID()
	data.MachineLabels.Labels = maps.Clone(res.Metadata().Labels().Raw())
	data.MachineLabels.Annotations = maps.Clone(res.Metadata().Annotations().Raw())

	return nil
}

func machineLabelsUpdate(_ context.Context, data *auditlog.Data, _, newRes resource.Resource, _ ...state.UpdateOption) error {
	initPtrField(&data.MachineLabels)

	data.MachineLabels.ID = newRes.Metadata().ID()
	data.MachineLabels.Labels = maps.Clone(newRes.Metadata().Labels().Raw())
	data.MachineLabels.Annotations = maps.Clone(newRes.Metadata().Annotations().Raw())

	return nil
}

func machineLabelsDestroy(_ context.Context, data *auditlog.Data, ptr resource.Pointer, _ ...state.DestroyOption) error {
	initPtrField(&data.MachineLabels)

	data.MachineLabels.ID = ptr.ID()

	return nil
}

func eulaAcceptanceCreate(_ context.Context, data *auditlog.Data, res resource.Resource, _ ...state.CreateOption) error {
	return handleEulaAcceptance(data, res)
}

func eulaAcceptanceUpdate(_ context.Context, data *auditlog.Data, _, newRes resource.Resource, _ ...state.UpdateOption) error {
	return handleEulaAcceptance(data, newRes)
}

func handleEulaAcceptance(data *auditlog.Data, res resource.Resource) error {
	eulaAcceptance, ok := res.(*auth.EulaAcceptance)
	if !ok {
		return fmt.Errorf("unexpected type: %q", res.Metadata().Type())
	}

	initPtrField(&data.EulaAcceptance)

	data.EulaAcceptance.Name = eulaAcceptance.TypedSpec().Value.AcceptedByName
	data.EulaAcceptance.Email = eulaAcceptance.TypedSpec().Value.AcceptedByEmail

	return nil
}

func accessPolicyCreate(_ context.Context, data *auditlog.Data, res resource.Resource, _ ...state.CreateOption) error {
	return handleAccessPolicy(data, res)
}

func accessPolicyUpdate(_ context.Context, data *auditlog.Data, _, newRes resource.Resource, _ ...state.UpdateOption) error {
	return handleAccessPolicy(data, newRes)
}

func handleAccessPolicy(data *auditlog.Data, res resource.Resource) error {
	accessPolicy, ok := res.(*auth.AccessPolicy)
	if !ok {
		return fmt.Errorf("unexpected type: %q", res.Metadata().Type())
	}

	initPtrField(&data.AccessPolicy)

	data.AccessPolicy.ID = res.Metadata().ID()
	data.AccessPolicy.ClusterGroups = accessPolicy.TypedSpec().Value.GetClusterGroups()
	data.AccessPolicy.UserGroups = accessPolicy.TypedSpec().Value.GetUserGroups()
	data.AccessPolicy.Rules = accessPolicy.TypedSpec().Value.GetRules()
	data.AccessPolicy.Tests = accessPolicy.TypedSpec().Value.GetTests()

	return nil
}

func accessPolicyDestroy(_ context.Context, data *auditlog.Data, ptr resource.Pointer, _ ...state.DestroyOption) error {
	initPtrField(&data.AccessPolicy)

	data.AccessPolicy.ID = ptr.ID()

	return nil
}

func clusterCreate(_ context.Context, data *auditlog.Data, res resource.Resource, _ ...state.CreateOption) error {
	return handleCluster(data, res)
}

func clusterUpdate(_ context.Context, data *auditlog.Data, _, newRes resource.Resource, _ ...state.UpdateOption) error {
	return handleCluster(data, newRes)
}

func handleCluster(data *auditlog.Data, res resource.Resource) error {
	cluster, ok := res.(*omni.Cluster)
	if !ok {
		return fmt.Errorf("unexpected type: %q", res.Metadata().Type())
	}

	initPtrField(&data.Cluster)

	data.Cluster.ID = res.Metadata().ID()
	data.Cluster.BackupConfiguration = cluster.TypedSpec().Value.GetBackupConfiguration()
	data.Cluster.Features = cluster.TypedSpec().Value.GetFeatures()
	data.Cluster.SecretsOptions = cluster.TypedSpec().Value.GetSecretsOptions()
	data.Cluster.KubernetesVersion = cluster.TypedSpec().Value.GetKubernetesVersion()
	data.Cluster.TalosVersion = cluster.TypedSpec().Value.GetTalosVersion()
	data.Cluster.Labels = maps.Clone(cluster.Metadata().Labels().Raw())
	data.Cluster.Annotations = maps.Clone(cluster.Metadata().Annotations().Raw())

	return nil
}

func clusterDestroy(_ context.Context, data *auditlog.Data, ptr resource.Pointer, _ ...state.DestroyOption) error {
	initPtrField(&data.Cluster)

	data.Cluster.ID = ptr.ID()

	return nil
}

func machineSetCreate(_ context.Context, data *auditlog.Data, res resource.Resource, _ ...state.CreateOption) error {
	return handleMachineSet(data, res, true)
}

func machineSetUpdate(_ context.Context, data *auditlog.Data, _, newRes resource.Resource, _ ...state.UpdateOption) error {
	return handleMachineSet(data, newRes, newRes.Metadata().Owner() == "")
}

func handleMachineSet(data *auditlog.Data, res resource.Resource, emptyOwner bool) error {
	machineSet, ok := res.(*omni.MachineSet)
	if !ok {
		return fmt.Errorf("unexpected type: %q", res.Metadata().Type())
	}

	if !emptyOwner {
		return audit.ErrNoLog
	}

	initPtrField(&data.MachineSet)

	data.MachineSet.ID = res.Metadata().ID()
	data.MachineSet.UpdateStrategy = machineSet.TypedSpec().Value.GetUpdateStrategy().String()
	data.MachineSet.MachineAllocation = omni.GetMachineAllocation(machineSet)
	data.MachineSet.BootstrapSpec = machineSet.TypedSpec().Value.GetBootstrapSpec()
	data.MachineSet.DeleteStrategy = machineSet.TypedSpec().Value.GetDeleteStrategy().String()
	data.MachineSet.UpdateStrategyConfig = machineSet.TypedSpec().Value.GetUpdateStrategyConfig()
	data.MachineSet.DeleteStrategyConfig = machineSet.TypedSpec().Value.GetDeleteStrategyConfig()
	data.MachineSet.Labels = maps.Clone(machineSet.Metadata().Labels().Raw())
	data.MachineSet.Annotations = maps.Clone(machineSet.Metadata().Annotations().Raw())
	data.MachineSet.ClusterID, _ = machineSet.Metadata().Labels().Get(omni.LabelCluster)

	return nil
}

func machineSetDestroy(_ context.Context, data *auditlog.Data, ptr resource.Pointer, _ ...state.DestroyOption) error {
	initPtrField(&data.MachineSet)

	data.MachineSet.ID = ptr.ID()

	// We cannot extract ClusterID without reading the resource, so we skip it here.

	return nil
}

func machineSetNodeCreate(_ context.Context, data *auditlog.Data, res resource.Resource, _ ...state.CreateOption) error {
	return handleMachineSetNode(data, res, true)
}

func machineSetNodeUpdate(_ context.Context, data *auditlog.Data, _, newRes resource.Resource, _ ...state.UpdateOption) error {
	return handleMachineSetNode(data, newRes, newRes.Metadata().Owner() == "")
}

func handleMachineSetNode(data *auditlog.Data, res resource.Resource, emptyOwner bool) error {
	if !emptyOwner {
		return audit.ErrNoLog
	}

	initPtrField(&data.MachineSetNode)

	data.MachineSetNode.ID = res.Metadata().ID()
	data.MachineSetNode.Labels = maps.Clone(res.Metadata().Labels().Raw())
	data.MachineSetNode.Annotations = maps.Clone(res.Metadata().Annotations().Raw())
	data.MachineSetNode.ClusterID, _ = res.Metadata().Labels().Get(omni.LabelCluster)

	return nil
}

func machineSetNodeDestroy(_ context.Context, data *auditlog.Data, ptr resource.Pointer, _ ...state.DestroyOption) error {
	initPtrField(&data.MachineSetNode)

	data.MachineSetNode.ID = ptr.ID()

	// We cannot extract ClusterID without reading the resource, so we skip it here.

	return nil
}

func configPatchCreate(_ context.Context, data *auditlog.Data, res resource.Resource, _ ...state.CreateOption) error {
	return handleConfigPatch(data, res)
}

func configPatchUpdate(_ context.Context, data *auditlog.Data, _, newRes resource.Resource, _ ...state.UpdateOption) error {
	return handleConfigPatch(data, newRes)
}

func handleConfigPatch(data *auditlog.Data, res resource.Resource) error {
	configPatch, ok := res.(*omni.ConfigPatch)
	if !ok {
		return fmt.Errorf("unexpected type: %q", res.Metadata().Type())
	}

	initPtrField(&data.ConfigPatch)

	data.ConfigPatch.ID = res.Metadata().ID()
	data.ConfigPatch.Labels = maps.Clone(res.Metadata().Labels().Raw())
	data.ConfigPatch.Annotations = maps.Clone(res.Metadata().Annotations().Raw())
	data.ConfigPatch.ClusterID, _ = res.Metadata().Labels().Get(omni.LabelCluster)

	buffer, err := configPatch.TypedSpec().Value.GetUncompressedData()
	if err != nil {
		return err
	}

	defer buffer.Free()

	data.ConfigPatch.Data = string(buffer.Data())

	return nil
}

func configPatchDestroy(_ context.Context, data *auditlog.Data, ptr resource.Pointer, _ ...state.DestroyOption) error {
	initPtrField(&data.ConfigPatch)

	data.ConfigPatch.ID = ptr.ID()

	// We cannot extract ClusterID without reading the resource, so we skip it here.

	return nil
}

func machineConfigDiffCreate(_ context.Context, data *auditlog.Data, res resource.Resource, _ ...state.CreateOption) error {
	machineConfigDiff, ok := res.(*omni.MachineConfigDiff)
	if !ok {
		return fmt.Errorf("unexpected type: %q", res.Metadata().Type())
	}

	initPtrField(&data.MachineConfigDiff)

	data.MachineConfigDiff.ID = machineConfigDiff.Metadata().ID()
	data.MachineConfigDiff.ClusterID, _ = machineConfigDiff.Metadata().Labels().Get(omni.LabelCluster)

	buffer, err := machineConfigDiff.TypedSpec().Value.GetUncompressedData()
	if err != nil {
		return err
	}

	defer buffer.Free()

	data.MachineConfigDiff.Diff = string(buffer.Data())
	data.MachineConfigDiff.FromInstallImage = toAuditInstallImage(machineConfigDiff.TypedSpec().Value.FromInstallImage)
	data.MachineConfigDiff.ToInstallImage = toAuditInstallImage(machineConfigDiff.TypedSpec().Value.ToInstallImage)

	return nil
}

func toAuditInstallImage(installImage *specs.InstallImageInfo) *auditlog.InstallImage {
	if installImage == nil {
		return nil
	}

	return &auditlog.InstallImage{
		TalosVersion:     installImage.TalosVersion,
		SchematicID:      installImage.SchematicId,
		ImageFactoryHost: installImage.ImageFactoryHost,
	}
}

func initPtrField[T any](v **T) {
	if *v == nil {
		*v = new(T)
	}
}
