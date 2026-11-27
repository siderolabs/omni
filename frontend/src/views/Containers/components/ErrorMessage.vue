<!--
Copyright (c) 2026 Sidero Labs, Inc.

Use of this software is governed by the Business Source License
included in the LICENSE file.
-->
<script setup lang="ts">
import StatusGlyph from '@/components/Status/StatusGlyph.vue'

const { tone } = defineProps<{
  /** Warning while the container still runs (a failing health check), danger once it has failed. */
  tone: 'warning' | 'danger'
}>()
</script>

<template>
  <!-- An inline message is neutral text, with the state's colour on the glyph alone. It wraps
  rather than truncating: there's no tooltip, and a phone has no hover anyway. -->
  <span class="flex items-start gap-micro">
    <StatusGlyph :glyph="tone" :tone class="mt-px shrink-0" aria-hidden="true" />
    <span class="font-mono wrap-anywhere"><slot></slot></span>
  </span>
</template>
