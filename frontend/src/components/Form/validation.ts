// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.
import { type OutputUnit, type Schema, Validator } from '@cfworker/json-schema'
import type { JsonSchema } from '@jsonforms/core'
import type { ErrorObject } from 'ajv'

// Keywords whose errors only say that something below them failed. The failure underneath is reported
// as its own error, so these would only repeat it on the parent control.
const summaryKeywords = new Set([
  '$ref',
  'properties',
  'patternProperties',
  'items',
  'prefixItems',
  'additionalItems',
])

// The validator reports a missing property only in the message, at the location of the object.
const missingPropertyRegexp = /required property "(.+)"\.$/

function toErrorObject(unit: OutputUnit): ErrorObject {
  // Locations are URI-encoded JSON pointers starting at '#', which JSONForms reads without the '#'.
  const instancePath = decodeURIComponent(unit.instanceLocation.slice(1))
  const schemaPath = unit.keywordLocation

  if (unit.keyword === 'required') {
    const missingProperty = missingPropertyRegexp.exec(unit.error)?.[1]

    if (missingProperty !== undefined) {
      return {
        keyword: 'required',
        instancePath,
        schemaPath,
        params: { missingProperty },
        message: 'property is required',
      }
    }
  }

  return { keyword: unit.keyword, instancePath, schemaPath, params: {}, message: unit.error }
}

/**
 * Returns a function that validates data against the schema and returns the errors as JSONForms
 * `ErrorObject`s. The schema is interpreted rather than compiled with `new Function`, so it works under
 * Omni's CSP.
 */
export function createValidator(schema: JsonSchema) {
  // Returns no errors for a schema the validator cannot follow: one with a duplicate $id fails here, one
  // with an unresolvable $ref only when validating.
  let validator: Validator

  try {
    // Both types describe the same parsed JSON; JSONForms types `type` as any string, this validator as
    // the known type names.
    validator = new Validator(schema as Schema, '2020-12', false)
  } catch {
    return () => []
  }

  return (data: unknown): ErrorObject[] => {
    try {
      return validator
        .validate(data)
        .errors.filter((unit) => !summaryKeywords.has(unit.keyword))
        .map(toErrorObject)
    } catch {
      return []
    }
  }
}
