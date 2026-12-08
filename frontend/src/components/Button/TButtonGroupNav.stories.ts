// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.
import { vueRouter } from '@mocks/vueRouter'
import type { Meta, StoryObj } from '@storybook/vue3-vite'
import { expect, within } from 'storybook/test'
import { RouterView } from 'vue-router'

import TButtonGroupNav from './TButtonGroupNav.vue'

const routes = ['current', 'patches', 'pending-updates', 'change-history'].map((path) => ({
  path: `/${path}`,
  component: RouterView,
}))

const meta: Meta<typeof TButtonGroupNav> = {
  component: TButtonGroupNav,
  decorators: [vueRouter(routes, { initialRoute: '/current' })],
  args: {
    label: 'Configuration',
    items: [
      { label: 'Current', to: '/current' },
      { label: 'Patches', to: '/patches' },
      { label: 'Pending Updates', to: '/pending-updates', disabled: true },
      { label: 'Change History', to: '/change-history' },
    ],
  },
  parameters: {
    layout: 'padded',
  },
}

export default meta
type Story = StoryObj<typeof meta>

export const Default: Story = {}

// Too narrow for the group, so it becomes a select
export const Phone: Story = {
  globals: { viewport: { value: 'mobile1', isRotated: false } },
  play: async ({ canvasElement }) => {
    await expect(await within(canvasElement).findByRole('combobox')).toHaveTextContent(
      /Configuration.*Current/,
    )
  },
}
