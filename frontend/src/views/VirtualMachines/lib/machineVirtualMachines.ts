// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.
import { createInjectionState } from '@vueuse/core'
import { computed, type MaybeRefOrGetter, toValue } from 'vue'

import { Runtime } from '@/api/common/omni.pb'
import { TalosHypervisorNamespace, TalosVirtualMachineStatusType } from '@/api/resources'
import type { VirtualMachineStatusSpec } from '@/api/talos/hypervisor.pb'
import { useResourceWatch } from '@/methods/useResourceWatch'
import { supportsVirtualMachines } from '@/methods/virtualMachines'

/**
 * Watches a machine's virtual machine statuses for its pages: the page layout decides from them
 * whether the Virtual Machines tab shows, and the tab reuses the same watch. Only Talos 1.15+ has
 * virtual machines.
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

    return { ...watch, supported }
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
