<!--
Copyright (c) 2026 Sidero Labs, Inc.

Use of this software is governed by the Business Source License
included in the LICENSE file.
-->
<script setup lang="ts">
import { computed, ref } from 'vue'

import { Runtime } from '@/api/common/omni.pb'
import { type KernelArgsSpec, type KernelArgsStatusSpec } from '@/api/omni/specs/omni.pb'
import { DefaultNamespace, KernelArgsStatusType, KernelArgsType } from '@/api/resources'
import IconButton from '@/components/Button/IconButton.vue'
import PageContainer from '@/components/PageContainer/PageContainer.vue'
import Tooltip from '@/components/Tooltip/Tooltip.vue'
import { useClusterPermissions } from '@/methods/auth'
import { useResourceWatch } from '@/methods/useResourceWatch'
import EditKernelArgsModal from '@/views/Machines/EditKernelArgsModal.vue'

const { clusterId, machineId } = defineProps<{
  clusterId?: string
  machineId: string
}>()

const { canReadKernelArgs, canManageKernelArgs } = useClusterPermissions(() => clusterId)

const editKernelArgsModalOpen = ref(false)

const { data: status } = useResourceWatch<KernelArgsStatusSpec>(() => ({
  runtime: Runtime.Omni,
  resource: {
    id: machineId,
    namespace: DefaultNamespace,
    type: KernelArgsStatusType,
  },
}))

const { data: kernelArgs } = useResourceWatch<KernelArgsSpec>(() => ({
  skip: !canReadKernelArgs.value,
  runtime: Runtime.Omni,
  resource: {
    id: machineId,
    namespace: DefaultNamespace,
    type: KernelArgsType,
  },
}))

const currentArgs = computed(() => status.value?.spec.current_args?.join(' ') ?? '')
const currentCmdline = computed(() => status.value?.spec.current_cmdline ?? '')
</script>

<template>
  <PageContainer>
    <dl class="flex flex-col gap-tight">
      <dt id="current-kernel-cmdline" class="text-sm font-semibold text-content-emphasis">
        Current Kernel Cmdline
      </dt>
      <dd
        aria-labelledby="current-kernel-cmdline"
        class="rounded bg-surface-inert px-snug py-tight text-xs"
      >
        <code class="font-mono break-all whitespace-pre-wrap text-content-default">
          {{ currentCmdline || 'none' }}
        </code>
      </dd>

      <dt id="extra-kernel-args" class="text-sm font-semibold text-content-emphasis">
        Extra Kernel Args
      </dt>
      <dd
        aria-labelledby="extra-kernel-args"
        class="my-micro flex items-center gap-tight rounded bg-surface-inert pr-tight text-xs"
      >
        <code
          class="flex-1 rounded bg-surface-inert px-snug py-tight font-mono break-all whitespace-pre-wrap text-content-default"
        >
          {{ currentArgs || 'none' }}
        </code>

        <Tooltip
          :description="
            canManageKernelArgs
              ? 'Edit Extra Kernel Args'
              : 'You do not have permission to manage kernel arguments.'
          "
        >
          <IconButton
            aria-label="Edit Extra Kernel Args"
            icon="edit"
            :disabled="!canManageKernelArgs"
            @click="editKernelArgsModalOpen = true"
          />
        </Tooltip>
      </dd>
    </dl>

    <EditKernelArgsModal
      v-model:open="editKernelArgsModalOpen"
      :machine-id="machineId"
      :kernel-args
      :kernel-args-status="status"
    />
  </PageContainer>
</template>
