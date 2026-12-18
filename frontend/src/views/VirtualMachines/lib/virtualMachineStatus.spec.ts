// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.
import { describe, expect, test } from 'vitest'

import {
  stateAppearance,
  stateName,
  virtualMachineState,
} from '@/views/VirtualMachines/lib/virtualMachineStatus'

describe('virtualMachineState', () => {
  test.each<[Parameters<typeof virtualMachineState>[0], string]>([
    [{ stage: 'ready', powerState: 'running' }, 'running'],
    [{ stage: 'ready', powerState: 'stopped' }, 'stopped'],
    [{ stage: 'ready', powerState: 'unknown' }, 'unknown'],
    // a stage that isn't ready wins over the power
    [{ stage: 'pending', powerState: 'running' }, 'pending'],
    [{ stage: 'error', powerState: 'running' }, 'error'],
    [{ stage: 'unknown', powerState: 'running' }, 'unknown'],
    [{}, 'unknown'],
  ])('%o → %s', (status, expected) => {
    expect(virtualMachineState(status)).toBe(expected)
  })
})

describe('stateAppearance', () => {
  test('stopped is neutral, as a stopped VM is often intended', () => {
    expect(stateAppearance('stopped')).toEqual({ tone: 'info', glyph: 'neutral' })
  })

  test('error is danger', () => {
    expect(stateAppearance('error')).toEqual({ tone: 'danger', glyph: 'danger' })
  })

  test('pending is in progress', () => {
    expect(stateAppearance('pending')).toEqual({ tone: 'info', glyph: 'waiting' })
  })
})

test('stateName', () => {
  expect(stateName('running')).toBe('Running')
  expect(stateName('unknown')).toBe('Unknown')
})
