// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package omni

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/cosi-project/runtime/pkg/resource"
	"github.com/cosi-project/runtime/pkg/state"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/siderolabs/omni/client/pkg/cosi/labels"
	"github.com/siderolabs/omni/client/pkg/omni/resources"
	"github.com/siderolabs/omni/client/pkg/omni/resources/omni"
	"github.com/siderolabs/omni/client/pkg/omni/resources/siderolink"
	"github.com/siderolabs/omni/client/pkg/omni/resources/virtual"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/infraprovider"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/validated"
	"github.com/siderolabs/omni/internal/pkg/auth/actor"
	"github.com/siderolabs/omni/internal/pkg/authz"
	"github.com/siderolabs/omni/internal/pkg/authz/grants"
)

// authorizationValidationOptions returns the validation options which check the access of the caller to the resources.
//
// Each one finds out what the request is about (the type, the verb and the cluster the resource belongs to) and asks the authz package.
func authorizationValidationOptions(st state.State) []validated.StateOption {
	return slices.Concat([]validated.StateOption{
		validated.WithListValidations(
			func(ctx context.Context, kind resource.Kind, opt ...state.ListOption) error {
				var opts state.ListOptions

				for _, o := range opt {
					o(&opts)
				}

				if len(opts.LabelQueries) == 0 {
					return checkForKindAccess(ctx, st, state.List, kind, nil)
				}

				for _, query := range opts.LabelQueries {
					if err := checkForKindAccess(ctx, st, state.List, kind, query.Terms); err != nil {
						return err
					}
				}

				return nil
			},
		),
		validated.WithWatchKindValidations(
			func(ctx context.Context, kind resource.Kind, opt ...state.WatchKindOption) error {
				var opts state.WatchKindOptions

				for _, o := range opt {
					o(&opts)
				}

				if len(opts.LabelQueries) == 0 {
					return checkForKindAccess(ctx, st, state.Watch, kind, nil)
				}

				for _, query := range opts.LabelQueries {
					if err := checkForKindAccess(ctx, st, state.Watch, kind, query.Terms); err != nil {
						return err
					}
				}

				return nil
			},
		),
		validated.WithGetValidations(
			getValidation(st),
			labelsCompletionValidation(st),
		),
		validated.WithWatchValidations(watchValidation(st)),
		validated.WithCreateValidations(
			func(ctx context.Context, res resource.Resource, _ ...state.CreateOption) error {
				clusterID := clusterIDFromMetadata(res.Metadata())

				return checkAccess(ctx, st, state.Access{
					ResourceNamespace: res.Metadata().Namespace(),
					ResourceType:      res.Metadata().Type(),
					ResourceID:        res.Metadata().ID(),
					Verb:              state.Create,
				}, clusterID, false)
			},
		),
		validated.WithUpdateValidations(
			func(ctx context.Context, existingRes resource.Resource, newRes resource.Resource, _ ...state.UpdateOption) error {
				if existingRes == nil {
					// resource does not exist, decide whether to return NotFound or PermissionDenied based on the pointer
					newClusterID := clusterIDFromMetadata(newRes.Metadata())

					return checkAccess(ctx, st, state.Access{
						ResourceNamespace: newRes.Metadata().Namespace(),
						ResourceType:      newRes.Metadata().Type(),
						ResourceID:        newRes.Metadata().ID(),
						Verb:              state.Update,
					}, newClusterID, false)
				}

				existingClusterID := clusterIDFromMetadata(existingRes.Metadata())

				if err := checkAccess(ctx, st, state.Access{
					ResourceNamespace: existingRes.Metadata().Namespace(),
					ResourceType:      existingRes.Metadata().Type(),
					ResourceID:        existingRes.Metadata().ID(),
					Verb:              state.Update,
				}, existingClusterID, false); err != nil {
					// the caller has no update access to the type, but its operations can cover the fields this update changes
					if errors.Is(err, authz.ErrNoGrant) {
						return checkFieldUpdate(ctx, st, newRes, err)
					}

					return err
				}

				newClusterID := clusterIDFromMetadata(newRes.Metadata())

				// if this is a cluster-related resource and the ID has not changed, we don't need to do the same check again
				if newClusterID != "" && existingClusterID == newClusterID {
					return nil
				}

				return checkAccess(ctx, st, state.Access{
					ResourceNamespace: newRes.Metadata().Namespace(),
					ResourceType:      newRes.Metadata().Type(),
					ResourceID:        newRes.Metadata().ID(),
					Verb:              state.Update,
				}, newClusterID, false)
			},
		),
		validated.WithDestroyValidations(
			func(ctx context.Context, ptr resource.Pointer, res resource.Resource, _ ...state.DestroyOption) error {
				if res == nil {
					// resource does not exist, decide whether to return NotFound or PermissionDenied based on the pointer
					clusterID := clusterIDFromPointer(ptr)

					return checkAccess(ctx, st, state.Access{
						ResourceNamespace: ptr.Namespace(),
						ResourceType:      ptr.Type(),
						ResourceID:        ptr.ID(),
						Verb:              state.Destroy,
					}, clusterID, false)
				}

				clusterID := clusterIDFromMetadata(res.Metadata())

				return checkAccess(ctx, st, state.Access{
					ResourceNamespace: res.Metadata().Namespace(),
					ResourceType:      res.Metadata().Type(),
					ResourceID:        res.Metadata().ID(),
					Verb:              state.Destroy,
				}, clusterID, false)
			},
		),
	}, ownerValidationOptions())
}

// ownerValidationOptions returns the validation options which prevent the API callers from setting the owner of a resource.
//
// The owner is the controller managing the resource. A caller able to set it could modify the resources
// of every controller, and create resources which a controller then treats as its own.
func ownerValidationOptions() []validated.StateOption {
	return []validated.StateOption{
		validated.WithCreateValidations(
			func(ctx context.Context, res resource.Resource, opt ...state.CreateOption) error {
				var opts state.CreateOptions

				for _, o := range opt {
					o(&opts)
				}

				// the state sets the owner from the options, the resource usually has none yet
				if owner := res.Metadata().Owner(); owner != "" && owner != opts.Owner {
					return ownerMismatchError(owner, opts.Owner)
				}

				return checkOwner(ctx, opts.Owner)
			},
		),
		validated.WithUpdateValidations(
			func(ctx context.Context, _ resource.Resource, newRes resource.Resource, opt ...state.UpdateOption) error {
				var opts state.UpdateOptions

				for _, o := range opt {
					o(&opts)
				}

				if err := checkOwner(ctx, opts.Owner); err != nil {
					return err
				}

				// the state stores the owner of the updated resource as it is, so it must match the owner in the options
				if newRes.Metadata().Owner() != opts.Owner {
					return ownerMismatchError(newRes.Metadata().Owner(), opts.Owner)
				}

				return nil
			},
		),
		validated.WithDestroyValidations(
			func(ctx context.Context, _ resource.Pointer, _ resource.Resource, opt ...state.DestroyOption) error {
				var opts state.DestroyOptions

				for _, o := range opt {
					o(&opts)
				}

				return checkOwner(ctx, opts.Owner)
			},
		),
	}
}

func ownerMismatchError(resourceOwner, requestOwner string) error {
	return status.Errorf(codes.PermissionDenied, "the owner %q of the resource does not match the owner %q of the request", resourceOwner, requestOwner)
}

// checkOwner allows only Omni itself and the infra providers to set an owner.
//
// The infra providers run their controllers against this API.
func checkOwner(ctx context.Context, owner string) error {
	if owner == "" {
		return nil
	}

	if subject := grants.Subject(ctx); subject.Internal || subject.Provider {
		return nil
	}

	return status.Error(codes.PermissionDenied, "setting the owner of a resource is not allowed")
}

// getValidation checks a get of a resource, which is nil when it does not exist.
func getValidation(st state.State) validated.GetValidation {
	return func(ctx context.Context, ptr resource.Pointer, res resource.Resource, _ ...state.GetOption) error {
		// The ID in the request says which cluster it is about, also when the resource does not exist, so that the pointer
		// decides between NotFound and PermissionDenied. The resource is needed only for its cluster label. Its own ID can
		// differ from the one in the request: a KubernetesUsage is served with the UUID of the cluster after the cluster ID.
		clusterID := clusterIDFromPointer(ptr)
		if res != nil && authz.LookupResourceType(ptr.Type()).Cluster == authz.ClusterByLabel {
			clusterID = clusterIDFromMetadata(res.Metadata())
		}

		return checkRead(ctx, st, ptr, state.Get, clusterID)
	}
}

// watchValidation checks a watch of a single resource.
//
// It is the same check as for a get. The difference is what the two are given: a get validation receives the resource,
// a watch validation only the pointer to it. A resource which belongs to a cluster by its label has that cluster in
// its labels, so the resource is read here to find it.
func watchValidation(st state.State) validated.WatchValidation {
	return func(ctx context.Context, ptr resource.Pointer, _ ...state.WatchOption) error {
		clusterID := clusterIDFromPointer(ptr)

		if authz.LookupResourceType(ptr.Type()).Cluster == authz.ClusterByLabel {
			res, err := st.Get(actor.MarkContextAsInternalActor(ctx), ptr)
			if err != nil && !state.IsNotFoundError(err) {
				return err
			}

			if res != nil {
				clusterID = clusterIDFromMetadata(res.Metadata())
			}
		}

		return checkRead(ctx, st, ptr, state.Watch, clusterID)
	}
}

// checkRead checks a get or a watch of a single resource.
func checkRead(ctx context.Context, st state.State, ptr resource.Pointer, verb state.Verb, clusterID resource.ID) error {
	access := state.Access{
		ResourceNamespace: ptr.Namespace(),
		ResourceType:      ptr.Type(),
		ResourceID:        ptr.ID(),
		Verb:              verb,
	}

	err := checkAccess(ctx, st, access, clusterID, false)
	if !errors.Is(err, authz.ErrNoGrant) || authz.LookupResourceType(ptr.Type()).Cluster != authz.ClusterByMachine {
		return err
	}

	// the cluster of the machine is looked up only when the caller has no access to the machine without it
	machineID := machineIDOf(ptr)
	if machineID == "" {
		return err
	}

	clusterID, lookupErr := grants.ClusterOfMachine(ctx, st, machineID)
	if lookupErr != nil {
		return lookupErr
	}

	if clusterID == "" {
		return err
	}

	return checkAccess(ctx, st, access, clusterID, false)
}

// labelsCompletionValidation requires list access to the type a LabelsCompletion is for, as it is built from all resources of that type.
func labelsCompletionValidation(st state.State) validated.GetValidation {
	return func(ctx context.Context, ptr resource.Pointer, _ resource.Resource, _ ...state.GetOption) error {
		if ptr.Type() != virtual.LabelsCompletionType {
			return nil
		}

		return checkForKindAccess(ctx, st, state.List, resource.NewMetadata(resources.DefaultNamespace, ptr.ID(), "", resource.VersionUndefined), nil)
	}
}

// checkAccess checks the request of the caller in the context to the resource API.
func checkAccess(ctx context.Context, st state.State, access state.Access, clusterID resource.ID, requireAll bool) error {
	if !actor.ContextIsInternalActor(ctx) {
		if infraprovider.IsInfraProviderResource(access.ResourceNamespace, access.ResourceType) {
			// what an infra provider can do with its own resources is checked by the infra provider state
			if grants.Subject(ctx).Provider {
				return nil
			}

			return infraprovider.CheckUserAccess(ctx, st, access.ResourceNamespace, access.ResourceType, access.Verb)
		}

		if infraprovider.IsInfraProviderResource(resources.InfraProviderNamespace, access.ResourceType) {
			return status.Error(codes.PermissionDenied, "infra provider resources are only served in the infra provider namespaces")
		}
	}

	err := grants.CheckResource(ctx, st, authz.Target{
		Type:        access.ResourceType,
		Verb:        access.Verb,
		Cluster:     clusterID,
		AllClusters: requireAll,
	})

	// We treat MachineInstallDiskConfig as an exception here.
	//
	// This resource contains the install disk of a machine. It is a setting of a machine,
	// so normally only a user who manages machines can write it.
	//
	// A user who manages only some clusters does not manage machines. For example,
	// a user gets Operator on cluster-a from the access policy. This user adds machines
	// to cluster-a, and chooses the install disk of each machine while doing it.
	//
	// The config must be written before the machine is added to the cluster. This is because
	// Omni starts to install Talos as soon as the machine is in the cluster. At that moment
	// the machine is still in no cluster, so the user's access to cluster-a does not cover it.
	//
	// Without this exception, such a user could add a machine to a cluster,
	// but could not choose its install disk.
	//
	// Therefore, when the regular check finds no grant, we check the caller's access to clusters:
	//   - The machine is in no cluster: allowed when the caller can add machines to at least one cluster,
	//     and has the verb of the request on clusters with the same role.
	//   - The machine is in a cluster: allowed when the caller has access to that cluster.
	//
	// This is the only resource type where access to clusters gives access to a setting
	// of a machine which is in no cluster.
	//
	// Only a request for a single config is covered: a get, a watch of a single config, and the writes.
	// A list or a watch of all configs still requires read access to the settings of machines.
	if errors.Is(err, authz.ErrNoGrant) && access.ResourceType == omni.MachineInstallDiskConfigType && access.ResourceID != "" {
		return grants.CheckInstallDiskConfig(ctx, st, access.Verb, access.ResourceID)
	}

	return err
}

// checkForKindAccess checks a request for many resources of a type: a list, or a watch of the type.
//
// Such a request has no single resource to check. What it returns depends on its label query, so the query decides
// what the caller needs:
//   - a query for a single cluster needs access to that cluster
//   - a query for a single machine, on a type which holds settings of machines, needs access to the settings of machines
//   - any other query can return the resources of every cluster, so it needs access to all clusters
func checkForKindAccess(ctx context.Context, st state.State, verb state.Verb, kind resource.Kind, labelTerms []resource.LabelTerm) error {
	clusterID := ""
	requireAll := false

	if isClusterRelatedType(kind.Type()) {
		// a query which is not for a single cluster leaves the ID empty
		if id, err := labels.ExactValue(labelTerms, omni.LabelCluster); err == nil {
			clusterID = id
		}

		requireAll = clusterID == ""

		// Some types hold both resources of clusters and settings of machines, e.g., a config patch can be for a cluster or for a machine.
		// The ones for a machine have the machine label and no cluster label.
		// So a query for a single machine on such a type asks for the settings of that machine, and not for the resources of all clusters.
		machineID, err := labels.ExactValue(labelTerms, omni.LabelMachine)
		isForSingleMachine := err == nil && machineID != ""
		holdsMachineSettings := authz.LookupResourceType(kind.Type()).GroupWithoutCluster == authz.MachineManagement

		if requireAll && isForSingleMachine && holdsMachineSettings {
			requireAll = false
		}
	}

	return checkAccess(ctx, st, state.Access{
		ResourceNamespace: kind.Namespace(),
		ResourceType:      kind.Type(),
		Verb:              verb,
	}, clusterID, requireAll)
}

// isClusterRelatedType reports whether a list of the type can be limited to a cluster.
func isClusterRelatedType(typ resource.Type) bool {
	relation := authz.LookupResourceType(typ).Cluster

	return relation == authz.ClusterByID || relation == authz.ClusterByLabel
}

// machineIDOf returns the ID of the machine a resource of a ClusterByMachine type is for, empty when it is for no machine.
func machineIDOf(ptr resource.Pointer) resource.ID {
	if ptr.Type() != siderolink.LinkStatusType {
		return ptr.ID()
	}

	// LinkStatus needs special handling, because its ID is not the ID of the machine: it also contains the type of
	// the resource it is the status of. Only the LinkStatus of a Link is for a machine which can be in a cluster,
	// the one of a PendingMachine is for a machine which is not accepted yet.
	id, typ, _ := siderolink.ParseLinkStatusID(ptr.ID())
	if typ != siderolink.LinkType {
		return ""
	}

	return id
}

func clusterIDFromMetadata(resMD *resource.Metadata) resource.ID {
	switch authz.LookupResourceType(resMD.Type()).Cluster {
	case authz.ClusterByID:
		return resMD.ID()
	case authz.ClusterByLabel:
		cluster, _ := resMD.Labels().Get(omni.LabelCluster)

		return cluster
	case authz.NoCluster, authz.ClusterByMachine:
	}

	return ""
}

// checkWriteAccess checks whether the caller can write a resource with the given metadata.
//
// This only checks the incoming metadata before decoding the spec and does not replace the full state validations.
func (r *Runtime) checkWriteAccess(ctx context.Context, md resource.Metadata, verb state.Verb) error {
	if infraprovider.IsInfraProviderNamespace(md.Namespace()) {
		if err := infraprovider.CheckWriteAccess(ctx, r.state, md.Namespace(), md.Type(), verb); err != nil {
			return err
		}
	}

	clusterID := clusterIDFromMetadata(&md)

	err := checkAccess(ctx, r.state, state.Access{
		ResourceNamespace: md.Namespace(),
		ResourceType:      md.Type(),
		ResourceID:        md.ID(),
		Verb:              verb,
	}, clusterID, false)

	// A caller without update access to the type can still change the fields which its operations cover.
	// Which fields the update changes is known only after decoding, so such a caller passes here, and the state checks the update itself.
	if verb == state.Update && errors.Is(err, authz.ErrNoGrant) && authz.HasFieldOperations(md.Type()) {
		subject, subjectErr := grants.SubjectWithAllGrants(ctx, r.state)
		if subjectErr != nil {
			return subjectErr
		}

		if len(authz.WritableFields(subject, authz.Target{Type: md.Type(), Verb: verb, Cluster: clusterID})) > 0 {
			return nil
		}
	}

	return err
}

// checkFieldUpdate checks an update which was refused because the caller has no update access to the type.
// It returns that refusal, unless the operations of the caller cover everything the update changes.
func checkFieldUpdate(ctx context.Context, st state.State, updated resource.Resource, refusal error) error {
	if !authz.HasFieldOperations(updated.Metadata().Type()) {
		return refusal
	}

	subject, err := grants.SubjectWithAllGrants(ctx, st)
	if err != nil {
		return err
	}

	return checkFieldUpdateAs(ctx, st, subject, updated, refusal)
}

// checkFieldUpdateAs checks that an update changes nothing but the fields of the spec which the operations of the subject allow changing.
//
// It is for an update which the subject has no update access for, see authz.WritableFields. The update is allowed when
// the updated resource is equal to the stored one with those fields taken from the updated one. So every other change
// refuses it: another field of the spec, a label, an annotation, a finalizer, the owner or the phase.
// An update which changes nothing is allowed, as applying the same resource twice must work.
//
// The stored resource is read here, from the state without the cache, and the update must be for its version.
// The store replaces only the version it is given, so the resource which was compared is the one which gets replaced.
// An update for another version gets the conflict error which the store gives for it, so the client reads the resource again and retries.
func checkFieldUpdateAs(ctx context.Context, st state.State, subject authz.Subject, updated resource.Resource, refusal error) error {
	stored, err := st.Get(actor.MarkContextAsInternalActor(ctx), updated.Metadata())
	if err != nil {
		if state.IsNotFoundError(err) {
			return refusal
		}

		return err
	}

	fields := authz.WritableFields(subject, authz.Target{
		Type:    stored.Metadata().Type(),
		Verb:    state.Update,
		Cluster: clusterIDFromMetadata(stored.Metadata()),
	})
	if len(fields) == 0 {
		return refusal
	}

	if !stored.Metadata().Version().Equal(updated.Metadata().Version()) {
		return status.Errorf(codes.FailedPrecondition, "resource %s update conflict: expected version %q, actual version %q",
			updated.Metadata(), updated.Metadata().Version(), stored.Metadata().Version())
	}

	expected := stored.DeepCopy()

	if !copySpecFields(expected, updated, fields) || !resource.Equal(expected, updated) {
		return fmt.Errorf("%w: the operations of the caller cover only these fields of the spec: %s", refusal, strings.Join(fields, ", "))
	}

	return nil
}

// copySpecFields copies the top-level fields of the spec from one resource to another, by their name in the proto.
// It reports false when the specs are not proto messages of the same type, when one of them has no value, or when they have no such field.
func copySpecFields(dst, src resource.Resource, fields []string) bool {
	// the spec of every Omni resource is a protobuf.ResourceSpec, which returns its proto message with GetValue
	type protoSpec interface {
		GetValue() proto.Message
	}

	dstSpec, ok := dst.Spec().(protoSpec)
	if !ok {
		return false
	}

	srcSpec, ok := src.Spec().(protoSpec)
	if !ok {
		return false
	}

	// fields are looked up by name through proto reflection, which works only between two messages of the same proto type
	dstMessage, srcMessage := dstSpec.GetValue().ProtoReflect(), srcSpec.GetValue().ProtoReflect()
	if dstMessage.Descriptor() != srcMessage.Descriptor() {
		return false
	}

	// a spec without a value cannot be written to
	if !dstMessage.IsValid() || !srcMessage.IsValid() {
		return false
	}

	// make each of the fields in dst the same as in src
	for _, name := range fields {
		field := dstMessage.Descriptor().Fields().ByName(protoreflect.Name(name))
		if field == nil { // the spec has no field with this name
			return false
		}

		if srcMessage.Has(field) {
			dstMessage.Set(field, srcMessage.Get(field))
		} else {
			dstMessage.Clear(field) // not set in src, e.g., an empty string, so it must not be set in dst either
		}
	}

	return true
}

func clusterIDFromPointer(ptr resource.Pointer) resource.ID {
	if authz.LookupResourceType(ptr.Type()).Cluster == authz.ClusterByID {
		return ptr.ID()
	}

	return ""
}
