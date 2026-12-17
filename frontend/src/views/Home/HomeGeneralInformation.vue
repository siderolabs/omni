<!--
Copyright (c) 2026 Sidero Labs, Inc.

Use of this software is governed by the Business Source License
included in the LICENSE file.
-->
<script setup lang="ts">
import { useClipboard } from '@vueuse/core'
import { computed, ref } from 'vue'

import { Runtime } from '@/api/common/omni.pb'
import type { DefaultJoinTokenSpec, SiderolinkAPIConfigSpec } from '@/api/omni/specs/siderolink.pb'
import type { SysVersionSpec } from '@/api/omni/specs/system.pb'
import {
  APIConfigType,
  ConfigID,
  DefaultJoinTokenID,
  DefaultJoinTokenType,
  DefaultNamespace,
  EphemeralNamespace,
  SysVersionID,
  SysVersionType,
} from '@/api/resources'
import TButton from '@/components/Button/TButton.vue'
import Card from '@/components/Card/Card.vue'
import TSpinner from '@/components/Spinner/TSpinner.vue'
import TAlert from '@/components/TAlert.vue'
import Tooltip from '@/components/Tooltip/Tooltip.vue'
import {
  downloadMachineJoinConfig,
  downloadOmniconfig,
  downloadTalosconfig,
  getKernelArgs,
} from '@/methods'
import { usePermissions } from '@/methods/auth'
import { useFeatures } from '@/methods/features'
import { useResourceWatch } from '@/methods/useResourceWatch'
import DownloadOmnictlModal from '@/views/Home/components/DownloadOmnictlModal.vue'
import DownloadTalosctl from '@/views/Home/components/DownloadTalosctl.vue'
import HomeGeneralInformationCopyable from '@/views/Home/HomeGeneralInformationCopyable.vue'

const features = useFeatures()
const { canReadAuditLog, canReadInstallationMedia, canReadJoinTokens } = usePermissions()
const auditLogAvailable = computed(() => !!features.data.value?.spec.audit_log_enabled)
const downloadTalosctlOpen = ref(false)
const downloadOmnictlModalOpen = ref(false)

const { copy, copied } = useClipboard()

async function copyKernelArgs() {
  copy(await getKernelArgs())
}

const { data: sysData } = useResourceWatch<SysVersionSpec>({
  resource: {
    type: SysVersionType,
    namespace: EphemeralNamespace,
    id: SysVersionID,
  },
  runtime: Runtime.Omni,
})

const { data: joinTokenData } = useResourceWatch<DefaultJoinTokenSpec>(() => ({
  skip: !canReadJoinTokens.value,
  resource: {
    type: DefaultJoinTokenType,
    namespace: DefaultNamespace,
    id: DefaultJoinTokenID,
  },
  runtime: Runtime.Omni,
}))

const {
  data: apiConfigData,
  err: apiConfigErr,
  loading: apiConfigLoading,
} = useResourceWatch<SiderolinkAPIConfigSpec>(() => ({
  skip: !canReadJoinTokens.value,
  resource: {
    type: APIConfigType,
    namespace: DefaultNamespace,
    id: ConfigID,
  },
  runtime: Runtime.Omni,
}))
</script>

<template>
  <Card class="flex flex-col gap-base p-compact text-content-emphasis">
    <header class="flex items-center justify-between">
      <h2 class="text-sm font-medium">General Information</h2>
      <TSpinner v-if="apiConfigLoading" class="size-4" />
    </header>

    <TAlert v-if="apiConfigErr" type="error" :title="apiConfigErr" />

    <dl class="flex flex-col gap-compact">
      <HomeGeneralInformationCopyable
        title="Backend Version"
        :value="sysData?.spec.backend_version"
      />

      <HomeGeneralInformationCopyable
        v-if="canReadJoinTokens"
        title="SideroLink API Endpoint"
        :value="apiConfigData?.spec.machine_api_advertised_url"
      />

      <HomeGeneralInformationCopyable
        v-if="canReadJoinTokens"
        title="SideroLink Endpoint"
        :value="apiConfigData?.spec.wireguard_advertised_endpoint"
      />

      <HomeGeneralInformationCopyable
        v-if="canReadJoinTokens"
        title="Join Token"
        secret
        :value="joinTokenData?.spec.token_id"
      />
    </dl>

    <hr class="border border-border-default" />

    <section class="flex flex-col gap-tight" aria-labelledby="add-machines-header">
      <h3 id="add-machines-header" class="text-sm font-medium">Add Machines</h3>

      <Tooltip
        :disabled="canReadInstallationMedia"
        description="You do not have permission to view installation media."
      >
        <TButton
          is="router-link"
          icon="long-arrow-down"
          icon-position="left"
          :disabled="!canReadInstallationMedia"
          :to="{ name: 'InstallationMedia' }"
        >
          Download Installation Media
        </TButton>
      </Tooltip>

      <Tooltip
        :disabled="canReadJoinTokens"
        description="You do not have permission to view join tokens."
      >
        <TButton
          icon="long-arrow-down"
          icon-position="left"
          :disabled="!canReadJoinTokens"
          @click="downloadMachineJoinConfig()"
        >
          Download Machine Join Config
        </TButton>
      </Tooltip>

      <Tooltip
        :disabled="canReadJoinTokens"
        description="You do not have permission to view join tokens."
      >
        <TButton
          :icon="copied ? 'check' : 'copy'"
          icon-position="left"
          :disabled="!canReadJoinTokens"
          @click="copyKernelArgs"
        >
          Copy Kernel Parameters
        </TButton>
      </Tooltip>
    </section>

    <section class="flex flex-col gap-tight">
      <h3 class="text-sm font-medium">CLI</h3>

      <TButton
        variant="primary"
        icon="document"
        icon-position="left"
        @click="downloadTalosconfig(undefined, features.data.value?.spec.account?.name)"
      >
        Download
        <code>talosconfig</code>
      </TButton>

      <TButton
        variant="primary"
        icon="talos-config"
        icon-position="left"
        @click="downloadTalosctlOpen = true"
      >
        Download talosctl
      </TButton>

      <TButton
        variant="primary"
        icon="document"
        icon-position="left"
        @click="downloadOmniconfig(features.data.value?.spec.account?.name)"
      >
        Download
        <code>omniconfig</code>
      </TButton>

      <TButton
        variant="primary"
        icon="talos-config"
        icon-position="left"
        @click="downloadOmnictlModalOpen = true"
      >
        Download omnictl
      </TButton>
    </section>

    <section v-if="canReadAuditLog && auditLogAvailable" class="flex flex-col gap-tight">
      <h3 class="text-sm font-medium">Tools</h3>

      <TButton
        is="router-link"
        variant="primary"
        icon="document"
        icon-position="left"
        :to="{ name: 'AuditLogs' }"
      >
        Audit logs
      </TButton>
    </section>

    <DownloadTalosctl v-model:open="downloadTalosctlOpen" />
    <DownloadOmnictlModal v-model:open="downloadOmnictlModalOpen" />
  </Card>
</template>
