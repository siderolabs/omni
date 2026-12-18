// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.
import { expect, test } from 'vitest'

import type { Resource } from '@/api/grpc'
import type { ContainerHealth, ContainerStatusSpec } from '@/api/talos/containers.pb'

import { containerSummary } from './containerSummary'

const status = (id: string, spec: ContainerStatusSpec): Resource<ContainerStatusSpec> => ({
  metadata: { id },
  spec,
})

test('containerSummary counts worst first, with unknown healths after', () => {
  expect(
    containerSummary([
      status('a', { health: 'healthy' }),
      status('b', { health: 'pending' }),
      status('c', { health: 'healthy' }),
      status('d', { health: 'degraded' }),
      // a health newer than this frontend
      status('e', { health: 'something-new' as ContainerHealth }),
      status('f', {}),
    ]).map(({ health, count }) => ({ health, count })),
  ).toEqual([
    { health: 'degraded', count: 1 },
    { health: 'pending', count: 1 },
    { health: 'pulling', count: 0 },
    { health: 'healthy', count: 2 },
    { health: '', count: 1 },
    { health: 'something-new', count: 1 },
  ])
})

test('containerSummary keeps every known health at zero', () => {
  expect(containerSummary([])).toEqual([
    { health: 'degraded', count: 0, waiting: [] },
    { health: 'pending', count: 0, waiting: [] },
    { health: 'pulling', count: 0, waiting: [] },
    { health: 'healthy', count: 0, waiting: [] },
  ])
})

test('containerSummary lists waiting containers by name on the row of their health', () => {
  const rows = containerSummary([
    status('web', { health: 'healthy', state: 'running' }),
    status('backup-agent', {
      health: 'pending',
      state: 'pending',
      waitingFor: ['volume backup-cache'],
    }),
    status('agent', { health: 'pending', state: 'pending', waitingFor: ['time', 'path: /run/x'] }),
  ])

  expect(Object.fromEntries(rows.map(({ health, waiting }) => [health, waiting]))).toEqual({
    degraded: [],
    pending: [
      { id: 'agent', gate: 'time', more: 1 },
      { id: 'backup-agent', gate: 'volume backup-cache', more: 0 },
    ],
    pulling: [],
    healthy: [],
  })
})
