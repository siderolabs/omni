<!--
Copyright (c) 2026 Sidero Labs, Inc.

Use of this software is governed by the Business Source License
included in the LICENSE file.
-->
<script setup lang="ts">
import { useIntervalFn, useNow } from '@vueuse/core'
import { computed, ref } from 'vue'
import WordHighlighter from 'vue-word-highlighter'

import { Runtime } from '@/api/common/omni.pb'
import {
  TalosHypervisorNamespace,
  TalosVirtualMachinePowerOverrideType,
  TalosVirtualMachineSpecType,
} from '@/api/resources'
import type {
  VirtualMachinePowerOverrideSpec,
  VirtualMachineSpecSpec,
} from '@/api/talos/hypervisor.pb'
import TButton from '@/components/Button/TButton.vue'
import PageContainer from '@/components/PageContainer/PageContainer.vue'
import TSelectList from '@/components/SelectList/TSelectList.vue'
import TSpinner from '@/components/Spinner/TSpinner.vue'
import StatusPill from '@/components/Status/StatusPill.vue'
import ResponsiveTable from '@/components/Table/ResponsiveTable.vue'
import TableCell from '@/components/Table/TableCell.vue'
import TAlert from '@/components/TAlert.vue'
import TInput from '@/components/TInput/TInput.vue'
import { useResourceSearch } from '@/methods/resource/useResourceSearch'
import { useResourceSort } from '@/methods/resource/useResourceSort'
import { formatSince } from '@/methods/time'
import { useResourceWatch } from '@/methods/useResourceWatch'
import { VirtualMachineLogPrefix } from '@/methods/virtualMachines'
import VirtualMachineDetailCell from '@/views/VirtualMachines/components/VirtualMachineDetailCell.vue'
import {
  filterVirtualMachines,
  virtualMachineSortOptions,
  virtualMachineStateFilterOptions,
} from '@/views/VirtualMachines/lib/filterVirtualMachines'
import { injectMachineVirtualMachines } from '@/views/VirtualMachines/lib/machineVirtualMachines'
import {
  lacksGuestAgent,
  memoryText,
  rowSummary,
  type VirtualMachineRow,
  virtualMachineRows,
} from '@/views/VirtualMachines/lib/virtualMachineRows'
import { stateAppearance, stateName } from '@/views/VirtualMachines/lib/virtualMachineStatus'

const { clusterId, machineId } = defineProps<{
  clusterId: string
  machineId: string
}>()

// The statuses come from the page, which watches them to decide whether this tab shows
const { data: statuses, loading, err, supported } = injectMachineVirtualMachines()

// Sensitive, so Omni reads it redacted: only the cloud-init payloads are hidden
const { data: specs } = useResourceWatch<VirtualMachineSpecSpec>(() => ({
  runtime: Runtime.Talos,
  resource: {
    namespace: TalosHypervisorNamespace,
    type: TalosVirtualMachineSpecType,
  },
  context: { node: machineId },
  skip: !supported.value,
}))

const { data: overrides } = useResourceWatch<VirtualMachinePowerOverrideSpec>(() => ({
  runtime: Runtime.Talos,
  resource: {
    namespace: TalosHypervisorNamespace,
    type: TalosVirtualMachinePowerOverrideType,
  },
  context: { node: machineId },
  skip: !supported.value,
}))

// Since counts in seconds, so a tick a second is enough
const now = useNow({ scheduler: (cb) => useIntervalFn(cb, 1000) })

// The search and state filter live in the URL, as on other lists. The search matches the raw
// text: `searchQuery` would drop "name:value" words as label selectors
const search = ref('')
const { selectedFilterOption: stateFilter } = useResourceSearch({
  filterValue: search,
  filterOptions: virtualMachineStateFilterOptions,
})
const {
  watchOptions: sort,
  selectValues: sortValues,
  selectedValue: sortSelected,
} = useResourceSort({ sortOptions: virtualMachineSortOptions })

const logsRoute = (id: string) => ({
  name: 'NodeLogs' as const,
  params: { cluster: clusterId, machine: machineId, service: `${VirtualMachineLogPrefix}${id}` },
})

// Between the parts of a stacked row's summary. A constant, as formatting would trim it in markup.
const summarySeparator = ', '

// Talos only writes a serial log for a VM with its serial console on
const hasSerialLog = (row: VirtualMachineRow) => !!row.spec?.console?.serial

const rows = computed(() => virtualMachineRows(statuses.value, specs.value, overrides.value))

const visibleRows = computed(() =>
  filterVirtualMachines(rows.value, {
    search: search.value,
    state: stateFilter.value,
    ...sort.value,
  }),
)
</script>

<template>
  <PageContainer class="flex flex-col gap-compact">
    <TAlert v-if="!supported" type="info" title="No virtual machines">
      Virtual machines need Talos 1.15 or later on this machine.
    </TAlert>

    <TSpinner v-else-if="loading" class="size-6 self-center" />

    <TAlert v-else-if="err" type="error" title="Failed to fetch virtual machines">
      {{ err }}
    </TAlert>

    <TAlert v-else-if="!rows.length" type="info" title="No virtual machines">
      Add a VirtualMachineConfig document to this machine's config to run a virtual machine.
    </TAlert>

    <template v-else>
      <div class="flex flex-wrap items-center gap-tight">
        <TInput
          v-model="search"
          icon="search"
          placeholder="Filter virtual machines"
          clearable
          class="w-64 max-w-full"
        />

        <p class="grow text-xs text-content-secondary">
          Virtual machines declared in this machine's configuration. Start and stop last until the
          machine reboots; after that, the configuration decides.
        </p>

        <TSelectList
          v-model="stateFilter"
          title="Status"
          :values="virtualMachineStateFilterOptions"
        />
        <TSelectList
          v-model="sortSelected"
          title="Sort by"
          hide-selected-small-screens
          :values="sortValues"
        />
      </div>

      <TAlert v-if="!visibleRows.length" type="info" title="No matching virtual machines">
        No virtual machines match the filter and status.
      </TAlert>

      <!-- 70rem: the fixed columns take 54rem, which leaves Detail 16rem, room for most errors on
      a line or two -->
      <ResponsiveTable v-else :rows="visibleRows" :row-key="(row) => row.id" :min-width-rem="70">
        <template #head>
          <TableCell th class="w-48">Name</TableCell>
          <TableCell th class="w-28">State</TableCell>
          <TableCell th class="w-20">Since</TableCell>
          <TableCell th class="w-16">vCPUs</TableCell>
          <TableCell th class="w-20">Memory</TableCell>
          <TableCell th class="w-56">Addresses</TableCell>
          <TableCell th>Detail</TableCell>
          <TableCell th class="w-28"><span class="sr-only">Actions</span></TableCell>
        </template>

        <template #row="{ row }">
          <TableCell>
            <WordHighlighter
              :query="search.trim()"
              :text-to-highlight="row.id"
              highlight-class="search-match"
              class="block wrap-anywhere text-content-emphasis"
            />
          </TableCell>

          <TableCell>
            <StatusPill v-bind="stateAppearance(row.state)">
              {{ stateName(row.state) }}
            </StatusPill>
          </TableCell>

          <!-- Counts and a duration are body text; only identifiers, like addresses, are mono -->
          <TableCell :title="row.since?.toLocaleString()">
            {{ row.since && formatSince(row.since, now) }}
          </TableCell>

          <TableCell>{{ row.spec?.cpu?.count }}</TableCell>

          <TableCell>{{ memoryText(row) }}</TableCell>

          <TableCell>
            <span v-if="lacksGuestAgent(row)">No guest agent</span>
            <WordHighlighter
              v-for="address in row.status.addresses"
              v-else
              :key="address"
              :query="search.trim()"
              :text-to-highlight="address"
              highlight-class="search-match"
              class="block font-mono wrap-anywhere"
            />
          </TableCell>

          <TableCell>
            <VirtualMachineDetailCell :row :search />
          </TableCell>

          <TableCell>
            <TButton
              is="router-link"
              v-if="hasSerialLog(row)"
              variant="secondary"
              size="sm"
              :to="logsRoute(row.id)"
              :aria-label="`Serial log of ${row.id}`"
            >
              Serial log
            </TButton>
          </TableCell>
        </template>

        <!-- Stacked: the name and state, the size and addresses, the detail if there is one, then
        the time in state beside Serial log -->
        <template #stacked="{ row }">
          <div class="flex flex-col gap-tight">
            <div class="flex items-start justify-between gap-tight">
              <WordHighlighter
                :query="search.trim()"
                :text-to-highlight="row.id"
                highlight-class="search-match"
                class="wrap-anywhere text-content-emphasis"
              />

              <StatusPill v-bind="stateAppearance(row.state)" class="shrink-0">
                {{ stateName(row.state) }}
              </StatusPill>
            </div>

            <!-- The addresses in mono at the text's size, the rest in the text's face. Each span on
            one line, so no line break gets into the text -->
            <p v-if="rowSummary(row).length" class="wrap-anywhere text-content-secondary">
              <template v-for="(part, i) in rowSummary(row)" :key="i">
                <span v-if="i">{{ summarySeparator }}</span>
                <span :class="{ 'font-mono': part.mono }">{{ part.text }}</span>
              </template>
            </p>

            <VirtualMachineDetailCell :row :search />

            <div class="flex items-center justify-between gap-tight">
              <p class="text-content-secondary">
                {{ row.since && `${formatSince(row.since, now)} in this state` }}
              </p>

              <TButton
                is="router-link"
                v-if="hasSerialLog(row)"
                variant="secondary"
                size="sm"
                class="shrink-0"
                :to="logsRoute(row.id)"
                :aria-label="`Serial log of ${row.id}`"
              >
                Serial log
              </TButton>
            </div>
          </div>
        </template>
      </ResponsiveTable>
    </template>
  </PageContainer>
</template>
