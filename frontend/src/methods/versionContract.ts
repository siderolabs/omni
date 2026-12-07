// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

import { coerce, compare, lt, SemVer } from 'semver'

import { Runtime } from '@/api/common/omni.pb'
import { RequestError } from '@/api/fetch.pb'
import { Code } from '@/api/google/rpc/code.pb'
import type { Resource } from '@/api/grpc'
import { ResourceService } from '@/api/grpc'
import type { ClusterConfigVersionContractSpec } from '@/api/omni/specs/omni.pb'
import { withRuntime } from '@/api/options'
import { ClusterConfigVersionContractType, DefaultNamespace } from '@/api/resources'
import { majorMinorVersion } from '@/methods'

// A version contract is a Talos minor. It is held as a SemVer at X.Y.0, so semver compares it, and
// majorMinorVersion shows it.

// clusters created on an older one cannot change their version contract
export const minInitialVersionContract = '1.3.0'
export const kubernetesDisabledMinVersionContract = '1.15.0'
export const discoveryServiceMinVersionContract = '1.14.0'
export const rebootFreeVersionContract = '1.14.0'

// parseVersionContract returns the version contract of a version contract (v1.14) or of a Talos version (v1.14.1, 1.14.1).
export function parseVersionContract(version?: string) {
  const v = coerce(version)
  if (!v) return

  return new SemVer(`${v.major}.${v.minor}.0`)
}

// versionContractRange lists the version contracts from the Talos minor down to the initial one, skipping the ones below the floor.
export function versionContractRange(initial: SemVer, talos: SemVer, floor?: string | SemVer) {
  if (talos.major !== initial.major) return []

  const range: SemVer[] = []

  for (let minor = talos.minor; minor >= initial.minor; minor--) {
    const contract = new SemVer(`${talos.major}.${minor}.0`)

    if (floor && lt(contract, floor)) break

    range.push(contract)
  }

  return range
}

export interface AppliedVersionContract {
  contract: SemVer
  machines: string[]
}

// appliedVersionContracts groups the machines by the version contract of their applied config, oldest first.
// A machine without one hasn't applied a config yet, and is left out.
export function appliedVersionContracts(statuses: Resource<{ version_contract?: string }>[]) {
  const groups = new Map<string, AppliedVersionContract>()

  for (const status of statuses) {
    const contract = parseVersionContract(status.spec.version_contract)
    if (!contract) continue

    if (!groups.has(contract.version)) groups.set(contract.version, { contract, machines: [] })

    groups.get(contract.version)!.machines.push(status.metadata.id!)
  }

  return [...groups.values()].sort((a, b) => compare(a.contract, b.contract))
}

const versionContractValue = (contract: SemVer) => `v${majorMinorVersion(contract)}`

export async function setVersionContract(clusterID: string, contract: SemVer) {
  const metadata = {
    namespace: DefaultNamespace,
    type: ClusterConfigVersionContractType,
    id: clusterID,
  }

  let resource: Resource<ClusterConfigVersionContractSpec>

  try {
    resource = await ResourceService.Get(metadata, withRuntime(Runtime.Omni))
  } catch (e) {
    if (!(e instanceof RequestError) || e.code !== Code.NOT_FOUND) throw e

    await ResourceService.Create<Resource<ClusterConfigVersionContractSpec>>(
      { metadata, spec: { version: versionContractValue(contract) } },
      withRuntime(Runtime.Omni),
    )

    return
  }

  resource.spec.version = versionContractValue(contract)

  await ResourceService.Update(resource, resource.metadata.version, withRuntime(Runtime.Omni))
}
