// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.
import { createWatchStreamHandler } from '@mocks/helpers'
import type { Meta, StoryObj } from '@storybook/vue3-vite'

import type { MachinePendingUpdatesSpec } from '@/api/omni/specs/omni.pb'
import { DefaultNamespace, MachinePendingUpdatesType } from '@/api/resources'

import UpdateVersionContractModal from './UpdateVersionContractModal.vue'

const pendingUpdatesHandler = (machines: string[]) =>
  createWatchStreamHandler<MachinePendingUpdatesSpec>({
    expectedOptions: {
      type: MachinePendingUpdatesType,
      namespace: DefaultNamespace,
    },
    initialResources: machines.map((id) => ({
      spec: {},
      metadata: { id, type: MachinePendingUpdatesType, namespace: DefaultNamespace },
    })),
  }).handler

const meta: Meta<typeof UpdateVersionContractModal> = {
  component: UpdateVersionContractModal,
  args: {
    open: true,
    clusterId: 'staging',
    locked: false,
    ready: true,
    talos: '1.14.1',
    initial: 'v1.12',
    current: 'v1.12',
  },
  beforeEach({ msw }) {
    msw.use(pendingUpdatesHandler([]))
  },
}

export default meta
type Story = StoryObj<typeof meta>

export const Unlocked: Story = {}

export const PendingUpdates: Story = {
  beforeEach({ msw }) {
    msw.use(pendingUpdatesHandler(['talos-5m0-sst']))
  },
}

export const TalosBelow114: Story = {
  args: {
    talos: '1.13.2',
  },
}

export const Locked: Story = {
  args: {
    locked: true,
  },
}

export const LockedAfterUpdate: Story = {
  args: {
    locked: true,
    current: 'v1.14',
    applied: 'v1.12',
  },
}

export const KubernetesDisabledFloor: Story = {
  args: {
    talos: '1.16.0',
    initial: 'v1.13',
    current: 'v1.15',
    floor: {
      contract: '1.15.0',
      requirement: 'Machines without Kubernetes need 1.15 or newer',
    },
  },
}
