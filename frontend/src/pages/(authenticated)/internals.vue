<!--
Copyright (c) 2026 Sidero Labs, Inc.

Use of this software is governed by the Business Source License
included in the LICENSE file.
-->
<script setup lang="ts">
import { useTitle } from '@/methods/title'

definePage({
  name: 'Internals',
  redirect: {
    name: 'InternalsOmniResources',
  },
})

useTitle('Internals')
</script>

<template>
  <RouterView />
</template>
