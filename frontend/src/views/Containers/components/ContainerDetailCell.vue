<!--
Copyright (c) 2026 Sidero Labs, Inc.

Use of this software is governed by the Business Source License
included in the LICENSE file.
-->
<script setup lang="ts">
import { computed } from 'vue'
import WordHighlighter from 'vue-word-highlighter'

import ErrorMessage from '@/views/Containers/components/ErrorMessage.vue'
import type { ContainerRow } from '@/views/Containers/lib/containerRows'
import { errorTone } from '@/views/Containers/lib/containerStatus'

const { row, search = '' } = defineProps<{
  row: ContainerRow
  /** Highlights where the error matches the search. */
  search?: string
}>()

const error = computed(
  () => row.status.error || (row.status.exitCode ? `Exit ${row.status.exitCode}` : undefined),
)
// The first unmet gate, counting the rest
const waitingFor = computed(() => row.status.waitingFor ?? [])
</script>

<template>
  <ErrorMessage v-if="error" :tone="errorTone(row.status.state, row.status.health)">
    <WordHighlighter
      :query="search.trim()"
      :text-to-highlight="error"
      highlight-class="search-match"
    />
  </ErrorMessage>

  <span v-else-if="waitingFor.length" class="block wrap-anywhere">
    Waiting for
    <span class="font-mono">{{ waitingFor[0] }}</span>
    <template v-if="waitingFor.length > 1">and {{ waitingFor.length - 1 }} more</template>
  </span>
</template>
