// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.
import { createWatchStreamHandler } from '@mocks/helpers'
import { vueRouter } from '@mocks/vueRouter'
import type { Meta, StoryObj } from '@storybook/vue3-vite'
import { http, HttpResponse } from 'msw'
import { expect, userEvent, within } from 'storybook/test'
import { RouterView } from 'vue-router'

import type { Resource } from '@/api/grpc'
import type { GetRequest, GetResponse } from '@/api/omni/resources/resources.pb'
import {
  type MachineSetNodeSpec,
  type MachineSpec,
  type MachineStatusSpec,
  MachineStatusSpecPowerState,
} from '@/api/omni/specs/omni.pb'
import type { ClusterPermissionsSpec } from '@/api/omni/specs/virtual.pb'
import {
  ClusterPermissionsType,
  DefaultNamespace,
  LabelCluster,
  LabelIsManagedByStaticInfraProvider,
  MachineSetNodeType,
  MachineStatusType,
  MachineType,
  VirtualNamespace,
} from '@/api/resources'

import NodesHeader from './NodesHeader.vue'

const clusterId = 'prod-east'
const machineId = '00000303-c798-4da7-a410-f09abb48c8d8'

const handlers = ({
  staticInfraProvider = false,
  cluster = clusterId,
  hostname = 'talos-tpn-2s1',
} = {}) => [
  createWatchStreamHandler<MachineStatusSpec>({
    expectedOptions: { namespace: DefaultNamespace, type: MachineStatusType },
    initialResources: [
      {
        spec: { network: { hostname } },
        metadata: {
          namespace: DefaultNamespace,
          type: MachineStatusType,
          id: machineId,
          labels: { [LabelCluster]: cluster },
        },
      },
    ],
  }).handler,
  createWatchStreamHandler<MachineSpec>({
    expectedOptions: { namespace: DefaultNamespace, type: MachineType, id: machineId },
    initialResources: [
      {
        spec: { connected: true },
        metadata: {
          namespace: DefaultNamespace,
          type: MachineType,
          id: machineId,
          labels: staticInfraProvider ? { [LabelIsManagedByStaticInfraProvider]: '' } : {},
        },
      },
    ],
  }).handler,
  createWatchStreamHandler<MachineSetNodeSpec>({
    expectedOptions: { namespace: DefaultNamespace, type: MachineSetNodeType, id: machineId },
    initialResources: [
      {
        spec: {},
        metadata: { namespace: DefaultNamespace, type: MachineSetNodeType, id: machineId },
      },
    ],
  }).handler,
  http.post<never, GetRequest, GetResponse>(
    '/omni.resources.ResourceService/Get',
    async ({ request }) => {
      const { id, type, namespace } = await request.clone().json()

      if (type !== ClusterPermissionsType || namespace !== VirtualNamespace) return

      return HttpResponse.json({
        body: JSON.stringify({
          metadata: { namespace, type, id },
          spec: { can_reboot_machines: true, can_remove_machines: true },
        } satisfies Resource<ClusterPermissionsSpec>),
      })
    },
  ),
]

const meta: Meta<typeof NodesHeader> = {
  component: NodesHeader,
  decorators: [
    vueRouter([{ path: '/:cluster', name: 'ClusterOverview', component: RouterView }], {
      initialRoute: `/${clusterId}`,
    }),
  ],
  args: { clusterId, machineId, powerState: MachineStatusSpecPowerState.POWER_STATE_ON },
  beforeEach({ msw }) {
    msw.use(...handlers())
  },
}

export default meta
type Story = StoryObj<typeof meta>

/** A running machine: Power on is hidden, since it is already on. */
export const Default: Story = {}

/** A machine its static infra provider has powered off: only Power on and Remove make sense. */
export const PoweredOff: Story = {
  args: { powerState: MachineStatusSpecPowerState.POWER_STATE_OFF },
  beforeEach({ msw }) {
    msw.use(...handlers({ staticInfraProvider: true }))
  },
}

/** Omni can't power on a machine no static infra provider manages, so Power on never shows. */
export const PoweredOffWithoutProvider: Story = {
  args: { powerState: MachineStatusSpecPowerState.POWER_STATE_OFF },
}

/** When Omni can't tell, every power action that could apply shows. */
export const PowerStateUnknown: Story = {
  args: { powerState: MachineStatusSpecPowerState.POWER_STATE_UNSUPPORTED },
  beforeEach({ msw }) {
    msw.use(...handlers({ staticInfraProvider: true }))
  },
}

/** On a phone the actions move into one menu. */
export const Phone: Story = {
  globals: { viewport: { value: 'mobile2', isRotated: false } },
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement)

    await userEvent.click(await canvas.findByRole('button', { name: 'Machine actions' }))

    const menu = within(canvasElement.ownerDocument.body)

    await expect(await menu.findByRole('menuitem', { name: 'Shut down' })).toBeVisible()
  },
}

/** On a phone the cluster sits above the machine name, which wraps rather than being cut off. */
export const PhoneLongNames: Story = {
  globals: { viewport: { value: 'mobile2', isRotated: false } },
  args: { clusterId: 'virtual-machines-guest-os' },
  beforeEach({ msw }) {
    msw.use(
      ...handlers({
        cluster: 'virtual-machines-guest-os',
        hostname: 'virtual-machines-guest-os-control-planes-hr48nj',
      }),
    )
  },
}
