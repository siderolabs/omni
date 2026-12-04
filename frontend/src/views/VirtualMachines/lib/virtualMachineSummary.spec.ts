// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.
import { expect, test } from 'vitest'

import type { Resource } from '@/api/grpc'

import { virtualMachineSummary } from './virtualMachineSummary'

const resource = <T>(id: string, spec: T): Resource<T> => ({ metadata: { id }, spec })

test('virtualMachineSummary counts worst first', () => {
  expect(
    virtualMachineSummary(
      [
        resource('a', { stage: 'ready', powerState: 'running' }),
        resource('b', { stage: 'ready', powerState: 'stopped' }),
        resource('c', { stage: 'error', powerState: 'unknown' }),
        resource('d', { stage: 'ready', powerState: 'running' }),
        resource('e', { stage: 'pending', powerState: 'unknown' }),
        resource('f', { stage: 'ready', powerState: 'unknown' }),
      ],
      [],
    ),
  ).toEqual([
    { state: 'error', count: 1, overridden: [] },
    { state: 'pending', count: 1, overridden: [] },
    { state: 'unknown', count: 1, overridden: [] },
    { state: 'running', count: 2, overridden: [] },
    { state: 'stopped', count: 1, overridden: [] },
  ])
})

test('virtualMachineSummary keeps every state but unknown at zero', () => {
  expect(virtualMachineSummary([], [])).toEqual([
    { state: 'error', count: 0, overridden: [] },
    { state: 'pending', count: 0, overridden: [] },
    { state: 'running', count: 0, overridden: [] },
    { state: 'stopped', count: 0, overridden: [] },
  ])
})

test('virtualMachineSummary lists manual starts and stops on the row of the state they are in', () => {
  const rows = virtualMachineSummary(
    [
      resource('win-kiosk', { stage: 'ready', powerState: 'stopped' }),
      resource('build-runner', { stage: 'ready', powerState: 'running' }),
      // Still stopping
      resource('erp', { stage: 'ready', powerState: 'running' }),
      resource('odd', { stage: 'ready', powerState: 'running' }),
    ],
    [
      resource('win-kiosk', { powerState: 'stopped', stopRequest: 'graceful/1' }),
      resource('erp', { powerState: 'stopped' }),
      resource('build-runner', { powerState: 'running' }),
      resource('odd', {}),
      // An override for a virtual machine that's gone
      resource('gone', { powerState: 'stopped' }),
    ],
  )

  expect(Object.fromEntries(rows.map(({ state, overridden }) => [state, overridden]))).toEqual({
    error: [],
    pending: [],
    running: [
      { id: 'build-runner', powerState: 'running' },
      { id: 'erp', powerState: 'stopped' },
    ],
    stopped: [{ id: 'win-kiosk', powerState: 'stopped' }],
  })
})
