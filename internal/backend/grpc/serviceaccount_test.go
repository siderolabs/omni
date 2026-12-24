// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package grpc_test

import (
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/siderolabs/omni/client/pkg/kubeconfig"
	authres "github.com/siderolabs/omni/client/pkg/omni/resources/auth"
	"github.com/siderolabs/omni/client/pkg/omni/resources/omni"
	"github.com/siderolabs/omni/internal/backend/grpc"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/omni/clusterserviceaccount"
	"github.com/siderolabs/omni/internal/pkg/config"
)

// TestServiceAccountKubeconfigValid makes sure the service account kubeconfig Omni generates passes the validation the client applies to it.
func TestServiceAccountKubeconfigValid(t *testing.T) {
	data, err := grpc.BuildServiceAccountKubeconfig(config.Default(), "cluster1", "sa1", "eyJhbGciOiJSUzI1NiJ9.e30.deadbeef")
	require.NoError(t, err)

	require.NoError(t, kubeconfig.Validate(data))
}

// TestManagedServiceAccount makes sure the service accounts of the cluster workloads can't be changed with the management API.
func TestManagedServiceAccount(t *testing.T) {
	identity := authres.NewIdentity("k8s-abc@serviceaccount.omni.sidero.dev")
	require.NoError(t, grpc.CheckServiceAccountNotManaged(identity))

	identity.Metadata().Labels().Set(omni.LabelClusterServiceAccount, "talos-default/monitoring/reader")
	require.NoError(t, grpc.CheckServiceAccountNotManaged(identity), "the label alone doesn't make it managed")

	require.NoError(t, identity.Metadata().SetOwner(clusterserviceaccount.ControllerName))

	err := grpc.CheckServiceAccountNotManaged(identity)
	require.Equal(t, codes.FailedPrecondition, status.Code(err))
	require.ErrorContains(t, err, "talos-default/monitoring/reader")
}
