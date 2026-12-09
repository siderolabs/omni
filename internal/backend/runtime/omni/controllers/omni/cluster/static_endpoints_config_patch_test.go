// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package cluster_test

import (
	"context"
	"net/netip"
	"testing"
	"time"

	"github.com/cosi-project/runtime/pkg/resource/rtestutils"
	"github.com/cosi-project/runtime/pkg/safe"
	"github.com/siderolabs/gen/xslices"
	"github.com/siderolabs/talos/pkg/machinery/config/configloader"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/siderolabs/omni/client/api/omni/specs"
	"github.com/siderolabs/omni/client/pkg/omni/resources/omni"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/omni/cluster"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/testutils"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/testutils/rmock"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/testutils/rmock/options"
	"github.com/siderolabs/omni/internal/pkg/siderolink"
)

func TestStaticEndpointsConfigPatch(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	t.Cleanup(cancel)

	testutils.WithRuntime(ctx, t, testutils.TestOptions{},
		func(_ context.Context, tc testutils.TestContext) {
			require.NoError(t, tc.Runtime.RegisterQController(cluster.NewStaticEndpointsConfigPatchController()))
		},
		func(ctx context.Context, tc testutils.TestContext) {
			const clusterID = "static-endpoints"

			patchID := cluster.StaticEndpointsConfigPatchPrefix + clusterID

			setMachineStatus := func(id string, controlPlane bool, addresses ...string) {
				opts := []options.MockOption{
					options.WithID(id),
					options.LabelCluster(omni.NewCluster(clusterID)),
					options.Modify(func(res *omni.MachineStatus) error {
						res.TypedSpec().Value.Network = &specs.MachineStatusSpec_NetworkStatus{Addresses: addresses}

						return nil
					}),
				}

				if controlPlane {
					opts = append(opts, options.EmptyLabel(omni.LabelControlPlaneRole))
				}

				rmock.Mock[*omni.MachineStatus](ctx, t, tc.State, opts...)
			}

			addMachine := func(id string, controlPlane bool, addresses ...string) {
				clusterMachineStatus := omni.NewClusterMachineStatus(id)
				clusterMachineStatus.Metadata().Labels().Set(omni.LabelCluster, clusterID)

				if controlPlane {
					clusterMachineStatus.Metadata().Labels().Set(omni.LabelControlPlaneRole, "")
				}

				require.NoError(t, tc.State.Create(ctx, clusterMachineStatus))

				setMachineStatus(id, controlPlane, addresses...)
			}

			assertAddresses := func(expected ...string) {
				rtestutils.AssertResource(ctx, t, tc.State, patchID, func(res *omni.ConfigPatch, assertions *assert.Assertions) {
					_, systemPatch := res.Metadata().Labels().Get(omni.LabelSystemPatch)
					assertions.True(systemPatch)

					clusterLabel, _ := res.Metadata().Labels().Get(omni.LabelCluster)
					assertions.Equal(clusterID, clusterLabel)

					buffer, err := res.TypedSpec().Value.GetUncompressedData()
					require.NoError(t, err)

					defer buffer.Free()

					cfg, err := configloader.NewFromBytes(buffer.Data())
					require.NoError(t, err)

					if assertions.NotNil(cfg.StaticEndpointsConfig()) {
						assertions.Equal(expected, xslices.Map(cfg.StaticEndpointsConfig().Addresses(), netip.Addr.String))
					}
				})
			}

			clusterStatus := omni.NewClusterStatus(clusterID)
			clusterStatus.TypedSpec().Value.ConfigVersionContract = "1.15"
			require.NoError(t, tc.State.Create(ctx, clusterStatus))

			addMachine("cp-1", true, "10.5.0.3/24", "2001:db8::2/64")
			addMachine("cp-2", true, "10.5.0.2/24")
			addMachine("worker", false, "10.5.0.4/24")

			assertAddresses("10.5.0.2", "10.5.0.3", "2001:db8::2", siderolink.ListenHost)

			setMachineStatus("cp-2", true, "10.5.0.5/24")
			assertAddresses("10.5.0.3", "10.5.0.5", "2001:db8::2", siderolink.ListenHost)

			require.NoError(t, tc.State.Destroy(ctx, omni.NewClusterMachineStatus("cp-2").Metadata()))
			assertAddresses("10.5.0.3", "2001:db8::2", siderolink.ListenHost)

			// the contract never goes below 1.15 for a cluster, this only checks that the patch is removed below 1.15
			_, err := safe.StateUpdateWithConflicts(ctx, tc.State, clusterStatus.Metadata(), func(res *omni.ClusterStatus) error {
				res.TypedSpec().Value.ConfigVersionContract = "1.14"

				return nil
			})
			require.NoError(t, err)

			rtestutils.AssertNoResource[*omni.ConfigPatch](ctx, t, tc.State, patchID)
		},
	)
}
