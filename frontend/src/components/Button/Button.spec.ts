// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.
import { fireEvent, render, screen } from '@testing-library/vue'
import { describe, expect, test, vi } from 'vitest'

import IconButton from './IconButton.vue'
import TButton from './TButton.vue'

describe('TButton', () => {
  test('blocks click and stops propagation when disabled', async () => {
    const onRowClick = vi.fn()
    const onButtonClick = vi.fn()

    render({
      components: { TButton },
      setup: () => ({ onRowClick, onButtonClick }),
      template: `
        <div @click="onRowClick">
          <TButton disabled @click="onButtonClick">Save</TButton>
        </div>
      `,
    })

    await fireEvent.click(screen.getByRole('button', { name: 'Save' }))

    expect(onButtonClick).not.toHaveBeenCalled()
    expect(onRowClick).not.toHaveBeenCalled()
  })
})

describe('IconButton', () => {
  test('blocks click and stops propagation when disabled', async () => {
    const onRowClick = vi.fn()
    const onButtonClick = vi.fn()

    render({
      components: { IconButton },
      setup: () => ({ onRowClick, onButtonClick }),
      template: `
        <div @click="onRowClick">
          <IconButton icon="delete" aria-label="delete" disabled @click="onButtonClick" />
        </div>
      `,
    })

    await fireEvent.click(screen.getByRole('button', { name: 'delete' }))

    expect(onButtonClick).not.toHaveBeenCalled()
    expect(onRowClick).not.toHaveBeenCalled()
  })
})
