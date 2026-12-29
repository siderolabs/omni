// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at http://mozilla.org/MPL/2.0/.

package models_test

import (
	"testing"

	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v4"

	"github.com/siderolabs/omni/client/pkg/template/internal/models"
)

func TestMachineClassAutoscalingValidate(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name        string
		machineSet  string
		errContains string
	}{
		{
			name: "valid",
			machineSet: `
name: auto
machineClass:
  name: test
  autoscaling:
    min: 1
    max: 3
`,
		},
		{
			name: "size and autoscaling",
			machineSet: `
name: auto
machineClass:
  name: test
  size: 2
  autoscaling:
    min: 1
    max: 3
`,
			errContains: "machine class size and autoscaling can not be defined at the same time",
		},
		{
			name: "zero max",
			machineSet: `
name: auto
machineClass:
  name: test
  autoscaling:
    min: 0
    max: 0
`,
			errContains: "autoscaling max must be greater than zero",
		},
		{
			name: "min above max",
			machineSet: `
name: auto
machineClass:
  name: test
  autoscaling:
    min: 4
    max: 3
`,
			errContains: "autoscaling min 4 is greater than max 3",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var machineSet models.MachineSet

			require.NoError(t, yaml.Unmarshal([]byte(tt.machineSet), &machineSet))

			err := machineSet.Validate()
			if tt.errContains == "" {
				require.NoError(t, err)

				return
			}

			require.ErrorContains(t, err, tt.errContains)
		})
	}
}

func TestMachineClassSizeAutoRejected(t *testing.T) {
	t.Parallel()

	var machineSet models.MachineSet

	err := yaml.Unmarshal([]byte(`
name: auto
machineClass:
  name: test
  size: Auto
`), &machineSet)
	require.ErrorContains(t, err, "use autoscaling instead")
}

func TestControlPlaneAutoscalingRejected(t *testing.T) {
	t.Parallel()

	var controlPlane models.ControlPlane

	require.NoError(t, yaml.Unmarshal([]byte(`
kind: ControlPlane
machineClass:
  name: test
  autoscaling:
    min: 1
    max: 3
`), &controlPlane))

	require.ErrorContains(t, controlPlane.Validate(models.ValidateOptions{}), "autoscaling is not allowed in the controlplane")
}
