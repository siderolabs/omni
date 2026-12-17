<!--
Copyright (c) 2026 Sidero Labs, Inc.

Use of this software is governed by the Business Source License
included in the LICENSE file.
-->
<script setup lang="ts">
import { computedAsync, useIntervalFn, useNow } from '@vueuse/core'
import type { NodeSpec as V1NodeSpec, NodeStatus as V1NodeStatus } from 'kubernetes-types/core/v1'
import { computed, useId } from 'vue'
import { useRoute } from 'vue-router'

import { Runtime } from '@/api/common/omni.pb'
import { Code } from '@/api/google/rpc/code.pb'
import type { Resource } from '@/api/grpc'
import type { MachineStatusLinkSpec } from '@/api/omni/specs/ephemeral.pb'
import type { ClusterMachineStatusSpec, MachineOperationStatusSpec } from '@/api/omni/specs/omni.pb'
import { ConfigApplyStatus } from '@/api/omni/specs/omni.pb'
import { withAbortController, withContext, withRuntime } from '@/api/options'
import {
  EphemeralNamespace,
  kubernetes,
  LabelCluster,
  MachineOperationStatusType,
  MachineStatusLinkType,
  MetricsNamespace,
  TalosAddressRoutedNoK8s,
  TalosK8sNamespace,
  TalosMachineStatusID,
  TalosMachineStatusType,
  TalosNetworkNamespace,
  TalosNodeAddressType,
  TalosNodenameID,
  TalosNodenameType,
  TalosRuntimeNamespace,
} from '@/api/resources'
import type { NodenameSpec } from '@/api/talos/k8s.pb'
import { MachineService } from '@/api/talos/machine/machine.pb'
import type { NodeAddressSpec } from '@/api/talos/network.pb'
import type { MachineStatusSpec } from '@/api/talos/runtime.pb'
import TGroupAnimation from '@/components/Animation/TGroupAnimation.vue'
import CopyButton from '@/components/CopyButton/CopyButton.vue'
import TIcon from '@/components/Icon/TIcon.vue'
import TListItem from '@/components/List/TListItem.vue'
import PageContainer from '@/components/PageContainer/PageContainer.vue'
import StatusGlyph from '@/components/Status/StatusGlyph.vue'
import type { StatusAppearance } from '@/components/Status/StatusPill.vue'
import TStatus from '@/components/Status/TStatus.vue'
import Tag from '@/components/Tag/Tag.vue'
import Tooltip from '@/components/Tooltip/Tooltip.vue'
import { TCommonStatuses } from '@/constants'
import { formatMemory, formatProcessors } from '@/lib/hardware'
import { getStatus } from '@/methods'
import { usePermissions } from '@/methods/auth'
import { addMachineLabels, removeMachineLabels } from '@/methods/machine'
import { clusterMachineShowsOperation, machineOperationProgress } from '@/methods/machineOperation'
import { formatFullDateTime, formatSince } from '@/methods/time'
import { useTitle } from '@/methods/title'
import { supportsMaintenanceEvents, useMachineServices } from '@/methods/useMachineServices'
import { useResourceWatch } from '@/methods/useResourceWatch'
import ClusterMachinePhase from '@/views/ClusterMachines/ClusterMachinePhase.vue'
import { containersRoute } from '@/views/Containers/lib/containerRoutes'
import { healthAppearance, healthName } from '@/views/Containers/lib/containerStatus'
import { containerSummary } from '@/views/Containers/lib/containerSummary'
import { injectMachineContainers } from '@/views/Containers/lib/machineContainers'
import ItemLabels from '@/views/ItemLabels/ItemLabels.vue'
import NodeConditions from '@/views/Nodes/components/NodeConditions.vue'
import NodeDiagnosticWarnings from '@/views/Nodes/NodeDiagnosticWarnings.vue'
import NodeServiceEvents from '@/views/Nodes/NodeServiceEvents.vue'
import { injectMachineVirtualMachines } from '@/views/VirtualMachines/lib/machineVirtualMachines'
import { virtualMachinesRoute } from '@/views/VirtualMachines/lib/virtualMachineRoutes'
import { stateAppearance, stateName } from '@/views/VirtualMachines/lib/virtualMachineStatus'
import { virtualMachineSummary } from '@/views/VirtualMachines/lib/virtualMachineSummary'

definePage({ name: 'NodeOverview' })

const { clusterMachine } = defineProps<{
  clusterMachine: Resource<ClusterMachineStatusSpec>
}>()

const route = useRoute()
const { canManageMachineConfigPatches } = usePermissions()

// The machine page watches its containers for the Containers tab; the card sums them up
const { data: containers } = injectMachineContainers()
const containerHealths = computed(() => containerSummary(containers.value))

// A zero count's glyph: uncoloured, and still, as nothing is working
const zeroAppearance = ({ glyph }: StatusAppearance) => ({
  glyph: glyph === 'working' ? 'waiting' : glyph,
})

// And its virtual machines, likewise
const { data: virtualMachines, overrides } = injectMachineVirtualMachines()
const virtualMachineStates = computed(() =>
  virtualMachineSummary(virtualMachines.value, overrides.value),
)

const context = computed(() => ({
  cluster: route.params.cluster,
  node: route.params.machine,
}))

const configApplyStatusToConfigApplyStatusName = (status?: ConfigApplyStatus): string => {
  switch (status) {
    case ConfigApplyStatus.APPLIED:
      return 'Applied'
    case ConfigApplyStatus.FAILED:
      return 'Failed'
    case ConfigApplyStatus.PENDING:
      return 'Pending'
    default:
      return 'Unknown'
  }
}

// the JSON omits the zero value, so an unset flag means the machine doesn't run Kubernetes
const runsKubernetes = computed(() => !!clusterMachine.spec.kubernetes_enabled)

// the Kubernetes card and the node info in the Talos card come from the Kubernetes node
const { data: nodename } = useResourceWatch<NodenameSpec>(() => ({
  skip: !runsKubernetes.value,
  runtime: Runtime.Talos,
  resource: {
    id: TalosNodenameID,
    type: TalosNodenameType,
    namespace: TalosK8sNamespace,
  },
  context: context.value,
}))

const { data: node } = useResourceWatch<V1NodeSpec, V1NodeStatus>(() => {
  const id = nodename.value?.spec.nodename

  return {
    skip: !id || !runsKubernetes.value,
    runtime: Runtime.Kubernetes,
    resource: {
      id: id!,
      type: kubernetes.node,
    },
    context: context.value,
  }
})

const { data: nodeaddress } = useResourceWatch<NodeAddressSpec>(() => ({
  runtime: Runtime.Talos,
  resource: {
    id: TalosAddressRoutedNoK8s,
    type: TalosNodeAddressType,
    namespace: TalosNetworkNamespace,
  },
  context: context.value,
}))

const { data: talosMachineStatus } = useResourceWatch<MachineStatusSpec>(() => ({
  runtime: Runtime.Talos,
  resource: {
    id: TalosMachineStatusID,
    type: TalosMachineStatusType,
    namespace: TalosRuntimeNamespace,
  },
  context: context.value,
}))

// Uptime, as talosctl dashboard shows it: the time since the kernel's boot time from SystemStat.
// The boot time only moves on a reboot, which also moves the Talos machine stage, so refetch on that.
const systemStat = computedAsync(async (onCancel) => {
  void talosMachineStatus.value?.spec.stage

  const abortController = new AbortController()
  onCancel(() => abortController.abort())

  try {
    const { messages: [stat] = [] } = await MachineService.SystemStat(
      {},
      withRuntime(Runtime.Talos),
      withContext(context.value),
      withAbortController(abortController),
    )

    return stat
  } catch {
    return undefined
  }
})

const bootTime = computed(() => systemStat.value?.boot_time)
const now = useNow({ scheduler: (cb) => useIntervalFn(cb, 1000) })

const { data: machineStatus } = useResourceWatch<MachineStatusLinkSpec>(() => ({
  runtime: Runtime.Omni,
  resource: {
    id: route.params.machine,
    type: MachineStatusLinkType,
    namespace: MetricsNamespace,
  },
}))

const { data: operationStatuses } = useResourceWatch<MachineOperationStatusSpec>(() => ({
  runtime: Runtime.Omni,
  resource: {
    type: MachineOperationStatusType,
    namespace: EphemeralNamespace,
  },
  selectors: [`${LabelCluster}=${route.params.cluster}`],
}))

const operation = computed(
  () => operationStatuses.value.find((s) => s.metadata.id === route.params.machine)?.spec,
)

const progress = computed(() =>
  clusterMachineShowsOperation(clusterMachine.spec.stage)
    ? machineOperationProgress(operation.value)
    : '',
)

const supportsEvents = computed(
  () =>
    !!machineStatus.value?.spec.message_status?.talos_version &&
    supportsMaintenanceEvents(
      machineStatus.value.spec.message_status.maintenance ?? false,
      machineStatus.value.spec.message_status.talos_version,
    ),
)

const {
  data: services,
  err: servicesErr,
  errCode: servicesErrCode,
} = useMachineServices(context, supportsEvents)

const roles = computed(() =>
  Object.keys(node.value?.metadata.labels ?? {})
    .filter((label) => label.includes('node-role.kubernetes.io/'))
    .map((label) => label.split('/')[1]),
)

const status = computed(() => getStatus(node.value!))

// the same as the OS image the kubelet reports
const talosOS = computed(() => {
  const version = machineStatus.value?.spec.message_status?.talos_version

  return version ? `Talos (${version})` : undefined
})

const getCPUInfo = () =>
  formatProcessors(machineStatus.value?.spec.message_status?.hardware).join('; ') || 'Not Detected'

const getMemInfo = () =>
  formatMemory(machineStatus.value?.spec.message_status?.hardware) || 'Not Detected'

const getSecureBootStatus = () => {
  const securityState = machineStatus?.value?.spec.message_status?.security_state
  if (!securityState) {
    return TCommonStatuses.UNKNOWN
  }

  if (securityState.secure_boot) {
    return TCommonStatuses.ENABLED
  }

  return TCommonStatuses.DISABLED
}

const servicesSectionHeadingId = useId()

useTitle('Overview')
</script>

<template>
  <PageContainer class="flex w-full flex-col gap-base">
    <!-- The machine on the first row, its workloads on the second at half width each -->
    <ul class="grid grid-cols-1 gap-base lg:grid-cols-2 xl:grid-cols-6">
      <li v-if="runsKubernetes" class="overview-data-item">
        <h4 class="overview-data-heading">Kubernetes</h4>
        <div class="overview-data-row">
          <p class="overview-data-name">Hostname</p>
          <p class="overview-data">{{ nodename?.spec?.nodename }}</p>
        </div>
        <div class="overview-data-row">
          <p class="overview-data-name">Kubelet Version</p>
          <p class="overview-data">
            {{ node?.status?.nodeInfo?.kubeletVersion }}
          </p>
        </div>
        <div class="overview-data-row">
          <p class="overview-data-name">OS</p>
          <p class="overview-data">
            {{ node?.status?.nodeInfo?.operatingSystem }}
          </p>
        </div>
        <div class="overview-data-row">
          <p class="overview-data-name">Roles</p>
          <div class="flex">
            <Tag v-for="role in roles" :key="role" class="not-last-of-type:mr-tight">
              {{ role }}
            </Tag>
          </div>
        </div>
        <div class="overview-data-row">
          <p class="overview-data-name">Kubernetes Node Status</p>
          <div class="overview-data">
            <TStatus :title="status" />
          </div>
        </div>
      </li>
      <li class="overview-data-item" :class="{ 'overview-half': !runsKubernetes }">
        <h4 class="overview-data-heading">Talos</h4>
        <div class="overview-data-row">
          <p class="overview-data-name">Addresses</p>
          <p class="overview-data">{{ nodeaddress?.spec.addresses?.join(', ') }}</p>
        </div>
        <!-- Omni reports these for every machine -->
        <div class="overview-data-row">
          <p class="overview-data-name">OS</p>
          <p class="overview-data">{{ talosOS }}</p>
        </div>
        <div class="overview-data-row">
          <p class="overview-data-name">Architecture</p>
          <p class="overview-data">
            {{ machineStatus?.spec.message_status?.hardware?.arch }}
          </p>
        </div>
        <!-- only the Kubernetes node reports these -->
        <template v-if="runsKubernetes">
          <div class="overview-data-row">
            <p class="overview-data-name">Kernel Version</p>
            <p class="overview-data">
              {{ node?.status?.nodeInfo?.kernelVersion }}
            </p>
          </div>
          <div class="overview-data-row">
            <p class="overview-data-name">Container Runtime Version</p>
            <p class="overview-data">
              {{ node?.status?.nodeInfo?.containerRuntimeVersion }}
            </p>
          </div>
        </template>
        <div class="overview-data-row">
          <p class="overview-data-name">Config Status</p>
          <TStatus
            :title="
              configApplyStatusToConfigApplyStatusName(clusterMachine.spec.config_apply_status)
            "
          />
        </div>
      </li>
      <li class="overview-data-item" :class="{ 'overview-half': !runsKubernetes }">
        <h4 class="overview-data-heading">Machine Status</h4>
        <div class="overview-data-row">
          <p class="overview-data-name">Stage</p>
          <ClusterMachinePhase :machine="clusterMachine" :operation class="text-xs" />
        </div>
        <div v-if="progress" class="overview-data-row items-start!">
          <p class="overview-data-name">Progress</p>
          <Tooltip placement="bottom-end" :offset-skid="0">
            <p
              class="line-clamp-2 min-h-[2lh] min-w-0 flex-1 font-mono text-xs wrap-anywhere text-content-default"
              data-testid="cluster-machine-progress"
            >
              {{ progress }}
            </p>

            <template #description>
              <p class="max-w-md font-mono wrap-anywhere">{{ progress }}</p>
            </template>
          </Tooltip>
          <CopyButton :text="progress" />
        </div>
        <div v-if="talosMachineStatus" class="overview-data-row">
          <p class="overview-data-name">Unmet Conditions</p>
          <NodeConditions
            v-if="talosMachineStatus.spec.status?.unmetConditions?.length"
            :conditions="talosMachineStatus.spec.status.unmetConditions"
          />
          <div v-else class="flex items-center gap-micro text-xs text-status-success-text">
            <TIcon icon="check-circle" class="size-4" />
            None
          </div>
        </div>
        <div class="overview-data-row">
          <p class="overview-data-name">Uptime</p>
          <p
            class="overview-data"
            :title="bootTime ? `Booted ${formatFullDateTime(bootTime)}` : undefined"
          >
            {{ bootTime ? formatSince(bootTime, now) : 'Unknown' }}
          </p>
        </div>
        <template v-if="machineStatus">
          <div class="overview-data-row">
            <p class="overview-data-name">Last Active</p>
            <p class="overview-data">
              {{ formatFullDateTime(machineStatus.spec.siderolink_counter?.last_alive) }}
            </p>
          </div>
          <div class="overview-data-row">
            <p class="overview-data-name">Secure Boot</p>
            <p class="overview-data">
              <TStatus :title="getSecureBootStatus()" />
            </p>
          </div>
          <div class="overview-data-row">
            <p class="overview-data-name">CPU</p>
            <p class="overview-data">
              {{ getCPUInfo() }}
            </p>
          </div>
          <div class="overview-data-row">
            <p class="overview-data-name">Memory</p>
            <p class="overview-data">
              {{ getMemInfo() }}
            </p>
          </div>
        </template>
      </li>
      <li v-if="containers.length" class="overview-data-item overview-half">
        <div class="overview-data-heading flex items-center justify-between gap-tight">
          <h4>Containers</h4>
          <RouterLink
            :to="containersRoute(route.params.cluster, route.params.machine)"
            class="text-sm font-medium whitespace-nowrap text-content-default hover:text-accent-text hover:underline"
          >
            View all {{ containers.length }}
          </RouterLink>
        </div>

        <!-- A zero is muted, its glyph uncoloured -->
        <div
          v-for="{ health, count, waiting } in containerHealths"
          :key="health"
          class="overview-data-row"
        >
          <p class="overview-data-name flex shrink-0 items-center gap-micro">
            <StatusGlyph
              v-bind="count ? healthAppearance(health) : zeroAppearance(healthAppearance(health))"
              aria-hidden="true"
            />
            {{ healthName(health) }}
          </p>

          <!-- Held back by an unmet gate: the first inline, all on hover -->
          <Tooltip v-if="waiting.length" placement="bottom-start" :offset-skid="0">
            <RouterLink
              :to="
                containersRoute(
                  route.params.cluster,
                  route.params.machine,
                  health ? { filter: health } : undefined,
                )
              "
              class="min-w-0 flex-1 truncate text-xs text-content-secondary hover:underline"
            >
              <span class="font-mono text-content-default">{{ waiting[0].id }}</span>
              waiting for
              <span class="font-mono text-content-default">{{ waiting[0].gate }}</span>
              <template v-if="waiting.length > 1">+{{ waiting.length - 1 }}</template>
            </RouterLink>

            <template #description>
              <ul class="flex flex-col gap-micro">
                <li v-for="{ id, gate, more } in waiting" :key="id">
                  <span class="font-mono">{{ id }}</span>
                  is waiting for
                  <span class="font-mono">{{ gate }}</span>
                  <template v-if="more">and {{ more }} more</template>
                </li>
              </ul>
            </template>
          </Tooltip>

          <p
            class="shrink-0 text-xs tabular-nums"
            :class="count ? 'text-content-emphasis' : 'text-content-muted'"
          >
            {{ count }}
          </p>
        </div>
      </li>
      <li v-if="virtualMachines.length" class="overview-data-item overview-half">
        <div class="overview-data-heading flex items-center justify-between gap-tight">
          <h4>Virtual Machines</h4>
          <RouterLink
            :to="virtualMachinesRoute(route.params.cluster, route.params.machine)"
            class="text-sm font-medium whitespace-nowrap text-content-default hover:text-accent-text hover:underline"
          >
            View all {{ virtualMachines.length }}
          </RouterLink>
        </div>

        <!-- A zero is muted, its glyph uncoloured -->
        <div
          v-for="{ state, count, overridden } in virtualMachineStates"
          :key="state"
          class="overview-data-row"
        >
          <p class="overview-data-name flex shrink-0 items-center gap-micro">
            <StatusGlyph
              v-bind="count ? stateAppearance(state) : zeroAppearance(stateAppearance(state))"
              aria-hidden="true"
            />
            {{ stateName(state) }}
          </p>

          <!-- Started or stopped by hand: the first inline, all on hover -->
          <Tooltip v-if="overridden.length" placement="bottom-start" :offset-skid="0">
            <RouterLink
              :to="
                virtualMachinesRoute(route.params.cluster, route.params.machine, { filter: state })
              "
              class="min-w-0 flex-1 truncate text-xs text-content-secondary hover:underline"
            >
              <span class="font-mono text-content-default">{{ overridden[0].id }}</span>
              {{ overridden[0].powerState }} until reboot
              <template v-if="overridden.length > 1">+{{ overridden.length - 1 }}</template>
            </RouterLink>

            <template #description>
              <ul class="flex flex-col gap-micro">
                <li v-for="{ id, powerState } in overridden" :key="id">
                  <span class="font-mono">{{ id }}</span>
                  is {{ powerState }} until the machine reboots
                </li>
              </ul>
            </template>
          </Tooltip>

          <p
            class="shrink-0 text-xs tabular-nums"
            :class="count ? 'text-content-emphasis' : 'text-content-muted'"
          >
            {{ count }}
          </p>
        </div>
      </li>
    </ul>

    <template v-if="machineStatus">
      <ul v-if="machineStatus.spec.message_status?.diagnostics" class="overview-data-list">
        <li class="flex w-full flex-col rounded border border-border-default bg-surface-card">
          <h4 class="overview-data-heading">Diagnostic Warnings</h4>
          <NodeDiagnosticWarnings :diagnostics="machineStatus?.spec?.message_status?.diagnostics" />
        </li>
      </ul>

      <ul class="overview-data-list">
        <li class="flex w-full flex-col rounded border border-border-default bg-surface-card">
          <h4 class="overview-data-heading">Labels</h4>
          <div class="overview-data-row">
            <ItemLabels
              :resource="machineStatus"
              :add-label-func="canManageMachineConfigPatches ? addMachineLabels : undefined"
              :remove-label-func="canManageMachineConfigPatches ? removeMachineLabels : undefined"
            />
          </div>
        </li>
      </ul>
    </template>

    <section class="overview-services" :aria-labelledby="servicesSectionHeadingId">
      <header class="mb-compact flex items-center">
        <h2 :id="servicesSectionHeadingId" class="mr-tight text-base text-content-default">
          Services
        </h2>
        <span class="rounded-full bg-surface-inert px-tight py-micro text-xs text-content-default">
          {{ services.length }}
        </span>
      </header>
      <ul
        class="grid grid-cols-[1.5rem_repeat(4,1fr)] gap-micro rounded-sm bg-surface-card px-compact py-tight"
      >
        <li class="overview-table-name col-span-2 col-start-2">ID</li>
        <li class="overview-table-name">Running</li>
        <li class="overview-table-name">Health</li>
      </ul>

      <TGroupAnimation v-if="services.length">
        <TListItem v-for="service in services" :key="service.name">
          <template #default>
            <div class="grid grid-cols-4 p-micro">
              <RouterLink
                class="list-item-link col-span-2"
                :to="{
                  name: 'NodeLogs',
                  query: {
                    cluster: $route.query.cluster,
                    namespace: $route.query.namespace,
                    uid: $route.query.uid,
                  },
                  params: {
                    cluster: $route.params.cluster,
                    machine: $route.params.machine,
                    service: service.name!,
                  },
                }"
              >
                {{ service.name }}
              </RouterLink>
              <TStatus :title="service.state ?? TCommonStatuses.UNKNOWN" />
              <TStatus :title="service.status" />
            </div>
          </template>
          <template #details>
            <NodeServiceEvents class="mt-compact -mb-tight" :events="service.events" />
          </template>
        </TListItem>
      </TGroupAnimation>

      <div v-else-if="servicesErr" class="flex items-center justify-center py-section text-sm">
        <span v-if="servicesErrCode === Code.UNAVAILABLE">Talos API is not ready yet</span>
        <span v-else class="text-status-danger-text">{{ servicesErr }}</span>
      </div>
    </section>
  </PageContainer>
</template>

<style scoped>
@reference "../../../../../../index.css";

.overview-data-list {
  @apply flex flex-col items-stretch justify-start gap-y-base xl:flex-row xl:items-start xl:justify-between xl:gap-x-base;
}

.overview-data-item {
  @apply w-full max-w-full self-stretch rounded border border-border-default bg-surface-card not-[.overview-half]:lg:col-span-2;
}

/* The workload cards, and the machine cards without the Kubernetes card: halves from lg, stacked below */
.overview-half {
  @apply xl:col-span-3;
}

.overview-data-heading {
  @apply w-full border-b border-border-default px-compact py-snug text-xs text-[0.8125rem] text-content-default;
}
.overview-data-row {
  @apply flex w-full items-center justify-between gap-tight px-4 pt-3.5 pb-2.5 last-of-type:pb-3;
}
.overview-data-name {
  @apply text-xs text-content-secondary;
}
.overview-data {
  @apply text-right text-xs text-content-default;
}
.overview-table-name {
  @apply w-full text-xs text-content-default;
}
</style>
