<!--
Copyright (c) 2026 Sidero Labs, Inc.

Use of this software is governed by the Business Source License
included in the LICENSE file.
-->
<script setup lang="ts">
import { useElementSize } from '@vueuse/core'
import {
  NavigationMenuItem,
  NavigationMenuLink,
  NavigationMenuList,
  NavigationMenuRoot,
} from 'reka-ui'
import type { ClassValue } from 'vue'
import { computed, useTemplateRef } from 'vue'
import { type RouteLocationRaw, RouterLink, useRoute, useRouter } from 'vue-router'

import TSelectList from '@/components/SelectList/TSelectList.vue'
import Tooltip from '@/components/Tooltip/Tooltip.vue'
import { cn } from '@/methods/utils'

import TButtonGroupItem from './primitives/TButtonGroupItem.vue'
import TButtonGroupRoot from './primitives/TButtonGroupRoot.vue'

// Looks like TButtonGroup, but each item is a link to a page rather than a value.
const props = defineProps<{
  // Names the navigation for screen readers, which list every <nav> on the page by it.
  label: string
  class?: ClassValue
  items: {
    label: string
    to: RouteLocationRaw
    disabled?: boolean
    disabledReason?: string
  }[]
}>()

const route = useRoute()
const router = useRouter()

// When the group doesn't fit the room it has, it becomes a select showing the page you're on,
// so it never wraps or scrolls. The group stays on the page, invisible, to keep its width known.
const room = useTemplateRef('room')
const group = useTemplateRef('group')
const { width: available } = useElementSize(room, { width: Number.POSITIVE_INFINITY, height: 0 })
const { width: needed } = useElementSize(group, undefined, { box: 'border-box' })
const fits = computed(() => needed.value <= available.value)

const current = computed(
  () => props.items.find((item) => router.resolve(item.to).path === route.path)?.label,
)

const select = (label: string) => {
  const item = props.items.find((i) => i.label === label)

  if (item) router.push(item.to)
}
</script>

<template>
  <NavigationMenuRoot :aria-label="label" :class="cn('flex', props.class)">
    <!-- The room the group has, measured on our own element -->
    <div ref="room" class="relative flex min-w-0 grow">
      <TSelectList
        v-if="!fits"
        :title="label"
        :model-value="current"
        :values="
          items.map((i) => ({
            label: i.label,
            value: i.label,
            disabled: i.disabled,
            tooltip: i.disabled ? i.disabledReason : undefined,
          }))
        "
        @checked-value="select"
      />

      <!-- Clipped while invisible, so its full width can't widen the page -->
      <div :class="fits ? 'flex' : 'invisible absolute inset-0 overflow-hidden'">
        <div ref="group" class="w-max">
          <TButtonGroupRoot class="whitespace-nowrap">
            <NavigationMenuList>
              <NavigationMenuItem v-for="item in items" :key="item.label" class="flex">
                <RouterLink v-slot="{ href, navigate, isExactActive }" :to="item.to" custom>
                  <!-- A disabled item can still be current, when its page is open by URL -->
                  <Tooltip
                    v-if="item.disabled && item.disabledReason"
                    :description="item.disabledReason"
                  >
                    <TButtonGroupItem class="px-tight py-micro">
                      <span
                        role="link"
                        aria-disabled="true"
                        data-disabled
                        :aria-current="isExactActive ? 'page' : undefined"
                        :data-state="isExactActive ? 'checked' : 'unchecked'"
                      >
                        {{ item.label }}
                      </span>
                    </TButtonGroupItem>
                  </Tooltip>

                  <TButtonGroupItem v-else class="px-tight py-micro">
                    <span
                      v-if="item.disabled"
                      role="link"
                      aria-disabled="true"
                      data-disabled
                      :aria-current="isExactActive ? 'page' : undefined"
                      :data-state="isExactActive ? 'checked' : 'unchecked'"
                    >
                      {{ item.label }}
                    </span>

                    <NavigationMenuLink v-else as-child :active="isExactActive">
                      <a
                        :href
                        :data-state="isExactActive ? 'checked' : 'unchecked'"
                        @click="navigate"
                      >
                        {{ item.label }}
                      </a>
                    </NavigationMenuLink>
                  </TButtonGroupItem>
                </RouterLink>
              </NavigationMenuItem>
            </NavigationMenuList>
          </TButtonGroupRoot>
        </div>
      </div>
    </div>
  </NavigationMenuRoot>
</template>
