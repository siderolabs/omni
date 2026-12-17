<!--
Copyright (c) 2026 Sidero Labs, Inc.

Use of this software is governed by the Business Source License
included in the LICENSE file.
-->
<script setup lang="ts">
import { computedAsync } from '@vueuse/core'
import { computed, ref, toValue, watchEffect } from 'vue'

import { DefaultTalosVersion } from '@/api/resources'
import CodeBlock from '@/components/CodeBlock/CodeBlock.vue'
import Modal from '@/components/Modals/Modal.vue'
import TSelectList from '@/components/SelectList/TSelectList.vue'
import TAlert from '@/components/TAlert.vue'
import TalosVersionSelect from '@/components/TalosVersionSelect/TalosVersionSelect.vue'
import { getDocsLink, getPlatform } from '@/methods'
import { useTalosctlDownloads } from '@/methods/useTalosctlDownloads'

const open = defineModel<boolean>('open', { default: false })

const platform = computedAsync(getPlatform)

const selectedVersion = ref<string>()
const selectedBinary = ref<string>()

const {
  data: binaries,
  loading: binariesLoading,
  err: binariesErr,
} = useTalosctlDownloads(selectedVersion, () => ({ skip: !open.value }))

function getBinaryNameFromURL(url: string) {
  return new URL(url).pathname.split('/').pop()
}

const binariesList = computed(() =>
  binaries.value.map((b) => ({
    label: getBinaryNameFromURL(b) ?? b,
    value: b,
  })),
)

watchEffect(() => {
  if (!open.value) {
    selectedVersion.value = undefined
    selectedBinary.value = undefined
  }

  const selected = toValue(selectedBinary.value)

  if (selected && !binariesList.value.some((b) => b.value === selected)) {
    selectedBinary.value = binariesList.value.find(
      (b) => getBinaryNameFromURL(b.value) === getBinaryNameFromURL(selected),
    )?.value
  }
})

const defaultBinary = computed(() => {
  if (!binaries.value || !platform.value) return

  const [os, arch] = platform.value

  const ext = os === 'windows' ? '.exe' : ''

  const defaultAsset = binaries.value.find((item) => item.endsWith('linux-amd64'))
  const preferredAsset = binaries.value.find((item) => item.endsWith(`${os}-${arch}${ext}`))

  return preferredAsset ?? defaultAsset
})
</script>

<template>
  <Modal
    v-model:open="open"
    title="Download Talosctl"
    action-label="Download"
    :action-disabled="!selectedBinary"
    action-disabled-reason="Select a platform and architecture."
    :action-href="selectedBinary ?? ''"
    :loading="binariesLoading"
    @confirm="open = false"
  >
    <template #description>
      <code>talosctl</code>
      can be used to access cluster nodes using Talos machine API. Read the
      <a
        class="link-primary"
        target="_blank"
        rel="noopener noreferrer"
        :href="getDocsLink('omni', '/getting-started/how-to-install-talosctl')"
      >
        docs
      </a>
      for more information.
    </template>

    <div class="mb-base flex flex-col gap-tight">
      <span class="text-xs text-content-emphasis">macOS and Linux (recommended)</span>
      <CodeBlock code="brew install siderolabs/tap/sidero-tools" />
    </div>

    <span class="mb-tight text-xs text-content-emphasis">Manual installation</span>

    <TAlert v-if="binariesErr" title="Failed to get talosctl versions" type="error">
      {{ binariesErr }}
    </TAlert>

    <TAlert
      v-else-if="!binariesLoading && !binariesList.length"
      type="warn"
      title="No binaries found"
    >
      No talosctl binaries were found for version {{ selectedVersion }}
    </TAlert>

    <div class="mt-tight mb-base flex flex-wrap gap-compact">
      <TalosVersionSelect
        v-model="selectedVersion"
        title="Talos version"
        :default-value="DefaultTalosVersion"
        requires-talosctl-support
      />

      <TSelectList
        v-if="binariesList.length"
        v-model="selectedBinary"
        title="Platform"
        :default-value="defaultBinary"
        :values="binariesList"
      />
    </div>

    <p class="flex text-xs">
      More downloads links can be found&nbsp;
      <a
        target="_blank"
        rel="noopener noreferrer"
        class="link-primary"
        href="https://github.com/siderolabs/talos/releases"
      >
        here
      </a>
      .
    </p>
  </Modal>
</template>
