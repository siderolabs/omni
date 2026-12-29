// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

// Package omni implements the internal service runtime.
package omni

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"slices"
	"time"

	"github.com/cosi-project/runtime/pkg/controller"
	"github.com/cosi-project/runtime/pkg/controller/generic/destroy"
	cosiruntime "github.com/cosi-project/runtime/pkg/controller/runtime"
	"github.com/cosi-project/runtime/pkg/controller/runtime/options"
	cosiresource "github.com/cosi-project/runtime/pkg/resource"
	"github.com/cosi-project/runtime/pkg/resource/protobuf"
	"github.com/cosi-project/runtime/pkg/safe"
	"github.com/cosi-project/runtime/pkg/state"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/siderolabs/gen/optional"
	clientconfig "github.com/siderolabs/talos/pkg/machinery/client/config"
	"github.com/siderolabs/talos/pkg/machinery/role"
	"github.com/stripe/stripe-go/v87"
	"go.uber.org/zap"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/siderolabs/omni/client/api/common"
	"github.com/siderolabs/omni/client/api/omni/resources"
	"github.com/siderolabs/omni/client/pkg/constants"
	"github.com/siderolabs/omni/client/pkg/cosi/labels"
	"github.com/siderolabs/omni/client/pkg/imagefactory"
	"github.com/siderolabs/omni/client/pkg/omni/resources/auth"
	rescommon "github.com/siderolabs/omni/client/pkg/omni/resources/common"
	"github.com/siderolabs/omni/client/pkg/omni/resources/infra"
	"github.com/siderolabs/omni/client/pkg/omni/resources/omni"
	resourceregistry "github.com/siderolabs/omni/client/pkg/omni/resources/registry"
	siderolinkres "github.com/siderolabs/omni/client/pkg/omni/resources/siderolink"
	"github.com/siderolabs/omni/client/pkg/omni/resources/system"
	virtualres "github.com/siderolabs/omni/client/pkg/omni/resources/virtual"
	pkgruntime "github.com/siderolabs/omni/client/pkg/runtime"
	"github.com/siderolabs/omni/internal/backend/dns"
	"github.com/siderolabs/omni/internal/backend/kernelargs"
	"github.com/siderolabs/omni/internal/backend/logging"
	"github.com/siderolabs/omni/internal/backend/machineoperation"
	"github.com/siderolabs/omni/internal/backend/powerstage"
	"github.com/siderolabs/omni/internal/backend/resourcelogger"
	"github.com/siderolabs/omni/internal/backend/runtime"
	"github.com/siderolabs/omni/internal/backend/runtime/cosi"
	"github.com/siderolabs/omni/internal/backend/runtime/helpers"
	omnictrl "github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/omni"
	authctrl "github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/omni/auth"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/omni/cluster"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/omni/clustermachine"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/omni/clusterserviceaccount"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/omni/etcdbackup/store"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/omni/image"
	imagefactoryctrl "github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/omni/imagefactory"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/omni/infraprovider"
	installdiskctrl "github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/omni/installdisk"
	kernelargsctrl "github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/omni/kernelargs"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/omni/kubernetes"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/omni/machine"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/omni/machineconfig"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/omni/machineupgrade"
	metricsctrl "github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/omni/metrics"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/omni/redactedmachineconfig"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/omni/schematic"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/omni/secrets"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/omni/talosupgrade"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/validations"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/virtual"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/virtual/pkg/producers"
	"github.com/siderolabs/omni/internal/backend/runtime/talos"
	"github.com/siderolabs/omni/internal/backend/services/workloadproxy"
	"github.com/siderolabs/omni/internal/backend/talos/lifecycle"
	"github.com/siderolabs/omni/internal/pkg/auth/actor"
	"github.com/siderolabs/omni/internal/pkg/config"
	omniconstants "github.com/siderolabs/omni/internal/pkg/constants"
	newgroup "github.com/siderolabs/omni/internal/pkg/errgroup"
	"github.com/siderolabs/omni/internal/pkg/imagefactory/tokenfile"
	"github.com/siderolabs/omni/internal/pkg/siderolink"
)

// Name is the runtime time.
var Name = common.Runtime_Omni.String()

// Runtime implements Omni internal runtime.
type Runtime struct {
	controllerRuntime  *cosiruntime.Runtime
	talosClientFactory *talos.ClientFactory
	kubernetesRuntime  omnictrl.KubernetesRuntime
	storeFactory       store.Factory

	dnsService              *dns.Service
	workloadProxyReconciler *workloadproxy.Reconciler
	resourceLogger          *resourcelogger.Logger

	// resource state for internal consumers
	state       state.State
	cachedState state.State
	virtual     *virtual.State

	logger            *zap.Logger
	powerStageWatcher *powerstage.Watcher
}

// NewRuntime creates a new Omni runtime.
//
//nolint:maintidx
func NewRuntime(cfg *config.Params, talosClientFactory *talos.ClientFactory, dnsService *dns.Service, workloadProxyReconciler *workloadproxy.Reconciler,
	resourceLogger *resourcelogger.Logger, imageFactoryClients *imagefactory.Clients, imageFactoryTokens *tokenfile.Set, linkCounterDeltaCh <-chan siderolink.LinkCounterDeltas,
	siderolinkEventsCh <-chan *omni.MachineStatusSnapshot, installEventCh <-chan cosiresource.ID, st *State, metricsRegistry prometheus.Registerer,
	discoveryClientCache omnictrl.DiscoveryClientCache, kubernetesRuntime omnictrl.KubernetesRuntime,
	lifecycleManager *lifecycle.Manager, machineOperations *machineoperation.Reporter, logger *zap.Logger,
) (*Runtime, error) {
	var opts []options.Option

	if !cfg.Features.GetDisableControllerRuntimeCache() {
		opts = append(opts, RuntimeCacheOptions()...)
	}

	defaultState := st.Default()

	controllerRuntime, err := cosiruntime.NewRuntime(defaultState, logger, opts...)
	if err != nil {
		return nil, err
	}

	etcdBackupStoreFactory := st.StoreFactory()

	trustedRoots, err := cfg.ReadTrustedRoots()
	if err != nil {
		return nil, err
	}

	powerStageEventsCh := make(chan *omni.MachineStatusSnapshot)
	powerStageWatcher := powerstage.NewWatcher(defaultState, powerStageEventsCh, logger.With(logging.Component("power_stage_watcher")), powerstage.WatcherOptions{})

	uploadLimitPerSecondBytes := cfg.EtcdBackup.GetUploadLimitMbps() * 125000     // Mbit in bytes
	downloadLimitPerSecondBytes := cfg.EtcdBackup.GetDownloadLimitMbps() * 125000 // Mbit in bytes

	etcdBackupStoreFactory.SetThroughputs(uploadLimitPerSecondBytes, downloadLimitPerSecondBytes)
	metricsRegistry.MustRegister(etcdBackupStoreFactory)

	backupController, err := omnictrl.NewEtcdBackupController(omnictrl.EtcdBackupControllerSettings{
		ClientMaker: func(ctx context.Context, clusterName string) (omnictrl.TalosClient, error) {
			return talosClientFactory.GetForCluster(ctx, clusterName)
		},
		StoreFactory: etcdBackupStoreFactory,
		TickInterval: cfg.EtcdBackup.GetTickInterval(),
		Jitter:       cfg.EtcdBackup.GetJitter(),
	})
	if err != nil {
		return nil, err
	}

	clusterManifestControllers, err := newClusterManifestControllers(cfg, kubernetesRuntime)
	if err != nil {
		return nil, err
	}

	controllers := []controller.Controller{
		&metricsctrl.UserMetricsController{},
		omnictrl.NewCertRefreshTickController(constants.CertificateValidityTime / 10), // issue ticks at 10% of the validity, as we refresh certificates at 50% of the validity
		authctrl.NewBuiltInRoleController(),
		cluster.NewCleanupController(kubernetesRuntime),
		omnictrl.NewMachineSetController(),
		&omnictrl.ClusterMachineIdentityController{},
		&metricsctrl.ClusterMachineStatusMetricsController{},
		omnictrl.NewClusterMachineController(),
		&omnictrl.ClusterMachineEncryptionController{},
		&metricsctrl.ClusterMetricsController{},
		&metricsctrl.ClusterStatusMetricsController{},
		&omnictrl.ConfigPatchCleanupController{},
		&metricsctrl.ConfigPatchMetricsController{},
		omnictrl.NewEtcdBackupOverallStatusController(),
		backupController,
		omnictrl.NewImagePullStatusController(&image.TalosImageClient{
			TalosClientFactory: talosClientFactory,
			NodeResolver:       dnsService,
		}),
		imagefactoryctrl.NewAuthController(&cfg.Registries, cfg.Account.GetName(), imageFactoryClients, imageFactoryTokens),
		omnictrl.NewKubernetesStatusController(kubernetesRuntime, cfg.Services.Api.URL(), cfg.Services.WorkloadProxy.GetSubdomain(),
			cfg.Services.WorkloadProxy.GetEnabled(), cfg.Services.WorkloadProxy.GetUseOmniSubdomain()),
		&omnictrl.LoadBalancerController{
			LBConfig: cfg.Services.LoadBalancer,
		},
		omnictrl.NewMachineCleanupController(),
		metricsctrl.NewMachineStatusMetricsController(cfg.Account.GetMaxRegisteredMachines(), cfg.DisconnectBelowTalosVersionFloor()),
		omnictrl.NewVersionsController(
			imageFactoryClients,
			st.Default(),
			cfg.Features.GetEnableTalosPreReleaseVersions(),
			cfg.Features.GetEnableKubernetesPreReleaseVersions(),
			cfg.Registries.GetKubernetes(),
		),
		omnictrl.NewClusterLoadBalancerController(
			cfg.Services.LoadBalancer.GetMinPort(),
			cfg.Services.LoadBalancer.GetMaxPort(),
		),
		omnictrl.NewInstallationMediaController(cfg.Account.GetName()),
		omnictrl.NewKeyPrunerController(
			cfg.Auth.KeyPruner.GetInterval(),
		),
		&omnictrl.OngoingTaskController{},
		omnictrl.NewMachineRequestStatusCleanupController(),
		omnictrl.NewInfraProviderCleanupController(),
		omnictrl.NewLinkCleanupController(),
		authctrl.NewIdentityCleanupController(),
		authctrl.NewPublicKeyCleanupController(),
	}

	peers := siderolink.NewPeersPool(logger, siderolink.DefaultWireguardHandler)

	exraKernelArgsInitializer, err := kernelargs.NewInitializer(defaultState, logger)
	if err != nil {
		return nil, fmt.Errorf("failed to create extra kernel args initializer: %w", err)
	}

	qcontrollers := []controller.QController{
		// destroy controller for Link, which is not part of the user-managed resource set
		destroy.NewController[*siderolinkres.Link](optional.Some[uint](4)),

		omnictrl.NewBackupDataController(),
		cluster.NewBootstrapStatusController(etcdBackupStoreFactory),
		cluster.NewConfigVersionController(),
		omnictrl.NewClusterDestroyStatusController(),
		omnictrl.NewMachineSetDestroyStatusController(),
		omnictrl.NewClusterEndpointController(),
		omnictrl.NewClusterKubernetesNodesController(),
		omnictrl.NewClusterMachineConfigController(
			cfg.Registries.Mirrors,
			cfg.Registries,
		),
		omnictrl.NewClusterMachineTeardownController(omnictrl.NewGetKubernetesClientFunc(kubernetesRuntime)),
		omnictrl.NewMachineConfigGenOptionsController(imageFactoryClients),
		omnictrl.NewMachineStatusController(imageFactoryClients, exraKernelArgsInitializer),
		machineconfig.NewExtractionController(machineconfig.NewReader(talosClientFactory)),
		machineconfig.NewStatusController(lifecycleManager, machineconfig.WithMachineOperations(machineOperations)),
		machineconfig.NewDryRunStatusController(talosClientFactory),
		omnictrl.NewClusterMachineEncryptionKeyController(),
		omnictrl.NewClusterMachineStatusController(),
		omnictrl.NewClusterStatusController(cfg.Services.EmbeddedDiscoveryService.GetEnabled()),
		cluster.NewDiagnosticsController(),
		cluster.NewUUIDController(),
		cluster.NewControlPlaneStatusController(),
		omnictrl.NewDiscoveryServiceConfigPatchController(cfg.Services.EmbeddedDiscoveryService.GetPort()),
		cluster.NewStaticEndpointsConfigPatchController(),
		omnictrl.NewKubernetesNodeAuditController(omnictrl.NewGetKubernetesClientFunc(kubernetesRuntime), time.Minute),
		omnictrl.NewEtcdBackupEncryptionController(),
		omnictrl.NewClusterWorkloadProxyStatusController(workloadProxyReconciler),
		omnictrl.NewKubeconfigController(constants.CertificateValidityTime),
		omnictrl.NewKubernetesUpgradeManifestStatusController(talosClientFactory, kubernetesRuntime),
		omnictrl.NewKubernetesUpgradeStatusController(),
		omnictrl.NewMachineController(),
		omnictrl.NewMachineExtensionsController(),
		omnictrl.NewMachineSetStatusController(),
		omnictrl.NewMachineSetNodeController(),
		omnictrl.NewMachineSetScaleRequestCleanupController(),
		omnictrl.NewMachineSetEtcdAuditController(talosClientFactory, time.Minute),
		redactedmachineconfig.NewController(redactedmachineconfig.ControllerOptions{}),
		schematic.NewConfigurationController(imageFactoryClients),
		secrets.NewSecretsController(etcdBackupStoreFactory, useECDSAServiceAccountKeys(logger)),
		&secrets.ImportedClusterSecretsCleanupController{},
		secrets.NewTalosConfigController(constants.CertificateValidityTime),
		omnictrl.NewTalosExtensionsController(imageFactoryClients),
		omnictrl.NewMachineStatusSnapshotController(siderolinkEventsCh, powerStageEventsCh),
		omnictrl.NewMachineProvisionController(),
		omnictrl.NewMachineRequestLinkController(defaultState),
		omnictrl.NewLabelsExtractorController[*omni.MachineStatus](),
		omnictrl.NewMachineRequestSetStatusController(),
		omnictrl.NewClusterMachineRequestStatusController(),
		omnictrl.NewMachineTeardownController(),
		omnictrl.NewInfraMachineController(installEventCh),
		omnictrl.NewBMCConfigController(),
		omnictrl.NewInfraProviderConfigPatchController(),
		omnictrl.NewLinkStatusController[*siderolinkres.Link](peers, cfg.DisconnectBelowTalosVersionFloor()),
		// pending machines are created only after the provision request passed the Talos version floor check
		omnictrl.NewLinkStatusController[*siderolinkres.PendingMachine](peers, false),
		omnictrl.NewPendingMachineStatusController(),
		omnictrl.NewMaintenanceConfigStatusController(
			omnictrl.NewMaintenanceClientFactory(talosClientFactory),
			cfg.Services.Siderolink.GetEventSinkPort(),
			cfg.Services.Siderolink.GetLogServerPort(),
			trustedRoots,
			st.Default(),
			cfg.Registries.Mirrors,
			omnictrl.WithMaintenanceMachineOperations(machineOperations),
		),
		omnictrl.NewDiscoveryAffiliateDeleteTaskController(discoveryClientCache),
		omnictrl.NewServiceAccountStatusController(),
		authctrl.NewIdentityStatusController(),
		omnictrl.NewInfraMachineRegistrationController(),
		omnictrl.NewSiderolinkAPIConfigController(cfg.Services.MachineAPIURL(), cfg.Services.Siderolink, trustedRoots),
		omnictrl.NewProviderJoinConfigController(),
		omnictrl.NewMachineJoinConfigController(),
		omnictrl.NewConnectionParamsController(cfg.Services.MachineAPIURL(), cfg.Services.Siderolink),
		omnictrl.NewJoinTokenStatusController(),
		omnictrl.NewNodeUniqueTokenCleanupController(time.Minute),
		clustermachine.NewConfigPatchesController(),
		secrets.NewSecretRotationStatusController(&secrets.KubernetesClientFactory{}),
		secrets.NewStatusController(),
		machineupgrade.NewStatusController(imageFactoryClients, lifecycleManager),
		kernelargsctrl.NewStatusController(),
		installdiskctrl.NewStatusController(),
		talosupgrade.NewStatusController(kubernetesRuntime),
		infraprovider.NewCombinedStatusController(constants.InfraProviderHealthCheckInterval),
		machine.NewStatusLinkController(linkCounterDeltaCh),
		kubernetes.NewClusterManifestsStatusController(kubernetesRuntime),
		omnictrl.NewMachineOperationStatusController(machineOperations),
	}

	qcontrollers = append(qcontrollers, clusterManifestControllers...)

	// register a destroy controller for each user-managed resource type
	for _, resource := range resourceregistry.Resources {
		rd := resource.ResourceDefinition()
		if !slices.Contains(rescommon.UserManagedResourceTypes, rd.Type) {
			continue
		}

		qcontrollers = append(qcontrollers, destroy.NewControllerForResource(rd, optional.Some[uint](4)))
	}

	if cfg.Auth.Saml.GetEnabled() {
		controllers = append(
			controllers,
			&omnictrl.SAMLAssertionController{},
		)
	}

	if cfg.Services.Siderolink.GetJoinTokensMode() != config.SiderolinkServiceJoinTokensModeLegacy {
		qcontrollers = append(
			qcontrollers,
			omnictrl.NewNodeUniqueTokenStatusController(),
		)
	}

	if cfg.Logs.Stripe.GetEnabled() {
		stripeAPIKey, ok := os.LookupEnv("STRIPE_API_KEY")
		if !ok {
			return nil, fmt.Errorf("environment variable STRIPE_API_KEY is not set")
		}

		subscriptionItemID, ok := os.LookupEnv("STRIPE_SUBSCRIPTION_ITEM_ID")
		if !ok {
			return nil, fmt.Errorf("environment variable STRIPE_SUBSCRIPTION_ITEM_ID is not set")
		}

		stripeClient := stripe.NewClient(stripeAPIKey)

		controllers = append(
			controllers,
			omnictrl.NewStripeMetricsReporterController(stripeClient, subscriptionItemID, cfg.Logs.Stripe.GetMinCommit()),
		)
	}

	for _, c := range controllers {
		if err = controllerRuntime.RegisterController(c); err != nil {
			return nil, err
		}

		if collector, ok := c.(prometheus.Collector); ok {
			metricsRegistry.MustRegister(collector)
		}
	}

	for _, c := range qcontrollers {
		if err = controllerRuntime.RegisterQController(c); err != nil {
			return nil, err
		}

		if collector, ok := c.(prometheus.Collector); ok {
			metricsRegistry.MustRegister(collector)
		}
	}

	//nolint:lll
	expvarCollector := collectors.NewExpvarCollector(map[string]*prometheus.Desc{
		"controller_crashes":         prometheus.NewDesc("omni_runtime_controller_crashes", "Number of controller-runtime controller crashes by controller name.", []string{"controller"}, nil),
		"controller_wakeups":         prometheus.NewDesc("omni_runtime_controller_wakeups", "Number of controller-runtime controller wakeups by controller name.", []string{"controller"}, nil),
		"controller_reads":           prometheus.NewDesc("omni_runtime_controller_reads", "Number of controller-runtime controller reads by controller name.", []string{"controller"}, nil),
		"controller_writes":          prometheus.NewDesc("omni_runtime_controller_writes", "Number of controller-runtime controller writes by controller name.", []string{"controller"}, nil),
		"reconcile_busy":             prometheus.NewDesc("omni_runtime_controller_busy_seconds", "Number of seconds controller-runtime controller is busy by controller name.", []string{"controller"}, nil),
		"reconcile_cycles":           prometheus.NewDesc("omni_runtime_controller_reconcile_cycles", "Number of reconcile cycles by controller name.", []string{"controller"}, nil),
		"reconcile_input_items":      prometheus.NewDesc("omni_runtime_controller_reconcile_input_items", "Number of reconciled input items by controller name.", []string{"controller"}, nil),
		"qcontroller_crashes":        prometheus.NewDesc("omni_runtime_qcontroller_crashes", "Number of queue controller crashes by controller name.", []string{"controller"}, nil),
		"qcontroller_requeues":       prometheus.NewDesc("omni_runtime_qcontroller_requeues", "Number of queue controller requeues by controller name.", []string{"controller"}, nil),
		"qcontroller_processed":      prometheus.NewDesc("omni_runtime_qcontroller_processed", "Number of queue controller processed items by controller name.", []string{"controller"}, nil),
		"qcontroller_mapped_in":      prometheus.NewDesc("omni_runtime_qcontroller_mapped_in", "Number of queue controller mapped in items by controller name.", []string{"controller"}, nil),
		"qcontroller_mapped_out":     prometheus.NewDesc("omni_runtime_qcontroller_mapped_out", "Number of queue controller mapped out items by controller name.", []string{"controller"}, nil),
		"qcontroller_queue_length":   prometheus.NewDesc("omni_runtime_qcontroller_queue_length", "Number of queue controller queue length by controller name.", []string{"controller"}, nil),
		"qcontroller_map_busy":       prometheus.NewDesc("omni_runtime_qcontroller_map_busy_seconds", "Number of seconds queue controller is busy by controller name.", []string{"controller"}, nil),
		"qcontroller_reconcile_busy": prometheus.NewDesc("omni_runtime_qcontroller_reconcile_busy_seconds", "Number of seconds queue controller reconcile is busy by controller name.", []string{"controller"}, nil),
		"cached_resources":           prometheus.NewDesc("omni_runtime_cached_resources", "Number of cached resources by resource type.", []string{"resource_type"}, nil),
		"memory.allocator":           prometheus.NewDesc("omni_sqlite_memory_allocator_stats", "SQLite memory allocator statistics.", []string{"kind"}, nil),
		"sqlitexx_pool_connections":  prometheus.NewDesc("omni_sqlite_pool_connections", "Number of connections in the sqlite pool.", nil, nil),
	})

	metricsRegistry.MustRegister(expvarCollector)

	validationOptions := slices.Concat(
		authorizationValidationOptions(defaultState),
		validations.Options(defaultState, etcdBackupStoreFactory, cfg),
	)

	validatedState, cachedState := newRuntimeStates(defaultState, controllerRuntime, validationOptions)

	return &Runtime{
		controllerRuntime:       controllerRuntime,
		talosClientFactory:      talosClientFactory,
		kubernetesRuntime:       kubernetesRuntime,
		storeFactory:            etcdBackupStoreFactory,
		dnsService:              dnsService,
		workloadProxyReconciler: workloadProxyReconciler,
		resourceLogger:          resourceLogger,
		powerStageWatcher:       powerStageWatcher,
		state:                   validatedState,
		cachedState:             cachedState,
		virtual:                 st.Virtual(),
		logger:                  logger,
	}, nil
}

// newClusterManifestControllers creates the controllers which put the Omni features into the clusters: the workload proxy,
// the access of the cluster workloads to the Omni API with the cluster service accounts, and the cluster autoscaler which uses it.
func newClusterManifestControllers(cfg *config.Params, kubernetesRuntime omnictrl.KubernetesRuntime) ([]controller.QController, error) {
	clusterWorkloadProxyController, err := cluster.NewWorkloadProxyController(
		cfg.Services.WorkloadProxy.GetEnabled(),
	)
	if err != nil {
		return nil, err
	}

	nodeAutoscalerImage := cfg.Services.OmniAPIAccess.GetNodeAutoscalerImage()
	if nodeAutoscalerImage == "" {
		nodeAutoscalerImage = omniconstants.NodeAutoscalerImage
	}

	clusterAutoscalerController, err := cluster.NewClusterAutoscalerController(nodeAutoscalerImage)
	if err != nil {
		return nil, err
	}

	endpoint := cfg.Services.OmniAPIAccessEndpoint()

	// it is written to the Secrets as is, so a mistake in it would show up only in the workloads
	endpointURL, err := url.Parse(endpoint)
	if err != nil {
		return nil, fmt.Errorf("failed to parse the Omni API endpoint for the cluster workloads: %w", err)
	}

	if endpointURL.Scheme == "" || endpointURL.Hostname() == "" {
		return nil, fmt.Errorf("the Omni API endpoint for the cluster workloads %q must have a scheme and a host", endpoint)
	}

	clientFactory := clusterserviceaccount.NewClientFactory(kubernetesRuntime)

	return []controller.QController{
		clusterWorkloadProxyController,
		clusterAutoscalerController,
		cluster.NewOmniAPIAccessController(),
		clusterserviceaccount.NewWatchController(clientFactory),
		clusterserviceaccount.NewController(clientFactory, clusterserviceaccount.Options{
			Endpoint:              endpoint,
			InsecureSkipTLSVerify: cfg.Services.OmniAPIAccess.GetInsecureSkipTLSVerify(),
		}),
	}, nil
}

// RuntimeCacheOptions returns the COSI runtime cache options.
func RuntimeCacheOptions() []options.Option {
	return []options.Option{
		safe.WithResourceCache[*omni.BackupData](),
		safe.WithResourceCache[*omni.ConfigPatch](),
		safe.WithResourceCache[*omni.Cluster](),
		safe.WithResourceCache[*omni.ClusterBootstrapStatus](),
		safe.WithResourceCache[*omni.ClusterConfigVersion](),
		safe.WithResourceCache[*omni.ClusterConfigVersionContract](),
		safe.WithResourceCache[*omni.ClusterDestroyStatus](),
		safe.WithResourceCache[*omni.ClusterEndpoint](),
		safe.WithResourceCache[*omni.ClusterKubernetesNodes](),
		safe.WithResourceCache[*omni.ClusterMachine](),
		safe.WithResourceCache[*omni.ClusterMachineConfig](),
		safe.WithResourceCache[*omni.ClusterMachineConfigPatches](),
		safe.WithResourceCache[*omni.ClusterMachineConfigStatus](),
		safe.WithResourceCache[*omni.DryRunStatus](),
		safe.WithResourceCache[*omni.ClusterMachineEncryptionKey](),
		safe.WithResourceCache[*omni.ClusterMachineIdentity](),
		safe.WithResourceCache[*omni.ClusterMachineSecrets](),
		safe.WithResourceCache[*omni.ClusterMachineStatus](),
		safe.WithResourceCache[*omni.ClusterMachineRequestStatus](),
		safe.WithResourceCache[*omni.ClusterMachineTalosVersion](),
		safe.WithResourceCache[*omni.ClusterKubernetesManifestsStatus](),
		safe.WithResourceCache[*omni.ClusterStatus](),
		safe.WithResourceCache[*omni.ClusterSecrets](),
		safe.WithResourceCache[*omni.ClusterSecretsRotationStatus](),
		safe.WithResourceCache[*omni.ClusterSecretsStatus](),
		safe.WithResourceCache[*omni.ClusterUUID](),
		safe.WithResourceCache[*omni.ClusterWorkloadProxyStatus](),
		safe.WithResourceCache[*omni.ControlPlaneStatus](),
		safe.WithResourceCache[*omni.DiscoveryAffiliateDeleteTask](),
		safe.WithResourceCache[*omni.EtcdAuditResult](),
		safe.WithResourceCache[*omni.EtcdBackupEncryption](),
		safe.WithResourceCache[*omni.EtcdBackupStatus](),
		safe.WithResourceCache[*omni.ExposedService](),
		safe.WithResourceCache[*omni.ExtensionsConfiguration](),
		safe.WithResourceCache[*omni.KernelArgs](),
		safe.WithResourceCache[*omni.KernelArgsStatus](),
		safe.WithResourceCache[*omni.ImagePullRequest](),
		safe.WithResourceCache[*omni.ImagePullStatus](),
		safe.WithResourceCache[*omni.ImportedClusterSecrets](),
		safe.WithResourceCache[*omni.InstallationMediaConfig](),
		safe.WithResourceCache[*omni.InfraProviderCombinedStatus](),
		safe.WithResourceCache[*omni.Kubeconfig](),
		safe.WithResourceCache[*omni.KubernetesNodeAuditResult](),
		safe.WithResourceCache[*omni.KubernetesStatus](),
		safe.WithResourceCache[*omni.KubernetesUpgradeManifestStatus](),
		safe.WithResourceCache[*omni.KubernetesUpgradeStatus](),
		safe.WithResourceCache[*omni.KubernetesVersion](),
		safe.WithResourceCache[*omni.KubernetesManifestGroup](),
		safe.WithResourceCache[*omni.LoadBalancerConfig](),
		safe.WithResourceCache[*omni.LoadBalancerStatus](),
		safe.WithResourceCache[*omni.Machine](),
		safe.WithResourceCache[*omni.MachineClass](),
		safe.WithResourceCache[*omni.MachineConfigGenOptions](),
		safe.WithResourceCache[*omni.MachineExtensions](),
		safe.WithResourceCache[*omni.MachineInstallDiskConfig](),
		safe.WithResourceCache[*omni.MachineInstallDiskStatus](),
		safe.WithResourceCache[*omni.MachineExtensionsStatus](),
		safe.WithResourceCache[*omni.MachineLabels](),
		safe.WithResourceCache[*omni.MachineSet](),
		safe.WithResourceCache[*omni.MachineSetDestroyStatus](),
		safe.WithResourceCache[*omni.MachineSetStatus](),
		safe.WithResourceCache[*omni.MachineSetScaleRequest](),
		safe.WithResourceCache[*omni.ClusterServiceAccount](),
		safe.WithResourceCache[*omni.ClusterServiceAccountStatus](),
		safe.WithResourceCache[*omni.ClusterServiceAccountWatchStatus](),
		safe.WithResourceCache[*omni.MachineSetConfigStatus](),
		safe.WithResourceCache[*omni.MachineSetNode](),
		safe.WithResourceCache[*omni.MachineStatus](),
		safe.WithResourceCache[*omni.MachineStatusSnapshot](),
		safe.WithResourceCache[*omni.NodeForceDestroyRequest](),
		safe.WithResourceCache[*omni.RedactedClusterMachineConfig](),
		safe.WithResourceCache[*omni.RotateKubernetesCA](),
		safe.WithResourceCache[*omni.RotateEtcdCA](),
		safe.WithResourceCache[*omni.RotateTalosCA](),
		safe.WithResourceCache[*omni.SchematicConfiguration](),
		safe.WithResourceCache[*omni.SecretRotation](),
		safe.WithResourceCache[*omni.TalosConfig](),
		safe.WithResourceCache[*omni.TalosExtensions](),
		safe.WithResourceCache[*omni.TalosUpgradeStatus](),
		safe.WithResourceCache[*omni.TalosVersion](),
		safe.WithResourceCache[*omni.MaintenanceConfigStatus](),
		safe.WithResourceCache[*omni.MachineConfigExtractionStatus](),
		safe.WithResourceCache[*omni.MachineUpgradeStatus](),
		safe.WithResourceCache[*omni.MachineConfigDiff](),
		safe.WithResourceCache[*omni.KubernetesHealthCheck](),
		safe.WithResourceCache[*siderolinkres.Config](),
		safe.WithResourceCache[*siderolinkres.ConnectionParams](), //nolint:staticcheck
		safe.WithResourceCache[*siderolinkres.Link](),
		safe.WithResourceCache[*siderolinkres.NodeUniqueToken](),
		safe.WithResourceCache[*siderolinkres.NodeUniqueTokenStatus](),
		safe.WithResourceCache[*system.ResourceLabels[*omni.MachineStatus]](),
		safe.WithResourceCache[*infra.ConfigPatchRequest](),
		safe.WithResourceCache[*auth.IdentityLastActive](),
		safe.WithResourceCache[*auth.PublicKeyLastActive](),
		safe.WithResourceCache[*auth.ServiceAccountStatus](),
		safe.WithResourceCache[*siderolinkres.MachineJoinConfig](),
		safe.WithResourceCache[*siderolinkres.ProviderJoinConfig](),
		safe.WithResourceCache[*siderolinkres.APIConfig](),
		safe.WithResourceCache[*siderolinkres.JoinToken](),
		safe.WithResourceCache[*siderolinkres.JoinTokenStatus](),
		safe.WithResourceCache[*siderolinkres.DefaultJoinToken](),
		safe.WithResourceCache[*siderolinkres.JoinTokenUsage](),
		options.WithWarnOnUncachedReads(false), // turn this to true to debug resource cache misses
	}
}

// Run starts underlying COSI controller runtime.
func (r *Runtime) Run(ctx context.Context, eg newgroup.EGroup) {
	makeWrap := func(f func(context.Context) error, msgOnError string) func() error {
		return func() error {
			if err := f(ctx); err != nil {
				return fmt.Errorf("%s: %w", msgOnError, err)
			}

			return nil
		}
	}

	if r.resourceLogger != nil {
		newgroup.GoWithContext(ctx, eg, makeWrap(r.resourceLogger.Start, "resource logger failed"))
	}

	newgroup.GoWithContext(ctx, eg, makeWrap(r.powerStageWatcher.Run, "power stage watcher failed"))
	newgroup.GoWithContext(ctx, eg, makeWrap(r.talosClientFactory.StartCacheManager, "talos client factory failed"))
	newgroup.GoWithContext(ctx, eg, makeWrap(r.dnsService.Start, "dns service failed"))
	newgroup.GoWithContext(ctx, eg, makeWrap(r.controllerRuntime.Run, "controller runtime failed"))
	newgroup.GoWithContext(ctx, eg, makeWrap(r.workloadProxyReconciler.Run, "workload proxy reconciler failed"))
	newgroup.GoWithContext(ctx, eg, makeWrap(r.kubernetesRuntime.StartCacheManager, "kubernetes client factory failed"))

	newgroup.GoWithContext(ctx, eg, func() error { return r.storeFactory.Start(ctx, r.state, r.logger) })

	if r.virtual == nil {
		return
	}

	newgroup.GoWithContext(ctx, eg, func() error {
		r.virtual.RunComputed(ctx, virtualres.KubernetesUsageType, producers.NewKubernetesUsageFactory(r.kubernetesRuntime), producers.KubernetesUsageResourceTransformer(r.state), r.logger)

		return nil
	})
}

// Watch implements runtime.Runtime.
func (r *Runtime) Watch(ctx context.Context, events chan<- runtime.WatchResponse, setters ...runtime.QueryOption) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("watch panic")

			r.logger.Error("watch panicked", zap.Stack("stack"), zap.Error(err))
		}
	}()

	return r.watch(ctx, events, setters...)
}

func (r *Runtime) watch(ctx context.Context, events chan<- runtime.WatchResponse, setters ...runtime.QueryOption) error {
	opts := runtime.NewQueryOptions(setters...)

	var (
		queries []cosiresource.LabelQuery
		err     error
	)

	if len(opts.LabelSelectors) > 0 {
		queries, err = labels.ParseSelectors(opts.LabelSelectors)
		if err != nil {
			return err
		}
	}

	return cosi.Watch(
		ctx,
		r.state,
		cosiresource.NewMetadata(
			opts.Namespace,
			opts.Resource,
			opts.Name,
			cosiresource.VersionUndefined,
		),
		events,
		opts.TailEvents,
		queries,
	)
}

// Get implements runtime.Runtime.
func (r *Runtime) Get(ctx context.Context, setters ...runtime.QueryOption) (any, error) {
	opts := runtime.NewQueryOptions(setters...)

	metadata := cosiresource.NewMetadata(opts.Namespace, opts.Resource, opts.Name, cosiresource.VersionUndefined)

	res, err := r.cachedState.Get(ctx, metadata)
	if err != nil {
		return nil, err
	}

	return runtime.NewResource(res)
}

// List implements runtime.Runtime.
func (r *Runtime) List(ctx context.Context, setters ...runtime.QueryOption) (runtime.ListResult, error) {
	opts := runtime.NewQueryOptions(setters...)

	var listOptions []state.ListOption

	if len(opts.LabelSelectors) > 0 {
		queries, err := labels.ParseSelectors(opts.LabelSelectors)
		if err != nil {
			return runtime.ListResult{}, err
		}

		for _, query := range queries {
			listOptions = append(listOptions, state.WithLabelQuery(cosiresource.RawLabelQuery(query)))
		}
	}

	list, err := r.cachedState.List(
		ctx,
		cosiresource.NewMetadata(opts.Namespace, opts.Resource, "", cosiresource.VersionUndefined),
		listOptions...,
	)
	if err != nil {
		return runtime.ListResult{}, err
	}

	items := make([]pkgruntime.ListItem, 0, len(list.Items))

	for _, item := range list.Items {
		res, err := runtime.NewResource(item)
		if err != nil {
			return runtime.ListResult{}, err
		}

		items = append(items, NewItem(res))
	}

	return runtime.ListResult{
		Items: items,
		Total: len(items),
	}, nil
}

// Create implements runtime.Runtime.
func (r *Runtime) Create(ctx context.Context, res *resources.Resource, _ ...runtime.QueryOption) error {
	obj, err := r.prepareWriteResource(ctx, res, state.Create)
	if err != nil {
		return err
	}

	return r.state.Create(ctx, obj)
}

// Update implements runtime.Runtime.
func (r *Runtime) Update(ctx context.Context, res *resources.Resource, _ ...runtime.QueryOption) error {
	obj, err := r.prepareWriteResource(ctx, res, state.Update)
	if err != nil {
		return err
	}

	if obj.Metadata().Version().String() == cosiresource.VersionUndefined.String() {
		current, err := r.state.Get(ctx, obj.Metadata())
		if err != nil {
			return err
		}

		obj.Metadata().SetVersion(current.Metadata().Version())
	}

	return r.state.Update(ctx, obj)
}

func (r *Runtime) prepareWriteResource(ctx context.Context, res *resources.Resource, verb state.Verb) (cosiresource.Resource, error) { //nolint:ireturn
	md, err := normalizeAndParseMetadata(res)
	if err != nil {
		return nil, err
	}

	if err = r.checkWriteAccess(ctx, md, verb); err != nil {
		return nil, err
	}

	return decodeResource(md, res)
}

func normalizeAndParseMetadata(res *resources.Resource) (cosiresource.Metadata, error) {
	if res == nil {
		return cosiresource.Metadata{}, status.Error(codes.InvalidArgument, "resource is nil")
	}

	if res.Metadata == nil {
		return cosiresource.Metadata{}, status.Error(codes.InvalidArgument, "resource metadata is nil")
	}

	if res.Metadata.Version == "" {
		res.Metadata.Version = "1"
	}

	res.Metadata.Phase = "running"

	if res.Metadata.Created.AsTime().Equal(time.Unix(0, 0)) {
		res.Metadata.Created = timestamppb.Now()
	}

	md, err := cosiresource.NewMetadataFromProto(res.Metadata)
	if err != nil {
		return cosiresource.Metadata{}, status.Errorf(codes.InvalidArgument, "invalid resource metadata: %v", err)
	}

	return md, nil
}

func decodeResource(md cosiresource.Metadata, res *resources.Resource) (cosiresource.Resource, error) { //nolint:ireturn
	obj, err := protobuf.CreateResource(md.Type())
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}

	if res.Spec != "" {
		err = json.Unmarshal([]byte(res.Spec), obj.Spec())
		if err != nil {
			return nil, status.Errorf(codes.InvalidArgument, "invalid resource spec: %v", err)
		}
	}

	*obj.Metadata() = md

	return obj, nil
}

// Delete implements runtime.Runtime.
func (r *Runtime) Delete(ctx context.Context, setters ...runtime.QueryOption) error {
	opts := runtime.NewQueryOptions(setters...)

	md := cosiresource.NewMetadata(opts.Namespace, opts.Resource, opts.Name, cosiresource.VersionUndefined)

	if opts.TeardownOnly {
		_, err := r.state.Teardown(ctx, md)

		return err
	}

	return r.state.TeardownAndDestroy(ctx, md)
}

// ValidatedState returns the validated runtime state.
func (r *Runtime) ValidatedState() state.State { //nolint:ireturn
	return r.state
}

// CachedState returns runtime cached state.
func (r *Runtime) CachedState() state.State { //nolint:ireturn
	return r.cachedState
}

// GetCOSIRuntime returns COSI  controller runtime.
func (r *Runtime) GetCOSIRuntime() *cosiruntime.Runtime {
	return r.controllerRuntime
}

// OperatorTalosconfig returns the os:operator talosconfig for the cluster with the given name.
func (r *Runtime) OperatorTalosconfig(ctx context.Context, clusterName string) ([]byte, error) {
	ctx = actor.MarkContextAsInternalActor(ctx)

	endpoints, err := helpers.GetMachineEndpoints(ctx, r.state, clusterName)
	if err != nil {
		return nil, err
	}

	s, err := safe.StateGetByID[*omni.ClusterSecrets](ctx, r.state, clusterName)
	if err != nil {
		return nil, err
	}

	bundle, err := omni.ToSecretsBundle(s.TypedSpec().Value.Data)
	if err != nil {
		return nil, err
	}

	clientSecret, err := bundle.GenerateTalosAPIClientCertificate(role.MakeSet(role.Operator))
	if err != nil {
		return nil, err
	}

	config := clientconfig.NewConfig(
		clusterName,
		endpoints,
		bundle.Certs.OS.Crt,
		clientSecret,
	)

	return config.Bytes()
}

type item struct {
	runtime.BasicItem[*runtime.Resource]
}

func (it *item) Field(name string) (string, bool) {
	val, ok := it.BasicItem.Field(name)
	if ok {
		return val, true
	}

	val, ok = runtime.ResourceField(it.BasicItem.Unwrap().Resource, name)
	if ok {
		return val, true
	}

	return "", false
}

func (it *item) Match(searchFor string) bool {
	return it.BasicItem.Match(searchFor) || runtime.MatchResource(it.BasicItem.Unwrap().Resource, searchFor)
}

func (it *item) Unwrap() any {
	return it.BasicItem.Unwrap()
}

// NewItem creates new runtime.ListItem from the resource.
func NewItem(res *runtime.Resource) pkgruntime.ListItem {
	return &item{BasicItem: runtime.MakeBasicItem(res.Metadata.ID, res.Metadata.Namespace, res)}
}

// devECDSAServiceAccountKeyEnvVar switches the service account keys of new clusters from RSA to ECDSA, in debug builds only.
const devECDSAServiceAccountKeyEnvVar = "OMNI_DEV_ECDSA_SERVICE_ACCOUNT_KEY"

func useECDSAServiceAccountKeys(logger *zap.Logger) bool {
	if os.Getenv(devECDSAServiceAccountKeyEnvVar) == "" {
		return false
	}

	if !constants.IsDebugBuild {
		logger.Warn("environment variable is set, but this is not a debug build, ignoring", zap.String("variable", devECDSAServiceAccountKeyEnvVar))

		return false
	}

	logger.Warn("generating ECDSA service account keys because of the environment variable. THIS IS NOT RECOMMENDED FOR PRODUCTION USE.", zap.String("variable", devECDSAServiceAccountKeyEnvVar))

	return true
}
