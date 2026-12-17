<!--
Copyright (c) 2026 Sidero Labs, Inc.

Use of this software is governed by the Business Source License
included in the LICENSE file.
-->
<script setup lang="ts">
import type { ControlElement } from '@jsonforms/core'
import { composePaths, createDefaultValue, findUISchema, Resolve } from '@jsonforms/core'
import type { RendererProps } from '@jsonforms/vue'
import { DispatchRenderer, useJsonFormsArrayControl } from '@jsonforms/vue'
import { computed } from 'vue'

import IconButton from '../Button/IconButton.vue'
import TButton from '../Button/TButton.vue'
import Tooltip from '../Tooltip/Tooltip.vue'

const props = defineProps<RendererProps<ControlElement>>()

const p = useJsonFormsArrayControl(props)

const control = p.control

const childUiSchema = computed(() =>
  findUISchema(
    control.value.uischemas,
    control.value.schema,
    control.value.uischema.scope,
    control.value.path,
    undefined,
    control.value.uischema,
    control.value.rootSchema,
  ),
)

const arraySchema = computed(() => {
  return Resolve.schema(props.schema, control.value.uischema.scope, control.value.rootSchema)
})

const minItemsReached = computed(() => {
  return (
    arraySchema.value !== undefined &&
    arraySchema.value.minItems !== undefined &&
    control.value.data !== undefined &&
    control.value.data.length <= arraySchema.value.minItems
  )
})

const maxItemsReached = computed(() => {
  return (
    arraySchema.value !== undefined &&
    arraySchema.value.maxItems !== undefined &&
    control.value.data !== undefined &&
    control.value.data.length >= arraySchema.value.maxItems
  )
})

const addButtonClicked = () => {
  p.addItem(
    control.value.path,
    createDefaultValue(control.value.schema, control.value.rootSchema),
  )()
}

const deleteButtonClicked = (index: string | number) => {
  if (!p.removeItems || minItemsReached.value) {
    return
  }

  p.removeItems(control.value.path, [Number(index)])()
}

const moveUpClicked = (index: string | number) => {
  if (!p.moveUp) {
    return
  }

  p.moveUp(control.value.path, Number(index))()
}

const moveDownClicked = (index: string | number) => {
  if (!p.moveDown) {
    return
  }

  p.moveDown(control.value.path, Number(index))()
}
</script>

<template>
  <div v-if="control.visible" class="p-tight">
    <div class="relative flex-1 rounded border border-border-strong pt-compact">
      <div class="absolute -top-2 left-1 bg-surface-card px-micro text-content-default">
        {{ control.label }}
      </div>
      <Tooltip
        :disabled="control.enabled && !maxItemsReached"
        :description="
          !control.enabled ? 'This field is disabled.' : 'Maximum number of items reached.'
        "
      >
        <TButton
          variant="subtle"
          size="xxs"
          class="mx-compact mb-snug text-xs"
          icon="plus"
          :disabled="!control.enabled || maxItemsReached"
          @click="addButtonClicked"
        >
          Add
        </TButton>
      </Tooltip>
      <div
        v-if="control.data?.length"
        class="flex flex-col divide-y divide-border-default border-t border-border-default"
      >
        <div
          v-for="(_, index) in control.data"
          :key="`${control.path}-${index}`"
          class="flex items-center px-snug py-micro"
        >
          <Tooltip v-if="p.moveUp" :description="index === 0 ? 'Already first item.' : 'Move up'">
            <IconButton
              icon="chevron-up"
              :disabled="index === 0"
              @click="() => moveUpClicked(index)"
            />
          </Tooltip>
          <Tooltip
            v-if="p.moveDown"
            :description="index === control.data.length - 1 ? 'Already last item.' : 'Move down'"
          >
            <IconButton
              icon="chevron-down"
              :disabled="index === control.data.length - 1"
              @click="() => moveDownClicked(index)"
            />
          </Tooltip>
          <DispatchRenderer
            class="flex-1"
            :schema="control.schema"
            :uischema="childUiSchema"
            :path="composePaths(control.path, `${index}`)"
            :enabled="control.enabled"
            :renderers="control.renderers"
            :cells="control.cells"
          />
          <IconButton
            v-if="p.removeItems"
            icon="delete"
            @click="() => deleteButtonClicked(index)"
          />
        </div>
      </div>
    </div>
  </div>
</template>
