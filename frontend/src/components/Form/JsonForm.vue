<!--
Copyright (c) 2026 Sidero Labs, Inc.

Use of this software is governed by the Business Source License
included in the LICENSE file.
-->
<script setup lang="ts">
import type { JsonSchema, Layout, Scoped, UISchemaElement } from '@jsonforms/core'
import {
  isBooleanControl,
  isDateControl,
  isDateTimeControl,
  isEnumControl,
  isIntegerControl,
  isNumberControl,
  isOneOfEnumControl,
  isStringControl,
  isTimeControl,
  rankWith,
  schemaTypeIs,
} from '@jsonforms/core'
import { JsonForms } from '@jsonforms/vue'
import { vanillaRenderers } from '@jsonforms/vue-vanilla'
import { type ErrorObject } from 'ajv'
import { computed } from 'vue'

import TAlert from '@/components/TAlert.vue'

import ArrayRenderer from './ArrayRenderer.vue'
import BooleanRenderer from './BooleanRenderer.vue'
import DateControlRenderer from './DateControlRenderer.vue'
import DateTimeControlRenderer from './DateTimeControlRenderer.vue'
import EnumOneOfRenderer from './EnumOneOfRenderer.vue'
import EnumRenderer from './EnumRenderer.vue'
import IntegerRenderer from './IntegerRenderer.vue'
import NumberRenderer from './NumberRenderer.vue'
import StringRenderer from './StringRenderer.vue'
import TimeControlRenderer from './TimeControlRenderer.vue'
import { createValidator } from './validation'

const onChange = (event: { data: Record<string, unknown>; errors: unknown }) => {
  modelValue.value = event.data
}

const renderers = [
  {
    renderer: BooleanRenderer,
    tester: rankWith(25, isBooleanControl),
  },
  {
    renderer: EnumOneOfRenderer,
    tester: rankWith(25, isOneOfEnumControl),
  },
  {
    renderer: EnumRenderer,
    tester: rankWith(25, isEnumControl),
  },
  {
    renderer: NumberRenderer,
    tester: rankWith(25, isNumberControl),
  },
  {
    renderer: IntegerRenderer,
    tester: rankWith(25, isIntegerControl),
  },
  {
    renderer: DateTimeControlRenderer,
    tester: rankWith(25, isDateTimeControl),
  },
  {
    renderer: StringRenderer,
    tester: rankWith(25, isStringControl),
  },
  {
    renderer: ArrayRenderer,
    tester: rankWith(25, schemaTypeIs('array')),
  },
  {
    renderer: DateControlRenderer,
    tester: rankWith(50, isDateControl),
  },
  {
    renderer: TimeControlRenderer,
    tester: rankWith(50, isTimeControl),
  },
  ...vanillaRenderers,
]

const { jsonSchema } = defineProps<{
  jsonSchema: string
}>()

const modelValue = defineModel<unknown>({ required: true })

const parsed = computed((): { schema: JsonSchema } | { error: string } => {
  try {
    return { schema: JSON.parse(jsonSchema) }
  } catch (e) {
    return { error: e instanceof Error ? e.message : String(e) }
  }
})

const schema = computed(() => ('schema' in parsed.value ? parsed.value.schema : undefined))

const validate = computed(() => schema.value && createValidator(schema.value))
const errors = computed<ErrorObject[]>(() => validate.value?.(modelValue.value) ?? [])

const uiSchema = computed(() => {
  if (!schema.value) {
    return
  }

  const layout: Layout = {
    type: 'VerticalLayout',
    elements: [],
  }

  for (const key in schema.value.properties) {
    if (schema.value.properties[key].type === 'null') {
      continue
    }

    layout.elements.push({
      type: 'Control',
      scope: `#/properties/${key}`,
    } as Scoped & UISchemaElement)
  }

  return layout
})
</script>

<template>
  <div>
    <div v-if="'error' in parsed" class="p-compact">
      <TAlert type="error" title="Invalid JSON Schema">{{ parsed.error }}</TAlert>
    </div>

    <JsonForms
      v-else-if="schema && uiSchema"
      :data="modelValue"
      :renderers="Object.freeze(renderers)"
      :schema="schema"
      :uischema="uiSchema"
      :additional-errors="errors"
      validation-mode="NoValidation"
      @change="onChange"
    />
  </div>
</template>

<style scoped>
@reference "../../index.css";

.vertical-layout {
  @apply flex flex-col divide-y divide-border-default;
}

.group {
  @apply m-tight rounded border border-border-strong;
}

.group > .group-item:not(:first-of-type) {
  @apply border-t border-border-default;
}

.group-label {
  @apply mt-snug -mb-1.5 ml-micro px-micro text-content-default;
}
</style>
