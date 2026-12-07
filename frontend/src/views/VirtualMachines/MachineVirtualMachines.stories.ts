// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.
import { createWatchStreamHandler } from '@mocks/helpers'
import type { Meta, StoryObj } from '@storybook/vue3-vite'
import { delay, http, HttpResponse } from 'msw'

import type { Resource } from '@/api/grpc'
import type { GetRequest, GetResponse } from '@/api/omni/resources/resources.pb'
import type { ClusterPermissionsSpec } from '@/api/omni/specs/virtual.pb'
import {
  ClusterPermissionsType,
  TalosHypervisorNamespace,
  TalosVirtualMachineLifecycleID,
  TalosVirtualMachineLifecycleType,
  TalosVirtualMachinePowerOverrideType,
  TalosVirtualMachineSpecType,
  TalosVirtualMachineStatusType,
  VirtualNamespace,
} from '@/api/resources'
import type {
  VirtualMachineLifecycleSpec,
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

const lifecycleHandler = (spec: VirtualMachineLifecycleSpec = {}) =>
  watchHandler(TalosVirtualMachineLifecycleType, [{ id: TalosVirtualMachineLifecycleID, spec }])

const clusterPermissionsHandler = (canPowerVirtualMachines: boolean) =>
  http.post<never, GetRequest, GetResponse>(
    '/omni.resources.ResourceService/Get',
    async ({ request }) => {
      const { id, type, namespace } = await request.clone().json()

      if (type !== ClusterPermissionsType || namespace !== VirtualNamespace) return

      return HttpResponse.json({
        body: JSON.stringify({
          metadata: { namespace, type, id },
          spec: { can_power_virtual_machines: canPowerVirtualMachines },
        } satisfies Resource<ClusterPermissionsSpec>),
      })
    },
  )

// Talos answers at once and the VM changes state later, so the mock just answers
const powerHandlers = ['Start', 'Stop', 'Reboot'].map((method) =>
  http.post(`/machine.HypervisorService/${method}`, async () => {
    await delay()

    return HttpResponse.json({})
  }),
)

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
  {
    // Asked to shut down, which a guest with no OS never does
    id: 'blank-installer',
    inStateFor: 3 * 60,
    status: {
      stage: 'pending',
      powerState: 'running',
      error:
        "the guest has been asked to power itself off and has not done so yet; stop the virtual machine again with force to power it off without the guest's cooperation. Its disks stay held until it is off",
    },
    spec: spec(2, 4, { agent: false }),
    override: { powerState: 'stopped', stopRequest: 'graceful/2' },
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
    msw.use(
      ...virtualMachineHandlers([]),
      lifecycleHandler(),
      clusterPermissionsHandler(true),
      ...powerHandlers,
    )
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

/** No access to change the cluster, so no menus. Its own cluster, as permissions are cached by it. */
export const ReadOnly: Story = {
  args: { clusterId: 'read-only' },
  beforeEach({ msw }) {
    msw.use(...virtualMachineHandlers(virtualMachines), clusterPermissionsHandler(false))
  },
}

/** The host has started stopping its VMs, so the menus are gone until it's back */
export const HostShuttingDown: Story = {
  beforeEach({ msw }) {
    msw.use(
      ...virtualMachineHandlers(virtualMachines),
      lifecycleHandler({ shutdownDeadline: new Date(Date.now() + 60_000).toISOString() }),
    )
  },
}

export const NoVirtualMachines: Story = {}

export const UnsupportedTalos: Story = {
  parameters: { talosVersion: '1.14.5' },
}
