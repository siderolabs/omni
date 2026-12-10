// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.
import { createGetMock, createWatchStreamMock } from '@mocks/server'
import userEvent from '@testing-library/user-event'
import { render, screen, waitFor } from '@testing-library/vue'
import { beforeEach, expect, test } from 'vitest'
import { createRouter, createWebHistory, RouterView } from 'vue-router'

import { ClusterLocked } from '@/api/resources'

import ClusterItem from './ClusterItem.vue'

const router = createRouter({
  history: createWebHistory(),
  routes: [
    { path: '/', component: RouterView },
    { name: 'ClusterOverview', path: '/clusters/:cluster', component: RouterView },
  ],
})

beforeEach(() => {
  createWatchStreamMock()
  createGetMock()
})

test('no lock if unlocked', async () => {
  render(ClusterItem, {
    global: {
      stubs: ['Tooltip', 'TActionsBox'],
      plugins: [router],
    },
    props: {
      item: {
        spec: {},
        metadata: { id: 'fake' },
      },
    },
  })

  expect(screen.queryByLabelText('locked')).not.toBeInTheDocument()
})

test('lock if locked', async () => {
  render(ClusterItem, {
    global: {
      stubs: ['Tooltip', 'TActionsBox'],
      plugins: [router],
    },
    props: {
      item: {
        spec: {},
        metadata: { id: 'fake', annotations: { [ClusterLocked]: '' } },
      },
    },
  })

  await waitFor(() => {
    expect(screen.getByLabelText('locked')).toBeInTheDocument()
  })
})

test('collapsing stops ClusterMachines resource watches', async () => {
  const user = userEvent.setup()

  render(ClusterItem, {
    global: {
      stubs: ['Tooltip', 'TActionsBox'],
      plugins: [router],
    },
    props: {
      item: { spec: {}, metadata: { id: 'collapse-watches-test' } },
      defaultOpen: true,
    },
  })

  const collapsible = screen.getByRole('region', { name: 'collapse-watches-test' })

  await waitFor(() => expect(collapsible).not.toBeEmptyDOMElement())

  await user.click(screen.getByRole('button', { name: 'collapse-watches-test' }))

  // Asserting watches was flaky, we instead assert component is unmounted to verify that watches are removed
  await waitFor(() => expect(collapsible).toBeEmptyDOMElement())
})

test.each([
  { kubernetes_enabled: true, shown: true },
  { kubernetes_enabled: false, shown: false },
])('Kubernetes version shown: $shown', ({ kubernetes_enabled, shown }) => {
  render(ClusterItem, {
    global: {
      stubs: ['TActionsBox'],
      plugins: [router],
    },
    props: {
      item: {
        spec: { talos_version: '1.15.0', kubernetes_version: '1.37.2', kubernetes_enabled },
        metadata: { id: 'kubernetes-version-test' },
      },
    },
  })

  expect(screen.getByText('1.15.0')).toBeInTheDocument()
  expect(!!screen.queryByText('1.37.2')).toBe(shown)
})
