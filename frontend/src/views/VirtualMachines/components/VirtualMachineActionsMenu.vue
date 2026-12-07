<!--
Copyright (c) 2026 Sidero Labs, Inc.

Use of this software is governed by the Business Source License
included in the LICENSE file.
-->
<script setup lang="ts">
import { computed } from 'vue'

import TActionsBox from '@/components/ActionsBox/TActionsBox.vue'
import TActionsBoxItem from '@/components/ActionsBox/TActionsBoxItem.vue'
import {
  type VirtualMachineAction,
  virtualMachineActionItems,
  virtualMachineActions,
} from '@/views/VirtualMachines/lib/virtualMachineActions'
import type { VirtualMachineRow } from '@/views/VirtualMachines/lib/virtualMachineRows'

const { row } = defineProps<{ row: VirtualMachineRow }>()

defineEmits<{ action: [action: VirtualMachineAction] }>()

const actions = computed(() => virtualMachineActions(row))
</script>

<template>
  <TActionsBox v-if="actions.length" :aria-label="`Actions for ${row.id}`">
    <TActionsBoxItem
      v-for="action in actions"
      :key="action"
      :icon="virtualMachineActionItems[action].icon"
      :danger="virtualMachineActionItems[action].danger"
      @select="$emit('action', action)"
    >
      {{ virtualMachineActionItems[action].label }}
    </TActionsBoxItem>
  </TActionsBox>
</template>
