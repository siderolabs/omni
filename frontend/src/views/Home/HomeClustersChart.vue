<!--
Copyright (c) 2026 Sidero Labs, Inc.

Use of this software is governed by the Business Source License
included in the LICENSE file.
-->
<script setup lang="ts">
import { computed } from 'vue'

import { Runtime } from '@/api/common/omni.pb'
import { type ClusterStatusMetricsSpec, ClusterStatusSpecPhase } from '@/api/omni/specs/omni.pb'
import {
  ClusterStatusMetricsID,
  ClusterStatusMetricsType,
  EphemeralNamespace,
} from '@/api/resources'
import Card from '@/components/Card/Card.vue'
import { useResourceWatch } from '@/methods/useResourceWatch'
import HomeStatusSegmentedBar from '@/views/Home/HomeStatusSegmentedBar.vue'

const { data } = useResourceWatch<ClusterStatusMetricsSpec>({
  resource: {
    namespace: EphemeralNamespace,
    type: ClusterStatusMetricsType,
    id: ClusterStatusMetricsID,
  },
  runtime: Runtime.Omni,
})

const items = computed(() => {
  const spec = data.value?.spec
  const phases = spec?.phases

  const runningCount = phases?.[ClusterStatusSpecPhase.RUNNING] ?? 0
  const runningNotReadyCount = spec?.running_not_ready_count ?? 0

  return [
    {
      label: 'Healthy',
      value: runningCount - runningNotReadyCount,
      color: 'var(--color-status-success-chart)',
    },
    { label: 'Unhealthy', value: runningNotReadyCount, color: 'var(--color-status-danger-chart)' },
    {
      // Scaling, destroying and unknown share a colour in the status pill, so they share a segment here.
      label: 'Scaling, destroying or unknown',
      value:
        (phases?.[ClusterStatusSpecPhase.SCALING_UP] ?? 0) +
        (phases?.[ClusterStatusSpecPhase.SCALING_DOWN] ?? 0) +
        (phases?.[ClusterStatusSpecPhase.DESTROYING] ?? 0) +
        (phases?.[ClusterStatusSpecPhase.UNKNOWN] ?? 0),
      color: 'var(--color-status-info-chart)',
    },
  ]
})
</script>

<template>
  <Card class="p-compact">
    <HomeStatusSegmentedBar
      title="Clusters"
      :total="items.reduce((sum, item) => sum + item.value, 0)"
      :bars="[{ segments: items }]"
    />
  </Card>
</template>
