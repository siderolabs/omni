// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.
import { describe, expect, test } from 'vitest'

import { filterVirtualMachines } from '@/views/VirtualMachines/lib/filterVirtualMachines'
import type { VirtualMachineRow } from '@/views/VirtualMachines/lib/virtualMachineRows'

const GiB = 2 ** 30

const rows: VirtualMachineRow[] = [
  {
    id: 'pos-gateway',
    state: 'running',
    status: { addresses: ['10.20.0.11/24'] },
    spec: { cpu: { count: 2 }, memory: { size: 4 * GiB } },
  },
  {
    id: 'build-runner',
    state: 'pending',
    status: { error: 'waiting for disk root' },
    spec: { cpu: { count: 8 }, memory: { size: 16 * GiB } },
  },
  {
    id: 'scada-hmi',
    state: 'error',
    status: { error: 'image hmi-2025.4.qcow2 not found' },
    spec: { cpu: { count: 2 }, memory: { size: 4 * GiB } },
  },
]

const ids = (r: VirtualMachineRow[]) => r.map((row) => row.id)

describe('filterVirtualMachines', () => {
  test('sorts by name by default', () => {
    expect(ids(filterVirtualMachines(rows, {}))).toEqual([
      'build-runner',
      'pos-gateway',
      'scada-hmi',
    ])
  })

  test('filters by state', () => {
    expect(ids(filterVirtualMachines(rows, { state: 'error' }))).toEqual(['scada-hmi'])
  })

  test.each([
    ['GATEWAY', ['pos-gateway']],
    ['10.20.0', ['pos-gateway']],
    ['qcow2', ['scada-hmi']],
    ['pending', ['build-runner']],
  ])('searches %s', (search, expected) => {
    expect(ids(filterVirtualMachines(rows, { search }))).toEqual(expected)
  })

  test('sorts by vCPUs, then name', () => {
    expect(ids(filterVirtualMachines(rows, { sortByField: 'cpus', sortDescending: true }))).toEqual(
      ['build-runner', 'pos-gateway', 'scada-hmi'],
    )
  })

  test('an unknown sort field sorts by name', () => {
    expect(ids(filterVirtualMachines(rows, { sortByField: 'nope' }))).toEqual([
      'build-runner',
      'pos-gateway',
      'scada-hmi',
    ])
  })
})
