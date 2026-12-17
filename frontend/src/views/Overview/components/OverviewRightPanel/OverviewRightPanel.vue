<!--
Copyright (c) 2026 Sidero Labs, Inc.

Use of this software is governed by the Business Source License
included in the LICENSE file.
-->
<script setup lang="ts">
import * as semver from 'semver'
import { computed, markRaw, ref } from 'vue'

import { Runtime } from '@/api/common/omni.pb'
import type { Resource } from '@/api/grpc'
import type {
  ClusterDiagnosticsSpec,
  ClusterDiagnosticsSpecNode,
  ClusterMachineStatusSpec,
  ClusterStatusSpec,
  ControlPlaneStatusSpec,
  EtcdBackupStatusSpec,
  KubernetesStatusSpec,
  KubernetesUpgradeStatusSpec,
  TalosUpgradeStatusSpec,
} from '@/api/omni/specs/omni.pb'
import {
  KubernetesUpgradeStatusSpecPhase,
  TalosUpgradeStatusSpecPhase,
} from '@/api/omni/specs/omni.pb'
import {
  ClusterDiagnosticsType,
  ClusterLocked,
  ClusterStatusType,
  ControlPlaneStatusType,
  DefaultNamespace,
  EtcdBackupStatusType,
  KubernetesStatusType,
  LabelEnterprise,
  LabelNoKubernetes,
  MetricsNamespace,
  MinTalosVersion,
} from '@/api/resources'
import IconButton from '@/components/Button/IconButton.vue'
import TButton from '@/components/Button/TButton.vue'
import TIcon from '@/components/Icon/TIcon.vue'
import ManagedByTemplatesWarning from '@/components/ManagedByTemplatesWarning.vue'
import ClusterDestroy from '@/components/Modals/ClusterDestroy.vue'
import TSpinner from '@/components/Spinner/TSpinner.vue'
import StatusGlyph from '@/components/Status/StatusGlyph.vue'
import Tooltip from '@/components/Tooltip/Tooltip.vue'
import type { BackupsStatus } from '@/methods'
import { downloadKubeconfig, downloadTalosconfig, majorMinorVersion } from '@/methods'
import { useClusterPermissions } from '@/methods/auth'
import {
  clusterKind,
  clusterRunsEtcd,
  clusterRunsKubernetes,
  triggerEtcdBackup,
  updateClusterLock,
} from '@/methods/cluster'
import { useFeatures } from '@/methods/features'
import { controlPlaneMachineSetId } from '@/methods/machineset'
import { formatISO } from '@/methods/time'
import { useResourceWatch } from '@/methods/useResourceWatch'
import {
  appliedVersionContracts,
  discoveryServiceMinVersionContract,
  kubernetesDisabledMinVersionContract,
  minInitialVersionContract,
  parseVersionContract,
  versionContractRange,
} from '@/methods/versionContract'
import { showError, showWarning } from '@/notification'
import type { DryRunFailure } from '@/views/ClusterMachines/dryRunSummary'
import DryRunUnlockModal from '@/views/ClusterMachines/DryRunUnlockModal.vue'
import TClusterStatus from '@/views/Clusters/ClusterStatus.vue'
import ExportClusterTemplateModal from '@/views/Overview/components/ExportClusterTemplateModal.vue'
import DownloadSupportBundleModal from '@/views/Overview/components/OverviewRightPanel/DownloadSupportBundleModal.vue'
import OverviewOIDCToast from '@/views/Overview/components/OverviewRightPanel/OverviewOIDCToast.vue'
import OverviewRightPanelCondition from '@/views/Overview/components/OverviewRightPanel/OverviewRightPanelCondition.vue'
import OverviewRightPanelItem from '@/views/Overview/components/OverviewRightPanel/OverviewRightPanelItem.vue'
import UpdateKubernetesModal from '@/views/Overview/components/UpdateKubernetesModal.vue'
import UpdateTalosModal from '@/views/Overview/components/UpdateTalosModal.vue'
import UpdateVersionContractModal from '@/views/Overview/components/UpdateVersionContractModal.vue'

const {
  clusterId,
  kubernetesUpgradeStatus,
  talosUpgradeStatus,
  failedDryRuns = [],
  clusterMachineStatuses = [],
  disablePublicDiscoveryService,
} = defineProps<{
  clusterId: string
  kubernetesUpgradeStatus?: Resource<KubernetesUpgradeStatusSpec>
  talosUpgradeStatus?: Resource<TalosUpgradeStatusSpec>
  etcdBackups?: BackupsStatus
  failedDryRuns?: DryRunFailure[]
  clusterMachineStatuses?: Resource<ClusterMachineStatusSpec>[]
  disablePublicDiscoveryService?: boolean
}>()

const { data: clusterStatus } = useResourceWatch<ClusterStatusSpec>(() => ({
  runtime: Runtime.Omni,
  resource: {
    namespace: DefaultNamespace,
    type: ClusterStatusType,
    id: clusterId,
  },
}))

// wait for the status: a host pool has no Kubernetes and etcd, so don't show or watch them while it loads
const kubernetesEnabled = computed(() => clusterRunsKubernetes(clusterStatus.value))
const etcdEnabled = computed(() => clusterRunsEtcd(clusterStatus.value))
// a cluster without Kubernetes is a host pool
const kind = computed(() => clusterKind(clusterStatus.value))

const { data: backupStatus } = useResourceWatch<EtcdBackupStatusSpec>(() => ({
  skip: !etcdEnabled.value,
  runtime: Runtime.Omni,
  resource: {
    namespace: MetricsNamespace,
    type: EtcdBackupStatusType,
    id: clusterId,
  },
}))

const { data: controlPlaneStatus } = useResourceWatch<ControlPlaneStatusSpec>(() => ({
  skip: !etcdEnabled.value,
  runtime: Runtime.Omni,
  resource: {
    namespace: DefaultNamespace,
    type: ControlPlaneStatusType,
    id: controlPlaneMachineSetId(clusterId),
  },
}))

const { data: kubernetesStatus } = useResourceWatch<KubernetesStatusSpec>(() => ({
  skip: !kubernetesEnabled.value,
  runtime: Runtime.Omni,
  resource: {
    namespace: DefaultNamespace,
    type: KubernetesStatusType,
    id: clusterId,
  },
}))

const { data: clusterDiagnostics } = useResourceWatch<ClusterDiagnosticsSpec>(() => ({
  runtime: Runtime.Omni,
  resource: {
    namespace: DefaultNamespace,
    type: ClusterDiagnosticsType,
    id: clusterId,
  },
}))

const numNodesWithDiagnostics = computed(() => {
  return clusterDiagnostics.value?.spec.nodes?.length || 0
})

const numTotalDiagnostics = computed(() => {
  const nodes: ClusterDiagnosticsSpecNode[] = clusterDiagnostics.value?.spec.nodes || []
  return nodes.reduce((sum, node) => sum + (node.num_diagnostics || 0), 0) || 0
})

enum Update {
  Talos,
  Kubernetes,
}

const lastBackupError = computed(() => {
  return backupStatus.value?.spec.error
})

const backupTime = computed(() => {
  const t = backupStatus.value?.spec.last_backup_time

  if (!t) {
    return 'Never'
  }

  return formatISO(t, 'yyyy-LL-dd HH:mm:ss')
})

const { data: features } = useFeatures()

const startingEtcdBackup = ref(false)

const runEtcdBackup = async () => {
  startingEtcdBackup.value = true

  try {
    await triggerEtcdBackup(clusterId)
  } catch (e) {
    showError('Failed to Trigger Manual Etcd Backup', e.message)
  }

  startingEtcdBackup.value = false
}

const kubernetesUpgradeAvailable = () => {
  return (kubernetesUpgradeStatus?.spec.upgrade_versions?.length ?? 0) > 0
}

const talosUpdateAvailable = () => {
  return (talosUpgradeStatus?.spec.upgrade_versions?.length ?? 0) > 0
}

const getUpgradeAvailable = (spec: {
  last_upgrade_version?: string
  current_upgrade_version?: string
  upgrade_versions?: string[]
}) => {
  if (spec.current_upgrade_version || !spec.upgrade_versions || !spec.last_upgrade_version) {
    return []
  }

  return spec.upgrade_versions.filter((version: string) => {
    return semver.compare(spec.last_upgrade_version!, version) === -1
  })
}

const kubernetesVersion = computed(() => {
  return getVersion(kubernetesUpgradeStatus!.spec)
})

const talosVersion = computed(() => {
  return getVersion(talosUpgradeStatus!.spec)
})

const newKubernetesVersionsAvailable = computed(() => {
  return getUpgradeAvailable(kubernetesUpgradeStatus!.spec)
})

const newTalosVersionsAvailable = computed(() => {
  return getUpgradeAvailable(talosUpgradeStatus!.spec)
})

const talosUpgradeInProgress = computed(() => {
  const phase = talosUpgradeStatus?.spec.phase

  return (
    phase === TalosUpgradeStatusSpecPhase.Upgrading ||
    phase === TalosUpgradeStatusSpecPhase.Reverting
  )
})

const kubernetesUpgradeInProgress = computed(() => {
  const phase = kubernetesUpgradeStatus?.spec.phase

  return (
    phase === KubernetesUpgradeStatusSpecPhase.Upgrading ||
    phase === KubernetesUpgradeStatusSpecPhase.Reverting
  )
})

const talosUpdateDisabledReason = computed(() => {
  if (locked.value) return 'Talos updates are disabled when the cluster is locked.'

  if (kubernetesUpgradeInProgress.value) {
    return 'Talos updates are disabled while a Kubernetes upgrade is in progress.'
  }

  return ''
})

const kubernetesUpdateDisabledReason = computed(() => {
  if (locked.value) return 'Kubernetes updates are disabled when the cluster is locked.'

  if (talosUpgradeInProgress.value) {
    return 'Kubernetes updates are disabled while a Talos upgrade is in progress.'
  }

  return ''
})

const withDisabledReason = (description: string, disabledReason: string) => {
  return disabledReason ? `${description}. ${disabledReason}` : description
}

const getVersion = (spec: { last_upgrade_version?: string; current_upgrade_version?: string }) => {
  if (spec.current_upgrade_version && spec.last_upgrade_version) {
    return `${spec.last_upgrade_version} ⇾ ${spec.current_upgrade_version}`
  }

  return spec.last_upgrade_version
}

const openClusterUpdate = (type: Update) => {
  switch (type) {
    case Update.Kubernetes:
      if (canUpdateKubernetes.value && !kubernetesUpdateDisabledReason.value) {
        updateKubernetesModalOpen.value = true
      }
      break
    case Update.Talos:
      if (canUpdateTalos.value && !talosUpdateDisabledReason.value) {
        updateTalosModalOpen.value = true
      }
      break
  }
}

const locked = computed(() => {
  return clusterStatus.value?.metadata.annotations?.[ClusterLocked] !== undefined
})

const unlockModalOpen = ref(false)
const updatingLock = ref(false)

const updateLock = async (lock: boolean) => {
  if (!clusterStatus.value?.metadata.id) {
    return
  }

  try {
    updatingLock.value = true

    await updateClusterLock(clusterStatus.value.metadata.id, lock)

    unlockModalOpen.value = false
  } catch (e) {
    showError(`Failed To Update ${kind.value} Lock`, e.message)
  } finally {
    updatingLock.value = false
  }
}

const onLockClick = () => {
  if (locked.value && failedDryRuns.length) {
    unlockModalOpen.value = true

    return
  }

  updateLock(!locked.value)
}

const {
  canUpdateKubernetes,
  canUpdateTalos,
  canDownloadKubeconfig,
  canDownloadTalosconfig,
  canDownloadSupportBundle,
  canAddClusterMachines,
  canRemoveClusterMachines,
  canManageClusterFeatures,
  canReadConfigPatches,
} = useClusterPermissions(computed(() => clusterId))

const scaleDisabled = computed(() => !canAddClusterMachines.value || locked.value)

const kubernetesUpdateDisabled = computed(
  () =>
    !canUpdateKubernetes.value ||
    !kubernetesUpgradeAvailable() ||
    !!kubernetesUpdateDisabledReason.value,
)

const talosUpdateDisabled = computed(
  () => !canUpdateTalos.value || !talosUpdateAvailable() || !!talosUpdateDisabledReason.value,
)

const lockDisabled = computed(() => !canManageClusterFeatures.value || updatingLock.value)

const destroyDisabled = computed(() => !canRemoveClusterMachines.value || locked.value)

const talosMinor = computed(() => parseVersionContract(clusterStatus.value?.spec.talos_version))

const initialVersionContract = computed(() =>
  parseVersionContract(clusterStatus.value?.spec.initial_talos_version),
)

const currentVersionContract = computed(
  () =>
    parseVersionContract(clusterStatus.value?.spec.config_version_contract) ??
    initialVersionContract.value,
)

const versionContractFloor = computed(() => {
  const initial = initialVersionContract.value

  if (!initial) return undefined

  const floors = [
    {
      active: clusterMachineStatuses.some(
        (status) => status.metadata.labels?.[LabelNoKubernetes] !== undefined,
      ),
      contract: kubernetesDisabledMinVersionContract,
      requirement: `Machines without Kubernetes need ${majorMinorVersion(kubernetesDisabledMinVersionContract)} or newer`,
    },
    {
      active: !!disablePublicDiscoveryService,
      contract: discoveryServiceMinVersionContract,
      requirement: `A disabled public discovery service needs ${majorMinorVersion(discoveryServiceMinVersionContract)} or newer`,
    },
  ]

  return floors.find(({ active, contract }) => active && semver.gt(contract, initial))
})

const versionContracts = computed(() => {
  if (!initialVersionContract.value || !talosMinor.value) return []

  return versionContractRange(
    initialVersionContract.value,
    talosMinor.value,
    versionContractFloor.value?.contract,
  )
})

const versionContractDisabledReason = computed(() => {
  if (
    initialVersionContract.value &&
    semver.lt(initialVersionContract.value, minInitialVersionContract)
  ) {
    return `The Talos config contract of clusters created before Talos ${majorMinorVersion(minInitialVersionContract)} can't be changed.`
  }

  const talosVersion = semver.coerce(clusterStatus.value?.spec.talos_version)

  if (talosVersion && semver.lt(talosVersion, MinTalosVersion)) {
    return `Talos config contract changes are disabled while the cluster runs Talos older than ${MinTalosVersion}.`
  }

  if (talosUpgradeInProgress.value) {
    return 'Talos config contract changes are disabled while a Talos upgrade is in progress.'
  }

  // a new cluster reports Upgrading until it is first healthy
  if (kubernetesUpgradeInProgress.value && kubernetesUpgradeStatus?.spec.last_upgrade_version) {
    return 'Talos config contract changes are disabled while a Kubernetes upgrade is in progress.'
  }

  if (versionContractFloor.value && talosMinor.value && versionContracts.value.length <= 1) {
    return `${versionContractFloor.value.requirement}, and Talos ${majorMinorVersion(talosMinor.value)} has no newer contract.`
  }

  return ''
})

const versionContractUpdateDisabled = computed(
  () =>
    !canManageClusterFeatures.value ||
    versionContracts.value.length <= 1 ||
    !!versionContractDisabledReason.value,
)

const appliedVersionContractGroups = computed(() => appliedVersionContracts(clusterMachineStatuses))

const machinesBehindVersionContract = computed(() => {
  const current = currentVersionContract.value

  if (!current) return []

  return appliedVersionContractGroups.value.filter((group) => !semver.eq(group.contract, current))
})

// the version contract every machine still runs, which the dialog offers as the way back
const appliedVersionContract = computed(() => {
  const [group, ...rest] = appliedVersionContractGroups.value
  const current = currentVersionContract.value

  if (!group || rest.length || !current || semver.eq(group.contract, current)) return undefined

  return group.contract
})

const failedMachineCount = (machines: string[]) =>
  clusterMachineStatuses.filter(
    (status) => machines.includes(status.metadata.id!) && status.spec.last_config_error,
  ).length

// machines still on another contract are a warning only when the new config failed on them, otherwise it is still rolling out
const versionContractConfigFailed = computed(() =>
  machinesBehindVersionContract.value.some(({ machines }) => failedMachineCount(machines) > 0),
)

const machinesBehindVersionContractDescription = computed(() => {
  if (!currentVersionContract.value) return ''

  const total = clusterMachineStatuses.length
  const current = majorMinorVersion(currentVersionContract.value)

  return machinesBehindVersionContract.value
    .map(({ contract, machines }) => {
      const failed = failedMachineCount(machines)

      const reason =
        failed === machines.length
          ? `because the ${current} config failed`
          : `and ${machines.length === 1 ? "hasn't" : "haven't"} applied the ${current} config yet`

      return `${machines.length} of ${total} ${total === 1 ? 'machine' : 'machines'} still ${machines.length === 1 ? 'runs' : 'run'} ${majorMinorVersion(contract)} configs ${reason}.`
    })
    .concat('See the Machines list.')
    .join(' ')
})

const openVersionContractUpdate = () => {
  if (!versionContractUpdateDisabled.value) updateVersionContractModalOpen.value = true
}

const clusterDestroyModalOpen = ref(false)
const downloadSupportBundleModalOpen = ref(false)
const updateTalosModalOpen = ref(false)
const updateKubernetesModalOpen = ref(false)
const updateVersionContractModalOpen = ref(false)
const exportClusterTemplateModalOpen = ref(false)
</script>

<template>
  <div class="min-w-67 rounded border border-border-default bg-surface-card py-base">
    <div class="flex flex-col gap-compact px-compact lg:px-base">
      <h3 class="text-sm text-content-default">{{ kind }} Details</h3>
      <ManagedByTemplatesWarning warning-style="short" />
      <OverviewRightPanelItem
        v-if="clusterStatus?.metadata.created"
        name="Created"
        :value="formatISO(clusterStatus.metadata.created, 'yyyy-LL-dd HH:mm:ss')"
      />
      <OverviewRightPanelItem v-if="clusterStatus" name="Status">
        <TClusterStatus :cluster="clusterStatus" />
      </OverviewRightPanelItem>
      <OverviewRightPanelItem
        v-if="clusterStatus?.spec.machines?.total"
        name="Machines Healthy"
        :value="`${clusterStatus.spec.machines.healthy ?? 0}/${clusterStatus.spec.machines.total}`"
      />
      <OverviewRightPanelItem v-if="numNodesWithDiagnostics > 0" name="Node Warnings">
        <div class="flex items-center gap-micro">
          {{ numTotalDiagnostics }} (in {{ numNodesWithDiagnostics }} nodes)
          <Tooltip
            description="Some machines have diagnostic warnings. See the machines section for details."
          >
            <TIcon class="h-4 w-4 text-status-warning-default" icon="exclamation-triangle" />
          </Tooltip>
        </div>
      </OverviewRightPanelItem>
      <OverviewRightPanelItem v-if="talosUpgradeStatus" name="Talos Version">
        <div class="inline-flex items-center gap-tight">
          {{ talosVersion }}
          <span
            v-if="clusterStatus?.metadata.labels?.[LabelEnterprise] !== undefined"
            class="resource-label"
          >
            enterprise
          </span>
        </div>
        <Tooltip
          v-if="newTalosVersionsAvailable?.length"
          :description="
            withDisabledReason(
              `Newer Talos versions are available: ${newTalosVersionsAvailable.join(', ')}`,
              !canUpdateTalos
                ? 'You do not have permission to update Talos.'
                : talosUpdateDisabledReason,
            )
          "
        >
          <TIcon
            v-if="newTalosVersionsAvailable"
            class="h-4 w-4"
            :class="
              !canUpdateTalos || talosUpdateDisabledReason
                ? 'cursor-not-allowed opacity-50'
                : 'cursor-pointer'
            "
            icon="upgrade-available"
            @click="openClusterUpdate(Update.Talos)"
          />
        </Tooltip>

        <UpdateTalosModal
          v-if="clusterStatus?.metadata.id"
          v-model:open="updateTalosModalOpen"
          :cluster-name="clusterStatus.metadata.id"
        />
      </OverviewRightPanelItem>
      <OverviewRightPanelItem v-if="currentVersionContract" name="Talos Config Contract">
        <Tooltip
          v-if="locked && appliedVersionContract"
          :description="`Configs in the Talos ${majorMinorVersion(currentVersionContract)} format apply when you unlock.`"
        >
          <span>
            {{ majorMinorVersion(appliedVersionContract) }} ⇾
            {{ majorMinorVersion(currentVersionContract) }}
          </span>
        </Tooltip>
        <template v-else>
          {{ majorMinorVersion(currentVersionContract) }}
          <Tooltip
            v-if="machinesBehindVersionContract.length"
            :description="machinesBehindVersionContractDescription"
          >
            <StatusGlyph
              v-if="versionContractConfigFailed"
              class="size-4"
              glyph="warning"
              tone="warning"
            />
            <StatusGlyph
              v-else
              class="size-4"
              :glyph="locked ? 'waiting' : 'working'"
              tone="info"
            />
          </Tooltip>
          <Tooltip
            v-else-if="
              talosMinor &&
              semver.lt(currentVersionContract, talosMinor) &&
              !versionContractUpdateDisabled
            "
            :description="`Configs use the Talos ${majorMinorVersion(currentVersionContract)} format. The cluster runs Talos ${majorMinorVersion(talosMinor)}.`"
          >
            <TIcon
              class="h-4 w-4 cursor-pointer"
              icon="upgrade-available"
              @click="openVersionContractUpdate"
            />
          </Tooltip>
        </template>

        <UpdateVersionContractModal
          v-if="clusterStatus?.metadata.id && initialVersionContract && talosMinor"
          v-model:open="updateVersionContractModalOpen"
          :cluster-id="clusterStatus.metadata.id"
          :locked="locked"
          :ready="!!clusterStatus.spec.ready"
          :talos="talosMinor.version"
          :initial="initialVersionContract.version"
          :current="currentVersionContract.version"
          :floor="versionContractFloor"
          :applied="appliedVersionContract?.version"
        />
      </OverviewRightPanelItem>
      <OverviewRightPanelItem
        v-if="kubernetesEnabled && kubernetesUpgradeStatus"
        name="Kubernetes Version"
      >
        <div>{{ kubernetesVersion }}</div>
        <Tooltip
          v-if="newKubernetesVersionsAvailable?.length"
          :description="
            withDisabledReason(
              `Newer Kubernetes versions are available: ${newKubernetesVersionsAvailable.join(', ')}`,
              !canUpdateKubernetes
                ? 'You do not have permission to update Kubernetes.'
                : kubernetesUpdateDisabledReason,
            )
          "
        >
          <TIcon
            class="h-4 w-4"
            :class="
              !canUpdateKubernetes || kubernetesUpdateDisabledReason
                ? 'cursor-not-allowed opacity-50'
                : 'cursor-pointer'
            "
            icon="upgrade-available"
            @click="openClusterUpdate(Update.Kubernetes)"
          />
        </Tooltip>

        <UpdateKubernetesModal
          v-if="clusterStatus?.metadata.id"
          v-model:open="updateKubernetesModalOpen"
          :cluster-name="clusterStatus.metadata.id"
        />
      </OverviewRightPanelItem>
    </div>
    <template v-if="clusterStatus?.spec">
      <!-- the control plane runs etcd, it's what the conditions and backups below are about -->
      <template v-if="etcdEnabled">
        <div class="my-snug h-px bg-surface-hover" />
        <div class="flex flex-col gap-compact px-compact lg:px-base">
          <h3 class="text-sm text-content-default">Control Plane</h3>
          <OverviewRightPanelItem name="Ready">
            <span :class="clusterStatus.spec.controlplaneReady ? '' : 'text-status-danger-text'">
              {{ clusterStatus.spec.controlplaneReady ? 'Yes' : 'No' }}
            </span>
          </OverviewRightPanelItem>
          <OverviewRightPanelItem v-if="clusterStatus.metadata.created" name="Last Backup">
            <div v-if="startingEtcdBackup" class="flex gap-micro">
              Starting...
              <TSpinner class="h-4 w-4" />
            </div>
            <template v-else>
              <Tooltip v-if="lastBackupError">
                <template #description>
                  <div class="max-w-lg wrap-break-word">{{ lastBackupError }}</div>
                </template>
                <TIcon class="h-4 w-4 text-status-warning-default" icon="exclamation-triangle" />
              </Tooltip>
              {{ backupTime }}
              <Tooltip
                v-if="etcdBackups?.enabled"
                :description="
                  !canManageClusterFeatures
                    ? 'You do not have permission to trigger etcd backups.'
                    : 'Trigger Etcd Backup'
                "
              >
                <IconButton
                  icon="play-circle"
                  aria-label="Trigger Etcd Backup"
                  class="p-0 enabled:text-status-success-text enabled:hover:text-status-success-text"
                  :disabled="!canManageClusterFeatures"
                  @click="runEtcdBackup"
                />
              </Tooltip>
            </template>
          </OverviewRightPanelItem>
          <OverviewRightPanelCondition
            v-for="condition in controlPlaneStatus?.spec.conditions"
            :key="condition.type?.toString()"
            :condition="condition"
          />
        </div>
      </template>
      <template v-if="kubernetesEnabled">
        <div class="my-snug h-px bg-surface-hover" />
        <div class="flex flex-col gap-compact px-compact lg:px-base">
          <h3 class="text-sm text-content-default">Kubernetes</h3>
          <OverviewRightPanelItem
            name="API Available"
            :value="clusterStatus.spec.kubernetesAPIReady ? 'Yes' : 'No'"
          />
          <OverviewRightPanelItem
            v-if="kubernetesStatus && kubernetesStatus.spec.nodes"
            name="Nodes"
            :value="kubernetesStatus.spec.nodes.length ?? 0"
          />
        </div>
      </template>
      <div class="my-snug h-px bg-surface-hover" />
      <div class="flex flex-col gap-compact px-compact lg:px-base">
        <Tooltip
          v-if="kubernetesEnabled"
          :disabled="canDownloadKubeconfig"
          description="You do not have permission to download kubeconfig."
        >
          <TButton
            :disabled="!canDownloadKubeconfig"
            variant="primary"
            icon="kube-config"
            icon-position="left"
            @click="
              () => {
                downloadKubeconfig(clusterStatus!.metadata.id!)
                showWarning('Note on kubectl', { description: markRaw(OverviewOIDCToast) })
              }
            "
          >
            Download
            <code>kubeconfig</code>
          </TButton>
        </Tooltip>

        <Tooltip
          :disabled="canDownloadTalosconfig"
          description="You do not have permission to download talosconfig."
        >
          <TButton
            :disabled="!canDownloadTalosconfig"
            variant="primary"
            icon="talos-config"
            icon-position="left"
            @click="
              () => downloadTalosconfig(clusterStatus!.metadata.id!, features?.spec.account?.name)
            "
          >
            Download
            <code>talosconfig</code>
          </TButton>
        </Tooltip>

        <Tooltip
          :disabled="canDownloadSupportBundle"
          description="You do not have permission to download support bundles."
        >
          <TButton
            :disabled="!canDownloadSupportBundle"
            variant="primary"
            icon="lifebuoy"
            icon-position="left"
            aria-haspopup="dialog"
            @click="downloadSupportBundleModalOpen = true"
          >
            Download Support Bundle
          </TButton>
        </Tooltip>

        <!-- the cluster templates don't support the clusters without Kubernetes yet -->
        <Tooltip
          v-if="kubernetesEnabled"
          :disabled="canReadConfigPatches"
          description="You do not have permission to view config patches."
        >
          <TButton
            variant="primary"
            icon="kube-config"
            icon-position="left"
            :disabled="!canReadConfigPatches"
            @click="exportClusterTemplateModalOpen = true"
          >
            Export Cluster Template
          </TButton>
        </Tooltip>
      </div>
      <div class="my-snug h-px bg-surface-hover" />
      <div class="flex flex-col gap-compact px-compact lg:px-base">
        <Tooltip
          :disabled="!scaleDisabled"
          :description="
            !canAddClusterMachines
              ? `You do not have permission to scale this ${kind.toLowerCase()}.`
              : `${kind} scaling is disabled when the ${kind.toLowerCase()} is locked.`
          "
        >
          <TButton
            is="router-link"
            variant="highlighted"
            icon="nodes"
            icon-position="left"
            :disabled="scaleDisabled"
            :to="{
              name: 'ClusterScale',
              params: { cluster: clusterId },
            }"
          >
            {{ kind }} Scaling
          </TButton>
        </Tooltip>

        <Tooltip
          v-if="kubernetesEnabled"
          :disabled="!kubernetesUpdateDisabled"
          :description="
            !canUpdateKubernetes
              ? 'You do not have permission to update Kubernetes.'
              : kubernetesUpdateDisabledReason || 'No Kubernetes updates are available.'
          "
        >
          <TButton
            variant="primary"
            icon="kubernetes"
            icon-position="left"
            :disabled="kubernetesUpdateDisabled"
            @click="openClusterUpdate(Update.Kubernetes)"
          >
            Update Kubernetes
          </TButton>
        </Tooltip>

        <Tooltip
          :disabled="!talosUpdateDisabled"
          :description="
            !canUpdateTalos
              ? 'You do not have permission to update Talos.'
              : talosUpdateDisabledReason || 'No Talos updates are available.'
          "
        >
          <TButton
            variant="primary"
            icon="sidero-monochrome"
            icon-position="left"
            :disabled="talosUpdateDisabled"
            @click="openClusterUpdate(Update.Talos)"
          >
            Update Talos
          </TButton>
        </Tooltip>

        <Tooltip
          :disabled="!versionContractUpdateDisabled"
          :description="
            !canManageClusterFeatures
              ? 'You do not have permission to update cluster configuration.'
              : versionContractDisabledReason || 'No other Talos config contracts are available.'
          "
        >
          <TButton
            variant="primary"
            icon="document"
            icon-position="left"
            :disabled="versionContractUpdateDisabled"
            @click="openVersionContractUpdate"
          >
            Update Config Contract
          </TButton>
        </Tooltip>

        <Tooltip
          :disabled="canReadConfigPatches"
          description="You do not have permission to view config patches."
        >
          <TButton
            is="router-link"
            variant="primary"
            icon="settings"
            icon-position="left"
            :disabled="!canReadConfigPatches"
            :to="{
              name: 'ClusterConfigPatches',
              params: { cluster: clusterId },
            }"
          >
            Config Patches
          </TButton>
        </Tooltip>

        <Tooltip
          :disabled="!lockDisabled"
          :description="
            !canManageClusterFeatures
              ? `You do not have permission to lock or unlock this ${kind.toLowerCase()}.`
              : 'Updating lock state.'
          "
        >
          <TButton
            variant="primary"
            :icon="locked ? 'locked' : 'unlocked'"
            icon-position="left"
            :disabled="lockDisabled"
            @click="onLockClick"
          >
            {{ locked ? `Unlock ${kind}` : `Lock ${kind}` }}
          </TButton>
        </Tooltip>

        <Tooltip
          :disabled="!destroyDisabled"
          :description="
            !canRemoveClusterMachines
              ? `You do not have permission to destroy this ${kind.toLowerCase()}.`
              : `${kind} deletion is disabled when the ${kind.toLowerCase()} is locked.`
          "
        >
          <TButton
            class="enabled:text-status-danger-text"
            variant="secondary"
            icon="delete"
            icon-position="left"
            :disabled="destroyDisabled"
            aria-haspopup="dialog"
            @click="clusterDestroyModalOpen = true"
          >
            Destroy {{ kind }}
          </TButton>
        </Tooltip>

        <DryRunUnlockModal
          v-model:open="unlockModalOpen"
          :title="`Unlock ${kind.toLowerCase()} ${clusterId}?`"
          :action-label="`Unlock ${kind.toLowerCase()}`"
          :cluster-id="clusterId"
          :failures="failedDryRuns"
          :loading="updatingLock"
          @confirm="updateLock(false)"
        >
          Pending config would fail on {{ failedDryRuns.length }}
          {{ failedDryRuns.length === 1 ? 'machine' : 'machines' }}. Unlocking still tries to apply
          it. A machine that rejects it keeps its current config.
        </DryRunUnlockModal>

        <ClusterDestroy
          v-model:open="clusterDestroyModalOpen"
          :cluster-id="clusterStatus.metadata.id!"
          :kind
        />

        <DownloadSupportBundleModal
          v-model:open="downloadSupportBundleModalOpen"
          :cluster-id="clusterStatus.metadata.id!"
          :kind
        />

        <ExportClusterTemplateModal
          v-model:open="exportClusterTemplateModalOpen"
          :cluster-id="clusterStatus.metadata.id!"
          :kind
        />
      </div>
    </template>
    <div v-else class="flex items-center justify-center p-compact">
      <TSpinner class="h-6 w-6" />
    </div>
  </div>
</template>
