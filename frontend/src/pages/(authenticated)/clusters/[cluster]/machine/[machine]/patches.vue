<!--
Copyright (c) 2026 Sidero Labs, Inc.

Use of this software is governed by the Business Source License
included in the LICENSE file.
-->
<script setup lang="ts">
import { useRoute } from 'vue-router'

import PageContainer from '@/components/PageContainer/PageContainer.vue'
import { useClusterPermissions } from '@/methods/auth'
import { useTitle } from '@/methods/title'
import Patches from '@/views/Config/Patches.vue'

definePage({ name: 'NodePatches' })

useTitle('Config Patches')

const route = useRoute()
const { canManageConfigPatches } = useClusterPermissions(() => route.params.cluster)
</script>

<template>
  <PageContainer>
    <Patches
      :cluster-id="$route.params.cluster"
      :machine-id="$route.params.machine"
      :can-manage="canManageConfigPatches"
      :patch-route="
        (patch) => ({ name: 'ClusterMachinePatchEdit', params: { ...$route.params, patch } })
      "
    />
  </PageContainer>
</template>
