// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package authz

import (
	"errors"
	"slices"

	"github.com/cosi-project/runtime/pkg/resource"
	"github.com/cosi-project/runtime/pkg/state"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/siderolabs/omni/client/pkg/constants"
)

// Subject is the caller of a request.
type Subject struct {
	Grants []Grant
	// Authenticated is set when the request has a valid signature.
	Authenticated bool
	// Internal is set for Omni itself, which can do everything.
	Internal bool
	// Provider is set for the infra providers. They get no grants.
	Provider bool
	// Suspended is set when the instance is suspended, which leaves only the read access.
	Suspended bool
}

// Target is what a request to the resource API is about.
type Target struct {
	Type resource.Type
	// Cluster is the cluster the resource belongs to, empty when it belongs to none.
	Cluster string
	Verb    state.Verb
	// AllClusters is set for a list or a watch of a type which belongs to clusters, when it is not limited to a single cluster.
	AllClusters bool
}

// ErrNoGrant marks the error of a request which is refused only because no grant of the subject covers it.
//
// More grants can change that answer, so a caller which has another source of grants, e.g., the access policy,
// tries it when it sees this error. Every other refusal is final: no grant makes an instance which is suspended writable.
var ErrNoGrant = errors.New("no grant covers the request")

// noGrantError is a PermissionDenied error for the client, which is also ErrNoGrant.
type noGrantError struct {
	error
}

func (e noGrantError) GRPCStatus() *status.Status {
	return status.Convert(e.error)
}

func (e noGrantError) Is(target error) bool {
	return target == ErrNoGrant
}

// CheckResource checks whether the subject can do the request to the resource API, and returns an error when it cannot.
//
//nolint:gocyclo,cyclop // all cases of the check are in one switch, in the order they apply
func CheckResource(subject Subject, target Target) error {
	if subject.Internal {
		return nil
	}

	resourceType := LookupResourceType(target.Type)

	// the cases are in the order the checks apply, the first one which matches decides
	switch {
	case resourceType.Access != Public && !subject.Authenticated: // no valid signature, and the type is not open to everyone
		return status.Error(codes.Unauthenticated, "missing valid signature")
	case resourceType.Verbs == 0: // the type is internal to Omni, no caller of the API can access it
		return status.Error(codes.PermissionDenied, "access is not permitted")
	case !resourceType.Verbs.Has(target.Verb): // the type does not allow this verb to any caller, e.g., a status is read-only
		return status.Errorf(codes.PermissionDenied, "only %s access is permitted", resourceType.Verbs)
	case resourceType.Access != RequiresGrant && target.Verb.Readonly(): // reading the type needs no grant, a signature (or nothing) was enough
		return nil
	case subject.Provider:
		// An infra provider has no grants. It works with its own resources, which the infra provider state checks.
		// Outside of those, it only reads the few types it needs to do its job.
		if resourceType.ProviderReadable && target.Verb.Readonly() {
			return nil
		}

		return status.Error(codes.PermissionDenied, "infra providers have no access")
	case subject.Suspended && !target.Verb.Readonly(): // a suspended instance is read-only, whatever the grants are
		return status.Error(codes.PermissionDenied, "the instance is suspended, only read access is permitted")
	}

	// The resource group the role needs a rule for. A type which has both resources of clusters and resources which belong
	// to no cluster has a group for the latter, which can be a different one.
	// For example, a config patch of a cluster is in "clusters", a config patch of a machine is in "machine-management".
	group := resourceType.Group
	if target.Cluster == "" && !target.AllClusters && resourceType.GroupWithoutCluster != "" {
		group = resourceType.GroupWithoutCluster
	}

	// The subject needs a grant on the group of the type. A read is also allowed with an operation which the type
	// lists in ReadOperations, e.g., a subject with talos-upgrade can read a Cluster.
	allowed := subject.grants(group, VerbOf(target.Verb), target) || subject.readsWithOperation(resourceType, target)
	if !allowed {
		return noGrantError{status.Errorf(codes.PermissionDenied, "no role grants %s access to %s", VerbOf(target.Verb), target.Type)}
	}

	// A list or a watch which is not limited to a single cluster also returns the resources which belong to no cluster.
	// On a type which has such resources, the subject needs their group as well, in a scope which is not limited to clusters.
	if target.AllClusters && resourceType.GroupWithoutCluster != "" &&
		!subject.grants(resourceType.GroupWithoutCluster, VerbOf(target.Verb), Target{}) {
		return noGrantError{status.Errorf(codes.PermissionDenied, "no role grants %s access to %s", VerbOf(target.Verb), target.Type)}
	}

	return nil
}

// CheckResourceGroup checks whether the subject has the verb on the resource group for the target, and returns an error when it has not.
//
// It is for the requests which are about a resource group as a whole and not about a resource of some type,
// like the RPCs of the management API. The type and the verb of the target are ignored.
func CheckResourceGroup(subject Subject, group ResourceGroup, verb Verbs, target Target) error {
	return checkResourceGroup(subject, group, verb, func(scope Scope) bool { return scope.covers(target) })
}

// CheckResourceGroupOnAnyCluster checks whether the subject has the verb on the resource group on at least one cluster,
// and returns an error when it has not.
//
// It is only for the resource groups whose resources belong to clusters. A caller with a role on a single cluster
// has all rules of that role there, also the ones about machines or the instance. So for any other group,
// this check passes for a caller who can do nothing with that group.
//
// It is for a question which has no cluster yet, e.g., whether the UI lets the caller create a cluster:
// the name of the new cluster is not known, and the grants of the caller can be limited to some cluster names.
// It never decides a request. The request itself is checked with its real target.
func CheckResourceGroupOnAnyCluster(subject Subject, group ResourceGroup, verb Verbs) error {
	return checkResourceGroup(subject, group, verb, func(scope Scope) bool { return scope.Global || len(scope.Clusters) > 0 })
}

// checkResourceGroup checks whether a grant of the subject, in a scope which inScope accepts, allows the verb on the resource group.
func checkResourceGroup(subject Subject, group ResourceGroup, verb Verbs, inScope func(Scope) bool) error {
	switch {
	case subject.Internal:
		return nil
	case !subject.Authenticated:
		return status.Error(codes.Unauthenticated, "missing valid signature")
	case subject.Provider:
		return status.Error(codes.PermissionDenied, "infra providers have no access")
	case subject.Suspended && verb != Read:
		return status.Error(codes.PermissionDenied, "the instance is suspended, only read access is permitted")
	}

	for _, grant := range subject.Grants {
		if inScope(grant.Scope) && grant.Role.allows(group, verb) {
			return nil
		}
	}

	return noGrantError{status.Errorf(codes.PermissionDenied, "no role grants %s access to %s", verb, group)}
}

// CheckOperation checks whether the subject can do the operation on the target, and returns an error when it cannot.
func CheckOperation(subject Subject, operation Operation, target Target) error {
	switch {
	case subject.Internal:
		return nil
	case !subject.Authenticated:
		return status.Error(codes.Unauthenticated, "missing valid signature")
	case subject.Provider:
		return status.Error(codes.PermissionDenied, "infra providers have no access")
	case subject.Suspended && !slices.Contains(readOnlyOperations, operation):
		return status.Errorf(codes.PermissionDenied, "the instance is suspended, %s is not permitted", operation)
	}

	for _, grant := range subject.Grants {
		if grant.Scope.covers(target) && grant.Role.allowsOperation(operation) {
			return nil
		}
	}

	return noGrantError{status.Errorf(codes.PermissionDenied, "no role grants %s", operation)}
}

// CheckKubernetesGroups checks whether the subject can issue a token for the Kubernetes API of the cluster with the Kubernetes groups,
// and returns an error when it cannot.
//
// The subject needs access to the Kubernetes API of the cluster, and it can give a token only the groups it has there itself.
// A subject with system:masters has full access to the Kubernetes API of the cluster, so it can give any group.
// Every subject with access can give system:authenticated, because Kubernetes adds every authenticated user to this group.
func CheckKubernetesGroups(subject Subject, cluster string, groups []string) error {
	if err := CheckOperation(subject, KubernetesAccess, Target{Cluster: cluster}); err != nil {
		return err
	}

	ownGroups := KubernetesGroups(subject.Grants, cluster)
	if slices.Contains(ownGroups, constants.DefaultAccessGroup) {
		return nil
	}

	for _, group := range groups {
		if group == AuthenticatedKubernetesGroup {
			continue
		}

		if !slices.Contains(ownGroups, group) {
			return status.Errorf(codes.PermissionDenied, "the Kubernetes group %q is not among the groups of the caller on the cluster", group)
		}
	}

	return nil
}

// CheckInstallDiskConfig checks whether the subject's access to clusters covers the request to the install disk config
// of a machine, and returns an error when it does not. The cluster is the one the machine is in, empty when it is in no cluster.
//
// It runs only after CheckResource refused the request with ErrNoGrant. The comment at its call in the resource API
// explains why the install disk config is an exception.
//
//   - The machine is in no cluster: allowed when one grant on at least one cluster allows create
//     and the verb of the request on clusters.
//   - The machine is in a cluster: allowed when the subject has the verb on that cluster.
func CheckInstallDiskConfig(subject Subject, verb state.Verb, cluster string) error {
	for _, grant := range subject.Grants {
		if cluster == "" {
			// a grant on any cluster is enough, because the subject can add the machine to that cluster
			if (grant.Scope.Global || len(grant.Scope.Clusters) > 0) && grant.Role.allows(Clusters, Create) && grant.Role.allows(Clusters, VerbOf(verb)) {
				return nil
			}

			continue
		}

		if grant.Scope.covers(Target{Cluster: cluster}) && grant.Role.allows(Clusters, VerbOf(verb)) {
			return nil
		}
	}

	return noGrantError{status.Errorf(codes.PermissionDenied, "no role grants %s access to the install disk config of the machine", VerbOf(verb))}
}

// grants reports whether a grant of the subject covers the target and allows the verb on the resource group.
func (subject Subject) grants(group ResourceGroup, verb Verbs, target Target) bool {
	for _, grant := range subject.Grants {
		if grant.Scope.covers(target) && grant.Role.allows(group, verb) {
			return true
		}
	}

	return false
}

// readsWithOperation reports whether the request is a read which an operation of the subject allows, see ResourceType.ReadOperations.
//
// Unlike CheckOperation it does not look at the suspension of the instance, as a suspended instance allows reads.
func (subject Subject) readsWithOperation(resourceType ResourceType, target Target) bool {
	if !target.Verb.Readonly() {
		return false
	}

	for _, grant := range subject.Grants {
		if grant.Scope.covers(target) && slices.ContainsFunc(resourceType.ReadOperations, grant.Role.allowsOperation) {
			return true
		}
	}

	return false
}

// VerbOf returns the verb of the roles for a verb of the resource API. Get, list and watch are all a read.
//
// It returns no verb for a verb it does not know, which no rule allows.
func VerbOf(verb state.Verb) Verbs {
	switch verb {
	case state.Create:
		return Create
	case state.Update:
		return Update
	case state.Destroy:
		return Destroy
	case state.Get, state.List, state.Watch:
		return Read
	default:
		return 0
	}
}
