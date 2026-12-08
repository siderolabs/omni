// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.
import { describe, expect, test } from 'vitest'

import { fitTabs } from './fitTabs'

// Five tabs 50 wide with gaps of 10: all of them take 290, More is 40
const base = { widths: [50, 50, 50, 50, 50], gap: 10, moreWidth: 40, current: 0 }

describe('fitTabs', () => {
  test('shows every tab when they all fit', () => {
    expect(fitTabs({ ...base, available: 290 })).toEqual([0, 1, 2, 3, 4])
  })

  test('shows as many as fit beside More', () => {
    // Three tabs (170) + gap + More (40) = 220
    expect(fitTabs({ ...base, available: 220 })).toEqual([0, 1, 2])
    expect(fitTabs({ ...base, available: 219 })).toEqual([0, 1])
  })

  test('counts room for More even when only the last tab is left out', () => {
    // Four tabs + More = 280, so a row of 285 can't hold all five but holds four
    expect(fitTabs({ ...base, available: 285 })).toEqual([0, 1, 2, 3])
  })

  test('puts the current tab in the last visible slot', () => {
    expect(fitTabs({ ...base, available: 220, current: 4 })).toEqual([0, 1, 4])
  })

  test('leaves a current tab that already fits where it is', () => {
    expect(fitTabs({ ...base, available: 220, current: 1 })).toEqual([0, 1, 2])
  })

  test('fits around a wide current tab', () => {
    // Two tabs and the 120-wide current one take 240, and 290 with More: one more tab goes
    const widths = [50, 50, 50, 50, 120]

    expect(fitTabs({ ...base, widths, available: 260, current: 4 })).toEqual([0, 4])
  })

  test('keeps the current tab when nothing else fits', () => {
    expect(fitTabs({ ...base, available: 60, current: 3 })).toEqual([3])
    expect(fitTabs({ ...base, available: 60, current: -1 })).toEqual([])
  })
})
