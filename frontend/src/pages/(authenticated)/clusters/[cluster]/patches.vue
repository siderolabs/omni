<!--
Copyright (c) 2026 Sidero Labs, Inc.

Use of this software is governed by the Business Source License
included in the LICENSE file.
-->
<script setup lang="ts">
import { useRoute } from 'vue-router'

import PageContainer from '@/components/PageContainer/PageContainer.vue'
import PageHeader from '@/components/PageHeader.vue'
import { useClusterPermissions } from '@/methods/auth'
import { useTitle } from '@/methods/title'
import { useClusterKind } from '@/methods/useClusterKind'
import Patches from '@/views/Config/Patches.vue'

definePage({ name: 'ClusterConfigPatches' })

useTitle('Config Patches')

const route = useRoute()
const kind = useClusterKind(() => route.params.cluster)
const { canReadConfigPatches, canManageConfigPatches, loading } = useClusterPermissions(
  () => route.params.cluster,
)
</script>

<template>
  <PageContainer class="flex flex-col gap-tight overflow-y-auto">
    <div class="flex items-start">
      <PageHeader class="flex-1" :title="`${kind} ${$route.params.cluster} Config Patches`" />
    </div>
    <Patches
      v-if="!loading"
      :cluster-id="$route.params.cluster"
      :can-read="canReadConfigPatches"
      :can-manage="canManageConfigPatches"
      :patch-route="(patch) => ({ name: 'ClusterPatchEdit', params: { ...$route.params, patch } })"
    />
  </PageContainer>
</template>
