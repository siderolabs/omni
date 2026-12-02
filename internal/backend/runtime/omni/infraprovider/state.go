// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package infraprovider

import (
	"context"
	"slices"
	"strings"

	"github.com/cosi-project/runtime/pkg/resource"
	"github.com/cosi-project/runtime/pkg/safe"
	"github.com/cosi-project/runtime/pkg/state"
	"github.com/siderolabs/gen/channel"
	"go.uber.org/zap"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/siderolabs/omni/client/pkg/access/role"
	"github.com/siderolabs/omni/client/pkg/omni/resources"
	"github.com/siderolabs/omni/client/pkg/omni/resources/infra"
	"github.com/siderolabs/omni/client/pkg/omni/resources/omni"
	"github.com/siderolabs/omni/client/pkg/omni/resources/siderolink"
	"github.com/siderolabs/omni/client/pkg/panichandler"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/validated"
	"github.com/siderolabs/omni/internal/pkg/auth"
	"github.com/siderolabs/omni/internal/pkg/auth/actor"
)

// infraProviderResourceSuffix is the suffix of the infra provider specific resources.
//
// They must follow the pattern: <resource-type>.<infra-provider-id>.infraprovider.sidero.dev.
const infraProviderResourceSuffix = ".infraprovider.sidero.dev"

// State is a state implementation doing special handling of the infra-provider specific resources.
type State struct {
	persistentState state.CoreState
	ephemeralState  state.CoreState
	logger          *zap.Logger
}

// NewState creates a new State.
func NewState(persistentState, ephemeralState state.CoreState, logger *zap.Logger) *State {
	if logger == nil {
		logger = zap.NewNop()
	}

	return &State{
		persistentState: validated.NewState(persistentState, validationOptions()...),
		ephemeralState:  ephemeralState,
		logger:          logger,
	}
}

// Get implements state.CoreState interface.
func (st *State) Get(ctx context.Context, pointer resource.Pointer, option ...state.GetOption) (resource.Resource, error) {
	access, err := st.checkAccess(ctx, pointer.Namespace(), pointer.Type(), true)
	if err != nil {
		return nil, err
	}

	res, err := access.targetState.Get(ctx, pointer, option...)
	if err != nil {
		return nil, err
	}

	if access.infraProviderID == "" {
		return res, nil
	}

	if st.shouldSendResource(res, access.infraProviderID) {
		return res, nil
	}

	return nil, status.Errorf(codes.NotFound, "not found")
}

// List implements state.CoreState interface.
func (st *State) List(ctx context.Context, kind resource.Kind, option ...state.ListOption) (resource.List, error) {
	access, err := st.checkAccess(ctx, kind.Namespace(), kind.Type(), true)
	if err != nil {
		return resource.List{}, err
	}

	list, err := access.targetState.List(ctx, kind, option...)
	if err != nil {
		return resource.List{}, err
	}

	if access.infraProviderID == "" {
		return list, nil
	}

	filteredList := slices.DeleteFunc(list.Items, func(res resource.Resource) bool {
		return !st.shouldSendResource(res, access.infraProviderID)
	})

	return resource.List{Items: filteredList}, nil
}

// Create implements state.CoreState interface.
func (st *State) Create(ctx context.Context, resource resource.Resource, option ...state.CreateOption) error {
	access, err := st.checkAccess(ctx, resource.Metadata().Namespace(), resource.Metadata().Type(), false)
	if err != nil {
		return err
	}

	if access.infraProviderID == "" {
		return access.targetState.Create(ctx, resource, option...)
	}

	if access.config.readOnlyForProviders {
		return status.Errorf(codes.PermissionDenied, "infra providers are not allowed to create %q resources", resource.Metadata().Type())
	}

	if access.config.checkID {
		if resource.Metadata().ID() != access.infraProviderID {
			return status.Errorf(codes.InvalidArgument, "resource ID must match the infra provider ID %q", access.infraProviderID)
		}
	}

	if err = checkAssignedToProvider(ctx, access, resource); err != nil {
		return err
	}

	resource.Metadata().Labels().Set(omni.LabelInfraProviderID, access.infraProviderID)

	return access.targetState.Create(ctx, resource, option...)
}

// checkAssignedToProvider checks that a status which an infra provider creates is for a machine request or an infra machine
// which Omni assigned to that infra provider.
//
// A machine request status has the ID of its machine request, and an infra machine status the ID of its infra machine.
// Omni creates both of those, with the ID of the infra provider on them.
func checkAssignedToProvider(ctx context.Context, access accessCheckResult, res resource.Resource) error {
	var statusOf resource.Pointer

	switch res.Metadata().Type() {
	case infra.MachineRequestStatusType:
		statusOf = infra.NewMachineRequest(res.Metadata().ID()).Metadata()
	case infra.InfraMachineStatusType:
		statusOf = infra.NewMachine(res.Metadata().ID()).Metadata()
	default:
		return nil
	}

	assigned, err := access.targetState.Get(ctx, statusOf)
	if err != nil && !state.IsNotFoundError(err) {
		return err
	}

	if assigned != nil {
		if providerID, ok := assigned.Metadata().Labels().Get(omni.LabelInfraProviderID); ok && providerID == access.infraProviderID {
			return nil
		}
	}

	return status.Errorf(codes.PermissionDenied, "%s %q is not assigned to the infra provider %q", statusOf.Type(), statusOf.ID(), access.infraProviderID)
}

// Update implements state.CoreState interface.
func (st *State) Update(ctx context.Context, newResource resource.Resource, opts ...state.UpdateOption) error {
	access, err := st.checkAccess(ctx, newResource.Metadata().Namespace(), newResource.Metadata().Type(), false)
	if err != nil {
		return err
	}

	oldResource, err := access.targetState.Get(ctx, newResource.Metadata())
	if err != nil {
		return err
	}

	if access.infraProviderID == "" {
		return access.targetState.Update(ctx, newResource, opts...)
	}

	if access.config.readOnlyForProviders {
		if !st.resourcesAreEqual(oldResource, newResource) {
			return status.Errorf(codes.PermissionDenied, "infra providers are not allowed to update %q resources other than setting finalizers", newResource.Metadata().Type())
		}
	}

	oldResInfraProviderID, ok := oldResource.Metadata().Labels().Get(omni.LabelInfraProviderID)
	if ok && oldResInfraProviderID == access.infraProviderID {
		newResource.Metadata().Labels().Set(omni.LabelInfraProviderID, access.infraProviderID)

		return access.targetState.Update(ctx, newResource, opts...)
	}

	return status.Errorf(codes.NotFound, "not found")
}

func (st *State) resourcesAreEqual(res1, res2 resource.Resource) bool {
	var ignoreVersion resource.Version

	md1Copy := res1.Metadata().Copy()
	md2Copy := res2.Metadata().Copy()

	md1Copy.SetVersion(ignoreVersion)
	md2Copy.SetVersion(ignoreVersion)
	md1Copy.Finalizers().Set(resource.Finalizers{})
	md2Copy.Finalizers().Set(resource.Finalizers{})

	if !md1Copy.Equal(md2Copy) {
		return false
	}

	type equaler interface {
		Equal(any) bool
	}

	spec1 := res1.Spec()
	spec2 := res2.Spec()

	if spec1 == spec2 {
		return true
	}

	if res1.Spec() == nil || res2.Spec() == nil {
		return false
	}

	s1, ok := res1.Spec().(equaler)
	if !ok {
		return false
	}

	return s1.Equal(res2.Spec())
}

// Destroy implements state.CoreState interface.
func (st *State) Destroy(ctx context.Context, pointer resource.Pointer, option ...state.DestroyOption) error {
	access, err := st.checkAccess(ctx, pointer.Namespace(), pointer.Type(), false)
	if err != nil {
		return err
	}

	res, err := access.targetState.Get(ctx, pointer)
	if err != nil {
		return err
	}

	if access.infraProviderID == "" {
		return access.targetState.Destroy(ctx, pointer, option...)
	}

	if access.config.readOnlyForProviders {
		return status.Errorf(codes.PermissionDenied, "infra providers are not allowed to destroy %q resources", pointer.Type())
	}

	resInfraProviderID, ok := res.Metadata().Labels().Get(omni.LabelInfraProviderID)
	if ok && access.infraProviderID == resInfraProviderID {
		return access.targetState.Destroy(ctx, pointer, option...)
	}

	return status.Errorf(codes.NotFound, "not found")
}

// Watch implements state.CoreState interface.
func (st *State) Watch(ctx context.Context, pointer resource.Pointer, eventCh chan<- state.Event, option ...state.WatchOption) error {
	access, err := st.checkAccess(ctx, pointer.Namespace(), pointer.Type(), true)
	if err != nil {
		return err
	}

	if access.infraProviderID == "" {
		return access.targetState.Watch(ctx, pointer, eventCh, option...)
	}

	innerEventCh := st.filterEvents(ctx, access.infraProviderID, eventCh)

	return access.targetState.Watch(ctx, pointer, innerEventCh, option...)
}

// WatchKind implements state.CoreState interface.
func (st *State) WatchKind(ctx context.Context, kind resource.Kind, eventCh chan<- state.Event, option ...state.WatchKindOption) error {
	access, err := st.checkAccess(ctx, kind.Namespace(), kind.Type(), true)
	if err != nil {
		return err
	}

	if access.infraProviderID == "" {
		return access.targetState.WatchKind(ctx, kind, eventCh, option...)
	}

	innerEventCh := st.filterEvents(ctx, access.infraProviderID, eventCh)

	return access.targetState.WatchKind(ctx, kind, innerEventCh, option...)
}

// WatchKindAggregated implements state.CoreState interface.
func (st *State) WatchKindAggregated(ctx context.Context, kind resource.Kind, eventsCh chan<- []state.Event, option ...state.WatchKindOption) error {
	access, err := st.checkAccess(ctx, kind.Namespace(), kind.Type(), true)
	if err != nil {
		return err
	}

	if access.infraProviderID == "" {
		return access.targetState.WatchKindAggregated(ctx, kind, eventsCh, option...)
	}

	innerEventsCh := st.filterEventsAggregated(ctx, access.infraProviderID, eventsCh)

	return access.targetState.WatchKindAggregated(ctx, kind, innerEventsCh, option...)
}

type accessCheckResult struct {
	targetState     state.CoreState
	infraProviderID string
	config          resourceConfig
}

// CheckWriteAccess checks whether the caller can write resources of resType in ns.
func CheckWriteAccess(ctx context.Context, st state.CoreStateReader, ns resource.Namespace, resType resource.Type, verb state.Verb) error {
	access, err := checkAccess(ctx, st, ns, resType, false)
	if err != nil {
		return err
	}

	if verb == state.Create && access.infraProviderID != "" && access.config.readOnlyForProviders {
		return status.Errorf(codes.PermissionDenied, "infra providers are not allowed to create %q resources", resType)
	}

	return nil
}

func (st *State) checkAccess(ctx context.Context, ns resource.Namespace, resType resource.Type, isReadAccess bool) (accessCheckResult, error) {
	access, err := checkAccess(ctx, st, ns, resType, isReadAccess)
	if err != nil {
		return accessCheckResult{}, err
	}

	access.targetState = st.persistentState
	if access.config.ephemeral {
		access.targetState = st.ephemeralState
	}

	return access, nil
}

func checkAccess(ctx context.Context, st state.CoreStateReader, ns resource.Namespace, resType resource.Type, isReadAccess bool) (accessCheckResult, error) {
	config, ok := getResourceConfig(ns, resType)
	if !ok {
		return accessCheckResult{}, status.Errorf(codes.PermissionDenied, "internal error: resource %q is not an infra provider managed resource", resType)
	}

	if actor.ContextIsInternalActor(ctx) {
		return accessCheckResult{config: config}, nil
	}

	checkResult, err := auth.CheckGRPC(ctx, auth.WithRole(role.InfraProvider))
	if err != nil {
		return accessCheckResult{}, err
	}

	// if the role is exactly InfraProvider, additionally, check for the label match
	if checkResult.Role == role.InfraProvider {
		_, err = safe.StateGetByID[*infra.Provider](actor.MarkContextAsInternalActor(ctx), st, checkResult.InfraProviderID)
		if err != nil {
			if state.IsNotFoundError(err) {
				return accessCheckResult{}, status.Errorf(
					codes.PermissionDenied,
					"infra provider with name %q is not registered in the system",
					checkResult.InfraProviderID,
				)
			}

			return accessCheckResult{}, err
		}

		var checkLabel bool

		checkLabel, err = checkNamespaceAndType(ns, checkResult.InfraProviderID, resType)
		if err != nil {
			return accessCheckResult{}, err
		}

		// return the infra provider ID only for the resource live in a shared namespace, i.e., "infra-provider"
		// as their infra provider ID label needs to be checked.
		infraProviderID := ""
		if checkLabel {
			infraProviderID = checkResult.InfraProviderID
		}

		return accessCheckResult{
			infraProviderID: infraProviderID,
			config:          config,
		}, nil
	}

	// not an infra provider, run regular user checks

	if !isReadAccess {
		switch resType {
		case infra.ProviderType:
			// registering an infra provider admits a new identity, and deleting one revokes its access
			if checkResult.Role.Check(role.Admin) != nil {
				return accessCheckResult{}, status.Errorf(codes.PermissionDenied, "only admins are allowed to modify %q resources", resType)
			}
		case infra.MachineRequestType:
			if checkResult.Role.Check(role.Operator) != nil {
				return accessCheckResult{}, status.Errorf(codes.PermissionDenied, "only operators and admins are allowed to modify %q resources", resType)
			}
		default:
			return accessCheckResult{}, status.Errorf(codes.PermissionDenied, "users are not allowed to modify %q resources", resType)
		}
	}

	if config.onlyAdminCanRead && checkResult.Role != role.Admin {
		return accessCheckResult{}, status.Errorf(codes.PermissionDenied, "only admins are allowed to read %q resources", resType)
	}

	return accessCheckResult{config: config}, nil
}

func (st *State) filterEvents(ctx context.Context, infraProviderID string, eventCh chan<- state.Event) chan state.Event {
	innerEventCh := make(chan state.Event)

	panichandler.Go(func() {
		defer close(eventCh)

		for {
			select {
			case <-ctx.Done():
				return

			case event, ok := <-innerEventCh:
				if !ok {
					return
				}

				if st.shouldSendEvent(event, infraProviderID) {
					channel.SendWithContext(ctx, eventCh, event)
				}
			}
		}
	}, st.logger)

	return innerEventCh
}

func (st *State) filterEventsAggregated(ctx context.Context, infraProviderID string, eventsCh chan<- []state.Event) chan []state.Event {
	innerEventsCh := make(chan []state.Event)

	panichandler.Go(func() {
		defer close(eventsCh)

		for {
			select {
			case <-ctx.Done():
				return

			case events, ok := <-innerEventsCh:
				if !ok {
					return
				}

				filteredEvents := slices.DeleteFunc(events, func(event state.Event) bool {
					return !st.shouldSendEvent(event, infraProviderID)
				})

				channel.SendWithContext(ctx, eventsCh, filteredEvents)
			}
		}
	}, st.logger)

	return innerEventsCh
}

func (st *State) shouldSendEvent(event state.Event, infraProviderID string) bool {
	if event.Resource == nil {
		return true
	}

	switch event.Type {
	case state.Noop, state.Bootstrapped, state.Errored:
		return true
	case state.Created, state.Updated, state.Destroyed:
	}

	return st.shouldSendResource(event.Resource, infraProviderID)
}

func (st *State) shouldSendResource(res resource.Resource, infraProviderID string) bool {
	resInfraProviderID, ok := res.Metadata().Labels().Get(omni.LabelInfraProviderID)

	return ok && resInfraProviderID == infraProviderID
}

func checkNamespaceAndType(ns resource.Namespace, infraProviderID string, resType resource.Type) (checkLabel bool, err error) {
	switch ns {
	case resources.InfraProviderNamespace, resources.InfraProviderEphemeralNamespace:
		return true, nil
	}

	if resType == siderolink.LinkType {
		return true, nil
	}

	infraProviderSpecificNamespace := resources.InfraProviderSpecificNamespacePrefix + infraProviderID
	if ns == infraProviderSpecificNamespace {
		resTypeSuffix := "." + infraProviderID + infraProviderResourceSuffix

		if !strings.HasSuffix(resType, resTypeSuffix) {
			return false, status.Errorf(codes.InvalidArgument, "resources in namespace %q must have a type suffix %q", ns, resTypeSuffix)
		}

		return false, nil
	}

	return false, status.Errorf(codes.PermissionDenied, "namespace not allowed, must be one of: %s, %s, %s",
		resources.InfraProviderNamespace, resources.InfraProviderEphemeralNamespace, infraProviderSpecificNamespace)
}

// resourceConfig defines the resource-specific configuration to be validated by the state.
type resourceConfig struct {
	readOnlyForProviders bool
	ephemeral            bool
	checkID              bool
	onlyAdminCanRead     bool
}

// IsInfraProviderNamespace returns true if the resources in the given namespace are served by the infra provider state.
func IsInfraProviderNamespace(ns resource.Namespace) bool {
	return ns == resources.InfraProviderNamespace || ns == resources.InfraProviderEphemeralNamespace || strings.HasPrefix(ns, resources.InfraProviderSpecificNamespacePrefix)
}

// IsInfraProviderResource returns true if the given resource is an infra provider specific resource in a namespace served by the infra provider state.
//
// The namespace matters: the access to infra provider resources is checked by the infra provider state, so the same type in any other namespace
// must not be treated as one.
func IsInfraProviderResource(ns resource.Namespace, resType resource.Type) bool {
	if !IsInfraProviderNamespace(ns) {
		return false
	}

	_, isInfraProviderResource := getResourceConfig(ns, resType)

	return isInfraProviderResource
}

// getResourceConfig returns the configuration for the given resource type.
func getResourceConfig(ns resource.Namespace, resType resource.Type) (config resourceConfig, isInfraProviderResource bool) {
	if strings.HasPrefix(ns, resources.InfraProviderSpecificNamespacePrefix) {
		// the data a provider keeps in its own namespace is for the provider itself and for admins
		return resourceConfig{onlyAdminCanRead: true}, true
	}

	switch resType {
	case infra.MachineRegistrationType:
		return resourceConfig{
			readOnlyForProviders: true,
		}, true
	case infra.MachineRequestType:
		return resourceConfig{
			readOnlyForProviders: true,
		}, true
	case siderolink.ProviderJoinConfigType:
		return resourceConfig{
			readOnlyForProviders: true,
		}, true
	case infra.MachineRequestStatusType:
		return resourceConfig{}, true
	case infra.InfraMachineType:
		return resourceConfig{
			readOnlyForProviders: true,
		}, true
	case infra.InfraMachineStatusType:
		return resourceConfig{}, true
	case infra.InfraProviderStatusType:
		return resourceConfig{
			checkID: true,
		}, true
	case infra.InfraProviderHealthStatusType:
		return resourceConfig{
			ephemeral: ns == resources.InfraProviderEphemeralNamespace,
			checkID:   true,
		}, true
	case infra.ProviderType:
		return resourceConfig{
			checkID: true,
		}, true
	case infra.ConfigPatchRequestType:
		return resourceConfig{}, true
	case infra.BMCConfigType:
		return resourceConfig{
			onlyAdminCanRead:     true,
			readOnlyForProviders: true,
		}, true
	default:
		return resourceConfig{}, false
	}
}
