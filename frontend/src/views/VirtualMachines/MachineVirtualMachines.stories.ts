// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.
import { createWatchStreamHandler } from '@mocks/helpers'
import type { Meta, StoryObj } from '@storybook/vue3-vite'

import {
  TalosHypervisorNamespace,
  TalosVirtualMachinePowerOverrideType,
  TalosVirtualMachineSpecType,
  TalosVirtualMachineStatusType,
} from '@/api/resources'
import type {
  VirtualMachinePowerOverrideSpec,
  VirtualMachineSpecSpec,
  VirtualMachineStatusSpec,
} from '@/api/talos/hypervisor.pb'
import { provideMachineVirtualMachines } from '@/views/VirtualMachines/lib/machineVirtualMachines'

import MachineVirtualMachines from './MachineVirtualMachines.vue'

const machineId = 'machine'

const GiB = 2 ** 30

/** A mocked virtual machine: what Talos observes, its config, and a temporary power override. */
interface MockVirtualMachine {
  id: string
  status: VirtualMachineStatusSpec
  spec: VirtualMachineSpecSpec
  override?: VirtualMachinePowerOverrideSpec
  /** How long the VM has been in its state, in seconds. */
  inStateFor: number
}

const ago = (seconds: number) => new Date(Date.now() - seconds * 1000).toISOString()

const watchHandler = <T>(type: string, resources: { id: string; spec: T }[]) =>
  createWatchStreamHandler<T>({
    expectedOptions: { namespace: TalosHypervisorNamespace, type },
    initialResources: resources.map(({ id, spec }) => ({
      metadata: { id, namespace: TalosHypervisorNamespace, type },
      spec,
    })),
  }).handler

const virtualMachineHandlers = (vms: MockVirtualMachine[]) => [
  watchHandler(
    TalosVirtualMachineStatusType,
    vms.map(({ id, status, inStateFor }) => ({
      id,
      spec: { ...status, stateSince: ago(inStateFor) },
    })),
  ),
  watchHandler(
    TalosVirtualMachineSpecType,
    vms.map(({ id, spec }) => ({ id, spec })),
  ),
  watchHandler(
    TalosVirtualMachinePowerOverrideType,
    vms.flatMap(({ id, override }) => (override ? [{ id, spec: override }] : [])),
  ),
]

const spec = (
  cpus: number,
  memoryGiB: number,
  { agent = true, serial = true } = {},
): VirtualMachineSpecSpec => ({
  cpu: { count: cpus },
  memory: { size: memoryGiB * GiB },
  powerState: 'running',
  console: { serial },
  guest: { agent: { enabled: agent } },
})

// The VMs of the January frames
const virtualMachines: MockVirtualMachine[] = [
  {
    id: 'pos-gateway',
    inStateFor: 9 * 86400 + 2 * 3600,
    status: { stage: 'ready', powerState: 'running', addresses: ['10.20.0.11/24'] },
    spec: spec(2, 4),
  },
  {
    id: 'camera-nvr',
    inStateFor: 9 * 86400 + 2 * 3600,
    status: {
      stage: 'ready',
      powerState: 'running',
      addresses: ['10.20.0.12/24', 'fd00:20::12/64'],
    },
    spec: spec(4, 8),
  },
  {
    id: 'legacy-erp',
    inStateFor: 9 * 86400 + 2 * 3600,
    status: { stage: 'ready', powerState: 'running' },
    spec: spec(4, 16, { agent: false }),
  },
  {
    id: 'win-kiosk',
    inStateFor: 2 * 3600 + 14 * 60,
    status: { stage: 'ready', powerState: 'stopped' },
    // No serial console, so no Serial log
    spec: spec(2, 4, { serial: false }),
    override: { powerState: 'stopped', stopRequest: 'graceful/1' },
  },
  {
    id: 'build-runner',
    inStateFor: 60,
    status: { stage: 'pending', powerState: 'unknown', error: 'waiting for disk root' },
    spec: spec(8, 16),
  },
  {
    id: 'scada-hmi',
    inStateFor: 6 * 60,
    status: {
      stage: 'error',
      powerState: 'unknown',
      error: 'disk system: image hmi-2025.4.qcow2 not found in content library default',
    },
    spec: spec(2, 4),
  },
]

const meta: Meta<typeof MachineVirtualMachines> = {
  component: MachineVirtualMachines,
  args: { clusterId: 'cluster', machineId },
  // The machine page provides the VM status watch; stand in for it, with the Talos version from
  // the story's parameters.
  decorators: [
    (story, { parameters }) => ({
      components: { story },
      setup() {
        provideMachineVirtualMachines(machineId, parameters.talosVersion ?? '1.15.0')
      },
      template: '<story />',
    }),
  ],
  beforeEach({ msw }) {
    msw.use(...virtualMachineHandlers([]))
  },
}

export default meta
type Story = StoryObj<typeof meta>

export const Default: Story = {
  beforeEach({ msw }) {
    msw.use(...virtualMachineHandlers(virtualMachines))
  },
}

/** A phone's width, where the rows stack */
export const Narrow: Story = {
  ...Default,
  globals: { viewport: { value: 'mobile2', isRotated: false } },
}

export const NoVirtualMachines: Story = {}

export const UnsupportedTalos: Story = {
  parameters: { talosVersion: '1.14.5' },
}
