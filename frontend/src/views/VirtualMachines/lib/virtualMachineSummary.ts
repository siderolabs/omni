// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.
import type { Resource } from '@/api/grpc'
import type {
  VirtualMachinePowerOverrideSpec,
  VirtualMachineStatusSpec,
} from '@/api/talos/hypervisor.pb'
import {
  type VirtualMachineState,
  virtualMachineState,
} from '@/views/VirtualMachines/lib/virtualMachineStatus'

/** Worst first. */
const stateOrder: VirtualMachineState[] = ['error', 'pending', 'unknown', 'running', 'stopped']

/** Started or stopped by hand, until the machine reboots. */
export interface OverriddenVirtualMachine {
  id: string
  powerState: 'running' | 'stopped'
}

/** A state's row on the overview card. */
export interface VirtualMachineStateSummary {
  state: VirtualMachineState
  count: number
  overridden: OverriddenVirtualMachine[]
}

/**
 * A row per state, zeros included so the card keeps its height. Unknown only shows when non-zero.
 * VMs started or stopped by hand are listed on the row of their current state.
 */
export function virtualMachineSummary(
  statuses: Resource<VirtualMachineStatusSpec>[],
  overrides: Resource<VirtualMachinePowerOverrideSpec>[],
): VirtualMachineStateSummary[] {
  const rows = new Map(
    stateOrder.map((state) => [
      state,
      { state, count: 0, overridden: [] } as VirtualMachineStateSummary,
    ]),
  )

  const overridePower = new Map(
    overrides.flatMap(({ metadata, spec }) =>
      spec.powerState === 'running' || spec.powerState === 'stopped'
        ? [[metadata.id!, spec.powerState] as const]
        : [],
    ),
  )

  // So each row's overridden VMs come out by name
  const byName = statuses.toSorted((a, b) => a.metadata.id!.localeCompare(b.metadata.id!))

  for (const { metadata, spec } of byName) {
    const row = rows.get(virtualMachineState(spec))!
    const powerState = overridePower.get(metadata.id!)

    row.count++
    if (powerState) row.overridden.push({ id: metadata.id!, powerState })
  }

  return [...rows.values()].filter(({ state, count }) => state !== 'unknown' || count)
}
