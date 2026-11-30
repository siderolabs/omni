// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.
import { expect, test } from 'vitest'

import { formatSince } from '@/methods/time'

test.each([
  [41, '41s'],
  [3 * 60 + 12, '3m'],
  [3 * 3600 + 5 * 60, '3h 5m'],
  [2 * 3600, '2h'],
  [12 * 86400 + 6 * 3600 + 59, '12d 6h'],
  [-5, '0s'],
])('formatSince(%i seconds)', (seconds, expected) => {
  const now = new Date('2026-11-19T12:00:00Z')

  expect(formatSince(new Date(now.getTime() - seconds * 1000), now)).toBe(expected)
})
