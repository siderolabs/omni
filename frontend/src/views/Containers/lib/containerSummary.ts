// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.
import type { Resource } from '@/api/grpc'
import type { ContainerStatusSpec } from '@/api/talos/containers.pb'

/** Talos's health rollups, worst first. */
const healthOrder = ['degraded', 'pending', 'pulling', 'healthy']

/** A container held back by an unmet gate: its first gate, and how many more. */
export interface WaitingContainer {
  id: string
  gate: string
  more: number
}

/** A health's row on the overview card. */
export interface ContainerHealthSummary {
  health: string
  count: number
  waiting: WaitingContainer[]
}

/**
 * A row per health, zeros included so the card keeps its height. A health Omni doesn't know, or
 * none, only shows when non-zero, after the known ones. Waiting containers are listed on the row
 * of their health.
 */
export function containerSummary(
  statuses: Resource<ContainerStatusSpec>[],
): ContainerHealthSummary[] {
  const rows = new Map(
    healthOrder.map((health) => [
      health,
      { health, count: 0, waiting: [] } as ContainerHealthSummary,
    ]),
  )

  // So each row's waiting containers come out by name
  const byName = statuses.toSorted((a, b) => a.metadata.id!.localeCompare(b.metadata.id!))

  for (const { metadata, spec } of byName) {
    const health = spec.health || ''
    const { waitingFor = [] } = spec

    let row = rows.get(health)
    if (!row) rows.set(health, (row = { health, count: 0, waiting: [] }))

    row.count++
    if (waitingFor.length) {
      row.waiting.push({ id: metadata.id!, gate: waitingFor[0], more: waitingFor.length - 1 })
    }
  }

  const known = [...rows.values()].slice(0, healthOrder.length)
  const others = [...rows.values()]
    .slice(healthOrder.length)
    .sort((a, b) => a.health.localeCompare(b.health))

  return [...known, ...others]
}
