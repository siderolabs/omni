<!--
Copyright (c) 2026 Sidero Labs, Inc.

Use of this software is governed by the Business Source License
included in the LICENSE file.
-->
<script setup lang="ts">
import { useClipboard } from '@vueuse/core'
import { ref } from 'vue'

import { Runtime } from '@/api/common/omni.pb'
import { type Resource, ResourceService } from '@/api/grpc'
import {
  type DefaultJoinTokenSpec,
  type JoinTokenStatusSpec,
  JoinTokenStatusSpecState,
} from '@/api/omni/specs/siderolink.pb'
import { withRuntime } from '@/api/options'
import {
  DefaultJoinTokenID,
  DefaultJoinTokenType,
  DefaultNamespace,
  JoinTokenStatusType,
} from '@/api/resources'
import TActionsBox from '@/components/ActionsBox/TActionsBox.vue'
import TActionsBoxItem from '@/components/ActionsBox/TActionsBoxItem.vue'
import TButton from '@/components/Button/TButton.vue'
import TList from '@/components/List/TList.vue'
import TListItem from '@/components/List/TListItem.vue'
import JoinTokenCreate from '@/components/Modals/JoinTokenCreate.vue'
import JoinTokenDelete from '@/components/Modals/JoinTokenDelete.vue'
import JoinTokenRevoke from '@/components/Modals/JoinTokenRevoke.vue'
import PageContainer from '@/components/PageContainer/PageContainer.vue'
import PageHeader from '@/components/PageHeader.vue'
import TStatus from '@/components/Status/TStatus.vue'
import Tooltip from '@/components/Tooltip/Tooltip.vue'
import { TCommonStatuses } from '@/constants'
import { downloadMachineJoinConfig, getKernelArgs } from '@/methods'
import { unrevokeJoinToken, usePermissions } from '@/methods/auth'
import { relativeISO } from '@/methods/time'
import { useTitle } from '@/methods/title'
import { showError } from '@/notification'

definePage({ name: 'JoinTokens' })

const { copy } = useClipboard()
const { canManageJoinTokens, canReadJoinTokens } = usePermissions()

const showTokens = ref(false)
const createTokenModalOpen = ref(false)
const revokeTokenModalOpen = ref(false)
const deleteTokenModalOpen = ref(false)
const selectedToken = ref<string>()

const getStatusString = (state?: JoinTokenStatusSpecState): TCommonStatuses => {
  switch (state) {
    case JoinTokenStatusSpecState.ACTIVE:
      return TCommonStatuses.ACTIVE
    case JoinTokenStatusSpecState.EXPIRED:
      return TCommonStatuses.EXPIRED
    case JoinTokenStatusSpecState.REVOKED:
      return TCommonStatuses.REVOKED
  }

  return TCommonStatuses.UNKNOWN
}

const copyValue = (value: string) => {
  return copy(value)
}

const copyKernelParams = async (token: string) => {
  copy(await getKernelArgs(token))
}

const makeDefault = async (token: string) => {
  const defaultJoinToken: Resource<DefaultJoinTokenSpec> = await ResourceService.Get(
    {
      namespace: DefaultNamespace,
      id: DefaultJoinTokenID,
      type: DefaultJoinTokenType,
    },
    withRuntime(Runtime.Omni),
  )

  defaultJoinToken.spec.token_id = token

  try {
    await ResourceService.Update(
      defaultJoinToken,
      defaultJoinToken.metadata.version,
      withRuntime(Runtime.Omni),
    )
  } catch (e) {
    showError('Failed to Update Default Join Token', e.message)
  }
}

const getMachineJoinConfig = (token: string) => {
  downloadMachineJoinConfig(token)
}

const openRevokeToken = (token: string) => {
  selectedToken.value = token
  revokeTokenModalOpen.value = true
}

const openDeleteToken = (token: string) => {
  selectedToken.value = token
  deleteTokenModalOpen.value = true
}

useTitle(['Machines', 'Join Tokens'])
</script>

<template>
  <PageContainer class="flex flex-col gap-tight">
    <div class="flex items-start gap-micro">
      <PageHeader title="Machine Join Tokens" class="flex-1" />
    </div>
    <div class="flex justify-end">
      <Tooltip
        :disabled="canManageJoinTokens"
        description="You do not have permission to manage join tokens."
      >
        <TButton
          icon="plus"
          icon-position="left"
          variant="highlighted"
          :disabled="!canManageJoinTokens"
          @click="createTokenModalOpen = true"
        >
          Create Join Token
        </TButton>
      </Tooltip>
    </div>
    <TList
      :opts="{
        type: undefined as unknown as JoinTokenStatusSpec,
        runtime: Runtime.Omni,
        resource: {
          type: JoinTokenStatusType,
          namespace: DefaultNamespace,
        },
      }"
      pagination
      class="flex-1"
      search
    >
      <template #default="{ items }">
        <div class="tokens-header">
          <div class="tokens-grid">
            <div>Name</div>
            <div>Token</div>
            <div>Status</div>
            <div>Expiration</div>
            <div>Use Count</div>
          </div>
        </div>
        <TListItem v-for="item in items" :key="item.metadata.id">
          <div class="flex gap-tight">
            <div class="tokens-grid flex-1">
              <div class="flex items-center gap-tight">
                <span class="truncate">{{ item.spec.name ?? 'initial token' }}</span>
                <div v-if="item.spec.is_default" class="resource-label">Default</div>
              </div>
              <div
                class="cursor-pointer truncate font-mono"
                @click="() => (showTokens = !showTokens)"
              >
                {{ showTokens ? item.metadata.id : item.metadata.id?.replace(/./g, '•') }}
              </div>
              <TStatus :title="getStatusString(item.spec.state)" />
              <div v-if="item.spec.expiration_time">
                {{ relativeISO(item.spec.expiration_time) }}
              </div>
              <div v-else>Never</div>
              <div>
                {{ item.spec.use_count ?? 0 }}
              </div>
            </div>
            <TActionsBox aria-label="token actions">
              <template v-if="item.spec.state === JoinTokenStatusSpecState.ACTIVE">
                <TActionsBoxItem
                  icon="copy"
                  :disabled="!canReadJoinTokens"
                  disabled-reason="You do not have permission to view join tokens."
                  @select="() => copyValue(item.metadata.id!)"
                >
                  Copy Token
                </TActionsBoxItem>
                <TActionsBoxItem
                  icon="copy"
                  :disabled="!canReadJoinTokens"
                  disabled-reason="You do not have permission to view join tokens."
                  @select="() => copyKernelParams(item.metadata.id!)"
                >
                  Copy Kernel Params
                </TActionsBoxItem>
                <TActionsBoxItem
                  icon="long-arrow-down"
                  :disabled="!canReadJoinTokens"
                  disabled-reason="You do not have permission to view join tokens."
                  @select="() => getMachineJoinConfig(item.metadata.id!)"
                >
                  Download Machine Join Config
                </TActionsBoxItem>
                <div class="my-micro w-full border-b border-border-strong" />
                <TActionsBoxItem
                  v-if="!item.spec.is_default"
                  icon="check"
                  :disabled="!canManageJoinTokens"
                  disabled-reason="You do not have permission to manage join tokens."
                  @select="() => makeDefault(item.metadata.id!)"
                >
                  Make Default
                </TActionsBoxItem>

                <TActionsBoxItem
                  icon="x-circle"
                  danger
                  :disabled="!canManageJoinTokens"
                  disabled-reason="You do not have permission to manage join tokens."
                  @select="() => openRevokeToken(item.metadata.id!)"
                >
                  Revoke
                </TActionsBoxItem>
              </template>
              <template v-else>
                <TActionsBoxItem
                  icon="reset"
                  :disabled="!canManageJoinTokens"
                  disabled-reason="You do not have permission to manage join tokens."
                  @select="unrevokeJoinToken(item.metadata.id!)"
                >
                  Unrevoke
                </TActionsBoxItem>
                <TActionsBoxItem
                  icon="delete"
                  danger
                  :disabled="!canManageJoinTokens"
                  disabled-reason="You do not have permission to manage join tokens."
                  @select="() => openDeleteToken(item.metadata.id!)"
                >
                  Delete
                </TActionsBoxItem>
              </template>
            </TActionsBox>
          </div>
        </TListItem>
      </template>
    </TList>

    <JoinTokenCreate v-model:open="createTokenModalOpen" />

    <JoinTokenRevoke
      v-if="selectedToken"
      v-model:open="revokeTokenModalOpen"
      :token="selectedToken"
    />

    <JoinTokenDelete
      v-if="selectedToken"
      v-model:open="deleteTokenModalOpen"
      :token="selectedToken"
    />
  </PageContainer>
</template>

<style scoped>
@reference "../../../index.css";

.tokens-grid {
  @apply grid grid-cols-5 items-center gap-compact pr-10;
}

.tokens-header {
  @apply mb-micro bg-surface-card px-snug py-tight pr-12;
}

.tokens-header > * {
  @apply text-xs;
}
</style>
