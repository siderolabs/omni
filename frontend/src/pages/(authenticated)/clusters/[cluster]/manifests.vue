<!--
Copyright (c) 2026 Sidero Labs, Inc.

Use of this software is governed by the Business Source License
included in the LICENSE file.
-->
<script setup lang="ts">
import type { Ref } from 'vue'
import { computed, nextTick, ref, useTemplateRef, watchEffect } from 'vue'
import { useRoute } from 'vue-router'

import { b64Decode } from '@/api/fetch.pb'
import { subscribe } from '@/api/grpc'
import type {
  KubernetesSyncManifestRequest,
  KubernetesSyncManifestResponse,
} from '@/api/omni/management/management.pb'
import {
  KubernetesSyncManifestResponseResponseType,
  ManagementService,
} from '@/api/omni/management/management.pb'
import { type RuntimeContext, withContext } from '@/api/options'
import TButton from '@/components/Button/TButton.vue'
import TListItem from '@/components/List/TListItem.vue'
import PageContainer from '@/components/PageContainer/PageContainer.vue'
import PageHeader from '@/components/PageHeader.vue'
import TSpinner from '@/components/Spinner/TSpinner.vue'
import TAlert from '@/components/TAlert.vue'
import Tooltip from '@/components/Tooltip/Tooltip.vue'
import { useClusterPermissions } from '@/methods/auth'
import { useTitle } from '@/methods/title'
import { showSuccess } from '@/notification'

definePage({ name: 'KubernetesManifestSync' })

const textDecoder = new TextDecoder()

const route = useRoute()
const { canSyncKubernetesManifests } = useClusterPermissions(() => route.params.cluster)
const context = computed<RuntimeContext>(() => ({
  cluster: route.params.cluster,
}))

const loading = ref(true)
const loaded = ref(false)

const resultsComponent = useTemplateRef('resultsComponent')

const title = computed(() => {
  return `Bootstrap Manifest Sync for ${route.params.cluster}`
})

const syncParams: Ref<KubernetesSyncManifestRequest> = ref({
  dry_run: true,
})

const applyChangesDisabled = computed(() => {
  return (
    !canSyncKubernetesManifests.value ||
    !loaded.value ||
    loading.value ||
    !syncParams.value.dry_run ||
    numChanges.value === 0
  )
})

const numChanges = computed(() => {
  return syncResults.value.filter((item) => item.diff !== undefined && item.diff !== '').length
})

const applyChanges = () => {
  syncParams.value.dry_run = false
}

const syncResults: Ref<KubernetesSyncManifestResponse[]> = ref([])

const itemID = (item: KubernetesSyncManifestResponse) => {
  return `${item.response_type}-${item.path}`
}

const itemImportant = (item: KubernetesSyncManifestResponse) => {
  return (
    item.response_type === KubernetesSyncManifestResponseResponseType.UNKNOWN ||
    (item.response_type === KubernetesSyncManifestResponseResponseType.MANIFEST &&
      item.diff !== undefined &&
      item.diff !== '' &&
      syncParams.value.dry_run)
  )
}

const itemLabel = (item: KubernetesSyncManifestResponse) => {
  switch (item.response_type) {
    case KubernetesSyncManifestResponseResponseType.UNKNOWN:
      return 'ERROR'
    case KubernetesSyncManifestResponseResponseType.MANIFEST:
      return 'Manifest'
    case KubernetesSyncManifestResponseResponseType.ROLLOUT:
      return 'Rollout'
    default:
      return 'Unknown'
  }
}

const highlightDiff = (line: string) => {
  if (line.startsWith('@@')) {
    return 'text-content-muted'
  }

  if (line.startsWith('- ')) {
    return 'text-status-danger-text'
  }

  if (line.startsWith('+ ')) {
    return 'text-status-success-text'
  }

  return ''
}

const error = ref<string>()

watchEffect((onCleanup) => {
  if (!canSyncKubernetesManifests.value) {
    loading.value = false
    return
  }

  loading.value = true
  syncResults.value = []
  loaded.value = false

  const stream = subscribe(
    ManagementService.KubernetesSyncManifests,
    syncParams.value,
    (resp) => {
      loading.value = false

      syncResults.value = syncResults.value.concat(resp)

      nextTick(() => {
        if (resultsComponent.value && !loaded.value) {
          // scroll to the bottom
          resultsComponent.value.scrollTop = resultsComponent.value.scrollHeight
        }
      })
    },
    [withContext(context.value)],
    undefined,
    (e: Error) => {
      error.value = e.message
      loading.value = false
    },
    () => {
      loaded.value = true
      error.value = undefined

      if (!syncParams.value.dry_run) {
        showSuccess('Bootstrap manifests updated successfully')
      }
    },
  )

  onCleanup(() => {
    stream.shutdown()
  })
})

useTitle('Bootstrap Manifests')
</script>

<template>
  <PageContainer class="flex flex-col gap-tight">
    <div class="flex items-start">
      <PageHeader class="flex-1" :title="title" />
      <Tooltip
        :disabled="!applyChangesDisabled"
        :description="
          !canSyncKubernetesManifests
            ? 'You do not have permission to sync bootstrap manifests.'
            : loading || !loaded
              ? 'Checking manifest differences...'
              : !syncParams.dry_run
                ? 'Applying manifest changes...'
                : 'No manifest changes to apply.'
        "
      >
        <TButton variant="highlighted" :disabled="applyChangesDisabled" @click="applyChanges">
          Apply Changes ({{ numChanges }})
        </TButton>
      </Tooltip>
    </div>
    <TAlert v-if="error" title="Manifest Sync Error" type="error">{{ error }}.</TAlert>
    <div ref="resultsComponent" class="font-sm flex-1 overflow-y-auto">
      <div v-if="loading" class="flex h-full w-full items-center justify-center">
        <TSpinner class="h-6 w-6" />
      </div>
      <TListItem
        v-for="item in syncResults"
        :key="itemID(item)"
        :default-open="itemImportant(item)"
      >
        <template #default>
          <span class="label">
            {{ itemLabel(item) }}
          </span>
          <span
            :class="{
              'text-status-info-text':
                item.diff &&
                syncParams.dry_run &&
                item.response_type !== KubernetesSyncManifestResponseResponseType.UNKNOWN,
              'text-status-success-text':
                item.diff &&
                !syncParams.dry_run &&
                item.response_type !== KubernetesSyncManifestResponseResponseType.UNKNOWN,
              'text-status-danger-text':
                item.response_type === KubernetesSyncManifestResponseResponseType.UNKNOWN,
            }"
          >
            {{ item.path }}
          </span>
          <span v-if="!item.diff" class="text-content-muted">(No changes)</span>
          <span v-if="item.diff && !syncParams.dry_run" class="text-status-success-text">
            (Updated)
          </span>
        </template>
        <template
          v-if="
            [
              KubernetesSyncManifestResponseResponseType.MANIFEST,
              KubernetesSyncManifestResponseResponseType.UNKNOWN,
            ].includes(item.response_type!)
          "
          #details
        >
          <div v-if="item.diff" class="diff bottom-line">
            <div v-for="diff in item.diff.split('\n')" :key="diff" :class="highlightDiff(diff)">
              {{ diff }}
            </div>
          </div>
          <div v-if="item.object" class="diff">
            {{
              // TODO: Fix the type? Marked as Uint8Array but we are receiving a b64 encoded string
              textDecoder.decode(b64Decode(item.object as unknown as string))
            }}
          </div>
        </template>
      </TListItem>
    </div>
  </PageContainer>
</template>

<style scoped>
@reference "../../../../index.css";

.diff {
  @apply pt-tight font-mono whitespace-pre;
}

.bottom-line {
  @apply rounded-t-sm border-b border-b-border-strong;
}
.label {
  @apply mr-tight rounded-full bg-surface-raised px-tight py-micro text-xs font-bold text-content-muted uppercase;
}
</style>
