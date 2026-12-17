<!--
Copyright (c) 2026 Sidero Labs, Inc.

Use of this software is governed by the Business Source License
included in the LICENSE file.
-->
<script setup lang="ts">
import { useClipboard } from '@vueuse/core'
import * as semver from 'semver'
import { computed } from 'vue'
import { RouterLink } from 'vue-router'
import WordHighlighter from 'vue-word-highlighter'

import type { Resource } from '@/api/grpc'
import type { MachineStatusLinkSpec } from '@/api/omni/specs/ephemeral.pb'
import type { MachineOperationStatusSpec } from '@/api/omni/specs/omni.pb'
import {
  LabelCluster,
  MachineStatusLabelConnected,
  MachineStatusLabelDisconnected,
  MachineStatusLabelInstalled,
} from '@/api/resources'
import TActionsBox from '@/components/ActionsBox/TActionsBox.vue'
import TActionsBoxItem from '@/components/ActionsBox/TActionsBoxItem.vue'
import TCheckbox from '@/components/Checkbox/TCheckbox.vue'
import CopyButton from '@/components/CopyButton/CopyButton.vue'
import TIcon from '@/components/Icon/TIcon.vue'
import MachineStage from '@/components/Status/MachineStage.vue'
import StatusGlyph from '@/components/Status/StatusGlyph.vue'
import Tooltip from '@/components/Tooltip/Tooltip.vue'
import { useClusterPermissions, usePermissions } from '@/methods/auth'
import { getLabelFromID, type Label } from '@/methods/labels'
import { addMachineLabels, removeMachineLabels } from '@/methods/machine'
import { getMachineName } from '@/methods/node'
import { useDerivedMachineStage } from '@/methods/useDerivedMachineStage'
import ItemLabels from '@/views/ItemLabels/ItemLabels.vue'

const {
  machine,
  operation,
  showUUID,
  searchQuery = '',
} = defineProps<{
  machine: Resource<MachineStatusLinkSpec>
  operation?: MachineOperationStatusSpec
  panelOpen?: boolean
  showUUID?: boolean
  searchQuery?: string
}>()

defineEmits<{
  openPanel: []
  openMaintenanceUpdate: [machine: string]
  openMaintenanceInstall: [machine: string]
  openMaintenanceUpgrade: [machine: string]
  openMachineDelete: [machine: string, name: string, clusters: string[]]
  filterLabels: [Label]
}>()

const selected = defineModel<boolean>('selected')

const { copy } = useClipboard()

const {
  canAccessMaintenanceNodes,
  canManageMachineConfigPatches,
  canReadClusters,
  canReadMachineConfigPatches,
  canReadMachineLogs,
  canRemoveMachines,
} = usePermissions()

const { canManageKernelArgs } = useClusterPermissions(() => machine.metadata.labels?.[LabelCluster])

const machineName = computed(() => {
  return showUUID ? machine.metadata.id : getMachineName(machine)
})

const clusterName = computed(() => machine.spec.message_status?.cluster)

const { operationInProgress } = useDerivedMachineStage(
  () => machine.spec,
  () => operation,
)

const connectionLabel = computed(() => {
  const labels = machine.metadata.labels ?? {}

  if (MachineStatusLabelDisconnected in labels)
    return getLabelFromID(MachineStatusLabelDisconnected, '')
  if (MachineStatusLabelConnected in labels) return getLabelFromID(MachineStatusLabelConnected, '')

  return undefined
})

const canDoMaintenanceUpdate = computed(() => {
  if (machine.spec.message_status?.cluster) {
    return false
  }

  if (operationInProgress.value) {
    return false
  }

  // Agent-mode machines are rejected by both MaintenanceUpgrade and MaintenanceLifecycle on the
  // server, so don't expose a button that the server will refuse.
  if (machine.spec.message_status?.schematic?.in_agent_mode) {
    return false
  }

  return machine.metadata.labels?.[MachineStatusLabelInstalled] !== undefined
})

const maintenanceUpdateDescription = computed(() => {
  if (machine.spec.message_status?.cluster) {
    return 'Maintenance upgrade is not possible: machine is a part of a cluster'
  }

  if (operationInProgress.value) {
    return 'Maintenance upgrade is not possible: a Talos install or upgrade is already in progress on this machine'
  }

  if (machine.spec.message_status?.schematic?.in_agent_mode) {
    return 'Maintenance upgrade is not possible: machine is in agent mode'
  }

  if (!canDoMaintenanceUpdate.value) {
    return 'Maintenance upgrade is not possible: Talos is not installed'
  }

  return 'Change Talos version'
})

const canShowMaintenanceInstall = computed(() => {
  if (!canAccessMaintenanceNodes.value) {
    return false
  }

  if (machine.spec.message_status?.cluster) {
    return false
  }

  if (machine.metadata.labels?.[MachineStatusLabelInstalled] !== undefined) {
    return false
  }

  if (machine.spec.message_status?.schematic?.in_agent_mode) {
    return false
  }

  const version = semver.coerce(machine.spec.message_status?.talos_version)

  return version !== null && semver.gte(version, '1.13.0')
})

// `MaintenanceLifecycle(OPERATION_UPGRADE)` only exists in Talos >= 1.13
const canUseLifecycleUpgrade = computed(() => {
  const version = semver.coerce(machine.spec.message_status?.talos_version)

  return version !== null && semver.gte(version, '1.13.0')
})
</script>

<template>
  <div class="border-b-border-strong not-last-of-type:border-b">
    <div
      class="grid grid-cols-[auto_1fr] gap-micro border-l-4 px-tight py-compact"
      :class="panelOpen ? 'border-l-border-accent' : 'border-l-transparent'"
    >
      <TCheckbox v-model="selected" class="shrink-0 justify-self-center" />

      <div
        class="flex items-center gap-tight overflow-hidden text-xs text-content-default"
        :class="{ 'text-content-muted': machine.spec.tearing_down }"
      >
        <h2 class="list-item-link truncate">
          <RouterLink :to="{ name: 'MachineLogs', params: { machine: machine.metadata.id! } }">
            <WordHighlighter :query="searchQuery" split-by-space highlight-class="search-match">
              {{ machineName }}
            </WordHighlighter>
          </RouterLink>
        </h2>

        <Tooltip :description="showUUID ? 'Copy machine UUID' : 'Copy machine name'">
          <CopyButton :text="machineName" class="shrink-0" />
        </Tooltip>

        <MachineStage :machine :operation />

        <Tooltip
          v-if="machine.spec.maintenance_config_error"
          :description="machine.spec.maintenance_config_error.trim()"
        >
          <TIcon icon="x-circle" class="size-4 shrink-0 text-status-danger-default" />
        </Tooltip>

        <button
          v-if="connectionLabel"
          type="button"
          class="flex shrink-0 items-center gap-micro rounded-sm p-micro hover:bg-surface-hover"
          :class="
            connectionLabel.tone === 'danger' ? 'text-status-danger-text' : 'text-content-secondary'
          "
          @click.stop="$emit('filterLabels', connectionLabel)"
        >
          <StatusGlyph
            :glyph="connectionLabel.tone === 'danger' ? 'danger' : 'success'"
            class="shrink-0"
            :class="connectionLabel.tone !== 'danger' && 'text-status-success-default'"
            aria-hidden="true"
          />

          {{ connectionLabel.tone === 'danger' ? 'Disconnected' : 'Connected' }}
        </button>

        <div class="grow" />

        <Tooltip v-if="machine.spec.tearing_down" description="The machine is being destroyed">
          <TIcon icon="delete" class="h-4 w-4 text-status-danger-default" />
        </Tooltip>

        <div v-else class="flex items-center gap-micro">
          <RouterLink
            v-if="clusterName && canReadClusters"
            :to="{ name: 'ClusterOverview', params: { cluster: clusterName } }"
            class="flex items-center gap-tight rounded-md px-tight py-micro text-xs font-medium whitespace-nowrap text-content-secondary hover:bg-surface-hover hover:text-content-emphasis"
          >
            <span class="max-md:hidden">{{ clusterName }}</span>
            <TIcon icon="clusters" class="size-4" aria-hidden="true" />
          </RouterLink>

          <RouterLink
            v-if="canReadMachineLogs"
            :to="{ name: 'MachineLogs', params: { machine: machine.metadata.id! } }"
            class="flex items-center gap-tight rounded-md px-tight py-micro text-xs font-medium whitespace-nowrap text-content-secondary hover:bg-surface-hover hover:text-content-emphasis"
          >
            <span class="max-md:hidden">Logs</span>
            <TIcon icon="log" class="size-4" aria-hidden="true" />
          </RouterLink>

          <Tooltip v-if="canAccessMaintenanceNodes" :description="maintenanceUpdateDescription">
            <button
              :disabled="!canDoMaintenanceUpdate"
              class="flex items-center gap-tight rounded-md px-tight py-micro text-xs font-medium whitespace-nowrap text-content-secondary hover:not-disabled:bg-surface-hover hover:not-disabled:text-content-emphasis disabled:cursor-not-allowed disabled:text-content-disabled"
              @click="
                canUseLifecycleUpgrade
                  ? $emit('openMaintenanceUpgrade', machine.metadata.id!)
                  : $emit('openMaintenanceUpdate', machine.metadata.id!)
              "
            >
              <span class="max-md:hidden">Update Talos</span>
              <TIcon icon="upgrade" class="size-4" aria-hidden="true" />
            </button>
          </Tooltip>

          <TActionsBox>
            <TActionsBoxItem
              v-if="canShowMaintenanceInstall"
              icon="upgrade"
              :disabled="operationInProgress"
              disabled-reason="A maintenance operation is already in progress on this machine."
              @select="$emit('openMaintenanceInstall', machine.metadata.id!)"
            >
              Install Talos
            </TActionsBoxItem>

            <TActionsBoxItem
              icon="settings"
              :disabled="!canReadMachineConfigPatches"
              disabled-reason="You do not have permission to view machine config patches."
              @select="
                $router.push({
                  name: 'MachineConfigPatches',
                  params: { machine: machine.metadata.id! },
                })
              "
            >
              Config Patches
            </TActionsBoxItem>

            <TActionsBoxItem
              icon="settings"
              :disabled="!canManageKernelArgs"
              disabled-reason="You do not have permission to manage kernel arguments."
              @select="
                $router.push({
                  name: 'MachineKernelArgs',
                  params: {
                    machine: machine.metadata.id!,
                  },
                })
              "
            >
              Update Kernel Args
            </TActionsBoxItem>

            <TActionsBoxItem icon="copy" @select="copy(machine.metadata.id!)">
              Copy Machine ID
            </TActionsBoxItem>

            <TActionsBoxItem
              icon="delete"
              danger
              :disabled="!canRemoveMachines"
              disabled-reason="You do not have permission to delete machines."
              @select="
                $emit(
                  'openMachineDelete',
                  machine.metadata.id!,
                  getMachineName(machine),
                  clusterName ? [clusterName!] : [],
                )
              "
            >
              Delete Machine
            </TActionsBoxItem>
          </TActionsBox>
        </div>
      </div>

      <button
        class="mt-micro size-4 shrink-0 justify-self-center text-content-muted transition-colors hover:text-content-emphasis active:text-content-muted"
        aria-label="details"
        @click="$emit('openPanel')"
      >
        <TIcon icon="info" class="size-full" />
      </button>

      <ItemLabels
        :resource="machine"
        hide-connection
        :add-label-func="
          !canManageMachineConfigPatches || machine.spec.tearing_down ? undefined : addMachineLabels
        "
        :remove-label-func="canManageMachineConfigPatches ? removeMachineLabels : undefined"
        @select-label="(label) => $emit('filterLabels', label)"
      />
    </div>
  </div>
</template>
