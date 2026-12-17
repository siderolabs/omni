<!--
Copyright (c) 2026 Sidero Labs, Inc.

Use of this software is governed by the Business Source License
included in the LICENSE file.
-->
<script setup lang="ts">
import { useLocalStorage } from '@vueuse/core'
import { computed, ref, watch } from 'vue'

import { Runtime } from '@/api/common/omni.pb'
import type { Resource } from '@/api/grpc'
import type { MachineStatusLinkSpec } from '@/api/omni/specs/ephemeral.pb'
import type { InfraProviderStatusSpec } from '@/api/omni/specs/infra.pb'
import type { MachineOperationStatusSpec, MachineStatusMetricsSpec } from '@/api/omni/specs/omni.pb'
import {
  EphemeralNamespace,
  InfraProviderNamespace,
  InfraProviderStatusType,
  LabelInfraProviderID,
  LabelIsManagedByStaticInfraProvider,
  LabelMachineRequest,
  MachineOperationStatusType,
  MachineStatusLinkType,
  MachineStatusMetricsID,
  MachineStatusMetricsType,
  MachineStatusType,
  MetricsNamespace,
} from '@/api/resources'
import TButton from '@/components/Button/TButton.vue'
import TButtonGroup from '@/components/Button/TButtonGroup.vue'
import PageContainer from '@/components/PageContainer/PageContainer.vue'
import PageHeader from '@/components/PageHeader.vue'
import Pagination from '@/components/Pagination/Pagination.vue'
import TSelectList from '@/components/SelectList/TSelectList.vue'
import TSpinner from '@/components/Spinner/TSpinner.vue'
import StatsItem from '@/components/Stats/StatsItem.vue'
import TAlert from '@/components/TAlert.vue'
import Tooltip from '@/components/Tooltip/Tooltip.vue'
import { getDocsLink } from '@/methods'
import { usePermissions } from '@/methods/auth'
import { addLabel, selectors as labelsToSelectors, useLabelRouteQuery } from '@/methods/labels'
import { MachineFilterOption } from '@/methods/machine'
import { getMachineName } from '@/methods/node'
import { useResourcePagination } from '@/methods/resource/useResourcePagination'
import { useResourceSearch } from '@/methods/resource/useResourceSearch'
import { useResourceSort } from '@/methods/resource/useResourceSort'
import { useLabelCompletions } from '@/methods/useLabelCompletions'
import { useResourceWatch } from '@/methods/useResourceWatch'
import LabelsInput from '@/views/ItemLabels/LabelsInput.vue'
import AddingMachinesTutorial from '@/views/Machines/components/AddingMachinesTutorial.vue'
import MachineDeleteModal from '@/views/Machines/components/MachineDeleteModal.vue'
import MaintenanceInstallModal from '@/views/Machines/components/MaintenanceInstallModal.vue'
import MaintenanceUpdateModal from '@/views/Machines/components/MaintenanceUpdateModal.vue'
import MaintenanceUpgradeModal from '@/views/Machines/components/MaintenanceUpgradeModal.vue'
import MachineDetailsPanel from '@/views/Machines/MachineDetailsPanel.vue'
import MachineItem from '@/views/Machines/MachineItem.vue'

const { filter, provider } = defineProps<{
  filter?: MachineFilterOption
  provider?: string
}>()

const { canReadInstallationMedia, canRemoveMachines } = usePermissions()

const showUUID = useLocalStorage<'hostname' | 'uuid'>('_machines_list_show_uuid', 'hostname')

const maintenaceUpdateModalOpen = ref(false)
const maintenaceUpgradeModalOpen = ref(false)
const maintenaceInstallModalOpen = ref(false)
const maintenaceUpdateModalMachine = ref<string>()
const maintenaceUpgradeModalMachine = ref<string>()
const maintenaceInstallModalMachine = ref<string>()
const sidePanelOpen = ref(false)
const sidePanelSelectedItemId = ref<string>()

const machineDeleteModal = ref({
  open: false,
  machines: [] as { id: string; name?: string }[],
  clusters: [] as string[],
})

const { data: infraProviderStatuses } = useResourceWatch<InfraProviderStatusSpec>({
  resource: {
    type: InfraProviderStatusType,
    namespace: InfraProviderNamespace,
  },
  runtime: Runtime.Omni,
})

const selectors = computed(() => {
  const selectors: string[] = []

  switch (filter) {
    case MachineFilterOption.Manual:
      selectors.push(`!${LabelMachineRequest},!${LabelIsManagedByStaticInfraProvider}`)
      break
    case MachineFilterOption.Managed:
      selectors.push(`${LabelMachineRequest}`, `${LabelIsManagedByStaticInfraProvider}`)
      break
  }

  if (provider) {
    selectors.push(`${LabelInfraProviderID}=${provider}`)
  }

  const q = labelsToSelectors(filterLabels.value)?.join(',')

  if (!q) return selectors
  if (!selectors.length) return [q]

  return selectors.map((item) => `${item},${q}`)
})

const getCapacity = (item?: Resource<MachineStatusMetricsSpec>) => {
  const registered = item?.spec.registered_machines_count ?? 0
  if (registered === 0) {
    return 0
  }

  const allocated = item?.spec.allocated_machines_count ?? 0
  const free = registered - allocated

  return parseInt(((free / registered) * 100).toFixed(0))
}

const sortOptions = [
  { id: 'machine_created_at', desc: 'Creation Time ⬆', descending: true },
  { id: 'machine_created_at', desc: 'Creation Time ⬇' },
  { id: 'hostname', desc: 'Hostname ⬆' },
  { id: 'hostname', desc: 'Hostname ⬇', descending: true },
  { id: 'id', desc: 'ID ⬆' },
  { id: 'id', desc: 'ID ⬇', descending: true },
  { id: 'last_alive', desc: 'Last Active Time ⬆', descending: true },
  { id: 'last_alive', desc: 'Last Active Time ⬇' },
]

const filterLabels = useLabelRouteQuery()
const filterValue = ref('')

const { match, completions } = useLabelCompletions({
  resourceType: MachineStatusType,
  filterValue,
})

const {
  watchOptions: sortByState,
  selectValues: sortSelectValues,
  selectedValue: sortSelectedValue,
} = useResourceSort({ sortOptions })

const { watchOptions: searchState, searchQuery } = useResourceSearch({ filterValue })

const {
  total,
  watchOptions: paginationState,
  currentPage,
  currentPageSize,
  pageCount,
  pageSizeSelectValues,
} = useResourcePagination({
  resetOn: [selectors, searchState],
})

const {
  data: items,
  err,
  loading,
} = useResourceWatch<MachineStatusLinkSpec>(
  () => ({
    runtime: Runtime.Omni,
    resource: {
      type: MachineStatusLinkType,
      namespace: MetricsNamespace,
    },
    selectUsingOR: true,
    ...paginationState.value,
    ...searchState.value,
    ...sortByState.value,
    selectors: [...selectors.value, ...(searchState.value.selectors ?? [])],
  }),
  { total },
)

const docsLink = getDocsLink('omni', '/explanation/infrastructure-providers')
const openDocs = () => window.open(docsLink, '_blank')?.focus()

const { data: operationStatuses } = useResourceWatch<MachineOperationStatusSpec>({
  resource: {
    type: MachineOperationStatusType,
    namespace: EphemeralNamespace,
  },
  runtime: Runtime.Omni,
})

const operations = computed(
  () => new Map(operationStatuses.value.map((s) => [s.metadata.id!, s.spec])),
)

const { data: machineStatusMetrics } = useResourceWatch<MachineStatusMetricsSpec>({
  resource: {
    type: MachineStatusMetricsType,
    id: MachineStatusMetricsID,
    namespace: EphemeralNamespace,
  },
  runtime: Runtime.Omni,
})

function deleteMachines() {
  const machines = [...selectedMachines.value.values()].map((m) => ({
    id: m.metadata.id!,
    name: getMachineName(m),
  }))
  const clusters = [...selectedMachines.value.values()]
    .map((m) => m.spec.message_status?.cluster)
    .filter((m) => typeof m === 'string')

  machineDeleteModal.value = {
    open: true,
    machines: machines,
    clusters: [...new Set(clusters)],
  }
}

const selectedMachines = ref<Map<string, Resource<MachineStatusLinkSpec>>>(new Map())
const deleteDisabled = computed(() => !canRemoveMachines.value || !selectedMachines.value.size)

function updateSelected(machine: Resource<MachineStatusLinkSpec>, v?: boolean) {
  const id = machine.metadata.id ?? ''

  if (v) {
    selectedMachines.value.set(id, machine)
  } else {
    selectedMachines.value.delete(id)
  }
}

function unselectDeletedMachines(machineIds: string[]) {
  machineIds.forEach((id) => selectedMachines.value.delete(id))
  machineDeleteModal.value.machines = machineDeleteModal.value.machines.filter(
    (m) => !machineIds.includes(m.id),
  )
}

// Close sidepanel when changing page
watch(currentPage, () => (sidePanelOpen.value = false))
</script>

<template>
  <PageContainer class="flex h-full gap-tight">
    <div class="flex max-w-full grow flex-col gap-tight">
      <div v-if="!filter" class="flex flex-wrap items-center gap-x-base gap-y-tight">
        <h1 class="text-xl font-medium text-content-emphasis max-md:basis-full">Machines</h1>

        <StatsItem title="Total" :value="total" icon="nodes" />

        <template v-if="!searchState.searchFor?.length && !searchState.selectors?.length">
          <StatsItem
            title="Allocated"
            :value="machineStatusMetrics?.spec.allocated_machines_count ?? 0"
            icon="arrow-right-square"
          />

          <StatsItem title="Capacity" :value="`${getCapacity(machineStatusMetrics)}%`" icon="box" />
        </template>
      </div>

      <PageHeader
        v-else-if="filter === MachineFilterOption.Manual"
        title="Manually Joined Machines"
      />

      <PageHeader
        v-else-if="filter === MachineFilterOption.Managed"
        title="Machines Managed by the Infrastructure Providers"
      />

      <PageHeader
        v-else-if="provider"
        :title="`Machines Managed by the Infrastructure Provider ${provider}`"
      />

      <div class="flex grow flex-col gap-compact overflow-hidden">
        <LabelsInput
          v-model:filter-labels="filterLabels"
          v-model:filter-value="filterValue"
          :match
          :completions
          class="w-full"
        />

        <div class="flex justify-between gap-tight">
          <div class="grow">
            <div class="flex w-full flex-wrap items-center justify-between gap-tight">
              <Tooltip
                :disabled="!deleteDisabled"
                :description="
                  !canRemoveMachines
                    ? 'You do not have permission to delete machines.'
                    : 'Select at least one machine.'
                "
              >
                <TButton
                  variant="primary"
                  icon="delete"
                  :disabled="deleteDisabled"
                  @click="deleteMachines"
                >
                  <span class="contents max-md:hidden">Delete selected</span>
                </TButton>
              </Tooltip>

              <span class="flex items-center gap-micro text-xs">
                Display
                <TButtonGroup
                  v-model="showUUID"
                  :options="[
                    { label: 'Hostnames', value: 'hostname' },
                    { label: 'UUIDs', value: 'uuid' },
                  ]"
                />
              </span>
            </div>
          </div>

          <div class="flex flex-wrap items-center gap-tight">
            <TSelectList
              v-model="sortSelectedValue"
              title="Sort by"
              hide-selected-small-screens
              :values="sortSelectValues"
            />

            <TSelectList
              v-model="currentPageSize"
              title="Items per Page"
              :values="pageSizeSelectValues"
            />
          </div>
        </div>

        <div class="grow overflow-auto">
          <div v-if="loading" class="flex size-full flex-row items-center justify-center">
            <TSpinner class="absolute top-2/4 size-6" />
          </div>

          <TAlert v-else-if="err" title="Failed to Fetch Data" type="error">{{ err }}.</TAlert>

          <template v-else-if="items.length === 0">
            <TAlert
              v-if="filter === MachineFilterOption.Managed && infraProviderStatuses.length === 0"
              type="info"
              title="No Infrastructure Providers Connected"
            >
              <div class="flex gap-micro">
                Check the
                <TButton variant="subtle" size="xs" @click="openDocs">documentation</TButton>
                on how to configure and use infrastructure providers.
              </div>
            </TAlert>

            <TAlert
              v-else-if="filter === MachineFilterOption.Manual"
              type="info"
              title="No Machines Found"
            >
              <div class="flex gap-micro">
                Download and boot the
                <Tooltip
                  :disabled="canReadInstallationMedia"
                  description="You do not have permission to view installation media."
                >
                  <TButton
                    is="router-link"
                    :disabled="!canReadInstallationMedia"
                    :to="{ name: 'InstallationMedia' }"
                    variant="subtle"
                    size="xs"
                  >
                    installation media
                  </TButton>
                </Tooltip>
                to connect machines to your Omni instance.
              </div>
            </TAlert>

            <TAlert v-else type="info" title="No Machines Found">
              <div class="flex gap-micro">
                No entries of the requested resource type are found on the server.
              </div>
            </TAlert>

            <AddingMachinesTutorial class="mt-compact" />
          </template>

          <div v-show="!loading && !err && items.length > 0" class="size-full">
            <MachineItem
              v-for="item in items"
              :key="item.metadata.id"
              :machine="item"
              :operation="operations.get(item.metadata.id!)"
              :search-query="searchQuery"
              :panel-open="sidePanelOpen && item.metadata.id === sidePanelSelectedItemId"
              :selected="selectedMachines.has(item.metadata.id ?? '')"
              :show-u-u-i-d="showUUID === 'uuid'"
              @update:selected="(v) => updateSelected(item, v)"
              @open-panel="
                () => {
                  sidePanelOpen = !sidePanelOpen || sidePanelSelectedItemId !== item.metadata.id
                  sidePanelSelectedItemId = item.metadata.id
                }
              "
              @filter-labels="(label) => (filterLabels = addLabel(filterLabels, label))"
              @open-maintenance-update="
                (machine) => {
                  maintenaceUpdateModalMachine = machine
                  maintenaceUpdateModalOpen = true
                }
              "
              @open-maintenance-upgrade="
                (machine) => {
                  maintenaceUpgradeModalMachine = machine
                  maintenaceUpgradeModalOpen = true
                }
              "
              @open-maintenance-install="
                (machine) => {
                  maintenaceInstallModalMachine = machine
                  maintenaceInstallModalOpen = true
                }
              "
              @open-machine-delete="
                (machine, name, clusters) => {
                  machineDeleteModal.open = true
                  machineDeleteModal.machines = [{ id: machine, name }]
                  machineDeleteModal.clusters = clusters
                }
              "
            />
          </div>
        </div>
      </div>

      <Pagination v-model:current-page="currentPage" :page-count="pageCount" />
    </div>

    <div
      class="shrink-0 overflow-hidden max-lg:absolute max-lg:inset-0 max-lg:z-10 lg:transition-all"
      :class="sidePanelOpen ? 'max-lg:w-full lg:w-sm' : 'pointer-events-none opacity-0 lg:w-0'"
    >
      <MachineDetailsPanel
        :machine="items.find((i) => i.metadata.id === sidePanelSelectedItemId)"
        :search-query="searchQuery"
        class="h-full"
        @close="sidePanelOpen = false"
      />
    </div>

    <MaintenanceUpdateModal
      v-if="maintenaceUpdateModalMachine"
      v-model:open="maintenaceUpdateModalOpen"
      :machine-id="maintenaceUpdateModalMachine"
      :operation="operations.get(maintenaceUpdateModalMachine)"
    />

    <MaintenanceUpgradeModal
      v-if="maintenaceUpgradeModalMachine"
      v-model:open="maintenaceUpgradeModalOpen"
      :machine-id="maintenaceUpgradeModalMachine"
    />

    <MaintenanceInstallModal
      v-if="maintenaceInstallModalMachine"
      v-model:open="maintenaceInstallModalOpen"
      :machine-id="maintenaceInstallModalMachine"
    />

    <MachineDeleteModal
      v-model:open="machineDeleteModal.open"
      :machines="machineDeleteModal.machines"
      :clusters="machineDeleteModal.clusters"
      @deleted="unselectDeletedMachines"
    />
  </PageContainer>
</template>
