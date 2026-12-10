// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

// Package rmock provides utilities for creating resources with default values in tests.
package rmock

import (
	"context"
	"encoding/base64"
	"errors"
	"time"

	"github.com/cosi-project/runtime/pkg/controller/generic"
	"github.com/cosi-project/runtime/pkg/resource"
	"github.com/cosi-project/runtime/pkg/safe"
	"github.com/cosi-project/runtime/pkg/state"
	"github.com/siderolabs/talos/pkg/machinery/api/machine"
	"github.com/siderolabs/talos/pkg/machinery/config"
	talosconstants "github.com/siderolabs/talos/pkg/machinery/constants"
	"github.com/siderolabs/talos/pkg/machinery/role"

	"github.com/siderolabs/omni/client/api/omni/specs"
	"github.com/siderolabs/omni/client/pkg/machineconfig"
	"github.com/siderolabs/omni/client/pkg/omni/resources/omni"
	"github.com/siderolabs/omni/client/pkg/omni/resources/system"
	"github.com/siderolabs/omni/internal/backend/installimage"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/helpers"
	omnictrl "github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/omni"
	omnicluster "github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/omni/cluster"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/omni/installdisk"
	machineconfigctrl "github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/omni/machineconfig"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/omni/secrets"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/omni/talosupgrade"
	"github.com/siderolabs/omni/internal/pkg/certs"
	"github.com/siderolabs/omni/internal/pkg/constants"
	"github.com/siderolabs/omni/internal/pkg/testsecrets"
)

const (
	defaultSchematic = "376567988ad370138ad8b2698212367b8edcb69b5fd68c80be1f2ec7d603b4ba"
	imageFactoryHost = "factory-test.talos.dev"

	// defaultInstallDisk is the MachineInstallDiskStatus preset disk, also used as the fallback
	// by the ClusterMachineConfig preset when the status is not mocked.
	defaultInstallDisk = "/dev/vda"
)

var (
	defaults = map[resource.ID]func(ctx context.Context, st state.State, res resource.Resource) error{}
	owners   = map[resource.ID]string{}
)

func addDefaults[T generic.ResourceWithRD](setter func(ctx context.Context, st state.State, r T) error) {
	var zero T

	defaults[zero.ResourceDefinition().Type] = func(ctx context.Context, st state.State, res resource.Resource) error {
		return setter(ctx, st, res.(T)) //nolint:forcetypeassert,errcheck
	}
}

func setOwner[T generic.ResourceWithRD](owner string) {
	var r T

	owners[r.ResourceDefinition().Type] = owner
}

//nolint:gocognit,gocyclo,cyclop,maintidx
func init() {
	addDefaults(func(_ context.Context, _ state.State, res *omni.Cluster) error {
		res.TypedSpec().Value.KubernetesVersion = constants.DefaultKubernetesVersion
		res.TypedSpec().Value.TalosVersion = constants.DefaultTalosVersion

		return nil
	})

	addDefaults(func(ctx context.Context, st state.State, res *omni.ClusterStatus) error {
		cluster, err := safe.ReaderGetByID[*omni.Cluster](ctx, st, res.Metadata().ID())
		if err != nil && !state.IsNotFoundError(err) {
			return err
		}

		if cluster != nil {
			res.TypedSpec().Value.TalosVersion = cluster.TypedSpec().Value.TalosVersion
		}

		res.TypedSpec().Value.Available = true
		res.TypedSpec().Value.ControlplaneReady = true
		res.TypedSpec().Value.HasConnectedControlPlanes = true
		res.TypedSpec().Value.KubernetesEnabled = true
		res.TypedSpec().Value.EtcdEnabled = true
		res.TypedSpec().Value.KubernetesAPIReady = true
		res.TypedSpec().Value.Phase = specs.ClusterStatusSpec_RUNNING
		res.TypedSpec().Value.Ready = true

		return nil
	})

	addDefaults(func(ctx context.Context, st state.State, res *omni.ClusterMachine) error {
		machineSetNode, err := safe.ReaderGetByID[*omni.MachineSetNode](ctx, st, res.Metadata().ID())
		if err != nil {
			return err
		}

		if machineSetNode != nil {
			helpers.CopyAllLabels(machineSetNode, res)
		}

		// mimic the machine set controller, which marks the machines which don't run Kubernetes
		var (
			cluster    *omni.Cluster
			machineSet *omni.MachineSet
		)

		if clusterName, ok := res.Metadata().Labels().Get(omni.LabelCluster); ok {
			if cluster, err = safe.ReaderGetByID[*omni.Cluster](ctx, st, clusterName); err != nil && !state.IsNotFoundError(err) {
				return err
			}
		}

		if machineSetName, ok := res.Metadata().Labels().Get(omni.LabelMachineSet); ok {
			if machineSet, err = safe.ReaderGetByID[*omni.MachineSet](ctx, st, machineSetName); err != nil && !state.IsNotFoundError(err) {
				return err
			}
		}

		if !omni.ResolveKubernetes(cluster, machineSet, machineSetNode) {
			res.Metadata().Labels().Set(omni.LabelNoKubernetes, "")
		}

		return nil
	})

	addDefaults(func(ctx context.Context, st state.State, res *omni.ClusterMachineStatus) error {
		clusterMachine, err := safe.ReaderGetByID[*omni.ClusterMachine](ctx, st, res.Metadata().ID())
		if err != nil {
			return err
		}

		if clusterMachine != nil {
			helpers.CopyAllLabels(clusterMachine, res)
		}

		res.TypedSpec().Value.ConfigApplyStatus = specs.ConfigApplyStatus_APPLIED

		machineStatus, err := safe.ReaderGetByID[*omni.MachineStatus](ctx, st, res.Metadata().ID())
		if err != nil && !state.IsNotFoundError(err) {
			return err
		}

		if machineStatus != nil {
			res.TypedSpec().Value.ManagementAddress = machineStatus.TypedSpec().Value.ManagementAddress
		}

		return nil
	})

	addDefaults(func(_ context.Context, _ state.State, res *omni.LoadBalancerStatus) error {
		res.TypedSpec().Value.Healthy = true

		return nil
	})

	addDefaults(func(ctx context.Context, st state.State, res *system.ResourceLabels[*omni.MachineStatus]) error {
		machineStatus, err := safe.ReaderGetByID[*omni.MachineStatus](ctx, st, res.Metadata().ID())
		if err != nil && !state.IsNotFoundError(err) {
			return err
		}

		if machineStatus != nil {
			helpers.CopyLabels(machineStatus, res, omni.LabelCluster, omni.LabelMachineSet)
		}

		return nil
	})

	addDefaults(func(ctx context.Context, st state.State, res *omni.MachineStatus) error {
		machineSetNode, err := safe.ReaderGetByID[*omni.MachineSetNode](ctx, st, res.Metadata().ID())
		if err != nil && !state.IsNotFoundError(err) {
			return err
		}

		if machineSetNode != nil {
			helpers.CopyLabels(machineSetNode, res, omni.LabelCluster, omni.LabelMachineSet, omni.LabelWorkerRole, omni.LabelControlPlaneRole)
		}

		talosVersion := constants.DefaultTalosVersion

		if machineSetNode != nil {
			clusterName, ok := machineSetNode.Metadata().Labels().Get(omni.LabelCluster)
			if ok {
				cluster, err := safe.ReaderGetByID[*omni.Cluster](ctx, st, clusterName)
				if err != nil && !state.IsNotFoundError(err) {
					return err
				}

				if cluster != nil {
					talosVersion = cluster.TypedSpec().Value.TalosVersion
				}
			}
		}

		res.Metadata().Annotations().Set(omni.KernelArgsInitialized, "")
		res.TypedSpec().Value.TalosVersion = talosVersion

		res.TypedSpec().Value.Schematic = &specs.MachineStatusSpec_Schematic{
			FullId:       defaultSchematic,
			InitialState: &specs.MachineStatusSpec_Schematic_InitialState{},
		}

		res.TypedSpec().Value.InitialTalosVersion = talosVersion
		res.TypedSpec().Value.SecurityState = &specs.SecurityState{}
		res.TypedSpec().Value.PlatformMetadata = &specs.MachineStatusSpec_PlatformMetadata{
			Platform: talosconstants.PlatformMetal,
		}
		res.TypedSpec().Value.Connected = true
		res.TypedSpec().Value.Hardware = &specs.MachineStatusSpec_HardwareStatus{
			Blockdevices: []*specs.MachineStatusSpec_HardwareStatus_BlockDevice{
				{
					LinuxName:  "sda",
					SystemDisk: true,
				},
			},
		}

		return nil
	})

	addDefaults(func(ctx context.Context, st state.State, res *omni.ClusterSecrets) error {
		version := constants.DefaultTalosVersion

		cluster, err := safe.ReaderGetByID[*omni.Cluster](ctx, st, res.Metadata().ID())
		if err != nil && !state.IsNotFoundError(err) {
			return err
		}

		if cluster != nil {
			version = cluster.TypedSpec().Value.TalosVersion
		}

		vc, err := config.ParseContractFromVersion("v" + version)
		if err != nil {
			return err
		}

		// a cluster without Kubernetes has no Kubernetes secrets, and one without etcd has no etcd secrets
		if cluster != nil && !omni.IsKubernetesEnabled(cluster) {
			vc = vc.DisableKubernetes()

			res.TypedSpec().Value.KubernetesDisabled = true
		}

		if cluster != nil && !omni.IsEtcdEnabled(cluster) {
			vc = vc.DisableEtcd()

			res.TypedSpec().Value.EtcdDisabled = true
		}

		res.TypedSpec().Value.Data, err = testsecrets.BundleData(vc)

		return err
	})

	addDefaults(func(ctx context.Context, st state.State, res *omni.ClusterConfigVersion) error {
		cluster, err := safe.ReaderGetByID[*omni.Cluster](ctx, st, res.Metadata().ID())
		if err != nil {
			return err
		}

		if res.TypedSpec().Value.Version, err = omnicluster.VersionContract(cluster.TypedSpec().Value.TalosVersion); err != nil {
			return err
		}

		res.TypedSpec().Value.InitialVersion = res.TypedSpec().Value.Version

		return nil
	})

	addDefaults(func(ctx context.Context, st state.State, res *omni.ClusterMachineSecrets) error {
		clusterMachine, err := safe.ReaderGetByID[*omni.ClusterMachine](ctx, st, res.Metadata().ID())
		if err != nil {
			return err
		}

		helpers.CopyLabels(clusterMachine, res, omni.LabelCluster, omni.LabelMachineSet, omni.LabelWorkerRole, omni.LabelControlPlaneRole)

		clusterName, ok := clusterMachine.Metadata().Labels().Get(omni.LabelCluster)
		if !ok {
			return errors.New("ClusterMachine missing cluster label")
		}

		clusterSecrets, err := safe.ReaderGetByID[*omni.ClusterSecrets](ctx, st, clusterName)
		if err != nil {
			return err
		}

		// without a rotation in progress the machine secrets are a verbatim copy of the cluster ones
		res.TypedSpec().Value.Data = clusterSecrets.TypedSpec().Value.Data
		res.TypedSpec().Value.KubernetesDisabled = clusterSecrets.TypedSpec().Value.KubernetesDisabled
		res.TypedSpec().Value.EtcdDisabled = clusterSecrets.TypedSpec().Value.EtcdDisabled

		return nil
	})

	addDefaults(func(_ context.Context, _ state.State, res *omni.LoadBalancerConfig) error {
		res.TypedSpec().Value.BindPort = "6443"
		res.TypedSpec().Value.SiderolinkEndpoint = "https://siderolink:6443"

		return nil
	})

	addDefaults(func(ctx context.Context, st state.State, res *omni.TalosConfig) error {
		secrets, err := safe.ReaderGetByID[*omni.ClusterSecrets](ctx, st, res.Metadata().ID())
		if err != nil {
			return err
		}

		clientCert, CA, err := certs.TalosAPIClientCertificateFromSecrets(secrets, time.Hour*24, role.MakeSet(role.Admin))
		if err != nil {
			return err
		}

		res.TypedSpec().Value.Ca = base64.StdEncoding.EncodeToString(CA)
		res.TypedSpec().Value.Crt = base64.StdEncoding.EncodeToString(clientCert.Crt)
		res.TypedSpec().Value.Key = base64.StdEncoding.EncodeToString(clientCert.Key)

		return nil
	})

	addDefaults(func(ctx context.Context, st state.State, res *omni.MachineConfigGenOptions) error {
		talosVersion := constants.DefaultTalosVersion

		machineSetNode, err := safe.ReaderGetByID[*omni.MachineSetNode](ctx, st, res.Metadata().ID())
		if err != nil && !state.IsNotFoundError(err) {
			return err
		}

		if machineSetNode != nil {
			clusterName, ok := machineSetNode.Metadata().Labels().Get(omni.LabelCluster)
			if ok {
				cluster, err := safe.ReaderGetByID[*omni.Cluster](ctx, st, clusterName)
				if err != nil && !state.IsNotFoundError(err) {
					return err
				}

				if cluster != nil {
					talosVersion = cluster.TypedSpec().Value.TalosVersion
				}
			}
		}

		res.TypedSpec().Value.InstallImage = &specs.MachineConfigGenOptionsSpec_InstallImage{
			TalosVersion:         talosVersion,
			SchematicId:          defaultSchematic,
			Platform:             "metal",
			SchematicInitialized: true,
			SecurityState:        &specs.SecurityState{SecureBoot: false},
			ImageFactoryHost:     imageFactoryHost,
		}

		return nil
	})

	// follows the install image of the machine, which is derived from it, and the labels of the cluster machine
	addDefaults(func(ctx context.Context, st state.State, res *omni.ClusterMachineTalosVersion) error {
		clusterMachine, err := safe.ReaderGetByID[*omni.ClusterMachine](ctx, st, res.Metadata().ID())
		if err != nil && !state.IsNotFoundError(err) {
			return err
		}

		if clusterMachine != nil {
			helpers.CopyAllLabels(clusterMachine, res)
		}

		machineConfigGenOptions, err := safe.ReaderGetByID[*omni.MachineConfigGenOptions](ctx, st, res.Metadata().ID())
		if err != nil && !state.IsNotFoundError(err) {
			return err
		}

		if machineConfigGenOptions != nil {
			res.TypedSpec().Value.TalosVersion = machineConfigGenOptions.TypedSpec().Value.InstallImage.GetTalosVersion()
			res.TypedSpec().Value.SchematicId = machineConfigGenOptions.TypedSpec().Value.InstallImage.GetSchematicId()
		}

		return nil
	})

	addDefaults(func(_ context.Context, _ state.State, res *omni.MachineInstallDiskStatus) error {
		res.TypedSpec().Value.Disk = defaultInstallDisk
		res.TypedSpec().Value.Disks = []*specs.MachineInstallDiskStatusSpec_Disk{
			{DevPath: defaultInstallDisk, Selectable: true},
		}

		return nil
	})

	addDefaults(func(ctx context.Context, st state.State, res *omni.MachineSetStatus) error {
		machineSet, err := safe.ReaderGetByID[*omni.MachineSet](ctx, st, res.Metadata().ID())
		if err != nil {
			return err
		}

		helpers.CopyAllLabels(machineSet, res)

		return nil
	})

	addDefaults(func(ctx context.Context, st state.State, res *omni.MachineSetConfigStatus) error {
		machineSet, err := safe.ReaderGetByID[*omni.MachineSet](ctx, st, res.Metadata().ID())
		if err != nil {
			return err
		}

		helpers.CopyAllLabels(machineSet, res)

		res.TypedSpec().Value.ConfigUpdatesAllowed = true
		res.TypedSpec().Value.ShouldResetGraceful = true

		return nil
	})

	addDefaults(func(ctx context.Context, st state.State, res *omni.ClusterMachineConfig) error {
		clusterMachine, err := safe.ReaderGetByID[*omni.ClusterMachine](ctx, st, res.Metadata().ID())
		if err != nil {
			return err
		}

		machineConfigGenOptions, err := safe.ReaderGetByID[*omni.MachineConfigGenOptions](ctx, st, res.Metadata().ID())
		if err != nil {
			return err
		}

		// Fall back to the default disk when the install disk status is not mocked. Most tests
		// don't care about the disk, and the default matches the MachineInstallDiskStatus preset.
		installDisk := defaultInstallDisk

		installDiskStatus, err := safe.ReaderGetByID[*omni.MachineInstallDiskStatus](ctx, st, res.Metadata().ID())
		if err != nil && !state.IsNotFoundError(err) {
			return err
		}

		if installDiskStatus != nil {
			installDisk = installDiskStatus.TypedSpec().Value.Disk
		}

		clusterName, ok := clusterMachine.Metadata().Labels().Get(omni.LabelCluster)
		if !ok {
			return errors.New("ClusterMachine missing cluster label")
		}

		cluster, err := safe.ReaderGetByID[*omni.Cluster](ctx, st, clusterName)
		if err != nil {
			return err
		}

		clusterSecrets, err := safe.ReaderGetByID[*omni.ClusterSecrets](ctx, st, clusterName)
		if err != nil {
			return err
		}

		secretsBundle, err := omni.ToSecretsBundle(clusterSecrets.TypedSpec().Value.GetData())
		if err != nil {
			return err
		}

		helpers.CopyAllLabels(clusterMachine, res)

		_, isControlPlane := clusterMachine.Metadata().Labels().Get(omni.LabelControlPlaneRole)

		installImage, err := installimage.Build(
			machineConfigGenOptions.Metadata().ID(),
			machineConfigGenOptions.TypedSpec().Value.InstallImage,
		)
		if err != nil {
			return err
		}

		genOutput, err := machineconfig.Generate(machineconfig.GenerateInput{
			ClusterID:                cluster.Metadata().ID(),
			MachineID:                clusterMachine.Metadata().ID(),
			InitialTalosVersion:      cluster.TypedSpec().Value.TalosVersion,
			InitialKubernetesVersion: cluster.TypedSpec().Value.KubernetesVersion,
			IsControlPlane:           isControlPlane,
			SiderolinkEndpoint:       "localhost:6443",
			InstallDisk:              installDisk,
			InstallImage:             installImage,
			Secrets:                  secretsBundle,
			KubernetesDisabled:       !omni.RunsKubernetes(clusterMachine),
		})
		if err != nil {
			return err
		}

		cfg := genOutput.Config

		data, err := cfg.Bytes()
		if err != nil {
			return err
		}

		res.TypedSpec().Value.InstallDisk = installDisk

		return res.TypedSpec().Value.SetUncompressedData(data)
	})

	addDefaults(func(ctx context.Context, st state.State, res *omni.MachineStatusSnapshot) error {
		res.TypedSpec().Value.MachineStatus = &machine.MachineStatusEvent{
			Stage:  machine.MachineStatusEvent_RUNNING,
			Status: &machine.MachineStatusEvent_MachineStatus{Ready: true},
		}

		return nil
	})

	addDefaults(func(ctx context.Context, st state.State, res *omni.UpgradeRollout) error {
		machineSets, err := safe.ReaderListAll[*omni.MachineSet](ctx, st, state.WithLabelQuery(
			resource.LabelEqual(omni.LabelCluster, res.Metadata().ID()),
		))
		if err != nil {
			return err
		}

		res.TypedSpec().Value.MachineSetsUpgradeQuota = make(map[string]int32, machineSets.Len())

		for machineSet := range machineSets.All() {
			res.TypedSpec().Value.MachineSetsUpgradeQuota[machineSet.Metadata().ID()] = int32(omni.GetParallelism(
				machineSet.TypedSpec().Value.UpdateStrategy,
				machineSet.TypedSpec().Value.UpdateStrategyConfig,
				1,
			))
		}

		return nil
	})

	setOwner[*omni.ClusterStatus](omnictrl.NewClusterStatusController(false).ControllerName)
	setOwner[*omni.ClusterMachine](omnictrl.NewMachineSetStatusController().ControllerName)
	setOwner[*omni.ClusterMachineStatus](omnictrl.NewClusterMachineStatusController().ControllerName)
	setOwner[*omni.ClusterSecrets](secrets.NewSecretsController(nil, false).ControllerName)
	setOwner[*omni.ClusterMachineConfig](omnictrl.NewClusterMachineController().ControllerName)
	setOwner[*omni.MachineConfigGenOptions](omnictrl.NewMachineConfigGenOptionsController(nil).ControllerName)
	setOwner[*omni.MachineInstallDiskStatus](installdisk.NewStatusController().ControllerName)
	setOwner[*omni.TalosConfig](secrets.NewTalosConfigController(omnictrl.DefaultDebounceDuration).ControllerName)
	setOwner[*omni.Machine](omnictrl.NewMachineController().ControllerName)
	setOwner[*omni.MachineSetStatus](omnictrl.NewMachineSetStatusController().ControllerName)
	setOwner[*omni.UpgradeRollout](talosupgrade.NewStatusController(nil).ControllerName)
	setOwner[*omni.TalosUpgradeStatus](talosupgrade.NewStatusController(nil).ControllerName)
	setOwner[*omni.ClusterMachineTalosVersion](talosupgrade.NewStatusController(nil).ControllerName)
	setOwner[*omni.ClusterMachineConfigStatus](machineconfigctrl.NewStatusController(nil).ControllerName)
}

// GetOwner returns the default owner used by the mock library for the resource.
func GetOwner[R generic.ResourceWithRD]() string {
	var r R

	return owners[r.ResourceDefinition().Type]
}
