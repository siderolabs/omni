<!--
Copyright (c) 2026 Sidero Labs, Inc.

Use of this software is governed by the Business Source License
included in the LICENSE file.
-->
<script setup lang="ts">
import isEqual from 'lodash/isEqual'
import prettyBytes from 'pretty-bytes'
import { gte } from 'semver'
import { computed, ref, watchEffect } from 'vue'

import { Runtime } from '@/api/common/omni.pb'
import { type Resource, ResourceService } from '@/api/grpc'
import {
  type ClusterMachineStatusSpec,
  type ClusterSecretsRotationStatusSpec,
  type ClusterSpec,
  type ClusterStatusSpec,
  type DryRunStatusSpec,
  DryRunStatusSpecOutcome,
  type KubernetesUpgradeStatusSpec,
  KubernetesUpgradeStatusSpecPhase,
  type KubernetesUsageSpec,
  type MachineSetNodeSpec,
  OperationPauseReason,
  SecretRotationSpecComponent,
  type TalosUpgradeStatusSpec,
  TalosUpgradeStatusSpecPhase,
} from '@/api/omni/specs/omni.pb'
import type { VersionContractSpec } from '@/api/omni/specs/virtual.pb'
import { withRuntime } from '@/api/options'
import {
  ClusterLocked,
  ClusterMachineStatusLabelNodeName,
  ClusterMachineStatusType,
  ClusterSecretsRotationStatusType,
  ClusterStatusType,
  DefaultNamespace,
  DryRunStatusType,
  KubernetesUpgradeStatusType,
  KubernetesUsageType,
  LabelCluster,
  LabelHostname,
  MachineLocked,
  MachineSetNodeType,
  TalosUpgradeStatusType,
  VersionContractType,
  VirtualNamespace,
} from '@/api/resources'
import TButton from '@/components/Button/TButton.vue'
import RadialBar from '@/components/Charts/RadialBar.vue'
import TIcon from '@/components/Icon/TIcon.vue'
import StatusGlyph from '@/components/Status/StatusGlyph.vue'
import TAlert from '@/components/TAlert.vue'
import { setupBackupStatus } from '@/methods'
import { useClusterPermissions } from '@/methods/auth'
import {
  addClusterLabels,
  clusterKind,
  clusterRunsEtcd,
  clusterRunsKubernetes,
  removeClusterLabels,
  revertKubernetesUpgrade,
  revertTalosUpgrade,
} from '@/methods/cluster'
import { useFeatures } from '@/methods/features'
import { useResourceGet } from '@/methods/useResourceGet'
import { useResourceWatch } from '@/methods/useResourceWatch'
import { showError } from '@/notification'
import ClusterMachines from '@/views/ClusterMachines/ClusterMachines.vue'
import type { DryRunFailure } from '@/views/ClusterMachines/dryRunSummary'
import ClusterEtcdBackupCheckbox from '@/views/Clusters/ClusterEtcdBackupCheckbox.vue'
import ClusterWorkloadProxyingCheckbox from '@/views/Clusters/ClusterWorkloadProxyingCheckbox.vue'
import DiscoveryServiceSwitcher from '@/views/Clusters/DiscoveryServiceSwitcher.vue'
import NodeAuditSkipCheckbox from '@/views/Clusters/NodeAuditSkipCheckbox.vue'
import TalosCAPostQuantumCheckbox from '@/views/Clusters/TalosCAPostQuantumCheckbox.vue'
import ItemLabels from '@/views/ItemLabels/ItemLabels.vue'
import ClusterHealthChecks from '@/views/Overview/components/ClusterHealthChecks.vue'
import OverviewRightPanel from '@/views/Overview/components/OverviewRightPanel/OverviewRightPanel.vue'

// Do not show stats if the cluster has more than this number of machines.
// Because it overloads the UI and the backend for no good reason.
const clusterSizeStatsThreshold = 50

type Props = {
  currentCluster: Resource<ClusterSpec>
}

const { currentCluster } = defineProps<Props>()

const enableWorkloadProxy = ref(false)
const enableNodeAuditSkip = ref(false)

watchEffect(() => {
  enableWorkloadProxy.value = currentCluster.spec.features?.enable_workload_proxy || false
  enableNodeAuditSkip.value = currentCluster.spec.features?.enable_node_audit_skip || false
})

const { status: backupStatus } = setupBackupStatus()

const clusterId = computed(() => currentCluster.metadata.id!)

const { data: clusterStatus } = useResourceWatch<ClusterStatusSpec>(() => ({
  runtime: Runtime.Omni,
  resource: {
    namespace: DefaultNamespace,
    type: ClusterStatusType,
    id: clusterId.value,
  },
}))

// wait for the status, so that the Kubernetes and etcd parts don't flash on a cluster without them
const kubernetesEnabled = computed(() => clusterRunsKubernetes(clusterStatus.value))
const etcdEnabled = computed(() => clusterRunsEtcd(clusterStatus.value))
// a cluster without Kubernetes is a host pool
const kind = computed(() => clusterKind(clusterStatus.value))

const { data: kubernetesUpgradeStatus } = useResourceWatch<KubernetesUpgradeStatusSpec>(() => ({
  skip: !kubernetesEnabled.value,
  runtime: Runtime.Omni,
  resource: {
    namespace: DefaultNamespace,
    type: KubernetesUpgradeStatusType,
    id: clusterId.value,
  },
}))

const showStats = computed(() => {
  return (clusterStatus.value?.spec.machines?.total ?? 0) < clusterSizeStatsThreshold
})

const { data: usage } = useResourceWatch<KubernetesUsageSpec>(() => ({
  skip: !clusterStatus.value || !showStats.value || !kubernetesEnabled.value,
  runtime: Runtime.Omni,
  resource: {
    namespace: VirtualNamespace,
    type: KubernetesUsageType,
    id: clusterId.value,
  },
}))

const { data: talosUpgradeStatus } = useResourceWatch<TalosUpgradeStatusSpec>(() => ({
  runtime: Runtime.Omni,
  resource: {
    namespace: DefaultNamespace,
    type: TalosUpgradeStatusType,
    id: clusterId.value,
  },
}))

const { canManageClusterFeatures } = useClusterPermissions(clusterId)

const { data: features } = useFeatures()

const isEmbeddedDiscoveryServiceAvailable = computed(
  () =>
    gte(currentCluster.spec.talos_version!, 'v1.5.0') &&
    (features.value?.spec.embedded_discovery_service ?? false),
)

// Keeping the public service alongside the embedded one needs the multi-doc DiscoveryServiceConfig, which Talos
// uses only on version contract 1.14+. The VersionContract virtual resource reports whether the cluster's
// contract supports the multi-doc config.
const { data: versionContract } = useResourceGet<VersionContractSpec>(() => ({
  runtime: Runtime.Omni,
  resource: {
    namespace: VirtualNamespace,
    type: VersionContractType,
    id: clusterStatus.value?.spec.config_version_contract ?? '',
  },
  skip: !clusterStatus.value?.spec.config_version_contract,
}))

const supportsPublicDiscovery = computed(
  () => versionContract.value?.spec.discovery_service_multidoc_config ?? false,
)

const { data: talosVersionContract } = useResourceGet<VersionContractSpec>(() => ({
  runtime: Runtime.Omni,
  resource: {
    namespace: VirtualNamespace,
    type: VersionContractType,
    id: currentCluster.spec.talos_version ?? '',
  },
  skip: !currentCluster.spec.talos_version,
}))

async function setDiscoveryFeatures(useEmbedded: boolean, disablePublic: boolean) {
  const resource = JSON.parse(JSON.stringify(currentCluster)) as typeof currentCluster

  resource.spec.features ||= {}
  resource.spec.features.use_embedded_discovery_service = useEmbedded
  resource.spec.features.disable_public_discovery_service = disablePublic

  await ResourceService.Update(resource, currentCluster.metadata.version, withRuntime(Runtime.Omni))
}

const useEmbeddedDiscovery = computed(
  () => currentCluster.spec.features?.use_embedded_discovery_service ?? false,
)

const disablePublicDiscovery = computed(
  () => currentCluster.spec.features?.disable_public_discovery_service ?? false,
)

async function setClusterWorkloadProxy(value: boolean) {
  const resource = JSON.parse(JSON.stringify(currentCluster)) as typeof currentCluster

  resource.spec.features ||= {}
  resource.spec.features.enable_workload_proxy = value

  await ResourceService.Update(resource, currentCluster.metadata.version, withRuntime(Runtime.Omni))
}

async function setNodeAuditSkip(value: boolean) {
  const resource = JSON.parse(JSON.stringify(currentCluster)) as typeof currentCluster

  resource.spec.features ||= {}
  resource.spec.features.enable_node_audit_skip = value

  await ResourceService.Update(resource, currentCluster.metadata.version, withRuntime(Runtime.Omni))
}

async function setTalosCAPostQuantum(value: boolean) {
  const resource = JSON.parse(JSON.stringify(currentCluster)) as typeof currentCluster

  resource.spec.secrets_options ||= {}
  resource.spec.secrets_options.talos_ca_post_quantum = value

  try {
    await ResourceService.Update(
      resource,
      currentCluster.metadata.version,
      withRuntime(Runtime.Omni),
    )
  } catch (e) {
    showError(e instanceof Error ? e.message : String(e))
  }
}

async function setClusterEtcdBackupsConfig(spec: ClusterSpec) {
  if (isEqual(currentCluster.spec.backup_configuration, spec.backup_configuration)) {
    return
  }

  const resource = JSON.parse(JSON.stringify(currentCluster)) as typeof currentCluster

  resource.spec.backup_configuration = spec.backup_configuration

  await ResourceService.Update(resource, currentCluster.metadata.version, withRuntime(Runtime.Omni))
}

const { data: clusterMachineStatuses } = useResourceWatch<ClusterMachineStatusSpec>(() => ({
  runtime: Runtime.Omni,
  resource: {
    namespace: DefaultNamespace,
    type: ClusterMachineStatusType,
  },
  selectors: [`${LabelCluster}=${clusterId.value}`],
}))

const machinesWithErrors = computed(() =>
  clusterMachineStatuses.value.filter((m) => !!m.spec.last_config_error),
)

const clusterLocked = computed(() => {
  return currentCluster.metadata.annotations?.[ClusterLocked] !== undefined
})

const { data: dryRunStatuses } = useResourceWatch<DryRunStatusSpec>(() => ({
  skip: !clusterLocked.value,
  runtime: Runtime.Omni,
  resource: {
    namespace: DefaultNamespace,
    type: DryRunStatusType,
  },
  selectors: [`${LabelCluster}=${clusterId.value}`],
}))

// the machine status reports the cluster lock as a machine lock, the node has only the machine's own
const { data: machineSetNodes, loading: machineSetNodesLoading } =
  useResourceWatch<MachineSetNodeSpec>(() => ({
    skip: !clusterLocked.value,
    runtime: Runtime.Omni,
    resource: {
      namespace: DefaultNamespace,
      type: MachineSetNodeType,
    },
    selectors: [`${LabelCluster}=${clusterId.value}`],
  }))

const failedDryRuns = computed<DryRunFailure[]>(() => {
  if (machineSetNodesLoading.value) {
    return []
  }

  const machines = new Map(clusterMachineStatuses.value.map((m) => [m.metadata.id!, m]))
  const lockedOnTheirOwn = new Set(
    machineSetNodes.value
      .filter((n) => n.metadata.annotations?.[MachineLocked] !== undefined)
      .map((n) => n.metadata.id!),
  )

  return (
    dryRunStatuses.value
      .filter((s) => s.spec.outcome === DryRunStatusSpecOutcome.FAILED)
      // a machine locked on its own stays locked when the cluster is unlocked
      .filter((s) => !lockedOnTheirOwn.has(s.metadata.id!))
      .map((s) => {
        const labels = machines.get(s.metadata.id!)?.metadata.labels

        return {
          id: s.metadata.id!,
          name:
            labels?.[ClusterMachineStatusLabelNodeName] ||
            labels?.[LabelHostname] ||
            s.metadata.id!,
          error: s.spec.error,
        }
      })
      .sort((a, b) => a.name.localeCompare(b.name))
  )
})

const maxListedDryRunFailures = 5

const listedDryRunFailures = computed(() => failedDryRuns.value.slice(0, maxListedDryRunFailures))

const failureSeparator = (index: number) => {
  if (index < listedDryRunFailures.value.length - 1) {
    return ', '
  }

  const unlisted = failedDryRuns.value.length - listedDryRunFailures.value.length

  return unlisted ? ` and ${unlisted} more.` : '.'
}

const { data: secretRotationStatus } = useResourceWatch<ClusterSecretsRotationStatusSpec>(() => ({
  runtime: Runtime.Omni,
  resource: {
    namespace: DefaultNamespace,
    type: ClusterSecretsRotationStatusType,
    id: clusterId.value,
  },
}))

const getComponentInRotation = computed(() => {
  switch (secretRotationStatus.value?.spec.component) {
    case SecretRotationSpecComponent.TALOS_CA:
      return 'Talos CA'
    default:
      return ''
  }
})

// the zero value is omitted from the JSON, so an unset reason means not paused
const isPaused = (reason = OperationPauseReason.OPERATION_PAUSE_REASON_NONE) =>
  reason !== OperationPauseReason.OPERATION_PAUSE_REASON_NONE

const talosUpgradePaused = computed(() => isPaused(talosUpgradeStatus.value?.spec.pause_reason))

// healthchecks only gate a running Talos upgrade, so their statuses are only shown while one is in progress
const talosUpgradeGatedOnHealthChecks = computed(() => {
  const phase = talosUpgradeStatus.value?.spec.phase

  return (
    phase === TalosUpgradeStatusSpecPhase.Upgrading ||
    phase === TalosUpgradeStatusSpecPhase.UpdatingMachineSchematics
  )
})

const kubernetesUpgradePaused = computed(() =>
  isPaused(kubernetesUpgradeStatus.value?.spec.pause_reason),
)

const secretRotationPaused = computed(() => isPaused(secretRotationStatus.value?.spec.pause_reason))
</script>

<template>
  <div class="flex flex-col justify-start gap-base lg:flex-row lg:items-start">
    <div class="flex grow flex-col gap-base">
      <!-- wait for the status, the alert names the cluster or the host pool -->
      <TAlert
        v-if="clusterLocked && clusterStatus"
        :title="`${kind} is Locked`"
        type="warn"
        class="mb-compact"
      >
        <span class="block">
          All operations on this {{ kind.toLowerCase() }} are currently disabled. Config patches can
          be created, updated or deleted but these changes will not be applied while the
          {{ kind.toLowerCase() }} is locked.
        </span>
        <span v-if="failedDryRuns.length" class="mt-tight block">
          Pending config would fail on {{ failedDryRuns.length }}
          {{ failedDryRuns.length === 1 ? 'machine' : 'machines' }}:
          <template v-for="(failure, index) in listedDryRunFailures" :key="failure.id">
            <RouterLink
              class="link-primary"
              :to="{
                name: 'NodePendingUpdates',
                params: { cluster: clusterId, machine: failure.id },
              }"
            >
              {{ failure.name }}
            </RouterLink>
            <span>{{ failureSeparator(index) }}</span>
          </template>
          Unlocking still tries to apply it. A machine that rejects it keeps its current config.
        </span>
      </TAlert>
      <TAlert
        v-if="machinesWithErrors.length > 0"
        :title="`${machinesWithErrors.length} ${machinesWithErrors.length === 1 ? 'machine has' : 'machines have'} configuration errors`"
        type="error"
        class="mb-compact"
      >
        Open the cluster machine detail page for each affected node to view the error and recover.
      </TAlert>
      <div
        v-if="kubernetesEnabled"
        class="relative min-h-25 rounded border border-border-default bg-surface-card p-base"
      >
        <div
          class="flex w-full flex-wrap gap-tight transition-opacity duration-500 *:flex-1"
          :class="{ 'opacity-25': !showStats }"
        >
          <RadialBar
            title="CPU"
            :total="usage?.spec?.cpu?.capacity ?? 0"
            :items="[
              { label: 'Requests', value: usage?.spec?.cpu?.requests ?? 0 },
              { label: 'Limits', value: usage?.spec?.cpu?.limits ?? 0 },
            ]"
            :legend-formatter="(input) => input.toFixed(2)"
          />
          <RadialBar
            title="Pods"
            :total="usage?.spec?.pods?.capacity ?? 0"
            :items="[{ label: 'Requests', value: usage?.spec?.pods?.count ?? 0 }]"
          />
          <RadialBar
            title="Memory"
            :total="usage?.spec?.mem?.capacity ?? 0"
            :items="[
              { label: 'Requests', value: usage?.spec?.mem?.requests ?? 0 },
              { label: 'Limits', value: usage?.spec?.mem?.limits ?? 0 },
            ]"
            :legend-formatter="(bytes) => prettyBytes(bytes, { binary: true })"
          />
          <RadialBar
            title="Ephemeral Storage"
            :total="usage?.spec?.storage?.capacity ?? 0"
            :items="[
              { label: 'Requests', value: usage?.spec?.storage?.requests ?? 0 },
              { label: 'Limits', value: usage?.spec?.storage?.limits ?? 0 },
            ]"
            :legend-formatter="prettyBytes"
          />
        </div>
        <div
          v-if="!showStats"
          class="absolute top-0 right-0 bottom-0 left-0 flex items-center justify-center text-sm"
        >
          <div class="flex flex-col gap-tight">
            <div class="text-content-default">
              Kubernetes stats are disabled due to the size of the cluster
            </div>
          </div>
        </div>
      </div>
      <div
        v-if="kubernetesEnabled && kubernetesUpgradeStatus && kubernetesUpgradeStatus.spec.step"
        class="rounded border border-border-default bg-surface-card pt-base"
      >
        <div class="flex items-center gap-micro px-base pb-compact">
          <span class="flex-1 text-sm text-content-default">Kubernetes Update</span>
          <template v-if="kubernetesUpgradeStatus.spec.current_upgrade_version">
            <span class="rounded bg-surface-hover px-tight text-sm font-bold text-content-default">
              {{ kubernetesUpgradeStatus.spec.last_upgrade_version }}
            </span>
            <span>⇾</span>
            <span class="rounded bg-surface-hover px-tight text-sm font-bold text-content-default">
              {{ kubernetesUpgradeStatus.spec.current_upgrade_version }}
            </span>
          </template>
          <template v-else>
            <span class="text-sm text-content-default">Reverting back to</span>
            <span class="rounded bg-surface-hover px-tight text-sm font-bold text-content-default">
              {{ kubernetesUpgradeStatus.spec.last_upgrade_version }}
            </span>
          </template>
        </div>
        <div
          class="flex min-h-20 items-center gap-tight border-t-8 border-border-default p-compact text-xs"
        >
          <TIcon
            v-if="clusterLocked || kubernetesUpgradePaused"
            icon="pause-circle"
            class="h-6 w-6"
            aria-hidden="true"
          />
          <StatusGlyph
            v-else
            glyph="working"
            class="size-6 text-status-info-default"
            aria-hidden="true"
          />
          <div class="flex-1">
            {{ kubernetesUpgradeStatus.spec.step }}
            <template v-if="kubernetesUpgradeStatus.spec.status && !clusterLocked">
              - {{ kubernetesUpgradeStatus.spec.status }}
            </template>
            <template v-if="clusterLocked">
              - waiting for {{ kind.toLowerCase() }} to be unlocked
            </template>
          </div>
          <TButton
            v-if="
              kubernetesUpgradeStatus.spec.phase === KubernetesUpgradeStatusSpecPhase.Upgrading &&
              !clusterLocked
            "
            variant="secondary"
            class="place-self-end"
            icon="close"
            @click="revertKubernetesUpgrade(clusterId)"
          >
            Cancel
          </TButton>
        </div>
      </div>
      <div
        v-if="talosUpgradeStatus && talosUpgradeStatus.spec.status"
        class="rounded border border-border-default bg-surface-card pt-base"
      >
        <div class="flex items-center gap-micro px-base pb-compact">
          <span class="flex-1 text-sm text-content-default">Talos Update</span>
          <template v-if="talosUpgradeStatus.spec.current_upgrade_version">
            <span class="rounded bg-surface-hover px-tight text-sm font-bold text-content-default">
              {{ talosUpgradeStatus.spec.last_upgrade_version }}
            </span>
            <span>⇾</span>
            <span class="rounded bg-surface-hover px-tight text-sm font-bold text-content-default">
              {{ talosUpgradeStatus.spec.current_upgrade_version }}
            </span>
          </template>
          <template
            v-else-if="talosUpgradeStatus.spec.phase === TalosUpgradeStatusSpecPhase.Reverting"
          >
            <span class="text-sm text-content-default">Reverting back to</span>
            <span class="rounded bg-surface-hover px-tight text-sm font-bold text-content-default">
              {{ talosUpgradeStatus.spec.last_upgrade_version }}
            </span>
          </template>
          <template
            v-else-if="
              talosUpgradeStatus.spec.phase ===
              TalosUpgradeStatusSpecPhase.UpdatingMachineSchematics
            "
          >
            <span class="text-sm text-content-default">Updating Machine Schematics</span>
          </template>
        </div>
        <div
          class="flex min-h-20 items-center gap-tight border-t-8 border-border-default p-compact text-xs"
        >
          <TIcon v-if="clusterLocked || talosUpgradePaused" icon="pause-circle" class="h-6 w-6" />
          <StatusGlyph
            v-else
            glyph="working"
            class="size-6 text-status-info-default"
            aria-hidden="true"
          />
          <div class="min-w-0 flex-1 wrap-break-word">
            {{ talosUpgradeStatus.spec.status }}
            <template v-if="talosUpgradeStatus.spec.status && !clusterLocked">
              - {{ talosUpgradeStatus.spec.step }}
            </template>
            <template v-if="clusterLocked">
              - waiting for {{ kind.toLowerCase() }} to be unlocked
            </template>
          </div>
          <TButton
            v-if="
              talosUpgradeStatus.spec.phase === TalosUpgradeStatusSpecPhase.Upgrading &&
              talosUpgradeStatus.spec.current_upgrade_version &&
              !clusterLocked
            "
            variant="secondary"
            class="place-self-end"
            icon="close"
            @click="revertTalosUpgrade(clusterId)"
          >
            Cancel
          </TButton>
        </div>
      </div>
      <ClusterHealthChecks v-if="talosUpgradeGatedOnHealthChecks" :cluster-id="clusterId" />
      <div
        v-if="secretRotationStatus && secretRotationStatus.spec.status"
        class="rounded border border-border-default bg-surface-card pt-base"
      >
        <div class="flex items-center gap-micro px-base pb-compact">
          <span class="flex-1 text-sm text-content-default">Secret Rotation</span>
          <span class="text-sm text-content-default">{{ getComponentInRotation }}</span>
        </div>
        <div
          class="flex min-h-20 items-center gap-tight border-t-8 border-border-default p-compact text-xs"
        >
          <TIcon v-if="clusterLocked || secretRotationPaused" icon="pause-circle" class="h-6 w-6" />
          <StatusGlyph
            v-else
            glyph="working"
            class="size-6 text-status-info-default"
            aria-hidden="true"
          />
          <div class="flex-1">
            {{ secretRotationStatus.spec.status }}
            <template v-if="clusterLocked">
              - waiting for {{ kind.toLowerCase() }} to be unlocked
            </template>
            <template v-else-if="secretRotationStatus.spec.status">
              - {{ secretRotationStatus.spec.step }}
            </template>
          </div>
        </div>
      </div>
      <div class="flex flex-col gap-base xl:flex-row">
        <div class="flex-1 rounded border border-border-default bg-surface-card px-base py-base">
          <div class="mb-snug">
            <span class="text-sm text-content-default">Features</span>
          </div>
          <div class="flex flex-col gap-tight">
            <ClusterWorkloadProxyingCheckbox
              v-if="kubernetesEnabled"
              :model-value="enableWorkloadProxy"
              :disabled="!canManageClusterFeatures || !features?.spec.enable_workload_proxying"
              @update:model-value="(value) => setClusterWorkloadProxy(value)"
            />
            <NodeAuditSkipCheckbox
              v-if="kubernetesEnabled"
              :model-value="enableNodeAuditSkip"
              :disabled="!canManageClusterFeatures"
              @update:model-value="(value) => setNodeAuditSkip(value)"
            />
            <TalosCAPostQuantumCheckbox
              v-if="talosVersionContract?.spec.pqc_supported"
              :model-value="currentCluster.spec.secrets_options?.talos_ca_post_quantum ?? false"
              :disabled="!canManageClusterFeatures"
              @update:model-value="(value) => setTalosCAPostQuantum(value)"
            >
              <p>Prefer a post-quantum (ML-DSA) Talos CA for this cluster.</p>
              <p>
                The current Talos CA doesn't change. The preference applies the next time the Talos
                CA is rotated without choosing a key type.
              </p>
            </TalosCAPostQuantumCheckbox>
            <ClusterEtcdBackupCheckbox
              v-if="etcdEnabled"
              :backup-status="backupStatus"
              :cluster="currentCluster.spec"
              :disabled="!canManageClusterFeatures"
              @update:cluster="(spec) => setClusterEtcdBackupsConfig(spec)"
            />
            <DiscoveryServiceSwitcher
              :use-embedded="useEmbeddedDiscovery"
              :disable-public="disablePublicDiscovery"
              :embedded-available="isEmbeddedDiscoveryServiceAvailable"
              :public-configurable="supportsPublicDiscovery"
              :disabled="!canManageClusterFeatures"
              @change="
                ({ useEmbedded, disablePublic }) => setDiscoveryFeatures(useEmbedded, disablePublic)
              "
            />
          </div>
        </div>

        <div class="flex-1 rounded border border-border-default bg-surface-card px-base py-base">
          <div class="mb-snug">
            <span class="text-sm text-content-default">Labels</span>
          </div>
          <ItemLabels
            v-if="clusterStatus"
            :resource="clusterStatus"
            :add-label-func="canManageClusterFeatures ? addClusterLabels : undefined"
            :remove-label-func="canManageClusterFeatures ? removeClusterLabels : undefined"
          />
        </div>
      </div>
      <div class="flex-col rounded border border-border-default bg-surface-card pt-base">
        <div class="flex px-base pb-compact">
          <span class="text-sm text-content-default">Machines</span>
        </div>
        <div class="grid grid-cols-[repeat(4,1fr)_--spacing(24)] gap-snug">
          <ClusterMachines is-subgrid :cluster-i-d="clusterId" :cluster-locked />
        </div>
      </div>
    </div>

    <OverviewRightPanel
      :kubernetes-upgrade-status="kubernetesEnabled ? kubernetesUpgradeStatus : undefined"
      :talos-upgrade-status="talosUpgradeStatus"
      :etcd-backups="backupStatus"
      :cluster-id="currentCluster.metadata.id!"
      :failed-dry-runs="failedDryRuns"
      :cluster-machine-statuses="clusterMachineStatuses"
      :disable-public-discovery-service="disablePublicDiscovery"
    />
  </div>
</template>
