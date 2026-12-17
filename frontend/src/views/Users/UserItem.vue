<!--
Copyright (c) 2026 Sidero Labs, Inc.

Use of this software is governed by the Business Source License
included in the LICENSE file.
-->
<script setup lang="ts">
import { computed, ref } from 'vue'

import type { Resource } from '@/api/grpc'
import type { IdentityStatusSpec } from '@/api/omni/specs/auth.pb'
import { OIDCLabelPrefix, SAMLLabelPrefix } from '@/api/resources'
import TActionsBox from '@/components/ActionsBox/TActionsBox.vue'
import TActionsBoxItem from '@/components/ActionsBox/TActionsBoxItem.vue'
import TListItem from '@/components/List/TListItem.vue'
import { usePermissions } from '@/methods/auth'
import RoleEditModal from '@/views/Users/components/RoleEditModal.vue'
import UserDestroyModal from '@/views/Users/components/UserDestroyModal.vue'

const { item } = defineProps<{
  item: Resource<IdentityStatusSpec>
  lastActive: string
}>()

const { canManageUsers } = usePermissions()

const userDestroyModal = ref<{
  open: boolean
  identity?: string
}>({
  open: false,
})

const roleEditModal = ref<{
  open: boolean
  identity?: string
  userId?: string
}>({
  open: false,
})

const labels = computed(() => {
  return (
    Object.keys(item.metadata.labels || {})
      .filter((l) => l.startsWith(SAMLLabelPrefix) || l.startsWith(OIDCLabelPrefix))
      .map((l: string) => l.replace(SAMLLabelPrefix, '').replace(OIDCLabelPrefix, '')) || []
  )
})
</script>

<template>
  <TListItem>
    <template #default>
      <div class="flex items-center gap-tight">
        <div
          class="grid flex-1 grid-cols-6 items-center pr-tight text-xs text-content-default *:truncate"
        >
          <div class="font-bold">{{ item.metadata.id }}</div>
          <div class="max-w-min rounded bg-surface-raised px-tight py-micro text-content-muted">
            {{ item.spec.role ?? 'None' }}
          </div>
          <div class="text-content-muted">{{ lastActive }}</div>
          <div class="col-span-3 flex flex-wrap gap-micro">
            <div v-for="label in labels" :key="label" class="resource-label">
              {{ label }}
            </div>
          </div>
        </div>
        <div class="flex justify-between">
          <TActionsBox>
            <TActionsBoxItem
              icon="edit"
              :disabled="!canManageUsers"
              disabled-reason="You do not have permission to manage users."
              @select="
                roleEditModal = {
                  open: true,
                  identity: item.metadata.id,
                  userId: item.spec.user_id,
                }
              "
            >
              Edit User
            </TActionsBoxItem>
            <TActionsBoxItem
              icon="delete"
              danger
              :disabled="!canManageUsers"
              disabled-reason="You do not have permission to manage users."
              @select="userDestroyModal = { open: true, identity: item.metadata.id }"
            >
              Delete User
            </TActionsBoxItem>
          </TActionsBox>
        </div>
      </div>

      <RoleEditModal
        v-if="roleEditModal.identity && roleEditModal.userId"
        v-model:open="roleEditModal.open"
        :identity="roleEditModal.identity"
        :user-id="roleEditModal.userId"
      />

      <UserDestroyModal
        v-if="userDestroyModal.identity"
        v-model:open="userDestroyModal.open"
        :identity="userDestroyModal.identity"
      />
    </template>
  </TListItem>
</template>
