// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package talosupgrade

import "github.com/siderolabs/omni/client/api/omni/specs"

// ApplyHealthCheckOutcome exposes applyHealthCheckOutcome to the tests.
func ApplyHealthCheckOutcome(spec *specs.KubernetesHealthCheckStatusSpec, state specs.KubernetesHealthCheckStatusSpec_State, output string) {
	applyHealthCheckOutcome(spec, healthCheckRunnerStatus{state: state, detail: output, output: output})
}
