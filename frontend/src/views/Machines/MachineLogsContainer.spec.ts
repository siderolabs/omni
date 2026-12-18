// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.
import { render, screen } from '@testing-library/vue'
import { beforeEach, expect, test, vi } from 'vitest'
import { nextTick, ref } from 'vue'

import { RequestError } from '@/api/fetch.pb'
import { Code } from '@/api/google/rpc/code.pb'
import type { Resource } from '@/api/grpc'
import type { ContainerStatusSpec } from '@/api/talos/containers.pb'
import type { VirtualMachinePowerState, VirtualMachineStatusSpec } from '@/api/talos/hypervisor.pb'
import { LogKind } from '@/api/talos/machine/machine.pb'

const streamState = vi.hoisted(() => ({
  logs: [] as { msg: string }[],
  opened: 0,
  params: undefined as unknown,
  err: undefined as Error | undefined,
}))

vi.mock('@vueuse/router', () => ({ useRouteQuery: () => ref('') }))

vi.mock('@/methods/useResourceWatch', () => ({
  useResourceWatch: () => ({ data: ref(undefined) }),
}))

vi.mock('@/methods/useMachineServices', () => ({
  supportsMaintenanceEvents: () => false,
  useMachineServices: () => ({ data: ref([]) }),
}))

vi.mock('@/methods/logs', async (importOriginal) => {
  const actual = await importOriginal<typeof import('@/methods/logs')>()

  return {
    ...actual,
    setupLogStream: (logs: { value: { msg: string }[] }, _method: unknown, params: unknown) => {
      streamState.opened++
      streamState.params = params
      logs.value = [...streamState.logs]

      return {
        stream: { err: ref(streamState.err ?? new Error('machine is unreachable')) },
        shutdown: vi.fn(),
      }
    },
  }
})

import MachineLogsContainer from './MachineLogsContainer.vue'

beforeEach(() => {
  streamState.logs = []
  streamState.opened = 0
  streamState.params = undefined
  streamState.err = undefined
})

function renderMachineLogs(
  service = 'controller-runtime',
  containers: Resource<ContainerStatusSpec>[] = [],
  virtualMachines: Resource<VirtualMachineStatusSpec>[] = [],
) {
  return render(MachineLogsContainer, {
    props: { machineId: 'offline-machine', service, containers, virtualMachines },
    global: {
      stubs: ['TSelectList', 'TInput', 'LogViewer'],
    },
  })
}

test('labels an initial log fetch error as a fetch failure', async () => {
  renderMachineLogs()

  expect(await screen.findByText('Failed to Fetch Logs')).toBeInTheDocument()
  expect(screen.queryByText('Disconnected')).not.toBeInTheDocument()
})

test('labels an error after receiving logs as a disconnect', async () => {
  streamState.logs = [{ msg: 'existing log' }]

  renderMachineLogs()

  expect(await screen.findByText('Disconnected')).toBeInTheDocument()
  expect(screen.queryByText('Failed to Fetch Logs')).not.toBeInTheDocument()
})

const container = (spec: ContainerStatusSpec): Resource<ContainerStatusSpec> => ({
  metadata: { id: 'web' },
  spec,
})

test('waits for a Talos container that has not started yet, without streaming', async () => {
  renderMachineLogs('taloscontainers-web', [container({ state: 'pending' })])

  expect(await screen.findByText('Waiting for web to start')).toBeInTheDocument()
  expect(screen.queryByText('Failed to Fetch Logs')).not.toBeInTheDocument()
  expect(streamState.opened).toBe(0)
})

test('streams a Talos container that is running', async () => {
  renderMachineLogs('taloscontainers-web', [container({ state: 'running' })])

  expect(await screen.findByText('Failed to Fetch Logs')).toBeInTheDocument()
  expect(screen.queryByText('Waiting for web to start')).not.toBeInTheDocument()
  expect(streamState.opened).toBe(1)
})

// Talos keeps a container's log across restarts, so a restart has one to show
test('streams a Talos container that is starting again after a restart', async () => {
  renderMachineLogs('taloscontainers-web', [container({ state: 'starting', restartCount: 3 })])

  expect(await screen.findByText('Failed to Fetch Logs')).toBeInTheDocument()
  expect(streamState.opened).toBe(1)
})

const virtualMachine = (
  powerState: VirtualMachinePowerState,
): Resource<VirtualMachineStatusSpec> => ({
  metadata: { id: 'pos-gateway' },
  spec: { stage: 'ready', powerState },
})

const serialLogAbsent = () =>
  new RequestError('serial log file is absent', { code: Code.NOT_FOUND })

test('streams a VM serial log by its name, with the VM log kind', async () => {
  renderMachineLogs('vm:pos-gateway', [], [virtualMachine('running')])

  await screen.findByText('Failed to Fetch Logs')
  expect(streamState.params).toMatchObject({
    namespace: 'system',
    id: 'pos-gateway',
    kind: LogKind.LOG_KIND_VM,
  })
})

test('waits for a VM that has no serial log yet', async () => {
  streamState.err = serialLogAbsent()

  renderMachineLogs('vm:pos-gateway', [], [virtualMachine('stopped')])

  expect(await screen.findByText('No serial log from pos-gateway yet')).toBeInTheDocument()
  expect(screen.queryByText('Failed to Fetch Logs')).not.toBeInTheDocument()
})

test('asks again for a missing serial log when the VM starts', async () => {
  streamState.err = serialLogAbsent()

  const { rerender } = renderMachineLogs('vm:pos-gateway', [], [virtualMachine('stopped')])

  await screen.findByText('No serial log from pos-gateway yet')
  expect(streamState.opened).toBe(1)

  await rerender({ virtualMachines: [virtualMachine('running')] })
  await nextTick()

  expect(streamState.opened).toBe(2)
})
