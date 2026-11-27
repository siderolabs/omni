<!--
Copyright (c) 2026 Sidero Labs, Inc.

Use of this software is governed by the Business Source License
included in the LICENSE file.
-->
<script setup lang="ts">
const { label, stacked } = defineProps<{
  label: string
  /**
   * Puts the value under its label, left-aligned, for long values such as errors: right-aligned
   * text that wraps is hard to read, most of all on a phone.
   */
  stacked?: boolean
}>()
</script>

<template>
  <div
    class="flex px-compact py-tight text-xs"
    :class="stacked ? 'flex-col gap-micro' : 'items-start justify-between gap-compact'"
  >
    <dt class="shrink-0 text-content-secondary">{{ label }}</dt>
    <dd class="min-w-0 wrap-anywhere text-content-default" :class="{ 'text-right': !stacked }">
      <slot></slot>
    </dd>
  </div>
</template>
