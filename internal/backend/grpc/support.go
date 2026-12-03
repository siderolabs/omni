// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package grpc

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/cosi-project/runtime/pkg/resource"
	"github.com/cosi-project/runtime/pkg/resource/meta"
	"github.com/cosi-project/runtime/pkg/safe"
	"github.com/cosi-project/runtime/pkg/state"
	"github.com/siderolabs/gen/optional"
	"github.com/siderolabs/go-talos-support/support"
	"github.com/siderolabs/go-talos-support/support/bundle"
	"github.com/siderolabs/go-talos-support/support/collectors"
	"github.com/siderolabs/talos/pkg/machinery/client"
	"go.yaml.in/yaml/v4"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"k8s.io/client-go/kubernetes"

	"github.com/siderolabs/omni/client/api/omni/management"
	"github.com/siderolabs/omni/client/pkg/omni/resources/infra"
	"github.com/siderolabs/omni/client/pkg/omni/resources/omni"
	"github.com/siderolabs/omni/client/pkg/omni/resources/siderolink"
	"github.com/siderolabs/omni/client/pkg/omni/resources/system"
	"github.com/siderolabs/omni/client/pkg/panichandler"
	"github.com/siderolabs/omni/client/pkg/supportbundle"
	"github.com/siderolabs/omni/internal/pkg/auth/actor"
	"github.com/siderolabs/omni/internal/pkg/authz"
	slink "github.com/siderolabs/omni/internal/pkg/siderolink"
)

func (s *managementServer) GetSupportBundle(req *management.GetSupportBundleRequest, serv grpc.ServerStreamingServer[management.GetSupportBundleResponse]) error {
	ctx := serv.Context()

	if req.Cluster == "" {
		return status.Error(codes.InvalidArgument, "cluster name is required")
	}

	// a support bundle is read-only, but it is collected with Omni's own access, so read access to the cluster is not enough
	err := s.checkOperation(ctx, authz.ClusterDiagnostics, req.Cluster)
	if err != nil {
		return err
	}

	var b bytes.Buffer

	archiveOutput, flushEncryption, err := encryptedOutput(req, &b, serv)
	if err != nil {
		return err
	}

	// access to the cluster is already checked, the rest runs as Omni itself
	resources, err := s.collectClusterResources(actor.MarkContextAsInternalActor(ctx), req.Cluster)
	if err != nil {
		return err
	}

	var machineIDs []string

	// the audit log entries are written on behalf of the caller, not of the internal actor
	callerCtx := ctx

	ctx = actor.MarkContextAsInternalActor(ctx)

	cols := make([]*collectors.Collector, 0, len(resources))

	for _, res := range resources {
		if res.Metadata().Type() == siderolink.LinkType {
			cols = append(cols, s.collectLogs(ctx, res.Metadata().ID()))

			machineIDs = append(machineIDs, res.Metadata().ID())
		}

		cols = append(cols, s.writeResource(res))

		cols = collectors.WithSource(cols, "omni")
	}

	// the collectors built above are not run yet, so the access is recorded before any Talos data is read
	if err = s.auditTalosAccessForNodes(callerCtx, management.ManagementService_GetSupportBundle_FullMethodName, req.Cluster, machineIDs); err != nil {
		return err
	}

	kubernetesClient, err := s.getKubernetesClient(ctx, req.Cluster)
	if err != nil {
		if err = serv.Send(&management.GetSupportBundleResponse{
			Progress: &management.GetSupportBundleResponse_Progress{
				Source: collectors.Cluster,
				Error:  fmt.Sprintf("failed to get kubernetes client %s", err.Error()),
			},
		}); err != nil {
			return err
		}
	}

	progress := make(chan bundle.Progress)

	// the clients are closed only after the bundle is complete
	talosClients := newTalosClientGroup(s.talosClientFactory)
	defer talosClients.Close()

	options := bundle.NewOptions(
		bundle.WithArchiveOutput(archiveOutput),
		bundle.WithKubernetesClient(kubernetesClient),
		bundle.WithTalosClientProvider(func(ctx context.Context, machineID string) (context.Context, *client.Client, error) {
			c, clientErr := talosClients.GetForMachine(ctx, machineID)
			if clientErr != nil {
				return ctx, nil, clientErr
			}

			return ctx, c.Client, nil
		}),
		bundle.WithNodes(machineIDs...),
		bundle.WithNumWorkers(4),
		bundle.WithProgressChan(progress),
		bundle.WithLogOutput(io.Discard),
	)

	talosCollectors, err := collectors.GetForOptions(ctx, options)
	if err != nil {
		if err = serv.Send(&management.GetSupportBundleResponse{
			Progress: &management.GetSupportBundleResponse_Progress{
				Source: collectors.Cluster,
				Error:  err.Error(),
			},
		}); err != nil {
			return err
		}
	}

	cols = append(cols, talosCollectors...)

	eg := panichandler.NewErrGroup()

	eg.Go(func() error {
		for p := range progress {
			var errString string
			if p.Error != nil {
				errString = p.Error.Error()
			}

			if err = serv.Send(&management.GetSupportBundleResponse{
				Progress: &management.GetSupportBundleResponse_Progress{
					Source: p.Source,
					State:  p.State,
					Total:  int32(p.Total),
					Error:  errString,
				},
			}); err != nil {
				return err
			}
		}

		return nil
	})

	eg.Go(func() error {
		defer close(progress)

		return support.CreateSupportBundle(ctx, options, cols...)
	})

	if err = eg.Wait(); err != nil {
		return err
	}

	if err = flushEncryption(); err != nil {
		return err
	}

	return serv.Send(&management.GetSupportBundleResponse{
		BundleData: b.Bytes(),
	})
}

// encryptedOutput wraps dst with an age layer when the request asks for encryption, and reports the
// recipients to the client before any collection happens.
//
// The returned flush must be called once the archive is finalized, to write out the trailing age data.
func encryptedOutput(
	req *management.GetSupportBundleRequest,
	dst io.Writer,
	serv grpc.ServerStreamingServer[management.GetSupportBundleResponse],
) (io.Writer, func() error, error) {
	if !req.Encrypt {
		if len(req.EncryptionRecipients) > 0 || req.EncryptionNoDefaultRecipients {
			return nil, nil, status.Error(codes.InvalidArgument, "encryption recipients cannot be set when encryption is disabled")
		}

		return dst, func() error { return nil }, nil
	}

	// set the age layer up before collecting anything, so a malformed recipient key fails right away
	encWriter, recipients, err := supportbundle.Encrypt(dst, supportbundle.EncryptionOptions{
		Recipients:          req.EncryptionRecipients,
		NoDefaultRecipients: req.EncryptionNoDefaultRecipients,
	})
	if err != nil {
		return nil, nil, status.Error(codes.InvalidArgument, err.Error())
	}

	if err = serv.Send(&management.GetSupportBundleResponse{EncryptionRecipients: recipients}); err != nil {
		return nil, nil, err
	}

	return encWriter, encWriter.Close, nil
}

func (s *managementServer) writeResource(res resource.Resource) *collectors.Collector {
	filename := fmt.Sprintf("omni/resources/%s-%s.yaml", res.Metadata().Type(), res.Metadata().ID())

	return collectors.NewCollector(filename, func() ([]byte, error) {
		raw, err := resource.MarshalYAML(res)
		if err != nil {
			return nil, err
		}

		return yaml.Marshal(raw)
	})
}

func (s *managementServer) collectLogs(ctx context.Context, machineID string) *collectors.Collector {
	filename := fmt.Sprintf("omni/machine-logs/%s.log", machineID)

	return collectors.NewCollector(filename, func() ([]byte, error) {
		r, err := s.logHandler.GetReader(ctx, slink.MachineID(machineID), false, optional.None[int32]())
		if err != nil {
			if errors.Is(err, slink.ErrLogStoreNotFound) {
				return []byte{}, nil
			}

			return nil, err
		}

		defer r.Close() //nolint:errcheck

		var b bytes.Buffer

		for {
			l, err := r.ReadLine(ctx)
			if err != nil {
				if errors.Is(err, io.EOF) {
					break
				}

				return nil, err
			}

			b.WriteString(string(l) + "\n")
		}

		return b.Bytes(), nil
	})
}

//nolint:gocognit
func (s *managementServer) collectClusterResources(ctx context.Context, cluster string) ([]resource.Resource, error) {
	st := s.omniState

	var resources []resource.Resource

	clusterQuery := []state.ListOption{
		state.WithLabelQuery(
			resource.LabelEqual(omni.LabelCluster, cluster),
		),
	}

	resourcesToGet := []struct {
		rt          resource.Type
		id          resource.ID
		listOptions []state.ListOption
	}{
		{
			rt: omni.ClusterType,
			id: cluster,
		},
		{
			rt: omni.ClusterTaintType,
			id: cluster,
		},
		{
			rt: omni.ClusterStatusType,
			id: cluster,
		},
		{
			rt: omni.KubernetesUpgradeStatusType,
			id: cluster,
		},
		{
			rt: omni.TalosUpgradeStatusType,
			id: cluster,
		},
		{
			rt: omni.LoadBalancerStatusType,
			id: cluster,
		},
		{
			rt: omni.KubernetesUpgradeManifestStatusType,
			id: cluster,
		},
		{
			rt: omni.ClusterBootstrapStatusType,
			id: cluster,
		},
		{
			rt: omni.ClusterKubernetesManifestsStatusType,
			id: cluster,
		},
		{
			rt:          omni.MachineSetType,
			listOptions: clusterQuery,
		},
		{
			rt:          omni.MachineSetStatusType,
			listOptions: clusterQuery,
		},
		{
			rt:          omni.MachineSetNodeType,
			listOptions: clusterQuery,
		},
		{
			rt:          omni.ClusterMachineType,
			listOptions: clusterQuery,
		},
		{
			rt:          omni.ClusterMachineStatusType,
			listOptions: clusterQuery,
		},
		{
			rt:          omni.MachineOperationStatusType,
			listOptions: clusterQuery,
		},
		{
			rt:          omni.RedactedClusterMachineConfigType,
			listOptions: clusterQuery,
		},
		{
			rt:          omni.ClusterMachineConfigStatusType,
			listOptions: clusterQuery,
		},
		{
			rt:          omni.ClusterMachineTalosVersionType,
			listOptions: clusterQuery,
		},
		{
			rt:          omni.ClusterMachineIdentityType,
			listOptions: clusterQuery,
		},
		{
			rt:          omni.SchematicConfigurationType,
			listOptions: clusterQuery,
		},
		{
			rt:          omni.ExtensionsConfigurationType,
			listOptions: clusterQuery,
		},
		{
			rt:          omni.KernelArgsType,
			listOptions: clusterQuery,
		},
		{
			rt:          omni.KernelArgsStatusType,
			listOptions: clusterQuery,
		},
		{
			rt:          omni.ExposedServiceType,
			listOptions: clusterQuery,
		},
		{
			rt:          omni.DiscoveryAffiliateDeleteTaskType,
			listOptions: clusterQuery,
		},
		{
			rt:          omni.MachineConfigDiffType,
			listOptions: clusterQuery,
		},
		{
			rt:          infra.InfraMachineType,
			listOptions: clusterQuery,
		},
		{
			rt:          infra.InfraMachineStatusType,
			listOptions: clusterQuery,
		},
		{
			rt:          omni.ControlPlaneStatusType,
			listOptions: clusterQuery,
		},
		{
			rt:          omni.MachinePendingUpdatesType,
			listOptions: clusterQuery,
		},
		{
			rt:          omni.DryRunStatusType,
			listOptions: clusterQuery,
		},
	}

	machineIDs := map[string]struct{}{}

	for _, r := range resourcesToGet {
		rd, err := safe.ReaderGetByID[*meta.ResourceDefinition](ctx, st, strings.ToLower(r.rt))
		if err != nil {
			return nil, err
		}

		md := resource.NewMetadata(rd.TypedSpec().DefaultNamespace, r.rt, r.id, resource.VersionUndefined)

		if md.ID() == "" {
			var list resource.List

			list, err = st.List(ctx, md, r.listOptions...)
			if err != nil {
				return nil, err
			}

			resources = append(resources, list.Items...)

			switch md.Type() {
			case omni.ClusterMachineType:
				fallthrough
			case omni.MachineSetNodeType:
				for _, res := range list.Items {
					machineIDs[res.Metadata().ID()] = struct{}{}
				}
			}

			continue
		}

		res, err := st.Get(ctx, md)
		if err != nil {
			if state.IsNotFoundError(err) {
				continue
			}

			return nil, err
		}

		resources = append(resources, res)
	}

	for id := range machineIDs {
		link, err := safe.ReaderGetByID[*siderolink.Link](ctx, st, id)
		if err != nil {
			if state.IsNotFoundError(err) {
				continue
			}

			return nil, err
		}

		resources = append(resources, link)

		machineStatus, err := safe.ReaderGetByID[*omni.MachineStatus](ctx, st, id)
		if err != nil {
			if state.IsNotFoundError(err) {
				continue
			}

			return nil, err
		}

		resources = append(resources, machineStatus)

		labels, err := safe.ReaderGetByID[*system.ResourceLabels[*omni.MachineStatus]](ctx, st, id)
		if err != nil {
			if state.IsNotFoundError(err) {
				continue
			}

			return nil, err
		}

		resources = append(resources, labels)

		machineConfigGenOptions, err := safe.ReaderGetByID[*omni.MachineConfigGenOptions](ctx, st, id)
		if err != nil {
			if state.IsNotFoundError(err) {
				continue
			}

			return nil, err
		}

		resources = append(resources, machineConfigGenOptions)
	}

	return resources, nil
}

func (s *managementServer) getKubernetesClient(ctx context.Context, clusterName string) (*kubernetes.Clientset, error) {
	client, err := s.kubernetesRuntime.GetClient(ctx, clusterName)
	if err != nil {
		return nil, err
	}

	return client.Clientset(), nil
}
