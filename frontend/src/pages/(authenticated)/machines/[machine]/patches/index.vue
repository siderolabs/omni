<!--
Copyright (c) 2026 Sidero Labs, Inc.

Use of this software is governed by the Business Source License
included in the LICENSE file.
-->
<script setup lang="ts">
import PageContainer from '@/components/PageContainer/PageContainer.vue'
import { useTitle } from '@/methods/title'
import Patches from '@/views/Config/Patches.vue'

definePage({ name: 'MachineConfigPatches' })

useTitle('Config Patches')
</script>

<template>
  <PageContainer>
    <Patches
      :machine-id="$route.params.machine"
      :patch-route="(patch) => ({ name: 'MachinePatchEdit', params: { ...$route.params, patch } })"
    />
  </PageContainer>
</template>
