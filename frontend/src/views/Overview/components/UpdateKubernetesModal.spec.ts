// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.
import { render, screen } from '@testing-library/vue'
import { beforeAll, expect, test, vi } from 'vitest'
import { ref } from 'vue'

import {
  ClusterType,
  KubernetesUpgradeStatusType,
  KubernetesVersionType,
  TalosVersionType,
} from '@/api/resources'

import UpdateKubernetesModal from './UpdateKubernetesModal.vue'

const k8sVersions = ['1.37.3', '1.37.4', '1.38.0-rc.0', '1.38.0-rc.1']

const resources: Record<string, unknown> = {
  [ClusterType]: { spec: { talos_version: '1.15.0-rc.0' } },
  [KubernetesUpgradeStatusType]: {
    spec: {
      last_upgrade_version: '1.37.4',
      upgrade_versions: ['1.37.3', '1.38.0-rc.0', '1.38.0-rc.1'],
    },
  },
  [KubernetesVersionType]: k8sVersions.map((version) => ({ spec: { version } })),
  [TalosVersionType]: [
    { spec: { version: '1.15.0-rc.0', compatible_kubernetes_versions: k8sVersions } },
  ],
}

vi.mock('@/methods/useResourceWatch', () => ({
  useResourceWatch: (opts: () => { resource: { type: string } }) => ({
    data: ref(resources[opts().resource.type]),
    loading: ref(false),
  }),
}))

beforeAll(() => {
  // jsdom does not implement scrollIntoView, which the modal calls for the selected version.
  Element.prototype.scrollIntoView = vi.fn()
})

test('pre-release Kubernetes versions are selectable', async () => {
  render(UpdateKubernetesModal, {
    props: { open: true, clusterName: 'talos-default' },
    global: { stubs: { ManagedByTemplatesWarning: true } },
  })

  const rc = await screen.findByRole('radio', { name: /1\.38\.0-rc\.1/ })

  expect(rc).not.toHaveAttribute('aria-disabled', 'true')
  expect(screen.queryByText(/No known Talos version supports/)).not.toBeInTheDocument()
})
