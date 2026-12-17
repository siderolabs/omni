<!--
Copyright (c) 2026 Sidero Labs, Inc.

Use of this software is governed by the Business Source License
included in the LICENSE file.
-->
<script setup lang="ts">
import { gte } from 'semver'
import { computed } from 'vue'
import { useRoute } from 'vue-router'

import { Runtime } from '@/api/common/omni.pb'
import type { Resource } from '@/api/grpc'
import type { InfraProviderStatusSpec } from '@/api/omni/specs/infra.pb'
import type {
  ClusterMachineIdentitySpec,
  ClusterSpec,
  ClusterStatusSpec,
  KubernetesUpgradeManifestStatusSpec,
  MachineStatusMetricsSpec,
} from '@/api/omni/specs/omni.pb'
import {
  ClusterMachineIdentityType,
  ClusterStatusType,
  ClusterType,
  DefaultNamespace,
  EphemeralNamespace,
  InfraProviderNamespace,
  InfraProviderStatusType,
  KubernetesUpgradeManifestStatusType,
  MachineStatusMetricsID,
  MachineStatusMetricsType,
  TalosRuntimeNamespace,
  TalosServiceType,
} from '@/api/resources'
import type { ServiceSpec } from '@/api/talos/v1alpha1.pb'
import type { SideBarItem } from '@/components/SideBar/TSideBarList.vue'
import TSidebarList from '@/components/SideBar/TSideBarList.vue'
import UserInfo from '@/components/UserInfo/UserInfo.vue'
import { setupBackupStatus } from '@/methods'
import { useClusterPermissions, usePermissions } from '@/methods/auth'
import { clusterKind, clusterRunsEtcd, clusterRunsKubernetes } from '@/methods/cluster'
import { useFeatures, useIsEnterprise } from '@/methods/features'
import { useIdentity } from '@/methods/identity'
import { useResourceGet } from '@/methods/useResourceGet'
import { useResourceWatch } from '@/methods/useResourceWatch'
import ExposedServiceSideBar from '@/views/ExposedService/ExposedServiceSideBar.vue'

const route = useRoute()
const { avatar, fullname, identity } = useIdentity()

const { data: featuresConfig } = useFeatures()
const {
  canManageBackupStore,
  canManageUsers,
  canReadAuditLog,
  canReadClusters,
  canReadInstallationMedia,
  canReadJoinTokens,
  canReadMachineConfigPatches,
  canReadMachines,
} = usePermissions()
const isEnterpriseFactory = useIsEnterprise()
const { status: backupStatus } = setupBackupStatus()

const currentCluster = computed(() =>
  'cluster' in route.params ? route.params.cluster : undefined,
)
const currentMachine = computed(() =>
  'machine' in route.params ? route.params.machine : undefined,
)

const {
  canReadConfigPatches,
  canSyncKubernetesManifests,
  canReadKubernetesManifests,
  canManageClusterFeatures,
} = useClusterPermissions(currentCluster)

const { data: machineMetrics } = useResourceWatch<MachineStatusMetricsSpec>({
  resource: {
    namespace: EphemeralNamespace,
    type: MachineStatusMetricsType,
    id: MachineStatusMetricsID,
  },
  runtime: Runtime.Omni,
})

const { data: infraProviderStatuses } = useResourceWatch<InfraProviderStatusSpec>(() => ({
  skip: !canReadMachines.value,
  resource: {
    namespace: InfraProviderNamespace,
    type: InfraProviderStatusType,
  },
  runtime: Runtime.Omni,
}))

const { data: clusterStatus } = useResourceWatch<ClusterStatusSpec>(() => ({
  skip: !currentCluster.value,
  runtime: Runtime.Omni,
  resource: {
    namespace: DefaultNamespace,
    type: ClusterStatusType,
    id: currentCluster.value!,
  },
}))

// wait for the status: a host pool doesn't have the Kubernetes and etcd items, so don't show them while it loads
const kubernetesEnabled = computed(() => clusterRunsKubernetes(clusterStatus.value))
const etcdEnabled = computed(() => clusterRunsEtcd(clusterStatus.value))

const { data: kubernetesUpgradeManifestStatus } =
  useResourceWatch<KubernetesUpgradeManifestStatusSpec>(() => ({
    skip: !currentCluster.value || !kubernetesEnabled.value,
    runtime: Runtime.Omni,
    resource: {
      namespace: DefaultNamespace,
      type: KubernetesUpgradeManifestStatusType,
      id: currentCluster.value!,
    },
  }))

const { data: cluster } = useResourceWatch<ClusterSpec>(() => ({
  skip: !currentCluster.value,
  runtime: Runtime.Omni,
  resource: {
    namespace: DefaultNamespace,
    type: ClusterType,
    id: currentCluster.value!,
  },
}))

const { data: services } = useResourceWatch<ServiceSpec>(() => ({
  skip: !currentMachine.value,
  resource: {
    type: TalosServiceType,
    namespace: TalosRuntimeNamespace,
  },
  runtime: Runtime.Talos,
  context: {
    cluster: currentCluster.value,
    node: currentMachine.value,
  },
}))

const { data: nodename } = useResourceGet<ClusterMachineIdentitySpec>(() => ({
  skip: !currentCluster.value || !currentMachine.value,
  runtime: Runtime.Omni,
  resource: {
    namespace: DefaultNamespace,
    type: ClusterMachineIdentityType,
    id: currentMachine.value,
  },
}))

const node = computed(() => nodename.value?.spec.nodename)

const groupProviders = (statuses: Resource<InfraProviderStatusSpec>[]) =>
  statuses.reduce<Record<string, typeof statuses>>((res, status) => {
    res[status.spec.name!] ||= []
    res[status.spec.name!].push(status)

    return res
  }, {})

const pendingManifests = computed(() => {
  if (kubernetesUpgradeManifestStatus.value?.spec.last_fatal_error) return '!'
  if (!kubernetesUpgradeManifestStatus.value?.spec.out_of_sync) return undefined

  return kubernetesUpgradeManifestStatus.value.spec.out_of_sync
})

const rootItems = computed(() => {
  const getRoute = <T,>(name: T, path: string) =>
    route.query.cluster
      ? {
          name: name,
          query: {
            cluster: route.query.cluster,
            namespace: route.query.namespace,
            uid: route.query.uid,
          },
        }
      : path

  const result: SideBarItem[] = [
    {
      name: 'Home',
      route: getRoute('Home', '/'),
      icon: 'home',
    },
  ]

  if (canReadClusters.value) {
    result.push({
      name: 'Clusters',
      route: getRoute('Clusters', '/clusters'),
      icon: 'clusters',
    })
  }

  if (canReadMachines.value) {
    const autoprovisionedMenuItem: SideBarItem = {
      name: 'Auto-Provisioned',
      icon: 'machines-autoprovisioned',
      route: getRoute('MachinesManaged', '/machines/managed'),
    }

    if (infraProviderStatuses.value.length > 0) {
      autoprovisionedMenuItem.subItems = []

      const items = groupProviders(infraProviderStatuses.value)

      for (const name in items) {
        const values = items[name]

        const item: SideBarItem = {
          name: name,
          iconSvgBase64: values[0].spec.icon,
        }

        if (!item.iconSvgBase64) {
          item.icon = 'cloud-connection'
        }

        if (values.length > 1) {
          item.subItems = []

          for (const provider of values) {
            item.subItems.push({
              name: provider.metadata.id!,
              route: getRoute(
                'MachinesManagedProvider',
                `/machines/managed/${provider.metadata.id!}`,
              ),
            })
          }
        } else {
          item.route = getRoute(
            'MachinesManagedProvider',
            `/machines/managed/${values[0].metadata.id}`,
          )
        }

        autoprovisionedMenuItem.subItems.push(item)
      }
    }

    const item = {
      name: 'Machines',
      route: getRoute('Machines', '/machines'),
      icon: 'nodes',
      subItems: [
        {
          name: 'Self-Managed',
          route: getRoute('MachinesManual', '/machines/manual'),
          icon: 'machines-manual',
        },
        autoprovisionedMenuItem,
      ],
    } satisfies SideBarItem

    if (machineMetrics.value?.spec.pending_machines_count) {
      item.subItems.push({
        name: 'Pending',
        route: getRoute('MachinesPending', '/machines/pending'),
        icon: 'question-mark-circle',
        label: machineMetrics.value.spec.pending_machines_count,
      })
    }

    result.push(item)
  }

  const machineManagementItems: SideBarItem[] = []

  if (canReadMachineConfigPatches.value) {
    machineManagementItems.push({
      name: 'Classes',
      route: getRoute('MachineClasses', '/machine-classes'),
      icon: 'code-bracket',
    })
  }

  if (canReadJoinTokens.value) {
    machineManagementItems.push({
      name: 'Join Tokens',
      route: getRoute('JoinTokens', '/machines/jointokens'),
      icon: 'key',
    })
  }

  if (canReadInstallationMedia.value) {
    machineManagementItems.push({
      name: 'Installation Media',
      route: getRoute('InstallationMedia', '/machines/installation-media'),
      icon: 'kube-config',
    })
  }

  if (machineManagementItems.length > 0) {
    result.push({
      name: 'Machine Management',
      icon: 'nodes',
      subItems: machineManagementItems,
    })
  }

  const settingsItems: SideBarItem[] = []

  if (canManageUsers.value) {
    settingsItems.push(
      {
        name: 'Users',
        route: getRoute('Users', '/settings/users'),
        icon: 'users',
      },
      {
        name: 'Service Accounts',
        route: getRoute('ServiceAccounts', '/settings/serviceaccounts'),
        icon: 'users',
      },
      {
        name: 'Infra Providers',
        route: getRoute('InfraProviders', '/settings/infraproviders'),
        icon: 'machines-autoprovisioned',
      },
    )
  }

  if (backupStatus.value.configurable && canManageBackupStore.value) {
    settingsItems.push({
      name: 'Backups',
      route: getRoute('Backups', '/settings/backups'),
      icon: 'rollback',
    })
  }

  if (featuresConfig.value?.spec.audit_log_enabled && canReadAuditLog.value) {
    settingsItems.push({
      name: 'Audit Logs',
      route: getRoute('AuditLogs', '/settings/audit-logs'),
      icon: 'document',
    })
  }

  if (canManageUsers.value && featuresConfig.value?.spec.stripe_settings?.enabled) {
    settingsItems.push({
      name: 'Billing',
      route: 'https://billing.stripe.com/p/login/8wMcOC8z51GgdPi144',
      regularLink: true,
      icon: 'dashboard',
    })
  }

  // an Auditor on an instance with the audit log disabled qualifies for the group but gets no items
  // in it, and a group with no sub items renders as an inert row.
  if (settingsItems.length > 0) {
    result.push({
      name: 'Settings',
      icon: 'settings',
      subItems: settingsItems,
    })
  }

  // Tools for inspecting Omni itself. The pages read through the same API as the rest of the UI,
  // so every user gets what their access allows there.
  result.push({
    name: 'Internals',
    icon: 'code-bracket',
    subItems: [
      {
        name: 'Resources',
        icon: 'circle-stack',
        subItems: [
          {
            name: 'Omni',
            route: '/internals/resources/omni',
            icon: 'sidero-monochrome',
          },
          {
            name: 'Talos',
            route: '/internals/resources/talos',
            icon: 'talos',
          },
        ],
      },
    ],
  })

  return result
})

const clusterItems = computed(() => {
  const getRoute = (path: string) => `/clusters/${currentCluster.value}${path}`

  const result: SideBarItem[] = [
    {
      name: 'Overview',
      route: getRoute(''),
      icon: 'overview',
    },
  ]

  if (kubernetesEnabled.value) {
    result.push(
      {
        name: 'Nodes',
        route: getRoute('/nodes'),
        icon: 'nodes',
      },
      {
        name: 'Pods',
        route: getRoute('/pods'),
        icon: 'pods',
      },
    )
  }

  if (canReadConfigPatches.value) {
    result.push({
      name: 'Config Patches',
      route: getRoute('/patches'),
      icon: 'settings',
    })
  }

  if (
    canReadConfigPatches.value &&
    isEnterpriseFactory.value &&
    cluster.value?.spec.talos_version &&
    gte(cluster.value.spec.talos_version, '1.13.0')
  ) {
    result.push({
      name: 'Security',
      route: getRoute('/security'),
      icon: 'key',
    })
  }

  if (kubernetesEnabled.value && canSyncKubernetesManifests.value) {
    result.push({
      name: 'Bootstrap Manifests',
      route: getRoute('/manifests'),
      icon: 'document-text',
      label: pendingManifests.value,
      labelDanger: pendingManifests.value === '!',
    })
  }

  if (kubernetesEnabled.value && canReadKubernetesManifests.value) {
    result.push({
      name: 'Manifests Status',
      route: getRoute('/manifests-status'),
      icon: 'kubernetes',
    })
  }

  if (etcdEnabled.value && canManageClusterFeatures.value) {
    result.push({
      name: 'Backups',
      route: getRoute('/backups'),
      icon: 'rollback',
    })
  }

  return result
})

function getNodeItems(cluster: string, machine: string) {
  return [
    'controller-runtime',
    ...services.value.map((item) => item.metadata.id!),
  ].map<SideBarItem>((service) => ({
    name: service,
    route: {
      name: 'NodeLogs',
      params: {
        cluster,
        machine,
        service,
      },
    },
  }))
}
</script>

<template>
  <aside class="flex flex-col border-r border-border-default bg-surface-chrome">
    <div class="grow overflow-auto">
      <TSidebarList :items="rootItems" />

      <div v-if="currentCluster" class="border-t border-border-default">
        <p class="mt-base mb-tight px-base text-xs text-content-muted">
          {{ clusterKind(clusterStatus) }}
        </p>
        <p class="truncate px-base text-xs text-content-default">
          {{ currentCluster }}
        </p>

        <TSidebarList :items="clusterItems" />

        <ExposedServiceSideBar
          v-if="
            kubernetesEnabled &&
            featuresConfig?.spec.enable_workload_proxying &&
            cluster?.spec.features?.enable_workload_proxy
          "
          :cluster-id="currentCluster"
        />

        <div v-if="currentMachine" class="border-t border-border-default">
          <p class="mt-base mb-tight px-base text-xs text-content-muted">Node</p>
          <p class="truncate px-base text-xs text-content-default">{{ node }}</p>
          <TSidebarList :items="getNodeItems(currentCluster, currentMachine)" />
        </div>
      </div>
    </div>

    <UserInfo
      class="h-16 shrink-0 border-t border-inherit px-tight"
      with-logout-controls
      size="small"
      :avatar="avatar"
      :fullname="fullname"
      :email="identity"
    />
  </aside>
</template>
