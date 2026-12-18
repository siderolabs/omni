<!--
Copyright (c) 2026 Sidero Labs, Inc.

Use of this software is governed by the Business Source License
included in the LICENSE file.
-->
<script setup lang="ts">
import TCheckbox from '@/components/Checkbox/TCheckbox.vue'
import Tooltip from '@/components/Tooltip/Tooltip.vue'

type Props = {
  disabled?: boolean
}

defineProps<Props>()

const checked = defineModel<boolean>({ default: false })
</script>

<template>
  <Tooltip placement="bottom">
    <template #description>
      <div class="flex flex-col gap-micro p-tight">
        <slot />
      </div>
    </template>
    <TCheckbox v-model="checked" :disabled="disabled" label="Post-Quantum Talos CA" />
  </Tooltip>
</template>
