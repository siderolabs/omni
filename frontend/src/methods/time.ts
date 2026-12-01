// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.
import {
  formatDate,
  formatDistanceToNowStrict,
  formatRFC7231,
  fromUnixTime,
  parseISO,
} from 'date-fns'

type DateInput = Date | string | number

export function relativeISO(input: DateInput) {
  return formatDistanceToNowStrict(normalizeDate(input), { addSuffix: true })
}

export function formatISO(input: DateInput, format = 'dd/MM/yyyy HH:mm:ss') {
  return formatDate(normalizeDate(input), format)
}

export function formatFullDateTime(input?: DateInput) {
  if (!input) return 'Never'

  return formatRFC7231(normalizeDate(input))
}

/** Time in a state, in at most two units: "12d 6h", "3h 5m", "3m", "41s". */
export function formatSince(from: DateInput, now: DateInput) {
  const seconds = Math.max(
    0,
    Math.floor((normalizeDate(now).getTime() - normalizeDate(from).getTime()) / 1000),
  )
  const days = Math.floor(seconds / 86400)
  const hours = Math.floor((seconds % 86400) / 3600)
  const minutes = Math.floor((seconds % 3600) / 60)

  if (days) return hours ? `${days}d ${hours}h` : `${days}d`
  if (hours) return minutes ? `${hours}h ${minutes}m` : `${hours}h`
  if (minutes) return `${minutes}m`

  return `${seconds}s`
}

function normalizeDate(input: DateInput) {
  if (input instanceof Date) return input
  if (typeof input === 'number') return fromUnixTime(input)

  return /^\d+$/.test(input) ? fromUnixTime(parseInt(input)) : parseISO(input)
}
