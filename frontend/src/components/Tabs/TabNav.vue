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
import { computed, ref, useTemplateRef } from 'vue'
import { type RouteLocationRaw, RouterLink } from 'vue-router'

import TActionsBox from '@/components/ActionsBox/TActionsBox.vue'
import TActionsBoxItem from '@/components/ActionsBox/TActionsBoxItem.vue'
import TIcon from '@/components/Icon/TIcon.vue'
import Tooltip from '@/components/Tooltip/Tooltip.vue'
import { cn } from '@/methods/utils'

import TabItem from './primitives/TabItem.vue'
import TabLabel from './TabLabel.vue'
import TabNavFit from './TabNavFit.vue'

// Looks like Tabs, but each tab is a link to a page rather than a panel on this one.
const props = defineProps<{
  // Names the navigation for screen readers, which list every <nav> on the page by it.
  label: string
  class?: ClassValue
  items: {
    label: string
    /** A count shown beside the label, in a neutral badge. */
    count?: number
    to: RouteLocationRaw
    disabled?: boolean
    disabledReason?: string
    // Marks a tab as current when the page is one of several it stands for, not just
    // the one it links to. Defaults to whether the link's own route is the current one,
    // but only a tab marked current is kept out of More.
    current?: boolean
  }[]
}>()

// Tabs that don't fit go into "More" rather than scrolling
const list = useTemplateRef('list')
const { width: available } = useElementSize(list, { width: Number.POSITIVE_INFINITY, height: 0 })
const shown = ref<number[]>()

const current = computed(() => props.items.findIndex((item) => item.current))

const isShown = (i: number) => shown.value?.includes(i) ?? true
const visibleItems = computed(() => props.items.filter((_, i) => isShown(i)))
const overflowItems = computed(() => props.items.filter((_, i) => !isShown(i)))

// Tabs draws its underline with one sliding TabsIndicator; here each link draws its own,
// over the divider at the bottom of the list. The list's padding leaves room for the
// links' focus ring.
const linkClass =
  'relative flex items-center gap-tight data-[state=active]:after:absolute data-[state=active]:after:inset-x-0 data-[state=active]:after:-bottom-snug data-[state=active]:after:h-0.5 data-[state=active]:after:bg-accent-default'
</script>

<template>
  <NavigationMenuRoot :aria-label="label" class="relative shrink-0">
    <NavigationMenuList
      ref="list"
      :class="
        cn(
          'flex gap-base pt-micro pb-snug whitespace-nowrap shadow-[inset_0_-1px_0_var(--color-border-default)]',
          props.class,
        )
      "
    >
      <NavigationMenuItem v-for="item in visibleItems" :key="item.label" class="flex">
        <RouterLink v-slot="{ href, navigate, isExactActive }" :to="item.to" custom>
          <!--
            Our own elements under as-child, so our aria-current wins over reka's: "page" only
            on the page itself, "true" on a tab standing for it. A disabled tab can still be
            current, when its page is open by URL.
          -->
          <Tooltip v-if="item.disabled && item.disabledReason" :description="item.disabledReason">
            <TabItem :class="linkClass">
              <span
                role="link"
                aria-disabled="true"
                data-disabled
                :aria-current="isExactActive ? 'page' : item.current ? 'true' : undefined"
                :data-state="(item.current ?? isExactActive) ? 'active' : 'inactive'"
              >
                <TabLabel :label="item.label" :count="item.count" />
              </span>
            </TabItem>
          </Tooltip>

          <TabItem v-else :class="linkClass">
            <span
              v-if="item.disabled"
              role="link"
              aria-disabled="true"
              data-disabled
              :aria-current="isExactActive ? 'page' : item.current ? 'true' : undefined"
              :data-state="(item.current ?? isExactActive) ? 'active' : 'inactive'"
            >
              <TabLabel :label="item.label" :count="item.count" />
            </span>

            <NavigationMenuLink v-else as-child :active="isExactActive">
              <a
                :href
                :aria-current="isExactActive ? 'page' : item.current ? 'true' : undefined"
                :data-state="(item.current ?? isExactActive) ? 'active' : 'inactive'"
                @click="navigate"
              >
                <TabLabel :label="item.label" :count="item.count" />
              </a>
            </NavigationMenuLink>
          </TabItem>
        </RouterLink>
      </NavigationMenuItem>

      <NavigationMenuItem v-if="overflowItems.length" class="flex">
        <TActionsBox>
          <!-- A link to reka, so the arrow keys reach More as they do the tabs -->
          <template #trigger="{ open }">
            <NavigationMenuLink as-child>
              <TabItem :class="linkClass">
                <!-- Named for what it opens -->
                <button type="button" aria-label="More tabs">
                  More
                  <TIcon
                    icon="chevron-down"
                    class="size-4 transition-transform"
                    :class="{ 'rotate-180': open }"
                  />
                </button>
              </TabItem>
            </NavigationMenuLink>
          </template>

          <!-- The same links the tabs are, so they open in a new tab too -->
          <TActionsBoxItem
            v-for="item in overflowItems"
            :key="item.label"
            :disabled="item.disabled"
            :disabled-reason="item.disabledReason"
            v-bind="item.disabled ? {} : { as: RouterLink, to: item.to }"
          >
            <TabLabel :label="item.label" :count="item.count" />
          </TActionsBoxItem>
        </TActionsBox>
      </NavigationMenuItem>
    </NavigationMenuList>

    <TabNavFit v-model:shown="shown" :items :available :current />
  </NavigationMenuRoot>
</template>
