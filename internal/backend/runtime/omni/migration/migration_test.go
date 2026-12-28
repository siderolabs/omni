// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package migration_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/cosi-project/runtime/pkg/resource"
	rmeta "github.com/cosi-project/runtime/pkg/resource/meta"
	"github.com/cosi-project/runtime/pkg/resource/protobuf"
	"github.com/cosi-project/runtime/pkg/resource/typed"
	"github.com/cosi-project/runtime/pkg/safe"
	"github.com/cosi-project/runtime/pkg/state"
	"github.com/cosi-project/runtime/pkg/state/impl/inmem"
	"github.com/stretchr/testify/suite"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest"

	"github.com/siderolabs/omni/client/api/omni/specs"
	"github.com/siderolabs/omni/client/pkg/access/role"
	"github.com/siderolabs/omni/client/pkg/omni/resources"
	authres "github.com/siderolabs/omni/client/pkg/omni/resources/auth"
	"github.com/siderolabs/omni/client/pkg/omni/resources/infra"
	"github.com/siderolabs/omni/client/pkg/omni/resources/omni"
	"github.com/siderolabs/omni/client/pkg/omni/resources/siderolink"
	"github.com/siderolabs/omni/internal/backend/logging"
	omnictrl "github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/omni"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/omni/cluster"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/omni/clustermachine"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/omni/imagefactory"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/omni/schematic"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/migration"
)

type MigrationSuite struct {
	suite.Suite

	state   state.State
	manager *migration.Manager
	logger  *zap.Logger
}

func (suite *MigrationSuite) SetupTest() {
	suite.state = state.WrapCore(inmem.NewState())

	suite.logger = zaptest.NewLogger(suite.T())

	suite.manager = migration.NewManager(suite.state, logging.IncreaseLevel(suite.logger, zapcore.WarnLevel))
}

func (suite *MigrationSuite) TestMoveClusterTaintFromResourceToLabel() {
	ctx, cancel := context.WithTimeout(suite.T().Context(), 10*time.Second)
	defer cancel()

	clusterID := "cluster1"
	deletedClusterID := "cluster2"

	taint := omni.NewClusterTaint(clusterID)
	suite.Require().NoError(suite.state.Create(ctx, taint))

	danglingTaint := omni.NewClusterTaint(deletedClusterID)
	suite.Require().NoError(suite.state.Create(ctx, danglingTaint))

	clusterStatus := omni.NewClusterStatus(clusterID)
	suite.Require().NoError(suite.state.Create(ctx, clusterStatus, state.WithCreateOwner(omnictrl.ClusterStatusControllerName)))

	_, taintBreakGlass := clusterStatus.Metadata().Labels().Get(omni.LabelClusterTaintedByBreakGlass)
	suite.Require().False(taintBreakGlass)

	suite.manager.SetFilter(filterWith("moveClusterTaintFromResourceToLabel"))

	_, err := suite.manager.Run(ctx)
	suite.Require().NoError(err)

	clusterStatusMigrated, err := safe.ReaderGetByID[*omni.ClusterStatus](ctx, suite.state, clusterID)
	suite.Require().NoError(err)

	_, taintBreakGlass = clusterStatusMigrated.Metadata().Labels().Get(omni.LabelClusterTaintedByBreakGlass)
	suite.Require().True(taintBreakGlass)

	taintDeleted, err := safe.ReaderGetByID[*omni.ClusterTaint](ctx, suite.state, clusterID)
	suite.Require().Error(err)
	suite.Require().True(state.IsNotFoundError(err), "ClusterTaint resource should not exist after migration")
	suite.Require().Nil(taintDeleted, "ClusterTaint resource should not exist after migration")

	danglingTaintDeleted, err := safe.ReaderGetByID[*omni.ClusterTaint](ctx, suite.state, deletedClusterID)
	suite.Require().Error(err)
	suite.Require().True(state.IsNotFoundError(err), "ClusterTaint resource should not exist after migration")
	suite.Require().Nil(danglingTaintDeleted, "ClusterTaint resource should not exist after migration")
}

func (suite *MigrationSuite) TestDropExtraInputFinalizers() {
	ctx, cancel := context.WithTimeout(suite.T().Context(), 10*time.Second)
	defer cancel()

	const resourceID = "cms1"

	cms := omni.NewClusterMachineStatus(resourceID)
	cms.Metadata().Finalizers().Add("MachineSetDestroyStatusController")
	cms.Metadata().Finalizers().Add("MachineStatusController")
	cms.Metadata().Finalizers().Add("SomeOtherFinalizer")
	suite.Require().NoError(suite.state.Create(ctx, cms))

	suite.manager.SetFilter(filterWith("dropExtraInputFinalizers"))

	_, err := suite.manager.Run(ctx)
	suite.Require().NoError(err)

	cmdMigrated, err := safe.ReaderGetByID[*omni.ClusterMachineStatus](ctx, suite.state, resourceID)
	suite.Require().NoError(err)

	suite.Require().False(cmdMigrated.Metadata().Finalizers().Has("MachineSetDestroyStatusController"))
	suite.Require().False(cmdMigrated.Metadata().Finalizers().Has("MachineStatusController"))
	suite.Require().True(cmdMigrated.Metadata().Finalizers().Has("SomeOtherFinalizer"))
}

func (suite *MigrationSuite) TestMoveInfraProviderAnnotationsToLabels() {
	ctx, cancel := context.WithTimeout(suite.T().Context(), 10*time.Second)
	defer cancel()

	link1 := siderolink.NewLink("link1", &specs.SiderolinkSpec{})
	link1.Metadata().Annotations().Set(omni.LabelInfraProviderID, "test-id-1")

	link2 := siderolink.NewLink("link2", &specs.SiderolinkSpec{})
	link2.Metadata().Annotations().Set(omni.LabelInfraProviderID, "test-id-2")
	link2.Metadata().SetPhase(resource.PhaseTearingDown)

	link3 := siderolink.NewLink("link3", &specs.SiderolinkSpec{})

	machine1 := omni.NewMachine("machine1")
	machine1.Metadata().Annotations().Set(omni.LabelInfraProviderID, "test-id-3")

	suite.Require().NoError(suite.state.Create(ctx, link1))
	suite.Require().NoError(suite.state.Create(ctx, link2))
	suite.Require().NoError(suite.state.Create(ctx, link3))
	suite.Require().NoError(suite.state.Create(ctx, machine1))

	link3VersionBefore := link3.Metadata().Version()

	suite.manager.SetFilter(filterWith("moveInfraProviderAnnotationsToLabels"))

	_, err := suite.manager.Run(ctx)
	suite.Require().NoError(err)

	link1Migrated, err := suite.state.Get(ctx, link1.Metadata())
	suite.Require().NoError(err)

	link1Label, _ := link1Migrated.Metadata().Labels().Get(omni.LabelInfraProviderID)
	_, link1AnnotationOk := link1Migrated.Metadata().Annotations().Get(omni.LabelInfraProviderID)

	suite.Equal("test-id-1", link1Label)
	suite.False(link1AnnotationOk)

	link2Migrated, err := suite.state.Get(ctx, link2.Metadata())
	suite.Require().NoError(err)

	link2Label, _ := link2Migrated.Metadata().Labels().Get(omni.LabelInfraProviderID)
	_, link2AnnotationOk := link2Migrated.Metadata().Annotations().Get(omni.LabelInfraProviderID)

	suite.Equal("test-id-2", link2Label)
	suite.False(link2AnnotationOk)

	link3Migrated, err := suite.state.Get(ctx, link3.Metadata())
	suite.Require().NoError(err)

	suite.Equal(link3VersionBefore, link3Migrated.Metadata().Version(), "expected link3 to be left untouched")

	machine1Migrated, err := suite.state.Get(ctx, machine1.Metadata())
	suite.Require().NoError(err)

	machine1Label, _ := machine1Migrated.Metadata().Labels().Get(omni.LabelInfraProviderID)
	_, machine1AnnotationOk := machine1Migrated.Metadata().Annotations().Get(omni.LabelInfraProviderID)

	suite.Equal("test-id-3", machine1Label)
	suite.False(machine1AnnotationOk)
}

func (suite *MigrationSuite) TestDropSchematicConfigFinalizerFromClusterMachines() {
	ctx, cancel := context.WithTimeout(suite.T().Context(), 10*time.Second)
	defer cancel()

	cm1 := omni.NewClusterMachine("cm1")
	cm1.Metadata().Finalizers().Add(schematic.ConfigurationControllerName)
	cm1.Metadata().SetPhase(resource.PhaseTearingDown)
	suite.Require().NoError(suite.state.Create(ctx, cm1))

	cm2 := omni.NewClusterMachine("cm2")
	cm2.Metadata().Finalizers().Add(schematic.ConfigurationControllerName)
	suite.Require().NoError(cm2.Metadata().SetOwner("some-owner"))
	suite.Require().NoError(suite.state.Create(ctx, cm2, state.WithCreateOwner("some-owner")))

	cm3 := omni.NewClusterMachine("cm3")
	suite.Require().NoError(suite.state.Create(ctx, cm3))

	cm3VersionBefore := cm3.Metadata().Version()

	suite.manager.SetFilter(filterWith("dropSchematicConfigFinalizerFromClusterMachines"))

	_, err := suite.manager.Run(ctx)
	suite.Require().NoError(err)

	cm1Migrated, err := suite.state.Get(ctx, cm1.Metadata())
	suite.Require().NoError(err)

	cm2Migrated, err := suite.state.Get(ctx, cm2.Metadata())
	suite.Require().NoError(err)

	cm3Migrated, err := suite.state.Get(ctx, cm3.Metadata())
	suite.Require().NoError(err)

	suite.False(cm1Migrated.Metadata().Finalizers().Has(schematic.ConfigurationControllerName))
	suite.False(cm2Migrated.Metadata().Finalizers().Has(schematic.ConfigurationControllerName))
	suite.True(cm3VersionBefore.Equal(cm3Migrated.Metadata().Version()), "expected cm3 to be left untouched")
}

func (suite *MigrationSuite) TestDropTalosUpgradeStatusFinalizersFromSchematicConfigs() {
	ctx, cancel := context.WithTimeout(suite.T().Context(), 10*time.Second)
	defer cancel()

	ctrlName := "TalosUpgradeStatusController"

	sc1 := omni.NewSchematicConfiguration("sc1")
	sc1.Metadata().Finalizers().Add(ctrlName)
	sc1.Metadata().SetPhase(resource.PhaseTearingDown)
	suite.Require().NoError(suite.state.Create(ctx, sc1))

	sc2 := omni.NewSchematicConfiguration("sc2")
	sc2.Metadata().Finalizers().Add(ctrlName)
	suite.Require().NoError(sc2.Metadata().SetOwner("some-owner"))
	suite.Require().NoError(suite.state.Create(ctx, sc2, state.WithCreateOwner("some-owner")))

	sc3 := omni.NewSchematicConfiguration("sc3")
	suite.Require().NoError(suite.state.Create(ctx, sc3))

	sc3VersionBefore := sc3.Metadata().Version()

	suite.manager.SetFilter(filterWith("dropTalosUpgradeStatusFinalizersFromSchematicConfigs"))

	_, err := suite.manager.Run(ctx)
	suite.Require().NoError(err)

	sc1Migrated, err := suite.state.Get(ctx, sc1.Metadata())
	suite.Require().NoError(err)

	sc2Migrated, err := suite.state.Get(ctx, sc2.Metadata())
	suite.Require().NoError(err)

	sc3Migrated, err := suite.state.Get(ctx, sc3.Metadata())
	suite.Require().NoError(err)

	suite.False(sc1Migrated.Metadata().Finalizers().Has(ctrlName))
	suite.False(sc2Migrated.Metadata().Finalizers().Has(ctrlName))
	suite.True(sc3VersionBefore.Equal(sc3Migrated.Metadata().Version()), "expected sc3 to be left untouched")
}

func (suite *MigrationSuite) TestMakeMachineSetNodeOwnerEmpty() {
	ctx, cancel := context.WithTimeout(suite.T().Context(), 10*time.Second)
	defer cancel()

	labelID := "custom"

	machineSet := omni.NewMachineSet("ms1")

	msnRunning := omni.NewMachineSetNode("running", machineSet)

	msnOwned := omni.NewMachineSetNode("owned", machineSet)

	msnOwned.Metadata().Finalizers().Add("fin")
	msnOwned.Metadata().Labels().Set(labelID, "val")
	msnOwned.Metadata().Annotations().Set(labelID, "val")

	msnTearingDown := omni.NewMachineSetNode("tearingDown", machineSet)
	msnTearingDown.Metadata().SetPhase(resource.PhaseTearingDown)

	suite.Require().NoError(suite.state.Create(ctx, msnRunning))
	suite.Require().NoError(
		suite.state.Create(ctx, msnOwned,
			state.WithCreateOwner(omnictrl.NewMachineSetNodeController().ControllerName)),
	)
	suite.Require().NoError(
		suite.state.Create(ctx, msnTearingDown,
			state.WithCreateOwner(omnictrl.NewMachineSetNodeController().ControllerName)),
	)

	suite.manager.SetFilter(filterWith("makeMachineSetNodesOwnerEmpty"))

	_, err := suite.manager.Run(ctx)
	suite.Require().NoError(err)

	msnRunning, err = safe.ReaderGetByID[*omni.MachineSetNode](ctx, suite.state, msnRunning.Metadata().ID())
	suite.Require().NoError(err)

	msnOwned, err = safe.ReaderGetByID[*omni.MachineSetNode](ctx, suite.state, msnOwned.Metadata().ID())
	suite.Require().NoError(err)

	msnTearingDown, err = safe.ReaderGetByID[*omni.MachineSetNode](ctx, suite.state, msnTearingDown.Metadata().ID())
	suite.Require().NoError(err)

	_, labelSet := msnRunning.Metadata().Labels().Get(omni.LabelManagedByMachineSetNodeController)
	suite.Assert().False(labelSet)

	_, labelSet = msnOwned.Metadata().Labels().Get(omni.LabelManagedByMachineSetNodeController)
	suite.Assert().True(labelSet)
	suite.Assert().Empty(msnOwned.Metadata().Owner())

	val, _ := msnOwned.Metadata().Annotations().Get(labelID)
	suite.Assert().Equal("val", val)
	val, _ = msnOwned.Metadata().Annotations().Get(labelID)
	suite.Assert().Equal("val", val)

	suite.Assert().False(msnOwned.Metadata().Finalizers().Empty())

	_, labelSet = msnTearingDown.Metadata().Labels().Get(omni.LabelManagedByMachineSetNodeController)
	suite.Assert().True(labelSet)
	suite.Assert().Empty(msnTearingDown.Metadata().Owner())
	suite.Assert().Equal(resource.PhaseTearingDown, msnTearingDown.Metadata().Phase())
}

func (suite *MigrationSuite) TestChangeClusterMachineConfigPatchesOwner() {
	ctx, cancel := context.WithTimeout(suite.T().Context(), 10*time.Second)
	defer cancel()

	labelID := "custom"

	cmcpRunning := omni.NewClusterMachineConfigPatches("owned")

	cmcpRunning.Metadata().Finalizers().Add("fin")
	cmcpRunning.Metadata().Labels().Set(labelID, "val")
	cmcpRunning.Metadata().Annotations().Set(labelID, "val")

	cmcpTearingDown := omni.NewClusterMachineConfigPatches("tearingDown")
	cmcpTearingDown.Metadata().SetPhase(resource.PhaseTearingDown)

	suite.Require().NoError(
		suite.state.Create(ctx, cmcpRunning,
			state.WithCreateOwner(omnictrl.NewMachineSetStatusController().ControllerName)),
	)
	suite.Require().NoError(
		suite.state.Create(ctx, cmcpTearingDown,
			state.WithCreateOwner(omnictrl.NewMachineSetStatusController().ControllerName)),
	)

	suite.manager.SetFilter(filterWith("changeClusterMachineConfigPatchesOwner"))

	_, err := suite.manager.Run(ctx)

	suite.Require().NoError(err)

	cmcpRunning, err = safe.ReaderGetByID[*omni.ClusterMachineConfigPatches](ctx, suite.state, cmcpRunning.Metadata().ID())
	suite.Require().NoError(err)

	cmcpTearingDown, err = safe.ReaderGetByID[*omni.ClusterMachineConfigPatches](ctx, suite.state, cmcpTearingDown.Metadata().ID())
	suite.Require().NoError(err)

	owner := clustermachine.NewConfigPatchesController().ControllerName

	suite.Assert().Equal(owner, cmcpRunning.Metadata().Owner())

	val, _ := cmcpRunning.Metadata().Annotations().Get(labelID)
	suite.Assert().Equal("val", val)
	val, _ = cmcpRunning.Metadata().Annotations().Get(labelID)
	suite.Assert().Equal("val", val)

	suite.Assert().False(cmcpRunning.Metadata().Finalizers().Empty())

	suite.Assert().Equal(owner, cmcpTearingDown.Metadata().Owner())
	suite.Assert().Equal(resource.PhaseTearingDown, cmcpTearingDown.Metadata().Phase())
}

// TestChangeImageFactoryAuthOwner covers adopting the credentials that the Omni startup path used to
// write unowned into the controller that maintains them now. Without this the controller can never
// modify them, and no factory credentials are provisioned at all.
func (suite *MigrationSuite) TestChangeImageFactoryAuthOwner() {
	ctx, cancel := context.WithTimeout(suite.T().Context(), 10*time.Second)
	defer cancel()

	unowned := omni.NewImageFactoryAuth("https://factory.example.com")
	unowned.TypedSpec().Value.Username = "factory-user"
	unowned.TypedSpec().Value.Password = "factory-pass"

	suite.Require().NoError(suite.state.Create(ctx, unowned))

	// A resource already owned by the controller must survive untouched.
	alreadyOwned := omni.NewImageFactoryAuth("https://secondary.example.com")
	suite.Require().NoError(alreadyOwned.Metadata().SetOwner(imagefactory.AuthControllerName))
	suite.Require().NoError(suite.state.Create(ctx, alreadyOwned, state.WithCreateOwner(imagefactory.AuthControllerName)))

	suite.manager.SetFilter(filterWith("changeImageFactoryAuthOwner"))

	_, err := suite.manager.Run(ctx)
	suite.Require().NoError(err)

	adopted, err := safe.ReaderGetByID[*omni.ImageFactoryAuth](ctx, suite.state, unowned.Metadata().ID())
	suite.Require().NoError(err)

	suite.Assert().Equal(imagefactory.AuthControllerName, adopted.Metadata().Owner())
	suite.Assert().Equal("factory-user", adopted.TypedSpec().Value.GetUsername())
	suite.Assert().Equal("factory-pass", adopted.TypedSpec().Value.GetPassword())

	untouched, err := safe.ReaderGetByID[*omni.ImageFactoryAuth](ctx, suite.state, alreadyOwned.Metadata().ID())
	suite.Require().NoError(err)

	suite.Assert().Equal(imagefactory.AuthControllerName, untouched.Metadata().Owner())
	suite.Assert().Equal(alreadyOwned.Metadata().Version(), untouched.Metadata().Version())
}

func (suite *MigrationSuite) TestMigrateSAMLLabelRulesToIdentityLabelRules() {
	ctx, cancel := context.WithTimeout(suite.T().Context(), 10*time.Second)
	defer cancel()

	current := authres.NewSAMLLabelRule("current") //nolint:staticcheck
	current.TypedSpec().Value.MatchLabels = []string{"saml.omni.sidero.dev/role/admins"}
	current.TypedSpec().Value.AssignRole = string(role.Operator)
	current.TypedSpec().Value.UpdateOnEachLogin = true

	suite.Require().NoError(suite.state.Create(ctx, current))

	legacy := authres.NewSAMLLabelRule("legacy") //nolint:staticcheck
	legacy.TypedSpec().Value.MatchLabels = []string{"saml.omni.sidero.dev/role/readers"}
	legacy.TypedSpec().Value.AssignRoleOnRegistration = string(role.Reader) //nolint:staticcheck

	suite.Require().NoError(suite.state.Create(ctx, legacy))

	// an owner and a finalizer must not block the migration
	owned := authres.NewSAMLLabelRule("owned") //nolint:staticcheck
	owned.TypedSpec().Value.AssignRole = string(role.Admin)
	owned.Metadata().Finalizers().Add("SomeController")
	suite.Require().NoError(owned.Metadata().SetOwner("SomeController"))

	suite.Require().NoError(suite.state.Create(ctx, owned, state.WithCreateOwner("SomeController")))

	// a rule being torn down is destroyed, not carried over
	tearingDown := authres.NewSAMLLabelRule("tearing-down") //nolint:staticcheck
	tearingDown.TypedSpec().Value.AssignRole = string(role.Admin)
	tearingDown.Metadata().Finalizers().Add("SomeController")

	suite.Require().NoError(suite.state.Create(ctx, tearingDown))

	_, err := suite.state.Teardown(ctx, tearingDown.Metadata())
	suite.Require().NoError(err)

	suite.manager.SetFilter(filterWith("migrateSAMLLabelRulesToIdentityLabelRules"))

	_, err = suite.manager.Run(ctx)
	suite.Require().NoError(err)

	migratedCurrent, err := safe.ReaderGetByID[*authres.IdentityLabelRule](ctx, suite.state, "current")
	suite.Require().NoError(err)

	suite.Assert().Equal([]string{"saml.omni.sidero.dev/role/admins"}, migratedCurrent.TypedSpec().Value.MatchLabels)
	suite.Assert().Equal(string(role.Operator), migratedCurrent.TypedSpec().Value.AssignRole)
	suite.Assert().True(migratedCurrent.TypedSpec().Value.UpdateOnEachLogin)

	migratedLegacy, err := safe.ReaderGetByID[*authres.IdentityLabelRule](ctx, suite.state, "legacy")
	suite.Require().NoError(err)

	suite.Assert().Equal(string(role.Reader), migratedLegacy.TypedSpec().Value.AssignRole)
	suite.Assert().False(migratedLegacy.TypedSpec().Value.UpdateOnEachLogin)

	migratedOwned, err := safe.ReaderGetByID[*authres.IdentityLabelRule](ctx, suite.state, "owned")
	suite.Require().NoError(err)

	suite.Assert().Equal(string(role.Admin), migratedOwned.TypedSpec().Value.AssignRole)

	_, err = safe.ReaderGetByID[*authres.IdentityLabelRule](ctx, suite.state, "tearing-down")
	suite.Assert().True(state.IsNotFoundError(err))

	samlLabelRules, err := safe.ReaderListAll[*authres.SAMLLabelRule](ctx, suite.state) //nolint:staticcheck
	suite.Require().NoError(err)

	suite.Assert().Zero(samlLabelRules.Len())
}

func (suite *MigrationSuite) TestFillLinkTalosVersions() {
	ctx, cancel := context.WithTimeout(suite.T().Context(), 10*time.Second)
	suite.T().Cleanup(cancel)

	createLink := func(id, talosVersion string) {
		suite.Require().NoError(suite.state.Create(ctx, siderolink.NewLink(id, &specs.SiderolinkSpec{TalosVersion: talosVersion})))
	}

	createMachineStatus := func(id, talosVersion string) {
		machineStatus := omni.NewMachineStatus(id)
		machineStatus.TypedSpec().Value.TalosVersion = talosVersion

		suite.Require().NoError(suite.state.Create(ctx, machineStatus))
	}

	createLink("empty", "")
	createMachineStatus("empty", "v1.2.0")

	createLink("set", "v1.9.0")
	createMachineStatus("set", "v1.8.0")

	createLink("no-machine-status", "")

	suite.manager.SetFilter(filterWith("fillLinkTalosVersions"))

	_, err := suite.manager.Run(ctx)
	suite.Require().NoError(err)

	for id, expected := range map[string]string{"empty": "v1.2.0", "set": "v1.9.0", "no-machine-status": ""} {
		link, err := safe.ReaderGetByID[*siderolink.Link](ctx, suite.state, id)
		suite.Require().NoError(err)

		suite.Assert().Equal(expected, link.TypedSpec().Value.TalosVersion, id)
	}
}

func (suite *MigrationSuite) TestClusterConfigVersionsToContracts() {
	ctx, cancel := context.WithTimeout(suite.T().Context(), 10*time.Second)
	suite.T().Cleanup(cancel)

	createClusterConfigVersion := func(id, version string) {
		clusterConfigVersion := omni.NewClusterConfigVersion(id)
		clusterConfigVersion.TypedSpec().Value.Version = version

		suite.Require().NoError(suite.state.Create(ctx, clusterConfigVersion, state.WithCreateOwner(cluster.NewConfigVersionController().Name())))
	}

	createClusterConfigVersion("talos-version", "v1.13.5")
	createClusterConfigVersion("empty", "")

	suite.manager.SetFilter(filterWith("clusterConfigVersionsToContracts"))

	_, err := suite.manager.Run(ctx)
	suite.Require().NoError(err)

	for id, expected := range map[string]string{
		"talos-version": "v1.13",
		"empty":         "",
	} {
		clusterConfigVersion, err := safe.ReaderGetByID[*omni.ClusterConfigVersion](ctx, suite.state, id)
		suite.Require().NoError(err)

		suite.Assert().Equal(expected, clusterConfigVersion.TypedSpec().Value.Version, id)
		suite.Assert().Equal(expected, clusterConfigVersion.TypedSpec().Value.InitialVersion, id)
	}
}

func (suite *MigrationSuite) TestDropSchematicResource() {
	ctx, cancel := context.WithTimeout(suite.T().Context(), 10*time.Second)
	defer cancel()

	suite.Require().NoError(suite.state.Create(ctx, newTestSchematic(resources.DefaultNamespace, "schematic1")))
	suite.Require().NoError(suite.state.Create(ctx, newTestSchematic(resources.DefaultNamespace, "schematic2")))

	withFinalizer := newTestSchematic(resources.EphemeralNamespace, "schematic3")
	withFinalizer.Metadata().Finalizers().Add("StaleController")
	suite.Require().NoError(suite.state.Create(ctx, withFinalizer))

	suite.manager.SetFilter(filterWith("dropSchematicResource"))

	_, err := suite.manager.Run(ctx)
	suite.Require().NoError(err)

	for _, ns := range []resource.Namespace{resources.DefaultNamespace, resources.EphemeralNamespace} {
		list, err := suite.state.List(ctx, resource.NewMetadata(ns, testSchematicType, "", resource.VersionUndefined))
		suite.Require().NoError(err)
		suite.Assert().Emptyf(list.Items, "expected no schematics in %s namespace after migration", ns)
	}
}

func (suite *MigrationSuite) TestCreateIdentityLastActiveForExistingIdentities() {
	ctx, cancel := context.WithTimeout(suite.T().Context(), 10*time.Second)
	defer cancel()

	user := authres.NewIdentity("user@example.com")
	user.TypedSpec().Value.UserId = "user-1"
	user.Metadata().Labels().Set(authres.LabelIdentityUserID, "user-1")
	suite.Require().NoError(suite.state.Create(ctx, user))

	sa := authres.NewIdentity("sa@serviceaccount.omni.sidero.dev")
	sa.TypedSpec().Value.UserId = "sa-1"
	sa.Metadata().Labels().Set(authres.LabelIdentityUserID, "sa-1")
	sa.Metadata().Labels().Set(authres.LabelIdentityTypeServiceAccount, "")
	suite.Require().NoError(suite.state.Create(ctx, sa))

	suite.manager.SetFilter(filterWith("createIdentityLastActiveForExistingIdentities"))

	_, err := suite.manager.Run(ctx)
	suite.Require().NoError(err)

	userLastActive, err := safe.ReaderGetByID[*authres.IdentityLastActive](ctx, suite.state, "user@example.com")
	suite.Require().NoError(err)
	suite.Require().NotNil(userLastActive)
	suite.Assert().Nil(userLastActive.TypedSpec().Value.LastActive, "new IdentityLastActive should have no timestamp")

	saLastActive, err := safe.ReaderGetByID[*authres.IdentityLastActive](ctx, suite.state, "sa@serviceaccount.omni.sidero.dev")
	suite.Require().NoError(err)
	suite.Require().NotNil(saLastActive)
	suite.Assert().Nil(saLastActive.TypedSpec().Value.LastActive, "new IdentityLastActive should have no timestamp")
}

func (suite *MigrationSuite) TestSetInitialUserFlagFromExistingKey() {
	ctx, cancel := context.WithTimeout(suite.T().Context(), 10*time.Second)
	defer cancel()

	// Any existing public key means the instance has been used, so the flag is back-filled.
	key := authres.NewPublicKey("some-key")
	key.Metadata().Labels().Set(authres.LabelPublicKeyUserID, "user-1")
	suite.Require().NoError(suite.state.Create(ctx, key))

	suite.Require().NoError(suite.state.Create(ctx, authres.NewAuthConfig()))

	suite.manager.SetFilter(filterWith("setInitialUserFlagForExistingInstances"))

	_, err := suite.manager.Run(ctx)
	suite.Require().NoError(err)

	authConfig, err := safe.ReaderGetByID[*authres.Config](ctx, suite.state, authres.ConfigID)
	suite.Require().NoError(err)
	suite.Assert().True(authConfig.TypedSpec().Value.GetHasInitialUser(), "existing public key must back-fill the flag")
}

func (suite *MigrationSuite) TestSetInitialUserFlagNoKeys() {
	ctx, cancel := context.WithTimeout(suite.T().Context(), 10*time.Second)
	defer cancel()

	// An instance with a config but no public keys keeps the flag false.
	suite.Require().NoError(suite.state.Create(ctx, authres.NewAuthConfig()))

	suite.manager.SetFilter(filterWith("setInitialUserFlagForExistingInstances"))

	_, err := suite.manager.Run(ctx)
	suite.Require().NoError(err)

	authConfig, err := safe.ReaderGetByID[*authres.Config](ctx, suite.state, authres.ConfigID)
	suite.Require().NoError(err)
	suite.Assert().False(authConfig.TypedSpec().Value.GetHasInitialUser(), "no public keys means no initial user")
}

func (suite *MigrationSuite) TestSetInitialUserFlagNoConfig() {
	ctx, cancel := context.WithTimeout(suite.T().Context(), 10*time.Second)
	defer cancel()

	// A fresh instance has no auth config yet: the migration is a no-op and must not fail.
	suite.manager.SetFilter(filterWith("setInitialUserFlagForExistingInstances"))

	_, err := suite.manager.Run(ctx)
	suite.Require().NoError(err)

	_, err = safe.ReaderGetByID[*authres.Config](ctx, suite.state, authres.ConfigID)
	suite.Assert().True(state.IsNotFoundError(err), "migration must not create the auth config on a fresh instance")
}

func (suite *MigrationSuite) TestDropRedactedMachineConfigFinalizersFromClusterMachineConfigs() {
	ctx, cancel := context.WithTimeout(suite.T().Context(), 10*time.Second)
	defer cancel()

	cm1 := omni.NewClusterMachineConfig("cm1")
	cm1.Metadata().Finalizers().Add("RedactedClusterMachineConfigController")
	cm1.Metadata().SetPhase(resource.PhaseTearingDown)
	suite.Require().NoError(suite.state.Create(ctx, cm1))

	cm2 := omni.NewClusterMachineConfig("cm2")
	cm2.Metadata().Finalizers().Add("RedactedClusterMachineConfigController")
	suite.Require().NoError(cm2.Metadata().SetOwner("some-owner"))
	suite.Require().NoError(suite.state.Create(ctx, cm2, state.WithCreateOwner("some-owner")))

	cm3 := omni.NewClusterMachineConfig("cm3")
	suite.Require().NoError(suite.state.Create(ctx, cm3))

	cm3VersionBefore := cm3.Metadata().Version()

	suite.manager.SetFilter(filterWith("dropRedactedClusterMachineConfigFinalizers"))

	_, err := suite.manager.Run(ctx)
	suite.Require().NoError(err)

	cm1Migrated, err := suite.state.Get(ctx, cm1.Metadata())
	suite.Require().NoError(err)

	cm2Migrated, err := suite.state.Get(ctx, cm2.Metadata())
	suite.Require().NoError(err)

	cm3Migrated, err := suite.state.Get(ctx, cm3.Metadata())
	suite.Require().NoError(err)

	suite.False(cm1Migrated.Metadata().Finalizers().Has("RedactedClusterMachineConfigController"))
	suite.False(cm2Migrated.Metadata().Finalizers().Has("RedactedClusterMachineConfigController"))
	suite.True(cm3VersionBefore.Equal(cm3Migrated.Metadata().Version()), "expected cm3 to be left untouched")
}

func (suite *MigrationSuite) TestRemoveStaleIdentityLastActiveResources() {
	ctx, cancel := context.WithTimeout(suite.T().Context(), 10*time.Second)
	defer cancel()

	// Identity with a matching IdentityLastActive — should be kept.
	identity1 := authres.NewIdentity("user@example.com")
	identity1.TypedSpec().Value.UserId = "user-1"
	identity1.Metadata().Labels().Set(authres.LabelIdentityUserID, "user-1")
	suite.Require().NoError(suite.state.Create(ctx, identity1))

	ila1 := authres.NewIdentityLastActive("user@example.com")
	suite.Require().NoError(suite.state.Create(ctx, ila1))

	// Stale IdentityLastActive — no matching Identity.
	ila2 := authres.NewIdentityLastActive("deleted-infra-provider@serviceaccount.omni.sidero.dev")
	suite.Require().NoError(suite.state.Create(ctx, ila2))

	// Stale IdentityLastActive in TearingDown phase.
	ila3 := authres.NewIdentityLastActive("tearing-down@serviceaccount.omni.sidero.dev")
	ila3.Metadata().SetPhase(resource.PhaseTearingDown)
	suite.Require().NoError(suite.state.Create(ctx, ila3))

	// Stale IdentityLastActive with a finalizer.
	ila4 := authres.NewIdentityLastActive("with-finalizer@serviceaccount.omni.sidero.dev")
	ila4.Metadata().Finalizers().Add("SomeFinalizer")
	suite.Require().NoError(suite.state.Create(ctx, ila4))

	suite.manager.SetFilter(filterWith("removeStaleIdentityLastActiveResources"))

	_, err := suite.manager.Run(ctx)
	suite.Require().NoError(err)

	// The one with a matching Identity should still exist.
	kept, err := safe.ReaderGetByID[*authres.IdentityLastActive](ctx, suite.state, "user@example.com")
	suite.Require().NoError(err)
	suite.Require().NotNil(kept)

	// All stale ones should be gone.
	for _, id := range []string{
		"deleted-infra-provider@serviceaccount.omni.sidero.dev",
		"tearing-down@serviceaccount.omni.sidero.dev",
		"with-finalizer@serviceaccount.omni.sidero.dev",
	} {
		_, err = safe.ReaderGetByID[*authres.IdentityLastActive](ctx, suite.state, id)
		suite.Require().Error(err, "IdentityLastActive %q should have been removed", id)
		suite.Require().True(state.IsNotFoundError(err), "IdentityLastActive %q should have been removed", id)
	}
}

func TestMigrationSuite(t *testing.T) {
	t.Parallel()

	suite.Run(t, new(MigrationSuite))
}

const testSchematicType = resource.Type("Schematics.omni.sidero.dev")

type (
	testSchematicSpec      = protobuf.ResourceSpec[specs.SchematicSpec, *specs.SchematicSpec]
	testSchematicExtension struct{}
)

func (testSchematicExtension) ResourceDefinition() rmeta.ResourceDefinitionSpec {
	return rmeta.ResourceDefinitionSpec{Type: testSchematicType}
}

func newTestSchematic(ns, id string) *typed.Resource[testSchematicSpec, testSchematicExtension] {
	return typed.NewResource[testSchematicSpec, testSchematicExtension](
		resource.NewMetadata(ns, testSchematicType, id, resource.VersionUndefined),
		protobuf.NewResourceSpec(&specs.SchematicSpec{}),
	)
}

func filterWith(vals ...string) func(string) bool {
	return func(cur string) bool {
		return slices.Contains(vals, cur)
	}
}

func (suite *MigrationSuite) TestMachineInstallDiskConfigsFromPatches() {
	ctx, cancel := context.WithTimeout(suite.T().Context(), 10*time.Second)
	defer cancel()

	newPatch := func(id, machineID, content string, finalizers ...string) *omni.ConfigPatch {
		patch := omni.NewConfigPatch(id)
		patch.Metadata().Labels().Set(omni.LabelClusterMachine, machineID)

		for _, finalizer := range finalizers {
			patch.Metadata().Finalizers().Add(finalizer)
		}

		suite.Require().NoError(patch.TypedSpec().Value.SetUncompressedData([]byte(content)))

		return patch
	}

	// a machine-generated selection patch, with a finalizer as the patch collector leaves behind
	wellKnown := newPatch("000-cm-machine-1-install-disk", "machine-1", "machine:\n  install:\n    disk: /dev/vdb\n", "ClusterMachineConfigPatchesController")
	suite.Require().NoError(suite.state.Create(ctx, wellKnown))

	// A machine whose config was already created by a previous partially-failed run (crashed
	// between the config create and the patch delete). The config must be preserved, and the
	// patch must still be deleted.
	interrupted := newPatch("000-cm-machine-4-install-disk", "machine-4", "machine:\n  install:\n    disk: /dev/vdz\n")
	suite.Require().NoError(suite.state.Create(ctx, interrupted))

	preExisting := omni.NewMachineInstallDiskConfig("machine-4")
	preExisting.TypedSpec().Value.DiskSelector = `disk.dev_path == "/dev/vdy"`
	suite.Require().NoError(suite.state.Create(ctx, preExisting))

	// a patch at the well-known ID modified to carry more than the disk, treated as hand-written and left alone
	mutated := newPatch("000-cm-machine-2-install-disk", "machine-2", "machine:\n  install:\n    disk: /dev/vdb\n  network:\n    hostname: h\n")
	suite.Require().NoError(suite.state.Create(ctx, mutated))

	// a generic hand-written patch, left alone
	handWritten := newPatch("400-cm-machine-3-custom", "machine-3", "machine:\n  install:\n    disk: /dev/vdc\n")
	suite.Require().NoError(suite.state.Create(ctx, handWritten))

	// a patch of a template-managed cluster, so the translated resource must stay template-managed
	templatedCluster := omni.NewCluster("templated-cluster")
	templatedCluster.Metadata().Annotations().Set(omni.ResourceManagedByClusterTemplates, "")
	suite.Require().NoError(suite.state.Create(ctx, templatedCluster))

	templated := newPatch("000-cm-machine-5-install-disk", "machine-5", "machine:\n  install:\n    disk: /dev/vdb\n")
	templated.Metadata().Labels().Set(omni.LabelCluster, "templated-cluster")
	suite.Require().NoError(suite.state.Create(ctx, templated))

	suite.manager.SetFilter(filterWith("machineInstallDiskConfigsFromPatches"))

	_, err := suite.manager.Run(ctx)
	suite.Require().NoError(err)

	// the well-known patch is translated and deleted
	installDiskConfig, err := safe.ReaderGetByID[*omni.MachineInstallDiskConfig](ctx, suite.state, "machine-1")
	suite.Require().NoError(err)
	suite.Require().Equal("/dev/vdb", installDiskConfig.TypedSpec().Value.Disk)

	_, err = safe.ReaderGetByID[*omni.ConfigPatch](ctx, suite.state, wellKnown.Metadata().ID())
	suite.Require().True(state.IsNotFoundError(err), "the well-known install disk patch should be deleted")

	// the mutated and generic patches are untouched, no configs are created for them
	for _, machineID := range []string{"machine-2", "machine-3"} {
		_, err = safe.ReaderGetByID[*omni.MachineInstallDiskConfig](ctx, suite.state, machineID)
		suite.Require().True(state.IsNotFoundError(err), "no install disk config should be created for %s", machineID)
	}

	_, err = safe.ReaderGetByID[*omni.ConfigPatch](ctx, suite.state, mutated.Metadata().ID())
	suite.Require().NoError(err)

	_, err = safe.ReaderGetByID[*omni.ConfigPatch](ctx, suite.state, handWritten.Metadata().ID())
	suite.Require().NoError(err)

	// the templated machine's config carries the managed-by-template annotation
	templatedConfig, err := safe.ReaderGetByID[*omni.MachineInstallDiskConfig](ctx, suite.state, "machine-5")
	suite.Require().NoError(err)

	_, managedByTemplates := templatedConfig.Metadata().Annotations().Get(omni.ResourceManagedByClusterTemplates)
	suite.Require().True(managedByTemplates, "the config translated from a template-managed cluster's patch must stay template-managed")

	// the interrupted machine, whose pre-existing config is preserved while the patch is still deleted
	installDiskConfig, err = safe.ReaderGetByID[*omni.MachineInstallDiskConfig](ctx, suite.state, "machine-4")
	suite.Require().NoError(err)
	suite.Require().Equal(`disk.dev_path == "/dev/vdy"`, installDiskConfig.TypedSpec().Value.DiskSelector, "a pre-existing config must not be overwritten")

	_, err = safe.ReaderGetByID[*omni.ConfigPatch](ctx, suite.state, interrupted.Metadata().ID())
	suite.Require().True(state.IsNotFoundError(err), "the patch of the interrupted machine should be deleted")
}

func (suite *MigrationSuite) TestSetKubernetesEnabledOnStatuses() {
	ctx, cancel := context.WithTimeout(suite.T().Context(), 10*time.Second)
	suite.T().Cleanup(cancel)

	withVersion := omni.NewCluster("with-version")
	withVersion.TypedSpec().Value.KubernetesVersion = "1.35.0"
	suite.Require().NoError(suite.state.Create(ctx, withVersion))

	withFeatures := omni.NewCluster("with-features")
	withFeatures.TypedSpec().Value.KubernetesVersion = "1.35.0"
	withFeatures.TypedSpec().Value.Features = &specs.ClusterSpec_Features{DiskEncryption: true}
	suite.Require().NoError(suite.state.Create(ctx, withFeatures))

	clusterStatus := omni.NewClusterStatus("with-version")
	suite.Require().NoError(suite.state.Create(ctx, clusterStatus, state.WithCreateOwner("ClusterStatusController")))

	machineSetStatus := omni.NewMachineSetStatus("with-version-control-planes")
	suite.Require().NoError(suite.state.Create(ctx, machineSetStatus, state.WithCreateOwner("MachineSetStatusController")))

	clusterMachineStatus := omni.NewClusterMachineStatus("machine")
	suite.Require().NoError(suite.state.Create(ctx, clusterMachineStatus, state.WithCreateOwner("ClusterMachineStatusController")))

	suite.manager.SetFilter(filterWith("setKubernetesEnabledOnStatuses"))

	_, err := suite.manager.Run(ctx)
	suite.Require().NoError(err)

	// the cluster specs are left as is: an unset feature means enabled, and setting it explicitly would make the templates see a diff
	for _, id := range []string{"with-version", "with-features"} {
		cluster, getErr := safe.ReaderGetByID[*omni.Cluster](ctx, suite.state, id)
		suite.Require().NoError(getErr)

		suite.Assert().Equal(specs.FeatureState_FEATURE_STATE_UNSPECIFIED, cluster.TypedSpec().Value.GetFeatures().GetKubernetes(), id)
		suite.Assert().Equal(uint64(1), cluster.Metadata().Version().Value(), "the cluster %q must not be updated", id)
		suite.Assert().True(omni.IsKubernetesEnabled(cluster), id)
	}

	cluster, err := safe.ReaderGetByID[*omni.Cluster](ctx, suite.state, "with-features")
	suite.Require().NoError(err)
	suite.Assert().True(cluster.TypedSpec().Value.Features.DiskEncryption)

	clusterStatus, err = safe.ReaderGetByID[*omni.ClusterStatus](ctx, suite.state, clusterStatus.Metadata().ID())
	suite.Require().NoError(err)
	suite.Assert().True(clusterStatus.TypedSpec().Value.KubernetesEnabled)
	suite.Assert().Equal("ClusterStatusController", clusterStatus.Metadata().Owner())

	machineSetStatus, err = safe.ReaderGetByID[*omni.MachineSetStatus](ctx, suite.state, machineSetStatus.Metadata().ID())
	suite.Require().NoError(err)
	suite.Assert().True(machineSetStatus.TypedSpec().Value.KubernetesEnabled)

	clusterMachineStatus, err = safe.ReaderGetByID[*omni.ClusterMachineStatus](ctx, suite.state, clusterMachineStatus.Metadata().ID())
	suite.Require().NoError(err)
	suite.Assert().True(clusterMachineStatus.TypedSpec().Value.KubernetesEnabled)
	suite.Assert().True(omni.RunsKubernetes(clusterMachineStatus), "the existing machines run Kubernetes without a label")
}

func (suite *MigrationSuite) TestSetEtcdEnabledOnStatuses() {
	ctx, cancel := context.WithTimeout(suite.T().Context(), 10*time.Second)
	suite.T().Cleanup(cancel)

	create := func(res resource.Resource, owner string, kubernetesEnabled bool, role string) {
		switch r := res.(type) {
		case *omni.ClusterStatus:
			r.TypedSpec().Value.KubernetesEnabled = kubernetesEnabled
		case *omni.MachineSetStatus:
			r.TypedSpec().Value.KubernetesEnabled = kubernetesEnabled
		case *omni.ClusterMachineStatus:
			r.TypedSpec().Value.KubernetesEnabled = kubernetesEnabled
		}

		if role != "" {
			res.Metadata().Labels().Set(role, "")
		}

		suite.Require().NoError(suite.state.Create(ctx, res, state.WithCreateOwner(owner)))
	}

	create(omni.NewClusterStatus("kubernetes"), "ClusterStatusController", true, "")
	create(omni.NewClusterStatus("host-pool"), "ClusterStatusController", false, "")
	create(omni.NewMachineSetStatus("kubernetes-control-planes"), "MachineSetStatusController", true, omni.LabelControlPlaneRole)
	create(omni.NewMachineSetStatus("kubernetes-workers"), "MachineSetStatusController", true, omni.LabelWorkerRole)
	create(omni.NewMachineSetStatus("host-pool-control-planes"), "MachineSetStatusController", false, omni.LabelControlPlaneRole)
	create(omni.NewClusterMachineStatus("control-plane"), "ClusterMachineStatusController", true, omni.LabelControlPlaneRole)
	create(omni.NewClusterMachineStatus("worker"), "ClusterMachineStatusController", true, omni.LabelWorkerRole)
	create(omni.NewClusterMachineStatus("host-pool-machine"), "ClusterMachineStatusController", false, omni.LabelControlPlaneRole)

	suite.manager.SetFilter(filterWith("setEtcdEnabledOnStatuses"))

	_, err := suite.manager.Run(ctx)
	suite.Require().NoError(err)

	for id, expected := range map[string]bool{"kubernetes": true, "host-pool": false} {
		res, getErr := safe.ReaderGetByID[*omni.ClusterStatus](ctx, suite.state, id)
		suite.Require().NoError(getErr)
		suite.Assert().Equal(expected, res.TypedSpec().Value.EtcdEnabled, id)
		suite.Assert().Equal("ClusterStatusController", res.Metadata().Owner())
	}

	for id, expected := range map[string]bool{"kubernetes-control-planes": true, "kubernetes-workers": false, "host-pool-control-planes": false} {
		res, getErr := safe.ReaderGetByID[*omni.MachineSetStatus](ctx, suite.state, id)
		suite.Require().NoError(getErr)
		suite.Assert().Equal(expected, res.TypedSpec().Value.EtcdEnabled, id)
	}

	for id, expected := range map[string]bool{"control-plane": true, "worker": false, "host-pool-machine": false} {
		res, getErr := safe.ReaderGetByID[*omni.ClusterMachineStatus](ctx, suite.state, id)
		suite.Require().NoError(getErr)
		suite.Assert().Equal(expected, res.TypedSpec().Value.EtcdEnabled, id)
	}
}

func (suite *MigrationSuite) TestSetFeatureFlagsOnSecrets() {
	ctx, cancel := context.WithTimeout(suite.T().Context(), 10*time.Second)
	suite.T().Cleanup(cancel)

	withKubernetes := omni.NewClusterSecrets("kubernetes")
	suite.Require().NoError(suite.state.Create(ctx, withKubernetes, state.WithCreateOwner("SecretsController")))

	hostPool := omni.NewClusterSecrets("host-pool")
	hostPool.TypedSpec().Value.KubernetesDisabled = true
	suite.Require().NoError(suite.state.Create(ctx, hostPool, state.WithCreateOwner("SecretsController")))

	for id, cluster := range map[string]string{"kubernetes-machine": "kubernetes", "host-pool-machine": "host-pool", "orphan-machine": "missing"} {
		machineSecrets := omni.NewClusterMachineSecrets(id)
		machineSecrets.Metadata().Labels().Set(omni.LabelCluster, cluster)
		suite.Require().NoError(suite.state.Create(ctx, machineSecrets, state.WithCreateOwner("SecretRotationStatusController")))
	}

	suite.manager.SetFilter(filterWith("setFeatureFlagsOnSecrets"))

	_, err := suite.manager.Run(ctx)
	suite.Require().NoError(err)

	for id, disabled := range map[string]bool{"kubernetes": false, "host-pool": true} {
		res, getErr := safe.ReaderGetByID[*omni.ClusterSecrets](ctx, suite.state, id)
		suite.Require().NoError(getErr)
		suite.Assert().Equal(disabled, res.TypedSpec().Value.KubernetesDisabled, id)
		suite.Assert().Equal(disabled, res.TypedSpec().Value.EtcdDisabled, id)
		suite.Assert().Equal("SecretsController", res.Metadata().Owner())
	}

	for id, disabled := range map[string]bool{"kubernetes-machine": false, "host-pool-machine": true, "orphan-machine": false} {
		res, getErr := safe.ReaderGetByID[*omni.ClusterMachineSecrets](ctx, suite.state, id)
		suite.Require().NoError(getErr)
		suite.Assert().Equal(disabled, res.TypedSpec().Value.KubernetesDisabled, id)
		suite.Assert().Equal(disabled, res.TypedSpec().Value.EtcdDisabled, id)
		suite.Assert().Equal("SecretRotationStatusController", res.Metadata().Owner())
	}
}

func (suite *MigrationSuite) TestClearNullOwners() {
	ctx, cancel := context.WithTimeout(suite.T().Context(), 10*time.Second)
	suite.T().Cleanup(cancel)

	const patchData = "machine:\n  network:\n    hostname: test\n"

	createPatch := func(id, owner string, phase resource.Phase) {
		patch := omni.NewConfigPatch(id)
		patch.Metadata().Labels().Set(omni.LabelCluster, "cluster")
		patch.Metadata().Annotations().Set("annotation", "value")
		patch.Metadata().Finalizers().Add("finalizer")
		patch.Metadata().SetPhase(phase)
		suite.Require().NoError(patch.TypedSpec().Value.SetUncompressedData([]byte(patchData)))
		suite.Require().NoError(suite.state.Create(ctx, patch, state.WithCreateOwner(owner)))
	}

	createPatch("null-owner", "null", resource.PhaseRunning)
	createPatch("null-owner-tearing-down", "null", resource.PhaseTearingDown)
	createPatch("no-owner", "", resource.PhaseRunning)
	createPatch("controller-owner", "SomeController", resource.PhaseRunning)

	suite.Require().NoError(suite.state.Create(ctx, omni.NewCluster("cluster"), state.WithCreateOwner("null")))
	suite.Require().NoError(suite.state.Create(ctx, infra.NewProvider("provider"), state.WithCreateOwner("null")))

	suite.manager.SetFilter(filterWith("clearNullOwners"))

	_, err := suite.manager.Run(ctx)
	suite.Require().NoError(err)

	for _, expected := range []struct {
		id      string
		owner   string
		version string
		phase   resource.Phase
	}{
		{id: "null-owner", version: "2", phase: resource.PhaseRunning},
		{id: "null-owner-tearing-down", version: "2", phase: resource.PhaseTearingDown},
		{id: "no-owner", version: "1", phase: resource.PhaseRunning},
		{id: "controller-owner", owner: "SomeController", version: "1", phase: resource.PhaseRunning},
	} {
		patch, getErr := safe.ReaderGetByID[*omni.ConfigPatch](ctx, suite.state, expected.id)
		suite.Require().NoError(getErr)

		suite.Assert().Equal(expected.owner, patch.Metadata().Owner(), expected.id)
		suite.Assert().Equal(expected.version, patch.Metadata().Version().String(), expected.id)
		suite.Assert().Equal(expected.phase, patch.Metadata().Phase(), expected.id)
		suite.Assert().Equal(map[string]string{omni.LabelCluster: "cluster"}, patch.Metadata().Labels().Raw(), expected.id)
		suite.Assert().Equal(map[string]string{"annotation": "value"}, patch.Metadata().Annotations().Raw(), expected.id)
		suite.Assert().True(patch.Metadata().Finalizers().Has("finalizer"), expected.id)

		buffer, dataErr := patch.TypedSpec().Value.GetUncompressedData()
		suite.Require().NoError(dataErr)
		suite.Assert().Equal(patchData, string(buffer.Data()), expected.id)
		buffer.Free()
	}

	// the resources can be updated by the users again
	_, err = safe.StateUpdateWithConflicts(ctx, suite.state, omni.NewCluster("cluster").Metadata(), func(*omni.Cluster) error { return nil })
	suite.Require().NoError(err)

	_, err = safe.StateUpdateWithConflicts(ctx, suite.state, infra.NewProvider("provider").Metadata(), func(*infra.Provider) error { return nil })
	suite.Require().NoError(err)
}
