<!--
Copyright (c) 2026 Sidero Labs, Inc.

Use of this software is governed by the Business Source License
included in the LICENSE file.
-->
<script setup lang="ts">
import pluralize from 'pluralize'
import { AccordionContent, AccordionHeader, AccordionItem, AccordionTrigger } from 'reka-ui'
import { computed, ref, useId } from 'vue'

import { Runtime } from '@/api/common/omni.pb'
import type { Resource } from '@/api/grpc'
import type {
  ClusterMachineRequestStatusSpec,
  ClusterMachineStatusSpec,
  DryRunStatusSpec,
  MachineOperationStatusSpec,
  MachineSetNodeSpec,
  MachineSetStatusSpec,
} from '@/api/omni/specs/omni.pb'
import { MachineSetSpecMachineAllocationType } from '@/api/omni/specs/omni.pb'
import {
  ClusterMachineRequestStatusType,
  ClusterMachineStatusType,
  DefaultNamespace,
  DryRunStatusType,
  EphemeralNamespace,
  LabelCluster,
  LabelControlPlaneRole,
  LabelMachineRequestInUse,
  LabelMachineSet,
  MachineLocked,
  MachineOperationStatusType,
  MachineSetNodeType,
  MachineSetStatusType,
} from '@/api/resources'
import TActionsBox from '@/components/ActionsBox/TActionsBox.vue'
import TActionsBoxItem from '@/components/ActionsBox/TActionsBoxItem.vue'
import TButton from '@/components/Button/TButton.vue'
import TIcon from '@/components/Icon/TIcon.vue'
import Tooltip from '@/components/Tooltip/Tooltip.vue'
import { useClusterPermissions, usePermissions } from '@/methods/auth'
import {
  autoscalingRange,
  controlPlaneMachineSetId,
  defaultWorkersMachineSetId,
  machineSetTitle,
} from '@/methods/machineset'
import { useResourceWatch } from '@/methods/useResourceWatch'
import MachineSetDestroyModal from '@/views/ClusterMachines/components/MachineSetDestroyModal.vue'
import ScaleMachinesModal from '@/views/ClusterMachines/ScaleMachinesModal.vue'

import ClusterMachine from './ClusterMachine.vue'
import MachineRequest from './MachineRequest.vue'
import MachineSetPhase from './MachineSetPhase.vue'

const showMachinesCount = ref<number | undefined>(25)

const { machineSetId, clusterLocked } = defineProps<{
  machineSetId: string
  nodesWithDiagnostics: Set<string>
  clusterLocked?: boolean
  isSubgrid?: boolean
}>()

const { data: machineSet } = useResourceWatch<MachineSetStatusSpec>(() => ({
  resource: {
    namespace: DefaultNamespace,
    type: MachineSetStatusType,
    id: machineSetId,
  },
  runtime: Runtime.Omni,
}))

const clusterID = computed(() => machineSet.value?.metadata.labels?.[LabelCluster])
const scaleMachinesModalOpen = ref(false)
const machineSetDestroyModalOpen = ref(false)

const hiddenMachinesCount = computed(() => {
  if (showMachinesCount.value === undefined) {
    return 0
  }

  return Math.max(0, (machineSet.value?.spec.machines?.total || 0) - showMachinesCount.value)
})

const { data: machines } = useResourceWatch<ClusterMachineStatusSpec>(() => ({
  skip: !clusterID.value,
  resource: {
    namespace: DefaultNamespace,
    type: ClusterMachineStatusType,
  },
  runtime: Runtime.Omni,
  selectors: [`${LabelCluster}=${clusterID.value}`, `${LabelMachineSet}=${machineSetId}`],
  limit: showMachinesCount.value,
}))

const { data: operationStatuses } = useResourceWatch<MachineOperationStatusSpec>(() => ({
  skip: !clusterID.value,
  resource: {
    namespace: EphemeralNamespace,
    type: MachineOperationStatusType,
  },
  runtime: Runtime.Omni,
  selectors: [`${LabelCluster}=${clusterID.value}`, `${LabelMachineSet}=${machineSetId}`],
}))

const operations = computed(
  () => new Map(operationStatuses.value.map((s) => [s.metadata.id!, s.spec])),
)

const { data: dryRunStatuses } = useResourceWatch<DryRunStatusSpec>(() => ({
  skip: !clusterID.value,
  resource: {
    namespace: DefaultNamespace,
    type: DryRunStatusType,
  },
  runtime: Runtime.Omni,
  selectors: [`${LabelCluster}=${clusterID.value}`, `${LabelMachineSet}=${machineSetId}`],
}))

const dryRuns = computed(() => new Map(dryRunStatuses.value.map((s) => [s.metadata.id!, s.spec])))

// the machine status reports the cluster lock as a machine lock, the node has only the machine's own
const { data: machineSetNodes } = useResourceWatch<MachineSetNodeSpec>(() => ({
  skip:
    !clusterID.value ||
    !clusterLocked ||
    machineSet.value?.metadata.labels?.[LabelControlPlaneRole] !== undefined,
  resource: {
    namespace: DefaultNamespace,
    type: MachineSetNodeType,
  },
  runtime: Runtime.Omni,
  selectors: [`${LabelCluster}=${clusterID.value}`, `${LabelMachineSet}=${machineSetId}`],
}))

const machinesLockedOnTheirOwn = computed(
  () =>
    new Set(
      machineSetNodes.value
        .filter((n) => n.metadata.annotations?.[MachineLocked] !== undefined)
        .map((n) => n.metadata.id!),
    ),
)

const { data: requests } = useResourceWatch<ClusterMachineRequestStatusSpec>(() => ({
  skip: !clusterID.value || !isMachineSetScalable(machineSet.value),
  resource: {
    namespace: DefaultNamespace,
    type: ClusterMachineRequestStatusType,
  },
  selectors: [
    `${LabelCluster}=${clusterID.value}`,
    `${LabelMachineSet}=${machineSetId}`,
    `!${LabelMachineRequestInUse}`,
  ],
  runtime: Runtime.Omni,
  limit: showMachinesCount.value,
}))

const { canManageMachineConfigPatches } = usePermissions()
const { canManageClusterFeatures, canRemoveClusterMachines } = useClusterPermissions(clusterID)

const isLastControlPlaneMachine = computed(
  () =>
    machineSet.value?.metadata.labels?.[LabelControlPlaneRole] !== undefined &&
    machines.value.length <= 1,
)

const isDeleteProtectedMachineSet = computed(() => {
  const deleteProtected = new Set<string>([
    controlPlaneMachineSetId(clusterID.value ?? ''),
    defaultWorkersMachineSetId(clusterID.value ?? ''),
  ])

  return deleteProtected.has(machineSetId)
})

const requestedMachines = computed(() => {
  if (
    machineSet.value?.spec.machine_allocation?.allocation_type ===
    MachineSetSpecMachineAllocationType.Unlimited
  ) {
    return '∞'
  }

  return machineSet.value?.spec?.machines?.requested || 0
})

const isAutoscaled = computed(
  () =>
    machineSet.value?.spec.machine_allocation?.allocation_type ===
    MachineSetSpecMachineAllocationType.Auto,
)

const machineClassMachineCount = computed(() => {
  if (isAutoscaled.value) {
    return `Autoscaled: ${autoscalingRange(machineSet.value?.spec.machine_allocation?.autoscaling)}`
  }

  if (
    machineSet.value?.spec.machine_allocation?.allocation_type ===
    MachineSetSpecMachineAllocationType.Unlimited
  ) {
    return 'All Machines'
  }

  return pluralize('Machine', machineSet.value?.spec.machine_allocation?.machine_count ?? 0, true)
})

const sectionHeadingId = useId()

function isMachineSetScalable(
  machineSet?: Resource<MachineSetStatusSpec>,
): machineSet is Resource<
  MachineSetStatusSpec & Required<Pick<MachineSetStatusSpec, 'machine_allocation'>>
> {
  return !!machineSet?.spec.machine_allocation
}
</script>

<template>
  <AccordionItem
    v-if="machines.length > 0 || requests.length > 0"
    as="section"
    :value="machineSetId"
    class="grid border-t-8 border-border-default text-content-emphasis"
    :class="
      isSubgrid ? 'col-span-full grid-cols-subgrid' : 'grid-cols-[repeat(4,1fr)_--spacing(24)]'
    "
    :aria-labelledby="sectionHeadingId"
    v-bind="$attrs"
  >
    <AccordionHeader
      class="col-span-full grid grid-cols-subgrid items-center p-tight pr-compact text-xs"
    >
      <AccordionTrigger
        :id="sectionHeadingId"
        class="group/accordion flex shrink-0 items-stretch gap-px truncate text-left"
      >
        <div class="flex shrink-0 items-center rounded-l bg-surface-hover px-micro">
          <TIcon
            class="size-5 transition-transform duration-250 group-data-[state=open]/accordion:rotate-180"
            icon="drop-up"
            aria-hidden="true"
          />
        </div>

        <div
          class="flex min-w-0 items-center gap-micro rounded-r bg-surface-hover px-tight py-tight"
        >
          <TIcon icon="server-stack" class="size-4 shrink-0" aria-hidden="true" />
          <span class="grow truncate">
            {{ machineSetTitle(clusterID, machineSetId) }}
          </span>
        </div>
      </AccordionTrigger>

      <span class="inline-flex items-center">
        {{ machineSet?.spec.machines?.healthy || 0 }}/
        <span
          :class="{ 'relative top-[-0.1em]': requestedMachines === '∞' }"
          aria-label="unlimited"
        >
          {{ requestedMachines }}
        </span>
      </span>

      <MachineSetPhase
        v-if="machineSet"
        :item="machineSet"
        :class="{ 'col-span-2': !isMachineSetScalable(machineSet) }"
      />

      <Tooltip
        v-if="isMachineSetScalable(machineSet)"
        :disabled="canManageClusterFeatures && !isAutoscaled"
        :description="
          isAutoscaled
            ? 'This machine set is scaled by the cluster autoscaler.'
            : 'You do not have permission to update cluster configuration.'
        "
      >
        <TButton
          size="sm"
          class="max-w-full justify-self-start overflow-hidden text-xs"
          variant="primary"
          icon="edit"
          :disabled="!canManageClusterFeatures || isAutoscaled"
          @click="scaleMachinesModalOpen = true"
        >
          Machine Class: {{ machineSet.spec.machine_allocation.name }} ({{
            machineClassMachineCount
          }})
        </TButton>
      </Tooltip>

      <div class="flex items-center justify-end">
        <TActionsBox v-if="machineSet && !isDeleteProtectedMachineSet">
          <TActionsBoxItem
            icon="delete"
            danger
            :disabled="!canRemoveClusterMachines"
            disabled-reason="You do not have permission to destroy machine sets."
            @select="machineSetDestroyModalOpen = true"
          >
            Destroy Machine Set
          </TActionsBoxItem>
        </TActionsBox>
      </div>
    </AccordionHeader>

    <AccordionContent
      class="accordion-content col-span-full grid grid-cols-subgrid overflow-hidden"
    >
      <ClusterMachine
        v-for="machine in machines"
        :id="machine.metadata.id"
        :key="machine.metadata.id"
        class="border-t border-border-default last-of-type:rounded-b-md"
        :has-diagnostic-info="nodesWithDiagnostics?.has(machine.metadata.id!)"
        :machine="machine"
        :operation="operations.get(machine.metadata.id!)"
        :dry-run="dryRuns.get(machine.metadata.id!)"
        :cluster-locked
        :locked-on-its-own="machinesLockedOnTheirOwn.has(machine.metadata.id!)"
        :remove-disabled="isLastControlPlaneMachine"
      />

      <MachineRequest
        v-for="request in requests"
        :key="request.metadata.id"
        class="border-t border-border-default last-of-type:rounded-b-md"
        :request-status="request"
        :can-destroy="canManageMachineConfigPatches"
      />

      <div
        v-if="hiddenMachinesCount > 0"
        class="col-span-full flex items-center gap-micro border-t border-border-default p-compact pl-section text-xs"
      >
        {{ pluralize('machine', hiddenMachinesCount, true) }} are hidden
        <TButton variant="subtle" size="xs" @click="showMachinesCount = undefined">
          <span class="text-xs">Show all...</span>
        </TButton>
      </div>
    </AccordionContent>
  </AccordionItem>

  <ScaleMachinesModal
    v-if="isMachineSetScalable(machineSet) && !isAutoscaled"
    v-model:open="scaleMachinesModalOpen"
    :machine-set="machineSet"
  />

  <MachineSetDestroyModal
    v-if="clusterID && machineSet?.metadata.id"
    v-model:open="machineSetDestroyModalOpen"
    :cluster-id="clusterID"
    :machine-set-id="machineSet.metadata.id"
  />
</template>

<style scoped>
.accordion-content[data-state='open'] {
  animation: slideDown 200ms ease-out;
}

.accordion-content[data-state='closed'] {
  animation: slideUp 200ms ease-out;
}

@keyframes slideDown {
  from {
    height: 0;
  }
  to {
    height: var(--reka-accordion-content-height);
  }
}

@keyframes slideUp {
  from {
    height: var(--reka-accordion-content-height);
  }
  to {
    height: 0;
  }
}
</style>
