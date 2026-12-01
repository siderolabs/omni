// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.
import { describe, expect, test } from 'vitest'

import type {
  VirtualMachinePowerOverrideSpec,
  VirtualMachineSpecSpec,
  VirtualMachineStatusSpec,
} from '@/api/talos/hypervisor.pb'
import {
  lacksGuestAgent,
  memoryText,
  overrideText,
  rowSummary,
  virtualMachineRows,
} from '@/views/VirtualMachines/lib/virtualMachineRows'

const resource = <T>(id: string, spec: T) => ({ metadata: { id }, spec })

const GiB = 2 ** 30

describe('virtualMachineRows', () => {
  test('joins the spec and override of each status by name', () => {
    const rows = virtualMachineRows(
      [
        resource<VirtualMachineStatusSpec>('web', {
          stage: 'ready',
          powerState: 'stopped',
          stateSince: '2026-11-27T10:00:00Z',
        }),
        resource<VirtualMachineStatusSpec>('db', { stage: 'pending', powerState: 'unknown' }),
      ],
      [resource<VirtualMachineSpecSpec>('web', { cpu: { count: 2 }, powerState: 'running' })],
      [resource<VirtualMachinePowerOverrideSpec>('web', { powerState: 'stopped' })],
    )

    expect(rows).toEqual([
      {
        id: 'web',
        state: 'stopped',
        status: { stage: 'ready', powerState: 'stopped', stateSince: '2026-11-27T10:00:00Z' },
        spec: { cpu: { count: 2 }, powerState: 'running' },
        override: { powerState: 'stopped' },
        since: new Date('2026-11-27T10:00:00Z'),
      },
      {
        id: 'db',
        state: 'pending',
        status: { stage: 'pending', powerState: 'unknown' },
        spec: undefined,
        override: undefined,
        since: undefined,
      },
    ])
  })
})

describe('overrideText', () => {
  test.each<[VirtualMachinePowerOverrideSpec | undefined, string | undefined, string | undefined]>([
    [
      { powerState: 'stopped' },
      'running',
      'Stopped manually until the machine reboots. Configured to run.',
    ],
    [
      { powerState: 'running' },
      'stopped',
      'Started manually until the machine reboots. Configured to stay stopped.',
    ],
    [{ powerState: 'stopped' }, undefined, 'Stopped manually until the machine reboots.'],
    // an override the config agrees with changes nothing
    [{ powerState: 'running' }, 'running', undefined],
    [undefined, 'running', undefined],
  ])('%o over %s', (override, configured, expected) => {
    expect(overrideText({ override, spec: { powerState: configured } })).toBe(expected)
  })
})

describe('lacksGuestAgent', () => {
  test('a running VM without the agent', () => {
    expect(
      lacksGuestAgent({ state: 'running', spec: { guest: { agent: { enabled: false } } } }),
    ).toBe(true)
    expect(lacksGuestAgent({ state: 'running', spec: {} })).toBe(true)
  })

  test('not when the agent is on, the VM is not running, or the spec is unknown', () => {
    expect(
      lacksGuestAgent({ state: 'running', spec: { guest: { agent: { enabled: true } } } }),
    ).toBe(false)
    expect(lacksGuestAgent({ state: 'stopped', spec: {} })).toBe(false)
    expect(lacksGuestAgent({ state: 'running' })).toBe(false)
  })
})

test('memoryText', () => {
  expect(memoryText({ spec: { memory: { size: 4 * GiB } } })).toBe('4 GiB')
  expect(memoryText({ spec: {} })).toBeUndefined()
})

describe('rowSummary', () => {
  test('size, then addresses in mono', () => {
    expect(
      rowSummary({
        id: 'camera-nvr',
        state: 'running',
        status: { addresses: ['10.20.0.12/24', 'fd00:20::12/64'] },
        spec: {
          cpu: { count: 4 },
          memory: { size: 8 * GiB },
          guest: { agent: { enabled: true } },
        },
      }),
    ).toEqual([
      { text: '4 vCPU' },
      { text: '8 GiB' },
      { text: '10.20.0.12/24', mono: true },
      { text: 'fd00:20::12/64', mono: true },
    ])
  })

  test('says when there is no guest agent', () => {
    expect(
      rowSummary({
        id: 'legacy-erp',
        state: 'running',
        status: {},
        spec: { cpu: { count: 4 }, memory: { size: 16 * GiB } },
      }),
    ).toEqual([{ text: '4 vCPU' }, { text: '16 GiB' }, { text: 'no guest agent' }])
  })

  test('only what is known', () => {
    expect(rowSummary({ id: 'db', state: 'pending', status: {} })).toEqual([])
  })
})
