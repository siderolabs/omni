// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package validations_test

import (
	"context"
	"crypto/rand"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"iter"
	"math/big"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cosi-project/runtime/pkg/resource"
	"github.com/cosi-project/runtime/pkg/safe"
	"github.com/cosi-project/runtime/pkg/state"
	"github.com/cosi-project/runtime/pkg/state/impl/inmem"
	"github.com/google/uuid"
	"github.com/siderolabs/gen/xiter"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/siderolabs/omni/client/api/omni/specs"
	"github.com/siderolabs/omni/client/pkg/access/role"
	"github.com/siderolabs/omni/client/pkg/constants"
	"github.com/siderolabs/omni/client/pkg/omni/resources/auth"
	"github.com/siderolabs/omni/client/pkg/omni/resources/infra"
	omnires "github.com/siderolabs/omni/client/pkg/omni/resources/omni"
	"github.com/siderolabs/omni/client/pkg/omni/resources/siderolink"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/omni/etcdbackup"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/omni/etcdbackup/store"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/validated"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/validations"
	omniauth "github.com/siderolabs/omni/internal/pkg/auth"
	"github.com/siderolabs/omni/internal/pkg/auth/actor"
	"github.com/siderolabs/omni/internal/pkg/config"
	"github.com/siderolabs/omni/internal/pkg/ctxstore"
	"github.com/siderolabs/omni/internal/pkg/dnslabel"
)

//go:embed testdata/infra.json
var schema []byte

func GenerateRandomString(t *testing.T, n int) string {
	t.Helper()

	const letters = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz-"

	ret := make([]byte, n)

	for i := range n {
		num, err := rand.Int(rand.Reader, big.NewInt(int64(len(letters))))
		require.NoError(t, err)

		ret[i] = letters[num.Int64()]
	}

	return string(ret)
}

func TestClusterValidation(t *testing.T) { //nolint:gocognit,maintidx
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	t.Cleanup(cancel)

	etcdBackupConfig := config.EtcdBackup{
		TickInterval: new(time.Minute),
		MinInterval:  new(time.Hour),
		MaxInterval:  new(24 * time.Hour),
	}

	innerSt := state.WrapCore(inmem.NewState())
	st := validated.NewState(innerSt, validations.ClusterValidationOptions(state.WrapCore(innerSt), etcdBackupConfig, config.EmbeddedDiscoveryService{})...)

	// prepare talos versions
	for _, prep := range []struct {
		version       string
		compatibleK8s []string
		deprecated    bool
		unsupported   bool
	}{
		{"1.3.0", []string{"1.26.0", "1.27.1"}, true, false},
		{"1.3.4", []string{"1.26.0", "1.27.1"}, true, false},
		{"1.4.0", []string{"1.27.0", "1.27.1"}, false, false},
		{"1.5.0", []string{"1.28.0", "1.28.1", "1.29.0", "1.30.0", "1.30.1", "1.30.2"}, false, false},
		{"1.5.1", []string{"1.28.0", "1.28.1", "1.29.0", "1.30.0", "1.30.1", "1.30.2"}, false, false},
		{"1.10.0", []string{"1.33.0"}, false, false},
		{"1.10.1", []string{"1.33.0"}, false, false},
		{"1.14.0", []string{"1.30.0", "1.30.1", "1.30.2"}, false, true},
	} {
		talosVersion := omnires.NewTalosVersion(prep.version)
		talosVersion.TypedSpec().Value.CompatibleKubernetesVersions = prep.compatibleK8s
		talosVersion.TypedSpec().Value.Deprecated = prep.deprecated
		talosVersion.TypedSpec().Value.Unsupported = prep.unsupported

		require.NoError(t, st.Create(ctx, talosVersion))
	}

	t.Run("create", func(t *testing.T) {
		t.Parallel()

		createTests := []struct { //nolint:govet
			name              string
			talosVersion      string
			kubernetesVersion string
			features          *specs.ClusterSpec_Features

			shouldFail    bool
			errorContains string
			errorIs       func(error) bool
		}{
			{
				name:          "no talos version set",
				shouldFail:    true,
				errorIs:       validated.IsValidationError,
				errorContains: "invalid talos version",
			},
			{
				name:          "unsupported talos version",
				talosVersion:  "1.3.0",
				shouldFail:    true,
				errorIs:       validated.IsValidationError,
				errorContains: "is no longer supported",
			},
			{
				name:              "beyond cap talos version",
				talosVersion:      "1.14.0",
				kubernetesVersion: "1.30.0",
				shouldFail:        true,
				errorIs:           validated.IsValidationError,
				errorContains:     "is not supported by this Omni release",
			},
			{
				name:          "unsupported kubernetes version",
				talosVersion:  "1.4.0",
				shouldFail:    true,
				errorIs:       validated.IsValidationError,
				errorContains: "invalid kubernetes version",
			},
			{
				name:              "encryption on unsupported talos",
				talosVersion:      "1.4.0",
				kubernetesVersion: "1.27.1",
				features: &specs.ClusterSpec_Features{
					DiskEncryption: true,
				},
				shouldFail:    true,
				errorIs:       validated.IsValidationError,
				errorContains: "disk encryption is supported only for Talos version",
			},
			{
				name:              "success",
				talosVersion:      "1.4.0",
				kubernetesVersion: "1.27.0",
			},
			{
				name:              "encryption success",
				talosVersion:      "1.5.0",
				kubernetesVersion: "1.28.0",
				features: &specs.ClusterSpec_Features{
					DiskEncryption: true,
				},
			},
		}

		for _, tc := range createTests {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()

				// generate random cluster name
				clusterName := "test-cluster-" + GenerateRandomString(t, 6)

				cluster := omnires.NewCluster(clusterName)

				t.Cleanup(func() {
					_ = innerSt.Destroy(ctx, cluster.Metadata()) //nolint:errcheck // ignore error on cleanup
				})

				if tc.talosVersion != "" {
					cluster.TypedSpec().Value.TalosVersion = tc.talosVersion
				}

				if tc.kubernetesVersion != "" {
					cluster.TypedSpec().Value.KubernetesVersion = tc.kubernetesVersion
				}

				if tc.features != nil {
					cluster.TypedSpec().Value.Features = tc.features
				}

				err := st.Create(ctx, cluster)

				if tc.shouldFail {
					require.Error(t, err, "create expected to fail")

					if tc.errorIs != nil {
						require.True(t, tc.errorIs(err), "expected error to match the target")
					}

					if tc.errorContains != "" {
						assert.ErrorContains(t, err, tc.errorContains)
					}
				} else {
					assert.NoError(t, err)
				}
			})
		}
	})

	t.Run("update", func(t *testing.T) {
		t.Parallel()

		type clusterVersions struct {
			features          *specs.ClusterSpec_Features
			talosVersion      string
			kubernetesVersion string
		}

		type ongoingUpgrade struct {
			fromVersion string
			toVersion   string
			phase       specs.KubernetesUpgradeStatusSpec_Phase
		}

		type ongoingTalosUpgrade struct {
			lastUpgradeVersion string
			phase              specs.TalosUpgradeStatusSpec_Phase
		}

		defaultVersions := clusterVersions{
			talosVersion:      "1.4.0",
			kubernetesVersion: "1.27.0",
		}

		updateTests := []struct { //nolint:govet
			name string

			from           clusterVersions
			to             clusterVersions
			upgrading      *ongoingUpgrade
			talosUpgrading *ongoingTalosUpgrade

			shouldFail    bool
			errorIs       func(error) bool
			errorContains string
		}{
			{
				name: "incompatible update",
				from: defaultVersions,
				to: clusterVersions{
					talosVersion:      "1.5.0",
					kubernetesVersion: "1.27.1",
				},
				shouldFail:    true,
				errorIs:       validated.IsValidationError,
				errorContains: "invalid kubernetes version",
			},
			{
				name: "incompatible update no k8s update",
				from: defaultVersions,
				to: clusterVersions{
					talosVersion:      "1.10.0",
					kubernetesVersion: defaultVersions.kubernetesVersion,
				},
				shouldFail:    true,
				errorIs:       validated.IsValidationError,
				errorContains: "invalid kubernetes version",
			},
			{
				name: "talos update with an outdated kubernetes pre-release",
				from: clusterVersions{
					talosVersion:      "1.10.0",
					kubernetesVersion: "1.33.0-rc.1",
				},
				to: clusterVersions{
					talosVersion:      "1.10.1",
					kubernetesVersion: "1.33.0-rc.1",
				},
			},
			{
				name: "invalid talos kubernetes upgrade",
				from: clusterVersions{
					talosVersion:      "invalid",
					kubernetesVersion: "1.27.0",
				},
				to: clusterVersions{
					talosVersion:      "invalid",
					kubernetesVersion: "1.28.0",
				},
			},
			{
				name: "enable encryption on update",
				from: defaultVersions,
				to: clusterVersions{
					talosVersion:      defaultVersions.talosVersion,
					kubernetesVersion: defaultVersions.kubernetesVersion,
					features: &specs.ClusterSpec_Features{
						DiskEncryption: true,
					},
				},
				shouldFail: true,
				errorIs:    validated.IsValidationError,
			},
			{
				name: "deprecated upgrade",
				from: clusterVersions{
					talosVersion:      "1.3.0",
					kubernetesVersion: "1.26.0",
				},
				to: clusterVersions{
					talosVersion:      "1.3.4",
					kubernetesVersion: "1.26.0",
				},
			},
			{
				name: "supported to beyond cap upgrade",
				from: clusterVersions{
					talosVersion:      "1.5.0",
					kubernetesVersion: "1.30.0",
				},
				to: clusterVersions{
					talosVersion:      "1.14.0",
					kubernetesVersion: "1.30.0",
				},
				shouldFail:    true,
				errorIs:       validated.IsValidationError,
				errorContains: "is not supported by this Omni release",
			},
			{
				name: "over 1 minor jump upgrade",
				from: clusterVersions{
					talosVersion:      "1.5.0",
					kubernetesVersion: "1.28.0",
				},
				to: clusterVersions{
					talosVersion:      "1.5.0",
					kubernetesVersion: "1.30.0",
				},
				shouldFail:    true,
				errorIs:       validated.IsValidationError,
				errorContains: "kubernetes version is not supported for upgrade",
			},
			{
				name: "minor downgrade",
				from: clusterVersions{
					talosVersion:      "1.5.0",
					kubernetesVersion: "1.30.0",
				},
				to: clusterVersions{
					talosVersion:      "1.5.0",
					kubernetesVersion: "1.29.0",
				},
				shouldFail:    true,
				errorIs:       validated.IsValidationError,
				errorContains: "kubernetes version is not supported for upgrade",
			},
			{
				name: "minor downgrade during ongoing upgrade",
				from: clusterVersions{
					talosVersion:      "1.5.0",
					kubernetesVersion: "1.30.0",
				},
				to: clusterVersions{
					talosVersion:      "1.5.0",
					kubernetesVersion: "1.29.0",
				},
				upgrading: &ongoingUpgrade{
					fromVersion: "1.29.0",
					toVersion:   "1.30.0",
				},
			},
			{
				name: "minor downgrade to different version during ongoing upgrade",
				from: clusterVersions{
					talosVersion:      "1.5.0",
					kubernetesVersion: "1.30.0",
				},
				to: clusterVersions{
					talosVersion:      "1.5.0",
					kubernetesVersion: "1.29.1",
				},
				upgrading: &ongoingUpgrade{
					fromVersion: "1.29.0",
					toVersion:   "1.30.0",
				},
				shouldFail:    true,
				errorIs:       validated.IsValidationError,
				errorContains: "kubernetes version is not supported for upgrade",
			},
			{
				name: "patch upgrade during ongoing upgrade",
				from: clusterVersions{
					talosVersion:      "1.5.0",
					kubernetesVersion: "1.30.0",
				},
				to: clusterVersions{
					talosVersion:      "1.5.0",
					kubernetesVersion: "1.30.2",
				},
				upgrading: &ongoingUpgrade{
					fromVersion: "1.30.0",
					toVersion:   "1.30.1",
				},
			},
			{
				name: "talos and kubernetes update at the same time",
				from: clusterVersions{
					talosVersion:      "1.4.0",
					kubernetesVersion: "1.27.1",
				},
				to: clusterVersions{
					talosVersion:      "1.5.0",
					kubernetesVersion: "1.28.0",
				},
				shouldFail:    true,
				errorIs:       validated.IsValidationError,
				errorContains: "the Talos and Kubernetes versions cannot be updated at the same time",
			},
			{
				name: "talos and kubernetes revert at the same time",
				from: clusterVersions{
					talosVersion:      "1.5.0",
					kubernetesVersion: "1.28.0",
				},
				to: clusterVersions{
					talosVersion:      "1.4.0",
					kubernetesVersion: "1.27.1",
				},
				talosUpgrading: &ongoingTalosUpgrade{
					lastUpgradeVersion: "1.4.0",
					phase:              specs.TalosUpgradeStatusSpec_Upgrading,
				},
				upgrading: &ongoingUpgrade{
					fromVersion: "1.27.1",
					toVersion:   "1.28.0",
					phase:       specs.KubernetesUpgradeStatusSpec_Upgrading,
				},
			},
			{
				name: "talos revert and kubernetes update at the same time",
				from: clusterVersions{
					talosVersion:      "1.5.0",
					kubernetesVersion: "1.28.0",
				},
				to: clusterVersions{
					talosVersion:      "1.4.0",
					kubernetesVersion: "1.27.0",
				},
				talosUpgrading: &ongoingTalosUpgrade{
					lastUpgradeVersion: "1.4.0",
					phase:              specs.TalosUpgradeStatusSpec_Upgrading,
				},
				upgrading: &ongoingUpgrade{
					fromVersion: "1.27.1",
					toVersion:   "1.28.0",
					phase:       specs.KubernetesUpgradeStatusSpec_Upgrading,
				},
				shouldFail:    true,
				errorIs:       validated.IsValidationError,
				errorContains: "the Talos and Kubernetes versions cannot be updated at the same time",
			},
			{
				name: "kubernetes update during talos upgrade",
				from: clusterVersions{
					talosVersion:      "1.5.1",
					kubernetesVersion: "1.30.0",
				},
				to: clusterVersions{
					kubernetesVersion: "1.30.1",
				},
				talosUpgrading: &ongoingTalosUpgrade{
					lastUpgradeVersion: "1.5.0",
					phase:              specs.TalosUpgradeStatusSpec_Upgrading,
				},
				shouldFail:    true,
				errorIs:       validated.IsValidationError,
				errorContains: "the Kubernetes version cannot be updated while a Talos upgrade is in progress",
			},
			{
				name: "kubernetes update during talos upgrade without last upgrade version",
				from: clusterVersions{
					talosVersion:      "1.5.1",
					kubernetesVersion: "1.30.0",
				},
				to: clusterVersions{
					kubernetesVersion: "1.30.1",
				},
				talosUpgrading: &ongoingTalosUpgrade{
					phase: specs.TalosUpgradeStatusSpec_Upgrading,
				},
				shouldFail:    true,
				errorIs:       validated.IsValidationError,
				errorContains: "the Kubernetes version cannot be updated while a Talos upgrade is in progress",
			},
			{
				name: "kubernetes update before the talos upgrade status is updated",
				from: clusterVersions{
					talosVersion:      "1.5.1",
					kubernetesVersion: "1.30.0",
				},
				to: clusterVersions{
					kubernetesVersion: "1.30.1",
				},
				talosUpgrading: &ongoingTalosUpgrade{
					lastUpgradeVersion: "1.5.0",
					phase:              specs.TalosUpgradeStatusSpec_Done,
				},
				shouldFail:    true,
				errorIs:       validated.IsValidationError,
				errorContains: "the Kubernetes version cannot be updated while a Talos upgrade is in progress",
			},
			{
				name: "kubernetes update during machine schematic update",
				from: clusterVersions{
					talosVersion:      "1.5.0",
					kubernetesVersion: "1.30.0",
				},
				to: clusterVersions{
					kubernetesVersion: "1.30.1",
				},
				talosUpgrading: &ongoingTalosUpgrade{
					lastUpgradeVersion: "1.5.0",
					phase:              specs.TalosUpgradeStatusSpec_UpdatingMachineSchematics,
				},
			},
			{
				name: "talos update during kubernetes upgrade",
				from: clusterVersions{
					talosVersion:      "1.5.0",
					kubernetesVersion: "1.30.1",
				},
				to: clusterVersions{
					talosVersion: "1.5.1",
				},
				upgrading: &ongoingUpgrade{
					fromVersion: "1.30.0",
					toVersion:   "1.30.1",
					phase:       specs.KubernetesUpgradeStatusSpec_Upgrading,
				},
				shouldFail:    true,
				errorIs:       validated.IsValidationError,
				errorContains: "the Talos version cannot be updated while a Kubernetes upgrade is in progress",
			},
			{
				name: "talos revert during talos upgrade",
				from: clusterVersions{
					talosVersion:      "1.5.1",
					kubernetesVersion: "1.30.0",
				},
				to: clusterVersions{
					talosVersion: "1.5.0",
				},
				talosUpgrading: &ongoingTalosUpgrade{
					lastUpgradeVersion: "1.5.0",
					phase:              specs.TalosUpgradeStatusSpec_Upgrading,
				},
			},
			{
				name: "talos minor downgrade",
				from: clusterVersions{
					talosVersion:      "1.5.0",
					kubernetesVersion: "1.27.0",
				},
				to: clusterVersions{
					talosVersion: "1.4.0",
				},
				talosUpgrading: &ongoingTalosUpgrade{
					lastUpgradeVersion: "1.5.0",
					phase:              specs.TalosUpgradeStatusSpec_Done,
				},
				shouldFail:    true,
				errorIs:       validated.IsValidationError,
				errorContains: `downgrading Talos from "1.5.0" to "1.4.0" is not supported`,
			},
			{
				name: "talos patch downgrade",
				from: clusterVersions{
					talosVersion:      "1.5.1",
					kubernetesVersion: "1.30.0",
				},
				to: clusterVersions{
					talosVersion: "1.5.0",
				},
				talosUpgrading: &ongoingTalosUpgrade{
					lastUpgradeVersion: "1.5.1",
					phase:              specs.TalosUpgradeStatusSpec_Done,
				},
			},
			{
				name: "talos minor downgrade without upgrade status",
				from: clusterVersions{
					talosVersion:      "1.5.0",
					kubernetesVersion: "1.27.0",
				},
				to: clusterVersions{
					talosVersion: "1.4.0",
				},
				shouldFail:    true,
				errorIs:       validated.IsValidationError,
				errorContains: `downgrading Talos from "1.5.0" to "1.4.0" is not supported`,
			},
			{
				name: "talos minor revert during talos upgrade",
				from: clusterVersions{
					talosVersion:      "1.5.0",
					kubernetesVersion: "1.27.0",
				},
				to: clusterVersions{
					talosVersion: "1.4.0",
				},
				talosUpgrading: &ongoingTalosUpgrade{
					lastUpgradeVersion: "1.4.0",
					phase:              specs.TalosUpgradeStatusSpec_Upgrading,
				},
			},
			{
				name: "talos minor revert before the talos upgrade status is updated",
				from: clusterVersions{
					talosVersion:      "1.5.0",
					kubernetesVersion: "1.27.0",
				},
				to: clusterVersions{
					talosVersion: "1.4.0",
				},
				talosUpgrading: &ongoingTalosUpgrade{
					lastUpgradeVersion: "1.4.0",
					phase:              specs.TalosUpgradeStatusSpec_Done,
				},
			},
			{
				name: "talos minor upgrade while a talos upgrade is unfinished",
				from: clusterVersions{
					talosVersion:      "1.4.0",
					kubernetesVersion: "1.28.0",
				},
				to: clusterVersions{
					talosVersion: "1.5.0",
				},
				talosUpgrading: &ongoingTalosUpgrade{
					lastUpgradeVersion: "1.3.4",
					phase:              specs.TalosUpgradeStatusSpec_Upgrading,
				},
				shouldFail:    true,
				errorIs:       validated.IsValidationError,
				errorContains: `upgrading Talos to "1.5.0" is not supported while the upgrade from "1.3.4" to "1.4.0" is in progress`,
			},
			{
				name: "talos minor upgrade after a finished talos upgrade",
				from: clusterVersions{
					talosVersion:      "1.4.0",
					kubernetesVersion: "1.28.0",
				},
				to: clusterVersions{
					talosVersion: "1.5.0",
				},
				talosUpgrading: &ongoingTalosUpgrade{
					lastUpgradeVersion: "1.4.0",
					phase:              specs.TalosUpgradeStatusSpec_Done,
				},
			},
			{
				name: "talos minor downgrade to a different version during talos upgrade",
				from: clusterVersions{
					talosVersion:      "1.5.0",
					kubernetesVersion: "1.27.0",
				},
				to: clusterVersions{
					talosVersion: "1.4.0",
				},
				talosUpgrading: &ongoingTalosUpgrade{
					lastUpgradeVersion: "1.4.1",
					phase:              specs.TalosUpgradeStatusSpec_Upgrading,
				},
				shouldFail:    true,
				errorIs:       validated.IsValidationError,
				errorContains: `downgrading Talos from "1.5.0" to "1.4.0" is not supported`,
			},
		}

		// update
		for _, tc := range updateTests {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()

				// generate random cluster name
				clusterName := "test-cluster-" + GenerateRandomString(t, 6)

				cluster := omnires.NewCluster(clusterName)
				clusterConfigVersion := omnires.NewClusterConfigVersion(clusterName)

				t.Cleanup(func() {
					_ = innerSt.Destroy(ctx, cluster.Metadata())              //nolint:errcheck // ignore error on cleanup
					_ = innerSt.Destroy(ctx, clusterConfigVersion.Metadata()) //nolint:errcheck // ignore error on cleanup
				})

				cluster.TypedSpec().Value.TalosVersion = tc.from.talosVersion
				cluster.TypedSpec().Value.KubernetesVersion = tc.from.kubernetesVersion
				cluster.TypedSpec().Value.Features = tc.from.features

				clusterConfigVersion.TypedSpec().Value.Version = tc.from.talosVersion
				clusterConfigVersion.TypedSpec().Value.InitialVersion = tc.from.talosVersion

				require.NoError(t, innerSt.Create(ctx, cluster))
				require.NoError(t, innerSt.Create(ctx, clusterConfigVersion))

				if tc.upgrading != nil {
					kubernetesUpgrade := omnires.NewKubernetesUpgradeStatus(clusterName)

					t.Cleanup(func() {
						_ = innerSt.Destroy(ctx, kubernetesUpgrade.Metadata()) //nolint:errcheck // ignore error on cleanup
					})

					kubernetesUpgrade.TypedSpec().Value.LastUpgradeVersion = tc.upgrading.fromVersion
					kubernetesUpgrade.TypedSpec().Value.CurrentUpgradeVersion = tc.upgrading.toVersion
					kubernetesUpgrade.TypedSpec().Value.Phase = tc.upgrading.phase
					require.NoError(t, innerSt.Create(ctx, kubernetesUpgrade))
				}

				if tc.talosUpgrading != nil {
					talosUpgrade := omnires.NewTalosUpgradeStatus(clusterName)

					t.Cleanup(func() {
						_ = innerSt.Destroy(ctx, talosUpgrade.Metadata()) //nolint:errcheck // ignore error on cleanup
					})

					talosUpgrade.TypedSpec().Value.LastUpgradeVersion = tc.talosUpgrading.lastUpgradeVersion
					talosUpgrade.TypedSpec().Value.Phase = tc.talosUpgrading.phase
					require.NoError(t, innerSt.Create(ctx, talosUpgrade))
				}

				if tc.to.talosVersion != "" {
					cluster.TypedSpec().Value.TalosVersion = tc.to.talosVersion
				}

				if tc.to.kubernetesVersion != "" {
					cluster.TypedSpec().Value.KubernetesVersion = tc.to.kubernetesVersion
				}

				if tc.to.features != nil {
					cluster.TypedSpec().Value.Features = tc.to.features
				}

				err := st.Update(ctx, cluster)

				if tc.shouldFail {
					require.Error(t, err, "update expected to fail")

					if tc.errorIs != nil {
						require.True(t, tc.errorIs(err), "expected error to be")
					}

					if tc.errorContains != "" {
						assert.ErrorContains(t, err, tc.errorContains)
					}
				} else {
					assert.NoError(t, err, "update expected to succeed")
				}
			})
		}
	})
}

func TestClusterUseEmbeddedDiscoveryServiceValidation(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	t.Cleanup(cancel)

	buildState := func(conf config.EmbeddedDiscoveryService) (inner, outer state.State) {
		innerSt := state.WrapCore(inmem.NewState())
		st := validated.NewState(innerSt, validations.ClusterValidationOptions(state.WrapCore(innerSt), config.EtcdBackup{}, conf)...)

		return innerSt, state.WrapCore(st)
	}

	t.Run("disabled instance-wide - create", func(t *testing.T) {
		t.Parallel()

		_, st := buildState(config.EmbeddedDiscoveryService{
			Enabled: new(false),
		})

		cluster := omnires.NewCluster("test")

		cluster.TypedSpec().Value.Features = &specs.ClusterSpec_Features{
			UseEmbeddedDiscoveryService: true,
		}

		err := st.Create(ctx, cluster)

		require.True(t, validated.IsValidationError(err), "expected validation error")
		assert.ErrorContains(t, err, "embedded discovery service is not enabled")
	})

	t.Run("disabled instance-wide - update", func(t *testing.T) {
		t.Parallel()

		// prepare a cluster which has the feature enabled, while it is disabled instance-wide
		innerSt, st := buildState(config.EmbeddedDiscoveryService{
			Enabled: new(false),
		})

		talosVersion := omnires.NewTalosVersion("1.7.4")
		talosVersion.TypedSpec().Value.CompatibleKubernetesVersions = []string{"1.30.1"}

		require.NoError(t, st.Create(ctx, talosVersion))

		cluster := omnires.NewCluster("test")
		cluster.TypedSpec().Value.TalosVersion = "1.7.4"
		cluster.TypedSpec().Value.KubernetesVersion = "1.30.1"

		cluster.TypedSpec().Value.Features = &specs.ClusterSpec_Features{
			UseEmbeddedDiscoveryService: true,
		}

		require.NoError(t, innerSt.Create(ctx, cluster)) // use innerSt to skip the validation

		// update the cluster - it must pass through despite the feature being disabled instance wide, as the feature flag value is not changed
		cluster.TypedSpec().Value.Features.UseEmbeddedDiscoveryService = true
		cluster.TypedSpec().Value.Features.EnableWorkloadProxy = true

		assert.NoError(t, st.Update(ctx, cluster))
	})

	t.Run("enabled instance-wide", func(t *testing.T) {
		t.Parallel()

		_, st := buildState(config.EmbeddedDiscoveryService{
			Enabled: new(true),
		})

		talosVersion := omnires.NewTalosVersion("1.7.4")
		talosVersion.TypedSpec().Value.CompatibleKubernetesVersions = []string{"1.30.1"}

		require.NoError(t, st.Create(ctx, talosVersion))

		cluster := omnires.NewCluster("test")
		cluster.TypedSpec().Value.TalosVersion = "1.7.4"
		cluster.TypedSpec().Value.KubernetesVersion = "1.30.1"
		cluster.TypedSpec().Value.Features = &specs.ClusterSpec_Features{
			UseEmbeddedDiscoveryService: true,
		}

		require.NoError(t, st.Create(ctx, cluster))

		cluster.TypedSpec().Value.Features.UseEmbeddedDiscoveryService = false
		require.NoError(t, st.Update(ctx, cluster))
	})

	t.Run("disabling public rejected on Talos < 1.14", func(t *testing.T) {
		t.Parallel()

		_, st := buildState(config.EmbeddedDiscoveryService{
			Enabled: new(true),
		})

		talosVersion := omnires.NewTalosVersion("1.13.0")
		talosVersion.TypedSpec().Value.CompatibleKubernetesVersions = []string{"1.30.1"}

		require.NoError(t, st.Create(ctx, talosVersion))

		cluster := omnires.NewCluster("test")
		cluster.TypedSpec().Value.TalosVersion = "1.13.0"
		cluster.TypedSpec().Value.KubernetesVersion = "1.30.1"
		cluster.TypedSpec().Value.Features = &specs.ClusterSpec_Features{
			UseEmbeddedDiscoveryService:   true,
			DisablePublicDiscoveryService: true,
		}

		err := st.Create(ctx, cluster)

		require.True(t, validated.IsValidationError(err), "expected validation error")
		assert.ErrorContains(t, err, "Talos config contract 1.14 or newer")
	})

	t.Run("disabling public accepted on Talos 1.14+", func(t *testing.T) {
		t.Parallel()

		_, st := buildState(config.EmbeddedDiscoveryService{
			Enabled: new(true),
		})

		talosVersion := omnires.NewTalosVersion("1.14.0")
		talosVersion.TypedSpec().Value.CompatibleKubernetesVersions = []string{"1.30.1"}

		require.NoError(t, st.Create(ctx, talosVersion))

		cluster := omnires.NewCluster("test")
		cluster.TypedSpec().Value.TalosVersion = "1.14.0"
		cluster.TypedSpec().Value.KubernetesVersion = "1.30.1"
		cluster.TypedSpec().Value.Features = &specs.ClusterSpec_Features{
			UseEmbeddedDiscoveryService:   true,
			DisablePublicDiscoveryService: true,
		}

		require.NoError(t, st.Create(ctx, cluster))
	})

	t.Run("disabling public rejected on create with version contract < 1.14", func(t *testing.T) {
		t.Parallel()

		_, st := buildState(config.EmbeddedDiscoveryService{
			Enabled: new(true),
		})

		talosVersion := omnires.NewTalosVersion("1.14.0")
		talosVersion.TypedSpec().Value.CompatibleKubernetesVersions = []string{"1.30.1"}

		require.NoError(t, st.Create(ctx, talosVersion))

		contract := omnires.NewClusterConfigVersionContract("test")
		contract.TypedSpec().Value.Version = "v1.13"
		require.NoError(t, st.Create(ctx, contract))

		cluster := omnires.NewCluster("test")
		cluster.TypedSpec().Value.TalosVersion = "1.14.0"
		cluster.TypedSpec().Value.KubernetesVersion = "1.30.1"
		cluster.TypedSpec().Value.Features = &specs.ClusterSpec_Features{
			UseEmbeddedDiscoveryService:   true,
			DisablePublicDiscoveryService: true,
		}

		err := st.Create(ctx, cluster)

		require.True(t, validated.IsValidationError(err), "expected validation error")
		assert.ErrorContains(t, err, "Talos config contract 1.14 or newer")
	})

	t.Run("disabling public rejected on Talos < 1.14 even without embedded", func(t *testing.T) {
		t.Parallel()

		_, st := buildState(config.EmbeddedDiscoveryService{
			Enabled: new(true),
		})

		talosVersion := omnires.NewTalosVersion("1.13.0")
		talosVersion.TypedSpec().Value.CompatibleKubernetesVersions = []string{"1.30.1"}

		require.NoError(t, st.Create(ctx, talosVersion))

		// the public opt-out alone (embedded off) still requires a 1.14+ config
		cluster := omnires.NewCluster("test")
		cluster.TypedSpec().Value.TalosVersion = "1.13.0"
		cluster.TypedSpec().Value.KubernetesVersion = "1.30.1"
		cluster.TypedSpec().Value.Features = &specs.ClusterSpec_Features{
			DisablePublicDiscoveryService: true,
		}

		err := st.Create(ctx, cluster)

		require.True(t, validated.IsValidationError(err), "expected validation error")
		assert.ErrorContains(t, err, "Talos config contract 1.14 or newer")
	})

	t.Run("disabling public rejected when cluster was created before 1.14", func(t *testing.T) {
		t.Parallel()

		innerSt, st := buildState(config.EmbeddedDiscoveryService{
			Enabled: new(true),
		})

		for _, v := range []string{"1.13.0", "1.14.0"} {
			talosVersion := omnires.NewTalosVersion(v)
			talosVersion.TypedSpec().Value.CompatibleKubernetesVersions = []string{"1.30.1"}

			require.NoError(t, st.Create(ctx, talosVersion))
		}

		// the cluster was created at 1.13 (legacy base config), pinned by ClusterConfigVersion, then upgraded to 1.14
		configVersion := omnires.NewClusterConfigVersion("test")
		configVersion.TypedSpec().Value.Version = "v1.13"
		configVersion.TypedSpec().Value.InitialVersion = "v1.13"
		require.NoError(t, innerSt.Create(ctx, configVersion))

		cluster := omnires.NewCluster("test")
		cluster.TypedSpec().Value.TalosVersion = "1.13.0"
		cluster.TypedSpec().Value.KubernetesVersion = "1.30.1"
		cluster.TypedSpec().Value.Features = &specs.ClusterSpec_Features{UseEmbeddedDiscoveryService: true}
		require.NoError(t, innerSt.Create(ctx, cluster)) // use innerSt to skip validation on the initial state

		// upgrade to 1.14 and try to disable public - rejected because the base config format is pinned to 1.13
		cluster.TypedSpec().Value.TalosVersion = "1.14.0"
		cluster.TypedSpec().Value.Features.DisablePublicDiscoveryService = true

		err := st.Update(ctx, cluster)

		require.True(t, validated.IsValidationError(err), "expected validation error")
		assert.ErrorContains(t, err, "Talos config contract 1.14 or newer")
	})

	t.Run("disabling discovery entirely rejected on Talos 1.14+", func(t *testing.T) {
		t.Parallel()

		_, st := buildState(config.EmbeddedDiscoveryService{
			Enabled: new(true),
		})

		talosVersion := omnires.NewTalosVersion("1.14.0")
		talosVersion.TypedSpec().Value.CompatibleKubernetesVersions = []string{"1.30.1"}

		require.NoError(t, st.Create(ctx, talosVersion))

		// public off with the embedded service also off would leave the cluster without any discovery service
		cluster := omnires.NewCluster("test")
		cluster.TypedSpec().Value.TalosVersion = "1.14.0"
		cluster.TypedSpec().Value.KubernetesVersion = "1.30.1"
		cluster.TypedSpec().Value.Features = &specs.ClusterSpec_Features{
			DisablePublicDiscoveryService: true,
		}

		err := st.Create(ctx, cluster)

		require.True(t, validated.IsValidationError(err), "expected validation error")
		assert.ErrorContains(t, err, "cannot be disabled entirely")
	})
}

func TestRelationLabelsValidation(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	t.Cleanup(cancel)

	innerSt := state.WrapCore(inmem.NewState())
	st := validated.NewState(innerSt, validations.RelationLabelsValidationOptions()...)

	clusterID := "test-cluster" //nolint:goconst
	differentClusterID := "different-cluster"
	machineSetID := "test-machine-set"
	differentMachineSetID := "different-machine-set"
	machineSetNodeID := "test-machine-set-node"

	// MachineSet

	machineSet := omnires.NewMachineSet(machineSetID)

	err := st.Create(ctx, machineSet)
	assert.True(t, validated.IsValidationError(err), "expected validation error")
	assert.ErrorContains(t, err, fmt.Sprintf(`label "%s" does not exist`, omnires.LabelCluster))

	machineSet.Metadata().Labels().Set(omnires.LabelCluster, clusterID)

	assert.NoError(t, st.Create(ctx, machineSet))

	machineSet.Metadata().Labels().Delete(omnires.LabelCluster)

	err = st.Update(ctx, machineSet)
	assert.True(t, validated.IsValidationError(err), "expected validation error")
	assert.ErrorContains(t, err, fmt.Sprintf(`label "%s" does not exist`, omnires.LabelCluster))

	machineSet.Metadata().Labels().Set(omnires.LabelCluster, clusterID)

	assert.NoError(t, st.Update(ctx, machineSet))

	machineSet.Metadata().Labels().Set(omnires.LabelCluster, differentClusterID)

	err = st.Update(ctx, machineSet)
	assert.True(t, validated.IsValidationError(err), "expected validation error")
	assert.ErrorContains(t, err, fmt.Sprintf(`changing value of label "%s" from "%s" to "%s"`, omnires.LabelCluster, clusterID, differentClusterID))

	// MachineSetNode

	machineSet.Metadata().Labels().Set(omnires.LabelCluster, clusterID)

	machineSetNode := omnires.NewMachineSetNode(machineSetNodeID, machineSet)

	machineSetNode.Metadata().Labels().Delete(omnires.LabelCluster)
	machineSetNode.Metadata().Labels().Delete(omnires.LabelMachineSet)

	err = st.Create(ctx, machineSetNode)

	assert.True(t, validated.IsValidationError(err), "expected validation error")
	assert.ErrorContains(t, err, fmt.Sprintf(`label "%s" does not exist`, omnires.LabelCluster))
	assert.ErrorContains(t, err, fmt.Sprintf(`label "%s" does not exist`, omnires.LabelMachineSet))

	machineSetNode.Metadata().Labels().Set(omnires.LabelCluster, clusterID)
	machineSetNode.Metadata().Labels().Set(omnires.LabelMachineSet, machineSetID)

	assert.NoError(t, st.Create(ctx, machineSetNode))

	machineSetNode.Metadata().Labels().Delete(omnires.LabelCluster)
	machineSetNode.Metadata().Labels().Delete(omnires.LabelMachineSet)

	err = st.Update(ctx, machineSetNode)
	assert.True(t, validated.IsValidationError(err), "expected validation error")
	assert.ErrorContains(t, err, fmt.Sprintf(`label "%s" does not exist`, omnires.LabelCluster))
	assert.ErrorContains(t, err, fmt.Sprintf(`label "%s" does not exist`, omnires.LabelMachineSet))

	machineSetNode.Metadata().Labels().Set(omnires.LabelCluster, clusterID)
	machineSetNode.Metadata().Labels().Set(omnires.LabelMachineSet, machineSetID)

	assert.NoError(t, st.Update(ctx, machineSetNode))

	machineSetNode.Metadata().Labels().Set(omnires.LabelCluster, differentClusterID)
	machineSetNode.Metadata().Labels().Set(omnires.LabelMachineSet, differentMachineSetID)

	err = st.Update(ctx, machineSetNode)
	assert.True(t, validated.IsValidationError(err), "expected validation error")
	assert.ErrorContains(t, err, fmt.Sprintf(`changing value of label "%s" from "%s" to "%s"`, omnires.LabelCluster, clusterID, differentClusterID))
	assert.ErrorContains(t, err, fmt.Sprintf(`changing value of label "%s" from "%s" to "%s"`, omnires.LabelMachineSet, machineSetID, differentMachineSetID))
}

func TestMachineSetValidation(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	t.Cleanup(cancel)

	etcdBackupStoreFactory, err := store.NewStoreFactory(config.EtcdBackup{})
	require.NoError(t, err)

	innerSt := state.WrapCore(inmem.NewState())
	st := validated.NewState(innerSt, validations.MachineSetValidationOptions(innerSt, etcdBackupStoreFactory)...)

	machineSet1 := omnires.NewMachineSet("test-cluster-wrong-suffix")

	// cluster doesn't exist

	err = st.Create(ctx, machineSet1)
	assert.True(t, validated.IsValidationError(err), "expected validation error")
	assert.ErrorContains(t, err, "does not exist")

	require.NoError(t, st.Create(ctx, omnires.NewCluster("test-cluster")))

	machineSet1.Metadata().Labels().Set(omnires.LabelCluster, "test-cluster")

	// no role label

	err = st.Create(ctx, machineSet1)
	assert.True(t, validated.IsValidationError(err), "expected validation error")
	assert.ErrorContains(t, err, "machine set must have either")

	require.NoError(t, st.Create(ctx, omnires.NewCluster("wrong-cluster")))
	machineSet1.Metadata().Labels().Set(omnires.LabelControlPlaneRole, "")
	machineSet1.Metadata().Labels().Set(omnires.LabelCluster, "wrong-cluster")

	// machine set with a wrong prefix

	err = st.Create(ctx, machineSet1)
	assert.True(t, validated.IsValidationError(err), "expected validation error")
	assert.ErrorContains(t, err, `machine set of cluster "wrong-cluster" ID must have "wrong-cluster-" as prefix`)

	machineSet1.Metadata().Labels().Set(omnires.LabelCluster, "test-cluster")

	// control plane machine set with wrong id

	err = st.Create(ctx, machineSet1)
	assert.True(t, validated.IsValidationError(err), "expected validation error")
	assert.ErrorContains(t, err, "control plane machine set must have ID")

	// control plane machine set with correct id on already bootstrapped cluster

	status := omnires.NewClusterBootstrapStatus("test-cluster")

	status.TypedSpec().Value.Bootstrapped = true

	require.NoError(t, st.Create(ctx, status))

	machineSet2 := omnires.NewMachineSet("test-cluster-control-planes")

	machineSet2.Metadata().Labels().Set(omnires.LabelControlPlaneRole, "")
	machineSet2.Metadata().Labels().Set(omnires.LabelCluster, "test-cluster")

	err = st.Create(ctx, machineSet2)
	assert.True(t, validated.IsValidationError(err), "expected validation error")
	assert.ErrorContains(t, err, "adding control plane machine set to an already bootstrapped cluster is not allowed")

	require.NoError(t, st.Destroy(ctx, status.Metadata()))

	// control plane machine set with correct id

	err = st.Create(ctx, machineSet2)
	assert.NoError(t, err)

	// worker machine set with id reserved for control plane

	machineSet3 := omnires.NewMachineSet("test-cluster-control-planes")

	machineSet3.Metadata().Labels().Set(omnires.LabelCluster, "test-cluster")
	machineSet3.Metadata().Labels().Set(omnires.LabelWorkerRole, "")

	err = st.Create(ctx, machineSet3)
	assert.True(t, validated.IsValidationError(err), "expected validation error")
	assert.ErrorContains(t, err, `worker machine set ID must not end with "-control-planes"`)

	// the same name is reserved for a cluster that does not exist yet, so it cannot be taken in advance
	squattingMachineSet := omnires.NewMachineSet("test-cluster-eu-control-planes")

	squattingMachineSet.Metadata().Labels().Set(omnires.LabelCluster, "test-cluster")
	squattingMachineSet.Metadata().Labels().Set(omnires.LabelWorkerRole, "")

	err = st.Create(ctx, squattingMachineSet)
	assert.True(t, validated.IsValidationError(err), "expected validation error")
	assert.ErrorContains(t, err, `worker machine set ID must not end with "-control-planes"`)

	// an ordinary worker machine set of the same shape is still fine
	ordinaryMachineSet := omnires.NewMachineSet("test-cluster-eu-workers")

	ordinaryMachineSet.Metadata().Labels().Set(omnires.LabelCluster, "test-cluster")
	ordinaryMachineSet.Metadata().Labels().Set(omnires.LabelWorkerRole, "")

	assert.NoError(t, st.Create(ctx, ordinaryMachineSet))

	// no cluster exists

	machineSet4 := omnires.NewMachineSet("test-cluster-tearing-down-control-planes")
	machineSet4.Metadata().Labels().Set(omnires.LabelCluster, "test-cluster-tearing-down")
	machineSet4.Metadata().Labels().Set(omnires.LabelControlPlaneRole, "")

	// cluster exists and is tearing down

	require.NoError(t, st.Create(ctx, omnires.NewCluster("test-cluster-tearing-down")))
	_, err = state.WrapCore(st).Teardown(ctx, omnires.NewCluster("test-cluster-tearing-down").Metadata())
	require.NoError(t, err)

	err = st.Create(ctx, machineSet4)
	assert.True(t, validated.IsValidationError(err), "expected validation error")
	assert.ErrorContains(t, err, "tearing down")
}

func TestMachineSetBootstrapSpecValidation(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	t.Cleanup(cancel)

	clusterID := "test-cluster"
	aesCBCSecret := "aes-cbc-secret"
	secretboxEncryptionSecret := "secretbox-secret"
	clusterUUID := "70fcf307-f9be-40dc-81de-6a427adfc1d4"
	snapshotName := "test-snapshot"

	etcdBackupStoreFactory := mockEtcdBackupStoreFactory{
		store: &mockEtcdBackupStore{
			clusterUUID:  clusterUUID,
			snapshotName: snapshotName,
			backupData: etcdbackup.BackupData{
				AESCBCEncryptionSecret:    aesCBCSecret,
				SecretboxEncryptionSecret: secretboxEncryptionSecret,
			},
		},
	}

	innerSt := state.WrapCore(inmem.NewState())
	st := validated.NewState(innerSt, validations.MachineSetValidationOptions(innerSt, &etcdBackupStoreFactory)...)

	cluster := omnires.NewCluster(clusterID)

	require.NoError(t, st.Create(ctx, cluster))

	// worker machine set with bootstrap spec - not allowed

	workerMachineSet := omnires.NewMachineSet(omnires.WorkersResourceID(clusterID))

	workerMachineSet.Metadata().Labels().Set(omnires.LabelCluster, clusterID)
	workerMachineSet.Metadata().Labels().Set(omnires.LabelWorkerRole, "")

	workerMachineSet.TypedSpec().Value.BootstrapSpec = &specs.MachineSetSpec_BootstrapSpec{
		ClusterUuid: clusterUUID,
		Snapshot:    snapshotName,
	}

	err := st.Create(ctx, workerMachineSet)
	assert.True(t, validated.IsValidationError(err), "expected validation error")
	assert.ErrorContains(t, err, "bootstrap spec is not allowed for worker machine sets")

	// cluster UUID mismatch

	clusterUUIDRes := omnires.NewClusterUUID(clusterID)
	clusterUUIDRes.TypedSpec().Value.Uuid = clusterUUID

	clusterUUIDRes.Metadata().Labels().Set(omnires.LabelClusterUUID, clusterUUID)

	require.NoError(t, st.Create(ctx, clusterUUIDRes))

	backupData := omnires.NewBackupData(clusterID)
	backupData.TypedSpec().Value.AesCbcEncryptionSecret = "wrong-aes-cbc-secret"
	backupData.TypedSpec().Value.SecretboxEncryptionSecret = "wrong-secretbox-secret"
	backupData.TypedSpec().Value.EncryptionKey = []byte("wvd90ml3i7z9td0g2skir9mym6ax4zoz")

	require.NoError(t, st.Create(ctx, backupData))

	controlPlaneMachineSet := omnires.NewMachineSet(omnires.ControlPlanesResourceID(clusterID))

	controlPlaneMachineSet.Metadata().Labels().Set(omnires.LabelControlPlaneRole, "")
	controlPlaneMachineSet.Metadata().Labels().Set(omnires.LabelCluster, clusterID)

	// non-existent snapshot

	controlPlaneMachineSet.TypedSpec().Value.BootstrapSpec = &specs.MachineSetSpec_BootstrapSpec{
		ClusterUuid: clusterUUID,
		Snapshot:    "wrong-snapshot-name",
	}

	err = st.Create(ctx, controlPlaneMachineSet)
	assert.True(t, validated.IsValidationError(err), "expected validation error")
	assert.ErrorContains(t, err, "not found")

	// aes cbc encryption secret mismatch

	controlPlaneMachineSet.TypedSpec().Value.BootstrapSpec = &specs.MachineSetSpec_BootstrapSpec{
		ClusterUuid: clusterUUID,
		Snapshot:    snapshotName,
	}

	err = st.Create(ctx, controlPlaneMachineSet)
	assert.True(t, validated.IsValidationError(err), "expected validation error")
	assert.ErrorContains(t, err, "aes cbc encryption secret mismatch")

	// secretbox encryption secret mismatch

	backupData.TypedSpec().Value.AesCbcEncryptionSecret = aesCBCSecret

	require.NoError(t, st.Update(ctx, backupData))

	err = st.Create(ctx, controlPlaneMachineSet)
	assert.True(t, validated.IsValidationError(err), "expected validation error")
	assert.ErrorContains(t, err, "secretbox encryption secret mismatch")

	// success

	backupData.TypedSpec().Value.SecretboxEncryptionSecret = secretboxEncryptionSecret

	require.NoError(t, st.Update(ctx, backupData))

	assert.NoError(t, st.Create(ctx, controlPlaneMachineSet))

	// update bootstrap spec, which is immutable

	controlPlaneMachineSet.TypedSpec().Value.BootstrapSpec = &specs.MachineSetSpec_BootstrapSpec{
		ClusterUuid: clusterUUID,
		Snapshot:    "different",
	}

	err = st.Update(ctx, controlPlaneMachineSet)
	assert.True(t, validated.IsValidationError(err), "expected validation error")
	assert.ErrorContains(t, err, "bootstrap spec is immutable after creation")

	// remove bootstrap spec before the cluster is bootstrapped - not allowed

	controlPlaneMachineSet.TypedSpec().Value.BootstrapSpec = nil

	err = st.Update(ctx, controlPlaneMachineSet)
	assert.True(t, validated.IsValidationError(err), "expected validation error")
	assert.ErrorContains(t, err, "bootstrap spec can only be removed after the cluster is bootstrapped")

	// mark the cluster as bootstrapped

	bootstrapStatus := omnires.NewClusterBootstrapStatus(clusterID)
	bootstrapStatus.TypedSpec().Value.Bootstrapped = true

	require.NoError(t, st.Create(ctx, bootstrapStatus))

	// change bootstrap spec after the cluster is bootstrapped - still not allowed

	controlPlaneMachineSet.TypedSpec().Value.BootstrapSpec = &specs.MachineSetSpec_BootstrapSpec{
		ClusterUuid: clusterUUID,
		Snapshot:    "different",
	}

	err = st.Update(ctx, controlPlaneMachineSet)
	assert.True(t, validated.IsValidationError(err), "expected validation error")
	assert.ErrorContains(t, err, "bootstrap spec is immutable after creation")

	// remove bootstrap spec after the cluster is bootstrapped - allowed

	controlPlaneMachineSet.TypedSpec().Value.BootstrapSpec = nil

	assert.NoError(t, st.Update(ctx, controlPlaneMachineSet))

	// add bootstrap spec back after removal - not allowed

	controlPlaneMachineSet.TypedSpec().Value.BootstrapSpec = &specs.MachineSetSpec_BootstrapSpec{
		ClusterUuid: clusterUUID,
		Snapshot:    snapshotName,
	}

	err = st.Update(ctx, controlPlaneMachineSet)
	assert.True(t, validated.IsValidationError(err), "expected validation error")
	assert.ErrorContains(t, err, "bootstrap spec is immutable after creation")
}

func TestMachineSetBootstrapSnapshotValidation(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name        string
		snapshot    string
		errContains string
	}{
		{
			name:     "empty snapshot",
			snapshot: "",
		},
		{
			name:     "canonical snapshot name",
			snapshot: "00000000FFFFFFFF.snapshot",
		},
		{
			name:     "nested path under cluster prefix",
			snapshot: "archive/2024/cluster-foo/00000000FFFFFFFF.snapshot",
		},
		{
			name:        "parent directory traversal",
			snapshot:    "../OTHER-CLUSTER/00000000FFFFFFFF.snapshot",
			errContains: "must be a relative path",
		},
		{
			name:        "absolute path",
			snapshot:    "/etc/passwd",
			errContains: "must be a relative path",
		},
		{
			name:        "exceeds length cap",
			snapshot:    strings.Repeat("a", validations.MaxBootstrapSnapshotLength+1),
			errContains: "too long",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			t.Cleanup(cancel)

			clusterID := "test-cluster"
			innerSt := state.WrapCore(inmem.NewState())
			st := validated.NewState(innerSt, validations.MachineSetValidationOptions(innerSt, &mockEtcdBackupStoreFactory{})...)

			require.NoError(t, st.Create(ctx, omnires.NewCluster(clusterID)))

			machineSet := omnires.NewMachineSet(omnires.ControlPlanesResourceID(clusterID))
			machineSet.Metadata().Labels().Set(omnires.LabelCluster, clusterID)
			machineSet.Metadata().Labels().Set(omnires.LabelControlPlaneRole, "")
			machineSet.TypedSpec().Value.BootstrapSpec = &specs.MachineSetSpec_BootstrapSpec{
				ClusterUuid: "70fcf307-f9be-40dc-81de-6a427adfc1d4",
				Snapshot:    tt.snapshot,
			}

			err := st.Create(ctx, machineSet)
			if tt.errContains == "" {
				// the syntactic check passes; the request still fails on the cluster-UUID lookup below it,
				// which is fine - we just need to confirm the syntactic error did not fire.
				if err != nil {
					assert.NotContains(t, err.Error(), "must be a relative path")
					assert.NotContains(t, err.Error(), "too long")
				}

				return
			}

			assert.True(t, validated.IsValidationError(err), "expected validation error, got %v", err)
			assert.ErrorContains(t, err, tt.errContains)
		})
	}
}

func TestMachineSetNodeValidations(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	t.Cleanup(cancel)

	innerSt := state.WrapCore(inmem.NewState())
	st := state.WrapCore(validated.NewState(innerSt, validations.MachineSetNodeValidationOptions(state.WrapCore(innerSt))...))

	cluster := omnires.NewCluster("test-cluster")
	machineSet := omnires.NewMachineSet("test-machine-set")
	machineSet.Metadata().Labels().Set(omnires.LabelCluster, "test-cluster")
	machineSetNode := omnires.NewMachineSetNode("test-machine-set", machineSet)
	machineStatus := omnires.NewMachineStatus(machineSetNode.Metadata().ID())

	machineStatus.TypedSpec().Value.TalosVersion = "1.12.1"
	cluster.TypedSpec().Value.TalosVersion = machineStatus.TypedSpec().Value.TalosVersion

	require.NoError(t, st.Create(ctx, cluster))
	require.NoError(t, st.Create(ctx, machineSet))
	require.NoError(t, st.Create(ctx, machineSetNode))
	require.NoError(t, st.Create(ctx, machineStatus))

	assert.NoError(t, safe.StateModify(ctx, st, machineSetNode, func(res *omnires.MachineSetNode) error {
		res.Metadata().Annotations().Set(omnires.MachineLocked, "")

		return nil
	}))

	require.NoError(t, safe.StateModify(ctx, st, cluster, func(res *omnires.Cluster) error {
		res.TypedSpec().Value.TalosVersion = "1.11.0"

		return nil
	}))

	assert.NoError(t, safe.StateModify(ctx, st, machineSetNode, func(res *omnires.MachineSetNode) error {
		res.Metadata().Annotations().Delete(omnires.MachineLocked)

		return nil
	}))
}

// TestMachineSetNodeMaintenanceInstallCompatibility verifies the relaxed version gate that allows
// not-installed >=1.13 maintenance machines to join clusters at a different (compatible) Talos minor,
// while still rejecting not-installed <1.13 minor mismatches.
func TestMachineSetNodeMaintenanceInstallCompatibility(t *testing.T) {
	t.Parallel()

	type tcase struct {
		name             string
		machineVersion   string
		clusterVersion   string
		installedSysDisk bool
		wantErr          bool
	}

	for _, tc := range []tcase{
		{
			name:           "not-installed 1.13 maintenance + 1.13 cluster - allowed (auto-install)",
			machineVersion: "1.13.0",
			clusterVersion: "1.13.4",
			wantErr:        false,
		},
		{
			name:           "not-installed 1.13 maintenance + 1.14 cluster - allowed (auto-install)",
			machineVersion: "1.13.0",
			clusterVersion: "1.14.0",
			wantErr:        false,
		},
		{
			name:           "not-installed 1.12 maintenance + 1.13 cluster - rejected (no install path)",
			machineVersion: "1.12.5",
			clusterVersion: "1.13.4",
			wantErr:        true,
		},
		{
			name:             "installed 1.12 + 1.13 cluster - allowed (legacy upgrade path)",
			machineVersion:   "1.12.5",
			installedSysDisk: true,
			clusterVersion:   "1.13.4",
			wantErr:          false,
		},
		{
			name:             "installed 1.14 + 1.13 cluster - rejected (downgrade)",
			machineVersion:   "1.14.0",
			installedSysDisk: true,
			clusterVersion:   "1.13.4",
			wantErr:          true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			t.Cleanup(cancel)

			innerSt := state.WrapCore(inmem.NewState())
			st := state.WrapCore(validated.NewState(innerSt, validations.MachineSetNodeValidationOptions(state.WrapCore(innerSt))...))

			cluster := omnires.NewCluster("c1")
			cluster.TypedSpec().Value.TalosVersion = tc.clusterVersion

			machineSet := omnires.NewMachineSet("c1-workers")
			machineSet.Metadata().Labels().Set(omnires.LabelCluster, "c1")

			machineStatus := omnires.NewMachineStatus("m1")
			machineStatus.TypedSpec().Value.TalosVersion = tc.machineVersion
			machineStatus.Metadata().Labels().Set(omnires.MachineStatusLabelTalosVersion, tc.machineVersion)

			if tc.installedSysDisk {
				machineStatus.Metadata().Labels().Set(omnires.MachineStatusLabelInstalled, "")
			}

			require.NoError(t, st.Create(ctx, cluster))
			require.NoError(t, st.Create(ctx, machineSet))
			require.NoError(t, st.Create(ctx, machineStatus))

			machineSetNode := omnires.NewMachineSetNode("m1", machineSet)

			err := st.Create(ctx, machineSetNode)
			if tc.wantErr {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func TestMachineSetLockedAnnotation(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	t.Cleanup(cancel)

	innerSt := state.WrapCore(inmem.NewState())
	st := validated.NewState(innerSt, validations.MachineSetNodeValidationOptions(state.WrapCore(innerSt))...)

	cluster := omnires.NewCluster("test-cluster")
	machineSet := omnires.NewMachineSet("test-machine-set")
	machineSet.Metadata().Labels().Set(omnires.LabelCluster, "test-cluster")
	machineSetNode := omnires.NewMachineSetNode("test-machine-set", machineSet)

	machineSetNode.Metadata().Annotations().Set(omnires.MachineLocked, "")

	assert := assert.New(t)

	require.NoError(t, st.Create(ctx, cluster))
	assert.NoError(st.Create(ctx, machineSet))
	assert.NoError(st.Create(ctx, machineSetNode))

	err := st.Destroy(ctx, machineSetNode.Metadata())
	assert.Error(err)
	assert.True(validated.IsValidationError(err), "expected validation error")
	assert.ErrorContains(err, "machine set node is locked")

	s := state.WrapCore(st)

	_, err = s.Teardown(ctx, machineSetNode.Metadata())
	assert.Error(err)
	assert.True(validated.IsValidationError(err), "expected validation error")
	assert.ErrorContains(err, "machine set node is locked")

	machineSet.Metadata().Labels().Set(omnires.LabelControlPlaneRole, "")
	assert.NoError(st.Update(ctx, machineSet))

	machineSetNode = omnires.NewMachineSetNode("test-machine-set-1", machineSet)
	assert.NoError(st.Create(ctx, machineSetNode))

	_, err = safe.StateUpdateWithConflicts(ctx, s, machineSetNode.Metadata(), func(n *omnires.MachineSetNode) error {
		n.Metadata().Annotations().Set(omnires.MachineLocked, "")

		return nil
	})

	assert.ErrorContains(err, "locking controlplanes is not allowed")

	machineSetNode = omnires.NewMachineSetNode("test-machine-set-2", machineSet)
	machineSetNode.Metadata().Annotations().Set(omnires.MachineLocked, "")
	assert.ErrorContains(st.Create(ctx, machineSetNode), "locking controlplanes is not allowed")
}

func TestClusterLockedAnnotation(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	t.Cleanup(cancel)

	innerSt := state.WrapCore(inmem.NewState())
	etcdBackupStoreFactory, err := store.NewStoreFactory(config.EtcdBackup{})
	etcdBackupConfig := config.EtcdBackup{
		TickInterval: new(time.Minute),
		MinInterval:  new(time.Hour),
		MaxInterval:  new(24 * time.Hour),
	}

	require.NoError(t, err)

	//nolint:prealloc
	var validationOptions []validated.StateOption

	validationOptions = append(validationOptions, validations.ClusterValidationOptions(state.WrapCore(innerSt), etcdBackupConfig, config.EmbeddedDiscoveryService{})...)
	validationOptions = append(validationOptions, validations.MachineSetNodeValidationOptions(state.WrapCore(innerSt))...)
	validationOptions = append(validationOptions, validations.MachineSetValidationOptions(state.WrapCore(innerSt), etcdBackupStoreFactory)...)

	st := validated.NewState(innerSt, validationOptions...)

	clusterID := "test-cluster"
	machineSetID := "test-cluster-control-planes"
	newMachineSetID := fmt.Sprintf("test-cluster-workers-%s", uuid.New())
	machineSetNodeID := fmt.Sprintf("machine-%s", uuid.New())
	newMachineSetNodeID := fmt.Sprintf("machine-%s", uuid.New())

	cluster := omnires.NewCluster(clusterID)
	cluster.TypedSpec().Value.KubernetesVersion = "1.32.7"
	cluster.TypedSpec().Value.TalosVersion = "1.10.6"
	clusterStatus := omnires.NewClusterStatus(clusterID)
	talosVersion := omnires.NewTalosVersion("1.10.6")
	talosVersion.TypedSpec().Value.CompatibleKubernetesVersions = []string{"1.32.7", "1.32.8"}
	machineSet := omnires.NewMachineSet(machineSetID)
	machineSet.Metadata().Labels().Set(omnires.LabelCluster, clusterID)
	machineSet.Metadata().Labels().Set(omnires.LabelControlPlaneRole, "")
	machineSetNode := omnires.NewMachineSetNode(machineSetNodeID, machineSet)

	assert := assert.New(t)

	assert.NoError(st.Create(ctx, talosVersion))
	assert.NoError(st.Create(ctx, cluster))
	assert.NoError(st.Create(ctx, machineSet))
	assert.NoError(st.Create(ctx, machineSetNode))
	assert.NoError(st.Create(ctx, clusterStatus))

	cluster.Metadata().Annotations().Set(omnires.ClusterLocked, "")
	assert.NoError(st.Update(ctx, cluster))

	newMachineSet := omnires.NewMachineSet(newMachineSetID)
	newMachineSet.Metadata().Labels().Set(omnires.LabelCluster, clusterID)
	newMachineSet.Metadata().Labels().Set(omnires.LabelWorkerRole, "")

	err = st.Create(ctx, newMachineSet)
	assert.Error(err)
	assert.True(validated.IsValidationError(err), "expected validation error")
	assert.ErrorContains(err, fmt.Sprintf(`adding machine set "%s" to the cluster "%s" is not allowed: the cluster is locked`, newMachineSetID, clusterID))

	err = st.Update(ctx, machineSet)
	assert.Error(err)
	assert.True(validated.IsValidationError(err), "expected validation error")
	assert.ErrorContains(err, fmt.Sprintf(`updating machine set "%s" on the cluster "%s" is not allowed: the cluster is locked`, machineSetID, clusterID))

	err = st.Destroy(ctx, machineSet.Metadata())
	assert.Error(err)
	assert.True(validated.IsValidationError(err), "expected validation error")
	assert.ErrorContains(err, fmt.Sprintf(`removing machine set "%s" from the cluster "%s" is not allowed: the cluster is locked`, machineSetID, clusterID))

	newMachineSetNode := omnires.NewMachineSetNode(newMachineSetNodeID, machineSet)
	newMachineSetNode.Metadata().Labels().Set(omnires.LabelCluster, clusterID)
	newMachineSetNode.Metadata().Labels().Set(omnires.LabelMachineSet, machineSetID)

	err = st.Create(ctx, newMachineSetNode)
	assert.Error(err)
	assert.True(validated.IsValidationError(err), "expected validation error")
	assert.ErrorContains(err, fmt.Sprintf(`adding machine set node to the machine set "%s" is not allowed: the cluster "%s" is locked`, machineSetID, clusterID))

	err = st.Update(ctx, machineSetNode)
	assert.Error(err)
	assert.True(validated.IsValidationError(err), "expected validation error")
	assert.ErrorContains(err, fmt.Sprintf(`updating machine set node on the machine set "%s" is not allowed: the cluster "%s" is locked`, machineSetID, clusterID))

	err = st.Destroy(ctx, machineSetNode.Metadata())
	assert.Error(err)
	assert.True(validated.IsValidationError(err), "expected validation error")
	assert.ErrorContains(err, fmt.Sprintf("removing machine set node from the machine set \"%s\" is not allowed: the cluster \"%s\" is locked", machineSetID, clusterID))

	err = st.Update(ctx, cluster)
	assert.Error(err)
	assert.True(validated.IsValidationError(err), "expected validation error")
	assert.ErrorContains(err, fmt.Sprintf(`updating cluster configuration is not allowed: the cluster "%s" is locked`, clusterID))

	err = st.Destroy(ctx, cluster.Metadata())
	assert.Error(err)
	assert.True(validated.IsValidationError(err), "expected validation error")
	assert.ErrorContains(err, fmt.Sprintf(`deletion is not allowed: the cluster "%s" is locked`, clusterID))

	cluster.Metadata().Annotations().Delete(omnires.ClusterLocked)
	assert.NoError(st.Update(ctx, cluster))

	cluster.TypedSpec().Value.KubernetesVersion = "1.32.8"

	assert.NoError(st.Update(ctx, cluster))
	assert.NoError(st.Create(ctx, newMachineSet))
	assert.NoError(st.Create(ctx, newMachineSetNode))
	assert.NoError(st.Update(ctx, machineSet))
	assert.NoError(st.Update(ctx, machineSetNode))
	assert.NoError(st.Destroy(ctx, machineSetNode.Metadata()))
	assert.NoError(st.Destroy(ctx, machineSet.Metadata()))
	assert.NoError(st.Destroy(ctx, cluster.Metadata()))
}

func TestClusterImport(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	t.Cleanup(cancel)

	innerSt := state.WrapCore(inmem.NewState())
	etcdBackupStoreFactory, err := store.NewStoreFactory(config.EtcdBackup{})
	etcdBackupConfig := config.EtcdBackup{
		TickInterval: new(time.Minute),
		MinInterval:  new(time.Hour),
		MaxInterval:  new(24 * time.Hour),
	}

	require.NoError(t, err)

	//nolint:prealloc
	var validationOptions []validated.StateOption

	validationOptions = append(validationOptions, validations.ClusterValidationOptions(state.WrapCore(innerSt), etcdBackupConfig, config.EmbeddedDiscoveryService{})...)
	validationOptions = append(validationOptions, validations.MachineSetNodeValidationOptions(state.WrapCore(innerSt))...)
	validationOptions = append(validationOptions, validations.MachineSetValidationOptions(state.WrapCore(innerSt), etcdBackupStoreFactory)...)

	st := validated.NewState(innerSt, validationOptions...)

	clusterID := "test-cluster"
	machineSetID := "test-cluster-control-planes"
	machineSetNodeID := fmt.Sprintf("machine-%s", uuid.New())

	cluster := omnires.NewCluster(clusterID)
	cluster.Metadata().Annotations().Set(omnires.ClusterLocked, "")
	cluster.Metadata().Annotations().Set(omnires.ClusterImportIsInProgress, "")
	cluster.Metadata().Annotations().Set(omnires.ClusterImportInitialTalosVersion, "1.10.6")
	cluster.Metadata().Annotations().Set(omnires.ClusterImportInitialKubernetesVersion, "1.32.7")
	cluster.TypedSpec().Value.KubernetesVersion = "1.32.7"
	cluster.TypedSpec().Value.TalosVersion = "1.10.6"
	clusterStatus := omnires.NewClusterStatus(clusterID)
	clusterStatus.Metadata().Labels().Set(omnires.LabelClusterTaintedByImporting, "")

	talosVersion := omnires.NewTalosVersion("1.10.6")
	talosVersion.TypedSpec().Value.CompatibleKubernetesVersions = []string{"1.32.7", "1.32.8"}
	machineSet := omnires.NewMachineSet(machineSetID)
	machineSet.Metadata().Labels().Set(omnires.LabelCluster, clusterID)
	machineSet.Metadata().Labels().Set(omnires.LabelControlPlaneRole, "")
	machineSetNode := omnires.NewMachineSetNode(machineSetNodeID, machineSet)

	assert := assert.New(t)

	assert.NoError(st.Create(ctx, talosVersion))
	assert.NoError(st.Create(ctx, cluster))
	assert.NoError(st.Create(ctx, machineSet))
	assert.NoError(st.Create(ctx, machineSetNode))
	assert.NoError(st.Create(ctx, clusterStatus))

	assert.Error(st.Destroy(ctx, machineSetNode.Metadata()))

	err = st.Destroy(ctx, machineSet.Metadata())
	assert.Error(err)
	assert.True(validated.IsValidationError(err), "expected validation error")
	assert.ErrorContains(err, fmt.Sprintf(`removing machine set "%s" from the cluster "%s" is not allowed: the cluster is locked`, machineSetID, clusterID))

	err = st.Destroy(ctx, machineSetNode.Metadata())
	assert.Error(err)
	assert.True(validated.IsValidationError(err), "expected validation error")
	assert.ErrorContains(err, fmt.Sprintf("removing machine set node from the machine set \"%s\" is not allowed: the cluster \"%s\" is locked", machineSetID, clusterID))

	assert.NoError(st.Destroy(ctx, cluster.Metadata()))
}

func TestClusterImportInitialVersions(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	t.Cleanup(cancel)

	innerSt := state.WrapCore(inmem.NewState())
	st := validated.NewState(innerSt, validations.ClusterValidationOptions(state.WrapCore(innerSt), config.EtcdBackup{}, config.EmbeddedDiscoveryService{})...)

	talosVersion := omnires.NewTalosVersion("1.10.6")
	talosVersion.TypedSpec().Value.CompatibleKubernetesVersions = []string{"1.32.7"}

	require.NoError(t, st.Create(ctx, talosVersion))

	newImportedCluster := func(id string, annotations map[string]string) *omnires.Cluster {
		cluster := omnires.NewCluster(id)
		cluster.Metadata().Annotations().Set(omnires.ClusterLocked, "")
		cluster.Metadata().Annotations().Set(omnires.ClusterImportIsInProgress, "")
		cluster.TypedSpec().Value.KubernetesVersion = "1.32.7"
		cluster.TypedSpec().Value.TalosVersion = "1.10.6"

		for key, value := range annotations {
			cluster.Metadata().Annotations().Set(key, value)
		}

		return cluster
	}

	for _, tc := range []struct {
		annotations map[string]string
		name        string
		expectedErr string
	}{
		{
			name:        "no initial versions",
			expectedErr: fmt.Sprintf("the %q annotation is required", omnires.ClusterImportInitialTalosVersion),
		},
		{
			name:        "no initial Kubernetes version",
			annotations: map[string]string{omnires.ClusterImportInitialTalosVersion: "1.10.6"},
			expectedErr: fmt.Sprintf("the %q annotation is required", omnires.ClusterImportInitialKubernetesVersion),
		},
		{
			name: "both initial versions",
			annotations: map[string]string{
				omnires.ClusterImportInitialTalosVersion:      "1.10.6",
				omnires.ClusterImportInitialKubernetesVersion: "1.32.7",
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			err := st.Create(ctx, newImportedCluster(strings.ReplaceAll(tc.name, " ", "-"), tc.annotations))
			if tc.expectedErr == "" {
				require.NoError(t, err)

				return
			}

			require.True(t, validated.IsValidationError(err), "expected validation error, got: %v", err)
			require.ErrorContains(t, err, tc.expectedErr)
		})
	}
}

func TestCreateIdentityValidation(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	t.Cleanup(cancel)

	innerSt := state.WrapCore(inmem.NewState())
	st := validated.NewState(innerSt, validations.IdentityValidationOptions(config.SAML{})...)

	assert := assert.New(t)

	err := st.Create(ctx, auth.NewIdentity("aaA"))

	assert.True(validated.IsValidationError(err), "expected validation error")
	assert.ErrorContains(err, "must be lowercase")
	assert.ErrorContains(err, "not a valid email address")

	err = st.Create(ctx, auth.NewIdentity("aaa"))

	assert.True(validated.IsValidationError(err), "expected validation error")
	assert.ErrorContains(err, "not a valid email address")

	assert.NoError(st.Create(ctx, auth.NewIdentity("aaa@example.org")))
}

func TestExposedServiceAliasValidation(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	t.Cleanup(cancel)

	innerSt := state.WrapCore(inmem.NewState())
	st := validated.NewState(innerSt, validations.ExposedServiceValidationOptions()...)

	exposedService := omnires.NewExposedService("test-exposed-service")

	err := st.Create(ctx, exposedService)

	require.True(t, validated.IsValidationError(err), "expected validation error")
	require.ErrorContains(t, err, "alias must be set")

	exposedService.Metadata().Labels().Set(omnires.LabelExposedServiceAlias, "test-alias")

	require.NoError(t, st.Create(ctx, exposedService))

	exposedService.Metadata().Labels().Set(omnires.LabelExposedServiceAlias, "test-alias-updated")

	err = st.Update(ctx, exposedService)

	require.True(t, validated.IsValidationError(err), "expected validation error")
	require.ErrorContains(t, err, "alias cannot be changed")

	exposedService.Metadata().Labels().Set(omnires.LabelExposedServiceAlias, "test-alias")

	exposedService.TypedSpec().Value.Port = 12345

	require.NoError(t, st.Update(ctx, exposedService))
}

func TestConfigPatchValidation(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	t.Cleanup(cancel)

	innerSt := state.WrapCore(inmem.NewState())
	st := validated.NewState(innerSt, validations.ConfigPatchValidationOptions(innerSt)...)

	configPatch := omnires.NewConfigPatch("test-config-patch")

	patchDataNotAllowed := strings.TrimSpace(`
cluster:
  clusterName: test-cluster-name
`)

	err := configPatch.TypedSpec().Value.SetUncompressedData([]byte(patchDataNotAllowed))
	require.NoError(t, err)

	err = st.Create(ctx, configPatch)
	require.ErrorContains(t, err, "is not allowed in the config patch")

	patchDataAllowed := strings.TrimSpace(`
machine:
  env:
    bla: bla
`)

	err = configPatch.TypedSpec().Value.SetUncompressedData([]byte(patchDataAllowed))
	require.NoError(t, err)

	err = st.Create(ctx, configPatch)
	require.NoError(t, err)

	err = configPatch.TypedSpec().Value.SetUncompressedData([]byte(patchDataNotAllowed))
	require.NoError(t, err)

	err = st.Update(ctx, configPatch)
	require.ErrorContains(t, err, "is not allowed in the config patch")

	clusterID := "tearing-one"

	cluster := omnires.NewCluster(clusterID)

	require.NoError(t, st.Create(ctx, cluster))
	_, err = innerSt.Teardown(ctx, cluster.Metadata())
	require.NoError(t, err)

	configPatch = omnires.NewConfigPatch("another")
	configPatch.Metadata().Labels().Set(omnires.LabelCluster, clusterID)

	err = st.Create(ctx, configPatch)
	require.ErrorContains(t, err, "tearing down")

	msID := "machineset"

	ms := omnires.NewMachineSet(msID)

	require.NoError(t, st.Create(ctx, ms))
	_, err = innerSt.Teardown(ctx, ms.Metadata())
	require.NoError(t, err)

	configPatch.Metadata().Labels().Set(omnires.LabelCluster, "some")
	configPatch.Metadata().Labels().Set(omnires.LabelMachineSet, msID)

	err = st.Create(ctx, configPatch)
	require.ErrorContains(t, err, "tearing down")
}

func TestEtcdBackupValidation(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	t.Cleanup(cancel)

	innerSt := state.WrapCore(inmem.NewState())

	st := validated.NewState(innerSt, validations.EtcdManualBackupValidationOptions(innerSt)...)

	backup := omnires.NewEtcdManualBackup("test-etcd-manual-backup")
	backup.TypedSpec().Value.BackupAt = timestamppb.New(time.Now().Add(-time.Hour))

	err := st.Create(ctx, backup)

	require.True(t, validated.IsValidationError(err), "expected validation error")

	backup.TypedSpec().Value.BackupAt = timestamppb.New(time.Now().Add(-30 * time.Second))

	require.NoError(t, st.Create(ctx, backup))
}

func TestIdentityLabelRuleValidation(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	t.Cleanup(cancel)

	innerSt := state.WrapCore(inmem.NewState())
	st := validated.NewState(innerSt, validations.IdentityLabelRuleValidationOptions()...)

	labelRule := auth.NewIdentityLabelRule("test-label-rule")
	labelRule.TypedSpec().Value.AssignRole = "invalid"
	labelRule.TypedSpec().Value.MatchLabels = []string{"--invalid--- ===== 5"}

	err := st.Create(ctx, labelRule)
	assert.ErrorContains(t, err, "unknown role")
	assert.ErrorContains(t, err, "invalid match labels")

	// roles that parse but must not be reachable through an identity label rule. This fails open if the
	// assignability check is dropped, since both parse successfully.
	for _, r := range []role.Role{role.Auditor, role.InfraProvider} {
		labelRule.TypedSpec().Value.AssignRole = string(r)

		err = st.Create(ctx, labelRule)
		assert.ErrorContains(t, err, "cannot be assigned by an identity label rule", "role %q", r)
	}

	labelRule.TypedSpec().Value.AssignRole = string(role.Operator)

	err = st.Create(ctx, labelRule)
	assert.ErrorContains(t, err, "invalid match labels")
	assert.NotContains(t, err.Error(), "cannot be assigned by an identity label rule")

	labelRule.TypedSpec().Value.MatchLabels = []string{"a", "b"}

	err = st.Create(ctx, labelRule)
	assert.NoError(t, err)
}

func TestRoleValidation(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	t.Cleanup(cancel)

	innerSt := state.WrapCore(inmem.NewState())
	st := state.WrapCore(validated.NewState(innerSt, validations.RoleValidationOptions()...))

	setUserRole := func(id string, r role.Role) error {
		_, err := safe.StateUpdateWithConflicts(ctx, st, auth.NewUser(id).Metadata(), func(u *auth.User) error {
			u.TypedSpec().Value.Role = string(r)

			return nil
		})

		return err
	}

	user := auth.NewUser("user")
	user.TypedSpec().Value.Role = "invalid"

	assert.ErrorContains(t, st.Create(ctx, user), "unknown role")

	// the InfraProvider role requires the infra provider label
	user.TypedSpec().Value.Role = string(role.InfraProvider)

	assert.ErrorContains(t, st.Create(ctx, user), "infra provider")

	user.TypedSpec().Value.Role = string(role.Reader)

	require.NoError(t, st.Create(ctx, user))
	require.NoError(t, setUserRole(user.Metadata().ID(), role.Admin))
	assert.ErrorContains(t, setUserRole(user.Metadata().ID(), role.InfraProvider), "infra provider")

	infraProviderUser := auth.NewUser("infra-provider-user")
	infraProviderUser.Metadata().Labels().Set(auth.LabelInfraProvider, "")
	infraProviderUser.TypedSpec().Value.Role = string(role.InfraProvider)

	require.NoError(t, st.Create(ctx, infraProviderUser))
	assert.ErrorContains(t, setUserRole(infraProviderUser.Metadata().ID(), role.Admin), "infra provider")
	require.NoError(t, setUserRole(infraProviderUser.Metadata().ID(), role.InfraProvider))
}

func TestMachineSetClassesValidation(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	t.Cleanup(cancel)

	innerSt := state.WrapCore(inmem.NewState())

	etcdBackupStoreFactory, err := store.NewStoreFactory(config.EtcdBackup{})
	require.NoError(t, err)

	st := validated.NewState(
		innerSt,
		append(
			validations.MachineSetNodeValidationOptions(state.WrapCore(innerSt)),
			validations.MachineSetValidationOptions(state.WrapCore(innerSt), etcdBackupStoreFactory)...,
		)...,
	)

	require.NoError(t, st.Create(ctx, omnires.NewCluster("test-cluster")))

	machineSet := omnires.NewMachineSet("test-cluster-control-planes")

	machineSet.Metadata().Labels().Set(omnires.LabelCluster, "test-cluster")
	machineSet.Metadata().Labels().Set(omnires.LabelControlPlaneRole, "")

	machineSet.TypedSpec().Value.MachineAllocation = &specs.MachineSetSpec_MachineAllocation{}

	err = st.Create(ctx, machineSet)

	require.True(t, validated.IsValidationError(err), "expected validation error")

	machineSet.TypedSpec().Value.MachineAllocation = &specs.MachineSetSpec_MachineAllocation{
		Name: "none",
	}

	err = st.Create(ctx, machineSet)

	require.True(t, validated.IsValidationError(err), "expected validation error")

	machineClass := omnires.NewMachineClass("test-class")

	require.NoError(t, st.Create(ctx, machineClass))

	machineSet.TypedSpec().Value.MachineAllocation = &specs.MachineSetSpec_MachineAllocation{
		Name: machineClass.Metadata().ID(),
	}

	require.NoError(t, st.Create(ctx, machineSet))

	machineSetNode := omnires.NewMachineSetNode("machine", machineSet)

	err = st.Create(ctx, machineSetNode)

	require.True(t, validated.IsValidationError(err), "expected validation error")

	machineSet.TypedSpec().Value.MachineAllocation.Name = "none"

	err = st.Update(ctx, machineSet)

	require.True(t, validated.IsValidationError(err), "expected validation error")

	// expect no error, as the machine mgmt mode change is allowed if there are no nodes in the machine set
	machineSet.TypedSpec().Value.MachineAllocation = nil

	require.NoError(t, st.Update(ctx, machineSet))

	// add a node
	require.NoError(t, st.Create(ctx, machineSetNode))

	// machine set mgmt mode change is not allowed anymore
	machineSet.TypedSpec().Value.MachineAllocation = &specs.MachineSetSpec_MachineAllocation{
		Name: machineClass.Metadata().ID(),
	}

	err = st.Update(ctx, machineSet)
	require.True(t, validated.IsValidationError(err), "expected validation error")
	require.ErrorContains(t, err, "machine set is not empty")
}

// TestMachineSetAutoscalingValidation is not parallel: its subtests create and remove the same machine sets one after another.
func TestMachineSetAutoscalingValidation(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	t.Cleanup(cancel)

	innerSt := state.WrapCore(inmem.NewState())

	etcdBackupStoreFactory, err := store.NewStoreFactory(config.EtcdBackup{})
	require.NoError(t, err)

	st := validated.NewState(innerSt, validations.MachineSetValidationOptions(state.WrapCore(innerSt), etcdBackupStoreFactory)...)

	require.NoError(t, st.Create(ctx, omnires.NewCluster("test-cluster")))

	autoProvisioned := omnires.NewMachineClass("auto-provisioned")
	autoProvisioned.TypedSpec().Value.AutoProvision = &specs.MachineClassSpec_Provision{ProviderId: "test"}

	require.NoError(t, st.Create(ctx, autoProvisioned))

	manual := omnires.NewMachineClass("manual")
	manual.TypedSpec().Value.MatchLabels = []string{"a"}

	require.NoError(t, st.Create(ctx, manual))

	autoscaling := func(minCount, maxCount int32) *specs.MachineSetSpec_MachineAllocation_Autoscaling {
		return &specs.MachineSetSpec_MachineAllocation_Autoscaling{MinCount: minCount, MaxCount: maxCount}
	}

	for _, tt := range []struct {
		allocation   *specs.MachineSetSpec_MachineAllocation
		name         string
		errContains  string
		controlPlane bool
	}{
		{
			name: "valid",
			allocation: &specs.MachineSetSpec_MachineAllocation{
				Name: "auto-provisioned", AllocationType: specs.MachineSetSpec_MachineAllocation_Auto, Autoscaling: autoscaling(1, 3),
			},
		},
		{
			name: "min equals max",
			allocation: &specs.MachineSetSpec_MachineAllocation{
				Name: "auto-provisioned", AllocationType: specs.MachineSetSpec_MachineAllocation_Auto, Autoscaling: autoscaling(0, 1),
			},
		},
		{
			name: "no bounds",
			allocation: &specs.MachineSetSpec_MachineAllocation{
				Name: "auto-provisioned", AllocationType: specs.MachineSetSpec_MachineAllocation_Auto,
			},
			errContains: "autoscaling bounds must be set",
		},
		{
			name: "machine count",
			allocation: &specs.MachineSetSpec_MachineAllocation{
				Name: "auto-provisioned", AllocationType: specs.MachineSetSpec_MachineAllocation_Auto, Autoscaling: autoscaling(1, 3), MachineCount: 2,
			},
			errContains: "machine count",
		},
		{
			name: "zero max",
			allocation: &specs.MachineSetSpec_MachineAllocation{
				Name: "auto-provisioned", AllocationType: specs.MachineSetSpec_MachineAllocation_Auto, Autoscaling: autoscaling(0, 0),
			},
			errContains: "max count must be greater than zero",
		},
		{
			name: "negative min",
			allocation: &specs.MachineSetSpec_MachineAllocation{
				Name: "auto-provisioned", AllocationType: specs.MachineSetSpec_MachineAllocation_Auto, Autoscaling: autoscaling(-1, 3),
			},
			errContains: "min count must not be negative",
		},
		{
			name: "negative max",
			allocation: &specs.MachineSetSpec_MachineAllocation{
				Name: "auto-provisioned", AllocationType: specs.MachineSetSpec_MachineAllocation_Auto, Autoscaling: autoscaling(0, -1),
			},
			errContains: "max count must be greater than zero",
		},
		{
			name: "min above max",
			allocation: &specs.MachineSetSpec_MachineAllocation{
				Name: "auto-provisioned", AllocationType: specs.MachineSetSpec_MachineAllocation_Auto, Autoscaling: autoscaling(4, 3),
			},
			errContains: "is greater than max count",
		},
		{
			name: "scale down unneeded time",
			allocation: &specs.MachineSetSpec_MachineAllocation{
				Name: "auto-provisioned", AllocationType: specs.MachineSetSpec_MachineAllocation_Auto, Autoscaling: &specs.MachineSetSpec_MachineAllocation_Autoscaling{
					MinCount: 1, MaxCount: 3, ScaleDownUnneededTime: durationpb.New(time.Minute),
				},
			},
		},
		{
			name: "zero scale down unneeded time",
			allocation: &specs.MachineSetSpec_MachineAllocation{
				Name: "auto-provisioned", AllocationType: specs.MachineSetSpec_MachineAllocation_Auto, Autoscaling: &specs.MachineSetSpec_MachineAllocation_Autoscaling{
					MinCount: 1, MaxCount: 3, ScaleDownUnneededTime: durationpb.New(0),
				},
			},
			errContains: "scale down unneeded time must be positive",
		},
		{
			name: "manual machine class",
			allocation: &specs.MachineSetSpec_MachineAllocation{
				Name: "manual", AllocationType: specs.MachineSetSpec_MachineAllocation_Auto, Autoscaling: autoscaling(1, 3),
			},
			errContains: "is not using autoprovision",
		},
		{
			name: "missing machine class",
			allocation: &specs.MachineSetSpec_MachineAllocation{
				Name: "missing", AllocationType: specs.MachineSetSpec_MachineAllocation_Auto, Autoscaling: autoscaling(1, 3),
			},
			errContains: "doesn't exist",
		},
		{
			name: "control plane",
			allocation: &specs.MachineSetSpec_MachineAllocation{
				Name: "auto-provisioned", AllocationType: specs.MachineSetSpec_MachineAllocation_Auto, Autoscaling: autoscaling(1, 3),
			},
			controlPlane: true,
			errContains:  "not supported for the control plane",
		},
		{
			name: "bounds with static allocation",
			allocation: &specs.MachineSetSpec_MachineAllocation{
				Name: "auto-provisioned", AllocationType: specs.MachineSetSpec_MachineAllocation_Static, MachineCount: 1, Autoscaling: autoscaling(1, 3),
			},
			errContains: "autoscaling can be set only if auto allocation type is used",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			id := omnires.WorkersResourceID("test-cluster")
			role := omnires.LabelWorkerRole

			if tt.controlPlane {
				id = omnires.ControlPlanesResourceID("test-cluster")
				role = omnires.LabelControlPlaneRole
			}

			machineSet := omnires.NewMachineSet(id)
			machineSet.Metadata().Labels().Set(omnires.LabelCluster, "test-cluster")
			machineSet.Metadata().Labels().Set(role, "")
			machineSet.TypedSpec().Value.MachineAllocation = tt.allocation

			err := st.Create(ctx, machineSet)

			if tt.errContains == "" {
				require.NoError(t, err)
				require.NoError(t, st.Destroy(ctx, machineSet.Metadata()))

				return
			}

			require.True(t, validated.IsValidationError(err), "expected validation error, got %v", err)
			require.ErrorContains(t, err, tt.errContains)
		})
	}

	t.Run("switch a non-empty machine set to auto", func(t *testing.T) {
		machineSet := omnires.NewMachineSet(omnires.WorkersResourceID("test-cluster"))
		machineSet.Metadata().Labels().Set(omnires.LabelCluster, "test-cluster")
		machineSet.Metadata().Labels().Set(omnires.LabelWorkerRole, "")
		machineSet.TypedSpec().Value.MachineAllocation = &specs.MachineSetSpec_MachineAllocation{
			Name: "auto-provisioned", AllocationType: specs.MachineSetSpec_MachineAllocation_Static, MachineCount: 1,
		}

		require.NoError(t, st.Create(ctx, machineSet))

		toAuto := func(res *omnires.MachineSet) error {
			res.TypedSpec().Value.MachineAllocation = &specs.MachineSetSpec_MachineAllocation{
				Name: "auto-provisioned", AllocationType: specs.MachineSetSpec_MachineAllocation_Auto, Autoscaling: autoscaling(1, 3),
			}

			return nil
		}

		machineSetNode := omnires.NewMachineSetNode("machine", machineSet)
		machineSetNode.Metadata().Labels().Set(omnires.LabelMachineSet, machineSet.Metadata().ID())

		require.NoError(t, innerSt.Create(ctx, machineSetNode))

		_, err := safe.StateUpdateWithConflicts(ctx, state.WrapCore(st), machineSet.Metadata(), toAuto)
		require.True(t, validated.IsValidationError(err), "expected validation error, got %v", err)
		require.ErrorContains(t, err, "switching it to the auto allocation type is not allowed")

		// an empty machine set can be switched
		require.NoError(t, innerSt.Destroy(ctx, machineSetNode.Metadata()))

		_, err = safe.StateUpdateWithConflicts(ctx, state.WrapCore(st), machineSet.Metadata(), toAuto)
		require.NoError(t, err)
	})
}

func TestMachineClassValidation(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	t.Cleanup(cancel)

	innerSt := state.WrapCore(inmem.NewState())

	st := validated.NewState(
		innerSt,
		validations.MachineClassValidationOptions(state.WrapCore(innerSt))...,
	)

	require.NoError(t, st.Create(ctx, omnires.NewCluster("test-cluster")))

	machineSet := omnires.NewMachineSet("test-cluster-control-planes")

	machineSet.Metadata().Labels().Set(omnires.LabelCluster, "test-cluster")
	machineSet.Metadata().Labels().Set(omnires.LabelControlPlaneRole, "")

	machineSet.TypedSpec().Value.MachineAllocation = &specs.MachineSetSpec_MachineAllocation{
		Name: "test-class",
	}

	machineClass := omnires.NewMachineClass("test-class")

	err := st.Create(ctx, machineClass)

	require.True(t, validated.IsValidationError(err), "expected validation error")

	machineClass.TypedSpec().Value.MatchLabels = []string{"a"}

	require.NoError(t, st.Create(ctx, machineClass))
	require.NoError(t, st.Create(ctx, machineSet))

	err = st.Destroy(ctx, machineClass.Metadata())

	require.True(t, validated.IsValidationError(err), "expected validation error")

	require.NoError(t, st.Destroy(ctx, machineSet.Metadata()))
	require.NoError(t, st.Destroy(ctx, machineClass.Metadata()))

	// invalid selectors

	machineClass.TypedSpec().Value.MatchLabels = []string{"abcd + a"}

	err = st.Create(ctx, machineClass)

	require.Error(t, err)

	require.True(t, validated.IsValidationError(err), "expected validation error")

	// both modes set

	machineClass.TypedSpec().Value.MatchLabels = []string{"abcd"}
	machineClass.TypedSpec().Value.AutoProvision = &specs.MachineClassSpec_Provision{}

	err = st.Create(ctx, machineClass)

	require.Error(t, err)

	require.True(t, validated.IsValidationError(err), "expected validation error")

	// auto provision

	talosVersion := omnires.NewTalosVersion("1.8.0")
	talosVersion.TypedSpec().Value.CompatibleKubernetesVersions = []string{"1.30.0", "1.30.1"}

	providerStatus := infra.NewProviderStatus("exists")
	providerStatus.TypedSpec().Value.Schema = string(schema)

	staticProvider := infra.NewProviderStatus("static")
	staticProvider.Metadata().Labels().Set(omnires.LabelIsStaticInfraProvider, "")

	require.NoError(t, st.Create(ctx, talosVersion))
	require.NoError(t, st.Create(ctx, providerStatus))
	require.NoError(t, st.Create(ctx, staticProvider))

	// no provider id

	machineClass.TypedSpec().Value.MatchLabels = nil
	machineClass.TypedSpec().Value.AutoProvision = &specs.MachineClassSpec_Provision{
		ProviderId: "",
	}

	err = st.Create(ctx, machineClass)

	require.Error(t, err)

	require.True(t, validated.IsValidationError(err), "expected validation error")

	// no provider registered

	machineClass.TypedSpec().Value.AutoProvision.ProviderId = "none"

	err = st.Create(ctx, machineClass)

	require.Error(t, err)

	require.True(t, validated.IsValidationError(err), "expected validation error")

	// no talos version

	machineClass.TypedSpec().Value.AutoProvision.ProviderId = providerStatus.Metadata().ID()

	err = st.Create(ctx, machineClass)

	require.Error(t, err)

	require.True(t, validated.IsValidationError(err), "expected validation error")

	// invalid provider data

	machineClass.TypedSpec().Value.AutoProvision.ProviderData = `mem: .nan`

	err = st.Create(ctx, machineClass)

	require.Error(t, err)

	require.True(t, validated.IsValidationError(err), "expected validation error")

	machineClass.TypedSpec().Value.AutoProvision.ProviderData = `
disk: 1TB
`

	err = st.Create(ctx, machineClass)

	require.Error(t, err)

	require.True(t, validated.IsValidationError(err), "expected validation error")

	// static infra provider usage is not allowed

	machineClass.TypedSpec().Value.AutoProvision.ProviderId = staticProvider.Metadata().ID()

	err = st.Create(ctx, machineClass)

	require.Error(t, err)

	require.True(t, validated.IsValidationError(err), "expected validation error")

	// valid

	machineClass.TypedSpec().Value.AutoProvision.ProviderId = providerStatus.Metadata().ID()

	machineClass.TypedSpec().Value.AutoProvision.ProviderData = `
size: t2.small
`

	err = st.Create(ctx, machineClass)

	require.NoError(t, err)
}

func TestS3ConfigValidation(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	t.Cleanup(cancel)

	innerSt := state.WrapCore(inmem.NewState())

	st := validated.NewState(innerSt, validations.S3ConfigValidationOptions()...)

	res := omnires.NewEtcdBackupS3Conf()
	res.TypedSpec().Value = &specs.EtcdBackupS3ConfSpec{}

	require.NoError(t, st.Create(ctx, res))

	res.TypedSpec().Value = &specs.EtcdBackupS3ConfSpec{
		Bucket:          "",
		Region:          "us-east-1",
		Endpoint:        "http://localhost:27777",
		AccessKeyId:     "access",
		SecretAccessKey: "secret123",
		SessionToken:    "",
	}

	require.True(t, validated.IsValidationError(st.Update(ctx, res)), "expected validation error")

	res.TypedSpec().Value = &specs.EtcdBackupS3ConfSpec{
		Bucket:          "temp-buclet",
		Region:          "us-east-1",
		Endpoint:        "http://localhost:27777",
		AccessKeyId:     "",
		SecretAccessKey: "secret123",
		SessionToken:    "",
	}

	require.True(t, validated.IsValidationError(st.Update(ctx, res)), "expected validation error")

	res.TypedSpec().Value = &specs.EtcdBackupS3ConfSpec{}

	require.NoError(t, st.Update(ctx, res))
}

func TestMachineRequestSetValidation(t *testing.T) {
	t.Parallel()

	talosVersion1 := omnires.NewTalosVersion("1.2.0")
	talosVersion1.TypedSpec().Value.CompatibleKubernetesVersions = []string{"1.27.0", "1.27.1"}
	talosVersion1.TypedSpec().Value.Deprecated = true

	talosVersion2 := omnires.NewTalosVersion("1.7.5")
	talosVersion2.TypedSpec().Value.CompatibleKubernetesVersions = []string{"1.30.0"}

	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	t.Cleanup(cancel)

	innerSt := state.WrapCore(inmem.NewState())

	require.NoError(t, innerSt.Create(ctx, talosVersion1))
	require.NoError(t, innerSt.Create(ctx, talosVersion2))

	providerStatus := infra.NewProviderStatus("talemu")
	providerStatus.TypedSpec().Value.Schema = string(schema)

	require.NoError(t, innerSt.Create(ctx, providerStatus))

	st := validated.NewState(innerSt, validations.MachineRequestSetValidationOptions(innerSt)...)

	res := omnires.NewMachineRequestSet("test")

	err := st.Create(ctx, res)

	require.True(t, validated.IsValidationError(err), "expected validation error")

	res.TypedSpec().Value.ProviderId = "talemu"
	res.TypedSpec().Value.TalosVersion = "1234"
	res.TypedSpec().Value.ProviderData = `
size: t2.small
`

	err = st.Create(ctx, res)

	require.True(t, validated.IsValidationError(err), "expected validation error")
	assert.ErrorContains(t, err, "invalid talos version")

	res.TypedSpec().Value.TalosVersion = "1.2.0"

	err = st.Create(ctx, res)

	require.True(t, validated.IsValidationError(err), "expected validation error")
	assert.ErrorContains(t, err, "is no longer supported")

	res.TypedSpec().Value.TalosVersion = "1.7.5"

	err = st.Create(ctx, res)

	require.NoError(t, err)
}

func TestInfraMachineConfigValidation(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	t.Cleanup(cancel)

	innerSt := state.WrapCore(inmem.NewState())
	st := validated.NewState(innerSt, validations.InfraMachineConfigValidationOptions(innerSt)...)
	wrappedState := state.WrapCore(st)

	conf := omnires.NewInfraMachineConfig("test")
	link := siderolink.NewLink("test", nil)

	require.NoError(t, st.Create(ctx, conf))
	require.NoError(t, st.Create(ctx, link))

	// can delete the conf, as it is not accepted
	require.NoError(t, st.Destroy(ctx, conf.Metadata()))

	// recreate the conf, as accepted this time
	conf = omnires.NewInfraMachineConfig("test")
	conf.TypedSpec().Value.AcceptanceStatus = specs.InfraMachineConfigSpec_ACCEPTED

	require.NoError(t, st.Create(ctx, conf))

	// try to "unaccept" it

	_, err := safe.StateUpdateWithConflicts(ctx, wrappedState, conf.Metadata(), func(res *omnires.InfraMachineConfig) error {
		res.TypedSpec().Value.AcceptanceStatus = specs.InfraMachineConfigSpec_REJECTED

		return nil
	})
	require.True(t, validated.IsValidationError(err), "expected validation error")
	assert.ErrorContains(t, err, "an accepted machine cannot be rejected")

	// try to destroy it

	err = st.Destroy(ctx, conf.Metadata())
	require.True(t, validated.IsValidationError(err), "expected validation error")
	assert.ErrorContains(t, err, "cannot delete the config for an already accepted machine config while it is linked to a machine")

	// destroy the link
	require.NoError(t, st.Destroy(ctx, link.Metadata()))

	// now it can be destroyed
	require.NoError(t, st.Destroy(ctx, conf.Metadata()))
}

func TestMetadataIDValidation(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name        string
		id          string
		errContains string
	}{
		{name: "valid", id: "regular-id"},
		{name: "empty", id: "", errContains: "must not be empty"},
		{name: "newline", id: "foo\nbar", errContains: "control character"},
		{name: "tab", id: "foo\tbar", errContains: "control character"},
		{name: "NUL", id: "foo\x00bar", errContains: "control character"},
		{name: "ANSI escape", id: "\x1b[31mred\x1b[0m", errContains: "control character"},
		{name: "DEL", id: "foo\x7fbar", errContains: "control character"},
		{name: "NEL", id: "foo\u0085bar", errContains: "control character"},
		{
			name:        "too long",
			id:          strings.Repeat("x", validations.MaxResourceIDLength+1),
			errContains: "too long",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			t.Cleanup(cancel)

			innerSt := state.WrapCore(inmem.NewState())
			st := validated.NewState(innerSt, validations.MetadataValidationOptions()...)

			res := omnires.NewKernelArgs(tt.id)

			err := st.Create(ctx, res)
			if tt.errContains == "" {
				require.NoError(t, err)

				return
			}

			assert.True(t, validated.IsValidationError(err), "expected validation error, got %v", err)
			assert.ErrorContains(t, err, tt.errContains)
		})
	}
}

func TestMetadataLabelsAnnotationsValidation(t *testing.T) {
	t.Parallel()

	t.Run("create rejects bad entries", func(t *testing.T) {
		t.Parallel()

		for _, tt := range []struct {
			labels      map[string]string
			annotations map[string]string
			name        string
			errContains string
		}{
			{name: "valid labels and annotations", labels: map[string]string{"env": "prod"}, annotations: map[string]string{"note": "ok"}},
			{name: "empty label key", labels: map[string]string{"": "v"}, errContains: "label key must not be empty"},
			{name: "empty annotation key", annotations: map[string]string{"": "v"}, errContains: "annotation key must not be empty"},
			{name: "newline in label key", labels: map[string]string{"foo\nbar": "v"}, errContains: "label key"},
			{name: "newline in label value", labels: map[string]string{"k": "v\nbroken"}, errContains: "label value"},
			{
				name:        "label key too long",
				labels:      map[string]string{strings.Repeat("k", validations.MaxLabelKeyLength+1): "v"},
				errContains: "label key is too long",
			},
			{
				name:        "label value too long",
				labels:      map[string]string{"k": strings.Repeat("v", validations.MaxLabelValueLength+1)},
				errContains: "label value for key",
			},
		} {
			t.Run(tt.name, func(t *testing.T) {
				t.Parallel()

				ctx, cancel := context.WithTimeout(t.Context(), time.Second)
				t.Cleanup(cancel)

				innerSt := state.WrapCore(inmem.NewState())
				st := validated.NewState(innerSt, validations.MetadataValidationOptions()...)

				res := omnires.NewKernelArgs("test-" + strings.ReplaceAll(tt.name, " ", "-"))
				for k, v := range tt.labels {
					res.Metadata().Labels().Set(k, v)
				}

				for k, v := range tt.annotations {
					res.Metadata().Annotations().Set(k, v)
				}

				err := st.Create(ctx, res)
				if tt.errContains == "" {
					require.NoError(t, err)

					return
				}

				assert.True(t, validated.IsValidationError(err), "expected validation error, got %v", err)
				assert.ErrorContains(t, err, tt.errContains)
			})
		}
	})

	t.Run("create rejects count over cap", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		t.Cleanup(cancel)

		innerSt := state.WrapCore(inmem.NewState())
		st := validated.NewState(innerSt, validations.MetadataValidationOptions()...)

		res := omnires.NewKernelArgs("count-test")
		for i := range validations.MaxLabelsCount + 1 {
			res.Metadata().Labels().Set(fmt.Sprintf("k%d", i), "v")
		}

		err := st.Create(ctx, res)
		assert.True(t, validated.IsValidationError(err), "expected validation error, got %v", err)
		assert.ErrorContains(t, err, "too many labels")
	})

	t.Run("update with unchanged offending entries passes", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		t.Cleanup(cancel)

		// Stage an offending resource via the inner state (bypassing validation).
		innerSt := state.WrapCore(inmem.NewState())

		res := omnires.NewKernelArgs("update-test-1")
		res.Metadata().Labels().Set("", "empty-key-still-here")
		res.Metadata().Labels().Set("foo\nbar", "newline-key-still-here")
		res.Metadata().Annotations().Set("", "empty-anno-still-here")
		require.NoError(t, innerSt.Create(ctx, res))

		st := validated.NewState(innerSt, validations.MetadataValidationOptions()...)

		// Update the spec without changing labels or annotations: should succeed.
		updated, err := safe.StateGetByID[*omnires.KernelArgs](ctx, state.WrapCore(st), "update-test-1")
		require.NoError(t, err)

		updated.TypedSpec().Value.Args = []string{"console=ttyS0"}
		require.NoError(t, st.Update(ctx, updated))
	})

	t.Run("update rejects newly added bad entries", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		t.Cleanup(cancel)

		innerSt := state.WrapCore(inmem.NewState())

		res := omnires.NewKernelArgs("update-test-2")
		res.Metadata().Labels().Set("", "preexisting")
		require.NoError(t, innerSt.Create(ctx, res))

		st := validated.NewState(innerSt, validations.MetadataValidationOptions()...)

		updated, err := safe.StateGetByID[*omnires.KernelArgs](ctx, state.WrapCore(st), "update-test-2")
		require.NoError(t, err)

		updated.Metadata().Labels().Set("foo\nbar", "fresh-bad-key")

		err = st.Update(ctx, updated)
		assert.True(t, validated.IsValidationError(err), "expected validation error, got %v", err)
		assert.ErrorContains(t, err, "label key")
	})

	t.Run("update count cap permits unchanged over-cap state", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		t.Cleanup(cancel)

		innerSt := state.WrapCore(inmem.NewState())

		// Pre-populate with more labels than the cap, bypassing validation.
		res := omnires.NewKernelArgs("update-test-3")
		for i := range validations.MaxLabelsCount + 10 {
			res.Metadata().Labels().Set(fmt.Sprintf("k%d", i), "v")
		}

		require.NoError(t, innerSt.Create(ctx, res))

		st := validated.NewState(innerSt, validations.MetadataValidationOptions()...)

		// Same-count update (over cap, but did not grow): allowed.
		updated, err := safe.StateGetByID[*omnires.KernelArgs](ctx, state.WrapCore(st), "update-test-3")
		require.NoError(t, err)

		updated.TypedSpec().Value.Args = []string{"x"}
		require.NoError(t, st.Update(ctx, updated))

		// Add one more: count grew past cap from over-cap state → reject.
		updated, err = safe.StateGetByID[*omnires.KernelArgs](ctx, state.WrapCore(st), "update-test-3")
		require.NoError(t, err)
		updated.Metadata().Labels().Set("extra-one", "v")

		err = st.Update(ctx, updated)
		assert.True(t, validated.IsValidationError(err), "expected validation error, got %v", err)
		assert.ErrorContains(t, err, "too many labels")
	})
}

func TestInfraMachineConfigRequestIDValidation(t *testing.T) {
	t.Parallel()

	type setSpec func(s *specs.InfraMachineConfigSpec)

	for _, tt := range []struct {
		name        string
		spec        setSpec
		errContains string
	}{
		{
			name: "empty",
			spec: func(*specs.InfraMachineConfigSpec) {},
		},
		{
			name: "uuid reboot id",
			spec: func(s *specs.InfraMachineConfigSpec) { s.RequestedRebootId = "8e1e4e63-7c0c-4a3e-9b6c-7c4a4d7e4f5a" },
		},
		{
			name: "uuid power off id",
			spec: func(s *specs.InfraMachineConfigSpec) { s.PowerOffRequestId = "8e1e4e63-7c0c-4a3e-9b6c-7c4a4d7e4f5a" },
		},
		{
			name: "reboot id too long",
			spec: func(s *specs.InfraMachineConfigSpec) {
				s.RequestedRebootId = strings.Repeat("a", validations.MaxRequestIDLength+1)
			},
			errContains: "requested reboot ID is too long",
		},
		{
			name: "power off id too long",
			spec: func(s *specs.InfraMachineConfigSpec) {
				s.PowerOffRequestId = strings.Repeat("a", validations.MaxRequestIDLength+1)
			},
			errContains: "power-off request ID is too long",
		},
		{
			name:        "reboot id with newline",
			spec:        func(s *specs.InfraMachineConfigSpec) { s.RequestedRebootId = "abc\ndef" },
			errContains: "requested reboot ID contains a control character",
		},
		{
			name:        "power off id with NUL",
			spec:        func(s *specs.InfraMachineConfigSpec) { s.PowerOffRequestId = "abc\x00def" },
			errContains: "power-off request ID contains a control character",
		},
		{
			name:        "reboot id with escape",
			spec:        func(s *specs.InfraMachineConfigSpec) { s.RequestedRebootId = "\x1b[31m" },
			errContains: "requested reboot ID contains a control character",
		},
		{
			name:        "reboot id with DEL",
			spec:        func(s *specs.InfraMachineConfigSpec) { s.RequestedRebootId = "abc\x7f" },
			errContains: "requested reboot ID contains a control character",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			t.Cleanup(cancel)

			innerSt := state.WrapCore(inmem.NewState())
			st := validated.NewState(innerSt, validations.InfraMachineConfigValidationOptions(innerSt)...)

			conf := omnires.NewInfraMachineConfig("test")
			tt.spec(conf.TypedSpec().Value)

			err := st.Create(ctx, conf)
			if tt.errContains == "" {
				require.NoError(t, err)

				return
			}

			assert.True(t, validated.IsValidationError(err), "expected validation error, got %v", err)
			assert.ErrorContains(t, err, tt.errContains)
		})
	}
}

func TestKernelArgsValidation(t *testing.T) {
	t.Parallel()

	t.Run("infra machine config extra kernel args", func(t *testing.T) {
		t.Parallel()

		for _, tt := range []struct {
			name        string
			value       string
			errContains string
		}{
			{name: "empty"},
			{name: "valid", value: "console=ttyS0,115200n8 init=/sbin/init"},
			{
				name:        "too long",
				value:       strings.Repeat("a", validations.MaxExtraKernelArgsLength+1),
				errContains: "extra kernel args is too long",
			},
			{
				name:        "newline",
				value:       "foo=bar\nbaz=qux",
				errContains: "extra kernel args contains a control character",
			},
		} {
			t.Run(tt.name, func(t *testing.T) {
				t.Parallel()

				ctx, cancel := context.WithTimeout(t.Context(), time.Second)
				t.Cleanup(cancel)

				innerSt := state.WrapCore(inmem.NewState())
				st := validated.NewState(innerSt, validations.InfraMachineConfigValidationOptions(innerSt)...)

				conf := omnires.NewInfraMachineConfig("test")
				conf.TypedSpec().Value.ExtraKernelArgs = tt.value

				err := st.Create(ctx, conf)
				if tt.errContains == "" {
					require.NoError(t, err)

					return
				}

				assert.True(t, validated.IsValidationError(err), "expected validation error, got %v", err)
				assert.ErrorContains(t, err, tt.errContains)
			})
		}
	})

	t.Run("kernel args resource", func(t *testing.T) {
		t.Parallel()

		for _, tt := range []struct {
			name        string
			errContains string
			args        []string
		}{
			{name: "empty list"},
			{name: "valid", args: []string{"console=ttyS0", "init=/sbin/init"}},
			{
				name:        "element too long",
				args:        []string{strings.Repeat("a", validations.MaxKernelArgLength+1)},
				errContains: "args[0] is too long",
			},
			{
				name:        "element with NUL",
				args:        []string{"abc\x00def"},
				errContains: "args[0] contains a control character",
			},
			{name: "negation of a Talos default", args: []string{"-selinux", "net.ifnames=0"}},
			{
				name:        "protected arg",
				args:        []string{"siderolink.api=https://omni.example.com?jointoken=x"},
				errContains: "is not allowed",
			},
			{
				name:        "negated protected arg",
				args:        []string{"-siderolink.api"},
				errContains: "is not allowed",
			},
			{
				name:        "forbidden arg",
				args:        []string{"talos.platform=metal"},
				errContains: "is not allowed",
			},
			{
				name:        "negated forbidden arg",
				args:        []string{"-talos.experimental.wipe"},
				errContains: "is not allowed",
			},
			{
				name:        "negated KSPP arg",
				args:        []string{"-slab_nomerge"},
				errContains: "is not allowed",
			},
			{
				name:        "two args in one entry",
				args:        []string{"quiet talos.platform=aws"},
				errContains: "must be a single argument",
			},
			{
				name:        "non-breaking space",
				args:        []string{"quiet\u00a0siderolink.api=x"},
				errContains: "must be a single argument",
			},
			{
				name: "too many entries",
				args: func() []string {
					out := make([]string, validations.MaxKernelArgsCount+1)
					for i := range out {
						out[i] = "x"
					}

					return out
				}(),
				errContains: "args has too many entries",
			},
		} {
			t.Run(tt.name, func(t *testing.T) {
				t.Parallel()

				ctx, cancel := context.WithTimeout(t.Context(), time.Second)
				t.Cleanup(cancel)

				innerSt := state.WrapCore(inmem.NewState())
				st := validated.NewState(innerSt, validations.KernelArgsValidationOptions()...)

				res := omnires.NewKernelArgs("test")
				res.TypedSpec().Value.Args = tt.args

				err := st.Create(ctx, res)
				if tt.errContains == "" {
					require.NoError(t, err)

					return
				}

				assert.True(t, validated.IsValidationError(err), "expected validation error, got %v", err)
				assert.ErrorContains(t, err, tt.errContains)
			})
		}
	})

	t.Run("kernel args resource update path", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		t.Cleanup(cancel)

		innerSt := state.WrapCore(inmem.NewState())
		st := validated.NewState(innerSt, validations.KernelArgsValidationOptions()...)

		res := omnires.NewKernelArgs("test")
		res.TypedSpec().Value.Args = []string{"console=ttyS0"}

		require.NoError(t, st.Create(ctx, res))

		res.TypedSpec().Value.Args = []string{"abc\x00def"}

		err := st.Update(ctx, res)
		assert.True(t, validated.IsValidationError(err), "expected validation error, got %v", err)
		assert.ErrorContains(t, err, "args[0] contains a control character")

		res.TypedSpec().Value.Args = []string{"console=ttyS0", "siderolink.api=https://omni.example.com"}

		err = st.Update(ctx, res)
		assert.True(t, validated.IsValidationError(err), "expected validation error, got %v", err)
		assert.ErrorContains(t, err, "is not allowed")
	})

	t.Run("installation media config kernel args", func(t *testing.T) {
		t.Parallel()

		for _, tt := range []struct {
			name        string
			value       string
			errContains string
		}{
			{name: "empty"},
			{name: "valid", value: "console=ttyS0"},
			{
				name:        "too long",
				value:       strings.Repeat("a", validations.MaxExtraKernelArgsLength+1),
				errContains: "kernel args is too long",
			},
			{
				name:        "carriage return",
				value:       "foo\rbar",
				errContains: "kernel args contains a control character",
			},
		} {
			t.Run(tt.name, func(t *testing.T) {
				t.Parallel()

				ctx, cancel := context.WithTimeout(t.Context(), time.Second)
				t.Cleanup(cancel)

				innerSt := state.WrapCore(inmem.NewState())
				st := validated.NewState(innerSt, validations.InstallationMediaConfigValidationOptions(innerSt)...)

				media := omnires.NewInstallationMediaConfig("test")
				media.TypedSpec().Value.Architecture = specs.PlatformConfigSpec_AMD64
				media.TypedSpec().Value.KernelArgs = tt.value

				err := st.Create(ctx, media)
				if tt.errContains == "" {
					require.NoError(t, err)

					return
				}

				assert.True(t, validated.IsValidationError(err), "expected validation error, got %v", err)
				assert.ErrorContains(t, err, tt.errContains)
			})
		}
	})
}

func TestInstallationMediaConfigTalosVersionValidation(t *testing.T) {
	t.Parallel()

	const talosVersionID = "1.13.2"

	setup := func(t *testing.T) state.State {
		innerSt := state.WrapCore(inmem.NewState())

		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		t.Cleanup(cancel)

		talosVersion := omnires.NewTalosVersion(talosVersionID)
		talosVersion.TypedSpec().Value.CompatibleKubernetesVersions = []string{"1.30.0"}
		require.NoError(t, innerSt.Create(ctx, talosVersion))

		return innerSt
	}

	for _, tt := range []struct {
		name         string
		talosVersion string
		errContains  string
	}{
		{name: "empty"},
		{name: "canonical", talosVersion: talosVersionID},
		{name: "v-prefixed", talosVersion: "v" + talosVersionID},
		{
			name:         "double-v-prefixed",
			talosVersion: "vv" + talosVersionID,
			errContains:  `unknown Talos version "vv1.13.2"`,
		},
		{
			name:         "unknown",
			talosVersion: "9.9.9",
			errContains:  `unknown Talos version "9.9.9"`,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			t.Cleanup(cancel)

			innerSt := setup(t)
			st := validated.NewState(innerSt, validations.InstallationMediaConfigValidationOptions(innerSt)...)

			media := omnires.NewInstallationMediaConfig("test")
			media.TypedSpec().Value.Architecture = specs.PlatformConfigSpec_AMD64
			media.TypedSpec().Value.TalosVersion = tt.talosVersion

			err := st.Create(ctx, media)
			if tt.errContains == "" {
				require.NoError(t, err)

				return
			}

			assert.True(t, validated.IsValidationError(err), "expected validation error, got %v", err)
			assert.ErrorContains(t, err, tt.errContains)
		})
	}
}

func TestInstallationMediaConfigEmbeddedConfigValidation(t *testing.T) {
	t.Parallel()

	const embeddedConfig = "version: v1alpha1\nmachine: {}\n"

	setup := func(t *testing.T, versions ...string) state.State {
		innerSt := state.WrapCore(inmem.NewState())

		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		t.Cleanup(cancel)

		for _, v := range versions {
			talosVersion := omnires.NewTalosVersion(v)
			talosVersion.TypedSpec().Value.CompatibleKubernetesVersions = []string{"1.30.0"}
			require.NoError(t, innerSt.Create(ctx, talosVersion))
		}

		return innerSt
	}

	for _, tt := range []struct {
		name         string
		talosVersion string
		errContains  string
		versions     []string
	}{
		{
			name:         "supported version",
			talosVersion: "1.13.2",
			versions:     []string{"1.13.2"},
		},
		{
			name:         "empty version defers to download time",
			talosVersion: "",
			versions:     []string{"1.13.2"},
		},
		{
			name:         "unsupported version",
			talosVersion: "1.11.0",
			versions:     []string{"1.11.0"},
			errContains:  `embedded machine config is not supported by Talos version "1.11.0"`,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			t.Cleanup(cancel)

			innerSt := setup(t, tt.versions...)
			st := validated.NewState(innerSt, validations.InstallationMediaConfigValidationOptions(innerSt)...)

			media := omnires.NewInstallationMediaConfig("test")
			media.TypedSpec().Value.Architecture = specs.PlatformConfigSpec_AMD64
			media.TypedSpec().Value.TalosVersion = tt.talosVersion
			media.TypedSpec().Value.EmbeddedMachineConfig = embeddedConfig

			err := st.Create(ctx, media)
			if tt.errContains == "" {
				require.NoError(t, err)

				return
			}

			assert.True(t, validated.IsValidationError(err), "expected validation error, got %v", err)
			assert.ErrorContains(t, err, tt.errContains)
		})
	}
}

//nolint:maintidx
func TestExtensionsCatalogValidation(t *testing.T) {
	t.Parallel()

	// Use the same default Talos version as the validator so empty-version cases (where the
	// validator falls back to constants.DefaultTalosVersion) still find a catalog in the test
	// state.
	talosVersionID := constants.DefaultTalosVersion

	setupBaseState := func(t *testing.T) state.State {
		innerSt := state.WrapCore(inmem.NewState())

		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		t.Cleanup(cancel)

		talosVersion := omnires.NewTalosVersion(talosVersionID)
		talosVersion.TypedSpec().Value.CompatibleKubernetesVersions = []string{"1.30.0"}
		require.NoError(t, innerSt.Create(ctx, talosVersion))

		catalog := omnires.NewTalosExtensions(talosVersionID)
		catalog.TypedSpec().Value.Items = []*specs.TalosExtensionsSpec_Info{
			{Name: "siderolabs/qemu-guest-agent"},
			{Name: "siderolabs/i915-ucode"},
		}
		require.NoError(t, innerSt.Create(ctx, catalog))

		return innerSt
	}

	// A preset can be written by hand, so its factory URL is user input. Every factory URL Omni stores
	// is canonical, so a non-canonical one is rejected rather than stored to match nothing later.
	t.Run("installation media config factory URL", func(t *testing.T) {
		t.Parallel()

		for _, tt := range []struct {
			name        string
			factoryURL  string
			errContains string
		}{
			{name: "canonical", factoryURL: "https://factory.example.org"},
			{name: "secondary", factoryURL: "https://secondary.example.org"},
			{name: "unset", factoryURL: ""},
			{name: "trailing slash", factoryURL: "https://factory.example.org/", errContains: "must not end with a slash"},
			{name: "unconfigured factory", factoryURL: "https://other.example.org", errContains: "is not configured in Omni"},
		} {
			t.Run(tt.name, func(t *testing.T) {
				t.Parallel()

				ctx, cancel := context.WithTimeout(t.Context(), time.Second)
				t.Cleanup(cancel)

				innerSt := setupBaseState(t)

				featuresConfig := omnires.NewFeaturesConfig(omnires.FeaturesConfigID)
				featuresConfig.TypedSpec().Value.ImageFactoryBaseUrl = "https://factory.example.org"
				featuresConfig.TypedSpec().Value.SecondaryImageFactoryBaseUrl = "https://secondary.example.org"
				require.NoError(t, innerSt.Create(ctx, featuresConfig))

				st := validated.NewState(innerSt, validations.InstallationMediaConfigValidationOptions(innerSt)...)

				media := omnires.NewInstallationMediaConfig("test")
				media.TypedSpec().Value.Architecture = specs.PlatformConfigSpec_AMD64
				media.TypedSpec().Value.ImageFactoryUrl = tt.factoryURL

				err := st.Create(ctx, media)
				if tt.errContains != "" {
					assert.True(t, validated.IsValidationError(err), "expected validation error, got %v", err)
					assert.ErrorContains(t, err, tt.errContains)

					return
				}

				require.NoError(t, err)

				stored, err := safe.StateGetByID[*omnires.InstallationMediaConfig](ctx, innerSt, "test")
				require.NoError(t, err)
				assert.Equal(t, tt.factoryURL, stored.TypedSpec().Value.GetImageFactoryUrl())
			})
		}
	})

	t.Run("installation media config", func(t *testing.T) {
		t.Parallel()

		// An empty Talos version is the "automatic" sentinel. The validator falls back to the
		// default Talos version's catalog so extension names are still checked. With a concrete
		// version, the catalog for that version is used as for any other resource.
		for _, tt := range []struct {
			name         string
			talosVersion string
			errContains  string
			extensions   []string
		}{
			{name: "empty extensions, no version"},
			{name: "valid extension without version (automatic)", extensions: []string{"siderolabs/qemu-guest-agent"}},
			{
				name:        "unknown extension without version (automatic)",
				extensions:  []string{"siderolabs/typo-extension"},
				errContains: "is not available",
			},
			{name: "valid extension with version", talosVersion: talosVersionID, extensions: []string{"siderolabs/qemu-guest-agent"}},
			{name: "valid extension with v-prefixed version", talosVersion: "v" + talosVersionID, extensions: []string{"siderolabs/qemu-guest-agent"}},
			{
				name:         "unknown extension with version",
				talosVersion: talosVersionID,
				extensions:   []string{"siderolabs/typo-extension"},
				errContains:  "is not available",
			},
			{
				name:         "short extension name accepted via siderolabs fallback",
				talosVersion: talosVersionID,
				extensions:   []string{"qemu-guest-agent"},
			},
			{
				name:         "short unknown extension rejected",
				talosVersion: talosVersionID,
				extensions:   []string{"does-not-exist"},
				errContains:  "is not available",
			},
			{
				name:         "foreign-namespace extension rejected",
				talosVersion: talosVersionID,
				extensions:   []string{"someorg/qemu-guest-agent"},
				errContains:  "is not available",
			},
			{
				name:         "duplicate extension rejected",
				talosVersion: talosVersionID,
				extensions:   []string{"siderolabs/qemu-guest-agent", "siderolabs/qemu-guest-agent"},
				errContains:  "is listed more than once",
			},
			{
				name:         "short and full of the same extension rejected as duplicate",
				talosVersion: talosVersionID,
				extensions:   []string{"qemu-guest-agent", "siderolabs/qemu-guest-agent"},
				errContains:  "is listed more than once",
			},
			{
				name:         "too many extensions rejected",
				talosVersion: talosVersionID,
				extensions:   slices.Repeat([]string{"siderolabs/qemu-guest-agent"}, validations.MaxExtensionsCount+1),
				errContains:  "exceeds maximum",
			},
		} {
			t.Run(tt.name, func(t *testing.T) {
				t.Parallel()

				ctx, cancel := context.WithTimeout(t.Context(), time.Second)
				t.Cleanup(cancel)

				innerSt := setupBaseState(t)
				st := validated.NewState(innerSt, validations.InstallationMediaConfigValidationOptions(innerSt)...)

				media := omnires.NewInstallationMediaConfig("test")
				media.TypedSpec().Value.Architecture = specs.PlatformConfigSpec_AMD64
				media.TypedSpec().Value.TalosVersion = tt.talosVersion
				media.TypedSpec().Value.InstallExtensions = tt.extensions

				err := st.Create(ctx, media)
				if tt.errContains == "" {
					require.NoError(t, err)

					return
				}

				assert.True(t, validated.IsValidationError(err), "expected validation error, got %v", err)
				assert.ErrorContains(t, err, tt.errContains)
			})
		}
	})

	t.Run("extensions configuration", func(t *testing.T) {
		t.Parallel()

		const clusterID = "test-cluster"

		setupClusterState := func(t *testing.T) state.State {
			innerSt := setupBaseState(t)

			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			t.Cleanup(cancel)

			cluster := omnires.NewCluster(clusterID)
			cluster.TypedSpec().Value.TalosVersion = talosVersionID
			cluster.TypedSpec().Value.KubernetesVersion = "1.30.0"
			require.NoError(t, innerSt.Create(ctx, cluster))

			return innerSt
		}

		t.Run("empty extensions", func(t *testing.T) {
			t.Parallel()

			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			t.Cleanup(cancel)

			innerSt := setupClusterState(t)
			st := validated.NewState(innerSt, validations.ExtensionsConfigurationValidationOptions(innerSt)...)

			res := omnires.NewExtensionsConfiguration("test")
			res.Metadata().Labels().Set(omnires.LabelCluster, clusterID)

			require.NoError(t, st.Create(ctx, res))
		})

		t.Run("valid extension", func(t *testing.T) {
			t.Parallel()

			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			t.Cleanup(cancel)

			innerSt := setupClusterState(t)
			st := validated.NewState(innerSt, validations.ExtensionsConfigurationValidationOptions(innerSt)...)

			res := omnires.NewExtensionsConfiguration("test")
			res.Metadata().Labels().Set(omnires.LabelCluster, clusterID)
			res.TypedSpec().Value.Extensions = []string{"siderolabs/qemu-guest-agent"}

			require.NoError(t, st.Create(ctx, res))
		})

		t.Run("unknown extension", func(t *testing.T) {
			t.Parallel()

			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			t.Cleanup(cancel)

			innerSt := setupClusterState(t)
			st := validated.NewState(innerSt, validations.ExtensionsConfigurationValidationOptions(innerSt)...)

			res := omnires.NewExtensionsConfiguration("test")
			res.Metadata().Labels().Set(omnires.LabelCluster, clusterID)
			res.TypedSpec().Value.Extensions = []string{"siderolabs/typo-extension"}

			err := st.Create(ctx, res)
			assert.True(t, validated.IsValidationError(err), "expected validation error, got %v", err)
			assert.ErrorContains(t, err, "is not available")
		})

		t.Run("missing cluster label", func(t *testing.T) {
			t.Parallel()

			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			t.Cleanup(cancel)

			innerSt := setupClusterState(t)
			st := validated.NewState(innerSt, validations.ExtensionsConfigurationValidationOptions(innerSt)...)

			res := omnires.NewExtensionsConfiguration("test")
			res.TypedSpec().Value.Extensions = []string{"siderolabs/qemu-guest-agent"}

			err := st.Create(ctx, res)
			assert.True(t, validated.IsValidationError(err), "expected validation error, got %v", err)
			assert.ErrorContains(t, err, "must target a cluster via the cluster label")
		})

		t.Run("cluster does not exist", func(t *testing.T) {
			t.Parallel()

			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			t.Cleanup(cancel)

			innerSt := setupClusterState(t)
			st := validated.NewState(innerSt, validations.ExtensionsConfigurationValidationOptions(innerSt)...)

			res := omnires.NewExtensionsConfiguration("test")
			res.Metadata().Labels().Set(omnires.LabelCluster, "nonexistent")
			res.TypedSpec().Value.Extensions = []string{"siderolabs/qemu-guest-agent"}

			err := st.Create(ctx, res)
			assert.True(t, validated.IsValidationError(err), "expected validation error, got %v", err)
			assert.ErrorContains(t, err, `cluster "nonexistent" does not exist`)
		})
	})

	t.Run("machine request set", func(t *testing.T) {
		t.Parallel()

		setupRequestState := func(t *testing.T) state.State {
			innerSt := setupBaseState(t)

			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			t.Cleanup(cancel)

			providerStatus := infra.NewProviderStatus("talemu")
			providerStatus.TypedSpec().Value.Schema = string(schema)
			require.NoError(t, innerSt.Create(ctx, providerStatus))

			return innerSt
		}

		newRequestSet := func() *omnires.MachineRequestSet {
			res := omnires.NewMachineRequestSet("test")
			res.TypedSpec().Value.ProviderId = "talemu"
			res.TypedSpec().Value.TalosVersion = talosVersionID
			res.TypedSpec().Value.ProviderData = "size: t2.small\n"

			return res
		}

		t.Run("valid extension", func(t *testing.T) {
			t.Parallel()

			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			t.Cleanup(cancel)

			innerSt := setupRequestState(t)
			st := validated.NewState(innerSt, validations.MachineRequestSetValidationOptions(innerSt)...)

			res := newRequestSet()
			res.TypedSpec().Value.Extensions = []string{"siderolabs/i915-ucode"}

			require.NoError(t, st.Create(ctx, res))
		})

		t.Run("unknown extension", func(t *testing.T) {
			t.Parallel()

			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			t.Cleanup(cancel)

			innerSt := setupRequestState(t)
			st := validated.NewState(innerSt, validations.MachineRequestSetValidationOptions(innerSt)...)

			res := newRequestSet()
			res.TypedSpec().Value.Extensions = []string{"siderolabs/typo-extension"}

			err := st.Create(ctx, res)
			assert.True(t, validated.IsValidationError(err), "expected validation error, got %v", err)
			assert.ErrorContains(t, err, "is not available")
		})
	})
}

func TestNodeForceDestroyRequestValidation(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	t.Cleanup(cancel)

	innerSt := state.WrapCore(inmem.NewState())

	st := validated.NewState(innerSt, validations.NodeForceDestroyRequestValidationOptions(innerSt)...)

	req := omnires.NewNodeForceDestroyRequest("test")
	req.Metadata().Labels().Set(omnires.LabelCluster, "cluster")

	err := st.Create(ctx, req)
	require.True(t, validated.IsValidationError(err), "expected validation error")
	assert.ErrorContains(t, err, `cannot create/update a NodeForceDestroyRequest for node "test", as there is no matching cluster machine`)

	clusterMachine := omnires.NewClusterMachine("test")
	clusterMachine.Metadata().Labels().Set(omnires.LabelCluster, "cluster")

	require.NoError(t, st.Create(ctx, clusterMachine)) // create the matching cluster machine
	require.NoError(t, st.Create(ctx, req))            // assert that we can create the destroy request now
}

func TestNodeForceDestroyRequestClusterLabel(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	t.Cleanup(cancel)

	innerSt := state.WrapCore(inmem.NewState())
	st := validated.NewState(innerSt, validations.NodeForceDestroyRequestValidationOptions(innerSt)...)

	clusterMachine := omnires.NewClusterMachine("node-1")
	clusterMachine.Metadata().Labels().Set(omnires.LabelCluster, "beta")

	require.NoError(t, st.Create(ctx, clusterMachine))

	withCluster := func(id, cluster string) *omnires.NodeForceDestroyRequest {
		req := omnires.NewNodeForceDestroyRequest(id)
		req.Metadata().Labels().Set(omnires.LabelCluster, cluster)

		return req
	}

	// a request naming a cluster the node is not in is refused
	err := st.Create(ctx, withCluster("node-1", "alpha"))
	require.True(t, validated.IsValidationError(err), "expected validation error")
	assert.ErrorContains(t, err, `label "omni.sidero.dev/cluster" is "alpha"`)

	// the node's own cluster is accepted
	require.NoError(t, st.Create(ctx, withCluster("node-1", "beta")))

	// a request without the cluster label is refused
	require.NoError(t, st.Destroy(ctx, omnires.NewNodeForceDestroyRequest("node-1").Metadata()))

	err = st.Create(ctx, omnires.NewNodeForceDestroyRequest("node-1"))
	require.True(t, validated.IsValidationError(err), "expected validation error")
	assert.ErrorContains(t, err, `label "omni.sidero.dev/cluster" is required`)
}

func TestJoinTokenValidation(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	t.Cleanup(cancel)

	innerSt := state.WrapCore(inmem.NewState())

	st := validated.NewState(innerSt, validations.JoinTokenValidationOptions(innerSt)...)
	wrappedState := state.WrapCore(st)

	emptyNameToken := siderolink.NewJoinToken("empty-name-token")

	assert.ErrorContains(t, wrappedState.Create(ctx, emptyNameToken), "empty")

	longNameToken := siderolink.NewJoinToken("long-name-token")
	longNameToken.TypedSpec().Value.Name = "mmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmm"

	assert.ErrorContains(t, wrappedState.Create(ctx, longNameToken), "long")

	normalJoinToken := siderolink.NewJoinToken("1234567812345678")
	normalJoinToken.TypedSpec().Value.Name = "hello"

	assert.NoError(t, wrappedState.Create(ctx, normalJoinToken))

	_, err := safe.StateUpdateWithConflicts(ctx, wrappedState, normalJoinToken.Metadata(), func(token *siderolink.JoinToken) error {
		token.TypedSpec().Value.Name = ""

		return nil
	})

	assert.ErrorContains(t, err, "empty")

	_, err = safe.StateUpdateWithConflicts(ctx, wrappedState, normalJoinToken.Metadata(), func(token *siderolink.JoinToken) error {
		token.TypedSpec().Value.Name = "mmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmm"

		return nil
	})

	assert.ErrorContains(t, err, "long")

	_, err = safe.StateUpdateWithConflicts(ctx, wrappedState, normalJoinToken.Metadata(), func(token *siderolink.JoinToken) error {
		token.TypedSpec().Value.Name = "hi"

		return nil
	})

	assert.NoError(t, err)

	defaultToken := siderolink.NewDefaultJoinToken()

	defaultToken.TypedSpec().Value.TokenId = normalJoinToken.Metadata().ID()

	require.NoError(t, wrappedState.Create(ctx, defaultToken))

	assert.ErrorContains(t, wrappedState.Destroy(ctx, normalJoinToken.Metadata()), "not possible")

	require.NoError(t, wrappedState.Destroy(ctx, defaultToken.Metadata()))

	assert.NoError(t, wrappedState.Destroy(ctx, normalJoinToken.Metadata()))
}

func TestJoinTokenNameControlCharsValidation(t *testing.T) {
	t.Parallel()

	t.Run("create rejects control character in name", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		t.Cleanup(cancel)

		innerSt := state.WrapCore(inmem.NewState())
		st := validated.NewState(innerSt, validations.JoinTokenValidationOptions(innerSt)...)

		token := siderolink.NewJoinToken("token-control-char")
		token.TypedSpec().Value.Name = "foo\nbar"

		err := state.WrapCore(st).Create(ctx, token)
		assert.True(t, validated.IsValidationError(err), "expected validation error, got %v", err)
		assert.ErrorContains(t, err, "control character")
	})

	t.Run("update with unchanged offending name passes", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		t.Cleanup(cancel)

		// Stage a token with an offending name via the inner state (bypassing validation).
		innerSt := state.WrapCore(inmem.NewState())

		token := siderolink.NewJoinToken("token-stale-bad-name")
		token.TypedSpec().Value.Name = "stale\nbad"
		require.NoError(t, innerSt.Create(ctx, token))

		st := validated.NewState(innerSt, validations.JoinTokenValidationOptions(innerSt)...)
		wrappedState := state.WrapCore(st)

		// Update a different field on the spec; name unchanged.
		_, err := safe.StateUpdateWithConflicts(ctx, wrappedState, token.Metadata(), func(t *siderolink.JoinToken) error {
			t.TypedSpec().Value.Revoked = true

			return nil
		})
		require.NoError(t, err)
	})

	t.Run("update changing name to bad value rejects", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		t.Cleanup(cancel)

		innerSt := state.WrapCore(inmem.NewState())
		st := validated.NewState(innerSt, validations.JoinTokenValidationOptions(innerSt)...)
		wrappedState := state.WrapCore(st)

		token := siderolink.NewJoinToken("token-update-bad")
		token.TypedSpec().Value.Name = "valid-name"
		require.NoError(t, wrappedState.Create(ctx, token))

		_, err := safe.StateUpdateWithConflicts(ctx, wrappedState, token.Metadata(), func(t *siderolink.JoinToken) error {
			t.TypedSpec().Value.Name = "freshly\nbad"

			return nil
		})

		assert.True(t, validated.IsValidationError(err), "expected validation error, got %v", err)
		assert.ErrorContains(t, err, "control character")
	})
}

func TestDefaultJoinTokenValidation(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	t.Cleanup(cancel)

	innerSt := state.WrapCore(inmem.NewState())
	st := validated.NewState(innerSt, validations.DefaultJoinTokenValidationOptions(innerSt)...)
	wrappedState := state.WrapCore(st)

	defaultToken := siderolink.NewDefaultJoinToken()

	joinToken := siderolink.NewJoinToken("mm")

	require.NoError(t, st.Create(ctx, joinToken))

	joinToken = siderolink.NewJoinToken("mmmm")

	require.NoError(t, st.Create(ctx, joinToken))

	defaultToken.TypedSpec().Value.TokenId = "mm"

	require.NoError(t, wrappedState.Create(ctx, defaultToken))

	_, err := safe.StateUpdateWithConflicts(ctx, wrappedState, defaultToken.Metadata(), func(token *siderolink.DefaultJoinToken) error {
		token.TypedSpec().Value.TokenId = "mmmm"

		return nil
	})

	assert.NoError(t, err)

	_, err = safe.StateUpdateWithConflicts(ctx, wrappedState, defaultToken.Metadata(), func(token *siderolink.DefaultJoinToken) error {
		token.TypedSpec().Value.TokenId = "mmmmmm"

		return nil
	})

	assert.Error(t, err)

	_, err = wrappedState.Teardown(ctx, defaultToken.Metadata())

	assert.ErrorContains(t, err, "destroying")

	err = wrappedState.Destroy(ctx, defaultToken.Metadata())

	assert.ErrorContains(t, err, "destroying")
}

var (
	//go:embed testdata/secrets-valid.yaml
	validSecrets string

	//go:embed testdata/secrets-broken.yaml
	brokenSecrets string

	//go:embed testdata/secrets-invalid.yaml
	invalidSecrets string
)

func TestImportedClusterSecretValidation(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	t.Cleanup(cancel)

	innerSt := state.WrapCore(inmem.NewState())
	st := validated.NewState(innerSt, validations.ImportedClusterSecretValidationOptions(innerSt, true)...)
	res := omnires.NewImportedClusterSecrets("test")

	res.TypedSpec().Value.Data = brokenSecrets
	require.True(t, validated.IsValidationError(st.Create(ctx, res)), "expected validation error")

	res.TypedSpec().Value.Data = validSecrets
	require.NoError(t, st.Create(ctx, res))
	require.NoError(t, st.Destroy(ctx, res.Metadata()))

	res.TypedSpec().Value.Data = invalidSecrets
	err := st.Create(ctx, res)
	require.True(t, validated.IsValidationError(err), "expected validation error")
	assert.ErrorContains(t, err, "cluster.secret is required")
	assert.ErrorContains(t, err, "one of [secrets.secretboxencryptionsecret, secrets.aescbcencryptionsecret] is required")
	assert.ErrorContains(t, err, "trustdinfo is required")
	assert.ErrorContains(t, err, "certs.etcd is invalid")
	assert.ErrorContains(t, err, "certs.k8saggregator is required")
	assert.ErrorContains(t, err, "certs.os is invalid")

	cluster := omnires.NewCluster("test")
	require.NoError(t, st.Create(ctx, cluster))

	res.TypedSpec().Value.Data = validSecrets
	err = st.Create(ctx, res)
	require.True(t, validated.IsValidationError(err), "expected validation error")
	assert.ErrorContains(t, err, "cannot create an ImportedClusterSecrets, as there is already an existing cluster with name")
}

func TestInfraProviderValidation(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	t.Cleanup(cancel)

	innerSt := state.WrapCore(inmem.NewState())
	st := validated.NewState(innerSt, validations.InfraProviderValidationOptions(innerSt)...)

	provider := infra.NewProvider("test")
	require.NoError(t, st.Create(ctx, provider))

	machine := omnires.NewMachine("machine")
	machine.Metadata().Labels().Set(omnires.LabelIsManagedByStaticInfraProvider, "")
	machine.Metadata().Labels().Set(omnires.LabelInfraProviderID, provider.Metadata().ID())
	require.NoError(t, st.Create(ctx, machine))

	machine2 := omnires.NewMachine("machine2")
	machine2.Metadata().Labels().Set(omnires.LabelIsManagedByStaticInfraProvider, "")
	machine2.Metadata().Labels().Set(omnires.LabelInfraProviderID, "different-provider")
	require.NoError(t, st.Create(ctx, machine2))

	machine3 := omnires.NewMachine("machine3")
	machine3.Metadata().Labels().Set(omnires.LabelInfraProviderID, "non-static-provider")
	require.NoError(t, st.Create(ctx, machine3))

	machine4 := omnires.NewMachine("machine4")
	require.NoError(t, st.Create(ctx, machine4))

	err := st.Destroy(ctx, provider.Metadata())
	require.True(t, validated.IsValidationError(err), "expected validation error")
	require.ErrorContains(t, err, "cannot delete the infra provider")

	require.NoError(t, st.Destroy(ctx, machine.Metadata()))
	require.NoError(t, st.Destroy(ctx, provider.Metadata()))
}

func TestInfraProviderNameValidation(t *testing.T) {
	t.Parallel()

	newState := func(t *testing.T) (context.Context, state.CoreState) {
		t.Helper()

		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		t.Cleanup(cancel)

		innerSt := state.WrapCore(inmem.NewState())

		return ctx, validated.NewState(innerSt, validations.InfraProviderValidationOptions(innerSt)...)
	}

	for _, name := range []string{"a", "aws-1", "qemu-1", "abc123", "abc-123-def"} {
		t.Run("accept/"+name, func(t *testing.T) {
			t.Parallel()

			ctx, st := newState(t)

			require.NoError(t, st.Create(ctx, infra.NewProvider(name)))
		})
	}

	rejectCases := []struct {
		name    string
		id      string
		message string
	}{
		{"whitespace", "foo bar", "not a valid DNS-1123 label"},
		{"uppercase", "AWS-1", "not a valid DNS-1123 label"},
		{"underscore", "aws_1", "not a valid DNS-1123 label"},
		{"colon", "infra-provider:foo", "not a valid DNS-1123 label"},
		{"leading hyphen", "-aws", "not a valid DNS-1123 label"},
		{"trailing hyphen", "aws-", "not a valid DNS-1123 label"},
		{"non-ascii", "qemü-1", "not a valid DNS-1123 label"},
		{"too long", strings.Repeat("a", dnslabel.MaxLength+1), "DNS-1123 label is too long"},
	}

	for _, tc := range rejectCases {
		t.Run("reject/"+tc.name, func(t *testing.T) {
			t.Parallel()

			ctx, st := newState(t)

			err := st.Create(ctx, infra.NewProvider(tc.id))
			require.True(t, validated.IsValidationError(err), "expected validation error, got %v", err)
			assert.ErrorContains(t, err, tc.message)
		})
	}
}

func TestRotateSecretsValidation(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	t.Cleanup(cancel)

	innerSt := state.WrapCore(inmem.NewState())
	st := validated.NewState(innerSt, validations.RotateSecretsValidationOptions(innerSt)...)

	updateTalosCATimestamp := func(rotateTalosCA *omnires.RotateTalosCA) {
		rotateTalosCA.Metadata().Annotations().Set("timestamp", strconv.FormatInt(time.Now().Unix(), 10))
	}

	rotationStatus := omnires.NewClusterSecretsRotationStatus("test")
	require.NoError(t, st.Create(ctx, rotationStatus))

	rotateTalosCA := omnires.NewRotateTalosCA("test")
	require.NoError(t, st.Create(ctx, rotateTalosCA))

	updateTalosCATimestamp(rotateTalosCA)
	require.NoError(t, st.Update(ctx, rotateTalosCA))

	rotationStatus.TypedSpec().Value.Phase = specs.SecretRotationSpec_PRE_ROTATE
	rotationStatus.TypedSpec().Value.Component = specs.SecretRotationSpec_TALOS_CA
	require.NoError(t, st.Update(ctx, rotationStatus))

	updateTalosCATimestamp(rotateTalosCA)
	err := st.Update(ctx, rotateTalosCA)
	require.True(t, validated.IsValidationError(err), "expected validation error")
	assert.ErrorContains(t, err, "cannot modify the RotateTalosCAs.omni.sidero.dev \"test\" while a secret rotation is in progress")

	err = st.Destroy(ctx, rotateTalosCA.Metadata())
	require.True(t, validated.IsValidationError(err), "expected validation error")
	assert.ErrorContains(t, err, "cannot delete the RotateTalosCAs.omni.sidero.dev \"test\" while a secret rotation is in progress")

	rotationStatus.TypedSpec().Value.Phase = specs.SecretRotationSpec_OK
	rotationStatus.TypedSpec().Value.Component = specs.SecretRotationSpec_NONE
	require.NoError(t, st.Update(ctx, rotationStatus))

	require.NoError(t, st.Destroy(ctx, rotateTalosCA.Metadata()))
}

func TestRotateTalosCAPostQuantumValidation(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	t.Cleanup(cancel)

	innerSt := state.WrapCore(inmem.NewState())
	st := validated.NewState(innerSt, validations.RotateSecretsValidationOptions(innerSt)...)

	for id, talosVersion := range map[string]string{"talos-114": "1.14.0", "talos-115": "1.15.0", "talos-115-upgrading": "1.15.0"} {
		cluster := omnires.NewCluster(id)
		cluster.TypedSpec().Value.TalosVersion = talosVersion
		cluster.TypedSpec().Value.SecretsOptions = &specs.SecretsOptions{TalosCaPostQuantum: id == "talos-115-upgrading"}
		require.NoError(t, innerSt.Create(ctx, cluster))
	}

	upgradeStatus := omnires.NewTalosUpgradeStatus("talos-115-upgrading")
	upgradeStatus.TypedSpec().Value.Phase = specs.TalosUpgradeStatusSpec_Upgrading
	upgradeStatus.TypedSpec().Value.LastUpgradeVersion = "1.14.0"
	require.NoError(t, innerSt.Create(ctx, upgradeStatus))

	for _, tc := range []struct {
		cluster     string
		expectedErr string
		keyType     specs.RotateTalosCASpec_KeyType
	}{
		{cluster: "talos-114", keyType: specs.RotateTalosCASpec_DEFAULT},
		{cluster: "talos-114", keyType: specs.RotateTalosCASpec_CLASSIC},
		{cluster: "talos-114", keyType: specs.RotateTalosCASpec_POST_QUANTUM, expectedErr: "requires Talos 1.15 or newer, the cluster is on 1.14.0"},
		{cluster: "talos-115-upgrading", keyType: specs.RotateTalosCASpec_POST_QUANTUM, expectedErr: "not possible while a Talos upgrade is in progress"},
		{cluster: "talos-115-upgrading", keyType: specs.RotateTalosCASpec_DEFAULT, expectedErr: "not possible while a Talos upgrade is in progress"},
		{cluster: "talos-115-upgrading", keyType: specs.RotateTalosCASpec_CLASSIC},
		{cluster: "missing", keyType: specs.RotateTalosCASpec_POST_QUANTUM, expectedErr: `requires the cluster "missing" to exist`},
		{cluster: "talos-115", keyType: specs.RotateTalosCASpec_POST_QUANTUM},
	} {
		rotateTalosCA := omnires.NewRotateTalosCA(tc.cluster)
		rotateTalosCA.TypedSpec().Value.KeyType = tc.keyType

		err := st.Create(ctx, rotateTalosCA)
		if tc.expectedErr == "" {
			require.NoError(t, err, "%s/%s", tc.cluster, tc.keyType)
			require.NoError(t, innerSt.Destroy(ctx, rotateTalosCA.Metadata()))

			continue
		}

		require.True(t, validated.IsValidationError(err), "%s/%s: expected validation error, got %v", tc.cluster, tc.keyType, err)
		assert.ErrorContains(t, err, tc.expectedErr)
	}

	rotateTalosCA := omnires.NewRotateTalosCA("talos-114")
	require.NoError(t, st.Create(ctx, rotateTalosCA))

	rotateTalosCA.TypedSpec().Value.KeyType = specs.RotateTalosCASpec_POST_QUANTUM

	err := st.Update(ctx, rotateTalosCA)
	require.True(t, validated.IsValidationError(err), "expected validation error, got %v", err)
	assert.ErrorContains(t, err, "requires Talos 1.15 or newer")
}

func TestInstallationMediaConfigValidation(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	t.Cleanup(cancel)

	innerSt := state.WrapCore(inmem.NewState())
	st := validated.NewState(innerSt, validations.InstallationMediaConfigValidationOptions(innerSt)...)

	installationMediaConfig := omnires.NewInstallationMediaConfig("test")

	// Empty talos_version and join_token are valid (placeholder for stable/default)
	err := st.Create(ctx, installationMediaConfig)
	require.Contains(t, err.Error(), "invalid installation media config: architecture is required")

	installationMediaConfig.TypedSpec().Value.Architecture = specs.PlatformConfigSpec_AMD64
	installationMediaConfig.TypedSpec().Value.Cloud = &specs.InstallationMediaConfigSpec_Cloud{}
	installationMediaConfig.TypedSpec().Value.Sbc = &specs.InstallationMediaConfigSpec_SBC{}

	err = st.Create(ctx, installationMediaConfig)
	require.Contains(t, err.Error(), "invalid installation media config: both sbc and cloud fields are set")

	installationMediaConfig.TypedSpec().Value.Cloud = nil
	installationMediaConfig.TypedSpec().Value.Sbc = &specs.InstallationMediaConfigSpec_SBC{}
	err = st.Create(ctx, installationMediaConfig)
	require.Contains(t, err.Error(), "invalid installation media config: sbc.overlay is required when sbc is set")

	installationMediaConfig.TypedSpec().Value.Sbc = &specs.InstallationMediaConfigSpec_SBC{Overlay: "nonexistent_board"}
	err = st.Create(ctx, installationMediaConfig)
	require.Contains(t, err.Error(), `invalid installation media config: unknown SBC overlay "nonexistent_board"`)

	installationMediaConfig.TypedSpec().Value.Sbc = nil
	installationMediaConfig.TypedSpec().Value.Cloud = &specs.InstallationMediaConfigSpec_Cloud{}
	err = st.Create(ctx, installationMediaConfig)
	require.Contains(t, err.Error(), "invalid installation media config: cloud.platform is required when cloud is set")

	installationMediaConfig.TypedSpec().Value.Cloud = &specs.InstallationMediaConfigSpec_Cloud{Platform: "nonexistent_platform"}
	err = st.Create(ctx, installationMediaConfig)
	require.Contains(t, err.Error(), `invalid installation media config: unknown cloud platform "nonexistent_platform"`)

	installationMediaConfig.TypedSpec().Value.Cloud = &specs.InstallationMediaConfigSpec_Cloud{Platform: "aws"}
	err = st.Create(ctx, installationMediaConfig)
	require.NoError(t, err)

	modifiedInstallationMediaConfig, ok := installationMediaConfig.DeepCopy().(*omnires.InstallationMediaConfig)
	require.True(t, ok)

	modifiedInstallationMediaConfig.TypedSpec().Value.Architecture = specs.PlatformConfigSpec_UNKNOWN_ARCH
	err = st.Update(ctx, modifiedInstallationMediaConfig)
	require.Contains(t, err.Error(), "invalid installation media config: architecture is required")

	modifiedInstallationMediaConfig, ok = installationMediaConfig.DeepCopy().(*omnires.InstallationMediaConfig)
	require.True(t, ok)

	modifiedInstallationMediaConfig.TypedSpec().Value.Sbc = &specs.InstallationMediaConfigSpec_SBC{}
	err = st.Update(ctx, modifiedInstallationMediaConfig)
	require.Contains(t, err.Error(), "invalid installation media config: both sbc and cloud fields are set")

	installationMediaConfig.TypedSpec().Value.Cloud.Platform = "aws"
	require.NoError(t, st.Update(ctx, installationMediaConfig))

	modifiedInstallationMediaConfig, ok = installationMediaConfig.DeepCopy().(*omnires.InstallationMediaConfig)
	require.True(t, ok)

	modifiedInstallationMediaConfig.TypedSpec().Value.Cloud = &specs.InstallationMediaConfigSpec_Cloud{Platform: "nonexistent"}
	err = st.Update(ctx, modifiedInstallationMediaConfig)
	require.Contains(t, err.Error(), `invalid installation media config: unknown cloud platform "nonexistent"`)

	modifiedInstallationMediaConfig, ok = installationMediaConfig.DeepCopy().(*omnires.InstallationMediaConfig)
	require.True(t, ok)

	modifiedInstallationMediaConfig.TypedSpec().Value.Cloud = nil
	modifiedInstallationMediaConfig.TypedSpec().Value.Sbc = &specs.InstallationMediaConfigSpec_SBC{Overlay: "nonexistent"}
	err = st.Update(ctx, modifiedInstallationMediaConfig)
	require.Contains(t, err.Error(), `invalid installation media config: unknown SBC overlay "nonexistent"`)

	installationMediaConfig.Metadata().SetPhase(resource.PhaseTearingDown)
	installationMediaConfig.TypedSpec().Value.TalosVersion = ""
	installationMediaConfig.TypedSpec().Value.Architecture = specs.PlatformConfigSpec_UNKNOWN_ARCH
	installationMediaConfig.TypedSpec().Value.JoinToken = ""
	installationMediaConfig.TypedSpec().Value.Cloud = &specs.InstallationMediaConfigSpec_Cloud{}
	installationMediaConfig.TypedSpec().Value.Sbc = &specs.InstallationMediaConfigSpec_SBC{}
	require.NoError(t, st.Update(ctx, installationMediaConfig))

	err = st.Destroy(ctx, installationMediaConfig.Metadata())
	require.NoError(t, err)
}

var manifest = `apiVersion: apps/v1
kind: Deployment
metadata:
  name: nginx-deployment
  namespace: default
  labels:
    app.kubernetes.io/name: proxy
spec:
  selector:
    matchLabels:
      app: nginx
  replicas: 4
  template:
    metadata:
      labels:
        app: nginx
    spec:
      containers:
      - name: nginx
        image: nginx:1.28.0
        ports:
        - containerPort: 80`

func TestKubernetesManifestValidation(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	t.Cleanup(cancel)

	innerSt := state.WrapCore(inmem.NewState())
	st := validated.NewState(innerSt, validations.KubernetesManifestsValidationOptions(innerSt)...)

	m := omnires.NewKubernetesManifestGroup("1")
	m.TypedSpec().Value.Mode = specs.KubernetesManifestGroupSpec_ONE_TIME

	require.NoError(t, m.TypedSpec().Value.SetUncompressedData([]byte(manifest)))

	err := st.Create(ctx, m)

	require.True(t, validated.IsValidationError(err), "expected validation error")
	assert.ErrorContains(t, err, "the resource must have omni.sidero.dev/cluster label set")

	m.Metadata().Labels().Set(omnires.LabelSystemManifest, "")
	m.Metadata().Labels().Set(omnires.LabelCluster, "a")
	m.TypedSpec().Value.Mode = specs.KubernetesManifestGroupSpec_ONE_TIME

	err = st.Create(ctx, m)

	require.True(t, validated.IsValidationError(err), "expected validation error")
	assert.ErrorContains(t, err, "system manifests can't be created by the user")

	m.Metadata().Labels().Delete(omnires.LabelSystemManifest)

	require.NoError(t, st.Create(ctx, m))

	_, err = safe.StateUpdateWithConflicts(ctx, state.WrapCore(st), m.Metadata(), func(res *omnires.KubernetesManifestGroup) error {
		return res.TypedSpec().Value.SetUncompressedData([]byte("aaa: bbb"))
	})

	require.True(t, validated.IsValidationError(err), "expected validation error")
	assert.ErrorContains(t, err, "error loading JSON manifest into unstructured")
}

func TestKubernetesHealthCheckValidation(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	t.Cleanup(cancel)

	innerSt := state.WrapCore(inmem.NewState())
	st := validated.NewState(innerSt, validations.KubernetesHealthCheckValidationOptions(innerSt)...)

	const jobManifest = "apiVersion: batch/v1\nkind: Job\nspec:\n  template:\n    spec:\n      containers:\n        - name: check\n          image: alpine\n"

	// a healthcheck without a job manifest is rejected
	hc := omnires.NewKubernetesHealthCheck("test")

	err := st.Create(ctx, hc)

	require.True(t, validated.IsValidationError(err), "expected validation error")
	assert.ErrorContains(t, err, "healthcheck job manifest must be set")

	// a healthcheck whose job manifest is not valid YAML is rejected
	hc.TypedSpec().Value.Job = "\tnot: valid: yaml"

	err = st.Create(ctx, hc)

	require.True(t, validated.IsValidationError(err), "expected validation error")
	assert.ErrorContains(t, err, "healthcheck job manifest is invalid")

	// a healthcheck whose job manifest is valid YAML but not a valid Job structure is rejected
	hc.TypedSpec().Value.Job = "apiVersion: batch/v1\nkind: Job\nspec:\n  template: invalid\n"

	err = st.Create(ctx, hc)

	require.True(t, validated.IsValidationError(err), "expected validation error")
	assert.ErrorContains(t, err, "healthcheck job manifest is invalid")

	// with a job manifest and a too-small interval, the interval is rejected
	hc.TypedSpec().Value.Job = jobManifest
	hc.TypedSpec().Value.Interval = durationpb.New(time.Second)

	err = st.Create(ctx, hc)

	require.True(t, validated.IsValidationError(err), "expected validation error")
	assert.ErrorContains(t, err, "healthcheck interval must be at least 5s")

	// an unset interval is allowed (a default is used)
	hc.TypedSpec().Value.Interval = nil
	require.NoError(t, st.Create(ctx, hc))

	// a healthcheck whose ID does not form a valid Kubernetes runner object name is rejected
	badID := omnires.NewKubernetesHealthCheck("Invalid_ID")
	badID.TypedSpec().Value.Job = jobManifest

	err = st.Create(ctx, badID)

	require.True(t, validated.IsValidationError(err), "expected validation error")
	assert.ErrorContains(t, err, "cannot be used to build the runner name")

	// an interval at or above the minimum is allowed
	_, err = safe.StateUpdateWithConflicts(ctx, state.WrapCore(st), hc.Metadata(), func(res *omnires.KubernetesHealthCheck) error {
		res.TypedSpec().Value.Interval = durationpb.New(5 * time.Second)

		return nil
	})
	require.NoError(t, err)

	// dropping below the minimum on update is rejected
	_, err = safe.StateUpdateWithConflicts(ctx, state.WrapCore(st), hc.Metadata(), func(res *omnires.KubernetesHealthCheck) error {
		res.TypedSpec().Value.Interval = durationpb.New(time.Second)

		return nil
	})
	require.True(t, validated.IsValidationError(err), "expected validation error")
	assert.ErrorContains(t, err, "healthcheck interval must be at least 5s")
}

type mockEtcdBackupStoreFactory struct {
	store etcdbackup.Store
}

func (m *mockEtcdBackupStoreFactory) SetThroughputs(uint64, uint64) {}

func (m *mockEtcdBackupStoreFactory) GetStore() (etcdbackup.Store, error) {
	return m.store, nil
}

func (m *mockEtcdBackupStoreFactory) Start(context.Context, state.State, *zap.Logger) error {
	return nil
}

func (m *mockEtcdBackupStoreFactory) Description() string { return "mock" }

type mockEtcdBackupStore struct {
	backupData   etcdbackup.BackupData
	clusterUUID  string
	snapshotName string
}

func (m *mockEtcdBackupStore) ListBackups(context.Context, string) (iter.Seq2[etcdbackup.Info, error], error) {
	return xiter.Empty2, nil
}

func (m *mockEtcdBackupStore) Upload(context.Context, etcdbackup.Description, io.Reader) error {
	return nil
}

func (m *mockEtcdBackupStore) Download(_ context.Context, _ []byte, clusterUUID, snapshotName string) (etcdbackup.BackupData, io.ReadCloser, error) {
	if m.clusterUUID == clusterUUID && m.snapshotName == snapshotName {
		return m.backupData, io.NopCloser(strings.NewReader("test")), nil
	}

	return etcdbackup.BackupData{}, nil, errors.New("not found")
}

func TestAccountLimitsValidation(t *testing.T) {
	t.Parallel()

	t.Run("user limits", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		t.Cleanup(cancel)

		maxUsers := 2

		innerSt := state.WrapCore(inmem.NewState())
		st := state.WrapCore(validated.NewState(innerSt, validations.AccountLimitsValidationOptions(innerSt, config.AuthLimits{
			MaxUsers: new(uint32(maxUsers)),
		})...))

		require.NoError(t, st.Create(ctx, auth.NewIdentity("user1@example.com")))
		require.NoError(t, st.Create(ctx, auth.NewIdentity("user2@example.com")))

		err := st.Create(ctx, auth.NewIdentity("user3@example.com"))
		require.True(t, validated.IsValidationError(err))
		require.ErrorContains(t, err, fmt.Sprintf("maximum number of users (%d) reached", maxUsers))

		sa := auth.NewIdentity("sa1")
		sa.Metadata().Labels().Set(auth.LabelIdentityTypeServiceAccount, "")

		require.NoError(t, st.Create(ctx, sa))
	})

	t.Run("service account limits", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		t.Cleanup(cancel)

		maxSAs := 1

		innerSt := state.WrapCore(inmem.NewState())
		st := state.WrapCore(validated.NewState(innerSt, validations.AccountLimitsValidationOptions(innerSt, config.AuthLimits{
			MaxServiceAccounts: new(uint32(maxSAs)),
		})...))

		// the service accounts of the cluster workloads don't count
		workload := auth.NewIdentity("k8s-1")
		workload.Metadata().Labels().Set(auth.LabelIdentityTypeServiceAccount, "")
		workload.Metadata().Labels().Set(omnires.LabelClusterServiceAccount, "cluster/namespace/name")

		require.NoError(t, innerSt.Create(ctx, workload))

		sa1 := auth.NewIdentity("sa1")
		sa1.Metadata().Labels().Set(auth.LabelIdentityTypeServiceAccount, "")

		require.NoError(t, st.Create(ctx, sa1))

		sa2 := auth.NewIdentity("sa2")
		sa2.Metadata().Labels().Set(auth.LabelIdentityTypeServiceAccount, "")

		err := st.Create(ctx, sa2)
		require.True(t, validated.IsValidationError(err))
		require.ErrorContains(t, err, fmt.Sprintf("maximum number of service accounts (%d) reached", maxSAs))

		require.NoError(t, st.Create(ctx, auth.NewIdentity("user1@example.com")))
	})

	t.Run("zero means unlimited", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		t.Cleanup(cancel)

		innerSt := state.WrapCore(inmem.NewState())
		st := state.WrapCore(validated.NewState(innerSt, validations.AccountLimitsValidationOptions(innerSt, config.AuthLimits{
			MaxServiceAccounts: new(uint32(0)),
			MaxUsers:           new(uint32(0)),
		})...))

		for i := range 5 {
			require.NoError(t, st.Create(ctx, auth.NewIdentity(fmt.Sprintf("user%d@example.com", i))))

			sa := auth.NewIdentity(fmt.Sprintf("sa%d", i))
			sa.Metadata().Labels().Set(auth.LabelIdentityTypeServiceAccount, "")

			require.NoError(t, st.Create(ctx, sa))
		}
	})

	t.Run("existing accounts beyond limit are allowed", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		t.Cleanup(cancel)

		maxUsers := 1

		innerSt := state.WrapCore(inmem.NewState())

		require.NoError(t, innerSt.Create(ctx, auth.NewIdentity("existing1@example.com")))
		require.NoError(t, innerSt.Create(ctx, auth.NewIdentity("existing2@example.com")))

		st := state.WrapCore(validated.NewState(innerSt, validations.AccountLimitsValidationOptions(innerSt, config.AuthLimits{
			MaxUsers: new(uint32(maxUsers)),
		})...))

		err := st.Create(ctx, auth.NewIdentity("new@example.com"))
		require.True(t, validated.IsValidationError(err))
		require.ErrorContains(t, err, fmt.Sprintf("maximum number of users (%d) reached", maxUsers))
	})

	t.Run("both limits together", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		t.Cleanup(cancel)

		maxUsers := 1
		maxSAs := 1

		innerSt := state.WrapCore(inmem.NewState())
		st := state.WrapCore(validated.NewState(innerSt, validations.AccountLimitsValidationOptions(innerSt, config.AuthLimits{
			MaxUsers:           new(uint32(maxUsers)),
			MaxServiceAccounts: new(uint32(maxSAs)),
		})...))

		require.NoError(t, st.Create(ctx, auth.NewIdentity("user@example.com")))

		sa := auth.NewIdentity("sa1")
		sa.Metadata().Labels().Set(auth.LabelIdentityTypeServiceAccount, "")

		require.NoError(t, st.Create(ctx, sa))

		err := st.Create(ctx, auth.NewIdentity("user2@example.com"))
		require.True(t, validated.IsValidationError(err))
		require.ErrorContains(t, err, fmt.Sprintf("maximum number of users (%d) reached", maxUsers))

		sa2 := auth.NewIdentity("sa2")
		sa2.Metadata().Labels().Set(auth.LabelIdentityTypeServiceAccount, "")

		err = st.Create(ctx, sa2)
		require.True(t, validated.IsValidationError(err))
		require.ErrorContains(t, err, fmt.Sprintf("maximum number of service accounts (%d) reached", maxSAs))
	})
}

func TestConfigPatchLevelValidation(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	t.Cleanup(cancel)

	innerSt := state.WrapCore(inmem.NewState())
	st := validated.NewState(innerSt, validations.ConfigPatchValidationOptions(innerSt)...)

	patch := func(id string, labels ...string) *omnires.ConfigPatch {
		res := omnires.NewConfigPatch(id)

		for i := 0; i < len(labels); i += 2 {
			res.Metadata().Labels().Set(labels[i], labels[i+1])
		}

		require.NoError(t, res.TypedSpec().Value.SetUncompressedData([]byte("machine:\n  env:\n    a: b")))

		return res
	}

	// the machine label targets the machine in every cluster, so nothing may be combined with it
	for name, labels := range map[string][]string{
		"with cluster":         {omnires.LabelCluster, "alpha", omnires.LabelMachine, "m1"},
		"with machine set":     {omnires.LabelMachineSet, "ms1", omnires.LabelMachine, "m1"},
		"with cluster machine": {omnires.LabelClusterMachine, "m1", omnires.LabelMachine, "m1"},
	} {
		err := st.Create(ctx, patch("machine-"+name, labels...))
		require.True(t, validated.IsValidationError(err), "expected validation error for %q", name)
		assert.ErrorContains(t, err, "cannot be combined with", name)
	}

	// a patch narrows a cluster down in one way only
	err := st.Create(ctx, patch("two-narrowings", omnires.LabelCluster, "alpha", omnires.LabelMachineSet, "ms1", omnires.LabelClusterMachine, "m1"))
	require.True(t, validated.IsValidationError(err), "expected validation error")
	assert.ErrorContains(t, err, "cannot be set together")

	// a narrowing label without a cluster label matches nothing, so it is refused rather than ignored
	for name, labels := range map[string][]string{
		"machine set":     {omnires.LabelMachineSet, "ms1"},
		"cluster machine": {omnires.LabelClusterMachine, "m1"},
	} {
		err = st.Create(ctx, patch("no-cluster-"+name, labels...))
		require.True(t, validated.IsValidationError(err), "expected validation error for %q", name)
		assert.ErrorContains(t, err, "is required alongside", name)
	}

	// every single level stays accepted
	require.NoError(t, st.Create(ctx, patch("machine-level", omnires.LabelMachine, "m1")))
	require.NoError(t, st.Create(ctx, patch("cluster-level", omnires.LabelCluster, "alpha")))
	require.NoError(t, st.Create(ctx, patch("cluster-machine-level", omnires.LabelCluster, "alpha", omnires.LabelClusterMachine, "m1")))
	require.NoError(t, st.Create(ctx, patch("machine-set-level", omnires.LabelCluster, "alpha", omnires.LabelMachineSet, "ms1")))

	// the same pair cannot be introduced by an update that leaves the patch data alone
	existing, err := safe.StateGetByID[*omnires.ConfigPatch](ctx, st, "machine-level")
	require.NoError(t, err)

	existing.Metadata().Labels().Set(omnires.LabelCluster, "alpha")

	err = st.Update(ctx, existing)
	require.True(t, validated.IsValidationError(err), "expected validation error")
	assert.ErrorContains(t, err, "cannot be combined with")
}

func TestMachineSetNodeClusterAgreesWithMachineSet(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	t.Cleanup(cancel)

	innerSt := state.WrapCore(inmem.NewState())
	st := state.WrapCore(validated.NewState(innerSt, validations.MachineSetNodeValidationOptions(state.WrapCore(innerSt))...))

	for _, name := range []string{"alpha", "beta"} {
		cluster := omnires.NewCluster(name)
		cluster.TypedSpec().Value.TalosVersion = "1.12.1"

		require.NoError(t, st.Create(ctx, cluster))
	}

	machineSet := omnires.NewMachineSet("beta-workers")
	machineSet.Metadata().Labels().Set(omnires.LabelCluster, "beta")

	require.NoError(t, st.Create(ctx, machineSet))

	node := omnires.NewMachineSetNode("m1", machineSet)
	node.Metadata().Labels().Set(omnires.LabelCluster, "alpha")

	// the node names alpha while its machine set belongs to beta
	err := st.Create(ctx, node)
	require.True(t, validated.IsValidationError(err), "expected validation error")
	assert.ErrorContains(t, err, `label "omni.sidero.dev/cluster" is "alpha"`)

	// the machine set's own cluster is accepted
	node.Metadata().Labels().Set(omnires.LabelCluster, "beta")
	require.NoError(t, st.Create(ctx, node))
}

func TestKernelArgsClusterLabelRejected(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	t.Cleanup(cancel)

	innerSt := state.WrapCore(inmem.NewState())
	st := validated.NewState(innerSt, validations.KernelArgsValidationOptions()...)

	withCluster := omnires.NewKernelArgs("m1")
	withCluster.Metadata().Labels().Set(omnires.LabelCluster, "alpha")

	err := st.Create(ctx, withCluster)
	require.True(t, validated.IsValidationError(err), "expected validation error")
	assert.ErrorContains(t, err, `label "omni.sidero.dev/cluster" is not supported`)

	require.NoError(t, st.Create(ctx, omnires.NewKernelArgs("m1")))
}

// TestRoleResourceValidation checks that Omni rejects a custom role with an invalid name or invalid rules.
func TestRoleResourceValidation(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	t.Cleanup(cancel)

	baseState := state.WrapCore(inmem.NewState())
	st := state.WrapCore(validated.NewState(baseState, validations.RoleResourceValidationOptions()...))

	newRole := func(id string, rules ...*specs.RoleSpec_Rule) *auth.Role {
		res := auth.NewRole(id)
		res.TypedSpec().Value.Rules = rules

		return res
	}

	readClusters := &specs.RoleSpec_Rule{ResourceGroups: []string{"clusters"}, Verbs: []string{"read"}}

	require.NoError(t, st.Create(ctx, newRole("custom:cluster-reader", readClusters)))
	require.NoError(t, st.Create(ctx, newRole("custom:"+strings.Repeat("a", 63), readClusters)))

	// a name without the prefix is reserved for the built-in roles, also for those of later versions
	require.ErrorContains(t, st.Create(ctx, newRole("operator", readClusters)), `must start with "custom:"`)
	require.ErrorContains(t, st.Create(ctx, newRole("cluster-reader", readClusters)), `must start with "custom:"`)

	for _, name := range []string{"custom:", "custom:Cluster-Reader", "custom:cluster reader", "custom:cluster:reader", "custom:-reader", "custom:" + strings.Repeat("a", 64)} {
		require.ErrorContains(t, st.Create(ctx, newRole(name, readClusters)), `invalid role name after "custom:"`, name)
	}

	require.ErrorContains(t, st.Create(ctx, newRole("custom:no-rules")), "at least one rule")
	require.ErrorContains(t, st.Create(ctx, newRole("custom:typo", &specs.RoleSpec_Rule{ResourceGroups: []string{"cluster"}, Verbs: []string{"read"}})), `unknown resource group "cluster"`)

	_, err := safe.StateUpdateWithConflicts(ctx, st, auth.NewRole("custom:cluster-reader").Metadata(), func(res *auth.Role) error {
		res.TypedSpec().Value.Rules = []*specs.RoleSpec_Rule{{Operations: []string{"kubernetes"}}}

		return nil
	})
	require.ErrorContains(t, err, `unknown operation "kubernetes"`)

	_, err = safe.StateUpdateWithConflicts(ctx, st, auth.NewRole("custom:cluster-reader").Metadata(), func(res *auth.Role) error {
		res.TypedSpec().Value.Rules = []*specs.RoleSpec_Rule{{Operations: []string{"kubernetes-access"}, KubernetesGroups: []string{"developers"}}}

		return nil
	})
	require.NoError(t, err)

	// a built-in Role, written the way its controller writes it, cannot be changed or deleted through the validated state
	require.NoError(t, baseState.Create(ctx, newRole("operator", readClusters)))

	_, err = safe.StateUpdateWithConflicts(ctx, st, auth.NewRole("operator").Metadata(), func(res *auth.Role) error {
		res.TypedSpec().Value.Description = "changed"

		return nil
	})
	require.ErrorContains(t, err, "is built-in and cannot be changed or deleted")
	require.ErrorContains(t, st.Destroy(ctx, auth.NewRole("operator").Metadata()), "is built-in and cannot be changed or deleted")
	require.NoError(t, st.Destroy(ctx, auth.NewRole("custom:cluster-reader").Metadata()))
}

// TestRoleBindingValidation checks that Omni validates role bindings on create and update through validations.Options.
func TestRoleBindingValidation(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	t.Cleanup(cancel)

	baseState := state.WrapCore(inmem.NewState())
	st := state.WrapCore(validated.NewState(baseState, validations.Options(baseState, nil, config.Default())...))

	newRoleBinding := func(id, user string, scope *specs.RoleBindingSpec_Scope) *auth.RoleBinding {
		res := auth.NewRoleBinding(id)
		res.TypedSpec().Value = &specs.RoleBindingSpec{
			Role:     "reader",
			Subjects: []*specs.RoleBindingSpec_Subject{{User: user}},
			Scope:    scope,
		}

		return res
	}

	global := &specs.RoleBindingSpec_Scope{Global: true}

	require.NoError(t, st.Create(ctx, newRoleBinding("readers", "*@example.org", global)))
	require.NoError(t, st.Create(ctx, newRoleBinding("user:alice@example.org", "alice@example.org", global)))

	require.ErrorContains(t, st.Create(ctx, newRoleBinding("Bad_ID", "alice@example.org", global)), "invalid role binding name")
	require.ErrorContains(t, st.Create(ctx, newRoleBinding("no-scope", "alice@example.org", nil)), "needs a scope")
	require.ErrorContains(t, st.Create(ctx, newRoleBinding("user:bob@example.org", "alice@example.org", global)), "must be its only subject")

	_, err := safe.StateUpdateWithConflicts(ctx, st, auth.NewRoleBinding("user:alice@example.org").Metadata(), func(res *auth.RoleBinding) error {
		res.TypedSpec().Value.Scope = &specs.RoleBindingSpec_Scope{Clusters: []string{"dev-*"}}

		return nil
	})
	require.ErrorContains(t, err, "scope must be global")

	_, err = safe.StateUpdateWithConflicts(ctx, st, auth.NewRoleBinding("readers").Metadata(), func(res *auth.RoleBinding) error {
		res.TypedSpec().Value.Scope = &specs.RoleBindingSpec_Scope{Clusters: []string{"dev-*"}}

		return nil
	})
	require.NoError(t, err)
}

// TestOwnAccessValidation checks that a caller cannot remove its own access to manage access control
// with a write to a RoleBinding or to a custom Role.
func TestOwnAccessValidation(t *testing.T) {
	t.Parallel()

	const ownAccess = "remove your own access"

	global := &specs.RoleBindingSpec_Scope{Global: true}

	newRoleBinding := func(id, roleName string, scope *specs.RoleBindingSpec_Scope, users ...string) *auth.RoleBinding {
		res := auth.NewRoleBinding(id)
		res.TypedSpec().Value = &specs.RoleBindingSpec{Role: roleName, Scope: scope}

		for _, user := range users {
			res.TypedSpec().Value.Subjects = append(res.TypedSpec().Value.Subjects, &specs.RoleBindingSpec_Subject{User: user})
		}

		return res
	}

	newRole := func(id string, verbs ...string) *auth.Role {
		res := auth.NewRole(id)
		res.TypedSpec().Value.Rules = []*specs.RoleSpec_Rule{{ResourceGroups: []string{"access-control"}, Verbs: verbs}}

		return res
	}

	// setup returns a state with three users, and the context of a request of each of them.
	// alice and bob have the role None in User.spec.role, carol has Admin.
	setup := func(t *testing.T, fixtures ...resource.Resource) (st state.State, alice, bob, carol context.Context) {
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		t.Cleanup(cancel)

		baseState := state.WrapCore(inmem.NewState())
		st = state.WrapCore(validated.NewState(baseState, validations.Options(baseState, nil, config.Default())...))

		caller := func(name string, userRole role.Role) context.Context {
			identity := auth.NewIdentity(name + "@example.org")

			require.NoError(t, baseState.Create(ctx, identity))

			callerCtx := ctxstore.WithValue(ctx, omniauth.RoleContextKey{Role: userRole})

			return ctxstore.WithValue(callerCtx, omniauth.IdentityContextKey{Identity: identity.Metadata().ID()})
		}

		for _, res := range fixtures {
			require.NoError(t, baseState.Create(ctx, res))
		}

		return st, caller("alice", role.None), caller("bob", role.None), caller("carol", role.Admin)
	}

	updateBinding := func(ctx context.Context, st state.State, binding *auth.RoleBinding) error {
		_, err := safe.StateUpdateWithConflicts(ctx, st, binding.Metadata(), func(res *auth.RoleBinding) error {
			res.TypedSpec().Value = binding.TypedSpec().Value

			return nil
		})

		return err
	}

	updateRole := func(ctx context.Context, st state.State, updated *auth.Role) error {
		_, err := safe.StateUpdateWithConflicts(ctx, st, updated.Metadata(), func(res *auth.Role) error {
			res.TypedSpec().Value = updated.TypedSpec().Value

			return nil
		})

		return err
	}

	t.Run("the only RoleBinding of the caller", func(t *testing.T) {
		t.Parallel()

		st, alice, bob, carol := setup(t,
			newRoleBinding("admins", "admin", global, "alice@example.org"),
			newRoleBinding("access-managers", "access-manager", global, "bob@example.org"),
			auth.NewRole("admin"),
		)

		require.ErrorContains(t, st.Destroy(alice, auth.NewRoleBinding("admins").Metadata()), ownAccess)

		// alice has her access through the built-in Role admin. A write to a built-in Role is rejected by the validations
		// of the Role resource, and this check does not run for it.
		err := st.Destroy(alice, auth.NewRole("admin").Metadata())
		require.ErrorContains(t, err, "is built-in")
		require.NotContains(t, err.Error(), ownAccess)

		require.ErrorContains(t, updateBinding(alice, st, newRoleBinding("admins", "reader", global, "alice@example.org")), ownAccess, "another role")
		require.ErrorContains(t, updateBinding(alice, st, newRoleBinding("admins", "admin", global, "dave@example.org")), ownAccess, "another user")
		require.ErrorContains(t, updateBinding(alice, st,
			newRoleBinding("admins", "admin", &specs.RoleBindingSpec_Scope{Clusters: []string{"dev-*"}}, "alice@example.org")), ownAccess, "single clusters")
		require.ErrorContains(t, updateBinding(alice, st, newRoleBinding("admins", "custom:missing", global, "alice@example.org")), ownAccess, "a Role which does not exist")

		// a change which keeps the access of the caller
		require.NoError(t, updateBinding(alice, st, newRoleBinding("admins", "access-manager", global, "alice@example.org", "dave@example.org")))

		// the RoleBinding of another caller
		require.NoError(t, st.Destroy(alice, auth.NewRoleBinding("access-managers").Metadata()))

		// bob has no access to lose anymore, and carol keeps hers through User.spec.role
		require.NoError(t, updateBinding(bob, st, newRoleBinding("admins", "reader", global, "bob@example.org")))
		require.NoError(t, st.Destroy(carol, auth.NewRoleBinding("admins").Metadata()))
	})

	t.Run("one of two RoleBindings of the caller", func(t *testing.T) {
		t.Parallel()

		st, alice, _, _ := setup(t,
			newRoleBinding("admins", "admin", global, "alice@example.org"),
			newRoleBinding("everyone", "access-manager", global, "*@example.org"),
		)

		require.NoError(t, st.Destroy(alice, auth.NewRoleBinding("admins").Metadata()))
		require.ErrorContains(t, st.Destroy(alice, auth.NewRoleBinding("everyone").Metadata()), ownAccess)
	})

	t.Run("the custom Role of the caller", func(t *testing.T) {
		t.Parallel()

		st, alice, bob, _ := setup(t,
			newRole("custom:access-admin", "read", "create", "update", "destroy"),
			newRole("custom:unused", "read", "create", "update", "destroy"),
			newRoleBinding("access-admins", "custom:access-admin", global, "alice@example.org"),
			newRoleBinding("admins", "admin", global, "bob@example.org"),
		)

		require.ErrorContains(t, st.Destroy(alice, auth.NewRole("custom:access-admin").Metadata()), ownAccess)
		require.ErrorContains(t, updateRole(alice, st, newRole("custom:access-admin", "read", "destroy")), ownAccess)

		// update alone is enough to give oneself any other access again
		require.NoError(t, updateRole(alice, st, newRole("custom:access-admin", "update")))

		// a Role which gives nothing to the caller, and a caller which has the access from another RoleBinding
		require.NoError(t, st.Destroy(alice, auth.NewRole("custom:unused").Metadata()))
		require.NoError(t, st.Destroy(bob, auth.NewRole("custom:access-admin").Metadata()))
	})

	t.Run("a controller", func(t *testing.T) {
		t.Parallel()

		st, alice, _, _ := setup(t, newRoleBinding("admins", "admin", global, "alice@example.org"))

		require.NoError(t, st.Destroy(actor.MarkContextAsInternalActor(alice), auth.NewRoleBinding("admins").Metadata()))
	})
}

// TestMachineSetScaleRequestValidation is not parallel: the steps after the table change the state the table relies on.
func TestMachineSetScaleRequestValidation(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	t.Cleanup(cancel)

	innerSt := state.WrapCore(inmem.NewState())
	st := validated.NewState(innerSt, validations.MachineSetScaleRequestValidationOptions(innerSt)...)

	autoscaled := omnires.NewMachineSet("cluster-a-workers")
	autoscaled.Metadata().Labels().Set(omnires.LabelCluster, "cluster-a")
	autoscaled.TypedSpec().Value.MachineAllocation = &specs.MachineSetSpec_MachineAllocation{
		Name:           "class",
		AllocationType: specs.MachineSetSpec_MachineAllocation_Auto,
		Autoscaling:    &specs.MachineSetSpec_MachineAllocation_Autoscaling{MinCount: 1, MaxCount: 3},
	}

	static := omnires.NewMachineSet("cluster-a-static")
	static.Metadata().Labels().Set(omnires.LabelCluster, "cluster-a")
	static.TypedSpec().Value.MachineAllocation = &specs.MachineSetSpec_MachineAllocation{Name: "class", MachineCount: 2}

	ownRequest := infra.NewMachineRequest("cluster-a-workers-abcdef")
	ownRequest.Metadata().Labels().Set(omnires.LabelMachineRequestSet, autoscaled.Metadata().ID())

	foreignRequest := infra.NewMachineRequest("cluster-b-workers-abcdef")
	foreignRequest.Metadata().Labels().Set(omnires.LabelMachineRequestSet, "cluster-b-workers")

	for _, res := range []resource.Resource{autoscaled, static, ownRequest, foreignRequest} {
		require.NoError(t, innerSt.Create(ctx, res))
	}

	newRequest := func(id, cluster string, target int32, deleteIDs ...string) *omnires.MachineSetScaleRequest {
		res := omnires.NewMachineSetScaleRequest(id)
		res.Metadata().Labels().Set(omnires.LabelCluster, cluster)
		res.Metadata().Labels().Set(omnires.LabelMachineSet, id)
		res.TypedSpec().Value.TargetCount = target
		res.TypedSpec().Value.DeleteRequestIds = deleteIDs

		return res
	}

	for _, tc := range []struct {
		res         *omnires.MachineSetScaleRequest
		name        string
		errContains string
	}{
		{name: "missing machine set", res: newRequest("cluster-a-missing", "cluster-a", 1), errContains: "doesn't exist"},
		{name: "not autoscaled", res: newRequest("cluster-a-static", "cluster-a", 1), errContains: "is not autoscaled"},
		{name: "another cluster", res: newRequest("cluster-a-workers", "cluster-b", 1), errContains: "belongs to cluster"},
		{name: "below min", res: newRequest("cluster-a-workers", "cluster-a", 0), errContains: "not within the autoscaling bounds"},
		{name: "above max", res: newRequest("cluster-a-workers", "cluster-a", 4), errContains: "not within the autoscaling bounds"},
		{name: "negative", res: newRequest("cluster-a-workers", "cluster-a", -1), errContains: "not within the autoscaling bounds"},
		{name: "foreign request", res: newRequest("cluster-a-workers", "cluster-a", 1, foreignRequest.Metadata().ID()), errContains: "doesn't belong"},
		{name: "missing request", res: newRequest("cluster-a-workers", "cluster-a", 1, "cluster-a-workers-gone"), errContains: "doesn't exist"},
		{
			name: "duplicate requests", errContains: "must be unique",
			res: newRequest("cluster-a-workers", "cluster-a", 1, ownRequest.Metadata().ID(), ownRequest.Metadata().ID()),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := st.Create(ctx, tc.res)
			require.True(t, validated.IsValidationError(err), "expected validation error, got %v", err)
			assert.ErrorContains(t, err, tc.errContains)
		})
	}

	res := newRequest("cluster-a-workers", "cluster-a", 2)
	require.NoError(t, st.Create(ctx, res))

	// the cluster autoscaler picks a request and scales down
	res.TypedSpec().Value.TargetCount = 1
	res.TypedSpec().Value.DeleteRequestIds = []string{ownRequest.Metadata().ID()}
	require.NoError(t, st.Update(ctx, res))

	// the picked request is gone, it can stay in the list
	require.NoError(t, innerSt.Destroy(ctx, ownRequest.Metadata()))

	current, err := safe.StateGetByID[*omnires.MachineSetScaleRequest](ctx, st, res.Metadata().ID())
	require.NoError(t, err)

	current.TypedSpec().Value.TargetCount = 2
	require.NoError(t, st.Update(ctx, current))

	// the labels can't be moved to another cluster
	current.Metadata().Labels().Set(omnires.LabelCluster, "cluster-b")

	err = st.Update(ctx, current)
	require.True(t, validated.IsValidationError(err), "expected validation error, got %v", err)

	// the bounds changed, an unchanged target which is out of them is kept
	current.Metadata().Labels().Set(omnires.LabelCluster, "cluster-a")

	_, err = safe.StateUpdateWithConflicts(ctx, innerSt, autoscaled.Metadata(), func(ms *omnires.MachineSet) error {
		ms.TypedSpec().Value.MachineAllocation.Autoscaling.MaxCount = 1

		return nil
	})
	require.NoError(t, err)

	current.TypedSpec().Value.DeleteRequestIds = nil
	require.NoError(t, st.Update(ctx, current))

	current.TypedSpec().Value.TargetCount = 3

	err = st.Update(ctx, current)
	require.True(t, validated.IsValidationError(err), "expected validation error, got %v", err)
}
