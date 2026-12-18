<!--
Copyright (c) 2026 Sidero Labs, Inc.

Use of this software is governed by the Business Source License
included in the LICENSE file.
-->
<script setup lang="ts" generic="T extends string | number">
import { computed, type InputHTMLAttributes, onMounted, useTemplateRef, watchPostEffect } from 'vue'

import type { IconType } from '@/components/Icon/TIcon.vue'
import TIcon from '@/components/Icon/TIcon.vue'

interface Props {
  icon?: IconType
  title?: string
  overheadTitle?: boolean
  placeholder?: string
  focus?: boolean
  secondary?: boolean
  compact?: boolean
  type?: InputHTMLAttributes['type']
  max?: number
  min?: number
  disabled?: boolean
  required?: boolean
  clearable?: boolean
  step?: number
}

const {
  icon = undefined,
  title = '',
  placeholder = '',
  focus,
  type = 'text',
  max = undefined,
  min = undefined,
  step = 1,
} = defineProps<Props>()

const emit = defineEmits<{
  blur: []
  clear: []
}>()

defineExpose({
  getCaretPosition: () => inputRef.value?.selectionStart,
})

const numberValue = computed(() =>
  typeof modelValue.value === 'number' ? modelValue.value : parseFloat(modelValue.value ?? ''),
)

const modelValue = defineModel<T>()

// This function only exists to handle generic typing issues based on how this component works
function updateValue(value: unknown) {
  modelValue.value = value as T
}

// Steps the number by delta, starting an empty input at min, or 0 without one.
function stepBy(delta: number) {
  updateValue(isNaN(numberValue.value) ? (min ?? 0) : numberValue.value + delta)
}

const inputRef = useTemplateRef('input')

const clearInput = () => {
  updateValue('')
  emit('clear')
}

const blurHandler = () => {
  const value = modelValue.value

  if (type === 'number' && value !== '') {
    const numberValue = Number(
      (typeof value === 'number' ? value : parseFloat(value ?? '')).toFixed(1),
    )

    updateValue(
      isNaN(numberValue)
        ? 0
        : Math.max(min ?? numberValue, Math.min(max ?? numberValue, numberValue)),
    )
  }

  emit('blur')
}

watchPostEffect(() => focus && inputRef.value?.focus())

onMounted(() => focus && inputRef.value?.focus())
</script>

<template>
  <label class="flex flex-col gap-compact text-sm font-medium text-content-emphasis">
    <span v-if="title && overheadTitle" class="text-sm">
      {{ title }}
    </span>

    <div
      class="flex max-h-full items-center justify-start gap-x-tight gap-y-snug rounded border transition-colors focus-within:border-border-accent has-disabled:pointer-events-none has-disabled:cursor-not-allowed has-disabled:border-border-strong has-disabled:bg-surface-raised has-disabled:text-content-muted has-disabled:select-none"
      :class="[
        compact ? 'px-tight py-micro' : 'px-tight py-tight',
        secondary ? 'border-transparent' : 'border-border-strong',
      ]"
    >
      <slot name="labels"></slot>
      <span v-if="title && !overheadTitle" class="mr-micro min-w-fit text-xs after:content-[':']">
        {{ title }}
      </span>
      <input
        ref="input"
        v-model.trim="modelValue"
        :required
        :disabled="disabled"
        :type="type"
        class="peer min-w-2 flex-1 border-none bg-transparent text-xs text-content-default placeholder-content-muted outline-hidden transition-colors focus:border-transparent focus:outline-hidden disabled:opacity-0"
        :placeholder="placeholder"
        @blur="blurHandler"
        @keydown.enter="blurHandler"
      />

      <TIcon
        v-if="icon"
        class="order-first size-4 text-content-muted transition-colors peer-focus:text-content-emphasis"
        :icon="icon"
      />

      <div v-if="type === 'number'" class="-my-micro flex flex-col select-none">
        <TIcon
          class="h-2 w-2 rotate-180 text-content-default hover:text-content-emphasis"
          icon="chevron-down"
          @click="stepBy(step)"
        />
        <TIcon
          class="h-2 w-2 text-content-default hover:text-content-emphasis"
          icon="chevron-down"
          @click="stepBy(-step)"
        />
      </div>

      <TIcon
        v-else-if="modelValue !== '' || clearable"
        role="button"
        aria-label="clear"
        class="size-4 text-content-muted transition-colors peer-focus:text-content-emphasis"
        icon="close"
        @click="clearInput"
      />
    </div>
  </label>
</template>

<style scoped>
input::-webkit-outer-spin-button,
input::-webkit-inner-spin-button {
  margin: 0;
  appearance: none;
}

/* Firefox */
input[type='number'] {
  appearance: textfield;
}
</style>
