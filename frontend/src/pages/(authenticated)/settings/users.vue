<!--
Copyright (c) 2026 Sidero Labs, Inc.

Use of this software is governed by the Business Source License
included in the LICENSE file.
-->
<script setup lang="ts">
import { ref } from 'vue'

import { Runtime } from '@/api/common/omni.pb'
import type { Resource } from '@/api/grpc'
import type { IdentityStatusSpec } from '@/api/omni/specs/auth.pb'
import {
  EphemeralNamespace,
  IdentityStatusType,
  LabelIdentityTypeServiceAccount,
} from '@/api/resources'
import TButton from '@/components/Button/TButton.vue'
import TList from '@/components/List/TList.vue'
import PageContainer from '@/components/PageContainer/PageContainer.vue'
import PageHeader from '@/components/PageHeader.vue'
import Tooltip from '@/components/Tooltip/Tooltip.vue'
import { AuthType, authType } from '@/methods'
import { usePermissions } from '@/methods/auth'
import { relativeISO } from '@/methods/time'
import { useTitle } from '@/methods/title'
import UserCreateModal from '@/views/Users/components/UserCreateModal.vue'
import UserItem from '@/views/Users/UserItem.vue'

definePage({
  name: 'Users',
})

const { canManageUsers } = usePermissions()

const useCreateModalOpen = ref(false)

const getLastActive = (item: Resource<IdentityStatusSpec>) => {
  if (!item.spec.last_active) return 'Never'

  return relativeISO(item.spec.last_active)
}

useTitle('Users')
</script>

<template>
  <PageContainer class="flex h-full flex-col gap-compact">
    <div class="flex items-start gap-micro">
      <PageHeader title="Settings" subtitle="Users" class="flex-1" />
    </div>

    <div class="flex grow flex-col gap-tight">
      <div class="flex justify-end">
        <Tooltip
          :disabled="canManageUsers && authType !== AuthType.SAML"
          :description="
            !canManageUsers
              ? 'You do not have permission to manage users.'
              : 'Users cannot be added manually when SAML authentication is enabled.'
          "
        >
          <TButton
            icon="user-plus"
            icon-position="left"
            variant="highlighted"
            :disabled="!canManageUsers || authType === AuthType.SAML"
            @click="useCreateModalOpen = true"
          >
            Add User
          </TButton>
        </Tooltip>
      </div>
      <TList
        :opts="{
          type: undefined as unknown as IdentityStatusSpec,
          runtime: Runtime.Omni,
          resource: {
            type: IdentityStatusType,
            namespace: EphemeralNamespace,
          },
          selectors: [`!${LabelIdentityTypeServiceAccount}`],
        }"
        pagination
        class="flex-1"
        search
      >
        <template #default="{ items }">
          <div class="mb-micro bg-surface-card px-compact py-snug text-xs">
            <div class="grid grid-cols-6 pr-tight">
              <div>Email</div>
              <div>Role</div>
              <div>Last Active</div>
              <div class="col-span-3">Labels</div>
            </div>
          </div>
          <UserItem
            v-for="item in items"
            :key="item.metadata.id"
            :item="item"
            :last-active="getLastActive(item)"
          />
        </template>
      </TList>
    </div>

    <UserCreateModal v-model:open="useCreateModalOpen" />
  </PageContainer>
</template>
