// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at http://mozilla.org/MPL/2.0/.

package models

import (
	"fmt"
	"strconv"
	"time"

	"github.com/cosi-project/runtime/pkg/resource"
	"github.com/hashicorp/go-multierror"
	"github.com/siderolabs/gen/pair"
	"google.golang.org/protobuf/types/known/durationpb"

	"github.com/siderolabs/omni/client/api/omni/specs"
	"github.com/siderolabs/omni/client/pkg/constants"
	"github.com/siderolabs/omni/client/pkg/omni/resources/omni"
)

// MachineSet is a base model for controlplane and workers.
type MachineSet struct { //nolint:govet
	Meta `yaml:",inline"`

	// SystemExtensions are the system extensions to install on the machines of the machine set.
	SystemExtensions OptionalList `yaml:"systemExtensions,omitempty"`

	// Name is the name of the machine set. When empty, the default name will be used.
	Name string `yaml:"name,omitempty"`

	// Descriptors are the user descriptors to apply to the cluster.
	Descriptors Descriptors `yaml:",inline"`

	BootstrapSpec *BootstrapSpec `yaml:"bootstrapSpec,omitempty"`

	// MachineSet machines.
	Machines MachineIDList `yaml:"machines,omitempty"`

	MachineClass *MachineClassConfig `yaml:"machineClass,omitempty"`

	// UpdateStrategy defines the update strategy for the machine set.
	UpdateStrategy *UpdateStrategyConfig `yaml:"updateStrategy,omitempty"`

	// DeleteStrategy defines the delete strategy for the machine set.
	DeleteStrategy *UpdateStrategyConfig `yaml:"deleteStrategy,omitempty"`

	// UpgradeStrategy defines the upgrade strategy for the machine set.
	UpgradeStrategy *UpdateStrategyConfig `yaml:"upgradeStrategy,omitempty"`

	// MachineSet patches.
	Patches PatchList `yaml:"patches,omitempty"`

	// KernelArgs are the additional kernel arguments.
	KernelArgs OptionalList `yaml:"kernelArgs,omitempty"`
}

// BootstrapSpec defines the model for setting the bootstrap specification, i.e. restoring from a backup, in the machine set.
// Only valid for the control plane machine set.
type BootstrapSpec struct {
	// ClusterUUID defines the UUID of the cluster to restore from.
	ClusterUUID string `yaml:"clusterUUID"`

	// Snapshot defines the snapshot file name to restore from.
	Snapshot string `yaml:"snapshot"`
}

// MachineClassConfig defines the model for setting the machine class based machine selector in the machine set.
type MachineClassConfig struct { //nolint:govet // field order matches the serialized YAML, do not reorder for alignment
	// Name defines used machine class name.
	Name string `yaml:"name"`

	// Size sets the number of machines to be pulled from the machine class.
	//
	// Size and Autoscaling are mutually exclusive.
	Size Size `yaml:"size,omitempty"`

	// Autoscaling lets the cluster autoscaler pick the number of machines within the bounds.
	//
	// Size and Autoscaling are mutually exclusive.
	Autoscaling *AutoscalingConfig `yaml:"autoscaling,omitempty"`
}

// AutoscalingConfig defines the bounds the cluster autoscaler can scale the machine set within.
type AutoscalingConfig struct {
	// Min is the minimum number of machines in the machine set.
	Min int32 `yaml:"min"`

	// Max is the maximum number of machines in the machine set.
	Max int32 `yaml:"max"`

	// ScaleDownUnneededTime is how long a node must be unneeded before the cluster autoscaler removes it.
	//
	// Zero means the cluster autoscaler default.
	ScaleDownUnneededTime time.Duration `yaml:"scaleDownUnneededTime,omitempty"`
}

// Size extends protobuf generated allocation type enum to parse string constants.
type Size struct {
	Value          uint32
	AllocationType specs.MachineSetSpec_MachineAllocation_Type
}

// UnmarshalYAML implements yaml.Unmarshaler.
func (c *Size) UnmarshalYAML(unmarshal func(any) error) error {
	var value string

	if err := unmarshal(&value); err != nil {
		return err
	}

	switch value {
	case "unlimited", "∞", "infinity":
		value = "Unlimited"
	}

	v, ok := specs.MachineSetSpec_MachineAllocation_Type_value[value]

	if ok && specs.MachineSetSpec_MachineAllocation_Type(v) == specs.MachineSetSpec_MachineAllocation_Auto {
		return fmt.Errorf("invalid machine count %s: use autoscaling instead", value)
	}

	if !ok {
		c.AllocationType = specs.MachineSetSpec_MachineAllocation_Static

		count, err := strconv.ParseUint(value, 10, 32)
		if err != nil {
			return fmt.Errorf("invalid machine count %s: %w", value, err)
		}

		c.Value = uint32(count)
	}

	c.AllocationType = specs.MachineSetSpec_MachineAllocation_Type(v)

	return nil
}

// IsZero reports whether the size is not set.
func (c Size) IsZero() bool {
	return c.Value == 0 && c.AllocationType == specs.MachineSetSpec_MachineAllocation_Static
}

// MarshalYAML implements yaml.Marshaler.
func (c Size) MarshalYAML() (any, error) {
	if c.AllocationType != specs.MachineSetSpec_MachineAllocation_Static {
		return specs.MachineSetSpec_MachineAllocation_Type_name[int32(c.AllocationType)], nil
	}

	return c.Value, nil
}

// UpdateStrategyType extends protobuf generated update strategy enum to parse string constants.
type UpdateStrategyType uint32

// UnmarshalYAML implements yaml.Unmarshaler.
func (t *UpdateStrategyType) UnmarshalYAML(unmarshal func(any) error) error {
	var value string

	if err := unmarshal(&value); err != nil {
		return err
	}

	v, ok := specs.MachineSetSpec_UpdateStrategy_value[value]

	if !ok {
		return fmt.Errorf("invalid update strategy type %s", value)
	}

	*t = UpdateStrategyType(v)

	return nil
}

// MarshalYAML implements yaml.Marshaler.
func (t UpdateStrategyType) MarshalYAML() (any, error) {
	return specs.MachineSetSpec_UpdateStrategy_name[int32(t)], nil
}

// RollingUpdateStrategyConfig defines the model for setting the rolling update strategy in the machine set.
type RollingUpdateStrategyConfig struct {
	MaxParallelism uint32 `yaml:"maxParallelism,omitempty"`
}

// UpdateStrategyConfig defines the model for setting the update strategy in the machine set.
type UpdateStrategyConfig struct {
	Type    *UpdateStrategyType          `yaml:"type,omitempty"`
	Rolling *RollingUpdateStrategyConfig `yaml:"rolling,omitempty"`
}

// Validate checks the machine set fields correctness.
func (machineset *MachineSet) Validate() error {
	var multiErr error

	if err := machineset.Descriptors.Validate(); err != nil {
		multiErr = multierror.Append(multiErr, err)
	}

	if len(machineset.Machines) > 0 && machineset.MachineClass != nil {
		multiErr = multierror.Append(multiErr, fmt.Errorf("machine set can not have both machines and machine class defined"))
	}

	if machineset.MachineClass != nil && machineset.MachineClass.Autoscaling != nil {
		autoscaling := machineset.MachineClass.Autoscaling

		if !machineset.MachineClass.Size.IsZero() {
			multiErr = multierror.Append(multiErr, fmt.Errorf("machine class size and autoscaling can not be defined at the same time"))
		}

		if autoscaling.Min < 0 {
			multiErr = multierror.Append(multiErr, fmt.Errorf("machine class autoscaling min must not be negative"))
		}

		if autoscaling.Max <= 0 {
			multiErr = multierror.Append(multiErr, fmt.Errorf("machine class autoscaling max must be greater than zero"))
		}

		if autoscaling.Min > autoscaling.Max {
			multiErr = multierror.Append(multiErr, fmt.Errorf("machine class autoscaling min %d is greater than max %d", autoscaling.Min, autoscaling.Max))
		}

		if autoscaling.ScaleDownUnneededTime < 0 {
			multiErr = multierror.Append(multiErr, fmt.Errorf("machine class autoscaling scaleDownUnneededTime must not be negative"))
		}
	}

	_, kernelArgsDefined := machineset.KernelArgs.Get()
	if kernelArgsDefined && machineset.MachineClass != nil {
		multiErr = multierror.Append(multiErr, fmt.Errorf("kernelArgs cannot be defined for machine set since it uses machine class"))
	}

	return multiErr
}

// apply sets a strategy and its config from the model, leaving each as it is when the model doesn't set it.
func (cfg *UpdateStrategyConfig) apply(strategy *specs.MachineSetSpec_UpdateStrategy, config **specs.MachineSetSpec_UpdateStrategyConfig) {
	if cfg == nil {
		return
	}

	if cfg.Type != nil {
		*strategy = specs.MachineSetSpec_UpdateStrategy(*cfg.Type)
	}

	if cfg.Rolling != nil {
		*config = &specs.MachineSetSpec_UpdateStrategyConfig{
			Rolling: &specs.MachineSetSpec_RollingUpdateStrategyConfig{
				MaxParallelism: cfg.Rolling.MaxParallelism,
			},
		}
	}
}

// Translate the model.
func (machineset *MachineSet) translate(ctx TranslateContext, nameSuffix, roleLabel string) ([]resource.Resource, error) {
	id := omni.AdditionalWorkersResourceID(ctx.ClusterName, nameSuffix)

	machineSet := omni.NewMachineSet(id)
	machineSet.Metadata().Labels().Set(omni.LabelCluster, ctx.ClusterName)
	machineSet.Metadata().Labels().Set(roleLabel, "")

	machineset.Descriptors.Apply(machineSet)

	machineSet.TypedSpec().Value.UpdateStrategy = specs.MachineSetSpec_Rolling // Update strategy is Rolling when not specified.

	spec := machineSet.TypedSpec().Value

	machineset.UpdateStrategy.apply(&spec.UpdateStrategy, &spec.UpdateStrategyConfig)
	machineset.DeleteStrategy.apply(&spec.DeleteStrategy, &spec.DeleteStrategyConfig)
	machineset.UpgradeStrategy.apply(&spec.UpgradeStrategy, &spec.UpgradeStrategyConfig)

	resourceList := []resource.Resource{machineSet}

	if machineset.BootstrapSpec != nil {
		machineSet.TypedSpec().Value.BootstrapSpec = &specs.MachineSetSpec_BootstrapSpec{
			ClusterUuid: machineset.BootstrapSpec.ClusterUUID,
			Snapshot:    machineset.BootstrapSpec.Snapshot,
		}
	}

	if machineset.MachineClass != nil {
		if _, clusterKernelArgsDefined := ctx.ClusterLevelKernelArgs.Get(); clusterKernelArgsDefined {
			return nil, fmt.Errorf("kernelArgs cannot be defined at cluster level for this machine set since it uses a machine class")
		}

		machineSet.TypedSpec().Value.MachineAllocation = &specs.MachineSetSpec_MachineAllocation{
			Name:           machineset.MachineClass.Name,
			MachineCount:   machineset.MachineClass.Size.Value,
			AllocationType: machineset.MachineClass.Size.AllocationType,
		}

		// the machine count of an autoscaled machine set is picked by the cluster autoscaler,
		// so it is never part of the template and template sync never resets it
		if autoscaling := machineset.MachineClass.Autoscaling; autoscaling != nil {
			machineSet.TypedSpec().Value.MachineAllocation = &specs.MachineSetSpec_MachineAllocation{
				Name:           machineset.MachineClass.Name,
				AllocationType: specs.MachineSetSpec_MachineAllocation_Auto,
				Autoscaling: &specs.MachineSetSpec_MachineAllocation_Autoscaling{
					MinCount: autoscaling.Min,
					MaxCount: autoscaling.Max,
				},
			}

			if autoscaling.ScaleDownUnneededTime > 0 {
				machineSet.TypedSpec().Value.MachineAllocation.Autoscaling.ScaleDownUnneededTime = durationpb.New(autoscaling.ScaleDownUnneededTime)
			}
		}
	} else {
		for _, machineID := range machineset.Machines {
			machineSetNode := omni.NewMachineSetNode(string(machineID), machineSet)
			descriptors := ctx.MachineDescriptors[machineID]

			descriptors.Apply(machineSetNode)

			_, locked := ctx.LockedMachines[machineID]
			if locked {
				machineSetNode.Metadata().Annotations().Set(omni.MachineLocked, "")
			}

			resourceList = append(resourceList, machineSetNode)

			_, machineExplicitlyDefinedInTemplate := ctx.MachineDescriptors[machineID]
			if machineExplicitlyDefinedInTemplate { // kernel args will be translated at the lowest level (machine level)
				continue
			}

			if kernelArgs, ok := machineset.translateKernelArgs(ctx, machineID); ok {
				resourceList = append(resourceList, kernelArgs)
			}
		}
	}

	patches, err := machineset.Patches.Translate(
		ctx,
		id,
		constants.PatchBaseWeightMachineSet,
		pair.MakePair(omni.LabelCluster, ctx.ClusterName),
		pair.MakePair(omni.LabelMachineSet, id),
	)
	if err != nil {
		return nil, err
	}

	resourceList = append(resourceList, patches...)

	schematicConfigurations := translateExtensions(
		machineset.SystemExtensions,
		ctx,
		id,
		pair.MakePair(omni.LabelMachineSet, id),
	)

	return append(resourceList, schematicConfigurations...), nil
}

func (machineset *MachineSet) translateKernelArgs(ctx TranslateContext, id MachineID) (res resource.Resource, defined bool) {
	if args, ok := machineset.KernelArgs.Get(); ok {
		return buildKernelArgsResource(id, args), true
	}

	if args, ok := ctx.ClusterLevelKernelArgs.Get(); ok {
		return buildKernelArgsResource(id, args), true
	}

	return nil, false
}
