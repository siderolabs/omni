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

export function relativeISO(input: string) {
  return formatDistanceToNowStrict(parseISO(input), { addSuffix: true })
}

export function formatISO(input: string, format = 'dd/MM/yyyy HH:mm:ss') {
  return formatDate(parseISO(input), format)
}

export function formatFullDateTime(time?: string) {
  if (!time) return 'Never'

  const date = /^\d+$/.test(time) ? fromUnixTime(parseInt(time)) : parseISO(time)

  return formatRFC7231(date)
}

/** Time in a state, in at most two units: "12d 6h", "3h 5m", "3m", "41s". */
export function formatSince(from: Date, now: Date) {
  const seconds = Math.max(0, Math.floor((now.getTime() - from.getTime()) / 1000))
  const days = Math.floor(seconds / 86400)
  const hours = Math.floor((seconds % 86400) / 3600)
  const minutes = Math.floor((seconds % 3600) / 60)

  if (days) return hours ? `${days}d ${hours}h` : `${days}d`
  if (hours) return minutes ? `${hours}h ${minutes}m` : `${hours}h`
  if (minutes) return `${minutes}m`

  return `${seconds}s`
}
