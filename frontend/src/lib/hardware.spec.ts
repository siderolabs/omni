// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.
import { describe, expect, test } from 'vitest'

import { formatMemory, formatProcessors, getMemoryTotalBytes } from './hardware'

const GiB = 1024 * 1024 * 1024

const modules = [{ size_mb: 8192 }, { size_mb: 0 }, { size_mb: 8192 }]
const kernel = String(15 * GiB)

describe('getMemoryTotalBytes', () => {
  test('prefers the kernel total', () => {
    expect(getMemoryTotalBytes({ memory_modules: modules, memory_total_bytes: kernel })).toBe(
      15 * GiB,
    )
  })

  test('falls back to the memory modules', () => {
    expect(getMemoryTotalBytes({ memory_modules: modules })).toBe(16 * GiB)
  })

  test('is zero without any memory information', () => {
    expect(getMemoryTotalBytes()).toBe(0)
    expect(getMemoryTotalBytes({})).toBe(0)
  })
})

describe('formatMemory', () => {
  test('puts the modules after the kernel total', () => {
    expect(
      formatMemory({
        memory_modules: [{ size_mb: 8192, description: 'QEMU' }],
        memory_total_bytes: String(7.73 * GiB),
      }),
    ).toBe('7.73 GiB (8 GiB QEMU)')
  })

  test('counts identical modules', () => {
    expect(
      formatMemory({
        memory_modules: [
          { size_mb: 16384, description: 'Samsung' },
          { size_mb: 16384, description: 'Samsung' },
          { size_mb: 8192, description: 'Hynix' },
          { size_mb: 0, description: 'Empty slot' },
        ],
        memory_total_bytes: String(39 * GiB),
      }),
    ).toBe('39 GiB (2 × 16 GiB Samsung, 8 GiB Hynix)')
  })

  test('shows only the kernel total without modules', () => {
    expect(formatMemory({ memory_total_bytes: String(7.73 * GiB) })).toBe('7.73 GiB')
  })

  test('does not repeat a lone module without a description', () => {
    expect(formatMemory({ memory_modules: [{ size_mb: 8192 }] })).toBe('8 GiB')
  })

  test('keeps the module description on older Talos', () => {
    expect(formatMemory({ memory_modules: [{ size_mb: 8192, description: 'QEMU' }] })).toBe(
      '8 GiB (8 GiB QEMU)',
    )
  })

  test('is empty without any memory information', () => {
    expect(formatMemory({})).toBe('')
  })
})

describe('formatProcessors', () => {
  test('puts the model after the specs', () => {
    expect(
      formatProcessors({
        processors: [{ frequency: 2000, core_count: 4, description: 'QEMU pc-i440fx-11.1' }],
      }),
    ).toEqual(['2 GHz, 4 cores (QEMU pc-i440fx-11.1)'])
  })

  test('counts identical sockets', () => {
    expect(
      formatProcessors({
        processors: [
          { frequency: 2400, core_count: 16, description: 'Intel Xeon' },
          { frequency: 2400, core_count: 16, description: 'Intel Xeon' },
        ],
      }),
    ).toEqual(['2 × 2.4 GHz, 16 cores (Intel Xeon)'])
  })

  test('leaves out what is unknown', () => {
    expect(
      formatProcessors({
        processors: [{ core_count: 1 }, { description: ' Ampere ' }, {}],
      }),
    ).toEqual(['1 core', 'Ampere'])
  })
})
