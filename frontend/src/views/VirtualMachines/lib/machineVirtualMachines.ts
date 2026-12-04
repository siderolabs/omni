// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.
import { createInjectionState } from '@vueuse/core'
import { computed, type MaybeRefOrGetter, toValue } from 'vue'

import { Runtime } from '@/api/common/omni.pb'
import {
  TalosHypervisorNamespace,
  TalosVirtualMachinePowerOverrideType,
  TalosVirtualMachineStatusType,
} from '@/api/resources'
import type {
  VirtualMachinePowerOverrideSpec,
  VirtualMachineStatusSpec,
} from '@/api/talos/hypervisor.pb'
import { useResourceWatch } from '@/methods/useResourceWatch'
import { supportsVirtualMachines } from '@/methods/virtualMachines'

/**
 * Watches a machine's VM statuses and power overrides, shared by the page layout (whether the tab
 * shows), the tab and the overview card. Talos 1.15+ only.
 */
const [provideMachineVirtualMachines, useMachineVirtualMachines] = createInjectionState(
  (machineId: MaybeRefOrGetter<string>, talosVersion: MaybeRefOrGetter<string | undefined>) => {
    const supported = computed(() => supportsVirtualMachines(toValue(talosVersion)))

    const watch = useResourceWatch<VirtualMachineStatusSpec>(() => ({
      runtime: Runtime.Talos,
      resource: {
        namespace: TalosHypervisorNamespace,
        type: TalosVirtualMachineStatusType,
      },
      context: { node: toValue(machineId) },
      skip: !supported.value,
    }))

    // Starts and stops by hand, which last until the machine reboots
    const { data: overrides } = useResourceWatch<VirtualMachinePowerOverrideSpec>(() => ({
      runtime: Runtime.Talos,
      resource: {
        namespace: TalosHypervisorNamespace,
        type: TalosVirtualMachinePowerOverrideType,
      },
      context: { node: toValue(machineId) },
      skip: !supported.value,
    }))

    return { ...watch, overrides, supported }
  },
)

export { provideMachineVirtualMachines }

export function injectMachineVirtualMachines() {
  const virtualMachines = useMachineVirtualMachines()

  if (!virtualMachines) {
    throw new Error('injectMachineVirtualMachines called outside a machine page')
  }

  return virtualMachines
}
