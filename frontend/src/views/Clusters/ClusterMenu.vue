<!--
Copyright (c) 2026 Sidero Labs, Inc.

Use of this software is governed by the Business Source License
included in the LICENSE file.
-->
<script setup lang="ts">
import pluralize from 'pluralize'
import { computed } from 'vue'

import TButton from '@/components/Button/TButton.vue'
import StatusGlyph from '@/components/Status/StatusGlyph.vue'
import Tooltip from '@/components/Tooltip/Tooltip.vue'

const { controlPlanes, workers } = defineProps<{
  action: string
  controlPlanes?: number | string
  workers?: number | string
  onSubmit: () => void
  onReset?: () => void
  warning?: string
  loading?: boolean
  disabled?: boolean
  disabledReason?: string
}>()

const controlPlaneCount = computed(() => {
  if (typeof controlPlanes === 'number') {
    return `${controlPlanes} Control ${pluralize('Plane', controlPlanes, false)}`
  }

  return `Control Planes: ${controlPlanes}`
})

const workersCount = computed(() => {
  if (typeof workers === 'number') {
    return `${workers} ${pluralize('Worker', workers, false)}`
  }

  return `Workers: ${workers}`
})
</script>

<template>
  <div class="flex items-center gap-compact">
    <div class="flex grow flex-col">
      <p v-if="!loading" class="text-xs text-content-muted">
        <span class="text-content-default">{{ controlPlaneCount }}, {{ workersCount }}</span>
        selected
      </p>

      <div v-if="warning" class="flex items-start gap-micro text-xs text-content-default">
        <StatusGlyph
          glyph="warning"
          class="mt-px size-3 shrink-0 text-status-warning-default"
          aria-hidden="true"
        />
        {{ warning }}
      </div>
    </div>

    <div class="flex shrink-0 items-center gap-tight">
      <TButton v-if="onReset" variant="secondary" @click="onReset">Cancel</TButton>
      <Tooltip :disabled="!disabled" :description="disabledReason">
        <TButton icon-position="left" variant="highlighted" :disabled="disabled" @click="onSubmit">
          {{ action }}
        </TButton>
      </Tooltip>
    </div>
  </div>
</template>
