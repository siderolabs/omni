// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package grpc

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/blang/semver/v4"
	"github.com/cosi-project/runtime/pkg/safe"
	"github.com/siderolabs/image-factory/pkg/client"
	"github.com/siderolabs/image-factory/pkg/schematic"
	"github.com/siderolabs/talos/pkg/machinery/imager/imageropts"
	"github.com/siderolabs/talos/pkg/machinery/imager/quirks"
	"github.com/siderolabs/talos/pkg/machinery/resources/runtime"
	"go.uber.org/zap"
	"go.yaml.in/yaml/v4"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/siderolabs/omni/client/api/omni/management"
	"github.com/siderolabs/omni/client/pkg/constants"
	"github.com/siderolabs/omni/client/pkg/imagefactory"
	"github.com/siderolabs/omni/client/pkg/meta"
	"github.com/siderolabs/omni/client/pkg/omni/resources/omni"
	siderolinkres "github.com/siderolabs/omni/client/pkg/omni/resources/siderolink"
	"github.com/siderolabs/omni/client/pkg/siderolink"
	imagefactoryinternal "github.com/siderolabs/omni/internal/backend/imagefactory"
	"github.com/siderolabs/omni/internal/pkg/auth/actor"
	"github.com/siderolabs/omni/internal/pkg/authz"
	"github.com/siderolabs/omni/internal/pkg/authz/grants"
)

// CreateSchematic implements managementServer.
func (s *managementServer) CreateSchematic(ctx context.Context, request *management.CreateSchematicRequest) (*management.CreateSchematicResponse, error) {
	// creating a schematic is equivalent to creating a machine
	if err := s.checkResourceGroup(ctx, authz.MachineManagement, authz.Create, ""); err != nil {
		return nil, err
	}

	joinOptions, tunnelEnabled, err := s.getJoinOptions(ctx, request.SiderolinkGrpcTunnelMode, request.JoinToken)
	if err != nil {
		return nil, err
	}

	joinDocuments, err := joinOptions.RenderJoinConfig()
	if err != nil {
		return nil, fmt.Errorf("failed to render the join config: %w", err)
	}

	slices.Sort(request.Extensions)
	request.Extensions = slices.Compact(request.Extensions)

	customization := schematic.Customization{
		ExtraKernelArgs: request.ExtraKernelArgs,
		SystemExtensions: schematic.SystemExtensions{
			OfficialExtensions: request.Extensions,
		},
		EmbeddedMachineConfiguration: request.EmbeddedMachineConfig,
	}

	if request.Bootloader != management.SchematicBootloader_BOOT_AUTO {
		customization.Bootloader = imageropts.BootloaderKind(request.Bootloader)
	}

	for key, value := range request.MetaValues {
		if !meta.CanSetMetaKey(int(key)) {
			return nil, status.Errorf(codes.InvalidArgument, "meta key %s is not allowed to be set in the schematic, as it's reserved by Talos", runtime.MetaKeyTagToID(uint8(key)))
		}

		customization.Meta = append(customization.Meta, schematic.MetaValue{
			Key:   uint8(key),
			Value: value,
		})

		// validate that labels meta has the correct format
		if key == meta.LabelsMeta {
			var labels *meta.ImageLabels

			labels, err = meta.ParseLabels([]byte(value))
			if err != nil {
				return nil, status.Errorf(codes.InvalidArgument, "failed to parse machine labels: %s", err)
			}

			if labels.Labels == nil {
				return nil, status.Errorf(codes.InvalidArgument, "machine labels are empty")
			}

			if labels.LegacyLabels != nil {
				return nil, status.Errorf(codes.InvalidArgument, "'initialMachineLabels' is deprecated")
			}
		}
	}

	slices.SortFunc(customization.Meta, func(a, b schematic.MetaValue) int {
		switch {
		case a.Key < b.Key:
			return 1
		case a.Key > b.Key:
			return -1
		}

		return 0
	})

	schematicRequest, err := imagefactoryinternal.WithJoinConfig(schematic.Schematic{Customization: customization}, joinOptions.GetKernelArgs(), joinDocuments, request.TalosVersion)
	if err != nil {
		return nil, fmt.Errorf("failed to add the join config to the schematic: %w", err)
	}

	schematicRequest.Overlay, err = s.getOverlay(ctx, request)
	if err != nil {
		return nil, err
	}

	var imageFactoryClient imagefactory.FactoryClient

	if request.ImageFactoryUrl != "" {
		imageFactoryClient = s.imageFactoryClients.ForURL(imagefactory.NormalizeFactoryURL(request.ImageFactoryUrl))

		if imageFactoryClient == nil {
			return nil, fmt.Errorf("no image factory client configured for the given URL %q", request.ImageFactoryUrl)
		}
	} else {
		imageFactoryClient, err = s.imageFactoryClients.ForTalosVersion(ctx, request.TalosVersion)
		if err != nil {
			return nil, fmt.Errorf("failed to get image factory client for Talos version %q: %w", request.TalosVersion, err)
		}
	}

	schematicID, schematicData, err := imageFactoryClient.EnsureSchematic(ctx, schematicRequest)
	if err != nil {
		return nil, fmt.Errorf("failed to ensure schematic: %w", err)
	}

	s.logger.Info("ensure schematic succeeded", zap.String("schematic_id", schematicID), zap.String("factory_host", imageFactoryClient.Host()))

	schematicYML, err := schematicData.Marshal()
	if err != nil {
		return nil, fmt.Errorf("failed to marshal schematic YAML: %w", err)
	}

	return &management.CreateSchematicResponse{
		SchematicId:       schematicID,
		SchematicYml:      string(schematicYML),
		GrpcTunnelEnabled: tunnelEnabled,
	}, nil
}

// CreateSchematicFromRaw implements managementServer.
func (s *managementServer) CreateSchematicFromRaw(ctx context.Context, request *management.CreateSchematicFromRawRequest) (*management.CreateSchematicResponse, error) {
	err := s.checkInstallationMedia(ctx, authz.Create)
	if err != nil {
		return nil, err
	}

	schematicRequest, err := schematic.Unmarshal(request.RawSchematic)
	if err != nil {
		return nil, fmt.Errorf("failed to unmarshal raw schematic: %w", err)
	}

	talosVersion := request.TalosVersion
	if talosVersion == "" {
		talosVersion = constants.DefaultTalosVersion
	}

	apiConfig, err := safe.StateGetByID[*siderolinkres.APIConfig](ctx, s.omniState, siderolinkres.ConfigID)
	if err != nil {
		return nil, fmt.Errorf("failed to get the SideroLink API config: %w", err)
	}

	*schematicRequest, err = imagefactoryinternal.WithTrustedRoots(*schematicRequest, apiConfig.TypedSpec().Value.TrustedRoots, talosVersion)
	if err != nil {
		return nil, fmt.Errorf("failed to add the trusted roots to the schematic: %w", err)
	}

	factoryClient, err := s.imageFactoryClients.ForTalosVersion(ctx, talosVersion)
	if err != nil {
		return nil, fmt.Errorf("failed to get image factory client for Talos version: %w", err)
	}

	schematicID, _, err := factoryClient.EnsureSchematic(ctx, *schematicRequest)
	if err != nil {
		return nil, fmt.Errorf("failed to ensure raw schematic: %w", err)
	}

	s.logger.Info("ensure raw schematic succeeded", zap.String("schematic_id", schematicID), zap.String("factory_host", factoryClient.Host()))

	return &management.CreateSchematicResponse{
		SchematicId: schematicID,
	}, nil
}

// installationMediaKinds maps the wire enum onto the kinds the image factory serves.
var installationMediaKinds = map[management.InstallationMediaURLRequest_InstallationMediaKind]imagefactory.InstallationMediaKind{
	management.InstallationMediaURLRequest_INSTALLATION_MEDIA_KIND_PXE:  imagefactory.InstallationMediaKindPXE,
	management.InstallationMediaURLRequest_INSTALLATION_MEDIA_KIND_ISO:  imagefactory.InstallationMediaKindISO,
	management.InstallationMediaURLRequest_INSTALLATION_MEDIA_KIND_DISK: imagefactory.InstallationMediaKindDisk,
}

// GetInstallationMediaURL implements managementServer.
func (s *managementServer) GetInstallationMediaURL(ctx context.Context, request *management.InstallationMediaURLRequest) (*management.InstallationMediaURLResponse, error) {
	// check that the caller can read installation media: the schematic already exists, nothing is created here
	if err := s.checkInstallationMedia(ctx, authz.Read); err != nil {
		return nil, err
	}

	ctx = actor.MarkContextAsInternalActor(ctx)

	kind, ok := installationMediaKinds[request.InstallationMediaKind]
	if !ok {
		return nil, status.Errorf(codes.InvalidArgument, "unknown installation media kind %s", request.InstallationMediaKind)
	}

	spec := imagefactory.MediaSpec{
		Kind:         kind,
		Platform:     request.Platform,
		Architecture: request.Architecture,
		Format:       request.Format,
		SecureBoot:   request.SecureBoot,
	}

	downloadTokens := imagefactory.WithDownloadTokens(imagefactory.DownloadTokenOptions{
		Factories: s.imageFactoryClients,
		Logger:    s.logger,
		TTL:       request.DownloadTokenTtl.AsDuration(),
	})

	media, err := imagefactory.ResolveInstallationMedia(ctx, s.omniState, request.TalosVersion, spec, request.SchematicId, request.StandaloneUrl, downloadTokens)
	if err != nil {
		if errors.Is(err, imagefactory.ErrInvalidInput) {
			return nil, status.Error(codes.InvalidArgument, err.Error())
		}

		return nil, status.Errorf(codes.Internal, "failed to resolve the installation media: %s", err)
	}

	headers := make(map[string]string, len(media.Headers))

	for name := range media.Headers {
		headers[name] = media.Headers.Get(name)
	}

	response := &management.InstallationMediaURLResponse{
		Url:              media.URL,
		Headers:          headers,
		ImageFactoryHost: media.ImageFactoryHost,
		StorageKey:       media.StorageKey,
	}

	if !media.ExpiresAt.IsZero() {
		response.ExpiresAt = timestamppb.New(media.ExpiresAt)
	}

	return response, nil
}

func (s *managementServer) getOverlay(ctx context.Context, req *management.CreateSchematicRequest) (schematic.Overlay, error) {
	if req.TalosVersion != "" {
		if _, err := semver.ParseTolerant(req.TalosVersion); err != nil {
			return schematic.Overlay{}, status.Error(codes.InvalidArgument, "invalid Talos version")
		}
	}

	if !quirks.New(req.TalosVersion).SupportsOverlay() {
		return schematic.Overlay{}, nil
	}

	if req.Overlay != nil {
		options := map[string]any{}

		if req.Overlay.Options != "" {
			if err := yaml.Unmarshal([]byte(req.Overlay.Options), &options); err != nil {
				return schematic.Overlay{}, err
			}
		}

		return schematic.Overlay{
			Name:    req.Overlay.Name,
			Image:   req.Overlay.Image,
			Options: options,
		}, nil
	}

	if req.MediaId == "" {
		return schematic.Overlay{}, nil
	}

	media, err := safe.ReaderGetByID[*omni.InstallationMedia](ctx, s.omniState, req.MediaId)
	if err != nil {
		return schematic.Overlay{}, err
	}

	if media.TypedSpec().Value.Overlay == "" {
		return schematic.Overlay{}, nil
	}

	imageFactoryClient, err := s.imageFactoryClients.ForTalosVersion(ctx, req.TalosVersion)
	if err != nil {
		return schematic.Overlay{}, fmt.Errorf("failed to get image factory client for Talos version: %w", err)
	}

	overlays, err := imageFactoryClient.OverlaysVersions(ctx, req.TalosVersion)
	if err != nil {
		return schematic.Overlay{}, fmt.Errorf("failed to get overlays list for the Talos version: %w", err)
	}

	index := slices.IndexFunc(overlays, func(value client.OverlayInfo) bool {
		return value.Name == media.TypedSpec().Value.Overlay
	})

	if index == -1 {
		return schematic.Overlay{}, fmt.Errorf("failed to find overlay with name %q", media.TypedSpec().Value.Overlay)
	}

	overlay := overlays[index]

	return schematic.Overlay{
		Name:  overlay.Name,
		Image: overlay.Image,
	}, nil
}

func (s *managementServer) getJoinOptions(
	ctx context.Context,
	grpcTunnelMode management.CreateSchematicRequest_SiderolinkGRPCTunnelMode,
	joinToken string,
) (opts *siderolink.JoinOptions, tunnelEnabled bool, err error) {
	// the callers have already checked access, the rest runs as Omni itself
	ctx = actor.MarkContextAsInternalActor(ctx)

	siderolinkAPIConfig, err := safe.StateGetByID[*siderolinkres.APIConfig](ctx, s.omniState, siderolinkres.ConfigID)
	if err != nil {
		return nil, false, fmt.Errorf("failed to get Omni connection params for the extra kernel arguments: %w", err)
	}

	// If the tunnel is enabled instance-wide or in the request, the final state is enabled
	grpcTunnelEnabled := grpcTunnelMode == management.CreateSchematicRequest_ENABLED

	if joinToken == "" {
		var defaultToken *siderolinkres.DefaultJoinToken

		defaultToken, err = safe.StateGetByID[*siderolinkres.DefaultJoinToken](ctx, s.omniState, siderolinkres.DefaultJoinTokenID)
		if err != nil {
			return nil, false, fmt.Errorf("failed to get Omni connection params for the extra kernel arguments: %w", err)
		}

		joinToken = defaultToken.TypedSpec().Value.TokenId
	}

	opts, err = siderolink.NewJoinOptions(
		siderolink.WithJoinToken(joinToken),
		siderolink.WithGRPCTunnel(grpcTunnelEnabled),
		siderolink.WithMachineAPIURL(siderolinkAPIConfig.TypedSpec().Value.MachineApiAdvertisedUrl),
		siderolink.WithTrustedRoots(siderolinkAPIConfig.TypedSpec().Value.TrustedRoots),
		siderolink.WithEventSinkPort(int(siderolinkAPIConfig.TypedSpec().Value.EventsPort)),
		siderolink.WithLogServerPort(int(siderolinkAPIConfig.TypedSpec().Value.LogsPort)),
	)
	if err != nil {
		return nil, false, err
	}

	return opts, grpcTunnelEnabled, nil
}

// checkInstallationMedia checks that the caller has the given access to installation media, which is created with Omni's credentials for the image factory.
// The infra providers need it to create machines.
func (s *managementServer) checkInstallationMedia(ctx context.Context, verb authz.Verbs) error {
	if grants.Subject(ctx).Provider {
		return nil
	}

	return s.checkResourceGroup(ctx, authz.MachineManagement, verb, "")
}
