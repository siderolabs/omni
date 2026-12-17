<!--
Copyright (c) 2026 Sidero Labs, Inc.

Use of this software is governed by the Business Source License
included in the LICENSE file.
-->
<script setup lang="ts">
import { useSessionStorage } from '@vueuse/core'
import { CollapsibleContent, CollapsibleRoot, CollapsibleTrigger } from 'reka-ui'
import { computed, ref, useId } from 'vue'
import WordHighlighter from 'vue-word-highlighter'

import type { Resource } from '@/api/grpc'
import type { ClusterStatusSpec } from '@/api/omni/specs/omni.pb'
import { ClusterLocked } from '@/api/resources'
import TActionsBox from '@/components/ActionsBox/TActionsBox.vue'
import TActionsBoxItem from '@/components/ActionsBox/TActionsBoxItem.vue'
import IconButton from '@/components/Button/IconButton.vue'
import TIcon from '@/components/Icon/TIcon.vue'
import ClusterDestroy from '@/components/Modals/ClusterDestroy.vue'
import Tooltip from '@/components/Tooltip/Tooltip.vue'
import { downloadKubeconfig, downloadTalosconfig } from '@/methods'
import { useClusterPermissions } from '@/methods/auth'
import {
  addClusterLabels,
  clusterKind,
  clusterRunsKubernetes,
  removeClusterLabels,
} from '@/methods/cluster'
import { useFeatures } from '@/methods/features'
import type { Label } from '@/methods/labels'
import ClusterMachines from '@/views/ClusterMachines/ClusterMachines.vue'
import ClusterStatus from '@/views/Clusters/ClusterStatus.vue'
import ItemLabels from '@/views/ItemLabels/ItemLabels.vue'

const {
  item,
  defaultOpen,
  searchQuery = '',
} = defineProps<{
  item: Resource<ClusterStatusSpec>
  defaultOpen?: boolean
  searchQuery?: string
}>()

defineEmits<{
  filterLabels: [Label]
}>()

const expanded = useSessionStorage(
  () => `cluster-expanded-${item.metadata.id}`,
  () => defaultOpen,
)

const {
  canDownloadKubeconfig,
  canDownloadTalosconfig,
  canAddClusterMachines,
  canRemoveClusterMachines,
  canManageClusterFeatures,
  canReadConfigPatches,
} = useClusterPermissions(computed(() => item.metadata.id))

const kind = computed(() => clusterKind(item))

const kubernetesEnabled = computed(() => clusterRunsKubernetes(item))

const locked = computed(() => item.metadata.annotations?.[ClusterLocked] !== undefined)

const regionId = useId()
const labelId = useId()

const clusterDestroyDialogOpen = ref(false)
const { data: features } = useFeatures()
</script>

<template>
  <CollapsibleRoot
    v-model:open="expanded"
    as="li"
    class="col-span-full grid grid-cols-subgrid overflow-hidden rounded border border-border-strong text-xs"
    :aria-labelledby="labelId"
  >
    <CollapsibleTrigger
      :aria-labelledby="labelId"
      class="group/collapsible-trigger col-span-full grid grid-cols-subgrid items-center bg-surface-chrome p-compact pl-tight text-left hover:bg-surface-raised"
    >
      <div class="flex min-w-0 items-center gap-tight">
        <TIcon
          class="size-5 shrink-0 rounded-md bg-surface-hover transition-transform duration-250 group-data-[state=open]/collapsible-trigger:rotate-180 hover:text-content-default"
          icon="drop-up"
          aria-hidden="true"
        />

        <RouterLink
          :id="labelId"
          :to="{ name: 'ClusterOverview', params: { cluster: item.metadata.id! } }"
          class="list-item-link truncate"
          @click.stop
        >
          <WordHighlighter
            :query="searchQuery"
            :text-to-highlight="item.metadata.id"
            split-by-space
            highlight-class="search-match"
          />
        </RouterLink>

        <span
          v-if="!kubernetesEnabled"
          class="shrink-0 rounded bg-surface-hover px-tight py-micro text-content-default"
        >
          host pool
        </span>

        <TIcon v-if="locked" class="size-3.5 shrink-0" icon="locked" aria-label="locked" />
      </div>

      <div data-testid="machine-count">
        {{ item.spec.machines?.healthy ?? 0 }}/{{ item.spec.machines?.total ?? 0 }}
      </div>

      <ClusterStatus :cluster="item" />

      <div class="flex items-center gap-snug text-content-muted">
        <Tooltip :description="`Talos version v${item.spec.talos_version}`">
          <span class="flex items-center gap-micro text-content-default">
            <TIcon class="size-3.5 shrink-0" icon="talos" />
            {{ item.spec.talos_version }}
          </span>
        </Tooltip>

        <Tooltip
          v-if="kubernetesEnabled"
          :description="`Kubernetes version v${item.spec.kubernetes_version}`"
        >
          <span class="flex items-center gap-micro text-content-default">
            <TIcon class="size-3.5 shrink-0" icon="kubernetes" />
            {{ item.spec.kubernetes_version }}
          </span>
        </Tooltip>
      </div>

      <div class="flex items-center justify-self-end">
        <Tooltip description="Open Cluster Dashboard" class="h-6">
          <IconButton
            icon="dashboard"
            aria-label="open dashboard"
            @click.stop="$router.push({ path: `/clusters/${item.metadata.id}` })"
          />
        </Tooltip>

        <TActionsBox aria-label="cluster actions">
          <TActionsBoxItem
            icon="nodes"
            :disabled="!canAddClusterMachines || locked"
            :disabled-reason="
              locked
                ? `${kind} scaling is disabled when the ${kind.toLowerCase()} is locked.`
                : `You do not have permission to scale this ${kind.toLowerCase()}.`
            "
            @select="$router.push({ name: 'ClusterScale', params: { cluster: item.metadata.id! } })"
          >
            Cluster Scaling
          </TActionsBoxItem>
          <TActionsBoxItem
            icon="settings"
            :disabled="!canReadConfigPatches"
            disabled-reason="You do not have permission to view config patches."
            @select="
              $router.push({
                name: 'ClusterConfigPatches',
                params: { cluster: item.metadata.id! },
              })
            "
          >
            Config Patches
          </TActionsBoxItem>
          <TActionsBoxItem
            icon="dashboard"
            @select="
              $router.push({ name: 'ClusterOverview', params: { cluster: item.metadata.id! } })
            "
          >
            Open Dashboard
          </TActionsBoxItem>
          <TActionsBoxItem
            v-if="kubernetesEnabled"
            icon="kube-config"
            :disabled="!canDownloadKubeconfig"
            disabled-reason="You do not have permission to download kubeconfig."
            @select="downloadKubeconfig(item.metadata.id!)"
          >
            Download
            <code>kubeconfig</code>
          </TActionsBoxItem>
          <TActionsBoxItem
            icon="talos-config"
            :disabled="!canDownloadTalosconfig"
            disabled-reason="You do not have permission to download talosconfig."
            @select="downloadTalosconfig(item.metadata.id, features?.spec.account?.name)"
          >
            Download
            <code>talosconfig</code>
          </TActionsBoxItem>
          <TActionsBoxItem
            icon="delete"
            danger
            :disabled="!canRemoveClusterMachines || locked"
            :disabled-reason="
              locked
                ? `${kind} deletion is disabled when the ${kind.toLowerCase()} is locked.`
                : `You do not have permission to destroy this ${kind.toLowerCase()}.`
            "
            aria-haspopup="dialog"
            @select="clusterDestroyDialogOpen = true"
          >
            Destroy Cluster
          </TActionsBoxItem>
        </TActionsBox>
      </div>
    </CollapsibleTrigger>

    <CollapsibleContent
      :id="regionId"
      as="section"
      :aria-labelledby="labelId"
      class="collapsible-content col-span-full grid grid-cols-subgrid"
    >
      <div
        class="col-span-full border-t border-border-strong bg-surface-chrome px-compact py-tight"
      >
        <ItemLabels
          :resource="item"
          :add-label-func="canManageClusterFeatures ? addClusterLabels : undefined"
          :remove-label-func="canManageClusterFeatures ? removeClusterLabels : undefined"
          @select-label="(label) => $emit('filterLabels', label)"
        />
      </div>

      <ClusterMachines :cluster-i-d="item.metadata.id!" :cluster-locked="locked" is-subgrid />
    </CollapsibleContent>

    <ClusterDestroy
      v-model:open="clusterDestroyDialogOpen"
      :cluster-id="item.metadata.id!"
      :kind="clusterKind(item)"
    />
  </CollapsibleRoot>
</template>

<style scoped>
.collapsible-content[data-state='closed'] {
  animation: slideUp 200ms ease-out;
}

@keyframes slideUp {
  from {
    height: var(--reka-collapsible-content-height);
  }
  to {
    height: 0;
  }
}
</style>
