// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package secrets_test

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/mldsa"
	"crypto/rand"
	"crypto/rsa"
	stdx509 "crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"testing"
	"time"

	"github.com/cosi-project/runtime/pkg/resource/rtestutils"
	"github.com/cosi-project/runtime/pkg/safe"
	"github.com/siderolabs/crypto/x509"
	"github.com/siderolabs/talos/pkg/machinery/config"
	talossecrets "github.com/siderolabs/talos/pkg/machinery/config/generate/secrets"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/siderolabs/omni/client/api/omni/specs"
	"github.com/siderolabs/omni/client/pkg/omni/resources/omni"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/omni/secrets"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/testutils"
)

func TestClusterSecretsStatus(t *testing.T) {
	t.Parallel()

	versionContract, err := config.ParseContractFromVersion("v1.14.0")
	require.NoError(t, err)

	notAfter := time.Now().Add(24 * time.Hour).Truncate(time.Second).UTC()

	baseBundle, err := talossecrets.NewBundle(talossecrets.NewClock(), versionContract)
	require.NoError(t, err)

	for _, tc := range []struct {
		name       string
		key        func(t *testing.T) crypto.Signer
		parameters string
		algorithm  specs.ClusterSecretsStatusSpec_KeyStatus_Algorithm
	}{
		{
			name: "RSA",
			key: func(t *testing.T) crypto.Signer {
				key, keyErr := rsa.GenerateKey(rand.Reader, 2048)
				require.NoError(t, keyErr)

				return key
			},
			algorithm:  specs.ClusterSecretsStatusSpec_KeyStatus_RSA,
			parameters: "2048",
		},
		{
			name: "ECDSA",
			key: func(t *testing.T) crypto.Signer {
				key, keyErr := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
				require.NoError(t, keyErr)

				return key
			},
			algorithm:  specs.ClusterSecretsStatusSpec_KeyStatus_ECDSA,
			parameters: "P-384",
		},
		{
			name: "Ed25519",
			key: func(t *testing.T) crypto.Signer {
				_, key, keyErr := ed25519.GenerateKey(rand.Reader)
				require.NoError(t, keyErr)

				return key
			},
			algorithm: specs.ClusterSecretsStatusSpec_KeyStatus_ED25519,
		},
		{
			name: "ML-DSA",
			key: func(t *testing.T) crypto.Signer {
				key, keyErr := mldsa.GenerateKey(mldsa.MLDSA65())
				require.NoError(t, keyErr)

				return key
			},
			algorithm:  specs.ClusterSecretsStatusSpec_KeyStatus_ML_DSA,
			parameters: "ML-DSA-65",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			bundle := *baseBundle
			certs := *baseBundle.Certs
			certs.OS = &x509.PEMEncodedCertificateAndKey{Crt: selfSignedCA(t, tc.key(t), notAfter)}
			bundle.Certs = &certs

			assertClusterSecretsStatus(t, &bundle, func(spec *specs.ClusterSecretsStatusSpec, assertion *assert.Assertions) {
				assertion.Equal(tc.algorithm, spec.GetTalosCa().GetAlgorithm())
				assertion.Equal(tc.parameters, spec.GetTalosCa().GetParameters())
				assertion.Equal(notAfter, spec.GetTalosCa().GetNotAfter().AsTime())

				for _, ca := range []*specs.ClusterSecretsStatusSpec_KeyStatus{spec.GetKubernetesCa(), spec.GetKubernetesAggregatorCa(), spec.GetEtcdCa()} {
					assertion.Equal(specs.ClusterSecretsStatusSpec_KeyStatus_ECDSA, ca.GetAlgorithm())
					assertion.Equal("P-256", ca.GetParameters())
					assertion.True(ca.GetNotAfter().AsTime().After(time.Now()))
				}

				assertion.Equal(specs.ClusterSecretsStatusSpec_KeyStatus_RSA, spec.GetKubernetesServiceAccountKey().GetAlgorithm())
				assertion.Equal("4096", spec.GetKubernetesServiceAccountKey().GetParameters())
				assertion.Nil(spec.GetKubernetesServiceAccountKey().GetNotAfter())
			})
		})
	}

	t.Run("without Kubernetes and etcd", func(t *testing.T) {
		t.Parallel()

		bundle, bundleErr := talossecrets.NewBundle(talossecrets.NewClock(), versionContract.DisableKubernetes().DisableEtcd())
		require.NoError(t, bundleErr)

		assertClusterSecretsStatus(t, bundle, func(spec *specs.ClusterSecretsStatusSpec, assertion *assert.Assertions) {
			assertion.Equal(specs.ClusterSecretsStatusSpec_KeyStatus_ED25519, spec.GetTalosCa().GetAlgorithm())
			assertion.Nil(spec.GetKubernetesCa())
			assertion.Nil(spec.GetKubernetesAggregatorCa())
			assertion.Nil(spec.GetKubernetesServiceAccountKey())
			assertion.Nil(spec.GetEtcdCa())
		})
	})

	t.Run("update and destroy", func(t *testing.T) {
		t.Parallel()

		bundle, bundleErr := talossecrets.NewBundle(talossecrets.NewClock(), versionContract, talossecrets.WithECDSAServiceAccountKey())
		require.NoError(t, bundleErr)

		data, marshalErr := json.Marshal(bundle)
		require.NoError(t, marshalErr)

		mldsaKey, keyErr := mldsa.GenerateKey(mldsa.MLDSA65())
		require.NoError(t, keyErr)

		bundle.Certs.OS = &x509.PEMEncodedCertificateAndKey{Crt: selfSignedCA(t, mldsaKey, notAfter)}

		rotatedData, marshalErr := json.Marshal(bundle)
		require.NoError(t, marshalErr)

		testutils.WithRuntime(
			t.Context(),
			t,
			testutils.TestOptions{},
			func(_ context.Context, testContext testutils.TestContext) {
				require.NoError(t, testContext.Runtime.RegisterQController(secrets.NewStatusController()))
			},
			func(ctx context.Context, testContext testutils.TestContext) {
				clusterSecrets := omni.NewClusterSecrets("cluster")
				clusterSecrets.TypedSpec().Value.Data = data

				require.NoError(t, testContext.State.Create(ctx, clusterSecrets))

				rtestutils.AssertResource(ctx, t, testContext.State, "cluster", func(res *omni.ClusterSecretsStatus, assertion *assert.Assertions) {
					assertion.Equal(specs.ClusterSecretsStatusSpec_KeyStatus_ED25519, res.TypedSpec().Value.GetTalosCa().GetAlgorithm())
					assertion.Equal(specs.ClusterSecretsStatusSpec_KeyStatus_ECDSA, res.TypedSpec().Value.GetKubernetesServiceAccountKey().GetAlgorithm())
					assertion.Equal("P-256", res.TypedSpec().Value.GetKubernetesServiceAccountKey().GetParameters())
				})

				_, err := safe.StateUpdateWithConflicts(ctx, testContext.State, clusterSecrets.Metadata(), func(res *omni.ClusterSecrets) error {
					res.TypedSpec().Value.Data = rotatedData

					return nil
				})
				require.NoError(t, err)

				rtestutils.AssertResource(ctx, t, testContext.State, "cluster", func(res *omni.ClusterSecretsStatus, assertion *assert.Assertions) {
					assertion.Equal(specs.ClusterSecretsStatusSpec_KeyStatus_ML_DSA, res.TypedSpec().Value.GetTalosCa().GetAlgorithm())
					assertion.Equal("ML-DSA-65", res.TypedSpec().Value.GetTalosCa().GetParameters())
					assertion.Equal(notAfter, res.TypedSpec().Value.GetTalosCa().GetNotAfter().AsTime())
				})

				rtestutils.Destroy[*omni.ClusterSecrets](ctx, t, testContext.State, []string{"cluster"})
				rtestutils.AssertNoResource[*omni.ClusterSecretsStatus](ctx, t, testContext.State, "cluster")
			},
		)
	})
}

func assertClusterSecretsStatus(t *testing.T, bundle *talossecrets.Bundle, check func(*specs.ClusterSecretsStatusSpec, *assert.Assertions)) {
	data, err := json.Marshal(bundle)
	require.NoError(t, err)

	testutils.WithRuntime(
		t.Context(),
		t,
		testutils.TestOptions{},
		func(_ context.Context, testContext testutils.TestContext) {
			require.NoError(t, testContext.Runtime.RegisterQController(secrets.NewStatusController()))
		},
		func(ctx context.Context, testContext testutils.TestContext) {
			clusterSecrets := omni.NewClusterSecrets("cluster")
			clusterSecrets.TypedSpec().Value.Data = data

			require.NoError(t, testContext.State.Create(ctx, clusterSecrets))

			rtestutils.AssertResource(ctx, t, testContext.State, "cluster", func(res *omni.ClusterSecretsStatus, assertion *assert.Assertions) {
				check(res.TypedSpec().Value, assertion)
			})
		},
	)
}

func selfSignedCA(t *testing.T, key crypto.Signer, notAfter time.Time) []byte {
	template := &stdx509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "test"},
		NotBefore:             time.Now(),
		NotAfter:              notAfter,
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              stdx509.KeyUsageCertSign,
	}

	der, err := stdx509.CreateCertificate(rand.Reader, template, template, key.Public(), key)
	require.NoError(t, err)

	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}
