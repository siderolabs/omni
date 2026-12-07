// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.
import { expect, test } from 'vitest'

import { gracefulStopPending, virtualMachineActions } from './virtualMachineActions'

test('virtualMachineActions offers what the state allows', () => {
  expect(virtualMachineActions({ state: 'running' })).toEqual(['reboot', 'shut-down', 'force-stop'])
  expect(virtualMachineActions({ state: 'stopped' })).toEqual(['start'])
  expect(virtualMachineActions({ state: 'pending' })).toEqual([])
  expect(virtualMachineActions({ state: 'error' })).toEqual([])
  expect(virtualMachineActions({ state: 'unknown' })).toEqual([])
})

test('virtualMachineActions offers only force stop while a graceful stop is pending', () => {
  const override = { powerState: 'stopped', stopRequest: 'graceful/1' }

  expect(virtualMachineActions({ state: 'pending', override })).toEqual(['force-stop'])
  expect(virtualMachineActions({ state: 'running', override })).toEqual(['force-stop'])
  expect(virtualMachineActions({ state: 'stopped', override })).toEqual(['start'])
})

test('gracefulStopPending needs a graceful stop of a VM which is not stopped yet', () => {
  expect(
    gracefulStopPending({
      state: 'pending',
      override: { powerState: 'stopped', stopRequest: 'graceful/1' },
    }),
  ).toBe(true)
  expect(
    gracefulStopPending({
      state: 'pending',
      override: { powerState: 'stopped', stopRequest: 'forced/1' },
    }),
  ).toBe(false)
  expect(
    gracefulStopPending({
      state: 'stopped',
      override: { powerState: 'stopped', stopRequest: 'graceful/1' },
    }),
  ).toBe(false)
  expect(gracefulStopPending({ state: 'running', override: { powerState: 'running' } })).toBe(false)
  expect(gracefulStopPending({ state: 'pending' })).toBe(false)
})
