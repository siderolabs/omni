<!--
Copyright (c) 2026 Sidero Labs, Inc.

Use of this software is governed by the Business Source License
included in the LICENSE file.
-->
<script setup lang="ts">
import { DropdownMenuItemIndicator, DropdownMenuRadioGroup, DropdownMenuRadioItem } from 'reka-ui'
import { computed } from 'vue'

import TActionsBox from '@/components/ActionsBox/TActionsBox.vue'
import IconButton from '@/components/Button/IconButton.vue'
import TIcon, { type IconType } from '@/components/Icon/TIcon.vue'
import { type ThemePreference, useTheme } from '@/methods/theme'

const { preference } = useTheme()

const options: { value: ThemePreference; label: string; icon: IconType }[] = [
  { value: 'light', label: 'Light', icon: 'sun' },
  { value: 'dark', label: 'Dark', icon: 'moon-solid' },
  { value: 'dim', label: 'Dim', icon: 'moon' },
  { value: 'system', label: 'System', icon: 'computer-desktop' },
]

const current = computed(
  () =>
    options.find((option) => option.value === preference.value) ??
    options.find((option) => option.value === 'system')!,
)
</script>

<template>
  <TActionsBox>
    <template #trigger>
      <IconButton :icon="current.icon" :aria-label="`Theme: ${current.label}`" />
    </template>

    <DropdownMenuRadioGroup v-model="preference">
      <DropdownMenuRadioItem
        v-for="option in options"
        :key="option.value"
        :value="option.value"
        class="flex w-full cursor-pointer items-center gap-tight px-snug py-tight text-xs text-content-secondary transition-colors hover:text-content-default data-[state=checked]:text-content-emphasis"
      >
        <TIcon class="size-4" :icon="option.icon" />
        <span class="grow">{{ option.label }}</span>
        <DropdownMenuItemIndicator>
          <TIcon class="size-4" icon="check" />
        </DropdownMenuItemIndicator>
      </DropdownMenuRadioItem>
    </DropdownMenuRadioGroup>
  </TActionsBox>
</template>
