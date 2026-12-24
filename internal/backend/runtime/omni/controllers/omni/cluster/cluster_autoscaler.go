// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package cluster

import (
	"bytes"
	"context"
	_ "embed"
	"fmt"
	"text/template"

	"github.com/blang/semver/v4"
	"github.com/cosi-project/runtime/pkg/controller"
	"github.com/cosi-project/runtime/pkg/controller/generic/qtransform"
	"github.com/cosi-project/runtime/pkg/resource"
	"github.com/cosi-project/runtime/pkg/safe"
	"github.com/cosi-project/runtime/pkg/state"
	"github.com/siderolabs/gen/xerrors"
	"go.uber.org/zap"

	"github.com/siderolabs/omni/client/api/omni/specs"
	"github.com/siderolabs/omni/client/pkg/omni/resources/omni"
)

//go:embed data/cluster-autoscaler-manifest.tmpl.yaml
var clusterAutoscalerManifestTemplate string

// ClusterAutoscalerServiceAccountName is the name of the ServiceAccount.omni.sidero.dev resource of the cluster autoscaler,
// and of the Secret with its key. They are in the kube-system namespace.
const ClusterAutoscalerServiceAccountName = "omni-cluster-autoscaler"

// clusterAutoscalerNamespace is the namespace of the cluster autoscaler.
const clusterAutoscalerNamespace = "kube-system"

// cloudProviderAddress is the address of the omni-node-autoscaler container in the cluster autoscaler pod.
const cloudProviderAddress = "127.0.0.1:8086"

// clusterAutoscalerImageRepository is the image repository of the cluster autoscaler.
const clusterAutoscalerImageRepository = "registry.k8s.io/autoscaling/cluster-autoscaler"

// clusterAutoscalerVersions maps the Kubernetes minor versions to the cluster autoscaler versions.
//
// The cluster autoscaler is released for each Kubernetes minor version, the table is bumped manually.
// It starts from the oldest Kubernetes version supported by the minimum Talos version.
var clusterAutoscalerVersions = []struct {
	version         string
	kubernetesMinor uint64
}{
	{kubernetesMinor: 28, version: "1.28.7"},
	{kubernetesMinor: 29, version: "1.29.5"},
	{kubernetesMinor: 30, version: "1.30.7"},
	{kubernetesMinor: 31, version: "1.31.5"},
	{kubernetesMinor: 32, version: "1.32.7"},
	{kubernetesMinor: 33, version: "1.33.6"},
	{kubernetesMinor: 34, version: "1.34.6"},
	{kubernetesMinor: 35, version: "1.35.3"},
	{kubernetesMinor: 36, version: "1.36.2"},
	{kubernetesMinor: 37, version: "1.37.0"},
}

// ClusterAutoscalerManifestGroupID returns the ID of the cluster autoscaler manifest group of the cluster.
func ClusterAutoscalerManifestGroupID(clusterID resource.ID) resource.ID {
	return fmt.Sprintf("cluster-%s-cluster-autoscaler", clusterID)
}

// ClusterAutoscalerController deploys the cluster autoscaler to the clusters which have autoscaled machine sets.
//
// The cluster autoscaler uses the external gRPC cloud provider API, which the omni-node-autoscaler container
// serves in the same pod. It works with Omni through the resource API, with the key of a cluster service account
// which can only scale this cluster.
type ClusterAutoscalerController struct {
	*qtransform.QController[*omni.Cluster, *omni.KubernetesManifestGroup]

	template            *template.Template
	nodeAutoscalerImage string
}

// NewClusterAutoscalerController creates a new ClusterAutoscalerController.
func NewClusterAutoscalerController(nodeAutoscalerImage string) (*ClusterAutoscalerController, error) {
	tmpl, err := template.New("cluster-autoscaler-manifests").Option("missingkey=error").Parse(clusterAutoscalerManifestTemplate)
	if err != nil {
		return nil, fmt.Errorf("failed to parse the cluster autoscaler manifest template: %w", err)
	}

	ctrl := &ClusterAutoscalerController{
		template:            tmpl,
		nodeAutoscalerImage: nodeAutoscalerImage,
	}

	ctrl.QController = qtransform.NewQController(
		qtransform.Settings[*omni.Cluster, *omni.KubernetesManifestGroup]{
			Name: "ClusterAutoscalerController",
			MapMetadataFunc: func(cluster *omni.Cluster) *omni.KubernetesManifestGroup {
				return omni.NewKubernetesManifestGroup(ClusterAutoscalerManifestGroupID(cluster.Metadata().ID()))
			},
			UnmapMetadataFunc: func(km *omni.KubernetesManifestGroup) *omni.Cluster {
				cluster, _ := km.Metadata().Labels().Get(omni.LabelCluster)

				return omni.NewCluster(cluster)
			},
			TransformFunc: ctrl.transform,
		},
		qtransform.WithExtraMappedInput[*omni.MachineSet](
			qtransform.MapExtractLabelValue[*omni.Cluster](omni.LabelCluster),
		),
		qtransform.WithOutputKind(controller.OutputShared),
	)

	return ctrl, nil
}

func (ctrl *ClusterAutoscalerController) transform(ctx context.Context, r controller.Reader, logger *zap.Logger,
	cluster *omni.Cluster, kubernetesManifestGroup *omni.KubernetesManifestGroup,
) error {
	autoscaled, err := HasAutoscaledMachineSets(ctx, r, cluster.Metadata().ID())
	if err != nil {
		return err
	}

	if !autoscaled {
		return xerrors.NewTaggedf[qtransform.DestroyOutputTag]("the cluster %q has no autoscaled machine sets", cluster.Metadata().ID())
	}

	version, exact, err := clusterAutoscalerVersion(cluster.TypedSpec().Value.KubernetesVersion)
	if err != nil {
		return err
	}

	if !exact {
		logger.Warn("no cluster autoscaler release for the Kubernetes version, using the closest one",
			zap.String("kubernetes_version", cluster.TypedSpec().Value.KubernetesVersion),
			zap.String("cluster_autoscaler_version", version),
		)
	}

	var buf bytes.Buffer

	if err = ctrl.template.Execute(&buf, struct {
		Image                string
		NodeAutoscalerImage  string
		CloudProviderAddress string
		ServiceAccountName   string
		ClusterID            string
	}{
		Image:                clusterAutoscalerImageRepository + ":v" + version,
		NodeAutoscalerImage:  ctrl.nodeAutoscalerImage,
		CloudProviderAddress: cloudProviderAddress,
		ServiceAccountName:   ClusterAutoscalerServiceAccountName,
		ClusterID:            cluster.Metadata().ID(),
	}); err != nil {
		return fmt.Errorf("failed to render the cluster autoscaler manifests: %w", err)
	}

	kubernetesManifestGroup.Metadata().Labels().Set(omni.LabelCluster, cluster.Metadata().ID())
	kubernetesManifestGroup.Metadata().Labels().Set(omni.LabelSystemManifest, "")
	kubernetesManifestGroup.TypedSpec().Value.Mode = specs.KubernetesManifestGroupSpec_FULL

	return kubernetesManifestGroup.TypedSpec().Value.SetUncompressedData(buf.Bytes())
}

// HasAutoscaledMachineSets reports whether the cluster has worker machine sets with the Auto machine allocation type.
func HasAutoscaledMachineSets(ctx context.Context, r controller.Reader, clusterID resource.ID) (bool, error) {
	machineSets, err := safe.ReaderListAll[*omni.MachineSet](ctx, r, state.WithLabelQuery(
		resource.LabelEqual(omni.LabelCluster, clusterID),
		resource.LabelExists(omni.LabelWorkerRole),
	))
	if err != nil {
		return false, fmt.Errorf("failed to list the machine sets of the cluster %q: %w", clusterID, err)
	}

	for machineSet := range machineSets.All() {
		if machineSet.Metadata().Phase() == resource.PhaseRunning && omni.IsAutoscaled(omni.GetMachineAllocation(machineSet)) {
			return true, nil
		}
	}

	return false, nil
}

// clusterAutoscalerVersion returns the cluster autoscaler version for the Kubernetes version.
//
// The versions outside the table are clamped to the closest version in the table, exact is false then.
// The cluster autoscaler is released later than Kubernetes, so without the fallback an upgrade to a new Kubernetes minor
// version would remove the running cluster autoscaler until the table is bumped.
func clusterAutoscalerVersion(kubernetesVersion string) (version string, exact bool, err error) {
	parsed, err := semver.ParseTolerant(kubernetesVersion)
	if err != nil {
		return "", false, fmt.Errorf("failed to parse the Kubernetes version %q: %w", kubernetesVersion, err)
	}

	first, last := clusterAutoscalerVersions[0], clusterAutoscalerVersions[len(clusterAutoscalerVersions)-1]

	switch {
	case parsed.Major != 1:
		return "", false, fmt.Errorf("unsupported Kubernetes major version %d", parsed.Major)
	case parsed.Minor < first.kubernetesMinor:
		return first.version, false, nil
	case parsed.Minor > last.kubernetesMinor:
		return last.version, false, nil
	}

	for _, v := range clusterAutoscalerVersions {
		if v.kubernetesMinor == parsed.Minor {
			return v.version, true, nil
		}
	}

	return last.version, false, nil
}
