// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.
import { vueRouter } from '@mocks/vueRouter'
import type { Meta, StoryObj } from '@storybook/vue3-vite'
import { expect, userEvent, within } from 'storybook/test'
import { RouterView } from 'vue-router'

import TabNav from './TabNav.vue'

const routes = ['overview', 'containers', 'monitor', 'logs', 'configuration', 'system'].map(
  (path) => ({ path: `/${path}`, component: RouterView }),
)

const meta: Meta<typeof TabNav> = {
  component: TabNav,
  decorators: [vueRouter(routes, { initialRoute: '/overview' })],
  args: {
    label: 'Machine',
    items: [
      { label: 'Overview', to: '/overview', current: true },
      { label: 'Containers', to: '/containers', count: 4 },
      { label: 'Monitor', to: '/monitor' },
      { label: 'Logs', to: '/logs' },
      { label: 'Configuration', to: '/configuration', disabled: true },
      { label: 'System', to: '/system' },
    ],
  },
}

export default meta
type Story = StoryObj<typeof meta>

export const Default: Story = {}

export const Phone: Story = {
  globals: { viewport: { value: 'mobile2', isRotated: false } },
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement)

    await userEvent.click(await canvas.findByRole('button', { name: 'More tabs' }))

    const menu = within(canvasElement.ownerDocument.body)
    const system = await menu.findByRole('menuitem', { name: 'System' })

    await expect(system).toBeVisible()
    await expect(system).toHaveAttribute('href')
  },
}

export const CurrentTabInMore: Story = {
  globals: { viewport: { value: 'mobile2', isRotated: false } },
  decorators: [vueRouter(routes, { initialRoute: '/system' })],
  args: {
    items: meta.args!.items!.map((item) => ({ ...item, current: item.label === 'System' })),
  },
}
