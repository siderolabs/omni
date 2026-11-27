// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.
import type { StatusAppearance } from '@/components/Status/StatusPill.vue'

/** The name shown for a container state. */
export function stateName(state?: string) {
  switch (state) {
    case 'pending':
      return 'Pending'
    case 'pulling':
      return 'Pulling'
    case 'starting':
      return 'Starting'
    case 'running':
      return 'Running'
    case 'exited':
      return 'Exited'
    case 'backoff':
      return 'Backoff'
    case 'stopping':
      return 'Stopping'
    case 'completed':
      return 'Completed'
    // completed's new name in Talos #14823
    case 'succeeded':
      return 'Succeeded'
    case 'failed':
      return 'Failed'
    case undefined:
    case '':
      return 'Unknown'
    // a state newer than this list reads as Talos says it
    default:
      return state
  }
}

/**
 * The pill for a container state. States changing as expected are in progress, which is info.
 * A container still running or settling while Talos reports it degraded needs attention.
 */
export function stateAppearance(state?: string, health?: string): StatusAppearance {
  switch (state) {
    case 'pending':
      return health === 'degraded'
        ? { tone: 'warning', glyph: 'warning' }
        : { tone: 'info', glyph: 'waiting' }
    case 'pulling':
    case 'starting':
    case 'stopping':
      return health === 'degraded'
        ? { tone: 'warning', glyph: 'warning' }
        : { tone: 'info', glyph: 'working' }
    case 'running':
    case 'completed':
    case 'succeeded':
      return health === 'degraded'
        ? { tone: 'warning', glyph: 'warning' }
        : { tone: 'success', glyph: 'success' }
    case 'exited':
    case 'backoff':
    case 'failed':
      return { tone: 'danger', glyph: 'danger' }
    default:
      return { tone: 'info', glyph: 'unknown' }
  }
}

/** The name shown for a container's health rollup. */
export function healthName(health?: string) {
  switch (health) {
    case 'healthy':
      return 'Healthy'
    case 'degraded':
      return 'Degraded'
    case 'pending':
      return 'Pending'
    case 'pulling':
      return 'Pulling'
    case undefined:
    case '':
      return 'Unknown'
    // a health newer than this list reads as Talos says it
    default:
      return health
  }
}

/** The glyph and tone of a health rollup, matching the pills: degraded needs a look, pending and pulling are in progress. */
export function healthAppearance(health?: string): StatusAppearance {
  switch (health) {
    case 'healthy':
      return { tone: 'success', glyph: 'success' }
    case 'degraded':
      return { tone: 'warning', glyph: 'warning' }
    case 'pending':
      return { tone: 'info', glyph: 'waiting' }
    case 'pulling':
      return { tone: 'info', glyph: 'working' }
    default:
      return { tone: 'info', glyph: 'unknown' }
  }
}

/**
 * The tone of a container's error: a container that still runs while its error stands (a failing
 * health check) needs attention, as its pill says; anything else with an error has failed.
 */
export function errorTone(state?: string, health?: string) {
  return stateAppearance(state, health).tone === 'warning' ? 'warning' : 'danger'
}
