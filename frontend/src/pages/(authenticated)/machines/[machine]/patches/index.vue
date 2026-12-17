<!--
Copyright (c) 2026 Sidero Labs, Inc.

Use of this software is governed by the Business Source License
included in the LICENSE file.
-->
<script setup lang="ts">
import PageContainer from '@/components/PageContainer/PageContainer.vue'
import { usePermissions } from '@/methods/auth'
import { useTitle } from '@/methods/title'
import Patches from '@/views/Config/Patches.vue'

definePage({ name: 'MachineConfigPatches' })

useTitle('Config Patches')

const { canManageMachineConfigPatches } = usePermissions()
</script>

<template>
  <PageContainer>
    <Patches
      :machine-id="$route.params.machine"
      :can-manage="canManageMachineConfigPatches"
      :patch-route="(patch) => ({ name: 'MachinePatchEdit', params: { ...$route.params, patch } })"
    />
  </PageContainer>
</template>
