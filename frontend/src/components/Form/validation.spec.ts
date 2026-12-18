// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.
import { getControlPath } from '@jsonforms/core'
import { describe, expect, test } from 'vitest'

import { createValidator } from './validation'

const validate = createValidator({
  type: 'object',
  required: ['name', 'cpu'],
  properties: {
    name: { type: 'string', minLength: 3 },
    cpu: { type: 'integer', minimum: 1 },
    'disk/size': { type: 'integer' },
    disks: {
      type: 'array',
      items: { type: 'object', required: ['size'], properties: { size: { type: 'integer' } } },
    },
  },
})

describe('createValidator', () => {
  test('valid data has no errors', () => {
    expect(validate({ name: 'abc', cpu: 2 })).toEqual([])
  })

  test('errors land on the paths of the controls JSONForms renders', () => {
    const errors = validate({ name: 'ab', 'disk/size': 'big', disks: [{}] })

    expect(errors.map((e) => [getControlPath(e), e.message])).toEqual([
      ['cpu', 'property is required'],
      ['name', 'String is too short (2 < 3).'],
      ['disk/size', 'Instance type "string" is invalid. Expected "integer".'],
      ['disks.0.size', 'property is required'],
    ])
  })

  test('a schema with an unresolvable $ref yields no errors instead of throwing', () => {
    expect(createValidator({ $ref: '#/$defs/missing' })({})).toEqual([])
  })

  test('a schema with a duplicate $id yields no errors instead of throwing', () => {
    const schema = {
      properties: { a: { $id: 'https://example.com/x' }, b: { $id: 'https://example.com/x' } },
    }

    expect(createValidator(schema)({})).toEqual([])
  })
})
