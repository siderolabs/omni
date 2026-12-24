// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package cluster

import (
	"context"
	_ "embed"
	"fmt"
	"slices"
	"strings"

	"github.com/cosi-project/runtime/pkg/controller"
	"github.com/cosi-project/runtime/pkg/controller/generic/qtransform"
	"github.com/cosi-project/runtime/pkg/resource"
	"github.com/siderolabs/gen/xerrors"
	"go.uber.org/zap"

	"github.com/siderolabs/omni/client/api/omni/specs"
	"github.com/siderolabs/omni/client/pkg/omni/resources/omni"
	"github.com/siderolabs/omni/internal/pkg/authz"
)

//go:embed data/omni-api-access-manifest.yaml
var omniAPIAccessManifest []byte

// OmniAPIAccessPolicy is which service accounts the workloads of a cluster may request
// with the ServiceAccount.omni.sidero.dev resources.
type OmniAPIAccessPolicy struct {
	rules []omniAPIAccessRule
}

type omniAPIAccessRule struct {
	namespaces []string
	roles      []string
}

// NewOmniAPIAccessPolicy returns the policy of the cluster, it comes from the OmniAPIAccess cluster feature.
func NewOmniAPIAccessPolicy(cluster *omni.Cluster) OmniAPIAccessPolicy {
	var policy OmniAPIAccessPolicy

	if cluster.Metadata().Phase() == resource.PhaseTearingDown {
		return policy
	}

	if access := cluster.TypedSpec().Value.GetFeatures().GetOmniApiAccess(); access.GetEnabled() {
		policy.rules = append(policy.rules, omniAPIAccessRule{
			namespaces: access.GetAllowedNamespaces(),
			roles:      access.GetAllowedRoles(),
		})
	}

	return policy
}

// Active reports whether any service account may be requested.
func (p OmniAPIAccessPolicy) Active() bool {
	return len(p.rules) > 0
}

// Check returns an error if the service account with the roles may not be requested in the namespace.
func (p OmniAPIAccessPolicy) Check(namespace string, roles []string) error {
	if len(roles) == 0 {
		return fmt.Errorf("no roles requested")
	}

	allowedRoles := make([]string, 0, len(authz.ClusterServiceAccountRoles()))
	for _, role := range authz.ClusterServiceAccountRoles() {
		allowedRoles = append(allowedRoles, role.Name)
	}

	for _, role := range roles {
		// the cluster feature is validated, but the list may change in a new version
		if !slices.Contains(allowedRoles, role) {
			return fmt.Errorf("role %q can't be given to the cluster service accounts", role)
		}
	}

	namespaceAllowed := false

	for _, rule := range p.rules {
		if !slices.Contains(rule.namespaces, namespace) {
			continue
		}

		namespaceAllowed = true

		if !slices.ContainsFunc(roles, func(role string) bool { return !slices.Contains(rule.roles, role) }) {
			return nil
		}
	}

	if !namespaceAllowed {
		return fmt.Errorf("service accounts are not allowed in the namespace %q", namespace)
	}

	return fmt.Errorf("the roles %s are not allowed in the namespace %q", strings.Join(roles, ", "), namespace)
}

// OmniAPIAccessManifestGroupID returns the ID of the manifest group of the Omni API access of the cluster.
func OmniAPIAccessManifestGroupID(clusterID resource.ID) resource.ID {
	return fmt.Sprintf("cluster-%s-omni-api-access", clusterID)
}

// OmniAPIAccessController puts the ServiceAccount.omni.sidero.dev custom resource definition into the clusters
// where the workloads may request Omni service accounts.
type OmniAPIAccessController struct {
	*qtransform.QController[*omni.Cluster, *omni.KubernetesManifestGroup]
}

// NewOmniAPIAccessController creates a new OmniAPIAccessController.
func NewOmniAPIAccessController() *OmniAPIAccessController {
	ctrl := &OmniAPIAccessController{}

	ctrl.QController = qtransform.NewQController(
		qtransform.Settings[*omni.Cluster, *omni.KubernetesManifestGroup]{
			Name: "OmniAPIAccessController",
			MapMetadataFunc: func(cluster *omni.Cluster) *omni.KubernetesManifestGroup {
				return omni.NewKubernetesManifestGroup(OmniAPIAccessManifestGroupID(cluster.Metadata().ID()))
			},
			UnmapMetadataFunc: func(km *omni.KubernetesManifestGroup) *omni.Cluster {
				cluster, _ := km.Metadata().Labels().Get(omni.LabelCluster)

				return omni.NewCluster(cluster)
			},
			TransformFunc: ctrl.transform,
		},
		qtransform.WithOutputKind(controller.OutputShared),
	)

	return ctrl
}

func (ctrl *OmniAPIAccessController) transform(_ context.Context, _ controller.Reader, _ *zap.Logger,
	cluster *omni.Cluster, kubernetesManifestGroup *omni.KubernetesManifestGroup,
) error {
	if !NewOmniAPIAccessPolicy(cluster).Active() {
		return xerrors.NewTaggedf[qtransform.DestroyOutputTag]("the cluster %q has no Omni API access", cluster.Metadata().ID())
	}

	kubernetesManifestGroup.Metadata().Labels().Set(omni.LabelCluster, cluster.Metadata().ID())
	kubernetesManifestGroup.Metadata().Labels().Set(omni.LabelSystemManifest, "")
	kubernetesManifestGroup.TypedSpec().Value.Mode = specs.KubernetesManifestGroupSpec_FULL

	return kubernetesManifestGroup.TypedSpec().Value.SetUncompressedData(omniAPIAccessManifest)
}
