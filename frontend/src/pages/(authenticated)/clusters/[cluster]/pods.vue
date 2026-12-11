<!--
Copyright (c) 2026 Sidero Labs, Inc.

Use of this software is governed by the Business Source License
included in the LICENSE file.
-->
<script setup lang="ts">
import { useNow, useOffsetPagination } from '@vueuse/core'
import { useRouteQuery } from '@vueuse/router'
import type { PodSpec as V1PodSpec, PodStatus as V1PodStatus } from 'kubernetes-types/core/v1'
import { computed, watch } from 'vue'
import { useRoute } from 'vue-router'

import { Runtime } from '@/api/common/omni.pb'
import type { ClusterStatusSpec } from '@/api/omni/specs/omni.pb'
import { ClusterStatusType, DefaultNamespace, kubernetes } from '@/api/resources'
import PageContainer from '@/components/PageContainer/PageContainer.vue'
import PageHeader from '@/components/PageHeader.vue'
import Pagination from '@/components/Pagination/Pagination.vue'
import TSelectList from '@/components/SelectList/TSelectList.vue'
import TSpinner from '@/components/Spinner/TSpinner.vue'
import TAlert from '@/components/TAlert.vue'
import TInput from '@/components/TInput/TInput.vue'
import { TPodsViewFilterOptions } from '@/constants'
import { clusterRunsKubernetes } from '@/methods/cluster'
import { useTitle } from '@/methods/title'
import { useResourceWatch } from '@/methods/useResourceWatch'
import TPodsItem from '@/views/Pods/TPodsItem.vue'

definePage({ name: 'Pods' })

const now = useNow()
const route = useRoute()
const filterOption = useRouteQuery('filter', TPodsViewFilterOptions.ALL)
const searchOption = useRouteQuery('q', '')

const filterOptions = Object.values(TPodsViewFilterOptions)

const { data: clusterStatus, loading: clusterStatusLoading } = useResourceWatch<ClusterStatusSpec>(
  () => ({
    runtime: Runtime.Omni,
    resource: {
      type: ClusterStatusType,
      namespace: DefaultNamespace,
      id: route.params.cluster,
    },
  }),
)

// a host pool has no Kubernetes API to watch the pods in: wait for the status to tell
const kubernetesEnabled = computed(
  () => !!clusterStatus.value && clusterRunsKubernetes(clusterStatus.value),
)

const {
  data: items,
  loading,
  err,
} = useResourceWatch<V1PodSpec, V1PodStatus>(() => ({
  skip: !kubernetesEnabled.value,
  resource: { type: kubernetes.pod },
  runtime: Runtime.Kubernetes,
  context: {
    cluster: route.params.cluster,
  },
}))

function phaseToNum(phase?: string) {
  switch (phase) {
    case 'Failed':
      return 1
    case 'Pending':
      return 2
    case 'Succeeded':
      return 3
    case 'Running':
      return 4
    default:
      return 0
  }
}

const filteredItems = computed(() =>
  items.value
    .filter(({ spec, metadata, status }) => {
      if (
        filterOption.value !== TPodsViewFilterOptions.ALL &&
        status?.phase !== filterOption.value
      ) {
        return false
      }

      if (!searchOption.value) return true

      return [metadata.name, metadata.namespace, spec.nodeName]
        .filter((o) => typeof o === 'string')
        .some((o) => o.includes(searchOption.value))
    })
    .toSorted((a, b) => phaseToNum(a.status?.phase) - phaseToNum(b.status?.phase)),
)

const { pageCount, currentPage, currentPageSize } = useOffsetPagination({
  total: () => filteredItems.value.length,
  pageSize: 9,
})

const paginatedItems = computed(() => {
  const start = (currentPage.value - 1) * currentPageSize.value
  return filteredItems.value.slice(start, start + currentPageSize.value)
})

watch(searchOption, () => (currentPage.value = 1))

useTitle('Pods')
</script>

<template>
  <PageContainer class="flex flex-col">
    <PageHeader title="All Pods" />

    <TSpinner v-if="loading || clusterStatusLoading" class="size-6 self-center" />
    <TAlert v-else-if="!kubernetesEnabled" type="info" title="No Kubernetes">
      This host pool doesn't run Kubernetes, so it has no pods.
    </TAlert>
    <TAlert v-else-if="err" title="Failed to Fetch Data" type="error">{{ err }}.</TAlert>
    <TAlert v-else-if="!items.length" type="info" title="No Records">
      No entries of the requested resource type are found on the server.
    </TAlert>

    <div v-else class="pt-tight">
      <div class="mb-snug flex gap-compact">
        <TInput v-model="searchOption" icon="search" placeholder="Search..." class="w-full" />
        <TSelectList v-model="filterOption" title="Phase" :values="filterOptions" />
      </div>

      <ul
        class="mb-micro flex rounded bg-surface-card px-section py-snug text-xs text-content-default"
      >
        <li class="w-1/6">Namespace</li>
        <li class="w-1/3">Name</li>
        <li class="w-1/6">Phase</li>
        <li class="w-1/3">Node</li>
      </ul>

      <div>
        <TPodsItem
          v-for="(item, idx) in paginatedItems"
          :key="`${item.metadata.namespace}/${item.metadata.name || idx}`"
          :search-option="searchOption"
          :item="item"
          :now
        />
      </div>

      <Pagination v-model:current-page="currentPage" :page-count="pageCount" class="mt-base" />
    </div>
  </PageContainer>
</template>
