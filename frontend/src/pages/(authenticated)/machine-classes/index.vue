<!--
Copyright (c) 2026 Sidero Labs, Inc.

Use of this software is governed by the Business Source License
included in the LICENSE file.
-->
<script setup lang="ts">
import { ref } from 'vue'
import WordHighlighter from 'vue-word-highlighter'

import { Runtime } from '@/api/common/omni.pb'
import type { MachineClassSpec } from '@/api/omni/specs/omni.pb'
import { DefaultNamespace, MachineClassType } from '@/api/resources'
import IconButton from '@/components/Button/IconButton.vue'
import TButton from '@/components/Button/TButton.vue'
import TList from '@/components/List/TList.vue'
import TListItem from '@/components/List/TListItem.vue'
import PageContainer from '@/components/PageContainer/PageContainer.vue'
import PageHeader from '@/components/PageHeader.vue'
import Tag from '@/components/Tag/Tag.vue'
import TAlert from '@/components/TAlert.vue'
import Tooltip from '@/components/Tooltip/Tooltip.vue'
import { usePermissions } from '@/methods/auth'
import { useTitle } from '@/methods/title'
import MachineClassDestroyModal from '@/views/MachineClasses/components/MachineClassDestroyModal.vue'

definePage({ name: 'MachineClasses' })

const { canManageMachineConfigPatches } = usePermissions()

const machineClassDestroyModalOpen = ref(false)
const machineClassDestroyModalClassId = ref<string>()

useTitle('Machine Classes')
</script>

<template>
  <PageContainer class="flex h-full flex-col">
    <div class="flex items-start gap-micro">
      <PageHeader title="Machine Classes" class="flex-1" />
      <Tooltip
        :disabled="canManageMachineConfigPatches"
        description="You do not have permission to manage machine classes."
      >
        <TButton
          is="router-link"
          :disabled="!canManageMachineConfigPatches"
          variant="highlighted"
          :to="{ name: 'MachineClassCreate' }"
        >
          Create Machine Class
        </TButton>
      </Tooltip>
    </div>

    <TList
      :opts="{
        type: undefined as unknown as MachineClassSpec,
        resource: {
          namespace: DefaultNamespace,
          type: MachineClassType,
        },
        runtime: Runtime.Omni,
      }"
      class="mb-base"
      search
      pagination
    >
      <template #norecords>
        <TAlert type="info" title="No classes found">
          <template v-if="canManageMachineConfigPatches">
            Create your first Machine Class to automate cluster provisioning and scaling from
            classes of machines. Click "Create Machine Class" above or
            <RouterLink class="link-primary" :to="{ name: 'MachineClassCreate' }">here</RouterLink>
            to get started.
          </template>
        </TAlert>
      </template>

      <template #default="{ items, searchQuery }">
        <div class="header">
          <div class="list-grid">
            <div>Name</div>
            <div>Mode</div>
            <div>Provider</div>
          </div>
        </div>
        <TListItem v-for="item in items" :key="item.metadata.id!">
          <div class="relative px-snug text-content-default">
            <Tooltip
              :description="
                !canManageMachineConfigPatches
                  ? 'You do not have permission to manage machine classes.'
                  : 'Delete'
              "
            >
              <IconButton
                icon="delete"
                aria-label="delete"
                :disabled="!canManageMachineConfigPatches"
                class="absolute top-0 right-0 bottom-0 my-auto"
                @click="
                  () => {
                    machineClassDestroyModalOpen = true
                    machineClassDestroyModalClassId = item.metadata.id
                  }
                "
              />
            </Tooltip>
            <div class="list-grid">
              <div>
                <RouterLink
                  :to="{ name: 'MachineClassEdit', params: { classname: item.metadata.id! } }"
                  class="list-item-link"
                >
                  <WordHighlighter highlight-class="search-match" :query="searchQuery">
                    {{ item.metadata.id }}
                  </WordHighlighter>
                </RouterLink>
              </div>
              <div class="flex">
                <Tag>
                  {{ item.spec.auto_provision ? 'Auto Provision' : 'Manual' }}
                </Tag>
              </div>
              <div v-if="item.spec.auto_provision">
                {{ item.spec.auto_provision.provider_id }}
              </div>
            </div>
          </div>
        </TListItem>
      </template>
    </TList>

    <MachineClassDestroyModal
      v-if="machineClassDestroyModalClassId"
      v-model:open="machineClassDestroyModalOpen"
      :machine-class-id="machineClassDestroyModalClassId"
    />
  </PageContainer>
</template>

<style scoped>
@reference "../../../index.css";

.header {
  @apply mb-micro bg-surface-card px-base py-tight text-xs;
}

.list-grid {
  @apply grid grid-cols-3 items-center justify-center gap-micro pr-section;
}
</style>
