<!--
Copyright (c) 2026 Sidero Labs, Inc.

Use of this software is governed by the Business Source License
included in the LICENSE file.
-->
<script setup lang="ts">
import { computed } from 'vue'
import { useRoute } from 'vue-router'

import { Runtime } from '@/api/common/omni.pb'
import type { MachineStatusSpec } from '@/api/omni/specs/omni.pb'
import { DefaultNamespace, LabelCluster, MachineStatusType } from '@/api/resources'
import PageContainer from '@/components/PageContainer/PageContainer.vue'
import { useClusterPermissions, usePermissions } from '@/methods/auth'
import { useTitle } from '@/methods/title'
import { useResourceWatch } from '@/methods/useResourceWatch'
import Patches from '@/views/Config/Patches.vue'

definePage({ name: 'MachineConfigPatches' })

useTitle('Config Patches')

const route = useRoute()

const {
  canReadMachines,
  canReadMachineConfigPatches,
  canManageMachineConfigPatches,
  loading: permissionsLoading,
} = usePermissions()

// The cluster machine patches of the machine are in the cluster the machine is in
const { data: machineStatus, loading: machineStatusLoading } = useResourceWatch<MachineStatusSpec>(
  () => ({
    skip: !canReadMachines.value,
    runtime: Runtime.Omni,
    resource: {
      type: MachineStatusType,
      namespace: DefaultNamespace,
      id: route.params.machine,
    },
  }),
)

const clusterId = computed(() => machineStatus.value?.metadata.labels?.[LabelCluster])

const { canReadConfigPatches, loading: clusterPermissionsLoading } =
  useClusterPermissions(clusterId)

const loading = computed(
  () =>
    permissionsLoading.value ||
    machineStatusLoading.value ||
    (!!clusterId.value && clusterPermissionsLoading.value),
)

// without the machine status the cluster is unknown, and the patches could be only a part of them
const canRead = computed(
  () =>
    canReadMachines.value &&
    canReadMachineConfigPatches.value &&
    (!clusterId.value || canReadConfigPatches.value),
)
</script>

<template>
  <PageContainer>
    <Patches
      v-if="!loading"
      :machine-id="$route.params.machine"
      :cluster-id="clusterId"
      :can-read="canRead"
      :can-manage="canManageMachineConfigPatches"
      :patch-route="(patch) => ({ name: 'MachinePatchEdit', params: { ...$route.params, patch } })"
    />
  </PageContainer>
</template>
