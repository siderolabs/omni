// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package siderolink

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/cosi-project/runtime/pkg/controller/generic"
	"github.com/cosi-project/runtime/pkg/resource"
	"github.com/cosi-project/runtime/pkg/resource/protobuf"
	"github.com/cosi-project/runtime/pkg/safe"
	"github.com/cosi-project/runtime/pkg/state"
	lru "github.com/hashicorp/golang-lru/v2"
	"github.com/siderolabs/gen/ensure"
	pb "github.com/siderolabs/siderolink/api/siderolink"
	"github.com/siderolabs/siderolink/pkg/wireguard"
	"go.uber.org/zap"
	"golang.zx2c4.com/wireguard/wgctrl/wgtypes"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/siderolabs/omni/client/api/omni/specs"
	"github.com/siderolabs/omni/client/pkg/constants"
	"github.com/siderolabs/omni/client/pkg/jointoken"
	"github.com/siderolabs/omni/client/pkg/omni/resources/infra"
	"github.com/siderolabs/omni/client/pkg/omni/resources/omni"
	siderolinkres "github.com/siderolabs/omni/client/pkg/omni/resources/siderolink"
	"github.com/siderolabs/omni/client/pkg/siderolink"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/helpers"
	"github.com/siderolabs/omni/internal/pkg/auth/actor"
	"github.com/siderolabs/omni/internal/pkg/config"
)

var errUUIDConflict = fmt.Errorf("UUID conflict")

type provisionContext struct {
	siderolinkConfig       *siderolinkres.Config
	link                   *siderolinkres.Link
	pendingMachine         *siderolinkres.PendingMachine
	pendingMachineStatus   *siderolinkres.PendingMachineStatus
	token                  *jointoken.JoinToken
	requestNodeUniqueToken *jointoken.NodeUniqueToken
	linkNodeUniqueToken    *jointoken.NodeUniqueToken
	request                *pb.ProvisionRequest

	// resolvedJoinTokenID is the ID of the JoinToken resource the request was validated against.
	// It is empty for the provider tokens, which are signed with the per provider secret.
	resolvedJoinTokenID string

	// flags
	hasValidJoinToken         bool
	hasValidNodeUniqueToken   bool
	nodeUniqueTokensEnabled   bool
	forceValidNodeUniqueToken bool
	supportsSecureJoinTokens  bool
	tokenWasWiped             bool
	useWireguardOverGRPC      bool
	uuidConflict              bool
}

func (pc *provisionContext) isAuthorizedLegacyJoin() bool {
	// explicitly reject legacy machine if the link has node unique token set
	if !pc.supportsSecureJoinTokens && pc.linkNodeUniqueToken != nil && pc.nodeUniqueTokensEnabled {
		return false
	}

	return pc.hasValidJoinToken
}

func (pc *provisionContext) isAuthorizedSecureFlow() bool {
	return pc.hasValidJoinToken || pc.hasValidNodeUniqueToken
}

const (
	maxProvisionNodeUUIDLength        = 1024
	maxProvisionTalosVersionLength    = 256
	maxProvisionNodeUniqueTokenLength = 1024
	rejectedBelowFloorMachinesLimit   = 1024
)

// NewProvisionHandler creates a new ProvisionHandler.
func NewProvisionHandler(logger *zap.Logger, state state.State, joinTokenMode config.SiderolinkServiceJoinTokensMode,
	forceWireguardOverGRPC bool, maxRegisteredMachines uint32, disconnectBelowTalosVersionFloor bool,
) *ProvisionHandler {
	return &ProvisionHandler{
		logger:                           logger,
		state:                            state,
		rejectedBelowFloorMachines:       ensure.Value(lru.New[string, struct{}](rejectedBelowFloorMachinesLimit)),
		joinTokenMode:                    joinTokenMode,
		forceWireguardOverGRPC:           forceWireguardOverGRPC,
		maxRegisteredMachines:            maxRegisteredMachines,
		disconnectBelowTalosVersionFloor: disconnectBelowTalosVersionFloor,
	}
}

// ProvisionHandler is the gRPC service that handles provision responses coming from the Talos nodes.
type ProvisionHandler struct {
	pb.UnimplementedProvisionServiceServer

	logger *zap.Logger
	state  state.State

	// rejectedBelowFloorMachines holds the IDs of the machines rejected for the Talos version floor, to warn only once per machine
	rejectedBelowFloorMachines *lru.Cache[string, struct{}]

	joinTokenMode          config.SiderolinkServiceJoinTokensMode
	registrationMu         sync.Mutex
	maxRegisteredMachines  uint32
	forceWireguardOverGRPC bool

	disconnectBelowTalosVersionFloor bool
}

func (h *ProvisionHandler) runCleanup(ctx context.Context) error {
	ticker := time.NewTicker(time.Second * 30)

	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			pendingMachines, err := safe.ReaderListAll[*siderolinkres.PendingMachine](ctx, h.state)
			if err != nil {
				h.logger.Error("pending machine cleanup failed", zap.Error(err))
			}

			for machine := range pendingMachines.All() {
				if time.Since(machine.Metadata().Updated()) > time.Second*30 || machine.Metadata().Phase() == resource.PhaseTearingDown {
					if err = h.removePendingMachine(ctx, machine); err != nil {
						h.logger.Error("failed to remove pending machine", append(pendingMachineFields(machine), zap.Error(err))...)
					}
				}
			}
		}
	}
}

func (h *ProvisionHandler) isBelowTalosVersionFloor(logger *zap.Logger, talosVersion string) bool {
	belowFloor, err := siderolink.IsBelowTalosVersionFloorOrMissing(talosVersion)
	if err != nil {
		logger.Warn("accepting the machine, its Talos version cannot be checked against the floor", zap.Error(err))

		return false
	}

	return belowFloor
}

// Provision handles the requests from Talos nodes.
func (h *ProvisionHandler) Provision(ctx context.Context, req *pb.ProvisionRequest) (*pb.ProvisionResponse, error) {
	if len(req.GetNodeUuid()) > maxProvisionNodeUUIDLength {
		return nil, status.Errorf(codes.InvalidArgument, "node uuid length %d exceeds maximum allowed length %d", len(req.GetNodeUuid()), maxProvisionNodeUUIDLength)
	}

	if len(req.GetTalosVersion()) > maxProvisionTalosVersionLength {
		return nil, status.Errorf(codes.InvalidArgument, "talos version length %d exceeds maximum allowed length %d", len(req.GetTalosVersion()), maxProvisionTalosVersionLength)
	}

	if len(req.GetNodeUniqueToken()) > maxProvisionNodeUniqueTokenLength {
		return nil, status.Errorf(codes.InvalidArgument, "node unique token length %d exceeds maximum allowed length %d", len(req.GetNodeUniqueToken()), maxProvisionNodeUniqueTokenLength)
	}

	if len(req.GetJoinToken()) > jointoken.MaxEncodedTokenLen {
		return nil, status.Errorf(codes.InvalidArgument, "join token length %d exceeds maximum allowed length %d", len(req.GetJoinToken()), jointoken.MaxEncodedTokenLen)
	}

	ctx = actor.MarkContextAsInternalActor(ctx)

	logger := h.logger.With(zap.String("machine", req.GetNodeUuid()))

	if h.disconnectBelowTalosVersionFloor && h.isBelowTalosVersionFloor(logger, req.GetTalosVersion()) {
		logLevel := zap.DebugLevel
		if alreadyRejected, _ := h.rejectedBelowFloorMachines.ContainsOrAdd(req.GetNodeUuid(), struct{}{}); !alreadyRejected {
			logLevel = zap.WarnLevel
		}

		logger.Log(logLevel, "rejected machine running a Talos version below the floor",
			zap.String("talos_version", req.GetTalosVersion()), zap.String("floor", constants.TalosVersionFloor))

		return nil, status.Errorf(
			codes.FailedPrecondition,
			"Talos versions below %s are not supported on this Omni instance",
			constants.TalosVersionFloor,
		)
	}

	provisionContext, err := h.buildProvisionContext(ctx, logger, req)
	if err != nil {
		return nil, err
	}

	if !provisionContext.supportsSecureJoinTokens && h.joinTokenMode == config.SiderolinkServiceJoinTokensModeStrict {
		return nil, status.Errorf(
			codes.FailedPrecondition,
			"Talos version %s is not supported on this Omni instance as '--join-tokens-mode' is set to 'strict'",
			req.GetTalosVersion(),
		)
	}

	resp, err := h.provision(ctx, logger, provisionContext)
	if err != nil && status.Code(err) == codes.Unknown {
		logger.Error("failed to handle machine provision request", zap.Error(err))

		return nil, status.Error(codes.Internal, "internal server error")
	}

	return resp, err
}

type res interface {
	generic.ResourceWithRD
	TypedSpec() *protobuf.ResourceSpec[specs.SiderolinkSpec, *specs.SiderolinkSpec]
}

func updateAnnotations(res resource.Resource, annotationsToAdd []string, annotationsToRemove []string) {
	for _, annotation := range annotationsToAdd {
		res.Metadata().Annotations().Set(annotation, "")
	}

	for _, annotation := range annotationsToRemove {
		res.Metadata().Annotations().Delete(annotation)
	}
}

// newLink creates the link resource (PendingMachine/Link).
func newLink[T res](provisionContext *provisionContext,
	annotationsToAdd []string, annotationsToRemove []string,
) (T, error) {
	var (
		zero T
		id   string
	)

	rd := zero.ResourceDefinition()

	if rd.Type == siderolinkres.LinkType {
		id = provisionContext.request.NodeUuid
	} else {
		id = provisionContext.request.NodePublicKey
	}

	var (
		res resource.Resource
		err error
	)

	res, err = protobuf.CreateResource(rd.Type)
	if err != nil {
		return zero, err
	}

	*res.Metadata() = resource.NewMetadata(rd.DefaultNamespace, rd.Type, id, resource.VersionUndefined)

	link, ok := res.(T)
	if !ok {
		return zero, fmt.Errorf("incorrect resource type")
	}

	if provisionContext.token != nil {
		if value, ok := provisionContext.token.ExtraData[omni.LabelInfraProviderID]; ok {
			link.Metadata().Labels().Set(omni.LabelInfraProviderID, value)
		}

		if value, ok := provisionContext.token.ExtraData[omni.LabelMachineRequest]; ok {
			link.Metadata().Labels().Set(omni.LabelMachineRequest, value)
		}
	}

	link.TypedSpec().Value, err = generateLinkSpec(provisionContext, rd.Type)
	if err != nil {
		return zero, err
	}

	if link.Metadata().Type() == siderolinkres.PendingMachineType {
		link.Metadata().Labels().Set(omni.MachineUUID, provisionContext.request.NodeUuid)
	}

	updateAnnotations(res, annotationsToAdd, annotationsToRemove)

	return link, nil
}

func updateNodeUniqueToken(ctx context.Context, logger *zap.Logger, st state.State, provisionContext *provisionContext) error {
	return safe.StateModify(
		ctx, st, siderolinkres.NewNodeUniqueToken(provisionContext.request.NodeUuid),
		func(res *siderolinkres.NodeUniqueToken) error {
			defer func() {
				res.TypedSpec().Value.Token = provisionContext.request.GetNodeUniqueToken()
			}()

			if res.TypedSpec().Value.Token == "" {
				return nil
			}

			linkNodeUniqueToken, err := jointoken.ParseNodeUniqueToken(res.TypedSpec().Value.Token)
			if err != nil {
				return err
			}

			if linkNodeUniqueToken.Equal(provisionContext.requestNodeUniqueToken) ||
				!provisionContext.forceValidNodeUniqueToken && provisionContext.requestNodeUniqueToken.IsSameFingerprint(linkNodeUniqueToken) {
				logger.Debug("overwrite the existing node unique token")

				return nil
			}

			// the token has the same fingerprint, but the random part doesn't match
			// return the error
			// this case might happen if there is a hardware failure, so that the node
			// has lost it's META partition contents
			if linkNodeUniqueToken.IsSameFingerprint(provisionContext.requestNodeUniqueToken) {
				logger.Warn("machine connection rejected: the machine has the correct fingerprint, but the random token part doesn't match")

				return status.Error(codes.PermissionDenied, "unauthorized")
			}

			return errUUIDConflict
		},
	)
}

func updateResource[T res](ctx context.Context, logger *zap.Logger,
	st state.State, provisionContext *provisionContext, r T, annotationsToAdd []string, annotationsToRemove []string,
) (T, error) {
	return safe.StateUpdateWithConflicts(ctx, st, r.Metadata(), func(link T) error {
		s := link.TypedSpec().Value

		if link.Metadata().Type() == siderolinkres.PendingMachineType {
			link.Metadata().Annotations().Set("timestamp", time.Now().String())
		}

		var err error

		if link.Metadata().Type() == siderolinkres.LinkType && s.NodePublicKey != provisionContext.request.NodePublicKey {
			var nodeAddress string

			if nodeAddress, err = newKeyNodeAddress(provisionContext); err != nil {
				return err
			}

			logger.Info("assigned a new node address for the new Wireguard key",
				zap.String("machine", link.Metadata().ID()),
				zap.String("node_address", nodeAddress),
				zap.String("previous_node_address", s.NodeSubnet),
			)

			s.NodeSubnet = nodeAddress
		}

		s.NodePublicKey = provisionContext.request.NodePublicKey

		s.TalosVersion = provisionContext.request.GetTalosVersion()
		s.PresharedKeySupported = provisionContext.request.GetPresharedKeySupported()

		s.VirtualAddrport, err = resolveVirtualAddrPort(provisionContext)
		if err != nil {
			return err
		}

		updateAnnotations(link, annotationsToAdd, annotationsToRemove)

		return nil
	})
}

func (h *ProvisionHandler) provision(ctx context.Context, logger *zap.Logger, provisionContext *provisionContext) (*pb.ProvisionResponse, error) {
	logger = logger.With(
		zap.Bool("node_unique_tokens_enabled", provisionContext.nodeUniqueTokensEnabled),
		zap.Bool("supports_secure_join_tokens", provisionContext.supportsSecureJoinTokens),
		zap.Bool("has_valid_join_token", provisionContext.hasValidJoinToken),
		zap.Bool("has_link_node_unique_token", provisionContext.linkNodeUniqueToken != nil),
	)

	// legacy flow, let it join unconditionally
	if !provisionContext.nodeUniqueTokensEnabled || !provisionContext.supportsSecureJoinTokens {
		if !provisionContext.isAuthorizedLegacyJoin() {
			logger.Warn("machine is not allowed to join using legacy join flow")

			return nil, status.Error(codes.PermissionDenied, "unauthorized")
		}

		return establishLink[*siderolinkres.Link](ctx, h, logger, provisionContext, nil, nil)
	}

	if !provisionContext.isAuthorizedSecureFlow() {
		logger.Warn("machine is not allowed to join using secure join flow")

		return nil, status.Error(codes.PermissionDenied, "unauthorized")
	}

	// if the token is not generated and the node supports secure join tokens
	// put the machine into the limbo state by creating the pending machine resource
	// the controller will then pick it up and create a wireguard peer for it
	if provisionContext.requestNodeUniqueToken == nil {
		return establishLink[*siderolinkres.PendingMachine](ctx, h, logger, provisionContext, nil, nil)
	}

	annotationsToAdd := []string{}
	annotationsToRemove := []string{}

	switch {
	// the token was wiped, reset the link annotation until Talos gets installed again
	case provisionContext.tokenWasWiped:
		annotationsToRemove = append(annotationsToRemove, siderolinkres.ForceValidNodeUniqueToken)
	// if we detected that Talos installed during provision
	// mark the link with the annotation to block using the link without the unique node token
	case provisionContext.forceValidNodeUniqueToken:
		annotationsToAdd = append(annotationsToAdd, siderolinkres.ForceValidNodeUniqueToken)
	}

	response, err := establishLink[*siderolinkres.Link](ctx, h, logger, provisionContext, annotationsToAdd, annotationsToRemove)
	if err != nil {
		if errors.Is(err, errUUIDConflict) {
			logger.Info("detected UUID conflict", zap.String("peer", provisionContext.request.NodePublicKey))

			// link is there, but the token doesn't match and the fingerprint differs, keep the machine in the limbo state
			// mark pending machine as having the UUID conflict, PendingMachineStatus controller should inject the new UUID
			// and the machine will re-join
			provisionContext.uuidConflict = true

			return establishLink[*siderolinkres.PendingMachine](ctx, h, logger, provisionContext, []string{siderolinkres.PendingMachineUUIDConflict}, nil)
		}

		return nil, err
	}

	return response, nil
}

// createWithRegistrationLimit creates the resource, checking the registration limit for new Link resources under the registration mutex to prevent concurrent provisions from exceeding the limit.
func (h *ProvisionHandler) createWithRegistrationLimit(ctx context.Context, r resource.Resource, provisionContext *provisionContext) error {
	isNewLink := provisionContext.link == nil && r.Metadata().Type() == siderolinkres.LinkType

	if isNewLink && h.maxRegisteredMachines > 0 {
		h.registrationMu.Lock()
		defer h.registrationMu.Unlock()

		links, err := safe.ReaderListAll[*siderolinkres.Link](ctx, h.state)
		if err != nil {
			return err
		}

		if uint32(links.Len()) >= h.maxRegisteredMachines {
			return status.Errorf(codes.ResourceExhausted, "machine registration limit reached: %d/%d machines registered", links.Len(), h.maxRegisteredMachines)
		}
	}

	return h.state.Create(ctx, r)
}

func (h *ProvisionHandler) removePendingMachine(ctx context.Context, pendingMachine *siderolinkres.PendingMachine) error {
	ctx, cancel := context.WithTimeout(ctx, time.Second*5)
	defer cancel()

	ready, err := h.state.Teardown(ctx, pendingMachine.Metadata())
	if err != nil {
		if state.IsNotFoundError(err) {
			return nil
		}

		return nil
	}

	if !ready {
		return nil
	}

	err = h.state.Destroy(ctx, pendingMachine.Metadata())
	if err != nil {
		if state.IsNotFoundError(err) {
			return nil
		}

		return err
	}

	h.logger.Info("cleaned up the pending machine link after grace period", pendingMachineFields(pendingMachine)...)

	return nil
}

// pendingMachineFields describes a pending machine in the logs: it is keyed by the node public key,
// so the machine ID is only available as a label.
func pendingMachineFields(pendingMachine *siderolinkres.PendingMachine) []zap.Field {
	machineID, _ := pendingMachine.Metadata().Labels().Get(omni.MachineUUID)

	return []zap.Field{
		zap.String("machine", machineID),
		zap.String("peer_key", pendingMachine.Metadata().ID()),
	}
}

// removeMachineRequestOfAnotherProvider removes the machine request label which came from the join token, unless the machine request
// is of the infra provider in the same token. The label binds the machine to the machine request.
func removeMachineRequestOfAnotherProvider(ctx context.Context, st state.State, link resource.Resource) error {
	machineRequestID, ok := link.Metadata().Labels().Get(omni.LabelMachineRequest)
	if !ok {
		return nil
	}

	machineRequest, err := safe.ReaderGetByID[*infra.MachineRequest](ctx, st, machineRequestID)
	if err != nil && !state.IsNotFoundError(err) {
		return err
	}

	if machineRequest != nil {
		requestProviderID, _ := machineRequest.Metadata().Labels().Get(omni.LabelInfraProviderID)
		linkProviderID, _ := link.Metadata().Labels().Get(omni.LabelInfraProviderID)

		if requestProviderID != "" && requestProviderID == linkProviderID {
			return nil
		}
	}

	link.Metadata().Labels().Delete(omni.LabelMachineRequest)

	return nil
}

func establishLink[T res](ctx context.Context, h *ProvisionHandler, logger *zap.Logger, provisionContext *provisionContext,
	annotationsToAdd []string, annotationsToRemove []string,
) (*pb.ProvisionResponse, error) {
	st := h.state

	link, err := newLink[T](provisionContext, annotationsToAdd, annotationsToRemove)
	if err != nil {
		return nil, err
	}

	if err = removeMachineRequestOfAnotherProvider(ctx, st, link); err != nil {
		return nil, err
	}

	if provisionContext.requestNodeUniqueToken != nil {
		link.Metadata().Annotations().Set(omni.CreatedWithUniqueToken, "")

		if link.Metadata().Type() == siderolinkres.LinkType {
			if err = updateNodeUniqueToken(ctx, logger, st, provisionContext); err != nil {
				return nil, err
			}
		}
	}

	if infraProviderID, ok := link.Metadata().Labels().Get(omni.LabelInfraProviderID); ok {
		logger.Debug("the link is originating from an infra provider", zap.String("infra_provider_id", infraProviderID))
		// the link is originating from an infra provider, reject the request if the infra provider doesn't exist or being deleted
		infraProvider, infraErr := safe.ReaderGetByID[*infra.Provider](ctx, st, infraProviderID)
		if infraErr != nil && !state.IsNotFoundError(infraErr) {
			logger.Warn("failed to fetch infra provider", zap.String("infra_provider_id", infraProviderID), zap.Error(infraErr))

			return nil, status.Errorf(codes.Internal, "failed to fetch infra provider %s", infraProviderID)
		}

		if infraProvider == nil || infraProvider.Metadata().Phase() != resource.PhaseRunning {
			logger.Warn("the infra provider is being deleted or doesn't exist", zap.String("infra_provider_id", infraProviderID))

			return nil, status.Errorf(codes.NotFound, "the infra provider is being deleted or doesn't exist")
		}
	}

	linkCreated := true

	if err = h.createWithRegistrationLimit(ctx, link, provisionContext); err != nil {
		if !state.IsConflictError(err) {
			return nil, err
		}

		linkCreated = false

		link, err = updateResource(ctx, logger, st, provisionContext, link, annotationsToAdd, annotationsToRemove)
		if err != nil {
			if state.IsPhaseConflictError(err) {
				return nil, status.Errorf(codes.AlreadyExists, "the machine with the same UUID is already registered in Omni and is in the tearing down phase")
			}

			return nil, err
		}
	}

	if link.Metadata().Type() == siderolinkres.LinkType {
		if err = recordJoinedMachine(ctx, st, logger, provisionContext, link.Metadata().ID(), linkCreated); err != nil {
			return nil, err
		}
	}

	return genProvisionResponse(ctx, logger, st, provisionContext, link, link.TypedSpec().Value)
}

// recordJoinedMachine stores what the join token said about a machine which has just got its Link:
// the initial labels, and which join token it joined with.
func recordJoinedMachine(ctx context.Context, st state.State, logger *zap.Logger, provisionContext *provisionContext,
	machineID string, linkCreated bool,
) error {
	// the labels are seeded only when the machine first registers: from then on they are the user's,
	// and they may well have deleted them - the UI destroys the resource outright when the last
	// label is removed
	if linkCreated && provisionContext.token != nil {
		if err := seedMachineLabels(ctx, st, logger, machineID, provisionContext.token.Labels); err != nil {
			return err
		}
	}

	// record the ID of the join token, not the string the machine sent: a signed token is a whole
	// encoded blob, which would never match a JoinToken and would leave the machine out of that
	// token's use count
	tokenID := provisionContext.resolvedJoinTokenID
	if tokenID == "" {
		tokenID = provisionContext.request.GetJoinToken()
	}

	return safe.StateModify(ctx, st, siderolinkres.NewJoinTokenUsage(machineID), func(res *siderolinkres.JoinTokenUsage) error {
		res.TypedSpec().Value.TokenId = tokenID

		return nil
	})
}

// seedMachineLabels turns the labels carried by the join token into the user editable
// MachineLabels resource.
//
// The resource is created without an owner, so from here on the labels belong to the user. The
// caller only seeds when the Link was just created, which is the once-per-registration scope:
// LinkCleanupController tears MachineLabels down together with the Link, so a machine removed from
// Omni and joining again is seeded afresh, while a reboot never re-adds what the user has removed
// since - the UI destroys the resource outright when the last label is deleted.
func seedMachineLabels(ctx context.Context, st state.State, logger *zap.Logger, machineID string, labels map[string]string) error {
	if len(labels) == 0 {
		return nil
	}

	machineLabels := omni.NewMachineLabels(machineID)

	// drops anything system prefixed: the encoder rejects those, but a token is only as
	// trustworthy as whoever holds the join token secret
	helpers.CopyUserLabels(machineLabels, labels)

	seeded := machineLabels.Metadata().Labels().Raw()
	if len(seeded) == 0 {
		return nil
	}

	if err := st.Create(ctx, machineLabels); err != nil {
		// the caller already scopes this to a freshly created Link, so normally nothing is here.
		// A resource can still be created out of band for a machine which has not joined yet, and
		// those labels are the user's: leave them alone rather than failing the join.
		if state.IsConflictError(err) {
			logger.Info("machine labels already exist, the join token labels are not applied")

			return nil
		}

		return err
	}

	logger.Info("seeded the machine labels from the join token", zap.Any("labels", seeded))

	return nil
}

func genProvisionResponse(ctx context.Context, logger *zap.Logger, st state.State,
	provisionContext *provisionContext, link resource.Resource, spec *specs.SiderolinkSpec,
) (*pb.ProvisionResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Second*5)
	defer cancel()

	logger.Debug("waiting for the Wireguard peer to be created", zap.String("link", link.Metadata().String()))

	_, err := st.WatchFor(
		ctx,
		siderolinkres.NewLinkStatus(link).Metadata(),
		state.WithPhases(resource.PhaseRunning),
		state.WithCondition(func(r resource.Resource) (bool, error) {
			return !resource.IsTombstone(r), nil
		}),
	)
	if err != nil {
		return nil, fmt.Errorf("timed out waiting for the wireguard peer to be created on Omni side %w", err)
	}

	wgConfig := provisionContext.siderolinkConfig.TypedSpec().Value

	endpoint := wgConfig.WireguardEndpoint
	if wgConfig.AdvertisedEndpoint != "" {
		endpoint = wgConfig.AdvertisedEndpoint
	}

	// If the virtual address is set, use it as the endpoint to prevent the client from connecting to the actual WG endpoint
	if spec.VirtualAddrport != "" {
		endpoint = spec.VirtualAddrport
	}

	endpoints := strings.Split(endpoint, ",")

	logger.Debug(
		"generated response",
		zap.String("node_address", spec.NodeSubnet),
		zap.String("public_key", wgConfig.PublicKey),
		zap.String("grpc_addr_port", spec.VirtualAddrport),
		zap.Bool("grpc_tunnel_mode", spec.VirtualAddrport != ""),
	)

	resp := &pb.ProvisionResponse{
		ServerEndpoint:    pb.MakeEndpoints(endpoints...),
		ServerPublicKey:   wgConfig.PublicKey,
		NodeAddressPrefix: spec.NodeSubnet,
		ServerAddress:     wgConfig.ServerAddress,
		GrpcPeerAddrPort:  spec.VirtualAddrport,
	}

	if spec.PresharedKeySupported {
		presharedKey, err := PresharedKey(wgConfig.PresharedKeySeed, spec.NodePublicKey)
		if err != nil {
			return nil, err
		}

		resp.PresharedKey = presharedKey.String()
	}

	return resp, nil
}

func generateLinkSpec(provisionContext *provisionContext, resourceType resource.Type) (*specs.SiderolinkSpec, error) {
	var nodeAddress string

	switch {
	// A pending machine might be a different machine which reports the same UUID, and taking the link address would take
	// the route away from the live machine. It is safe only with the same Wireguard key, as both then share a single peer.
	case provisionContext.link != nil && !provisionContext.uuidConflict &&
		(resourceType == siderolinkres.LinkType || provisionContext.link.TypedSpec().Value.NodePublicKey == provisionContext.request.NodePublicKey):
		nodeAddress = provisionContext.link.TypedSpec().Value.NodeSubnet
	case provisionContext.pendingMachine != nil:
		nodeAddress = provisionContext.pendingMachine.TypedSpec().Value.NodeSubnet
	default:
		var err error

		if nodeAddress, err = generateNodeAddress(provisionContext); err != nil {
			return nil, err
		}
	}

	pubKey, err := wgtypes.ParseKey(provisionContext.request.NodePublicKey)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, fmt.Sprintf("error parsing Wireguard key: %s", err))
	}

	virtualAddrPort, err := resolveVirtualAddrPort(provisionContext)
	if err != nil {
		return nil, err
	}

	return &specs.SiderolinkSpec{
		NodeSubnet:      nodeAddress,
		NodePublicKey:   pubKey.String(),
		VirtualAddrport: virtualAddrPort,
		Connected:       true,
		TalosVersion:    provisionContext.request.GetTalosVersion(),

		PresharedKeySupported: provisionContext.request.GetPresharedKeySupported(),
	}, nil
}

// newKeyNodeAddress returns the address of a link whose machine joins with a new Wireguard key.
//
// A pending machine with that key shares its Wireguard peer with the link, so the link takes its address.
func newKeyNodeAddress(provisionContext *provisionContext) (string, error) {
	if provisionContext.pendingMachine != nil {
		return provisionContext.pendingMachine.TypedSpec().Value.NodeSubnet, nil
	}

	return generateNodeAddress(provisionContext)
}

func generateNodeAddress(provisionContext *provisionContext) (string, error) {
	nodePrefix := netip.MustParsePrefix(provisionContext.siderolinkConfig.TypedSpec().Value.Subnet)

	addr, err := wireguard.GenerateRandomNodeAddr(nodePrefix)
	if err != nil {
		return "", fmt.Errorf("error generating random node address: %w", err)
	}

	return addr.String(), nil
}

// resolveVirtualAddrPort returns the virtual address-port for the machine's WireGuard peer.
//
// The virtual address-port should not change when transitioning from PendingMachine to Link,
// so we try to preserve it in that specific case.
//
// Other than that, we should be changing the virtual address-port every time the machine goes
// via provisioning flow to workaround a bug in Talos (https://github.com/siderolabs/talos/pull/14335).
func resolveVirtualAddrPort(provisionContext *provisionContext) (string, error) {
	if !provisionContext.useWireguardOverGRPC {
		return "", nil
	}

	if provisionContext.pendingMachine != nil {
		spec := provisionContext.pendingMachine.TypedSpec().Value

		if spec.NodePublicKey == provisionContext.request.NodePublicKey && spec.VirtualAddrport != "" {
			return spec.VirtualAddrport, nil
		}
	}

	return generateVirtualAddrPort()
}

func generateVirtualAddrPort() (string, error) {
	generated, err := wireguard.GenerateRandomNodeAddr(wireguard.VirtualNetworkPrefix())
	if err != nil {
		return "", fmt.Errorf("error generating random virtual node address: %w", err)
	}

	return net.JoinHostPort(generated.Addr().String(), "50889"), nil
}

//nolint:gocyclo,cyclop
func (h *ProvisionHandler) buildProvisionContext(ctx context.Context, logger *zap.Logger, req *pb.ProvisionRequest) (*provisionContext, error) {
	link, err := safe.StateGetByID[*siderolinkres.Link](ctx, h.state, req.NodeUuid)
	if err != nil && !state.IsNotFoundError(err) {
		return nil, err
	}

	siderolinkConfig, err := safe.ReaderGetByID[*siderolinkres.Config](ctx, h.state, siderolinkres.ConfigID)
	if err != nil {
		return nil, err
	}

	var (
		requestNodeUniqueToken *jointoken.NodeUniqueToken
		linkNodeUniqueToken    *jointoken.NodeUniqueToken
		pendingMachineStatus   *siderolinkres.PendingMachineStatus
		nodeUniqueToken        *siderolinkres.NodeUniqueToken
		forceValidUniqueToken  bool
		tokenWasWiped          bool
	)

	nodeUniqueToken, err = safe.ReaderGetByID[*siderolinkres.NodeUniqueToken](ctx, h.state, req.NodeUuid)
	if err != nil && !state.IsNotFoundError(err) {
		return nil, err
	}

	requestJoinToken, resolvedJoinTokenID, err := h.getJoinToken(ctx, logger, req.GetJoinToken())
	if err != nil {
		return nil, err
	}

	talosVersion := "1.5.0"

	if req.TalosVersion != nil {
		talosVersion = *req.TalosVersion
	}

	pendingMachine, err := safe.ReaderGetByID[*siderolinkres.PendingMachine](ctx, h.state, req.NodePublicKey)
	if err != nil && !state.IsNotFoundError(err) {
		return nil, err
	}

	if uniqueToken := req.GetNodeUniqueToken(); uniqueToken != "" {
		requestNodeUniqueToken, err = jointoken.ParseNodeUniqueToken(uniqueToken)
		if err != nil {
			return nil, err
		}
	}

	grpcTunnelConfig, err := safe.ReaderGetByID[*siderolinkres.GRPCTunnelConfig](ctx, h.state, req.NodeUuid)
	if err != nil && !state.IsNotFoundError(err) {
		return nil, err
	}

	useWireguardOverGRPC := req.GetWireguardOverGrpc()
	if grpcTunnelConfig != nil {
		useWireguardOverGRPC = grpcTunnelConfig.TypedSpec().Value.Enabled
	}

	if h.forceWireguardOverGRPC {
		useWireguardOverGRPC = true
	}

	if pendingMachine != nil {
		pendingMachineStatus, err = safe.StateWatchFor[*siderolinkres.PendingMachineStatus](
			ctx,
			h.state,
			siderolinkres.NewPendingMachineStatus(pendingMachine.Metadata().ID()).Metadata(),
			state.WithPhases(resource.PhaseRunning),
			state.WithCondition(func(r resource.Resource) (bool, error) {
				return !resource.IsTombstone(r), nil
			}),
		)
		if err != nil {
			return nil, err
		}

		forceValidUniqueToken = pendingMachineStatus.TypedSpec().Value.TalosInstalled
	}

	if nodeUniqueToken != nil {
		if link != nil {
			_, forceValidUniqueToken = link.Metadata().Annotations().Get(siderolinkres.ForceValidNodeUniqueToken)
		}

		linkNodeUniqueToken, err = jointoken.ParseNodeUniqueToken(nodeUniqueToken.TypedSpec().Value.Token)
		if err != nil {
			return nil, err
		}

		var machineStatus *infra.MachineStatus

		machineStatus, err = safe.ReaderGetByID[*infra.MachineStatus](ctx, h.state, req.NodeUuid)
		if err != nil && !state.IsNotFoundError(err) {
			return nil, err
		}

		if nodeUniqueTokenWasWiped(machineStatus, nodeUniqueToken.TypedSpec().Value.Token) {
			forceValidUniqueToken = false

			tokenWasWiped = true
		}
	}

	return &provisionContext{
		siderolinkConfig:          siderolinkConfig,
		link:                      link,
		pendingMachine:            pendingMachine,
		pendingMachineStatus:      pendingMachineStatus,
		token:                     requestJoinToken,
		resolvedJoinTokenID:       resolvedJoinTokenID,
		request:                   req,
		requestNodeUniqueToken:    requestNodeUniqueToken,
		linkNodeUniqueToken:       linkNodeUniqueToken,
		forceValidNodeUniqueToken: forceValidUniqueToken,
		tokenWasWiped:             tokenWasWiped,
		hasValidJoinToken:         requestJoinToken != nil,
		hasValidNodeUniqueToken:   linkNodeUniqueToken.Equal(requestNodeUniqueToken),
		nodeUniqueTokensEnabled:   h.joinTokenMode != config.SiderolinkServiceJoinTokensModeLegacy,
		supportsSecureJoinTokens:  siderolink.SupportsSecureJoinTokens(talosVersion),
		useWireguardOverGRPC:      useWireguardOverGRPC,
	}, nil
}

// nodeUniqueTokenWasWiped reports whether the infra provider wiped the machine while it had the given node unique token.
func nodeUniqueTokenWasWiped(machineStatus *infra.MachineStatus, token string) bool {
	if machineStatus == nil {
		return false
	}

	wiped := machineStatus.TypedSpec().Value.WipedNodeUniqueToken

	// a wipe status written by an older version holds the token itself
	return wiped == jointoken.HashNodeUniqueToken(token) || wiped == token
}

// validateTokenWithExtraData verifies the signature of a token which carries extra data.
//
// It returns the validated token, and the ID of the JoinToken resource which signed it when that
// is known. The ID is empty for provider tokens: those are signed with the per provider secret,
// which is not a JoinToken of its own.
func (h *ProvisionHandler) validateTokenWithExtraData(
	ctx context.Context, logger *zap.Logger, linkToken jointoken.JoinToken,
) (*jointoken.JoinToken, string, error) {
	var (
		// secret is the value the signature is verified against
		secret string
		// resolvedID is the ID of the JoinToken resource behind the secret, when there is one
		resolvedID string
	)

	providerID, isProviderToken := linkToken.ExtraData[omni.LabelInfraProviderID]

	switch {
	// starting from V2, a provider token is validated against the individual provider join token
	case isProviderToken && linkToken.Version != jointoken.Version1:
		providerJoinConfig, err := safe.ReaderGetByID[*siderolinkres.ProviderJoinConfig](ctx, h.state, providerID)
		if err != nil {
			if state.IsNotFoundError(err) {
				logger.Warn("machine join token rejected: the provider is not registered in the system", zap.Error(err))

				return nil, "", nil
			}

			return nil, "", err
		}

		secret = providerJoinConfig.TypedSpec().Value.JoinToken
	// starting from V3, a token points at the join token which signed it by its fingerprint,
	// which lets any join token carry extra data, not just the default one
	case linkToken.Version == jointoken.Version3 && linkToken.TokenFingerprint != "":
		var err error

		if secret, err = h.resolveJoinTokenByFingerprint(ctx, logger, linkToken); err != nil || secret == "" {
			return nil, "", err
		}

		resolvedID = secret
	default:
		defaultJoinToken, err := safe.ReaderGetByID[*siderolinkres.DefaultJoinToken](ctx, h.state, siderolinkres.DefaultJoinTokenID)
		if err != nil {
			return nil, "", err
		}

		var joinTokenStatus *siderolinkres.JoinTokenStatus

		joinTokenStatus, err = safe.ReaderGetByID[*siderolinkres.JoinTokenStatus](ctx, h.state, defaultJoinToken.TypedSpec().Value.TokenId)
		if err != nil {
			return nil, "", err
		}

		if joinTokenStatus.TypedSpec().Value.State != specs.JoinTokenStatusSpec_ACTIVE {
			logger.Warn("machine join token rejected: the default join token is not active")

			return nil, "", nil
		}

		secret = joinTokenStatus.Metadata().ID()

		// a provider token reaches this branch only on version 1, where it is signed with the
		// default token. Recording that ID would make MachineJoinConfigController re-encode the
		// config from the bare token, and NewJoinOptions defaults to version 2 - which the
		// provider branch would then validate against the provider secret and reject. Keep
		// recording the blob the machine presented instead.
		if !isProviderToken {
			resolvedID = secret
		}
	}

	if !linkToken.IsValid(secret) {
		return nil, "", nil
	}

	return &linkToken, resolvedID, nil
}

// resolveJoinTokenByFingerprint finds the join token which signed the data by its fingerprint.
//
// The fingerprint is a non-secret handle published as a label on JoinTokenStatus, so a machine can
// point at its join token without the secret ever being transmitted. It returns an empty string
// when no usable token matches, which the caller turns into a rejection.
func (h *ProvisionHandler) resolveJoinTokenByFingerprint(ctx context.Context, logger *zap.Logger, linkToken jointoken.JoinToken) (string, error) {
	statuses, err := safe.StateListAll[*siderolinkres.JoinTokenStatus](
		ctx,
		h.state,
		state.WithLabelQuery(resource.LabelEqual(siderolinkres.LabelJoinTokenFingerprint, linkToken.TokenFingerprint)),
	)
	if err != nil {
		return "", err
	}

	for status := range statuses.All() {
		// the fingerprint is truncated, so more than one token can match it: the signature decides
		if !linkToken.IsValid(status.Metadata().ID()) {
			continue
		}

		if status.TypedSpec().Value.State != specs.JoinTokenStatusSpec_ACTIVE {
			logger.Warn(
				"machine join token rejected: the join token is not active",
				zap.Stringer("join_token_state", status.TypedSpec().Value.State),
			)

			return "", nil
		}

		return status.Metadata().ID(), nil
	}

	logger.Warn("machine join token rejected: no join token matches the token fingerprint")

	return "", nil
}

// getJoinToken validates the join token coming from the machine, returning it together with the ID
// of the JoinToken resource it was validated against, when that is known.
func (h *ProvisionHandler) getJoinToken(ctx context.Context, logger *zap.Logger, tokenString string) (*jointoken.JoinToken, string, error) {
	if tokenString == "" {
		return nil, "", nil
	}

	var linkToken jointoken.JoinToken

	linkToken, err := jointoken.Parse(tokenString)
	if err != nil {
		logger.Warn("machine join token rejected: invalid join token", zap.Error(err))

		return nil, "", status.Errorf(codes.PermissionDenied, "invalid join token %s", err)
	}

	// verify the token against the default token or provider token if using v1 version
	if linkToken.Version != jointoken.VersionPlain {
		return h.validateTokenWithExtraData(ctx, logger, linkToken)
	}

	var tokenStatus *siderolinkres.JoinTokenStatus

	tokenStatus, err = safe.ReaderGetByID[*siderolinkres.JoinTokenStatus](ctx, h.state, tokenString)
	if err != nil && !state.IsNotFoundError(err) {
		return nil, "", err
	}

	if tokenStatus == nil || tokenStatus.TypedSpec().Value.State != specs.JoinTokenStatusSpec_ACTIVE {
		return nil, "", nil
	}

	return &linkToken, tokenStatus.Metadata().ID(), nil
}
