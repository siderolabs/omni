// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package secrets

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/mldsa"
	"crypto/rsa"
	"fmt"
	"strconv"

	"github.com/cosi-project/runtime/pkg/controller"
	"github.com/cosi-project/runtime/pkg/controller/generic/qtransform"
	"github.com/siderolabs/crypto/x509"
	"go.uber.org/zap"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/siderolabs/omni/client/api/omni/specs"
	"github.com/siderolabs/omni/client/pkg/omni/resources/omni"
)

// StatusController creates omni.ClusterSecretsStatus for each omni.ClusterSecrets.
type StatusController struct {
	*qtransform.QController[*omni.ClusterSecrets, *omni.ClusterSecretsStatus]
}

// NewStatusController instantiates the cluster secrets status controller.
func NewStatusController() *StatusController {
	ctrl := &StatusController{}

	ctrl.QController = qtransform.NewQController(
		qtransform.Settings[*omni.ClusterSecrets, *omni.ClusterSecretsStatus]{
			Name: "ClusterSecretsStatusController",
			MapMetadataFunc: func(secrets *omni.ClusterSecrets) *omni.ClusterSecretsStatus {
				return omni.NewClusterSecretsStatus(secrets.Metadata().ID())
			},
			UnmapMetadataFunc: func(status *omni.ClusterSecretsStatus) *omni.ClusterSecrets {
				return omni.NewClusterSecrets(status.Metadata().ID())
			},
			TransformFunc: ctrl.transform,
		},
	)

	return ctrl
}

func (ctrl *StatusController) transform(_ context.Context, _ controller.Reader, _ *zap.Logger, secrets *omni.ClusterSecrets, status *omni.ClusterSecretsStatus) error {
	bundle, err := omni.ToSecretsBundle(secrets.TypedSpec().Value.GetData())
	if err != nil {
		return err
	}

	spec := status.TypedSpec().Value

	if spec.TalosCa, err = ctrl.describeCA(bundle.Certs.OS); err != nil {
		return fmt.Errorf("failed to read the Talos API CA: %w", err)
	}

	if spec.KubernetesCa, err = ctrl.describeCA(bundle.Certs.K8s); err != nil {
		return fmt.Errorf("failed to read the Kubernetes CA: %w", err)
	}

	if spec.KubernetesAggregatorCa, err = ctrl.describeCA(bundle.Certs.K8sAggregator); err != nil {
		return fmt.Errorf("failed to read the Kubernetes aggregator CA: %w", err)
	}

	if spec.KubernetesServiceAccountKey, err = ctrl.describeKey(bundle.Certs.K8sServiceAccount); err != nil {
		return fmt.Errorf("failed to read the Kubernetes service account key: %w", err)
	}

	if spec.EtcdCa, err = ctrl.describeCA(bundle.Certs.Etcd); err != nil {
		return fmt.Errorf("failed to read the etcd CA: %w", err)
	}

	return nil
}

func (ctrl *StatusController) describeCA(ca *x509.PEMEncodedCertificateAndKey) (*specs.ClusterSecretsStatusSpec_KeyStatus, error) {
	if ca == nil {
		return nil, nil //nolint:nilnil
	}

	cert, err := ca.GetCert()
	if err != nil {
		return nil, err
	}

	status, err := ctrl.describePublicKey(cert.PublicKey)
	if err != nil {
		return nil, err
	}

	status.NotAfter = timestamppb.New(cert.NotAfter)

	return status, nil
}

func (ctrl *StatusController) describeKey(key *x509.PEMEncodedKey) (*specs.ClusterSecretsStatusSpec_KeyStatus, error) {
	if key == nil {
		return nil, nil //nolint:nilnil
	}

	privateKey, err := (&x509.PEMEncodedCertificateAndKey{Key: key.Key}).GetKey()
	if err != nil {
		return nil, err
	}

	signer, ok := privateKey.(crypto.Signer)
	if !ok {
		return nil, fmt.Errorf("unsupported key type %T", privateKey)
	}

	return ctrl.describePublicKey(signer.Public())
}

func (ctrl *StatusController) describePublicKey(publicKey crypto.PublicKey) (*specs.ClusterSecretsStatusSpec_KeyStatus, error) {
	switch key := publicKey.(type) {
	case *rsa.PublicKey:
		return &specs.ClusterSecretsStatusSpec_KeyStatus{
			Algorithm:  specs.ClusterSecretsStatusSpec_KeyStatus_RSA,
			Parameters: strconv.Itoa(key.N.BitLen()),
		}, nil
	case *ecdsa.PublicKey:
		return &specs.ClusterSecretsStatusSpec_KeyStatus{
			Algorithm:  specs.ClusterSecretsStatusSpec_KeyStatus_ECDSA,
			Parameters: key.Curve.Params().Name,
		}, nil
	case ed25519.PublicKey:
		return &specs.ClusterSecretsStatusSpec_KeyStatus{
			Algorithm: specs.ClusterSecretsStatusSpec_KeyStatus_ED25519,
		}, nil
	case *mldsa.PublicKey:
		return &specs.ClusterSecretsStatusSpec_KeyStatus{
			Algorithm:  specs.ClusterSecretsStatusSpec_KeyStatus_ML_DSA,
			Parameters: key.Parameters().String(),
		}, nil
	default:
		return nil, fmt.Errorf("unsupported key type %T", publicKey)
	}
}
