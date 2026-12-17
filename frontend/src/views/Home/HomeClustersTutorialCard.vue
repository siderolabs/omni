<!--
Copyright (c) 2026 Sidero Labs, Inc.

Use of this software is governed by the Business Source License
included in the LICENSE file.
-->
<script setup lang="ts">
import { useLocalStorage } from '@vueuse/core'

import TButton from '@/components/Button/TButton.vue'
import Tooltip from '@/components/Tooltip/Tooltip.vue'
import { getDocsLink } from '@/methods'
import { usePermissions } from '@/methods/auth'

const isDismissed = useLocalStorage('_home_clusters_tutorial_dismissed', false)
const { canCreateClusters } = usePermissions()
</script>

<template>
  <section
    v-if="!isDismissed"
    class="space-y-compact rounded-lg border border-border-accent bg-surface-card p-base"
  >
    <header>
      <h2 class="text-sm font-medium text-content-emphasis">Getting Started: Clusters</h2>
    </header>

    <div class="space-y-compact text-xs font-medium">
      <p>
        Read
        <a
          class="link-primary"
          :href="getDocsLink('omni', '/reference/cluster-templates')"
          target="_blank"
          rel="noopener noreferrer"
        >
          Cluster Templates
        </a>
        usage reference.
      </p>

      <p>
        Read
        <a
          class="link-primary"
          :href="getDocsLink('omni', '/getting-started/create-a-cluster')"
          target="_blank"
          rel="noopener noreferrer"
        >
          Create a Cluster
        </a>
        documentation to learn about other options.
      </p>
    </div>

    <div class="flex items-center justify-end gap-tight">
      <TButton icon="close" icon-position="left" variant="secondary" @click="isDismissed = true">
        Dismiss
      </TButton>

      <Tooltip
        :disabled="canCreateClusters"
        description="You do not have permission to create clusters."
      >
        <TButton
          is="router-link"
          icon="plus"
          icon-position="left"
          :disabled="!canCreateClusters"
          :to="{ name: 'ClusterCreate' }"
          variant="highlighted"
        >
          Create Cluster
        </TButton>
      </Tooltip>
    </div>
  </section>
</template>
