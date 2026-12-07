// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.
import userEvent from '@testing-library/user-event'
import { render, screen } from '@testing-library/vue'
import { SemVer } from 'semver'
import { beforeEach, expect, test, vi } from 'vitest'
import { ref } from 'vue'

import { updateClusterLock } from '@/methods/cluster'
import { setVersionContract } from '@/methods/versionContract'
import { showError } from '@/notification'

import UpdateVersionContractModal from './UpdateVersionContractModal.vue'

const pendingUpdates = ref<unknown[]>([])
const pendingUpdatesLoading = ref(false)

vi.mock('@/methods/useResourceWatch', () => ({
  useResourceWatch: () => ({ data: pendingUpdates, loading: pendingUpdatesLoading }),
}))
vi.mock('@/methods/cluster', () => ({ updateClusterLock: vi.fn() }))
vi.mock('@/methods/versionContract', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@/methods/versionContract')>()),
  setVersionContract: vi.fn(),
}))
vi.mock('@/notification', () => ({ showError: vi.fn() }))

const calls: string[] = []

beforeEach(() => {
  vi.clearAllMocks()
  calls.length = 0
  pendingUpdates.value = []
  pendingUpdatesLoading.value = false

  vi.mocked(updateClusterLock).mockImplementation(async () => {
    calls.push('lock')
  })
  vi.mocked(setVersionContract).mockImplementation(async () => {
    calls.push('contract')
  })
})

const renderModal = (
  props: { locked?: boolean; ready?: boolean; current?: string; applied?: string } = {},
) =>
  render(UpdateVersionContractModal, {
    props: {
      open: true,
      clusterId: 'talos-default',
      locked: false,
      ready: true,
      talos: '1.14.1',
      initial: 'v1.12',
      current: 'v1.12',
      ...props,
    },
    global: {
      stubs: { ManagedByTemplatesWarning: true, RouterLink: { template: '<a><slot /></a>' } },
    },
  })

test('locks the cluster before it writes the version contract', async () => {
  const user = userEvent.setup()

  renderModal()

  await user.click(await screen.findByRole('button', { name: 'Lock and upgrade' }))

  expect(calls).toEqual(['lock', 'contract'])
  expect(updateClusterLock).toHaveBeenCalledWith('talos-default', true)
  expect(setVersionContract).toHaveBeenCalledWith('talos-default', new SemVer('1.14.0'))
})

test('writes only the version contract when the lock is turned off', async () => {
  const user = userEvent.setup()

  renderModal()

  await user.click(await screen.findByLabelText('Lock the cluster first'))
  await user.click(screen.getByRole('button', { name: 'Upgrade' }))

  expect(calls).toEqual(['contract'])
})

test.each([
  ['the cluster is not ready', { ready: false }, () => {}],
  ['a machine has pending updates', {}, () => (pendingUpdates.value = [{}])],
])('the lock is required when %s', async (_, props, setup) => {
  const user = userEvent.setup()

  setup()
  renderModal(props)

  expect(await screen.findByRole('checkbox', { name: 'Lock the cluster first' })).toBeDisabled()

  await user.click(screen.getByRole('button', { name: 'Lock and upgrade' }))

  expect(calls).toEqual(['lock', 'contract'])
})

test('a locked cluster is not locked again', async () => {
  const user = userEvent.setup()

  renderModal({ locked: true })

  await user.click(await screen.findByRole('button', { name: 'Upgrade' }))

  expect(calls).toEqual(['contract'])
})

test('a failed version contract write after the lock says the cluster stays locked', async () => {
  const user = userEvent.setup()

  vi.mocked(setVersionContract).mockRejectedValue(new Error('denied'))

  renderModal()

  await user.click(await screen.findByRole('button', { name: 'Lock and upgrade' }))

  expect(showError).toHaveBeenCalledWith(
    'Failed to Update the Talos Config Contract',
    'denied. The cluster stays locked.',
  )
})

test('a failed lock shows the error as it is', async () => {
  const user = userEvent.setup()

  vi.mocked(updateClusterLock).mockRejectedValue(new Error('denied'))

  renderModal()

  await user.click(await screen.findByRole('button', { name: 'Lock and upgrade' }))

  expect(showError).toHaveBeenCalledWith('Failed to Update the Talos Config Contract', 'denied')
  expect(setVersionContract).not.toHaveBeenCalled()
})

test('the lock choice waits for the pending updates', async () => {
  pendingUpdatesLoading.value = true

  renderModal()

  expect(await screen.findByRole('checkbox', { name: 'Lock the cluster first' })).toBeDisabled()
  expect(screen.getByRole('button', { name: 'Lock and upgrade' })).toBeDisabled()
})

test('links to the config contract docs', async () => {
  renderModal()

  expect(await screen.findByRole('link', { name: 'Talos config contracts' })).toHaveAttribute(
    'href',
    'https://docs.siderolabs.com/omni/cluster-management/manage-the-talos-config-contract',
  )
})

test('the current version contract cannot be confirmed', async () => {
  renderModal({ current: 'v1.14' })

  expect(await screen.findByRole('button', { name: 'Lock and upgrade' })).toBeDisabled()
})

test('an older version contract is a downgrade', async () => {
  const user = userEvent.setup()

  renderModal({ current: 'v1.14' })

  await user.click(await screen.findByRole('radio', { name: /1\.12/ }))
  await user.click(screen.getByRole('button', { name: 'Lock and downgrade' }))

  expect(setVersionContract).toHaveBeenCalledWith('talos-default', new SemVer('1.12.0'))
})

test('a locked cluster can go back to the version contract its machines run', async () => {
  const user = userEvent.setup()

  renderModal({ locked: true, current: 'v1.14', applied: 'v1.12' })

  await user.click(await screen.findByRole('radio', { name: /1\.12/ }))

  expect(screen.getByText(/generates the configs in the format the machines run now/)).toBeVisible()

  await user.click(screen.getByRole('button', { name: 'Downgrade' }))

  expect(calls).toEqual(['contract'])
})
