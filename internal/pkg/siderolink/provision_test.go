// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package siderolink_test

import (
	"context"
	"fmt"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cosi-project/runtime/pkg/controller"
	"github.com/cosi-project/runtime/pkg/controller/generic/qtransform"
	"github.com/cosi-project/runtime/pkg/controller/runtime"
	"github.com/cosi-project/runtime/pkg/resource"
	"github.com/cosi-project/runtime/pkg/resource/rtestutils"
	"github.com/cosi-project/runtime/pkg/safe"
	"github.com/cosi-project/runtime/pkg/state"
	"github.com/cosi-project/runtime/pkg/state/impl/inmem"
	"github.com/google/uuid"
	pb "github.com/siderolabs/siderolink/api/siderolink"
	"github.com/siderolabs/siderolink/pkg/wgtunnel/wggrpc"
	"github.com/siderolabs/siderolink/pkg/wireguard"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest"
	"go.uber.org/zap/zaptest/observer"
	"golang.org/x/sync/errgroup"
	"golang.zx2c4.com/wireguard/wgctrl/wgtypes"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/siderolabs/omni/client/api/omni/specs"
	"github.com/siderolabs/omni/client/pkg/jointoken"
	"github.com/siderolabs/omni/client/pkg/omni/resources/infra"
	"github.com/siderolabs/omni/client/pkg/omni/resources/omni"
	siderolinkres "github.com/siderolabs/omni/client/pkg/omni/resources/siderolink"
	"github.com/siderolabs/omni/internal/backend/logging"
	omniruntime "github.com/siderolabs/omni/internal/backend/runtime/omni"
	omnictrl "github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/omni"
	"github.com/siderolabs/omni/internal/pkg/config"
	"github.com/siderolabs/omni/internal/pkg/siderolink"
)

type testPendingMachineStatusController = qtransform.QController[*siderolinkres.PendingMachine, *siderolinkres.PendingMachineStatus]

func newPendingMachineStatusController(installedCallback func(machine *siderolinkres.PendingMachine) bool) *testPendingMachineStatusController {
	return qtransform.NewQController(
		qtransform.Settings[*siderolinkres.PendingMachine, *siderolinkres.PendingMachineStatus]{
			Name: "PendingMachineStatusController",
			MapMetadataFunc: func(pendingMachine *siderolinkres.PendingMachine) *siderolinkres.PendingMachineStatus {
				return siderolinkres.NewPendingMachineStatus(pendingMachine.Metadata().ID())
			},
			UnmapMetadataFunc: func(pendingMachineStatus *siderolinkres.PendingMachineStatus) *siderolinkres.PendingMachine {
				return siderolinkres.NewPendingMachine(pendingMachineStatus.Metadata().ID(), nil)
			},
			TransformFunc: func(_ context.Context, _ controller.Reader, _ *zap.Logger, machine *siderolinkres.PendingMachine, status *siderolinkres.PendingMachineStatus) error {
				status.TypedSpec().Value.TalosInstalled = installedCallback(machine)

				return nil
			},
		},
		qtransform.WithConcurrency(32),
	)
}

//nolint:maintidx,gocognit
func TestProvision(t *testing.T) {
	t.Parallel()

	validFingerprint := uuid.NewString()

	validToken, e := jointoken.NewNodeUniqueToken(validFingerprint, "validToken").Encode()
	require.NoError(t, e)

	validFingerprintOnly, e := jointoken.NewNodeUniqueToken(validFingerprint, "randomized").Encode()
	require.NoError(t, e)

	invalidToken, e := jointoken.NewNodeUniqueToken(uuid.NewString(), "invalidToken").Encode()
	require.NoError(t, e)

	genKey := func() string {
		return genPublicKey(t)
	}

	setup := func(ctx context.Context, t *testing.T, mode config.SiderolinkServiceJoinTokensMode) (state.State, *siderolink.ProvisionHandler) {
		return provisionFixture(ctx, t, mode, validToken, &fakeWireguardHandler{peers: map[string]wgtypes.Peer{}}, func(*siderolinkres.PendingMachine) bool {
			return true
		})
	}

	t.Run("full flow", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithTimeout(t.Context(), time.Second*5)
		defer cancel()

		state, provisionHandler := setup(ctx, t, config.SiderolinkServiceJoinTokensModeStrict)

		request := &pb.ProvisionRequest{
			NodeUuid:      "machine-1",
			NodePublicKey: genKey(),
			TalosVersion:  new("v1.9.0"),
			JoinToken:     new(validToken),
		}

		response, err := provisionHandler.Provision(ctx, request)
		require.NoError(t, err)

		rtestutils.AssertResources(
			ctx, t, state, []string{request.NodePublicKey},
			func(r *siderolinkres.PendingMachine, assertion *assert.Assertions) {
				assertion.NotEmpty(r.TypedSpec().Value.NodeSubnet)
				assertion.Equal(r.TypedSpec().Value.NodePublicKey, request.NodePublicKey)
			},
		)

		require.NotEmpty(t, response.ServerAddress)
		require.NotEmpty(t, response.ServerPublicKey)
		require.NotEmpty(t, response.NodeAddressPrefix)

		request.NodeUniqueToken = new(validToken)

		response, err = provisionHandler.Provision(ctx, request)
		require.NoError(t, err)

		rtestutils.AssertResources(
			ctx, t, state, []string{request.NodeUuid},
			func(r *siderolinkres.Link, assertion *assert.Assertions) {
				assertion.NotEmpty(r.TypedSpec().Value.NodeSubnet)
				assertion.Equal(r.TypedSpec().Value.NodePublicKey, request.NodePublicKey)
			},
		)

		rtestutils.AssertResources(
			ctx, t, state, []string{request.NodeUuid},
			func(r *siderolinkres.NodeUniqueToken, assertion *assert.Assertions) {
				require.Equal(t, *request.NodeUniqueToken, r.TypedSpec().Value.Token)
			},
		)

		require.NotEmpty(t, response.ServerAddress)
		require.NotEmpty(t, response.ServerPublicKey)
		require.NotEmpty(t, response.NodeAddressPrefix)
	})

	for _, tt := range []struct {
		name       string
		token      string
		shouldFail bool
	}{
		{
			name:  "valid token",
			token: validToken,
		},
		{
			name:       "invalid token",
			token:      invalidToken,
			shouldFail: true,
		},
	} {
		t.Run(fmt.Sprintf("migration %s", tt.name), func(t *testing.T) {
			t.Parallel()

			ctx, cancel := context.WithTimeout(t.Context(), time.Second*5)
			defer cancel()

			state, provisionHandler := setup(ctx, t, config.SiderolinkServiceJoinTokensModeStrict)

			request := &pb.ProvisionRequest{
				NodeUuid:      fmt.Sprintf("machine-migration-%s", tt.name),
				NodePublicKey: genKey(),
				TalosVersion:  new("v1.9.0"),
				JoinToken:     new(tt.token),
			}

			link := siderolinkres.NewLink(request.NodeUuid, &specs.SiderolinkSpec{
				NodePublicKey: "",
				NodeSubnet:    "asdf",
			})

			require.NoError(t, state.Create(ctx, link))

			_, err := provisionHandler.Provision(ctx, request)
			if tt.shouldFail {
				require.Error(t, err)

				return
			}

			require.NoError(t, err)

			rtestutils.AssertResources(
				ctx, t, state, []string{request.NodePublicKey},
				func(r *siderolinkres.PendingMachine, assertion *assert.Assertions) {
					assertion.NotEmpty(r.TypedSpec().Value.NodeSubnet)
					assertion.Equal(r.TypedSpec().Value.NodePublicKey, request.NodePublicKey)
				},
			)

			request.NodeUniqueToken = &validToken

			_, err = provisionHandler.Provision(ctx, request)
			require.NoError(t, err)

			rtestutils.AssertResources(
				ctx, t, state, []string{request.NodeUuid},
				func(r *siderolinkres.Link, assertion *assert.Assertions) {
					assertion.Equal(r.TypedSpec().Value.NodePublicKey, request.NodePublicKey)
				},
			)
		})
	}

	t.Run("divergent pending machine does not rewrite the link address", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithTimeout(t.Context(), time.Second*5)
		defer cancel()

		state, provisionHandler := setup(ctx, t, config.SiderolinkServiceJoinTokensModeStrict)

		linkSubnet := "fdae:41e4:649b:9303::1:1/64"

		request := &pb.ProvisionRequest{
			NodeUuid:        "machine-divergent-pending",
			NodePublicKey:   genKey(),
			TalosVersion:    new("v1.9.0"),
			JoinToken:       new(validToken),
			NodeUniqueToken: &validToken,
		}

		link := siderolinkres.NewLink(request.NodeUuid, &specs.SiderolinkSpec{
			NodePublicKey: request.NodePublicKey,
			NodeSubnet:    linkSubnet,
		})

		require.NoError(t, state.Create(ctx, link))

		// a leftover pending machine for the same public key carrying a different
		// address must never overwrite the link's address on re-provision
		pendingMachine := siderolinkres.NewPendingMachine(request.NodePublicKey, &specs.SiderolinkSpec{
			NodePublicKey: request.NodePublicKey,
			NodeSubnet:    "fdae:41e4:649b:9303::2:2/64",
		})

		require.NoError(t, state.Create(ctx, pendingMachine))

		response, err := provisionHandler.Provision(ctx, request)
		require.NoError(t, err)

		require.Equal(t, linkSubnet, response.NodeAddressPrefix)

		rtestutils.AssertResources(
			ctx, t, state, []string{request.NodeUuid},
			func(r *siderolinkres.Link, assertion *assert.Assertions) {
				assertion.Equal(linkSubnet, r.TypedSpec().Value.NodeSubnet)
			},
		)
	})

	for _, mode := range []struct {
		name string
		mode config.SiderolinkServiceJoinTokensMode
	}{
		{
			name: "legacy",
			mode: config.SiderolinkServiceJoinTokensModeLegacyAllowed,
		},
		{
			name: "normal",
			mode: config.SiderolinkServiceJoinTokensModeStrict,
		},
	} {
		for _, tt := range []struct {
			request              *pb.ProvisionRequest
			linkSpec             *specs.SiderolinkSpec
			errcheck             func(t *testing.T, err error)
			nodeUniqueToken      string
			wipedNodeUniqueToken string
			name                 string
			talosNotInstalled    bool
		}{
			{
				name: "same fingerprint, valid join token, talos installed",
				request: &pb.ProvisionRequest{
					NodePublicKey:   genKey(),
					NodeUniqueToken: new(validFingerprintOnly),
					TalosVersion:    new("v1.6.0"),
					JoinToken:       new(validToken),
				},
				linkSpec:        &specs.SiderolinkSpec{},
				nodeUniqueToken: validToken,
				errcheck: func(t *testing.T, err error) {
					require.Error(t, err)
					require.Equal(t, codes.PermissionDenied, status.Code(err))
				},
			},
			{
				name: "same fingerprint, valid join token, talos installed, token wiped",
				request: &pb.ProvisionRequest{
					NodePublicKey:   genKey(),
					NodeUniqueToken: new(validFingerprintOnly),
					TalosVersion:    new("v1.6.0"),
					JoinToken:       new(validToken),
				},
				linkSpec:             &specs.SiderolinkSpec{},
				nodeUniqueToken:      validToken,
				wipedNodeUniqueToken: jointoken.HashNodeUniqueToken(validToken),
				errcheck: func(t *testing.T, err error) {
					require.NoError(t, err)
				},
			},
			{
				name: "same fingerprint, valid join token, talos installed, token wiped before the hash",
				request: &pb.ProvisionRequest{
					NodePublicKey:   genKey(),
					NodeUniqueToken: new(validFingerprintOnly),
					TalosVersion:    new("v1.6.0"),
					JoinToken:       new(validToken),
				},
				linkSpec:             &specs.SiderolinkSpec{},
				nodeUniqueToken:      validToken,
				wipedNodeUniqueToken: validToken,
				errcheck: func(t *testing.T, err error) {
					require.NoError(t, err)
				},
			},
			{
				name: "same fingerprint, valid join token, talos not installed",
				request: &pb.ProvisionRequest{
					NodePublicKey:   genKey(),
					NodeUniqueToken: new(validFingerprintOnly),
					TalosVersion:    new("v1.6.0"),
					JoinToken:       new(validToken),
				},
				talosNotInstalled: true,
				linkSpec:          &specs.SiderolinkSpec{},
				nodeUniqueToken:   validToken,
				errcheck: func(t *testing.T, err error) {
					require.NoError(t, err)
				},
			},
			{
				name: "sa %#vme fingerprint, in, provisionContext.requestNodeUniqueTokenvalid join token, talos not installed",
				request: &pb.ProvisionRequest{
					NodePublicKey:   genKey(),
					NodeUniqueToken: new(validFingerprintOnly),
					TalosVersion:    new("v1.6.0"),
				},
				talosNotInstalled: true,
				nodeUniqueToken:   validToken,
				errcheck: func(t *testing.T, err error) {
					require.Error(t, err)
					require.Equal(t, codes.PermissionDenied, status.Code(err))
				},
			},
			{
				name: "no join token, valid node token, has link",
				request: &pb.ProvisionRequest{
					NodePublicKey:   genKey(),
					NodeUniqueToken: new(validToken),
					TalosVersion:    new("v1.6.0"),
				},
				nodeUniqueToken: validToken,
				linkSpec:        &specs.SiderolinkSpec{},
				errcheck: func(t *testing.T, err error) {
					require.NoError(t, err)
				},
			},
			{
				name: "no join token, valid node token, no link",
				request: &pb.ProvisionRequest{
					NodePublicKey:   genKey(),
					NodeUniqueToken: new(validToken),
					TalosVersion:    new("v1.6.0"),
				},
				nodeUniqueToken: validToken,
				errcheck: func(t *testing.T, err error) {
					require.NoError(t, err)
				},
			},
			{
				name: "valid join token, invalid node token",
				request: &pb.ProvisionRequest{
					NodePublicKey:   genKey(),
					NodeUniqueToken: new(invalidToken),
					TalosVersion:    new("v1.9.0"),
					JoinToken:       new(validToken),
				},
				nodeUniqueToken: validToken,
				errcheck: func(t *testing.T, err error) {
					require.NoError(t, err)
				},
			},
			{
				name: "migration",
				request: &pb.ProvisionRequest{
					NodePublicKey: genKey(),
					TalosVersion:  new("v1.9.0"),
					JoinToken:     new(validToken),
				},
				linkSpec: &specs.SiderolinkSpec{},
				errcheck: func(t *testing.T, err error) {
					require.NoError(t, err)
				},
			},
			{
				name: "initial join",
				request: &pb.ProvisionRequest{
					NodePublicKey: genKey(),
					TalosVersion:  new("v1.9.0"),
					JoinToken:     new(validToken),
				},
				errcheck: func(t *testing.T, err error) {
					require.NoError(t, err)
				},
			},
			{
				name: "initial join, no valid token",
				request: &pb.ProvisionRequest{
					NodePublicKey: genKey(),
					TalosVersion:  new("v1.9.0"),
				},
				errcheck: func(t *testing.T, err error) {
					require.Equal(t, codes.PermissionDenied, status.Code(err))
				},
			},
			{
				name: "below 1.6",
				request: &pb.ProvisionRequest{
					NodePublicKey: genKey(),
					TalosVersion:  new("v1.4.0"),
					JoinToken:     &validToken,
				},
				errcheck: func(t *testing.T, err error) {
					if mode.mode == config.SiderolinkServiceJoinTokensModeStrict {
						require.Equal(t, codes.FailedPrecondition, status.Code(err))

						return
					}

					require.NoError(t, err)
				},
			},
			{
				name: "below 1.6, no token",
				request: &pb.ProvisionRequest{
					NodePublicKey: genKey(),
					TalosVersion:  new("v1.4.0"),
				},
				errcheck: func(t *testing.T, err error) {
					if mode.mode == config.SiderolinkServiceJoinTokensModeLegacyAllowed {
						require.Equal(t, codes.PermissionDenied, status.Code(err))

						return
					}

					require.Equal(t, codes.FailedPrecondition, status.Code(err))
				},
			},
		} {
			t.Run(fmt.Sprintf("access check, mode %s: %s", mode.name, tt.name), func(t *testing.T) {
				t.Parallel()

				ctx, cancel := context.WithTimeout(t.Context(), time.Second*5)
				defer cancel()

				state, provisionHandler := setup(ctx, t, mode.mode)

				machine := tt.name

				if tt.nodeUniqueToken != "" {
					nodeUniqueToken := siderolinkres.NewNodeUniqueToken(machine)

					nodeUniqueToken.TypedSpec().Value.Token = tt.nodeUniqueToken

					require.NoError(t, state.Create(ctx, nodeUniqueToken))
				}

				if tt.linkSpec != nil {
					link := siderolinkres.NewLink(machine, tt.linkSpec)
					if !tt.talosNotInstalled {
						link.Metadata().Annotations().Set(siderolinkres.ForceValidNodeUniqueToken, "")
					}

					require.NoError(t, state.Create(ctx, link))
				}

				if tt.wipedNodeUniqueToken != "" {
					machineStatus := infra.NewMachineStatus(machine)

					machineStatus.TypedSpec().Value.WipedNodeUniqueToken = tt.wipedNodeUniqueToken

					require.NoError(t, state.Create(ctx, machineStatus))
				}

				tt.request.NodeUuid = machine

				_, err := provisionHandler.Provision(ctx, tt.request)
				tt.errcheck(t, err)
			})
		}
	}

	t.Run("allow legacy join", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithTimeout(t.Context(), time.Second*5)
		defer cancel()

		state, provisionHandler := setup(ctx, t, config.SiderolinkServiceJoinTokensModeLegacyAllowed)

		request := &pb.ProvisionRequest{
			NodeUuid:      "machine-legacy",
			NodePublicKey: genKey(),
			TalosVersion:  new("v1.5.0"),
			JoinToken:     new(validToken),
		}

		link := siderolinkres.NewLink(request.NodeUuid, &specs.SiderolinkSpec{})

		require.NoError(t, state.Create(ctx, link))

		_, err := provisionHandler.Provision(ctx, request)
		require.NoError(t, err)

		rtestutils.AssertResources(
			ctx, t, state, []string{request.NodeUuid},
			func(r *siderolinkres.Link, assertion *assert.Assertions) {
				assertion.Equal(r.TypedSpec().Value.NodePublicKey, request.NodePublicKey)
			},
		)

		rtestutils.AssertNoResource[*siderolinkres.PendingMachine](ctx, t, state, request.NodePublicKey)
	})

	t.Run("restrict legacy join", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithTimeout(t.Context(), time.Second*5)
		defer cancel()

		state, provisionHandler := setup(ctx, t, config.SiderolinkServiceJoinTokensModeLegacyAllowed)

		request := &pb.ProvisionRequest{
			NodeUuid:      "machine-legacy",
			NodePublicKey: genKey(),
			TalosVersion:  new("v1.5.0"),
			JoinToken:     new(validToken),
		}

		link := siderolinkres.NewLink(request.NodeUuid, &specs.SiderolinkSpec{})

		nodeUniqueToken := siderolinkres.NewNodeUniqueToken(request.NodeUuid)
		nodeUniqueToken.TypedSpec().Value.Token = validToken

		require.NoError(t, state.Create(ctx, link))
		require.NoError(t, state.Create(ctx, nodeUniqueToken))

		_, err := provisionHandler.Provision(ctx, request)
		require.Error(t, err)
		require.EqualValues(t, codes.PermissionDenied, status.Code(err))
	})

	t.Run("UUID conflict", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithTimeout(t.Context(), time.Second*5)
		defer cancel()

		state, provisionHandler := setup(ctx, t, config.SiderolinkServiceJoinTokensModeStrict)

		uniqueToken, err := jointoken.NewNodeUniqueToken(uuid.NewString(), uuid.NewString()).Encode()
		require.NoError(t, err)

		request := &pb.ProvisionRequest{
			NodeUuid:        "so-duplicate",
			NodePublicKey:   genKey(),
			TalosVersion:    new("v1.9.4"),
			JoinToken:       new(validToken),
			NodeUniqueToken: new(uniqueToken),
		}

		linkResponse, err := provisionHandler.Provision(ctx, request)
		require.NoError(t, err)

		uniqueToken, err = jointoken.NewNodeUniqueToken(uuid.NewString(), uuid.NewString()).Encode()
		require.NoError(t, err)

		request2 := &pb.ProvisionRequest{
			NodeUuid:        "so-duplicate",
			NodePublicKey:   genKey(),
			TalosVersion:    new("v1.9.4"),
			JoinToken:       new(validToken),
			NodeUniqueToken: new(uniqueToken),
		}

		conflictResponse, err := provisionHandler.Provision(ctx, request2)
		require.NoError(t, err)

		// the conflicting machine must get its own address: sharing the live link's address would
		// put two Wireguard peers on one /128 and take the address away from the connected machine
		require.NotEqual(t, linkResponse.NodeAddressPrefix, conflictResponse.NodeAddressPrefix)

		rtestutils.AssertResources(
			ctx, t, state, []string{request.NodeUuid},
			func(r *siderolinkres.Link, assertion *assert.Assertions) {
				assertion.Equal(r.TypedSpec().Value.NodePublicKey, request.NodePublicKey)
				assertion.Equal(linkResponse.NodeAddressPrefix, r.TypedSpec().Value.NodeSubnet)
			},
		)

		rtestutils.AssertNoResource[*siderolinkres.PendingMachine](ctx, t, state, request.NodePublicKey)
		rtestutils.AssertResource(ctx, t, state, request2.NodePublicKey, func(r *siderolinkres.PendingMachine, assertion *assert.Assertions) {
			_, conflict := r.Metadata().Annotations().Get(siderolinkres.PendingMachineUUIDConflict)

			assertion.True(conflict)
			assertion.NotEqual(linkResponse.NodeAddressPrefix, r.TypedSpec().Value.NodeSubnet)
		})

		// the conflicting machine re-provisions until it is given a new UUID: its address must be
		// stable across those retries, otherwise its peer is torn down and re-created every time
		conflictResponse2, err := provisionHandler.Provision(ctx, request2)
		require.NoError(t, err)
		require.Equal(t, conflictResponse.NodeAddressPrefix, conflictResponse2.NodeAddressPrefix)
	})

	t.Run("v1 default token", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithTimeout(t.Context(), time.Second*5)
		defer cancel()

		state, provisionHandler := setup(ctx, t, config.SiderolinkServiceJoinTokensModeStrict)

		// the machine request exists, but the token names no infra provider
		machineRequest := infra.NewMachineRequest("hi")
		machineRequest.Metadata().Labels().Set(omni.LabelInfraProviderID, "test")

		require.NoError(t, state.Create(ctx, machineRequest))

		token, err := jointoken.NewWithExtraData(validToken, jointoken.Version1, map[string]string{
			omni.LabelMachineRequest: "hi",
		})

		require.NoError(t, err)

		encoded, err := token.Encode()
		require.NoError(t, err)

		uniqueToken, err := jointoken.NewNodeUniqueToken("fingerprint", "so-unique").Encode()
		require.NoError(t, err)

		request := &pb.ProvisionRequest{
			NodeUuid:        "machine-from-provider",
			NodePublicKey:   genKey(),
			TalosVersion:    new("v1.9.4"),
			JoinToken:       &encoded,
			NodeUniqueToken: new(uniqueToken),
		}

		_, err = provisionHandler.Provision(ctx, request)
		require.NoError(t, err)

		rtestutils.AssertResources(
			ctx, t, state, []string{request.NodeUuid},
			func(r *siderolinkres.Link, assertion *assert.Assertions) {
				assertion.Equal(r.TypedSpec().Value.NodePublicKey, request.NodePublicKey)

				// a token which names no infra provider cannot bind the machine to a machine request
				_, ok := r.Metadata().Labels().Get(omni.LabelMachineRequest)
				assertion.False(ok)
			},
		)

		rtestutils.AssertNoResource[*siderolinkres.PendingMachine](ctx, t, state, request.NodePublicKey)
	})

	t.Run("provider unique token", func(t *testing.T) {
		t.Parallel()

		providerID := "test"

		ctx, cancel := context.WithTimeout(t.Context(), time.Second*5)
		defer cancel()

		state, provisionHandler := setup(ctx, t, config.SiderolinkServiceJoinTokensModeStrict)

		require.NoError(t, state.Create(ctx, infra.NewProvider(providerID)))

		var providerUniqueToken string

		rtestutils.AssertResources(ctx, t, state, []string{providerID}, func(cfg *siderolinkres.ProviderJoinConfig, assert *assert.Assertions) {
			assert.NotEmpty(cfg.TypedSpec().Value.JoinToken)

			providerUniqueToken = cfg.TypedSpec().Value.JoinToken
		})

		// a machine request of the provider, and one of another provider
		for requestID, requestProviderID := range map[string]string{"own-request": providerID, "request-of-another": "another"} {
			machineRequest := infra.NewMachineRequest(requestID)
			machineRequest.Metadata().Labels().Set(omni.LabelInfraProviderID, requestProviderID)

			require.NoError(t, state.Create(ctx, machineRequest))
		}

		publicKeys := map[string]string{}

		provision := func(machineUUID, machineRequestID string) {
			token, err := jointoken.NewWithExtraData(providerUniqueToken, jointoken.Version2, map[string]string{
				omni.LabelInfraProviderID: providerID,
				omni.LabelMachineRequest:  machineRequestID,
			})

			require.NoError(t, err)

			encoded, err := token.Encode()
			require.NoError(t, err)

			uniqueToken, err := jointoken.NewNodeUniqueToken("fingerprint", "so-unique-"+machineUUID).Encode()
			require.NoError(t, err)

			publicKeys[machineUUID] = genKey()

			_, err = provisionHandler.Provision(ctx, &pb.ProvisionRequest{
				NodeUuid:        machineUUID,
				NodePublicKey:   publicKeys[machineUUID],
				TalosVersion:    new("v1.9.4"),
				JoinToken:       &encoded,
				NodeUniqueToken: new(uniqueToken),
			})
			require.NoError(t, err)
		}

		provision("machine-from-provider", "own-request")
		provision("machine-with-request-of-another", "request-of-another")

		rtestutils.AssertResources(
			ctx, t, state, []string{"machine-from-provider", "machine-with-request-of-another"},
			func(r *siderolinkres.Link, assertion *assert.Assertions) {
				assertion.Equal(publicKeys[r.Metadata().ID()], r.TypedSpec().Value.NodePublicKey)

				providerID, ok := r.Metadata().Labels().Get(omni.LabelInfraProviderID)
				assertion.True(ok)
				assertion.Equal("test", providerID)

				// the machine is bound to the machine request in its token only when that request is of the same infra provider
				requestID, bound := r.Metadata().Labels().Get(omni.LabelMachineRequest)
				assertion.Equal(r.Metadata().ID() == "machine-from-provider", bound)

				if bound {
					assertion.Equal("own-request", requestID)
				}
			},
		)

		for _, publicKey := range publicKeys {
			rtestutils.AssertNoResource[*siderolinkres.PendingMachine](ctx, t, state, publicKey)
		}
	})

	t.Run("provider unique token invalid", func(t *testing.T) {
		t.Parallel()

		providerID := "test"

		ctx, cancel := context.WithTimeout(t.Context(), time.Second*5)
		defer cancel()

		state, provisionHandler := setup(ctx, t, config.SiderolinkServiceJoinTokensModeStrict)

		require.NoError(t, state.Create(ctx, infra.NewProvider(providerID)))

		rtestutils.AssertResources(ctx, t, state, []string{providerID}, func(cfg *siderolinkres.ProviderJoinConfig, assert *assert.Assertions) {
			assert.NotEmpty(cfg.TypedSpec().Value.JoinToken)
		})

		token, err := jointoken.NewWithExtraData("meow", jointoken.Version2, map[string]string{
			omni.LabelInfraProviderID: providerID,
		})

		require.NoError(t, err)

		encoded, err := token.Encode()
		require.NoError(t, err)

		uniqueToken, err := jointoken.NewNodeUniqueToken("fingerprint", "so-unique").Encode()
		require.NoError(t, err)

		request := &pb.ProvisionRequest{
			NodeUuid:        "machine-from-provider",
			NodePublicKey:   genKey(),
			TalosVersion:    new("v1.9.4"),
			JoinToken:       &encoded,
			NodeUniqueToken: new(uniqueToken),
		}

		_, err = provisionHandler.Provision(ctx, request)
		require.Equal(t, codes.PermissionDenied, status.Code(err))

		token, err = jointoken.NewWithExtraData(validToken, jointoken.Version2, map[string]string{
			omni.LabelInfraProviderID: "nonexistent",
		})

		require.NoError(t, err)

		encoded, err = token.Encode()
		require.NoError(t, err)

		request = &pb.ProvisionRequest{
			NodeUuid:        "machine-from-provider",
			NodePublicKey:   genKey(),
			TalosVersion:    new("v1.9.4"),
			JoinToken:       &encoded,
			NodeUniqueToken: new(uniqueToken),
		}

		_, err = provisionHandler.Provision(ctx, request)
		require.Equal(t, codes.PermissionDenied, status.Code(err))
	})

	t.Run("registration limit blocks new machines", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithTimeout(t.Context(), time.Second*5)
		t.Cleanup(cancel)

		st, _ := setup(ctx, t, config.SiderolinkServiceJoinTokensModeStrict)

		// Override the handler with one that has a limit of 2.
		provisionHandler := siderolink.NewProvisionHandler(zaptest.NewLogger(t), st, config.SiderolinkServiceJoinTokensModeStrict, false, 2, false)

		// Create 2 links to reach the limit.
		for _, id := range []string{"m1", "m2"} {
			require.NoError(t, st.Create(ctx, siderolinkres.NewLink(id, &specs.SiderolinkSpec{})))
		}

		uniqueToken, tokenErr := jointoken.NewNodeUniqueToken(uuid.NewString(), uuid.NewString()).Encode()
		require.NoError(t, tokenErr)

		_, err := provisionHandler.Provision(ctx, &pb.ProvisionRequest{
			NodeUuid:        "m3",
			NodePublicKey:   genKey(),
			TalosVersion:    new("v1.9.0"),
			JoinToken:       new(validToken),
			NodeUniqueToken: new(uniqueToken),
		})
		require.Error(t, err)
		require.Equal(t, codes.ResourceExhausted, status.Code(err))
		require.Contains(t, err.Error(), "2/2 machines registered")
	})

	t.Run("registration limit allows when under", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithTimeout(t.Context(), time.Second*5)
		t.Cleanup(cancel)

		st, _ := setup(ctx, t, config.SiderolinkServiceJoinTokensModeStrict)

		provisionHandler := siderolink.NewProvisionHandler(zaptest.NewLogger(t), st, config.SiderolinkServiceJoinTokensModeStrict, false, 5, false)

		require.NoError(t, st.Create(ctx, siderolinkres.NewLink("m1", &specs.SiderolinkSpec{})))

		uniqueToken, tokenErr := jointoken.NewNodeUniqueToken(uuid.NewString(), uuid.NewString()).Encode()
		require.NoError(t, tokenErr)

		_, err := provisionHandler.Provision(ctx, &pb.ProvisionRequest{
			NodeUuid:        "m2",
			NodePublicKey:   genKey(),
			TalosVersion:    new("v1.9.0"),
			JoinToken:       new(validToken),
			NodeUniqueToken: new(uniqueToken),
		})
		require.NoError(t, err)
	})

	t.Run("registration limit unlimited when zero", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithTimeout(t.Context(), time.Second*5)
		t.Cleanup(cancel)

		st, _ := setup(ctx, t, config.SiderolinkServiceJoinTokensModeStrict)

		provisionHandler := siderolink.NewProvisionHandler(zaptest.NewLogger(t), st, config.SiderolinkServiceJoinTokensModeStrict, false, 0, false)

		for _, id := range []string{"m1", "m2", "m3"} {
			require.NoError(t, st.Create(ctx, siderolinkres.NewLink(id, &specs.SiderolinkSpec{})))
		}

		uniqueToken, tokenErr := jointoken.NewNodeUniqueToken(uuid.NewString(), uuid.NewString()).Encode()
		require.NoError(t, tokenErr)

		_, err := provisionHandler.Provision(ctx, &pb.ProvisionRequest{
			NodeUuid:        "m4",
			NodePublicKey:   genKey(),
			TalosVersion:    new("v1.9.0"),
			JoinToken:       new(validToken),
			NodeUniqueToken: new(uniqueToken),
		})
		require.NoError(t, err)
	})

	t.Run("all provision logs have the machine id", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithTimeout(t.Context(), time.Second*5)
		t.Cleanup(cancel)

		st, _ := setup(ctx, t, config.SiderolinkServiceJoinTokensModeStrict)

		observedCore, observedLogs := observer.New(zapcore.DebugLevel)

		provisionHandler := siderolink.NewProvisionHandler(zap.New(observedCore), st, config.SiderolinkServiceJoinTokensModeStrict, false, 0, false)

		uniqueToken, tokenErr := jointoken.NewNodeUniqueToken(uuid.NewString(), uuid.NewString()).Encode()
		require.NoError(t, tokenErr)

		// rejected join: the warning about the join token should still be attributed to the machine
		_, err := provisionHandler.Provision(ctx, &pb.ProvisionRequest{
			NodeUuid:        "rejected-machine",
			NodePublicKey:   genKey(),
			TalosVersion:    new("v1.9.0"),
			JoinToken:       new("not-a-valid-token"),
			NodeUniqueToken: new(uniqueToken),
		})
		require.Equal(t, codes.PermissionDenied, status.Code(err))

		// successful join
		_, err = provisionHandler.Provision(ctx, &pb.ProvisionRequest{
			NodeUuid:        "accepted-machine",
			NodePublicKey:   genKey(),
			TalosVersion:    new("v1.9.0"),
			JoinToken:       new(validToken),
			NodeUniqueToken: new(uniqueToken),
		})
		require.NoError(t, err)

		entries := observedLogs.All()

		require.NotEmpty(t, entries)

		for _, entry := range entries {
			machine, ok := entry.ContextMap()["machine"]

			assert.True(t, ok, "log entry %q has no machine id", entry.Message)
			assert.NotEmpty(t, machine, "log entry %q has an empty machine id", entry.Message)
		}

		assert.NotEmpty(t, observedLogs.FilterField(zap.String("machine", "rejected-machine")).All())
		assert.NotEmpty(t, observedLogs.FilterField(zap.String("machine", "accepted-machine")).All())
	})
}

func genPublicKey(t *testing.T) string {
	t.Helper()

	privateKey, err := wgtypes.GeneratePrivateKey()
	require.NoError(t, err)

	return privateKey.PublicKey().String()
}

// provisionFixture wires the state, the controller runtime and a provision handler the way the
// backend does: both LinkStatus controllers share a single peers pool, so a Link and a
// PendingMachine can hand a device peer over to each other.
func provisionFixture(
	ctx context.Context,
	t *testing.T,
	mode config.SiderolinkServiceJoinTokensMode,
	joinToken string,
	device siderolink.WireguardHandler,
	talosInstalled func(machine *siderolinkres.PendingMachine) bool,
) (state.State, *siderolink.ProvisionHandler) {
	t.Helper()

	st := state.WrapCore(inmem.NewState())
	logger := zaptest.NewLogger(t)

	ctx, cancel := context.WithCancel(ctx)

	rt, err := runtime.NewRuntime(st, logging.IncreaseLevel(logger, zap.InfoLevel), omniruntime.RuntimeCacheOptions()...)
	require.NoError(t, err)

	peers := siderolink.NewPeersPool(logger, device)

	require.NoError(t, rt.RegisterQController(omnictrl.NewLinkStatusController[*siderolinkres.PendingMachine](peers, false)))
	require.NoError(t, rt.RegisterQController(omnictrl.NewLinkStatusController[*siderolinkres.Link](peers, false)))
	require.NoError(t, rt.RegisterQController(omnictrl.NewProviderJoinConfigController()))
	require.NoError(t, rt.RegisterQController(newPendingMachineStatusController(talosInstalled)))

	siderolinkAPIconfig := siderolinkres.NewAPIConfig()
	siderolinkAPIconfig.TypedSpec().Value.EventsPort = 8081
	siderolinkAPIconfig.TypedSpec().Value.LogsPort = 8082
	siderolinkAPIconfig.TypedSpec().Value.MachineApiAdvertisedUrl = "grpc://127.0.0.1:8090"

	require.NoError(t, st.Create(ctx, siderolinkAPIconfig))

	var eg errgroup.Group

	eg.Go(func() error {
		return rt.Run(ctx)
	})

	t.Cleanup(func() {
		cancel()

		require.NoError(t, eg.Wait())
	})

	provisionHandler := siderolink.NewProvisionHandler(logger, st, mode, false, 0, false)

	cfg := siderolinkres.NewConfig()
	cfg.TypedSpec().Value.ServerAddress = "127.0.0.1"
	cfg.TypedSpec().Value.PublicKey = genPublicKey(t)
	cfg.TypedSpec().Value.InitialJoinToken = joinToken
	cfg.TypedSpec().Value.Subnet = wireguard.NetworkPrefix("").String()
	cfg.TypedSpec().Value.PresharedKeySeed = genPublicKey(t)

	require.NoError(t, st.Create(ctx, cfg))

	tokenRes := siderolinkres.NewJoinToken(joinToken)
	tokenRes.TypedSpec().Value.Name = "default"

	require.NoError(t, st.Create(ctx, tokenRes))

	tokenStatusRes := siderolinkres.NewJoinTokenStatus(joinToken)
	tokenStatusRes.TypedSpec().Value.Name = "default"
	tokenStatusRes.TypedSpec().Value.IsDefault = true
	tokenStatusRes.TypedSpec().Value.State = specs.JoinTokenStatusSpec_ACTIVE
	tokenStatusRes.Metadata().Labels().Set(siderolinkres.LabelJoinTokenFingerprint, jointoken.Fingerprint(joinToken))

	require.NoError(t, st.Create(ctx, tokenStatusRes))

	defaultToken := siderolinkres.NewDefaultJoinToken()
	defaultToken.TypedSpec().Value.TokenId = joinToken

	require.NoError(t, st.Create(ctx, defaultToken))

	return st, provisionHandler
}

// testDeviceHandler models the Wireguard device closely enough for the peer lifecycle tests.
//
// Peers are identified by public key alone: an add upserts the peer and a removal deletes it
// wholesale. On top of that it models the allowed-IPs trie, where each node address is owned by
// exactly one peer -- configuring a peer for an address another peer already holds moves the
// address and leaves the previous owner with no allowed IPs, and therefore unreachable. It also
// drives wggrpc.AllowedPeers the same way the manager's peer handler does.
//
// Unlike fakeWireguardHandler it requires every spec to carry a parseable node address.
type testDeviceHandler struct {
	peers     map[string]*specs.SiderolinkSpec
	ownerOf   map[netip.Addr]string
	addrOf    map[string]netip.Addr
	allowed   *wggrpc.AllowedPeers
	log       []string
	evictions []string
	mu        sync.Mutex
}

func newTestDeviceHandler() *testDeviceHandler {
	return &testDeviceHandler{
		peers:   map[string]*specs.SiderolinkSpec{},
		ownerOf: map[netip.Addr]string{},
		addrOf:  map[string]netip.Addr{},
		allowed: wggrpc.NewAllowedPeers(),
	}
}

func (h *testDeviceHandler) SetupDevice(wireguard.DeviceConfig) error { return nil }

func (h *testDeviceHandler) Shutdown() error { return nil }

func (h *testDeviceHandler) Run(ctx context.Context, _ *zap.Logger) error {
	<-ctx.Done()

	return nil
}

func (h *testDeviceHandler) Peers() ([]wgtypes.Peer, error) { return nil, nil }

func (h *testDeviceHandler) PeerEvent(_ context.Context, spec *specs.SiderolinkSpec, _ wgtypes.Key, deleted bool) error {
	pubKey, err := wgtypes.ParseKey(spec.NodePublicKey)
	if err != nil {
		return err
	}

	prefix, err := netip.ParsePrefix(spec.NodeSubnet)
	if err != nil {
		return err
	}

	addr := prefix.Addr()

	h.mu.Lock()
	defer h.mu.Unlock()

	if deleted {
		delete(h.peers, spec.NodePublicKey)
		h.allowed.RemoveToken(pubKey)

		if h.ownerOf[addr] == spec.NodePublicKey {
			delete(h.ownerOf, addr)
		}

		delete(h.addrOf, spec.NodePublicKey)

		h.log = append(h.log, "remove "+spec.NodePublicKey+" ")

		return nil
	}

	h.peers[spec.NodePublicKey] = spec

	// ReplaceAllowedIPs on a /128 that another peer already holds moves it: the previous owner is
	// left with no allowed IPs at all.
	if prev, ok := h.ownerOf[addr]; ok && prev != spec.NodePublicKey {
		delete(h.addrOf, prev)

		h.evictions = append(h.evictions, fmt.Sprintf("%s lost %s to %s", prev, addr, spec.NodePublicKey))
	}

	h.ownerOf[addr] = spec.NodePublicKey
	h.addrOf[spec.NodePublicKey] = addr

	if spec.VirtualAddrport != "" {
		addrPort, parseErr := netip.ParseAddrPort(spec.VirtualAddrport)
		if parseErr != nil {
			return parseErr
		}

		h.allowed.AddToken(pubKey, addrPort.Addr().String())
	} else {
		h.allowed.RemoveToken(pubKey)
	}

	h.log = append(h.log, "add "+spec.NodePublicKey+" va="+spec.VirtualAddrport)

	return nil
}

func (h *testDeviceHandler) hasPeer(pubKey string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()

	_, ok := h.peers[pubKey]

	return ok
}

// owner returns the public key that currently owns the address, or "" if nobody does.
func (h *testDeviceHandler) owner(addr netip.Addr) string {
	h.mu.Lock()
	defer h.mu.Unlock()

	return h.ownerOf[addr]
}

// address returns the address the peer currently has an allowed-IP for.
func (h *testDeviceHandler) address(pubKey string) (netip.Addr, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()

	addr, ok := h.addrOf[pubKey]

	return addr, ok
}

func (h *testDeviceHandler) evictionLog() []string {
	h.mu.Lock()
	defer h.mu.Unlock()

	return append([]string(nil), h.evictions...)
}

func (h *testDeviceHandler) eventLog() []string {
	h.mu.Lock()
	defer h.mu.Unlock()

	return append([]string(nil), h.log...)
}

// countEvents counts device events of the given kind ("add" or "remove") for the given public key.
func (h *testDeviceHandler) countEvents(kind, pubKey string) int {
	h.mu.Lock()
	defer h.mu.Unlock()

	count := 0

	for _, line := range h.log {
		if strings.HasPrefix(line, kind+" "+pubKey+" ") {
			count++
		}
	}

	return count
}

func tokenOf(t *testing.T, virtualAddrPort string) string {
	t.Helper()

	addrPort, err := netip.ParseAddrPort(virtualAddrPort)
	require.NoError(t, err)

	return addrPort.Addr().String()
}

func retryDestroy(ctx context.Context, st state.State, md *resource.Metadata) error {
	for {
		err := st.Destroy(ctx, md)
		if err == nil || state.IsNotFoundError(err) {
			return nil
		}

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// Regression test for the WireGuard-over-gRPC pending-to-link handoff.
//
// The pending machine and the link it hands off to share a public key, and the WireGuard device
// tracks peers by that key alone. The test drives the full handoff with
// the real controllers and asserts that the peer survives the cleanup.
func TestGrpcTunnelPendingHandoffKeepsLinkPeer(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()

	validFingerprint := uuid.NewString()

	validToken, err := jointoken.NewNodeUniqueToken(validFingerprint, "validToken").Encode()
	require.NoError(t, err)

	device := newTestDeviceHandler()

	t.Cleanup(func() {
		t.Logf("device event log:\n%s", strings.Join(device.eventLog(), "\n"))
	})

	st, provisionHandler := provisionFixture(ctx, t, config.SiderolinkServiceJoinTokensModeStrict, validToken, device, func(*siderolinkres.PendingMachine) bool {
		return true
	})

	nodeUUID := "tunnel-handoff-machine"
	pubKey := genPublicKey(t)

	// Step 1: the machine boots from tunnel-mode boot media and provisions with
	// no node unique token yet. This creates a PendingMachine and installs its
	// peer with a fresh virtual address-port.
	resp1, err := provisionHandler.Provision(ctx, &pb.ProvisionRequest{
		NodeUuid:          nodeUUID,
		NodePublicKey:     pubKey,
		TalosVersion:      new("v1.9.0"),
		JoinToken:         new(validToken),
		WireguardOverGrpc: new(true),
	})
	require.NoError(t, err)

	pendingVA := resp1.GrpcPeerAddrPort
	require.NotEmpty(t, pendingVA)

	require.True(t, device.hasPeer(pubKey), "the pending machine's device peer must exist after the first provision")
	require.True(t, device.allowed.CheckToken(tokenOf(t, pendingVA)), "the pending tunnel token must be allowed")

	// Step 2: the unique token is delivered to the machine and it re-provisions
	// carrying it. This creates the Link: same public key, inherited node
	// subnet, and the same virtual address-port.
	resp2, err := provisionHandler.Provision(ctx, &pb.ProvisionRequest{
		NodeUuid:          nodeUUID,
		NodePublicKey:     pubKey,
		TalosVersion:      new("v1.9.0"),
		JoinToken:         new(validToken),
		NodeUniqueToken:   new(validToken),
		WireguardOverGrpc: new(true),
	})
	require.NoError(t, err)

	linkVA := resp2.GrpcPeerAddrPort
	assert.Equal(t, pendingVA, linkVA, "the link must get the same virtual address-port")
	require.Equal(t, resp1.NodeAddressPrefix, resp2.NodeAddressPrefix, "the link must have inherited the pending machine's node address")

	// Wait for the link's LinkStatus: at that point the link's peer reference is registered.
	linkStatusID := siderolinkres.NewLinkStatus(siderolinkres.NewLink(nodeUUID, nil)).Metadata().ID()
	rtestutils.AssertResources(
		ctx, t, st, []resource.ID{linkStatusID},
		func(r *siderolinkres.LinkStatus, assertion *assert.Assertions) {
			assertion.Equal(linkVA, r.TypedSpec().Value.VirtualAddrport)
		},
	)

	require.True(t, device.hasPeer(pubKey))
	require.True(t, device.allowed.CheckToken(tokenOf(t, linkVA)), "the link tunnel token must be allowed")

	// Step 3: the pending machine's grace period expires and the provision
	// handler cleans it up, exactly like removePendingMachine does: teardown,
	// wait for the finalizers, destroy.
	pendingMD := siderolinkres.NewPendingMachine(pubKey, nil).Metadata()

	_, err = st.Teardown(ctx, pendingMD)
	require.NoError(t, err)

	require.NoError(t, retryDestroy(ctx, st, pendingMD))

	// The pending machine's LinkStatus is gone: its peer reference was dropped.
	pendingLinkStatusID := siderolinkres.NewLinkStatus(siderolinkres.NewPendingMachine(pubKey, nil)).Metadata().ID()
	rtestutils.AssertNoResource[*siderolinkres.LinkStatus](ctx, t, st, pendingLinkStatusID)

	// The link is untouched, and so are its device peer and tunnel token.
	rtestutils.AssertResources(
		ctx, t, st, []resource.ID{linkStatusID},
		func(r *siderolinkres.LinkStatus, assertion *assert.Assertions) {
			assertion.Equal(linkVA, r.TypedSpec().Value.VirtualAddrport)
		},
	)

	assert.True(t, device.hasPeer(pubKey), "the live link's device peer must survive the pending machine cleanup")
	assert.True(t, device.allowed.CheckToken(tokenOf(t, linkVA)), "the link's tunnel token must stay allowed")

	// Step 4: a later re-provision with the same key: the peer is not torn down and re-created.
	resp3, err := provisionHandler.Provision(ctx, &pb.ProvisionRequest{
		NodeUuid:          nodeUUID,
		NodePublicKey:     pubKey,
		TalosVersion:      new("v1.9.0"),
		JoinToken:         new(validToken),
		NodeUniqueToken:   new(validToken),
		WireguardOverGrpc: new(true),
	})
	require.NoError(t, err)

	assert.NotEqual(t, linkVA, resp3.GrpcPeerAddrPort, "the link must get a fresh virtual address-port")

	linkVA = resp3.GrpcPeerAddrPort

	// Wait for the link's LinkStatus: at that point the link's peer reference is registered.
	rtestutils.AssertResources(
		ctx, t, st, []resource.ID{linkStatusID},
		func(r *siderolinkres.LinkStatus, assertion *assert.Assertions) {
			assertion.Equal(linkVA, r.TypedSpec().Value.VirtualAddrport)
		},
	)

	assert.True(t, device.hasPeer(pubKey))
	assert.True(t, device.allowed.CheckToken(tokenOf(t, linkVA)))

	// Across handoff, cleanup, and same-key re-provision the device must have
	// seen exactly ONE add and NO removal for the key: the peer is never torn
	// down and re-created. The settle delay lets any in-flight reconcile land
	// before the negative assertion.
	time.Sleep(250 * time.Millisecond)

	assert.GreaterOrEqual(t, device.countEvents("add", pubKey), 1, "one ore more device adds for the key through handoff, cleanup and re-provision")
	assert.Zero(t, device.countEvents("remove", pubKey), "no device removal for the key through handoff, cleanup and re-provision")

	// Step 5: the machine reboots. Talos generates a fresh WireGuard key on
	// every boot, so the re-provision carries a new key: it must get a fresh
	// virtual address-port, the peer must be re-created under the new key, the
	// old token revoked and the new one allowed.
	rotatedKey := genPublicKey(t)

	resp4, err := provisionHandler.Provision(ctx, &pb.ProvisionRequest{
		NodeUuid:          nodeUUID,
		NodePublicKey:     rotatedKey,
		TalosVersion:      new("v1.9.0"),
		JoinToken:         new(validToken),
		NodeUniqueToken:   new(validToken),
		WireguardOverGrpc: new(true),
	})
	require.NoError(t, err)

	rotatedVA := resp4.GrpcPeerAddrPort
	require.NotEmpty(t, rotatedVA)
	require.NotEqual(t, linkVA, rotatedVA, "a key rotation must produce a fresh virtual address-port")

	rtestutils.AssertResources(
		ctx, t, st, []resource.ID{linkStatusID},
		func(r *siderolinkres.LinkStatus, assertion *assert.Assertions) {
			assertion.Equal(rotatedVA, r.TypedSpec().Value.VirtualAddrport)
			assertion.Equal(rotatedKey, r.TypedSpec().Value.NodePublicKey)
		},
	)

	assert.True(t, device.hasPeer(rotatedKey), "the rotated key's device peer must exist")
	assert.False(t, device.hasPeer(pubKey), "the old key's device peer must be gone")
	assert.True(t, device.allowed.CheckToken(tokenOf(t, rotatedVA)), "the rotated key's tunnel token must be allowed")
	assert.False(t, device.allowed.CheckToken(tokenOf(t, linkVA)), "the old tunnel token must be revoked")

	// The old public key should be removed from the peers.
	time.Sleep(250 * time.Millisecond)

	assert.Equal(t, 1, device.countEvents("remove", pubKey), "old public key is removed from WireGuard device after key rotation")

	// Step 6: tunnel mode switched off: the virtual address-port is cleared,
	// not kept.
	resp5, err := provisionHandler.Provision(ctx, &pb.ProvisionRequest{
		NodeUuid:        nodeUUID,
		NodePublicKey:   rotatedKey,
		TalosVersion:    new("v1.9.0"),
		JoinToken:       new(validToken),
		NodeUniqueToken: new(validToken),
	})
	require.NoError(t, err)
	require.Empty(t, resp5.GrpcPeerAddrPort, "disabling the tunnel must clear the virtual address-port")

	rtestutils.AssertResources(
		ctx, t, st, []resource.ID{linkStatusID},
		func(r *siderolinkres.LinkStatus, assertion *assert.Assertions) {
			assertion.Empty(r.TypedSpec().Value.VirtualAddrport)
			assertion.Equal(rotatedKey, r.TypedSpec().Value.NodePublicKey)
		},
	)

	assert.False(t, device.allowed.CheckToken(tokenOf(t, rotatedVA)), "the rotated key's tunnel token must be denied now")

	// Step 7: tunnel mode switched back on: a FRESH virtual address-port is
	// generated, the old one is not resurrected.
	resp6, err := provisionHandler.Provision(ctx, &pb.ProvisionRequest{
		NodeUuid:          nodeUUID,
		NodePublicKey:     rotatedKey,
		TalosVersion:      new("v1.9.0"),
		JoinToken:         new(validToken),
		NodeUniqueToken:   new(validToken),
		WireguardOverGrpc: new(true),
	})
	require.NoError(t, err)
	require.NotEmpty(t, resp6.GrpcPeerAddrPort)
	require.NotEqual(t, rotatedVA, resp6.GrpcPeerAddrPort, "re-enabling the tunnel must generate a fresh virtual address-port")
}

// Regression test for the duplicate-UUID address collision.
//
// A Link is keyed by the machine UUID, and generateLinkSpec reuses the address of whatever
// record already exists for that UUID. So when a second machine joined with a UUID that was
// already taken, Omni detected the conflict and correctly parked the newcomer as a
// PendingMachine instead of overwriting the live Link -- but it still handed that pending
// machine the live machine's SideroLink address, because the conflict verdict is applied as
// an annotation only after the spec has been generated, and never reached the code picking
// the address.
//
// Both records then got a WireGuard peer for the same /128, configured with
// ReplaceAllowedIPs. WireGuard's allowed-IPs are a single cryptokey-routing trie, so the
// second peer took the address away from the first and the live, already-joined machine
// became unroutable in both directions while still reporting as connected.
//
// The test asserts the invariant: a pending machine created for a UUID conflict gets its own
// address, and no peer ever takes an allowed-IP away from another peer.
func TestUUIDConflictDoesNotStealLinkAddress(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()

	// Distinct fingerprints, so updateNodeUniqueToken reaches errUUIDConflict rather than
	// the same-fingerprint PermissionDenied: two different physical machines that happen to
	// report the same UUID.
	joinToken, err := jointoken.NewNodeUniqueToken(uuid.NewString(), "joinToken").Encode()
	require.NoError(t, err)

	victimToken, err := jointoken.NewNodeUniqueToken(uuid.NewString(), "victim").Encode()
	require.NoError(t, err)

	intruderToken, err := jointoken.NewNodeUniqueToken(uuid.NewString(), "intruder").Encode()
	require.NoError(t, err)

	device := newTestDeviceHandler()

	st, provisionHandler := provisionFixture(ctx, t, config.SiderolinkServiceJoinTokensModeStrict, joinToken, device, func(*siderolinkres.PendingMachine) bool {
		// both machines run installed Talos, which closes the same-fingerprint overwrite path
		return true
	})

	const dupUUID = "so-duplicate"

	victimKey := genPublicKey(t)
	intruderKey := genPublicKey(t)

	// Step 1: the victim joins normally and gets its SideroLink address. Provision blocks on
	// the LinkStatus, so the peer has already been installed when it returns.
	victimResp, err := provisionHandler.Provision(ctx, &pb.ProvisionRequest{
		NodeUuid:        dupUUID,
		NodePublicKey:   victimKey,
		TalosVersion:    new("v1.9.4"),
		JoinToken:       new(joinToken),
		NodeUniqueToken: new(victimToken),
	})
	require.NoError(t, err)

	victimPrefix, err := netip.ParsePrefix(victimResp.NodeAddressPrefix)
	require.NoError(t, err)

	victimAddr := victimPrefix.Addr()

	require.Equal(t, victimKey, device.owner(victimAddr), "the victim must own its address after joining")

	// Step 2: a second, unrelated machine reporting the same UUID joins. This is not an error
	// to the caller: Omni parks it as a pending machine and resolves the conflict later.
	_, err = provisionHandler.Provision(ctx, &pb.ProvisionRequest{
		NodeUuid:        dupUUID,
		NodePublicKey:   intruderKey,
		TalosVersion:    new("v1.9.4"),
		JoinToken:       new(joinToken),
		NodeUniqueToken: new(intruderToken),
	})
	require.NoError(t, err)

	// Step 3: confirm we are on the intended conflict path, so a change that reroutes this
	// scenario makes the test fail loudly instead of passing for the wrong reason.
	victimLink, err := safe.StateGetByID[*siderolinkres.Link](ctx, st, dupUUID)
	require.NoError(t, err)
	require.Equal(t, victimKey, victimLink.TypedSpec().Value.NodePublicKey, "the victim's link must keep its own public key")

	pending, err := safe.StateGetByID[*siderolinkres.PendingMachine](ctx, st, intruderKey)
	require.NoError(t, err)

	_, conflict := pending.Metadata().Annotations().Get(siderolinkres.PendingMachineUUIDConflict)
	require.True(t, conflict, "the intruder must be marked as a UUID conflict")

	machineUUID, _ := pending.Metadata().Labels().Get(omni.MachineUUID)
	require.Equal(t, dupUUID, machineUUID)

	// Step 4: the pending machine must have its own address, so its peer cannot take the
	// victim's allowed-IP away.
	assert.NotEqual(t, victimLink.TypedSpec().Value.NodeSubnet, pending.TypedSpec().Value.NodeSubnet,
		"a pending machine created for a UUID conflict must not inherit the live link's address")
	assert.Empty(t, device.evictionLog(),
		"no peer may take an allowed-IP away from another peer")
	assert.Equal(t, victimKey, device.owner(victimAddr),
		"the victim must keep ownership of its address")

	gotAddr, ok := device.address(victimKey)
	assert.True(t, ok, "the victim's peer must still have an allowed-IP")
	assert.Equal(t, victimAddr, gotAddr, "the victim's peer must still hold its original address")

	// Step 5: the conflict does not heal itself once the pending machine is reaped. The
	// victim's Link never changed, so needsPeerUpdate never fires and its allowed-IP is
	// never restored -- the address is simply left owned by nobody.
	pendingMD := siderolinkres.NewPendingMachine(intruderKey, nil).Metadata()

	_, err = st.Teardown(ctx, pendingMD)
	require.NoError(t, err)

	require.NoError(t, retryDestroy(ctx, st, pendingMD))

	pendingLinkStatusID := siderolinkres.NewLinkStatus(siderolinkres.NewPendingMachine(intruderKey, nil)).Metadata().ID()
	rtestutils.AssertNoResource[*siderolinkres.LinkStatus](ctx, t, st, pendingLinkStatusID)

	assert.Equal(t, victimKey, device.owner(victimAddr),
		"the victim must still own its address after the pending machine is cleaned up")

	// Step 6: and none of this is visible. Link.Connected is only ever cleared by
	// pollWireguardPeers, which looks peers up by public key -- the victim's key still has a
	// peer, so it keeps reporting as connected while no traffic can reach it.
	victimLink, err = safe.StateGetByID[*siderolinkres.Link](ctx, st, dupUUID)
	require.NoError(t, err)
	assert.True(t, victimLink.TypedSpec().Value.Connected,
		"the victim reports as connected throughout, which is why this is silent in the UI")

	if evictions := device.evictionLog(); len(evictions) > 0 {
		t.Logf("allowed-IP evictions:\n%v", evictions)
	}
}

func TestUUIDConflictWithoutNodeUniqueTokenDoesNotStealLinkAddress(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	t.Cleanup(cancel)

	joinToken, err := jointoken.NewNodeUniqueToken(uuid.NewString(), "joinToken").Encode()
	require.NoError(t, err)

	victimToken, err := jointoken.NewNodeUniqueToken(uuid.NewString(), "victim").Encode()
	require.NoError(t, err)

	intruderToken, err := jointoken.NewNodeUniqueToken(uuid.NewString(), "intruder").Encode()
	require.NoError(t, err)

	device := newTestDeviceHandler()

	st, provisionHandler := provisionFixture(ctx, t, config.SiderolinkServiceJoinTokensModeStrict, joinToken, device, func(*siderolinkres.PendingMachine) bool {
		return true
	})

	const (
		dupUUID      = "zero-uuid"
		overrideUUID = "override-uuid"
	)

	victimKey := genPublicKey(t)
	intruderKey := genPublicKey(t)

	victimResp, err := provisionHandler.Provision(ctx, &pb.ProvisionRequest{
		NodeUuid:        dupUUID,
		NodePublicKey:   victimKey,
		TalosVersion:    new("v1.9.4"),
		JoinToken:       new(joinToken),
		NodeUniqueToken: new(victimToken),
	})
	require.NoError(t, err)

	victimPrefix, err := netip.ParsePrefix(victimResp.NodeAddressPrefix)
	require.NoError(t, err)

	victimAddr := victimPrefix.Addr()

	// the intruder boots with an empty META, so the conflict is not detected yet
	intruderResp, err := provisionHandler.Provision(ctx, &pb.ProvisionRequest{
		NodeUuid:      dupUUID,
		NodePublicKey: intruderKey,
		TalosVersion:  new("v1.9.4"),
		JoinToken:     new(joinToken),
	})
	require.NoError(t, err)

	pending, err := safe.StateGetByID[*siderolinkres.PendingMachine](ctx, st, intruderKey)
	require.NoError(t, err)

	intruderSubnet := pending.TypedSpec().Value.NodeSubnet

	assert.NotEqual(t, victimResp.NodeAddressPrefix, intruderSubnet, "the pending machine must not get the address of the link")
	assert.Equal(t, intruderSubnet, intruderResp.NodeAddressPrefix)

	// the unique token is written to META: the conflict is detected now
	_, err = provisionHandler.Provision(ctx, &pb.ProvisionRequest{
		NodeUuid:        dupUUID,
		NodePublicKey:   intruderKey,
		TalosVersion:    new("v1.9.4"),
		JoinToken:       new(joinToken),
		NodeUniqueToken: new(intruderToken),
	})
	require.NoError(t, err)

	pending, err = safe.StateGetByID[*siderolinkres.PendingMachine](ctx, st, intruderKey)
	require.NoError(t, err)

	_, conflict := pending.Metadata().Annotations().Get(siderolinkres.PendingMachineUUIDConflict)
	require.True(t, conflict)

	// the UUID override is written to META: the intruder joins as a new machine with the same Wireguard key
	overrideResp, err := provisionHandler.Provision(ctx, &pb.ProvisionRequest{
		NodeUuid:        overrideUUID,
		NodePublicKey:   intruderKey,
		TalosVersion:    new("v1.9.4"),
		JoinToken:       new(joinToken),
		NodeUniqueToken: new(intruderToken),
	})
	require.NoError(t, err)

	assert.Equal(t, intruderSubnet, overrideResp.NodeAddressPrefix)

	intruderLink, err := safe.StateGetByID[*siderolinkres.Link](ctx, st, overrideUUID)
	require.NoError(t, err)

	assert.NotEqual(t, victimResp.NodeAddressPrefix, intruderLink.TypedSpec().Value.NodeSubnet, "the new link must not get the address of the victim")

	assert.Empty(t, device.evictionLog(), "no peer may take an allowed-IP away from another peer")
	assert.Equal(t, victimKey, device.owner(victimAddr), "the victim must keep its address")
}

func TestPendingMachineWithLinkKeyKeepsLinkAddress(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	t.Cleanup(cancel)

	joinToken, err := jointoken.NewNodeUniqueToken(uuid.NewString(), "joinToken").Encode()
	require.NoError(t, err)

	nodeToken, err := jointoken.NewNodeUniqueToken(uuid.NewString(), "node").Encode()
	require.NoError(t, err)

	st, provisionHandler := provisionFixture(ctx, t, config.SiderolinkServiceJoinTokensModeStrict, joinToken, newTestDeviceHandler(), func(*siderolinkres.PendingMachine) bool {
		return true
	})

	const nodeUUID = "same-key-machine"

	pubKey := genPublicKey(t)

	linkResp, err := provisionHandler.Provision(ctx, &pb.ProvisionRequest{
		NodeUuid:        nodeUUID,
		NodePublicKey:   pubKey,
		TalosVersion:    new("v1.9.4"),
		JoinToken:       new(joinToken),
		NodeUniqueToken: new(nodeToken),
	})
	require.NoError(t, err)

	pendingResp, err := provisionHandler.Provision(ctx, &pb.ProvisionRequest{
		NodeUuid:      nodeUUID,
		NodePublicKey: pubKey,
		TalosVersion:  new("v1.9.4"),
		JoinToken:     new(joinToken),
	})
	require.NoError(t, err)

	assert.Equal(t, linkResp.NodeAddressPrefix, pendingResp.NodeAddressPrefix, "the pending machine shares the Wireguard peer of the link, so it must have the same address")

	pending, err := safe.StateGetByID[*siderolinkres.PendingMachine](ctx, st, pubKey)
	require.NoError(t, err)

	assert.Equal(t, linkResp.NodeAddressPrefix, pending.TypedSpec().Value.NodeSubnet)
}

func TestNewKeyGetsNewNodeAddress(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	t.Cleanup(cancel)

	joinToken, err := jointoken.NewNodeUniqueToken(uuid.NewString(), "joinToken").Encode()
	require.NoError(t, err)

	nodeToken, err := jointoken.NewNodeUniqueToken(uuid.NewString(), "node").Encode()
	require.NoError(t, err)

	device := newTestDeviceHandler()

	st, provisionHandler := provisionFixture(ctx, t, config.SiderolinkServiceJoinTokensModeStrict, joinToken, device, func(*siderolinkres.PendingMachine) bool {
		return true
	})

	const nodeUUID = "rebooting-machine"

	request := &pb.ProvisionRequest{
		NodeUuid:        nodeUUID,
		NodePublicKey:   genPublicKey(t),
		TalosVersion:    new("v1.9.4"),
		JoinToken:       new(joinToken),
		NodeUniqueToken: new(nodeToken),
	}

	firstResp, err := provisionHandler.Provision(ctx, request)
	require.NoError(t, err)

	sameKeyResp, err := provisionHandler.Provision(ctx, request)
	require.NoError(t, err)

	assert.Equal(t, firstResp.NodeAddressPrefix, sameKeyResp.NodeAddressPrefix, "the same Wireguard key must keep the node address")

	oldKey := request.NodePublicKey
	request.NodePublicKey = genPublicKey(t)

	newKeyResp, err := provisionHandler.Provision(ctx, request)
	require.NoError(t, err)

	require.NotEqual(t, firstResp.NodeAddressPrefix, newKeyResp.NodeAddressPrefix, "a new Wireguard key must get a new node address")

	linkStatusID := siderolinkres.NewLinkStatus(siderolinkres.NewLink(nodeUUID, nil)).Metadata().ID()

	rtestutils.AssertResources(ctx, t, st, []resource.ID{linkStatusID}, func(r *siderolinkres.LinkStatus, assertion *assert.Assertions) {
		assertion.Equal(request.NodePublicKey, r.TypedSpec().Value.NodePublicKey)
		assertion.Equal(newKeyResp.NodeAddressPrefix, r.TypedSpec().Value.NodeSubnet)
	})

	newPrefix, err := netip.ParsePrefix(newKeyResp.NodeAddressPrefix)
	require.NoError(t, err)

	assert.Equal(t, request.NodePublicKey, device.owner(newPrefix.Addr()))
	assert.False(t, device.hasPeer(oldKey), "the peer of the old Wireguard key must be removed")
}

func TestNewKeyTakesPendingMachineAddress(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	t.Cleanup(cancel)

	joinToken, err := jointoken.NewNodeUniqueToken(uuid.NewString(), "joinToken").Encode()
	require.NoError(t, err)

	nodeToken, err := jointoken.NewNodeUniqueToken(uuid.NewString(), "node").Encode()
	require.NoError(t, err)

	st, provisionHandler := provisionFixture(ctx, t, config.SiderolinkServiceJoinTokensModeStrict, joinToken, newTestDeviceHandler(), func(*siderolinkres.PendingMachine) bool {
		return true
	})

	const nodeUUID = "wiped-meta-machine"

	linkResp, err := provisionHandler.Provision(ctx, &pb.ProvisionRequest{
		NodeUuid:        nodeUUID,
		NodePublicKey:   genPublicKey(t),
		TalosVersion:    new("v1.9.4"),
		JoinToken:       new(joinToken),
		NodeUniqueToken: new(nodeToken),
	})
	require.NoError(t, err)

	// the machine reboots without the token in META, then joins with the token it gets through the pending machine
	newKey := genPublicKey(t)

	pendingResp, err := provisionHandler.Provision(ctx, &pb.ProvisionRequest{
		NodeUuid:      nodeUUID,
		NodePublicKey: newKey,
		TalosVersion:  new("v1.9.4"),
		JoinToken:     new(joinToken),
	})
	require.NoError(t, err)

	require.NotEqual(t, linkResp.NodeAddressPrefix, pendingResp.NodeAddressPrefix)

	rejoinResp, err := provisionHandler.Provision(ctx, &pb.ProvisionRequest{
		NodeUuid:        nodeUUID,
		NodePublicKey:   newKey,
		TalosVersion:    new("v1.9.4"),
		JoinToken:       new(joinToken),
		NodeUniqueToken: new(nodeToken),
	})
	require.NoError(t, err)

	assert.Equal(t, pendingResp.NodeAddressPrefix, rejoinResp.NodeAddressPrefix, "the link shares the Wireguard peer of the pending machine, so it must take its address")

	link, err := safe.StateGetByID[*siderolinkres.Link](ctx, st, nodeUUID)
	require.NoError(t, err)

	assert.Equal(t, pendingResp.NodeAddressPrefix, link.TypedSpec().Value.NodeSubnet)
}

func TestNewKeyRepairsSharedNodeAddress(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	t.Cleanup(cancel)

	joinToken, err := jointoken.NewNodeUniqueToken(uuid.NewString(), "joinToken").Encode()
	require.NoError(t, err)

	nodeToken, err := jointoken.NewNodeUniqueToken(uuid.NewString(), "node").Encode()
	require.NoError(t, err)

	st, provisionHandler := provisionFixture(ctx, t, config.SiderolinkServiceJoinTokensModeStrict, joinToken, newTestDeviceHandler(), func(*siderolinkres.PendingMachine) bool {
		return true
	})

	const (
		staleUUID = "stale-machine"
		liveUUID  = "live-machine"
	)

	liveResp, err := provisionHandler.Provision(ctx, &pb.ProvisionRequest{
		NodeUuid:        liveUUID,
		NodePublicKey:   genPublicKey(t),
		TalosVersion:    new("v1.9.4"),
		JoinToken:       new(joinToken),
		NodeUniqueToken: new(nodeToken),
	})
	require.NoError(t, err)

	sharedSubnet := liveResp.NodeAddressPrefix

	require.NoError(t, st.Create(ctx, siderolinkres.NewLink(staleUUID, &specs.SiderolinkSpec{
		NodePublicKey: genPublicKey(t),
		NodeSubnet:    sharedSubnet,
	})))

	rebootResp, err := provisionHandler.Provision(ctx, &pb.ProvisionRequest{
		NodeUuid:        liveUUID,
		NodePublicKey:   genPublicKey(t),
		TalosVersion:    new("v1.9.4"),
		JoinToken:       new(joinToken),
		NodeUniqueToken: new(nodeToken),
	})
	require.NoError(t, err)

	assert.NotEqual(t, sharedSubnet, rebootResp.NodeAddressPrefix, "the rebooted machine must stop sharing the node address")

	staleLink, err := safe.StateGetByID[*siderolinkres.Link](ctx, st, staleUUID)
	require.NoError(t, err)

	assert.Equal(t, sharedSubnet, staleLink.TypedSpec().Value.NodeSubnet)
}

// registerJoinToken adds an extra join token the way JoinTokenStatusController would, including the
// fingerprint label the v3 provision flow resolves the token by.
func registerJoinToken(ctx context.Context, t *testing.T, st state.State, id, name string, tokenState specs.JoinTokenStatusSpec_State) {
	t.Helper()

	token := siderolinkres.NewJoinToken(id)
	token.TypedSpec().Value.Name = name

	require.NoError(t, st.Create(ctx, token))

	tokenStatus := siderolinkres.NewJoinTokenStatus(id)
	tokenStatus.TypedSpec().Value.Name = name
	tokenStatus.TypedSpec().Value.State = tokenState
	tokenStatus.Metadata().Labels().Set(siderolinkres.LabelJoinTokenFingerprint, jointoken.Fingerprint(id))

	require.NoError(t, st.Create(ctx, tokenStatus))
}

// TestProvisionWithLabels covers the v3 join tokens: the user labels they carry, and resolving the
// join token which signed them by its fingerprint rather than by the secret.
// labelsTestDefaultToken is the default join token the v3 fixtures below are built on.
const labelsTestDefaultToken = "labels-test-default-token"

func labelsTestSetup(ctx context.Context, t *testing.T) (state.State, *siderolink.ProvisionHandler) {
	t.Helper()

	return provisionFixture(
		ctx, t, config.SiderolinkServiceJoinTokensModeStrict, labelsTestDefaultToken,
		&fakeWireguardHandler{peers: map[string]wgtypes.Peer{}},
		func(*siderolinkres.PendingMachine) bool { return true },
	)
}

// labelsTestRequest builds the request a machine makes when it boots with a v3 join config.
func labelsTestRequest(t *testing.T, uuid string, token jointoken.JoinToken) *pb.ProvisionRequest {
	t.Helper()

	encoded, encodeErr := token.Encode()
	require.NoError(t, encodeErr)

	uniqueToken, tokenErr := jointoken.NewNodeUniqueToken("fingerprint", uuid).Encode()
	require.NoError(t, tokenErr)

	return &pb.ProvisionRequest{
		NodeUuid:        uuid,
		NodePublicKey:   genPublicKey(t),
		TalosVersion:    new("v1.9.4"),
		JoinToken:       &encoded,
		NodeUniqueToken: new(uniqueToken),
	}
}

func TestProvisionPresharedKey(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	t.Cleanup(cancel)

	joinToken, err := jointoken.NewNodeUniqueToken(uuid.NewString(), "joinToken").Encode()
	require.NoError(t, err)

	device := &fakeWireguardHandler{peers: map[string]wgtypes.Peer{}}

	st, provisionHandler := provisionFixture(ctx, t, config.SiderolinkServiceJoinTokensModeStrict, joinToken, device, func(*siderolinkres.PendingMachine) bool {
		return true
	})

	cfg, err := safe.StateGetByID[*siderolinkres.Config](ctx, st, siderolinkres.ConfigID)
	require.NoError(t, err)

	provision := func(t *testing.T, nodeUUID, nodePublicKey, nodeToken string, presharedKeySupported bool) *pb.ProvisionResponse {
		request := &pb.ProvisionRequest{
			NodeUuid:              nodeUUID,
			NodePublicKey:         nodePublicKey,
			TalosVersion:          new("v1.15.0"),
			JoinToken:             new(joinToken),
			PresharedKeySupported: new(presharedKeySupported),
		}

		if nodeToken != "" {
			request.NodeUniqueToken = new(nodeToken)
		}

		response, provisionErr := provisionHandler.Provision(ctx, request)
		require.NoError(t, provisionErr)

		return response
	}

	newNodeToken := func(t *testing.T) string {
		nodeToken, tokenErr := jointoken.NewNodeUniqueToken(uuid.NewString(), "node").Encode()
		require.NoError(t, tokenErr)

		return nodeToken
	}

	assertPresharedKey := func(t *testing.T, nodePublicKey string, response *pb.ProvisionResponse, presharedKeySupported bool) {
		var presharedKey wgtypes.Key

		if presharedKeySupported {
			var keyErr error

			presharedKey, keyErr = siderolink.PresharedKey(cfg.TypedSpec().Value.PresharedKeySeed, nodePublicKey)
			require.NoError(t, keyErr)

			assert.Equal(t, presharedKey.String(), response.PresharedKey)
		} else {
			assert.Empty(t, response.PresharedKey)
		}

		assert.EventuallyWithT(t, func(collect *assert.CollectT) {
			peer, ok := device.GetPeersMap()[nodePublicKey]
			if !assert.True(collect, ok, "the peer is not added") {
				return
			}

			assert.Equal(collect, presharedKey, peer.PresharedKey)
		}, 10*time.Second, 50*time.Millisecond)
	}

	t.Run("supported", func(t *testing.T) {
		t.Parallel()

		nodePublicKey := genPublicKey(t)

		assertPresharedKey(t, nodePublicKey, provision(t, uuid.NewString(), nodePublicKey, newNodeToken(t), true), true)
	})

	t.Run("not supported", func(t *testing.T) {
		t.Parallel()

		nodePublicKey := genPublicKey(t)

		assertPresharedKey(t, nodePublicKey, provision(t, uuid.NewString(), nodePublicKey, newNodeToken(t), false), false)
	})

	t.Run("pending machine", func(t *testing.T) {
		t.Parallel()

		nodePublicKey := genPublicKey(t)

		assertPresharedKey(t, nodePublicKey, provision(t, uuid.NewString(), nodePublicKey, "", true), true)
	})

	t.Run("existing link starts to support it", func(t *testing.T) {
		t.Parallel()

		nodeUUID := uuid.NewString()
		nodePublicKey := genPublicKey(t)
		nodeToken := newNodeToken(t)

		assertPresharedKey(t, nodePublicKey, provision(t, nodeUUID, nodePublicKey, nodeToken, false), false)
		assertPresharedKey(t, nodePublicKey, provision(t, nodeUUID, nodePublicKey, nodeToken, true), true)
	})
}

func TestPresharedKey(t *testing.T) {
	t.Parallel()

	seed := genPublicKey(t)
	nodeA := genPublicKey(t)
	nodeB := genPublicKey(t)

	keyA, err := siderolink.PresharedKey(seed, nodeA)
	require.NoError(t, err)

	sameKeyA, err := siderolink.PresharedKey(seed, nodeA)
	require.NoError(t, err)

	keyB, err := siderolink.PresharedKey(seed, nodeB)
	require.NoError(t, err)

	otherSeedKeyA, err := siderolink.PresharedKey(genPublicKey(t), nodeA)
	require.NoError(t, err)

	assert.Equal(t, keyA, sameKeyA)
	assert.NotEqual(t, keyA, keyB)
	assert.NotEqual(t, keyA, otherSeedKeyA)

	_, err = siderolink.PresharedKey("", nodeA)
	require.Error(t, err)
}

// TestProvisionWithLabels covers the user labels a v3 join token carries.
func TestProvisionWithLabels(t *testing.T) {
	t.Parallel()

	// the point of the fingerprint: a token which is not the default one can carry labels
	t.Run("labels on a non-default token", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithTimeout(t.Context(), time.Second*5)
		defer cancel()

		st, provisionHandler := labelsTestSetup(ctx, t)

		otherToken := "other-join-token"
		registerJoinToken(ctx, t, st, otherToken, "other", specs.JoinTokenStatusSpec_ACTIVE)

		token, tokenErr := jointoken.NewWithLabels(otherToken, map[string]string{"env": "prod", "rack": "a12"}, nil)
		require.NoError(t, tokenErr)

		req := labelsTestRequest(t, "labeled-machine", token)

		_, err := provisionHandler.Provision(ctx, req)
		require.NoError(t, err)

		// the labels are seeded onto the user owned resource, not onto the link
		rtestutils.AssertResources(
			ctx, t, st, []string{req.NodeUuid},
			func(r *omni.MachineLabels, assertion *assert.Assertions) {
				env, ok := r.Metadata().Labels().Get("env")
				assertion.True(ok)
				assertion.Equal("prod", env)

				rack, ok := r.Metadata().Labels().Get("rack")
				assertion.True(ok)
				assertion.Equal("a12", rack)

				assertion.Empty(r.Metadata().Owner(), "must be ownerless, so the user can edit it")
			},
		)

		rtestutils.AssertResources(
			ctx, t, st, []string{req.NodeUuid},
			func(r *siderolinkres.Link, assertion *assert.Assertions) {
				_, ok := r.Metadata().Labels().Get("env")
				assertion.False(ok, "the link must not be cluttered with the user labels")
			},
		)

		// the usage has to point at the join token itself, not at the encoded blob, otherwise the
		// machine never counts towards that token's use count
		rtestutils.AssertResources(
			ctx, t, st, []string{req.NodeUuid},
			func(r *siderolinkres.JoinTokenUsage, assertion *assert.Assertions) {
				assertion.Equal(otherToken, r.TypedSpec().Value.TokenId)
			},
		)
	})

	// the UI destroys the MachineLabels resource outright when the last label is removed, so its
	// absence cannot mean "never seeded" - otherwise every reboot would hand back the labels the
	// user deleted
	t.Run("deleted labels do not come back on the next boot", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithTimeout(t.Context(), time.Second*5)
		defer cancel()

		st, provisionHandler := labelsTestSetup(ctx, t)

		token, tokenErr := jointoken.NewWithLabels(labelsTestDefaultToken, map[string]string{"env": "prod"}, nil)
		require.NoError(t, tokenErr)

		req := labelsTestRequest(t, "relabeled-machine", token)

		_, err := provisionHandler.Provision(ctx, req)
		require.NoError(t, err)

		rtestutils.AssertResources(
			ctx, t, st, []string{req.NodeUuid},
			func(r *omni.MachineLabels, assertion *assert.Assertions) {
				_, ok := r.Metadata().Labels().Get("env")
				assertion.True(ok)
			},
		)

		// the user removes the last label, which deletes the whole resource
		require.NoError(t, st.Destroy(ctx, omni.NewMachineLabels(req.NodeUuid).Metadata()))

		// the machine reboots and provisions again with the very same token
		_, err = provisionHandler.Provision(ctx, req)
		require.NoError(t, err)

		_, err = st.Get(ctx, omni.NewMachineLabels(req.NodeUuid).Metadata())

		require.Error(t, err, "the deleted labels were seeded again")
		require.True(t, state.IsNotFoundError(err), "unexpected error: %v", err)
	})

	// the token labels are a one shot seed: once the machine has them they are the user's to change
	t.Run("existing machine labels are left alone", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithTimeout(t.Context(), time.Second*5)
		defer cancel()

		st, provisionHandler := labelsTestSetup(ctx, t)

		machineID := "already-labeled-machine"

		// the user has already curated the labels of this machine
		existing := omni.NewMachineLabels(machineID)
		existing.Metadata().Labels().Set("env", "staging")

		require.NoError(t, st.Create(ctx, existing))

		token, tokenErr := jointoken.NewWithLabels(labelsTestDefaultToken, map[string]string{"env": "prod", "rack": "a12"}, nil)
		require.NoError(t, tokenErr)

		_, err := provisionHandler.Provision(ctx, labelsTestRequest(t, machineID, token))
		require.NoError(t, err)

		rtestutils.AssertResources(
			ctx, t, st, []string{machineID},
			func(r *omni.MachineLabels, assertion *assert.Assertions) {
				env, ok := r.Metadata().Labels().Get("env")
				assertion.True(ok)
				assertion.Equal("staging", env, "the user value must win over the join token")

				_, ok = r.Metadata().Labels().Get("rack")
				assertion.False(ok, "no token label may be added once the machine has its labels")
			},
		)
	})
}

// TestProvisionTokenFingerprint covers resolving which join token signed a v3 token, by the
// non-secret fingerprint it carries.
func TestProvisionTokenFingerprint(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name       string
		tokenState specs.JoinTokenStatusSpec_State
	}{
		{name: "revoked", tokenState: specs.JoinTokenStatusSpec_REVOKED},
		{name: "expired", tokenState: specs.JoinTokenStatusSpec_EXPIRED},
	} {
		t.Run("rejects a "+tt.name+" token", func(t *testing.T) {
			t.Parallel()

			ctx, cancel := context.WithTimeout(t.Context(), time.Second*5)
			defer cancel()

			st, provisionHandler := labelsTestSetup(ctx, t)

			inactive := "inactive-" + tt.name
			registerJoinToken(ctx, t, st, inactive, tt.name, tt.tokenState)

			token, tokenErr := jointoken.NewWithLabels(inactive, map[string]string{"env": "prod"}, nil)
			require.NoError(t, tokenErr)

			_, err := provisionHandler.Provision(ctx, labelsTestRequest(t, "machine-"+tt.name, token))
			require.Equal(t, codes.PermissionDenied, status.Code(err))
		})
	}

	// a provider signs with its own per provider secret, which is not the token the machine is
	// handed, so a v3 provider token carries no fingerprint and still resolves by the provider ID
	t.Run("provider tokens work on v3", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithTimeout(t.Context(), time.Second*5)
		defer cancel()

		st, provisionHandler := labelsTestSetup(ctx, t)

		providerID := "test-provider"

		require.NoError(t, st.Create(ctx, infra.NewProvider(providerID)))

		var providerSecret string

		rtestutils.AssertResources(ctx, t, st, []string{providerID}, func(cfg *siderolinkres.ProviderJoinConfig, assert *assert.Assertions) {
			assert.NotEmpty(cfg.TypedSpec().Value.JoinToken)

			providerSecret = cfg.TypedSpec().Value.JoinToken
		})

		token, tokenErr := jointoken.NewWithLabels(
			providerSecret,
			map[string]string{"env": "prod"},
			map[string]string{omni.LabelInfraProviderID: providerID},
		)
		require.NoError(t, tokenErr)

		require.Equal(t, jointoken.Version3, token.Version)
		require.Empty(t, token.TokenFingerprint, "a provider token must not leak a fingerprint of the provider secret")

		req := labelsTestRequest(t, "provider-machine", token)

		_, err := provisionHandler.Provision(ctx, req)
		require.NoError(t, err)

		// the provider label still lands on the link, the way it does on v2
		rtestutils.AssertResources(
			ctx, t, st, []string{req.NodeUuid},
			func(r *siderolinkres.Link, assertion *assert.Assertions) {
				gotProvider, ok := r.Metadata().Labels().Get(omni.LabelInfraProviderID)
				assertion.True(ok)
				assertion.Equal(providerID, gotProvider)
			},
		)

		// and the user labels the v3 token carried are seeded for the user
		rtestutils.AssertResources(
			ctx, t, st, []string{req.NodeUuid},
			func(r *omni.MachineLabels, assertion *assert.Assertions) {
				env, ok := r.Metadata().Labels().Get("env")
				assertion.True(ok)
				assertion.Equal("prod", env)
			},
		)
	})

	// a version 1 provider token is signed with the default join token, so it resolves through the
	// default branch. Recording that token ID would make MachineJoinConfigController re-encode the
	// config as version 2 - which the provider branch then validates against the provider secret
	// and rejects - so the blob the machine presented has to be kept verbatim.
	t.Run("v1 provider tokens keep the presented token", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithTimeout(t.Context(), time.Second*5)
		defer cancel()

		st, provisionHandler := labelsTestSetup(ctx, t)

		providerID := "legacy-provider"

		require.NoError(t, st.Create(ctx, infra.NewProvider(providerID)))

		token, tokenErr := jointoken.NewWithExtraData(labelsTestDefaultToken, jointoken.Version1, map[string]string{
			omni.LabelInfraProviderID: providerID,
		})
		require.NoError(t, tokenErr)

		encoded, encodeErr := token.Encode()
		require.NoError(t, encodeErr)

		req := labelsTestRequest(t, "legacy-provider-machine", token)

		_, err := provisionHandler.Provision(ctx, req)
		require.NoError(t, err)

		rtestutils.AssertResources(
			ctx, t, st, []string{req.NodeUuid},
			func(r *siderolinkres.JoinTokenUsage, assertion *assert.Assertions) {
				assertion.Equal(encoded, r.TypedSpec().Value.TokenId,
					"a provider token must be recorded verbatim, not as the default token ID")
			},
		)

		// the provider label still reaches the link, so the machine keeps its provider identity
		rtestutils.AssertResources(
			ctx, t, st, []string{req.NodeUuid},
			func(r *siderolinkres.Link, assertion *assert.Assertions) {
				got, ok := r.Metadata().Labels().Get(omni.LabelInfraProviderID)
				assertion.True(ok)
				assertion.Equal(providerID, got)
			},
		)
	})

	t.Run("rejects an unknown fingerprint", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithTimeout(t.Context(), time.Second*5)
		defer cancel()

		_, provisionHandler := labelsTestSetup(ctx, t)

		token, tokenErr := jointoken.NewWithLabels("never-registered", map[string]string{"env": "prod"}, nil)
		require.NoError(t, tokenErr)

		_, err := provisionHandler.Provision(ctx, labelsTestRequest(t, "unknown-machine", token))
		require.Equal(t, codes.PermissionDenied, status.Code(err))
	})

	// the fingerprint is truncated, so two tokens can share one: the signature is what decides
	t.Run("a fingerprint collision resolves by the signature", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithTimeout(t.Context(), time.Second*5)
		defer cancel()

		st, provisionHandler := labelsTestSetup(ctx, t)

		realToken := "colliding-real"
		decoyToken := "colliding-decoy"

		registerJoinToken(ctx, t, st, realToken, "real", specs.JoinTokenStatusSpec_ACTIVE)

		// the decoy is revoked: the signature is checked before the state, so it is skipped rather
		// than shadowing the active token it collides with, whatever the iteration order is
		registerJoinToken(ctx, t, st, decoyToken, "decoy", specs.JoinTokenStatusSpec_REVOKED)

		// force both onto the same fingerprint, which is what a truncation collision looks like
		fingerprint := jointoken.Fingerprint(realToken)

		_, err := safe.StateUpdateWithConflicts(
			ctx, st, siderolinkres.NewJoinTokenStatus(decoyToken).Metadata(),
			func(res *siderolinkres.JoinTokenStatus) error {
				res.Metadata().Labels().Set(siderolinkres.LabelJoinTokenFingerprint, fingerprint)

				return nil
			},
		)
		require.NoError(t, err)

		token, tokenErr := jointoken.NewWithLabels(realToken, map[string]string{"env": "prod"}, nil)
		require.NoError(t, tokenErr)

		req := labelsTestRequest(t, "colliding-machine", token)

		_, err = provisionHandler.Provision(ctx, req)
		require.NoError(t, err)

		rtestutils.AssertResources(
			ctx, t, st, []string{req.NodeUuid},
			func(r *siderolinkres.JoinTokenUsage, assertion *assert.Assertions) {
				assertion.Equal(realToken, r.TypedSpec().Value.TokenId)
			},
		)
	})
}

func TestProvisionTalosVersionFloor(t *testing.T) {
	t.Parallel()

	joinToken, err := jointoken.NewNodeUniqueToken(uuid.NewString(), "joinToken").Encode()
	require.NoError(t, err)

	setup := func(ctx context.Context, t *testing.T) (state.State, *siderolink.ProvisionHandler, *siderolink.ProvisionHandler) {
		st, allowingHandler := provisionFixture(ctx, t, config.SiderolinkServiceJoinTokensModeLegacyAllowed, joinToken,
			&fakeWireguardHandler{peers: map[string]wgtypes.Peer{}},
			func(*siderolinkres.PendingMachine) bool { return true },
		)

		disconnectingHandler := siderolink.NewProvisionHandler(zaptest.NewLogger(t), st, config.SiderolinkServiceJoinTokensModeLegacyAllowed, false, 0, true)

		return st, allowingHandler, disconnectingHandler
	}

	request := func(nodeUUID, nodePublicKey string, talosVersion *string) *pb.ProvisionRequest {
		return &pb.ProvisionRequest{
			NodeUuid:      nodeUUID,
			NodePublicKey: nodePublicKey,
			JoinToken:     new(joinToken),
			TalosVersion:  talosVersion,
		}
	}

	assertLinkTalosVersion := func(ctx context.Context, t *testing.T, st state.State, nodeUUID, expected string) {
		t.Helper()

		link, err := safe.StateGetByID[*siderolinkres.Link](ctx, st, nodeUUID)
		require.NoError(t, err)

		assert.Equal(t, expected, link.TypedSpec().Value.TalosVersion)
	}

	t.Run("requested version below the floor", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		t.Cleanup(cancel)

		st, allowingHandler, disconnectingHandler := setup(ctx, t)

		_, err := disconnectingHandler.Provision(ctx, request("m1", genPublicKey(t), new("v1.5.0")))
		require.Equal(t, codes.FailedPrecondition, status.Code(err))

		_, err = allowingHandler.Provision(ctx, request("m1", genPublicKey(t), new("v1.5.0")))
		require.NoError(t, err)

		assertLinkTalosVersion(ctx, t, st, "m1", "v1.5.0")
	})

	t.Run("request without a version", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		t.Cleanup(cancel)

		st, allowingHandler, disconnectingHandler := setup(ctx, t)

		key := genPublicKey(t)

		_, err := allowingHandler.Provision(ctx, request("m1", key, new("v1.5.0")))
		require.NoError(t, err)

		_, err = allowingHandler.Provision(ctx, request("m1", key, nil))
		require.NoError(t, err)

		assertLinkTalosVersion(ctx, t, st, "m1", "")

		_, err = disconnectingHandler.Provision(ctx, request("m1", key, nil))
		require.Equal(t, codes.FailedPrecondition, status.Code(err))
	})

	t.Run("rejection is warned once per machine", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		t.Cleanup(cancel)

		st, _, _ := setup(ctx, t)

		observedCore, logs := observer.New(zap.DebugLevel)
		disconnectingHandler := siderolink.NewProvisionHandler(zap.New(observedCore), st, config.SiderolinkServiceJoinTokensModeLegacyAllowed, false, 0, true)

		for range 3 {
			_, err := disconnectingHandler.Provision(ctx, request("m1", genPublicKey(t), nil))
			require.Equal(t, codes.FailedPrecondition, status.Code(err))
		}

		rejections := logs.FilterMessage("rejected machine running a Talos version below the floor")

		assert.Equal(t, 1, rejections.FilterLevelExact(zap.WarnLevel).Len())
		assert.Equal(t, 2, rejections.FilterLevelExact(zap.DebugLevel).Len())
	})

	t.Run("version at the floor is accepted", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		t.Cleanup(cancel)

		_, _, disconnectingHandler := setup(ctx, t)

		_, err := disconnectingHandler.Provision(ctx, request("m1", genPublicKey(t), new("v1.6.0")))
		require.NoError(t, err)
	})

	t.Run("input length limits", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		t.Cleanup(cancel)

		_, allowingHandler, _ := setup(ctx, t)

		key := genPublicKey(t)

		_, err := allowingHandler.Provision(ctx, request(strings.Repeat("u", 1025), key, new("v1.10.0")))
		require.Equal(t, codes.InvalidArgument, status.Code(err))

		_, err = allowingHandler.Provision(ctx, request("m1", key, new("v1.10.0+"+strings.Repeat("x", 256))))
		require.Equal(t, codes.InvalidArgument, status.Code(err))

		req := request("m1", key, new("v1.10.0"))
		req.NodeUniqueToken = new(strings.Repeat("t", 1025))
		_, err = allowingHandler.Provision(ctx, req)
		require.Equal(t, codes.InvalidArgument, status.Code(err))

		req = request("m1", key, new("v1.10.0"))
		req.JoinToken = new(strings.Repeat("j", 1025))
		_, err = allowingHandler.Provision(ctx, req)
		require.Equal(t, codes.InvalidArgument, status.Code(err))
	})

	t.Run("below floor cache evicts after limit", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		t.Cleanup(cancel)

		st, _, _ := setup(ctx, t)

		observedCore, logs := observer.New(zap.DebugLevel)
		disconnectingHandler := siderolink.NewProvisionHandler(zap.New(observedCore), st, config.SiderolinkServiceJoinTokensModeLegacyAllowed, false, 0, true)

		key := genPublicKey(t)

		// Fill past the 1024-entry LRU cap so "m-0" is evicted and warns again on retry.
		for i := range 1025 {
			_, err := disconnectingHandler.Provision(ctx, request(fmt.Sprintf("m-%d", i), key, new("v1.0.0")))
			require.Equal(t, codes.FailedPrecondition, status.Code(err))
		}

		_, err := disconnectingHandler.Provision(ctx, request("m-0", key, new("v1.0.0")))
		require.Equal(t, codes.FailedPrecondition, status.Code(err))

		rejections := logs.FilterMessage("rejected machine running a Talos version below the floor")
		assert.Equal(t, 1026, rejections.FilterLevelExact(zap.WarnLevel).Len())
	})
}
