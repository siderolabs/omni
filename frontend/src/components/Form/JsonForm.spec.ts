// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.
import { render, screen } from '@testing-library/vue'
import { expect, test } from 'vitest'

import JsonForm from './JsonForm.vue'

const validSchema = JSON.stringify({
  type: 'object',
  properties: { pool: { type: 'string', title: 'Pool' } },
})

test('renders the fields of a valid schema', () => {
  render(JsonForm, { props: { jsonSchema: validSchema, modelValue: {} } })

  expect(screen.getByText('Pool')).toBeInTheDocument()
  expect(screen.queryByText('Invalid JSON Schema')).not.toBeInTheDocument()
})

test('shows an error instead of the form when the schema is not valid JSON', async () => {
  const { rerender } = render(JsonForm, { props: { jsonSchema: validSchema, modelValue: {} } })

  await rerender({ jsonSchema: '{ "type": ' })

  expect(screen.getByText('Invalid JSON Schema')).toBeInTheDocument()
  expect(screen.queryByText('Pool')).not.toBeInTheDocument()
})
