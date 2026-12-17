<!--
Copyright (c) 2026 Sidero Labs, Inc.

Use of this software is governed by the Business Source License
included in the LICENSE file.
-->
<script setup lang="ts">
import { computed, ref } from 'vue'

import { Runtime } from '@/api/common/omni.pb'
import {
  type MachineSetNodeSpec,
  type MachineSpec,
  MachineStatusSpecPowerState,
} from '@/api/omni/specs/omni.pb'
import {
  DefaultNamespace,
  LabelIsManagedByStaticInfraProvider,
  MachineSetNodeType,
  MachineType,
} from '@/api/resources'
import TActionsBox from '@/components/ActionsBox/TActionsBox.vue'
import TActionsBoxItem from '@/components/ActionsBox/TActionsBoxItem.vue'
import TButton from '@/components/Button/TButton.vue'
import type { IconType } from '@/components/Icon/TIcon.vue'
import NodeRebootModal from '@/components/Modals/NodeRebootModal.vue'
import NodeRemoveCancelModal from '@/components/Modals/NodeRemoveCancelModal.vue'
import NodeRemoveModal from '@/components/Modals/NodeRemoveModal.vue'
import NodeShutdownModal from '@/components/Modals/NodeShutdownModal.vue'
import Tooltip from '@/components/Tooltip/Tooltip.vue'
import { useClusterPermissions } from '@/methods/auth'
import { useResourceWatch } from '@/methods/useResourceWatch'
import NodePowerOn from '@/views/Modals/NodePowerOn.vue'
import NodesBreadcrumbs from '@/views/Nodes/NodesBreadcrumbs.vue'

const { clusterId, machineId, powerState } = defineProps<{
  clusterId: string
  machineId: string
  /** The machine's power state, from its status; unknown while it loads. */
  powerState?: MachineStatusSpecPowerState
}>()

const powerOnModalOpen = ref(false)
const nodeShutdownModalOpen = ref(false)
const nodeRebootModalOpen = ref(false)
const nodeRemoveModalOpen = ref(false)
const nodeRemoveCancelModalOpen = ref(false)

const { data: machineSetNode, loading } = useResourceWatch<MachineSetNodeSpec>(() => ({
  resource: {
    type: MachineSetNodeType,
    id: machineId,
    namespace: DefaultNamespace,
  },
  runtime: Runtime.Omni,
}))

const { data: machine } = useResourceWatch<MachineSpec>(() => ({
  resource: {
    type: MachineType,
    id: machineId,
    namespace: DefaultNamespace,
  },
  runtime: Runtime.Omni,
}))

const isManagedByStaticInfraProvider = computed(
  () => machine.value?.metadata.labels?.[LabelIsManagedByStaticInfraProvider] !== undefined,
)

const { canRebootMachines, canRemoveMachines, canAddClusterMachines } = useClusterPermissions(
  computed(() => clusterId),
)

interface Action {
  label: string
  icon: IconType
  disabled: boolean
  disabledReason?: string
  danger?: boolean
  run(): void
}

// The machine's actions: buttons, or on a phone one menu. Only actions that could work show.
// Omni can only power on a machine a static infra provider manages, and while the power state
// is unknown every power action that could apply shows.
const isOn = computed(() => powerState === MachineStatusSpecPowerState.POWER_STATE_ON)
const isOff = computed(() => powerState === MachineStatusSpecPowerState.POWER_STATE_OFF)

const actions = computed(() =>
  (
    [
      !isOn.value &&
        isManagedByStaticInfraProvider.value && {
          label: 'Power on',
          icon: 'power',
          disabled: !canRebootMachines.value,
          disabledReason: 'You do not have permission to power on machines in this cluster.',
          run: () => (powerOnModalOpen.value = true),
        },
      !isOff.value && {
        label: 'Shut down',
        icon: 'power',
        disabled: !canRebootMachines.value,
        disabledReason: 'You do not have permission to shut down machines in this cluster.',
        run: () => (nodeShutdownModalOpen.value = true),
      },
      !isOff.value && {
        label: 'Reboot',
        icon: 'arrow-path-circle',
        disabled: !canRebootMachines.value,
        disabledReason: 'You do not have permission to reboot machines in this cluster.',
        run: () => (nodeRebootModalOpen.value = true),
      },
      machineSetNode.value
        ? {
            label: 'Remove',
            icon: 'delete',
            disabled: !canRemoveMachines.value,
            disabledReason: 'You do not have permission to remove machines from this cluster.',
            danger: true,
            run: () => (nodeRemoveModalOpen.value = true),
          }
        : !loading.value && {
            label: 'Cancel remove',
            icon: 'rollback',
            disabled: !canAddClusterMachines.value,
            disabledReason: 'You do not have permission to add machines to this cluster.',
            run: () => (nodeRemoveCancelModalOpen.value = true),
          },
    ] satisfies (Action | false)[]
  ).filter((action) => action !== false),
)
</script>

<template>
  <div class="flex items-start justify-between gap-tight sm:flex-wrap">
    <NodesBreadcrumbs class="min-w-0 max-sm:w-full" :cluster-id :machine-id>
      <template #actions>
        <TActionsBox
          v-if="actions.length"
          aria-label="Machine actions"
          class="mt-tight shrink-0 sm:hidden"
        >
          <TActionsBoxItem
            v-for="action in actions"
            :key="action.label"
            :icon="action.icon"
            :danger="action.danger"
            :disabled="action.disabled"
            :disabled-reason="action.disabledReason"
            @select="action.run"
          >
            {{ action.label }}
          </TActionsBoxItem>
        </TActionsBox>
      </template>
    </NodesBreadcrumbs>

    <div class="flex max-sm:hidden">
      <Tooltip
        v-for="action in actions"
        :key="action.label"
        :disabled="!action.disabled"
        :description="action.disabledReason"
      >
        <TButton
          class="header-button"
          :class="[
            action.danger &&
              'enabled:text-status-danger-text enabled:hover:text-status-danger-text enabled:active:text-status-danger-text',
          ]"
          :icon="action.icon"
          icon-position="left"
          variant="secondary"
          :disabled="action.disabled"
          @click="action.run"
        >
          {{ action.label }}
        </TButton>
      </Tooltip>
    </div>

    <NodePowerOn v-model:open="powerOnModalOpen" :cluster-id="clusterId" :machine-id="machineId" />

    <NodeShutdownModal
      v-model:open="nodeShutdownModalOpen"
      :cluster-id="clusterId"
      :machine-id="machineId"
    />

    <NodeRebootModal
      v-model:open="nodeRebootModalOpen"
      :cluster-id="clusterId"
      :machine-id="machineId"
    />

    <NodeRemoveModal
      v-model:open="nodeRemoveModalOpen"
      :cluster-id="clusterId"
      :machine-id="machineId"
      @on-remove="
        $router.push({
          name: 'ClusterOverview',
          params: { cluster: clusterId },
        })
      "
    />

    <NodeRemoveCancelModal v-model:open="nodeRemoveCancelModalOpen" :machine-id="machineId" />
  </div>
</template>

<style scoped>
@reference "../../index.css";

.header-button:first-child {
  border-radius: 4px 0 0 4px;
}

.header-button:not(:last-child) {
  border-right: none;
}

.header-button:last-child {
  border-radius: 0 4px 4px 0;
}

.header-button:not(:first-child):not(:last-child) {
  border-radius: 0;
}
</style>
