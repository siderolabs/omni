<!--
Copyright (c) 2026 Sidero Labs, Inc.

Use of this software is governed by the Business Source License
included in the LICENSE file.
-->
<script setup lang="ts">
import { useClipboard } from '@vueuse/core'
import { computed, ref } from 'vue'
import { useRoute } from 'vue-router'

import { Runtime } from '@/api/common/omni.pb'
import type { ClusterUUID } from '@/api/omni/specs/omni.pb'
import { ClusterUUIDType, DefaultNamespace } from '@/api/resources'
import IconButton from '@/components/Button/IconButton.vue'
import TButton from '@/components/Button/TButton.vue'
import PageContainer from '@/components/PageContainer/PageContainer.vue'
import PageHeader from '@/components/PageHeader.vue'
import Tooltip from '@/components/Tooltip/Tooltip.vue'
import { setupBackupStatus } from '@/methods'
import { useClusterPermissions } from '@/methods/auth'
import { triggerEtcdBackup } from '@/methods/cluster'
import { useTitle } from '@/methods/title'
import { useResourceGet } from '@/methods/useResourceGet'
import { showError } from '@/notification'
import BackupsList from '@/views/Backups/BackupsList.vue'

definePage({ name: 'Backups' })

const { copy } = useClipboard()

const startingEtcdBackup = ref(false)
const route = useRoute()
const { status: backupStatus } = setupBackupStatus()
const { canManageClusterFeatures } = useClusterPermissions(() => route.params.cluster)

const { data } = useResourceGet<ClusterUUID>(() => ({
  runtime: Runtime.Omni,
  resource: {
    id: route.params.cluster,
    namespace: DefaultNamespace,
    type: ClusterUUIDType,
  },
}))

const clusterUUID = computed(() => data.value?.spec.uuid || 'loading...')

const backupDisabled = computed(
  () => !canManageClusterFeatures.value || startingEtcdBackup.value || !backupStatus.value.enabled,
)

const runEtcdBackup = async () => {
  startingEtcdBackup.value = true

  try {
    await triggerEtcdBackup(route.params.cluster as string)
  } catch (e) {
    showError('Failed to Trigger Manual Etcd Backup', e.message)
  }

  startingEtcdBackup.value = false
}

useTitle('Backups')
</script>

<template>
  <PageContainer class="flex flex-col">
    <div class="flex items-start gap-micro">
      <PageHeader title="Control Plane Backups" class="flex-1" />
      <div class="flex items-center gap-micro text-xs">
        Cluster UUID:
        <div>{{ clusterUUID }}</div>
        <IconButton icon="copy" @click="() => copy(clusterUUID)" />
        <Tooltip
          :disabled="!backupDisabled"
          :description="
            !canManageClusterFeatures
              ? 'You do not have permission to trigger etcd backups.'
              : !backupStatus.enabled
                ? 'Etcd backups are not enabled for this cluster.'
                : 'Starting etcd backup...'
          "
        >
          <TButton
            variant="highlighted"
            class="ml-tight"
            :disabled="backupDisabled"
            @click="runEtcdBackup"
          >
            Trigger Etcd Backup
          </TButton>
        </Tooltip>
      </div>
    </div>
    <BackupsList :cluster-id="$route.params.cluster" class="mb-base" />
  </PageContainer>
</template>
