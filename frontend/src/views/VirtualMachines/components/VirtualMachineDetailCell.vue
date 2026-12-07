<!--
Copyright (c) 2026 Sidero Labs, Inc.

Use of this software is governed by the Business Source License
included in the LICENSE file.
-->
<script setup lang="ts">
import { computed } from 'vue'
import WordHighlighter from 'vue-word-highlighter'

import StatusGlyph from '@/components/Status/StatusGlyph.vue'
import { gracefulStopPending } from '@/views/VirtualMachines/lib/virtualMachineActions'
import {
  overrideText,
  type VirtualMachineRow,
} from '@/views/VirtualMachines/lib/virtualMachineRows'

const { row, search = '' } = defineProps<{
  row: VirtualMachineRow
  /** Highlights where the error matches the search. */
  search?: string
}>()

const override = computed(() => overrideText(row))
</script>

<template>
  <!-- An inline message is neutral text, with the state's colour on the glyph alone. It wraps
  rather than truncating: there's no tooltip, and a phone has no hover anyway. -->
  <span v-if="row.state === 'error' && row.status.error" class="flex items-start gap-micro">
    <StatusGlyph glyph="danger" tone="danger" class="mt-px shrink-0" aria-hidden="true" />
    <WordHighlighter
      :query="search.trim()"
      :text-to-highlight="row.status.error"
      highlight-class="search-match"
      class="font-mono wrap-anywhere"
    />
  </span>

  <!-- In place of Talos's long message for this case; its advice, a force stop, is in the row menu -->
  <span v-else-if="gracefulStopPending(row)" class="block">
    Waiting for the guest to power off. Force stop it if it doesn't.
  </span>

  <!-- Otherwise neutral: what a pending VM is waiting for, or why one is unknown, e.g. "domain
  has not been observed", as Talos words it -->
  <WordHighlighter
    v-else-if="row.status.error"
    :query="search.trim()"
    :text-to-highlight="row.status.error"
    highlight-class="search-match"
    class="block font-mono wrap-anywhere"
  />

  <span v-if="override" class="block">{{ override }}</span>
</template>
