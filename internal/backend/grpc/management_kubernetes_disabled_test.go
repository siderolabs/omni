// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package grpc_test

import (
	"context"
	"testing"

	"github.com/cosi-project/runtime/pkg/state"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/siderolabs/omni/client/api/omni/management"
	"github.com/siderolabs/omni/client/api/omni/specs"
	"github.com/siderolabs/omni/client/pkg/access/role"
	omnires "github.com/siderolabs/omni/client/pkg/omni/resources/omni"
	grpcomni "github.com/siderolabs/omni/internal/backend/grpc"
	omniruntime "github.com/siderolabs/omni/internal/backend/runtime/omni"
	"github.com/siderolabs/omni/internal/pkg/auth/actor"
	"github.com/siderolabs/omni/internal/pkg/authz/authztest"
)

// createKubernetesTestCluster creates the cluster with Kubernetes enabled or disabled.
func createKubernetesTestCluster(t *testing.T, st state.State, clusterName string, kubernetes bool) {
	t.Helper()

	cluster := omnires.NewCluster(clusterName)

	if !kubernetes {
		cluster.TypedSpec().Value.Features = &specs.ClusterSpec_Features{Kubernetes: specs.FeatureState_FEATURE_STATE_DISABLED}
	}

	require.NoError(t, st.Create(actor.MarkContextAsInternalActor(t.Context()), cluster))
}

// TestEnsureClusterRunsKubernetes checks that only a cluster which the caller can read and which has Kubernetes disabled
// fails the check.
func TestEnsureClusterRunsKubernetes(t *testing.T) {
	for _, test := range []struct {
		// kubernetes is whether the cluster has Kubernetes, nil when there is no cluster
		kubernetes *bool
		name       string
		expected   codes.Code
	}{
		{name: "Kubernetes disabled", kubernetes: new(false), expected: codes.FailedPrecondition},
		{name: "Kubernetes enabled", kubernetes: new(true), expected: codes.OK},
		{name: "missing cluster", expected: codes.OK},
	} {
		t.Run(test.name, func(t *testing.T) {
			st := configIssuanceTestState(t)

			if test.kubernetes != nil {
				createKubernetesTestCluster(t, st, configIssuanceTestCluster, *test.kubernetes)
			}

			server := grpcomni.NewManagementServer(st, nil, zaptest.NewLogger(t), false, nil, nil)

			err := server.EnsureClusterRunsKubernetes(configIssuanceTestContext(t.Context(), role.Admin), configIssuanceTestCluster)
			require.Equal(t, test.expected, status.Code(err), "unexpected error: %v", err)
		})
	}
}

// TestEnsureClusterRunsKubernetesKeepsAuthorization checks that the check does not tell a caller who cannot read the cluster
// that it has Kubernetes disabled: the endpoints authorize the request on their own.
func TestEnsureClusterRunsKubernetesKeepsAuthorization(t *testing.T) {
	keys := authztest.GenerateKeys(t)

	for _, test := range []struct {
		subject  string
		expected codes.Code
	}{
		// the subjects with read access to cluster-b
		{subject: "admin", expected: codes.FailedPrecondition},
		{subject: "reader", expected: codes.FailedPrecondition},
		// the subjects without it
		{subject: "none", expected: codes.OK},
		{subject: "acl-reader-a", expected: codes.OK},
	} {
		t.Run(test.subject, func(t *testing.T) {
			authorized, unauthorized, err := omniruntime.NewAuthorizedState("https://omni.example.org")
			require.NoError(t, err)

			authztest.Seed(t, unauthorized, keys)
			createKubernetesTestCluster(t, unauthorized, authztest.ClusterB, false)

			idx := -1

			for i, subject := range authztest.Subjects {
				if subject.Name == test.subject {
					idx = i
				}
			}

			require.NotEqual(t, -1, idx, "unknown subject %q", test.subject)

			ctx := authztest.SignIn(t, unauthorized, keys, authztest.Subjects[idx])

			// make sure that the subjects without access are refused the read of the cluster, so that the check has something to hide
			_, err = authorized.Get(ctx, omnires.NewCluster(authztest.ClusterB).Metadata())
			if test.expected == codes.OK {
				require.Equal(t, codes.PermissionDenied, status.Code(err), "unexpected error: %v", err)
			} else {
				require.NoError(t, err)
			}

			server := grpcomni.NewManagementServer(authorized, nil, zap.NewNop(), false, nil, nil)

			err = server.EnsureClusterRunsKubernetes(ctx, authztest.ClusterB)
			require.Equal(t, test.expected, status.Code(err), "unexpected error: %v", err)
		})
	}
}

// TestKubernetesEndpointsRefuseClusterWithoutKubernetes checks that the endpoints which work with Kubernetes refuse a cluster
// which has Kubernetes disabled.
func TestKubernetesEndpointsRefuseClusterWithoutKubernetes(t *testing.T) {
	for _, test := range []struct {
		call func(ctx context.Context, server *grpcomni.ManagementServer) error
		name string
	}{
		{
			name: "kubeconfig",
			call: func(ctx context.Context, server *grpcomni.ManagementServer) error {
				_, err := server.Kubeconfig(ctx, &management.KubeconfigRequest{})

				return err
			},
		},
		{
			name: "service account kubeconfig",
			call: func(ctx context.Context, server *grpcomni.ManagementServer) error {
				_, err := server.Kubeconfig(ctx, serviceAccountKubeconfigRequest)

				return err
			},
		},
		{
			name: "break-glass kubeconfig",
			call: func(ctx context.Context, server *grpcomni.ManagementServer) error {
				_, err := server.Kubeconfig(ctx, &management.KubeconfigRequest{BreakGlass: true})

				return err
			},
		},
		{
			name: "Kubernetes upgrade pre-checks",
			call: func(ctx context.Context, server *grpcomni.ManagementServer) error {
				_, err := server.KubernetesUpgradePreChecks(ctx, &management.KubernetesUpgradePreChecksRequest{NewVersion: "1.37.2"})

				return err
			},
		},
		{
			name: "Kubernetes manifest sync",
			call: func(ctx context.Context, server *grpcomni.ManagementServer) error {
				// the context of a streaming request is in its stream
				stream := &grpc.GenericServerStream[management.KubernetesSyncManifestRequest, management.KubernetesSyncManifestResponse]{
					ServerStream: &requestStream{ctx: ctx},
				}

				return server.KubernetesSyncManifests(&management.KubernetesSyncManifestRequest{DryRun: true}, stream) //nolint:contextcheck
			},
		},
	} {
		for _, kubernetes := range []bool{false, true} {
			name := test.name + ", Kubernetes disabled"
			if kubernetes {
				name = test.name + ", Kubernetes enabled"
			}

			t.Run(name, func(t *testing.T) {
				st := configIssuanceTestState(t)
				createKubernetesTestCluster(t, st, configIssuanceTestCluster, kubernetes)

				// break-glass configs are enabled, so that the break-glass request gets to the check
				server := grpcomni.NewManagementServer(st, nil, zaptest.NewLogger(t), true, noBackend{}, noBackend{},
					grpcomni.WithAuditLogger(&capturingAuditLogger{}), grpcomni.WithJWTSigningKeyProvider(testSigningKeyProvider{}))

				ctx := managementPowerTestContext(t.Context(), configIssuanceTestIdentity, role.Admin)
				ctx = metadata.NewIncomingContext(ctx, metadata.Pairs("cluster", configIssuanceTestCluster))

				err := test.call(ctx, server)

				if kubernetes {
					// the request gets past the check, and it fails further on as there is no Kubernetes behind the server
					require.NotEqual(t, codes.FailedPrecondition, status.Code(err), "unexpected error: %v", err)

					return
				}

				require.Equal(t, codes.FailedPrecondition, status.Code(err), "unexpected error: %v", err)
				require.ErrorContains(t, err, "has Kubernetes disabled")
			})
		}
	}
}
