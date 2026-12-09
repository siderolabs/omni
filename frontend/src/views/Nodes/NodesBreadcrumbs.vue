<!--
Copyright (c) 2026 Sidero Labs, Inc.

Use of this software is governed by the Business Source License
included in the LICENSE file.
-->
<script setup lang="ts">
import { computed, ref, watchEffect } from 'vue'

import { Runtime } from '@/api/common/omni.pb'
import type { MachineStatusSpec } from '@/api/omni/specs/omni.pb'
import { DefaultNamespace, LabelCluster, MachineStatusType } from '@/api/resources'
import CopyButton from '@/components/CopyButton/CopyButton.vue'
import TSelectList from '@/components/SelectList/TSelectList.vue'
import { getMachineName } from '@/methods/node'
import { useResourceWatch } from '@/methods/useResourceWatch'

const { clusterId, machineId } = defineProps<{
  clusterId: string
  machineId: string
}>()

const { data: machineStatuses } = useResourceWatch<MachineStatusSpec>(() => ({
  resource: {
    namespace: DefaultNamespace,
    type: MachineStatusType,
  },
  selectors: [`${LabelCluster}=${clusterId}`],
  runtime: Runtime.Omni,
}))

const machines = computed(() =>
  machineStatuses.value.map((machine) => ({
    label: getMachineName(machine),
    value: machine.metadata.id!,
  })),
)

const selectedMachine = ref<string>()

watchEffect(() => {
  selectedMachine.value = machineId
})
</script>

<template>
  <div class="flex flex-col gap-tight">
    <!--
      Below sm the header stacks: the cluster as a breadcrumb on its own line, then the machine
      as the title, sharing its line with the page's actions. Sized as Omni's page titles and meta
      text are, until Omni takes the design system's type roles.
    -->
    <div class="flex items-center max-sm:flex-col max-sm:items-start">
      <RouterLink
        class="py-tight pr-tight leading-none font-medium transition-colors hover:text-content-secondary max-sm:py-0 max-sm:text-xs max-sm:font-normal max-sm:text-content-secondary max-sm:hover:text-content-default"
        :to="{ name: 'ClusterOverview', params: { cluster: clusterId } }"
      >
        {{ clusterId }}
      </RouterLink>

      <svg
        class="h-5 w-5 shrink-0 text-content-muted max-sm:hidden"
        xmlns="http://www.w3.org/2000/svg"
        fill="currentColor"
        viewBox="0 0 20 20"
        aria-hidden="true"
      >
        <path d="M5.555 17.776l8-16 .894.448-8 16-.894-.448z" />
      </svg>

      <div
        class="flex max-w-full min-w-0 items-start gap-tight max-sm:w-full max-sm:justify-between"
      >
        <!-- The name tells machines apart by its end, so it wraps rather than being cut off -->
        <TSelectList
          v-model="selectedMachine"
          class="min-w-0 max-sm:-ml-tight max-sm:text-xl max-sm:font-medium"
          variant="breadcrumb"
          wrap
          :values="machines"
          searcheable
          @update:model-value="(v) => $router.push({ params: { machine: v } })"
        />

        <slot name="actions"></slot>
      </div>
    </div>

    <div class="flex gap-micro">
      <span class="text-xs font-medium text-content-default">Machine UUID:</span>
      <span class="text-xs">{{ machineId }}</span>
      <CopyButton :text="machineId" />
    </div>
  </div>
</template>
