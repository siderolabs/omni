<!--
Copyright (c) 2026 Sidero Labs, Inc.

Use of this software is governed by the Business Source License
included in the LICENSE file.
-->
<script setup lang="ts">
import type { ControlElement } from '@jsonforms/core'
import { Resolve } from '@jsonforms/core'
import type { RendererProps } from '@jsonforms/vue'
import { useJsonFormsControl } from '@jsonforms/vue'
import { computed } from 'vue'

import TInput from '../TInput/TInput.vue'
import ContentWrapper from './ContentWrapper.vue'

const props = defineProps<RendererProps<ControlElement>>()

const p = useJsonFormsControl(props)

const control = p.control

const schema = computed(() => {
  return Resolve.schema(props.schema, control.value.uischema.scope, control.value.rootSchema)
})

// Clamps a set value into the schema's range; an unset value stays unset.
const data = control.value.data

if (typeof data === 'number') {
  const { minimum = -Infinity, maximum = Infinity } = schema.value
  const clamped = Math.min(Math.max(data, minimum), maximum)

  if (clamped !== data) {
    p.handleChange(control.value.path, clamped)
  }
}
</script>

<template>
  <ContentWrapper :control="control">
    <TInput
      :id="control.id + '-input'"
      type="number"
      :step="0.1"
      :disabled="!control.enabled"
      :model-value="control.data"
      :min="schema.minimum"
      :max="schema.maximum"
      compact
      class="-my-tight min-w-56"
      @update:model-value="
        (value: number | '') => p.handleChange(control.path, value === '' ? undefined : value)
      "
    />
  </ContentWrapper>
</template>
