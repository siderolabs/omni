<!--
Copyright (c) 2026 Sidero Labs, Inc.

Use of this software is governed by the Business Source License
included in the LICENSE file.
-->
<script setup lang="ts">
import { useResizeObserver } from '@vueuse/core'
import { useTemplateRef, watch } from 'vue'

import TIcon from '@/components/Icon/TIcon.vue'

import { fitTabs } from './lib/fitTabs'
import TabItem from './primitives/TabItem.vue'
import TabLabel from './TabLabel.vue'

// Works out which of TabNav's tabs fit in its row. Tabs in More aren't on the page to measure,
// so this draws an invisible copy of the whole row, every tab and More, and measures that.
const { items, available, current } = defineProps<{
  items: { label: string; count?: number }[]
  /** The width the row has. */
  available: number
  /** The tab of the current page, which always stays visible; -1 for none. */
  current: number
}>()

/** The tabs that fit, by index. Unset until measured. */
const shown = defineModel<number[]>('shown')

const row = useTemplateRef('row')

function fit() {
  if (!row.value) return

  const [more, ...tabs] = [...row.value.children].map((el) => el.getBoundingClientRect().width)

  shown.value = fitTabs({
    widths: tabs,
    available,
    gap: parseFloat(getComputedStyle(row.value).columnGap) || 0,
    moreWidth: more,
    current,
  })
}

// The copy resizes when the labels, counts or fonts change
useResizeObserver(row, fit)
watch(() => [items, available, current], fit, { flush: 'post', deep: true })
</script>

<template>
  <!--
    Invisible rather than hidden, so it still has widths; clipped to its parent, since it is as
    wide as all the tabs and would otherwise widen the page.
  -->
  <div aria-hidden="true" class="pointer-events-none invisible absolute inset-0 overflow-hidden">
    <div ref="row" class="flex w-max gap-base whitespace-nowrap">
      <TabItem class="flex items-center gap-tight">
        <span>
          More
          <TIcon icon="chevron-down" class="size-4" />
        </span>
      </TabItem>

      <TabItem v-for="item in items" :key="item.label" class="flex items-center gap-tight">
        <span><TabLabel :label="item.label" :count="item.count" /></span>
      </TabItem>
    </div>
  </div>
</template>
