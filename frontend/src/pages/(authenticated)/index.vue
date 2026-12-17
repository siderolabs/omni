<!--
Copyright (c) 2026 Sidero Labs, Inc.

Use of this software is governed by the Business Source License
included in the LICENSE file.
-->
<script setup lang="ts">
import { computed } from 'vue'

import { RoleNone } from '@/api/resources'
import PageContainer from '@/components/PageContainer/PageContainer.vue'
import { useCurrentUser, usePermissions } from '@/methods/auth'
import { useTitle } from '@/methods/title'
import HomeContent from '@/views/Home/HomeContent.vue'
import HomeNoAccess from '@/views/Home/HomeNoAccess.vue'

definePage({ name: 'Home' })

const currentUser = useCurrentUser()
const { loading, hasAnyPermission } = usePermissions()

const role = computed(() => currentUser.value?.spec.role ?? RoleNone)

const hasAccess = computed(() => role.value !== RoleNone || hasAnyPermission.value)

useTitle('Home')
</script>

<template>
  <PageContainer v-if="currentUser && (role !== RoleNone || !loading)" class="h-full">
    <HomeNoAccess v-if="!hasAccess" />
    <HomeContent v-else />
  </PageContainer>
</template>
