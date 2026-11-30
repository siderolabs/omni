// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.
import prettyBytes from 'pretty-bytes'

import type { Resource } from '@/api/grpc'
import type {
  VirtualMachinePowerOverrideSpec,
  VirtualMachineSpecSpec,
  VirtualMachineStatusSpec,
} from '@/api/talos/hypervisor.pb'
import { formatSince } from '@/methods/time'
import {
  type VirtualMachineState,
  virtualMachineState,
} from '@/views/VirtualMachines/lib/virtualMachineStatus'

/** A virtual machine: what Talos observes about it, with what its config asks for. */
export interface VirtualMachineRow {
  id: string
  state: VirtualMachineState
  status: VirtualMachineStatusSpec
  /** The configured VM, read redacted: only its cloud-init payloads are hidden. */
  spec?: VirtualMachineSpecSpec
  /** A temporary start or stop, which lasts until the machine reboots. */
  override?: VirtualMachinePowerOverrideSpec
  /**
   * When Talos last changed the status. Close to when the VM entered its state, but a change of
   * its addresses or its config also moves it: the status has no transition time of its own.
   */
  since?: Date
}

/** Joins the resources by virtual machine: each one is named after the VM. */
export function virtualMachineRows(
  statuses: Resource<VirtualMachineStatusSpec>[],
  specs: Resource<VirtualMachineSpecSpec>[],
  overrides: Resource<VirtualMachinePowerOverrideSpec>[],
): VirtualMachineRow[] {
  const specById = new Map(specs.map((s) => [s.metadata.id, s.spec]))
  const overrideById = new Map(overrides.map((o) => [o.metadata.id, o.spec]))

  return statuses.map(({ metadata, spec: status }) => {
    const id = metadata.id!

    return {
      id,
      state: virtualMachineState(status),
      status,
      spec: specById.get(id),
      override: overrideById.get(id),
      since: metadata.updated ? new Date(metadata.updated) : undefined,
    }
  })
}

/** The configured memory, e.g. "4 GiB". */
export function memoryText({ spec }: Pick<VirtualMachineRow, 'spec'>) {
  const size = spec?.memory?.size

  return size ? prettyBytes(size, { binary: true }) : undefined
}

/** A running VM without the guest agent can't report its addresses, so the row says why. */
export function lacksGuestAgent({ state, spec }: Pick<VirtualMachineRow, 'state' | 'spec'>) {
  return state === 'running' && !!spec && !spec.guest?.agent?.enabled
}

/**
 * What a temporary power override says, when it differs from the config: "Stopped manually until
 * the machine reboots. Configured to run."
 */
export function overrideText({ override, spec }: Pick<VirtualMachineRow, 'override' | 'spec'>) {
  const overridden = override?.powerState
  const configured = spec?.powerState

  if (!overridden || overridden === configured) return

  const now =
    overridden === 'stopped'
      ? 'Stopped manually until the machine reboots.'
      : 'Started manually until the machine reboots.'

  switch (configured) {
    case 'running':
      return `${now} Configured to run.`
    case 'stopped':
      return `${now} Configured to stay stopped.`
    default:
      return now
  }
}

/**
 * A row's numbers as one phrase, for a stacked row where they have no column headers: "2 vCPU,
 * 4 GiB, 10.20.0.11/24, 9d 2h in this state".
 */
export function rowSummary(row: VirtualMachineRow, now: Date) {
  const cpus = row.spec?.cpu?.count

  return [
    cpus && `${cpus} vCPU`,
    memoryText(row),
    ...(row.status.addresses ?? []),
    lacksGuestAgent(row) && 'no guest agent',
    row.since && `${formatSince(row.since, now)} in this state`,
  ]
    .filter(Boolean)
    .join(', ')
}
