// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

import { SemVer } from 'semver'
import { beforeEach, describe, expect, test, vi } from 'vitest'

import { Runtime } from '@/api/common/omni.pb'
import { RequestError } from '@/api/fetch.pb'
import { Code } from '@/api/google/rpc/code.pb'
import { ResourceService } from '@/api/grpc'
import { ClusterConfigVersionContractType, DefaultNamespace } from '@/api/resources'
import { majorMinorVersion } from '@/methods'
import {
  appliedVersionContracts,
  parseVersionContract,
  setVersionContract,
  versionContractRange,
} from '@/methods/versionContract'

vi.mock('@/api/grpc', () => ({
  ResourceService: { Get: vi.fn(), Create: vi.fn(), Update: vi.fn() },
}))

vi.mock('@/api/options', () => ({
  withRuntime: vi.fn((runtime: Runtime) => ({ runtime })),
}))

describe('parseVersionContract', () => {
  test.each`
    version      | expected
    ${'v1.14'}   | ${'1.14.0'}
    ${'v1.14.1'} | ${'1.14.0'}
    ${'1.12.0'}  | ${'1.12.0'}
    ${''}        | ${undefined}
    ${undefined} | ${undefined}
  `('$version', ({ version, expected }) => {
    expect(parseVersionContract(version)?.version).toBe(expected)
  })
})

describe('versionContractRange', () => {
  test.each`
    initial   | talos     | floor        | expected
    ${'1.12'} | ${'1.14'} | ${undefined} | ${['1.14', '1.13', '1.12']}
    ${'1.12'} | ${'1.12'} | ${undefined} | ${['1.12']}
    ${'1.12'} | ${'1.16'} | ${'1.15'}    | ${['1.16', '1.15']}
    ${'1.15'} | ${'1.15'} | ${'1.15'}    | ${['1.15']}
  `('$initial to $talos with floor $floor', ({ initial, talos, floor, expected }) => {
    const range = versionContractRange(
      parseVersionContract(initial)!,
      parseVersionContract(talos)!,
      parseVersionContract(floor),
    )

    expect(range.map(majorMinorVersion)).toEqual(expected)
  })
})

describe('appliedVersionContracts', () => {
  test('groups the machines oldest first, leaving out the ones without an applied config', () => {
    const groups = appliedVersionContracts([
      { metadata: { id: 'a' }, spec: { version_contract: 'v1.14' } },
      { metadata: { id: 'b' }, spec: {} },
      { metadata: { id: 'c' }, spec: { version_contract: 'v1.12' } },
      { metadata: { id: 'd' }, spec: { version_contract: 'v1.12' } },
    ])

    expect(groups.map((group) => [majorMinorVersion(group.contract), group.machines])).toEqual([
      ['1.12', ['c', 'd']],
      ['1.14', ['a']],
    ])
  })
})

describe('setVersionContract', () => {
  const metadata = {
    namespace: DefaultNamespace,
    type: ClusterConfigVersionContractType,
    id: 'talos-default',
  }

  beforeEach(() => {
    vi.mocked(ResourceService.Get).mockReset()
    vi.mocked(ResourceService.Create).mockReset()
    vi.mocked(ResourceService.Update).mockReset()
  })

  test('creates the resource when the cluster has none', async () => {
    vi.mocked(ResourceService.Get).mockRejectedValue(
      Object.assign(new RequestError('not found'), { code: Code.NOT_FOUND }),
    )

    await setVersionContract('talos-default', new SemVer('1.14.0'))

    expect(ResourceService.Create).toHaveBeenCalledWith(
      { metadata, spec: { version: 'v1.14' } },
      { runtime: Runtime.Omni },
    )
    expect(ResourceService.Update).not.toHaveBeenCalled()
  })

  test('updates the existing resource at its version', async () => {
    vi.mocked(ResourceService.Get).mockResolvedValue({
      metadata: { ...metadata, version: '3' },
      spec: { version: 'v1.12' },
    })

    await setVersionContract('talos-default', new SemVer('1.14.0'))

    expect(ResourceService.Update).toHaveBeenCalledWith(
      { metadata: { ...metadata, version: '3' }, spec: { version: 'v1.14' } },
      '3',
      { runtime: Runtime.Omni },
    )
    expect(ResourceService.Create).not.toHaveBeenCalled()
  })

  test('returns other errors as they are', async () => {
    vi.mocked(ResourceService.Get).mockRejectedValue(new Error('unavailable'))

    await expect(setVersionContract('talos-default', new SemVer('1.14.0'))).rejects.toThrow(
      'unavailable',
    )
    expect(ResourceService.Create).not.toHaveBeenCalled()
  })
})
