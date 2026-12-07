// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package validations_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/cosi-project/runtime/pkg/safe"
	"github.com/cosi-project/runtime/pkg/state"
	"github.com/cosi-project/runtime/pkg/state/impl/inmem"
	"github.com/stretchr/testify/require"

	"github.com/siderolabs/omni/client/api/omni/specs"
	omnires "github.com/siderolabs/omni/client/pkg/omni/resources/omni"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/validated"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/validations"
	"github.com/siderolabs/omni/internal/pkg/config"
)

//nolint:gocognit,maintidx
func TestClusterVersionContract(t *testing.T) {
	t.Parallel()

	const clusterID = "contract"

	type setup struct {
		initialVersion   string
		existingContract string
		talosVersion     string
		locked           bool
		notReady         bool
		pendingUpdates   bool
		talosUpgrading   bool
		k8sUpgrading     bool
		disablePublic    bool
		noK8sMachineSet  bool
		noK8sMachine     bool
		noCluster        bool
		tearingDown      bool
	}

	defaultSetup := func() setup {
		return setup{
			initialVersion: "v1.13",
			talosVersion:   "1.14.6",
		}
	}

	for _, tt := range []struct {
		modify      func(*setup)
		update      func(*omnires.Cluster)
		name        string
		contract    string
		expectedErr string
	}{
		{
			name:     "bump up on an unlocked cluster",
			contract: "v1.14",
		},
		{
			name:     "bump to the initial contract",
			contract: "v1.13",
		},
		{
			name:     "bump down",
			modify:   func(s *setup) { s.existingContract = "v1.14" },
			contract: "v1.13",
		},
		{
			name:     "bump back by destroying the version contract",
			modify:   func(s *setup) { s.existingContract = "v1.14" },
			contract: "",
		},
		{
			name:     "before the cluster is created",
			modify:   func(s *setup) { s.noCluster = true },
			contract: "v1.12",
		},
		{
			name:        "below 1.3 before the cluster is created",
			modify:      func(s *setup) { s.noCluster = true },
			contract:    "v1.2",
			expectedErr: `cannot be older than "v1.3"`,
		},
		{
			name:     "destroyed while the cluster is torn down",
			modify:   func(s *setup) { s.existingContract, s.tearingDown, s.notReady = "v1.14", true, true },
			contract: "",
		},
		{
			name:        "patch version",
			contract:    "1.14.6",
			expectedErr: `invalid Talos config contract "1.14.6"`,
		},
		{
			name:        "without the v prefix",
			contract:    "1.14",
			expectedErr: `invalid Talos config contract "1.14"`,
		},
		{
			name:        "not a version",
			contract:    "latest",
			expectedErr: `invalid Talos config contract "latest"`,
		},
		{
			name:        "older than the initial contract",
			contract:    "v1.12",
			expectedErr: `cannot be older than the initial config contract "v1.13"`,
		},
		{
			name:        "newer than the Talos minor of the cluster",
			contract:    "v1.15",
			expectedErr: `cannot be newer than "v1.14", the Talos minor of the cluster`,
		},
		{
			name:        "initial contract below 1.3",
			modify:      func(s *setup) { s.initialVersion = "v1.2" },
			contract:    "v1.13",
			expectedErr: "clusters created before Talos 1.3 cannot be changed",
		},
		{
			name:        "a cluster below the minimum Talos version",
			modify:      func(s *setup) { s.initialVersion, s.talosVersion = "v1.8", "1.9.5" },
			contract:    "v1.9",
			expectedErr: "the cluster runs Talos older than",
		},
		{
			name:        "unlocked cluster not ready",
			modify:      func(s *setup) { s.notReady = true },
			contract:    "v1.14",
			expectedErr: "only be changed while the cluster is ready",
		},
		{
			name:     "locked cluster not ready",
			modify:   func(s *setup) { s.notReady, s.locked = true, true },
			contract: "v1.14",
		},
		{
			name:        "unlocked cluster with pending updates",
			modify:      func(s *setup) { s.pendingUpdates = true },
			contract:    "v1.14",
			expectedErr: "only be changed while no machine has pending updates",
		},
		{
			name:     "locked cluster with pending updates",
			modify:   func(s *setup) { s.pendingUpdates, s.locked = true, true },
			contract: "v1.14",
		},
		{
			name:        "locked cluster during a Talos upgrade",
			modify:      func(s *setup) { s.talosUpgrading, s.locked = true, true },
			contract:    "v1.14",
			expectedErr: "while a Talos upgrade is in progress",
		},
		{
			name:        "below 1.14 with the public discovery service disabled",
			modify:      func(s *setup) { s.initialVersion, s.existingContract, s.disablePublic = "v1.13", "v1.14", true },
			contract:    "v1.13",
			expectedErr: "Talos config contract 1.14 or newer",
		},
		{
			name:        "bump back by destroying the version contract with the public discovery service disabled",
			modify:      func(s *setup) { s.existingContract, s.disablePublic = "v1.14", true },
			contract:    "",
			expectedErr: "Talos config contract 1.14 or newer",
		},
		{
			name:        "below 1.15 with a machine set without Kubernetes",
			modify:      func(s *setup) { s.talosVersion, s.existingContract, s.noK8sMachineSet = "1.15.0", "v1.15", true },
			contract:    "v1.14",
			expectedErr: "while machines of the cluster run without Kubernetes",
		},
		{
			name:        "bump back by destroying the version contract with a machine without Kubernetes",
			modify:      func(s *setup) { s.talosVersion, s.existingContract, s.noK8sMachine = "1.15.0", "v1.15", true },
			contract:    "",
			expectedErr: "while machines of the cluster run without Kubernetes",
		},
		{
			name:        "locked cluster during a Kubernetes upgrade",
			modify:      func(s *setup) { s.k8sUpgrading, s.locked = true, true },
			contract:    "v1.14",
			expectedErr: "while a Kubernetes upgrade is in progress",
		},
		{
			name:        "Talos downgrade below the version contract",
			modify:      func(s *setup) { s.existingContract = "v1.14" },
			update:      func(c *omnires.Cluster) { c.TypedSpec().Value.TalosVersion = "1.13.5" },
			expectedErr: `the Talos version cannot be older than the Talos config contract "v1.14" of the cluster`,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			t.Cleanup(cancel)

			s := defaultSetup()
			if tt.modify != nil {
				tt.modify(&s)
			}

			innerSt := state.WrapCore(inmem.NewState())
			st := validated.NewState(innerSt, slices.Concat(
				validations.ClusterValidationOptions(innerSt, config.EtcdBackup{}, config.EmbeddedDiscoveryService{Enabled: new(true)}),
				validations.ClusterConfigVersionContractValidationOptions(innerSt),
			)...)

			for _, version := range []string{"1.13.5", "1.14.6", "1.15.0"} {
				talosVersion := omnires.NewTalosVersion(version)
				talosVersion.TypedSpec().Value.CompatibleKubernetesVersions = []string{"1.35.0", "1.35.1"}
				require.NoError(t, innerSt.Create(ctx, talosVersion))
			}

			contract := omnires.NewClusterConfigVersionContract(clusterID)

			if s.existingContract != "" {
				contract.TypedSpec().Value.Version = s.existingContract
				require.NoError(t, innerSt.Create(ctx, contract))
			}

			cluster := omnires.NewCluster(clusterID)
			cluster.TypedSpec().Value.TalosVersion = s.talosVersion
			cluster.TypedSpec().Value.KubernetesVersion = "1.35.0"

			if s.disablePublic {
				cluster.TypedSpec().Value.Features = &specs.ClusterSpec_Features{UseEmbeddedDiscoveryService: true, DisablePublicDiscoveryService: true}
			}

			if s.locked {
				cluster.Metadata().Annotations().Set(omnires.ClusterLocked, "")
			}

			if !s.noCluster {
				require.NoError(t, innerSt.Create(ctx, cluster))
			}

			if s.tearingDown {
				_, err := innerSt.Teardown(ctx, cluster.Metadata())
				require.NoError(t, err)
			}

			clusterConfigVersion := omnires.NewClusterConfigVersion(clusterID)
			clusterConfigVersion.TypedSpec().Value.InitialVersion = s.initialVersion
			clusterConfigVersion.TypedSpec().Value.Version = s.initialVersion

			if s.existingContract != "" {
				clusterConfigVersion.TypedSpec().Value.Version = s.existingContract
			}

			require.NoError(t, innerSt.Create(ctx, clusterConfigVersion))

			clusterStatus := omnires.NewClusterStatus(clusterID)
			clusterStatus.TypedSpec().Value.Ready = !s.notReady
			require.NoError(t, innerSt.Create(ctx, clusterStatus))

			if s.pendingUpdates {
				pendingUpdates := omnires.NewMachinePendingUpdates("machine-a")
				pendingUpdates.Metadata().Labels().Set(omnires.LabelCluster, clusterID)
				require.NoError(t, innerSt.Create(ctx, pendingUpdates))
			}

			if s.noK8sMachineSet {
				machineSet := omnires.NewMachineSet(omnires.WorkersResourceID(clusterID))
				machineSet.Metadata().Labels().Set(omnires.LabelCluster, clusterID)
				machineSet.TypedSpec().Value.Kubernetes = specs.FeatureState_FEATURE_STATE_DISABLED
				require.NoError(t, innerSt.Create(ctx, machineSet))
			}

			if s.noK8sMachine {
				machineSetNode := omnires.NewMachineSetNode("machine-a", omnires.NewMachineSet(omnires.WorkersResourceID(clusterID)))
				machineSetNode.Metadata().Labels().Set(omnires.LabelCluster, clusterID)
				machineSetNode.TypedSpec().Value.Kubernetes = specs.FeatureState_FEATURE_STATE_DISABLED
				require.NoError(t, innerSt.Create(ctx, machineSetNode))
			}

			if s.talosUpgrading {
				upgradeStatus := omnires.NewTalosUpgradeStatus(clusterID)
				upgradeStatus.TypedSpec().Value.Phase = specs.TalosUpgradeStatusSpec_Upgrading
				require.NoError(t, innerSt.Create(ctx, upgradeStatus))
			}

			if s.k8sUpgrading {
				upgradeStatus := omnires.NewKubernetesUpgradeStatus(clusterID)
				upgradeStatus.TypedSpec().Value.Phase = specs.KubernetesUpgradeStatusSpec_Upgrading
				upgradeStatus.TypedSpec().Value.LastUpgradeVersion = "1.35.0"
				require.NoError(t, innerSt.Create(ctx, upgradeStatus))
			}

			var err error

			switch {
			case tt.update != nil:
				cluster, err = safe.StateGetByID[*omnires.Cluster](ctx, innerSt, clusterID)
				require.NoError(t, err)

				tt.update(cluster)

				err = st.Update(ctx, cluster)
			case tt.contract == "":
				err = st.Destroy(ctx, contract.Metadata())
			case s.existingContract == "":
				contract.TypedSpec().Value.Version = tt.contract

				err = st.Create(ctx, contract)
			default:
				contract, err = safe.StateGetByID[*omnires.ClusterConfigVersionContract](ctx, innerSt, clusterID)
				require.NoError(t, err)

				contract.TypedSpec().Value.Version = tt.contract

				err = st.Update(ctx, contract)
			}

			if tt.expectedErr == "" {
				require.NoError(t, err)

				return
			}

			require.ErrorContains(t, err, tt.expectedErr)
		})
	}
}

func TestClusterVersionContractEmptyVersion(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	t.Cleanup(cancel)

	innerSt := state.WrapCore(inmem.NewState())
	st := validated.NewState(innerSt, validations.ClusterConfigVersionContractValidationOptions(innerSt)...)

	require.ErrorContains(t, st.Create(ctx, omnires.NewClusterConfigVersionContract("created-empty")), `invalid Talos config contract ""`)

	contract := omnires.NewClusterConfigVersionContract("updated-empty")
	contract.TypedSpec().Value.Version = "v1.12"
	require.NoError(t, st.Create(ctx, contract))

	contract.TypedSpec().Value.Version = ""
	require.ErrorContains(t, st.Update(ctx, contract), `invalid Talos config contract ""`)
}

func TestClusterVersionContractOnCreate(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name        string
		contract    string
		expectedErr string
		importing   bool
	}{
		{name: "empty"},
		{name: "talos minor", contract: "v1.14"},
		{name: "older", contract: "v1.12"},
		{name: "newer", contract: "v1.15", expectedErr: `cannot be newer than "v1.14"`},
		{name: "below the minimum", contract: "v1.2", expectedErr: `cannot be older than "v1.3"`},
		{name: "invalid", contract: "1.14.6", expectedErr: "invalid Talos config contract"},
		{name: "import initial minor", contract: "v1.12", importing: true},
		{name: "import talos minor", contract: "v1.14", importing: true, expectedErr: `imported cluster must be "v1.12"`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			t.Cleanup(cancel)

			innerSt := state.WrapCore(inmem.NewState())
			st := validated.NewState(innerSt, validations.ClusterValidationOptions(innerSt, config.EtcdBackup{}, config.EmbeddedDiscoveryService{})...)

			talosVersion := omnires.NewTalosVersion("1.14.6")
			talosVersion.TypedSpec().Value.CompatibleKubernetesVersions = []string{"1.35.0"}
			require.NoError(t, innerSt.Create(ctx, talosVersion))

			if tt.contract != "" {
				contract := omnires.NewClusterConfigVersionContract("contract")
				contract.TypedSpec().Value.Version = tt.contract
				require.NoError(t, innerSt.Create(ctx, contract))
			}

			cluster := omnires.NewCluster("contract")
			cluster.TypedSpec().Value.TalosVersion = "1.14.6"
			cluster.TypedSpec().Value.KubernetesVersion = "1.35.0"

			if tt.importing {
				cluster.Metadata().Annotations().Set(omnires.ClusterImportIsInProgress, "")
				cluster.Metadata().Annotations().Set(omnires.ClusterImportInitialTalosVersion, "1.12.3")
				cluster.Metadata().Annotations().Set(omnires.ClusterImportInitialKubernetesVersion, "1.35.0")
			}

			err := st.Create(ctx, cluster)
			if tt.expectedErr == "" {
				require.NoError(t, err)

				return
			}

			require.ErrorContains(t, err, tt.expectedErr)
		})
	}
}
