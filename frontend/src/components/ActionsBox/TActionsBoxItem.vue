<!--
Copyright (c) 2026 Sidero Labs, Inc.

Use of this software is governed by the Business Source License
included in the LICENSE file.
-->
<script setup lang="ts">
import { reactiveOmit } from '@vueuse/core'
import {
  DropdownMenuItem,
  type DropdownMenuItemEmits,
  type DropdownMenuItemProps,
  useForwardPropsEmits,
} from 'reka-ui'
import { computed } from 'vue'

import type { IconType } from '@/components/Icon/TIcon.vue'
import TIcon from '@/components/Icon/TIcon.vue'
import Tooltip from '@/components/Tooltip/Tooltip.vue'

const props = defineProps<
  DropdownMenuItemProps & {
    icon?: IconType
    danger?: boolean
    disabledReason?: string
  }
>()

const emit = defineEmits<DropdownMenuItemEmits>()

const dropdownMenuItemProps = reactiveOmit(props, 'icon', 'danger', 'disabledReason')

const forwarded = useForwardPropsEmits(dropdownMenuItemProps, emit)

const activeTooltip = computed(() => (props.disabled ? props.disabledReason : undefined))

const itemClass = computed(() => [
  'flex w-full items-center gap-tight px-snug py-tight not-data-disabled:cursor-pointer data-disabled:cursor-not-allowed data-disabled:text-content-disabled',
  props.danger
    ? 'not-data-disabled:text-status-danger-text not-data-disabled:hover:text-accent-text'
    : 'not-data-disabled:hover:text-content-default',
])
</script>

<template>
  <Tooltip v-if="activeTooltip" :description="activeTooltip" placement="left" :offset-skid="0">
    <DropdownMenuItem :class="itemClass" v-bind="forwarded">
      <TIcon v-if="icon" class="h-4 w-4 transition-colors" :icon />
      <span class="text-xs transition-colors">
        <slot></slot>
      </span>
    </DropdownMenuItem>
  </Tooltip>

  <DropdownMenuItem v-else :class="itemClass" v-bind="forwarded">
    <TIcon v-if="icon" class="h-4 w-4 transition-colors" :icon />
    <span class="text-xs transition-colors">
      <slot></slot>
    </span>
  </DropdownMenuItem>
</template>
