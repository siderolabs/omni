// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.
import type { ResourceSortOption } from '@/methods/resource/useResourceSort'
import type { VirtualMachineRow } from '@/views/VirtualMachines/lib/virtualMachineRows'

export const virtualMachineSortOptions: ResourceSortOption[] = [
  { id: 'name', desc: 'Name ⬆' },
  { id: 'name', desc: 'Name ⬇', descending: true },
  { id: 'cpus', desc: 'vCPUs ⬇', descending: true },
  { id: 'memory', desc: 'Memory ⬇', descending: true },
]

export const virtualMachineStateFilterOptions = [
  { label: 'All' },
  { label: 'Running', value: 'running' },
  { label: 'Stopped', value: 'stopped' },
  { label: 'Pending', value: 'pending' },
  { label: 'Error', value: 'error' },
  { label: 'Unknown', value: 'unknown' },
]

const byName = (a: VirtualMachineRow, b: VirtualMachineRow) => a.id.localeCompare(b.id)

const compare: Record<string, (a: VirtualMachineRow, b: VirtualMachineRow) => number> = {
  name: byName,
  cpus: (a, b) => (a.spec?.cpu?.count ?? 0) - (b.spec?.cpu?.count ?? 0) || byName(b, a),
  memory: (a, b) => (a.spec?.memory?.size ?? 0) - (b.spec?.memory?.size ?? 0) || byName(b, a),
}

/**
 * Filters and sorts the virtual machines. The search matches a substring of the name, state,
 * error or an address, ignoring case. A sort field it doesn't know, such as one edited into the
 * URL, sorts by name.
 */
export function filterVirtualMachines(
  rows: VirtualMachineRow[],
  {
    search = '',
    state,
    sortByField = 'name',
    sortDescending = false,
  }: { search?: string; state?: string; sortByField?: string; sortDescending?: boolean },
) {
  const query = search.trim().toLowerCase()
  const cmp = compare[sortByField] ?? byName

  return rows
    .filter((r) => !state || r.state === state)
    .filter(
      (r) =>
        !query ||
        [r.id, r.state, r.status.error, ...(r.status.addresses ?? [])].some((field) =>
          field?.toLowerCase().includes(query),
        ),
    )
    .sort((a, b) => (sortDescending ? cmp(b, a) : cmp(a, b)))
}
