// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

import pluralize from 'pluralize'
import prettyBytes from 'pretty-bytes'

import type {
  MachineStatusSpecHardwareStatus,
  MachineStatusSpecHardwareStatusProcessor,
} from '@/api/omni/specs/omni.pb'

const MiB = 1024 * 1024

function getModulesBytes(hardware?: MachineStatusSpecHardwareStatus) {
  return (hardware?.memory_modules ?? []).reduce(
    (total, module) => total + (module.size_mb ?? 0) * MiB,
    0,
  )
}

function getKernelBytes(hardware?: MachineStatusSpecHardwareStatus) {
  return Number(hardware?.memory_total_bytes || '0')
}

/**
 * The memory the Linux kernel sees (MemTotal), which Talos 1.15+ reports through its NUMA topology.
 * Falls back to the sum of the SMBIOS memory modules on older Talos.
 */
export function getMemoryTotalBytes(hardware?: MachineStatusSpecHardwareStatus) {
  return getKernelBytes(hardware) || getModulesBytes(hardware)
}

/** Counts identical entries, keeping the order they first appear in: `['a', 'b', 'a']` gives `['2 × a', 'b']`. */
function countIdentical(items: string[]) {
  const counts = new Map<string, number>()

  for (const item of items) counts.set(item, (counts.get(item) ?? 0) + 1)

  return [...counts].map(([item, count]) => (count > 1 ? `${count} × ${item}` : item))
}

function formatProcessor({
  frequency,
  core_count,
  description,
}: MachineStatusSpecHardwareStatusProcessor) {
  const specs: string[] = []

  if (frequency) specs.push(`${frequency / 1000} GHz`)
  if (core_count) specs.push(pluralize('core', core_count, true))

  const model = description?.trim()

  if (!specs.length) return model ?? ''

  return model ? `${specs.join(', ')} (${model})` : specs.join(', ')
}

/**
 * One entry per kind of processor, e.g. `2 GHz, 4 cores (QEMU pc-i440fx-11.1)`,
 * with identical sockets counted: `2 × 2.4 GHz, 16 cores (Intel Xeon)`.
 */
export function formatProcessors(hardware?: MachineStatusSpecHardwareStatus) {
  return countIdentical((hardware?.processors ?? []).map(formatProcessor).filter(Boolean))
}

/**
 * The total memory followed by the installed modules, e.g. `7.73 GiB (8 GiB QEMU)` or `62.8 GiB (4 × 16 GiB Samsung)`.
 * Empty when the machine reports no memory.
 */
export function formatMemory(hardware?: MachineStatusSpecHardwareStatus) {
  const total = getMemoryTotalBytes(hardware)

  if (!total) return ''

  const totalText = prettyBytes(total, { binary: true })

  const modulesText = countIdentical(
    (hardware?.memory_modules ?? [])
      .filter((module) => module.size_mb)
      .map(({ size_mb = 0, description }) =>
        [prettyBytes(size_mb * MiB, { binary: true }), description?.trim()]
          .filter(Boolean)
          .join(' '),
      ),
  ).join(', ')

  // older Talos has no kernel total, so a single module without a description would only repeat it
  if (!modulesText || modulesText === totalText) return totalText

  return `${totalText} (${modulesText})`
}
