// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

export interface FitTabsInput {
  /** The width of each tab, in order. */
  widths: number[]
  /** The width the tabs have to fit in. */
  available: number
  /** The space between two tabs, and between the last tab and More. */
  gap: number
  /** The width of the More trigger. */
  moreWidth: number
  /** The tab of the current page, which always stays visible; -1 for none. */
  current: number
}

/**
 * Which tabs fit in a row, in order. When they don't all fit, the rest go into More: as many tabs
 * as fit before it, and the current tab takes the last visible slot rather than landing in More.
 */
export function fitTabs({ widths, available, gap, moreWidth, current }: FitTabsInput): number[] {
  const all = widths.map((_, i) => i)
  const rowWidth = (shown: number[]) =>
    shown.reduce((sum, i) => sum + widths[i], 0) + gap * Math.max(shown.length - 1, 0)

  if (rowWidth(all) <= available) return all

  for (let count = widths.length - 1; count > 0; count--) {
    const shown = current >= count ? [...all.slice(0, count - 1), current] : all.slice(0, count)

    if (rowWidth(shown) + gap + moreWidth <= available) return shown
  }

  // Not even one tab fits beside More: keep the current one anyway
  return current >= 0 ? [current] : []
}
