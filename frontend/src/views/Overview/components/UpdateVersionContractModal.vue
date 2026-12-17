<!--
Copyright (c) 2026 Sidero Labs, Inc.

Use of this software is governed by the Business Source License
included in the LICENSE file.
-->
<script setup lang="ts">
import { RadioGroup, RadioGroupOption } from '@headlessui/vue'
import { compare, eq, lt, type SemVer } from 'semver'
import { computed, ref, watch } from 'vue'

import { Runtime } from '@/api/common/omni.pb'
import type { MachinePendingUpdatesSpec } from '@/api/omni/specs/omni.pb'
import { DefaultNamespace, LabelCluster, MachinePendingUpdatesType } from '@/api/resources'
import TCheckbox from '@/components/Checkbox/TCheckbox.vue'
import ManagedByTemplatesWarning from '@/components/ManagedByTemplatesWarning.vue'
import Modal from '@/components/Modals/Modal.vue'
import TAlert from '@/components/TAlert.vue'
import { getDocsLink, majorMinorVersion } from '@/methods'
import { updateClusterLock } from '@/methods/cluster'
import { useResourceWatch } from '@/methods/useResourceWatch'
import {
  parseVersionContract,
  rebootFreeVersionContract,
  setVersionContract,
  versionContractRange,
} from '@/methods/versionContract'
import { showError } from '@/notification'

// The versions are version contracts (v1.14) or Talos versions (1.14.1), only their minor counts.
const { clusterId, locked, ready, talos, initial, current, floor, applied } = defineProps<{
  clusterId: string
  locked: boolean
  ready: boolean
  talos: string
  initial: string
  current: string
  floor?: { contract: string; requirement: string }
  // set when every machine runs the same version contract and it differs from the current one
  applied?: string
}>()

const open = defineModel<boolean>('open', { default: false })

const selected = ref('')
const lockFirst = ref(true)
const updating = ref(false)

const { data: pendingUpdates, loading: pendingUpdatesLoading } =
  useResourceWatch<MachinePendingUpdatesSpec>(() => ({
    skip: !open.value || locked,
    runtime: Runtime.Omni,
    resource: {
      namespace: DefaultNamespace,
      type: MachinePendingUpdatesType,
    },
    selectors: [`${LabelCluster}=${clusterId}`],
  }))

const initialContract = computed(() => parseVersionContract(initial))
const currentContract = computed(() => parseVersionContract(current))

const contracts = computed(() => {
  const talosContract = parseVersionContract(talos)

  if (!initialContract.value || !talosContract) return []

  return versionContractRange(initialContract.value, talosContract, floor?.contract)
})

const selectedContract = computed(() =>
  contracts.value.find((contract) => contract.version === selected.value),
)

const isInitial = (contract: SemVer) =>
  !!initialContract.value && eq(contract, initialContract.value)
const isCurrent = (contract: SemVer) =>
  !!currentContract.value && eq(contract, currentContract.value)

watch(
  open,
  (value) => {
    if (!value) return

    selected.value = (contracts.value[0] ?? currentContract.value)?.version ?? ''
    lockFirst.value = true
  },
  { immediate: true },
)

const lockRequiredReason = computed(() => {
  if (locked) return ''

  if (!ready) return "This cluster isn't ready"

  if (pendingUpdates.value.length) return 'A machine in this cluster has pending updates'

  return ''
})

// until the pending updates load, it isn't known yet whether the lock is required
const lockChoiceUnknown = computed(() => !locked && pendingUpdatesLoading.value)

const lockCluster = computed(() => !locked && (lockFirst.value || !!lockRequiredReason.value))

const direction = computed(() => {
  if (!selectedContract.value || !currentContract.value) return 'Upgrade'

  return compare(selectedContract.value, currentContract.value) < 0 ? 'Downgrade' : 'Upgrade'
})

const actionLabel = computed(() =>
  lockCluster.value ? `Lock and ${direction.value.toLowerCase()}` : direction.value,
)

const talosBelowRebootFree = computed(() => {
  const talosContract = parseVersionContract(talos)

  return !!talosContract && lt(talosContract, rebootFreeVersionContract)
})

const goingBackToApplied = computed(() => {
  const appliedContract = parseVersionContract(applied)

  return (
    locked &&
    !!appliedContract &&
    !!selectedContract.value &&
    eq(selectedContract.value, appliedContract)
  )
})

const confirm = async () => {
  if (!selectedContract.value) return

  updating.value = true

  let lockedNow = false

  try {
    if (lockCluster.value) {
      await updateClusterLock(clusterId, true)

      lockedNow = true
    }

    await setVersionContract(clusterId, selectedContract.value)

    open.value = false
  } catch (e) {
    const message = e instanceof Error ? e.message : String(e)

    showError(
      'Failed to Update the Talos Config Contract',
      lockedNow ? `${message}. The cluster stays locked.` : message,
    )
  } finally {
    updating.value = false
  }
}
</script>

<template>
  <Modal
    v-model:open="open"
    title="Update Talos Config Contract"
    :action-label="actionLabel"
    :action-disabled="!selectedContract || isCurrent(selectedContract) || lockChoiceUnknown"
    :action-disabled-reason="
      lockChoiceUnknown
        ? 'Checking pending machine updates...'
        : !selectedContract || isCurrent(selectedContract)
          ? 'Select a config contract different from the current contract.'
          : undefined
    "
    :loading="updating"
    content-class="flex max-w-xl flex-col gap-tight text-xs text-content-default"
    @confirm="confirm"
  >
    <template #description>
      <span class="resource-label">beta</span>
    </template>

    <ManagedByTemplatesWarning warning-style="popup" />

    <p v-if="locked && applied">
      Omni generates this cluster's machine configs in the Talos
      {{ majorMinorVersion(current) }} format. The machines still run
      {{ majorMinorVersion(applied) }} configs until you unlock.
    </p>
    <p v-else>
      Omni generates this cluster's machine configs in the Talos
      {{ majorMinorVersion(current) }} format. A newer contract gives the configs the newer format
      and defaults.
    </p>

    <RadioGroup v-model="selected" class="flex flex-col gap-micro text-sm">
      <RadioGroupOption
        v-for="contract in contracts"
        :key="contract.version"
        v-slot="{ checked }"
        :value="contract.version"
      >
        <div
          class="flex cursor-pointer items-center gap-tight px-tight py-micro hover:bg-surface-hover"
          :class="{ 'bg-surface-hover': checked }"
        >
          <TCheckbox :model-value="checked" class="pointer-events-none" />
          {{ majorMinorVersion(contract) }}
          <span v-if="isCurrent(contract)">(current)</span>
          <span class="grow" />
          <span v-if="isInitial(contract)" class="resource-label border border-border-default">
            created with
          </span>
        </div>
      </RadioGroupOption>
    </RadioGroup>

    <p v-if="floor">{{ floor.requirement }}, so older contracts aren't listed.</p>

    <template v-if="!locked">
      <TCheckbox
        :model-value="lockCluster"
        :disabled="!!lockRequiredReason || lockChoiceUnknown"
        label="Lock the cluster first"
        @update:model-value="lockFirst = !!$event"
      />

      <p v-if="lockRequiredReason">
        {{ lockRequiredReason }}, so the contract can only change on a locked cluster. Omni dry runs
        the new configs on every machine and applies them when you unlock.
      </p>
      <p v-else-if="lockCluster">
        Omni dry runs the new configs on every machine and applies them when you unlock. Check the
        results in the Machines list before unlocking.
      </p>
      <TAlert v-else type="warn" title="No dry run">
        The new configs apply to every machine as soon as you confirm.
      </TAlert>
    </template>

    <p v-else-if="goingBackToApplied">
      The cluster is locked. Going back to {{ majorMinorVersion(selected) }} generates the configs
      in the format the machines run now.
    </p>
    <p v-else>
      The cluster is locked. Omni dry runs the new configs on every machine and applies them when
      you unlock. You can change the contract again before then.
    </p>

    <template v-if="!goingBackToApplied">
      <!-- prettier-ignore -->
      <p>
        Omni updates the config patches it generates itself. Patches you created are not rewritten,
        including the hostname, KubeSpan and untaint patches made in this UI.
        <template v-if="lockCluster || locked">
          A patch that still sets a field the new format moved, like <code>.machine.kubelet</code>,
          fails the dry run.
        </template>
        <template v-else>
          A machine with a patch that still sets a field the new format moved, like
          <code>.machine.kubelet</code>, keeps its current config and shows the error in the
          Machines list.
        </template>
      </p>

      <p v-if="talosBelowRebootFree">
        This cluster runs Talos {{ majorMinorVersion(talos) }}. Below Talos
        {{ majorMinorVersion(rebootFreeVersionContract) }} some config changes reboot the machine.
      </p>

      <p>
        Sync the
        <RouterLink
          class="link-primary"
          :to="{ name: 'KubernetesManifestSync', params: { cluster: clusterId } }"
        >
          bootstrap manifests
        </RouterLink>
        after the new configs apply. See
        <a
          class="link-primary"
          :href="getDocsLink('omni', '/cluster-management/manage-the-talos-config-contract')"
          target="_blank"
          rel="noopener noreferrer"
        >
          Talos config contracts
        </a>
        in the docs.
      </p>
    </template>
  </Modal>
</template>
