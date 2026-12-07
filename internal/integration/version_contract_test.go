// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

//go:build integration

package integration_test

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/blang/semver/v4"
	"github.com/cosi-project/runtime/pkg/resource"
	"github.com/cosi-project/runtime/pkg/resource/rtestutils"
	"github.com/cosi-project/runtime/pkg/safe"
	"github.com/cosi-project/runtime/pkg/state"
	machineryconfig "github.com/siderolabs/talos/pkg/machinery/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/siderolabs/omni/client/api/omni/specs"
	"github.com/siderolabs/omni/client/pkg/omni/resources/omni"
)

// testVersionContractBumps creates a cluster on fromVersion with the version contract of the previous Talos minor, upgrades it one Talos minor
// at a time up to the default Talos version, and bumps the version contract after each upgrade.
func testVersionContractBumps(options *TestOptions, fromVersion string) TestFunc {
	return func(t *testing.T) {
		t.Log(`
Tests bumping the version contract of a cluster after each Talos minor upgrade.`)

		t.Parallel()

		options.claimMachines(t, 2)

		const clusterName = "integration-contract-bumps"

		st := options.omniClient.Omni().State()
		upgradePath := talosUpgradePath(t, st, fromVersion, options.MachineOptions.TalosVersion)
		kubernetesVersion := compatibleKubernetesVersions(t, st, fromVersion)[0]

		from := semver.MustParse(fromVersion)

		createVersionContractTestCluster(t, options, clusterName, fromVersion, fmt.Sprintf("v%d.%d", from.Major, from.Minor-1), kubernetesVersion)

		talosVersion := fromVersion

		for _, nextTalosVersion := range upgradePath {
			kubernetesVersion = upgradeKubernetesForTalos(t, options, clusterName, talosVersion, nextTalosVersion, kubernetesVersion)
			talosVersion = nextTalosVersion

			t.Run("TalosUpgradeTo"+talosVersion+"ShouldSucceed", assertTalosUpgrade(t.Context(), st, clusterName, talosVersion))
			t.Run("ClusterBootstrapManifestSyncShouldBeSuccessful", KubernetesBootstrapManifestSync(t.Context(), options.omniClient.Management(), clusterName))

			assertClusterAndAPIReady(t, clusterName, options, withTalosVersion(talosVersion), withKubernetesVersion(kubernetesVersion))

			contract := talosVersionContract(t, talosVersion).String()

			t.Run("VersionContractBumpTo"+contract+"ShouldSucceed", AssertVersionContractBump(t.Context(), options, clusterName, contract))

			assertClusterAndAPIReady(t, clusterName, options, withTalosVersion(talosVersion), withKubernetesVersion(kubernetesVersion))
		}

		t.Run(
			"ClusterShouldBeDestroyed",
			AssertDestroyCluster(t.Context(), st, clusterName, false, false),
		)
	}
}

// testVersionContractBumpFromStable upgrades a cluster created on the stable Talos version to the default one, bumps the version contract
// and bumps it down again.
func testVersionContractBumpFromStable(options *TestOptions) TestFunc {
	return func(t *testing.T) {
		t.Log(`
Tests a version contract bump from the stable Talos version, and a bump down.`)

		t.Parallel()

		options.claimMachines(t, 2)

		const clusterName = "integration-contract-stable"

		st := options.omniClient.Omni().State()
		stableVersion := options.StableTalosVersion
		defaultVersion := options.MachineOptions.TalosVersion

		// one version below the highest, so that a Kubernetes upgrade writes its patches before the version contract bump
		stableKubernetesVersions := compatibleKubernetesVersions(t, st, stableVersion)
		require.Greater(t, len(stableKubernetesVersions), 1, "Talos %s supports a single Kubernetes version", stableVersion)

		kubernetesVersion := stableKubernetesVersions[1]

		createVersionContractTestCluster(t, options, clusterName, stableVersion, "", kubernetesVersion)

		t.Run("TalosUpgradeShouldSucceed", assertTalosUpgrade(t.Context(), st, clusterName, defaultVersion))
		t.Run("ClusterBootstrapManifestSyncShouldBeSuccessful", KubernetesBootstrapManifestSync(t.Context(), options.omniClient.Management(), clusterName))

		assertClusterAndAPIReady(t, clusterName, options, withTalosVersion(defaultVersion), withKubernetesVersion(kubernetesVersion))

		kubernetesVersion = stableKubernetesVersions[0]

		t.Run("KubernetesUpgradeShouldSucceed", AssertKubernetesUpgradeFlow(t.Context(), st, options.omniClient.Management(), clusterName, kubernetesVersion))

		assertClusterAndAPIReady(t, clusterName, options, withTalosVersion(defaultVersion), withKubernetesVersion(kubernetesVersion))

		t.Run("VersionContractBumpShouldSucceed", AssertVersionContractBump(t.Context(), options, clusterName, talosVersionContract(t, defaultVersion).String()))

		assertClusterAndAPIReady(t, clusterName, options, withTalosVersion(defaultVersion), withKubernetesVersion(kubernetesVersion))

		t.Run("VersionContractBumpDownShouldSucceed", AssertVersionContractBump(t.Context(), options, clusterName, ""))

		assertClusterAndAPIReady(t, clusterName, options, withTalosVersion(defaultVersion), withKubernetesVersion(kubernetesVersion))

		t.Run(
			"ClusterShouldBeDestroyed",
			AssertDestroyCluster(t.Context(), st, clusterName, false, false),
		)
	}
}

func createVersionContractTestCluster(t *testing.T, options *TestOptions, clusterName, talosVersion, versionContract, kubernetesVersion string) {
	t.Run(
		"ClusterShouldBeCreated",
		CreateCluster(t.Context(), options, ClusterOptions{
			Name:          clusterName,
			ControlPlanes: 1,
			Workers:       1,

			MachineOptions: MachineOptions{
				TalosVersion:      talosVersion,
				KubernetesVersion: kubernetesVersion,
			},
			VersionContract: versionContract,
			ScalingTimeout:  options.ScalingTimeout,

			SkipExtensionCheckOnCreate: options.SkipExtensionsCheckOnCreate,
		}),
	)

	assertClusterAndAPIReady(t, clusterName, options, withTalosVersion(talosVersion), withKubernetesVersion(kubernetesVersion))

	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()

	assertConfigsApplied(ctx, t, options.omniClient.Omni().State(), clusterName, cmp.Or(versionContract, talosVersionContract(t, talosVersion).String()))
}

// upgradeKubernetesForTalos upgrades Kubernetes one minor at a time until nextTalosVersion supports it, and returns the Kubernetes version
// the cluster runs then.
func upgradeKubernetesForTalos(t *testing.T, options *TestOptions, clusterName, talosVersion, nextTalosVersion, kubernetesVersion string) string {
	st := options.omniClient.Omni().State()
	supported := compatibleKubernetesVersions(t, st, talosVersion)
	nextSupported := compatibleKubernetesVersions(t, st, nextTalosVersion)

	for !slices.Contains(nextSupported, kubernetesVersion) {
		current := semver.MustParse(kubernetesVersion)

		index := slices.IndexFunc(supported, func(version string) bool {
			candidate := semver.MustParse(version)

			return candidate.Major == current.Major && candidate.Minor == current.Minor+1
		})
		require.NotEqual(t, -1, index, "Talos %s supports no Kubernetes version after %s, and Talos %s does not support it", talosVersion, kubernetesVersion, nextTalosVersion)

		kubernetesVersion = supported[index]

		t.Run("KubernetesUpgradeTo"+kubernetesVersion+"ShouldSucceed", AssertKubernetesUpgradeFlow(t.Context(), st, options.omniClient.Management(), clusterName, kubernetesVersion))

		assertClusterAndAPIReady(t, clusterName, options, withTalosVersion(talosVersion), withKubernetesVersion(kubernetesVersion))
	}

	return kubernetesVersion
}

// assertTalosUpgrade upgrades the cluster to the given Talos version and waits for the upgrade to finish.
//
// AssertTalosUpgradeFlow holds the rollout midway with a gate healthcheck, which needs more than two machines to have an upgrade left to hold.
func assertTalosUpgrade(testCtx context.Context, st state.State, clusterName, talosVersion string) TestFunc {
	return func(t *testing.T) {
		ctx, cancel := context.WithTimeout(testCtx, 25*time.Minute)
		defer cancel()

		_, err := safe.StateUpdateWithConflicts(ctx, st, omni.NewCluster(clusterName).Metadata(), func(cluster *omni.Cluster) error {
			cluster.TypedSpec().Value.TalosVersion = talosVersion

			return nil
		})
		require.NoError(t, err)

		rtestutils.AssertResources(ctx, t, st, []resource.ID{clusterName}, func(res *omni.TalosUpgradeStatus, assertion *assert.Assertions) {
			assertion.Equal(specs.TalosUpgradeStatusSpec_Done, res.TypedSpec().Value.Phase, resourceDetails(res))
			assertion.Equal(talosVersion, res.TypedSpec().Value.LastUpgradeVersion, resourceDetails(res))
		})
	}
}

// AssertVersionContractBump bumps the version contract of the cluster, an empty contract bumps it back to the initial one.
//
// When the version contract bump changes the form of the patches the test owns, it locks the cluster and bumps, checks that the dry runs report the
// conflict with the old form, rewrites the patches and unlocks.
func AssertVersionContractBump(testCtx context.Context, options *TestOptions, clusterName, contract string) TestFunc {
	return func(t *testing.T) {
		ctx, cancel := context.WithTimeout(testCtx, 15*time.Minute)
		defer cancel()

		// the version contract bump of an unlocked cluster is refused while a machine has pending updates
		AssertNoPendingMachineUpdates(ctx, options, clusterName)(t)

		st := options.omniClient.Omni().State()

		current, err := safe.StateGetByID[*omni.ClusterConfigVersion](ctx, st, clusterName)
		require.NoError(t, err)

		target := cmp.Or(contract, current.TypedSpec().Value.InitialVersion)

		from := talosVersionContract(t, current.TypedSpec().Value.Version)
		to := talosVersionContract(t, target)

		// the test owns the node label and hostname patches, so it rewrites them when the version contract bump moves their settings in or out of documents
		rewritePatches := from.MultidocNetworkConfigSupported() != to.MultidocNetworkConfigSupported() ||
			from.MultidocKubernetesConfigSupported() != to.MultidocKubernetesConfigSupported()

		if rewritePatches {
			require.NoError(t, setClusterLocked(ctx, st, clusterName, true))

			t.Cleanup(func() {
				cleanupCtx, cleanupCancel := context.WithTimeout(context.WithoutCancel(testCtx), time.Minute)
				defer cleanupCancel()

				require.NoError(t, setClusterLocked(cleanupCtx, st, clusterName, false))
			})
		}

		setVersionContract(ctx, t, st, clusterName, contract, target)

		if rewritePatches {
			machineIDs := clusterMachineIDs(ctx, t, st, clusterName)

			// on a contract bump down not every base config sets the moved settings, so the conflict is checked on a contract bump up only
			if conflict := movedSettingConflict(from, to); conflict != "" {
				rtestutils.AssertResources(ctx, t, st, machineIDs, func(res *omni.DryRunStatus, assertion *assert.Assertions) {
					assertion.Equal(specs.DryRunStatusSpec_FAILED, res.TypedSpec().Value.Outcome, resourceDetails(res))
					assertion.Contains(res.TypedSpec().Value.Error, conflict, resourceDetails(res))
				})
			}

			rewriteMachinePatches(ctx, t, st, clusterName, target)

			rtestutils.AssertResources(ctx, t, st, machineIDs, func(res *omni.DryRunStatus, assertion *assert.Assertions) {
				assertion.Equal(specs.DryRunStatusSpec_PASSED, res.TypedSpec().Value.Outcome, resourceDetails(res))
			})

			require.NoError(t, setClusterLocked(ctx, st, clusterName, false))
		}

		assertConfigsApplied(ctx, t, st, clusterName, target)

		// a version contract bump can change the bootstrap manifests, and syncing them is up to the user
		KubernetesBootstrapManifestSync(ctx, options.omniClient.Management(), clusterName)(t)
	}
}

// movedSettingConflict returns the error Talos rejects the old form of the test's patches with after a contract bump up, empty on a contract bump down.
func movedSettingConflict(from, to *machineryconfig.VersionContract) string {
	switch {
	case !from.MultidocKubernetesConfigSupported() && to.MultidocKubernetesConfigSupported():
		return ".machine.nodeLabels is already set"
	case !from.MultidocNetworkConfigSupported() && to.MultidocNetworkConfigSupported():
		return "static hostname is already set"
	default:
		return ""
	}
}

func rewriteMachinePatches(ctx context.Context, t *testing.T, st state.State, clusterName, contractVersion string) {
	clusterMachines, err := safe.StateListAll[*omni.ClusterMachine](ctx, st, state.WithLabelQuery(resource.LabelEqual(omni.LabelCluster, clusterName)))
	require.NoError(t, err)

	for clusterMachine := range clusterMachines.All() {
		machineID := clusterMachine.Metadata().ID()

		role := omni.LabelWorkerRole
		if _, controlPlane := clusterMachine.Metadata().Labels().Get(omni.LabelControlPlaneRole); controlPlane {
			role = omni.LabelControlPlaneRole
		}

		for id, data := range map[string][]byte{
			fmt.Sprintf("000-%s-%s-node-labels", clusterName, machineID): nodeLabelPatch(t, contractVersion, machineID),
			fmt.Sprintf("001-%s-%s-hostname", clusterName, machineID):    hostnamePatch(t, contractVersion, machineHostname(clusterName, role, machineID)),
		} {
			_, updateErr := safe.StateUpdateWithConflicts(ctx, st, omni.NewConfigPatch(id).Metadata(), func(patch *omni.ConfigPatch) error {
				return patch.TypedSpec().Value.SetUncompressedData(data)
			})
			require.NoError(t, updateErr)
		}
	}
}

func setVersionContract(ctx context.Context, t *testing.T, st state.State, clusterName, contract, target string) {
	if contract == "" {
		// the destroy controller of the user-managed resources can finish the destroy first
		if err := st.TeardownAndDestroy(ctx, omni.NewClusterConfigVersionContract(clusterName).Metadata()); err != nil && !state.IsNotFoundError(err) {
			require.NoError(t, err)
		}
	} else {
		_, err := safe.StateModifyWithResult(ctx, st, omni.NewClusterConfigVersionContract(clusterName), func(res *omni.ClusterConfigVersionContract) error {
			res.TypedSpec().Value.Version = contract

			return nil
		})
		require.NoError(t, err)
	}

	rtestutils.AssertResources(ctx, t, st, []resource.ID{clusterName}, func(res *omni.ClusterConfigVersion, assertion *assert.Assertions) {
		assertion.Equal(target, res.TypedSpec().Value.Version, resourceDetails(res))
	})
}

func assertConfigsApplied(ctx context.Context, t *testing.T, st state.State, clusterName, versionContract string) {
	rtestutils.AssertResources(ctx, t, st, clusterMachineIDs(ctx, t, st, clusterName), func(res *omni.ClusterMachineConfigStatus, assertion *assert.Assertions) {
		assertion.Equal(versionContract, res.TypedSpec().Value.VersionContract, resourceDetails(res))
		assertion.Empty(res.TypedSpec().Value.LastConfigError, resourceDetails(res))
	})
}

func setClusterLocked(ctx context.Context, st state.State, clusterName string, locked bool) error {
	_, err := safe.StateUpdateWithConflicts(ctx, st, omni.NewCluster(clusterName).Metadata(), func(cluster *omni.Cluster) error {
		if locked {
			cluster.Metadata().Annotations().Set(omni.ClusterLocked, "")
		} else {
			cluster.Metadata().Annotations().Delete(omni.ClusterLocked)
		}

		return nil
	})

	return err
}

func clusterMachineIDs(ctx context.Context, t *testing.T, st state.State, clusterName string) []resource.ID {
	return rtestutils.ResourceIDs[*omni.ClusterMachine](ctx, t, st, state.WithLabelQuery(resource.LabelEqual(omni.LabelCluster, clusterName)))
}

// talosUpgradePath returns the Talos versions to upgrade through, one per minor: the highest available patch of each minor after fromVersion,
// and toVersion for the last minor.
func talosUpgradePath(t *testing.T, st state.State, fromVersion, toVersion string) []string {
	from, err := semver.ParseTolerant(fromVersion)
	require.NoError(t, err)

	to, err := semver.ParseTolerant(toVersion)
	require.NoError(t, err)

	talosVersions, err := safe.StateListAll[*omni.TalosVersion](t.Context(), st)
	require.NoError(t, err)

	var upgradePath []string

	for minor := from.Minor + 1; minor < to.Minor; minor++ {
		var highest *semver.Version

		for talosVersion := range talosVersions.All() {
			if talosVersion.TypedSpec().Value.Deprecated || talosVersion.TypedSpec().Value.Unsupported {
				continue
			}

			version, parseErr := semver.ParseTolerant(talosVersion.Metadata().ID())
			if parseErr != nil || version.Major != to.Major || version.Minor != minor || len(version.Pre) > 0 {
				continue
			}

			if highest == nil || version.GT(*highest) {
				highest = &version
			}
		}

		require.NotNil(t, highest, "no Talos version is available for the minor %d.%d", to.Major, minor)

		upgradePath = append(upgradePath, highest.String())
	}

	return append(upgradePath, toVersion)
}

// compatibleKubernetesVersions returns the Kubernetes versions the given Talos version supports, the highest first.
func compatibleKubernetesVersions(t *testing.T, st state.State, talosVersion string) []string {
	res, err := safe.StateGetByID[*omni.TalosVersion](t.Context(), st, strings.TrimLeft(talosVersion, "v"))
	require.NoError(t, err)

	versions := slices.Clone(res.TypedSpec().Value.CompatibleKubernetesVersions)
	require.NotEmpty(t, versions, "Talos %s supports no Kubernetes version", talosVersion)

	slices.SortFunc(versions, func(a, b string) int {
		return semver.MustParse(b).Compare(semver.MustParse(a))
	})

	return versions
}
