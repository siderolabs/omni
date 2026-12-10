// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package omni_test

import (
	"context"
	"testing"

	"github.com/cosi-project/runtime/api/v1alpha1"
	"github.com/cosi-project/runtime/pkg/resource"
	"github.com/cosi-project/runtime/pkg/resource/protobuf"
	"github.com/cosi-project/runtime/pkg/resource/typed"
	"github.com/cosi-project/runtime/pkg/state"
	"github.com/cosi-project/runtime/pkg/state/impl/inmem"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	apiresources "github.com/siderolabs/omni/client/api/omni/resources"
	"github.com/siderolabs/omni/client/api/omni/specs"
	"github.com/siderolabs/omni/client/pkg/access"
	"github.com/siderolabs/omni/client/pkg/access/role"
	"github.com/siderolabs/omni/client/pkg/omni/resources"
	authres "github.com/siderolabs/omni/client/pkg/omni/resources/auth"
	"github.com/siderolabs/omni/client/pkg/omni/resources/infra"
	omnires "github.com/siderolabs/omni/client/pkg/omni/resources/omni"
	"github.com/siderolabs/omni/client/pkg/omni/resources/virtual"
	"github.com/siderolabs/omni/internal/backend/runtime/omni"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/validated"
	"github.com/siderolabs/omni/internal/pkg/auth"
	"github.com/siderolabs/omni/internal/pkg/auth/actor"
	"github.com/siderolabs/omni/internal/pkg/ctxstore"
)

// TestCheckForKindAccessClusterTerms covers the cluster a label query is authorized against.
//
// The user below has no Omni-wide role and reaches cluster1 only through an access policy, so a query
// that does not select cluster1 and nothing else must be rejected.
func TestCheckForKindAccessClusterTerms(t *testing.T) {
	t.Parallel()

	const identity = "user-1@example.com"

	st := state.WrapCore(inmem.NewState())

	accessPolicy := authres.NewAccessPolicy()
	accessPolicy.TypedSpec().Value.Rules = []*specs.AccessPolicyRule{
		{
			Users:    []string{identity},
			Clusters: []string{"cluster1"},
			Role:     string(role.Reader),
		},
	}

	require.NoError(t, st.Create(t.Context(), accessPolicy))
	require.NoError(t, st.Create(t.Context(), authres.NewIdentity(identity)))

	ctx := ctxstore.WithValue(t.Context(), auth.RoleContextKey{Role: role.None})
	ctx = ctxstore.WithValue(ctx, auth.IdentityContextKey{Identity: identity})

	clusterTerm := func(clusterID string, opts ...resource.TermOption) resource.LabelTerm {
		var query resource.LabelQuery

		resource.LabelEqual(omnires.LabelCluster, clusterID, opts...)(&query)

		return query.Terms[0]
	}

	for name, tt := range map[string]struct {
		terms   []resource.LabelTerm
		allowed bool
	}{
		"the cluster the policy covers": {
			terms:   []resource.LabelTerm{clusterTerm("cluster1")},
			allowed: true,
		},
		"the same cluster twice": {
			terms:   []resource.LabelTerm{clusterTerm("cluster1"), clusterTerm("cluster1")},
			allowed: true,
		},
		"another cluster": {
			terms: []resource.LabelTerm{clusterTerm("cluster2")},
		},
		"every cluster but the covered one": {
			terms: []resource.LabelTerm{clusterTerm("cluster1", resource.NotMatches)},
		},
		"the covered cluster, with another one excluded": {
			terms:   []resource.LabelTerm{clusterTerm("cluster1"), clusterTerm("cluster2", resource.NotMatches)},
			allowed: true,
		},
		"two different clusters, the covered one first": {
			terms: []resource.LabelTerm{clusterTerm("cluster1"), clusterTerm("cluster2")},
		},
		"two different clusters, the covered one last": {
			terms: []resource.LabelTerm{clusterTerm("cluster2"), clusterTerm("cluster1")},
		},
		"no cluster at all": {
			terms: nil,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			err := omni.CheckForKindAccess(ctx, st, state.List, omnires.NewClusterMachineStatus("").Metadata(), tt.terms)

			if tt.allowed {
				assert.NoError(t, err)

				return
			}

			assert.Equal(t, codes.PermissionDenied, status.Code(err), "unexpected error: %v", err)
		})
	}
}

// kubernetesUsageState serves every KubernetesUsage the way the virtual state does: with the UUID of the cluster
// after the cluster ID in the ID of the resource.
type kubernetesUsageState struct {
	state.CoreState
}

func (kubernetesUsageState) Get(_ context.Context, ptr resource.Pointer, _ ...state.GetOption) (resource.Resource, error) {
	return virtual.NewKubernetesUsage(ptr.ID() + "/some-uuid"), nil
}

// TestKubernetesUsageOfCluster checks that access to a cluster is enough to get its KubernetesUsage,
// although the resource is served with another ID than the one in the request.
func TestKubernetesUsageOfCluster(t *testing.T) {
	t.Parallel()

	const identity = "user-1@example.com"

	st := state.WrapCore(inmem.NewState())

	accessPolicy := authres.NewAccessPolicy()
	accessPolicy.TypedSpec().Value.Rules = []*specs.AccessPolicyRule{
		{
			Users:    []string{identity},
			Clusters: []string{"cluster1"},
			Role:     string(role.Reader),
		},
	}

	require.NoError(t, st.Create(t.Context(), accessPolicy))
	require.NoError(t, st.Create(t.Context(), authres.NewIdentity(identity)))

	ctx := ctxstore.WithValue(t.Context(), auth.RoleContextKey{Role: role.None})
	ctx = ctxstore.WithValue(ctx, auth.IdentityContextKey{Identity: identity})

	usages := state.WrapCore(validated.NewState(kubernetesUsageState{CoreState: st}, omni.AuthorizationValidationOptions(st)...))

	_, err := usages.Get(ctx, virtual.NewKubernetesUsage("cluster1").Metadata())
	assert.NoError(t, err)

	_, err = usages.Get(ctx, virtual.NewKubernetesUsage("cluster2").Metadata())
	assert.Equal(t, codes.PermissionDenied, status.Code(err), "unexpected error: %v", err)
}

// TestKernelArgsIsNotClusterScoped verifies that a cluster label on a KernelArgs resource does not
// authorize the request.
func TestKernelArgsIsNotClusterScoped(t *testing.T) {
	t.Parallel()

	const identity = "user-2@example.com"

	innerSt := state.WrapCore(inmem.NewState())

	accessPolicy := authres.NewAccessPolicy()
	accessPolicy.TypedSpec().Value.Rules = []*specs.AccessPolicyRule{
		{
			Users:    []string{identity},
			Clusters: []string{"alpha"},
			Role:     string(role.Operator),
		},
	}

	require.NoError(t, innerSt.Create(t.Context(), accessPolicy))
	require.NoError(t, innerSt.Create(t.Context(), authres.NewIdentity(identity)))

	st := state.WrapCore(validated.NewState(innerSt, omni.AuthorizationValidationOptions(innerSt)...))

	ctx := ctxstore.WithValue(t.Context(), auth.RoleContextKey{Role: role.None})
	ctx = ctxstore.WithValue(ctx, auth.IdentityContextKey{Identity: identity})

	// a cluster resource of the covered cluster is still writable through the policy
	configPatch := omnires.NewConfigPatch("patch-1")
	configPatch.Metadata().Labels().Set(omnires.LabelCluster, "alpha")

	assert.NoError(t, st.Create(ctx, configPatch))

	// kernel args name a machine, so a cluster label does not scope them
	kernelArgs := omnires.NewKernelArgs("m1")
	kernelArgs.Metadata().Labels().Set(omnires.LabelCluster, "alpha")

	err := st.Create(ctx, kernelArgs)

	assert.Equal(t, codes.PermissionDenied, status.Code(err), "unexpected error: %v", err)
}

// TestInfraProviderTypesOutsideTheirNamespaces covers infra provider types written into a namespace that is not served by the infra provider state.
//
// The access to these types is checked in its own way in the infra provider namespaces, so another namespace must not skip the regular checks.
func TestInfraProviderTypesOutsideTheirNamespaces(t *testing.T) {
	t.Parallel()

	innerSt := state.WrapCore(inmem.NewState())
	st := state.WrapCore(validated.NewState(innerSt, omni.AuthorizationValidationOptions(innerSt)...))

	for _, r := range []role.Role{role.None, role.Reader, role.Admin} {
		ctx := ctxstore.WithValue(t.Context(), auth.RoleContextKey{Role: r})

		for _, res := range []resource.Resource{
			typed.NewResource[infra.ProviderSpec, infra.ProviderExtension](
				resource.NewMetadata(resources.DefaultNamespace, infra.ProviderType, "rogue", resource.VersionUndefined),
				protobuf.NewResourceSpec(&specs.InfraProviderSpec{}),
			),
			typed.NewResource[infra.MachineRequestSpec, infra.MachineRequestExtension](
				resource.NewMetadata(resources.DefaultNamespace, infra.MachineRequestType, "rogue", resource.VersionUndefined),
				protobuf.NewResourceSpec(&specs.MachineRequestSpec{}),
			),
		} {
			err := st.Create(ctx, res)

			assert.Equal(t, codes.PermissionDenied, status.Code(err), "role %s, type %s", r, res.Metadata().Type())
		}
	}
}

// TestInfraProviderSpecificNamespace checks the resources in the namespace of an infra provider, which have types of its own:
// an infra provider is left to the infra provider state, and a user can only read them, with read access to credentials.
func TestInfraProviderSpecificNamespace(t *testing.T) {
	t.Parallel()

	innerSt := state.WrapCore(inmem.NewState())
	st := state.WrapCore(validated.NewState(innerSt, omni.AuthorizationValidationOptions(innerSt)...))

	// an infra provider is recognized by its service account
	ctx := ctxstore.WithValue(t.Context(), auth.RoleContextKey{Role: role.InfraProvider})
	ctx = ctxstore.WithValue(ctx, auth.IdentityContextKey{Identity: "qemu-1" + access.InfraProviderServiceAccountNameSuffix})

	res := typed.NewResource[infra.ProviderSpec, infra.ProviderExtension](
		resource.NewMetadata(resources.InfraProviderSpecificNamespacePrefix+"qemu-1", "TestRess.qemu-1.infraprovider.sidero.dev", "test", resource.VersionUndefined),
		protobuf.NewResourceSpec(&specs.InfraProviderSpec{}),
	)

	require.NoError(t, st.Create(ctx, res))

	as := func(r role.Role) context.Context {
		return ctxstore.WithValue(t.Context(), auth.RoleContextKey{Role: r})
	}

	_, err := st.Get(as(role.Admin), res.Metadata())
	assert.NoError(t, err)

	_, err = st.Get(as(role.Operator), res.Metadata())
	assert.Equal(t, codes.PermissionDenied, status.Code(err))

	assert.Equal(t, codes.PermissionDenied, status.Code(st.Update(as(role.Admin), res)))
	assert.Equal(t, codes.PermissionDenied, status.Code(st.Destroy(as(role.Admin), res.Metadata())))
}

// TestInfraProviderWithoutID checks that an infra provider service account with an empty name is not treated as a user:
// the infra provider state refuses it, as no infra provider is registered under that name.
func TestInfraProviderWithoutID(t *testing.T) {
	t.Parallel()

	st, unauthorized, err := omni.NewAuthorizedState("https://omni.example.org")
	require.NoError(t, err)

	internalCtx := actor.MarkContextAsInternalActor(t.Context())

	bmcConfig := infra.NewBMCConfig("machine")

	for _, res := range []resource.Resource{infra.NewProvider("own"), bmcConfig} {
		require.NoError(t, unauthorized.Create(internalCtx, res))
	}

	ctx := ctxstore.WithValue(t.Context(), auth.RoleContextKey{Role: role.InfraProvider})
	ctx = ctxstore.WithValue(ctx, auth.IdentityContextKey{Identity: access.InfraProviderServiceAccountNameSuffix})

	_, err = st.Get(ctx, bmcConfig.Metadata())
	assert.Equal(t, codes.PermissionDenied, status.Code(err))

	assert.Equal(t, codes.PermissionDenied, status.Code(st.Create(ctx, infra.NewProvider("new"))))
	assert.Equal(t, codes.PermissionDenied, status.Code(st.Destroy(ctx, bmcConfig.Metadata())))
}

// TestOwner checks that only Omni itself and the infra providers can set the owner of a resource.
func TestOwner(t *testing.T) {
	t.Parallel()

	const owner = "SomeController"

	innerSt := state.WrapCore(inmem.NewState())
	st := state.WrapCore(validated.NewState(innerSt, omni.AuthorizationValidationOptions(innerSt)...))

	assertDenied := func(t *testing.T, err error) {
		t.Helper()

		assert.Equal(t, codes.PermissionDenied, status.Code(err), "unexpected error: %v", err)
	}

	// withOwner returns a copy of the resource as it is stored, with the owner replaced
	withOwner := func(t *testing.T, ptr resource.Pointer, owner string) resource.Resource {
		t.Helper()

		stored, err := innerSt.Get(t.Context(), ptr)
		require.NoError(t, err)

		md := resource.NewMetadata(ptr.Namespace(), ptr.Type(), ptr.ID(), stored.Metadata().Version())
		require.NoError(t, md.SetOwner(owner))

		*stored.Metadata() = md

		return stored
	}

	t.Run("user", func(t *testing.T) {
		t.Parallel()

		ctx := ctxstore.WithValue(t.Context(), auth.RoleContextKey{Role: role.Operator})

		assertDenied(t, st.Create(ctx, omnires.NewConfigPatch("user-with-owner"), state.WithCreateOwner(owner)))

		withOwnerInMetadata := omnires.NewConfigPatch("user-with-owner-in-metadata")
		require.NoError(t, withOwnerInMetadata.Metadata().SetOwner(owner))

		assertDenied(t, st.Create(ctx, withOwnerInMetadata))

		userOwned := omnires.NewConfigPatch("user-owned")
		require.NoError(t, st.Create(ctx, userOwned))

		// an update cannot set the owner
		assertDenied(t, st.Update(ctx, withOwner(t, userOwned.Metadata(), owner)))

		controllerOwned := omnires.NewConfigPatch("controller-owned")
		require.NoError(t, innerSt.Create(t.Context(), controllerOwned, state.WithCreateOwner(owner)))

		// a user cannot pass the owner of a resource, and cannot clear it
		assertDenied(t, st.Update(ctx, withOwner(t, controllerOwned.Metadata(), owner), state.WithUpdateOwner(owner)))
		assertDenied(t, st.Update(ctx, withOwner(t, controllerOwned.Metadata(), ""), state.WithUpdateOwner(owner)))
		assertDenied(t, st.Update(ctx, withOwner(t, controllerOwned.Metadata(), owner)))

		_, err := st.Teardown(ctx, controllerOwned.Metadata(), state.WithTeardownOwner(owner))
		assertDenied(t, err)
		assertDenied(t, st.TeardownAndDestroy(ctx, controllerOwned.Metadata(), state.WithTeardownAndDestroyOwner(owner)))
		assertDenied(t, st.Destroy(ctx, controllerOwned.Metadata(), state.WithDestroyOwner(owner)))

		// the access to the machine requests is checked on its own path, which does not look at the owner
		machineRequest := infra.NewMachineRequest("request")

		assertDenied(t, st.Create(ctx, machineRequest, state.WithCreateOwner(owner)))
		assert.NoError(t, st.Create(ctx, machineRequest))

		for ptr, expectedOwner := range map[resource.Pointer]string{userOwned.Metadata(): "", machineRequest.Metadata(): "", controllerOwned.Metadata(): owner} {
			stored, err := innerSt.Get(t.Context(), ptr)
			require.NoError(t, err)

			assert.Equal(t, expectedOwner, stored.Metadata().Owner())
			assert.Equal(t, resource.PhaseRunning, stored.Metadata().Phase())
		}

		// writes without an owner still work
		assert.NoError(t, st.Update(ctx, withOwner(t, userOwned.Metadata(), "")))
		assert.NoError(t, st.Destroy(ctx, userOwned.Metadata()))
	})

	t.Run("infra provider", func(t *testing.T) {
		t.Parallel()

		ctx := ctxstore.WithValue(t.Context(), auth.RoleContextKey{Role: role.InfraProvider})
		ctx = ctxstore.WithValue(ctx, auth.IdentityContextKey{
			Identity: access.InfraProviderServiceAccountPrefix + "qemu-1" + access.InfraProviderServiceAccountNameSuffix,
		})

		// the controllers of an infra provider write through the API
		requestStatus := infra.NewMachineRequestStatus("request-1")

		require.NoError(t, st.Create(ctx, requestStatus, state.WithCreateOwner(owner)))
		assert.NoError(t, st.Update(ctx, withOwner(t, requestStatus.Metadata(), owner), state.WithUpdateOwner(owner)))

		assertDenied(t, st.Update(ctx, withOwner(t, requestStatus.Metadata(), "AnotherController"), state.WithUpdateOwner(owner)))

		assert.NoError(t, st.Destroy(ctx, requestStatus.Metadata(), state.WithDestroyOwner(owner)))
	})

	t.Run("internal", func(t *testing.T) {
		t.Parallel()

		ctx := actor.MarkContextAsInternalActor(t.Context())

		configPatch := omnires.NewConfigPatch("internal")

		require.NoError(t, st.Create(ctx, configPatch, state.WithCreateOwner(owner)))
		assert.NoError(t, st.Update(ctx, withOwner(t, configPatch.Metadata(), owner), state.WithUpdateOwner(owner)))
	})
}

func TestRuntimeCreateUpdateWriteAccessBeforeDecode(t *testing.T) {
	t.Parallel()

	st := state.WrapCore(inmem.NewState())
	rt := omni.NewRuntimeForTest(st)

	ctxForRole := func(ctx context.Context, r role.Role) context.Context {
		return ctxstore.WithValue(ctx, auth.RoleContextKey{Role: r})
	}

	t.Run("nil resource or metadata", func(t *testing.T) {
		t.Parallel()

		operatorCtx := ctxForRole(t.Context(), role.Operator)

		assert.Equal(t, codes.InvalidArgument, status.Code(rt.Create(operatorCtx, nil)))
		assert.Equal(t, codes.InvalidArgument, status.Code(rt.Update(operatorCtx, &apiresources.Resource{})))
	})

	t.Run("default namespace", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		operatorCtx := ctxForRole(ctx, role.Operator)

		malformedPatch := &apiresources.Resource{
			Metadata: &v1alpha1.Metadata{
				Namespace: resources.DefaultNamespace,
				Type:      omnires.ConfigPatchType,
				Id:        "patch-1",
				Labels: map[string]string{
					omnires.LabelCluster: "cluster-1",
				},
			},
			Spec: "{not-valid-json",
		}

		// Unauthorized callers must fail before JSON spec decoding.
		assert.Equal(t, codes.Unauthenticated, status.Code(rt.Create(ctx, malformedPatch)))
		assert.Equal(t, codes.PermissionDenied, status.Code(rt.Create(ctxForRole(ctx, role.Reader), malformedPatch)))
		assert.Equal(t, codes.InvalidArgument, status.Code(rt.Create(operatorCtx, malformedPatch)))

		assert.Equal(t, codes.Unauthenticated, status.Code(rt.Update(ctx, malformedPatch)))
		assert.Equal(t, codes.PermissionDenied, status.Code(rt.Update(ctxForRole(ctx, role.Reader), malformedPatch)))
		assert.Equal(t, codes.InvalidArgument, status.Code(rt.Update(operatorCtx, malformedPatch)))

		unknownType := &apiresources.Resource{
			Metadata: &v1alpha1.Metadata{
				Namespace: resources.DefaultNamespace,
				Type:      "UnknownType.omni.sidero.dev",
				Id:        "unknown-1",
			},
		}

		assert.Equal(t, codes.PermissionDenied, status.Code(rt.Create(ctxForRole(ctx, role.Admin), unknownType)))
		assert.Equal(t, codes.InvalidArgument, status.Code(rt.Create(actor.MarkContextAsInternalActor(ctx), unknownType)))

		validPatch := &apiresources.Resource{
			Metadata: &v1alpha1.Metadata{
				Namespace: resources.DefaultNamespace,
				Type:      omnires.ConfigPatchType,
				Id:        "patch-1",
				Labels: map[string]string{
					omnires.LabelCluster: "cluster-1",
				},
			},
			Spec: "{}",
		}

		require.NoError(t, rt.Create(operatorCtx, validPatch))
		require.NoError(t, rt.Update(operatorCtx, &apiresources.Resource{
			Metadata: &v1alpha1.Metadata{
				Namespace: resources.DefaultNamespace,
				Type:      omnires.ConfigPatchType,
				Id:        "patch-1",
				Version:   "1",
				Labels: map[string]string{
					omnires.LabelCluster: "cluster-1",
				},
			},
			Spec: "{}",
		}))
	})

	t.Run("infra-provider namespace", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		operatorCtx := ctxForRole(ctx, role.Operator)

		malformedMachineReq := &apiresources.Resource{
			Metadata: &v1alpha1.Metadata{
				Namespace: resources.InfraProviderNamespace,
				Type:      infra.MachineRequestType,
				Id:        "req-1",
			},
			Spec: "{not-valid-json",
		}

		malformedProvider := &apiresources.Resource{
			Metadata: &v1alpha1.Metadata{
				Namespace: resources.InfraProviderNamespace,
				Type:      infra.ProviderType,
				Id:        "qemu-1",
			},
			Spec: "{not-valid-json",
		}

		assert.Equal(t, codes.Unauthenticated, status.Code(rt.Create(ctx, malformedMachineReq)))
		assert.Equal(t, codes.PermissionDenied, status.Code(rt.Create(ctxForRole(ctx, role.Reader), malformedMachineReq)))
		assert.Equal(t, codes.InvalidArgument, status.Code(rt.Create(operatorCtx, malformedMachineReq)))

		assert.Equal(t, codes.PermissionDenied, status.Code(rt.Create(operatorCtx, malformedProvider)))
		assert.Equal(t, codes.InvalidArgument, status.Code(rt.Create(ctxForRole(ctx, role.Admin), malformedProvider)))

		nonProviderInProviderNS := &apiresources.Resource{
			Metadata: &v1alpha1.Metadata{
				Namespace: resources.InfraProviderNamespace,
				Type:      omnires.ConfigPatchType,
				Id:        "patch-in-provider-ns",
			},
			Spec: "{not-valid-json",
		}
		assert.Equal(t, codes.PermissionDenied, status.Code(rt.Create(operatorCtx, nonProviderInProviderNS)))

		provider := infra.NewProvider("qemu-1")
		require.NoError(t, st.Create(actor.MarkContextAsInternalActor(ctx), provider))

		providerID := provider.Metadata().ID() + "@infra-provider.serviceaccount.omni.sidero.dev"
		providerCtx := ctxstore.WithValue(ctx, auth.RoleContextKey{Role: role.InfraProvider})
		providerCtx = ctxstore.WithValue(providerCtx, auth.IdentityContextKey{Identity: providerID})

		assert.Equal(t, codes.PermissionDenied, status.Code(rt.Create(providerCtx, malformedMachineReq)))
		assert.Equal(t, codes.InvalidArgument, status.Code(rt.Update(providerCtx, malformedMachineReq)))
	})

	t.Run("acl cluster-scoped", func(t *testing.T) {
		t.Parallel()

		const identity = "acl-operator@example.com"

		ctx := t.Context()

		accessPolicy := authres.NewAccessPolicy()
		accessPolicy.TypedSpec().Value.Rules = []*specs.AccessPolicyRule{
			{
				Users:    []string{identity},
				Clusters: []string{"cluster-1"},
				Role:     string(role.Operator),
			},
		}

		internalCtx := actor.MarkContextAsInternalActor(ctx)
		require.NoError(t, st.Create(internalCtx, accessPolicy))
		require.NoError(t, st.Create(internalCtx, authres.NewIdentity(identity)))

		aclCtx := ctxForRole(ctx, role.None)
		aclCtx = ctxstore.WithValue(aclCtx, auth.IdentityContextKey{Identity: identity})

		for _, clusterID := range []string{"cluster-1", "cluster-2"} {
			wantCode := codes.InvalidArgument
			if clusterID == "cluster-2" {
				wantCode = codes.PermissionDenied
			}

			patch := &apiresources.Resource{
				Metadata: &v1alpha1.Metadata{
					Namespace: resources.DefaultNamespace,
					Type:      omnires.ConfigPatchType,
					Id:        "patch-" + clusterID,
					Labels: map[string]string{
						omnires.LabelCluster: clusterID,
					},
				},
				Spec: "{not-valid-json",
			}
			assert.Equal(t, wantCode, status.Code(rt.Create(aclCtx, patch)))
			assert.Equal(t, wantCode, status.Code(rt.Update(aclCtx, patch)))

			cluster := &apiresources.Resource{
				Metadata: &v1alpha1.Metadata{
					Namespace: resources.DefaultNamespace,
					Type:      omnires.ClusterType,
					Id:        clusterID,
				},
				Spec: "{not-valid-json",
			}
			assert.Equal(t, wantCode, status.Code(rt.Create(aclCtx, cluster)))
			assert.Equal(t, wantCode, status.Code(rt.Update(aclCtx, cluster)))
		}
	})
}
