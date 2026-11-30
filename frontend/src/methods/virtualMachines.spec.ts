// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.
import { describe, expect, test } from 'vitest'

import { supportsVirtualMachines } from '@/methods/virtualMachines'

describe('supportsVirtualMachines', () => {
  test.each([
    ['1.15.0', true],
    ['v1.15.0-beta.1', true],
    ['1.16.2', true],
    ['1.14.6', false],
    [undefined, false],
    ['', false],
  ])('%s → %s', (version, expected) => {
    expect(supportsVirtualMachines(version)).toBe(expected)
  })
})
