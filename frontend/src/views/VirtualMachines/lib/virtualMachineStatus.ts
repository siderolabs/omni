// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.
import type { VirtualMachineStatusSpec } from '@/api/talos/hypervisor.pb'
import type { StatusAppearance } from '@/components/Status/StatusPill.vue'

/** A virtual machine's state as the UI shows it, worked out from its stage and power. */
export type VirtualMachineState = 'error' | 'pending' | 'running' | 'stopped' | 'unknown'

/**
 * The state of a virtual machine. A stage that isn't ready (error, pending or unknown) wins; a
 * ready one is running or stopped, by its power.
 */
export function virtualMachineState({
  stage,
  powerState,
}: Pick<VirtualMachineStatusSpec, 'stage' | 'powerState'>): VirtualMachineState {
  switch (stage) {
    case 'error':
      return 'error'
    case 'pending':
      return 'pending'
    case 'ready':
      if (powerState === 'running' || powerState === 'stopped') return powerState

      return 'unknown'
    default:
      return 'unknown'
  }
}

const stateNames: Record<VirtualMachineState, string> = {
  error: 'Error',
  pending: 'Pending',
  running: 'Running',
  stopped: 'Stopped',
  unknown: 'Unknown',
}

/** The name shown for a virtual machine state. */
export function stateName(state: VirtualMachineState) {
  return stateNames[state]
}

/** The pill for a virtual machine state. Stopped is neutral: a stopped VM is often meant to be. */
export function stateAppearance(state: VirtualMachineState): StatusAppearance {
  switch (state) {
    case 'error':
      return { tone: 'danger', glyph: 'danger' }
    case 'pending':
      return { tone: 'info', glyph: 'progress' }
    case 'running':
      return { tone: 'success', glyph: 'success' }
    case 'stopped':
      return { tone: 'info', glyph: 'neutral' }
    default:
      return { tone: 'info', glyph: 'unknown' }
  }
}
