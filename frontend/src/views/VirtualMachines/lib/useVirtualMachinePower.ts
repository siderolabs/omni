// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.
import { type MaybeRefOrGetter, ref, toValue } from 'vue'

import { Runtime } from '@/api/common/omni.pb'
import { RequestError } from '@/api/fetch.pb'
import { Code } from '@/api/google/rpc/code.pb'
import { withContext, withRuntime } from '@/api/options'
import { HypervisorService } from '@/api/talos/machine/hypervisor.pb'
import { showError, showSuccess } from '@/notification'
import {
  type VirtualMachineAction,
  virtualMachineActionItems,
} from '@/views/VirtualMachines/lib/virtualMachineActions'

/** Runs power actions on a machine's virtual machines, with a toast for the outcome. */
export function useVirtualMachinePower({
  clusterId,
  machineId,
}: {
  clusterId: MaybeRefOrGetter<string>
  machineId: MaybeRefOrGetter<string>
}) {
  const requesting = ref(false)

  function request(action: VirtualMachineAction, name: string) {
    const options = [
      withRuntime(Runtime.Talos),
      withContext({ cluster: toValue(clusterId), node: toValue(machineId) }),
    ]

    switch (action) {
      case 'start':
        return HypervisorService.Start({ name }, ...options)
      case 'reboot':
        return HypervisorService.Reboot({ name }, ...options)
      case 'shut-down':
      case 'force-stop':
        return HypervisorService.Stop({ name, force: action === 'force-stop' }, ...options)
    }
  }

  /** Whether Talos accepted the request. */
  async function run(action: VirtualMachineAction, name: string) {
    const { label } = virtualMachineActionItems[action]

    requesting.value = true

    try {
      // Talos answers before the VM changes state; the row follows from the watch
      await request(action, name)

      showSuccess(`${label} requested`, `Virtual machine ${name}.`)

      return true
    } catch (e) {
      const message =
        e instanceof RequestError && e.code === Code.PERMISSION_DENIED
          ? 'Permission denied: power actions need access to change this cluster.'
          : e instanceof Error
            ? e.message
            : String(e)

      showError(`Failed to ${label.toLowerCase()} ${name}`, message)

      return false
    } finally {
      requesting.value = false
    }
  }

  return { run, requesting }
}
