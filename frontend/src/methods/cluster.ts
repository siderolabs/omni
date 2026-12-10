// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.
import isEqual from 'lodash/isEqual'
import type { Ref } from 'vue'

import { Runtime } from '@/api/common/omni.pb'
import { RequestError } from '@/api/fetch.pb'
import { Code } from '@/api/google/rpc/code.pb'
import type { Resource } from '@/api/grpc'
import { ResourceService } from '@/api/grpc'
import type { DeleteRequest } from '@/api/omni/resources/resources.pb'
import type {
  ClusterSpec,
  ClusterStatusSpec,
  EtcdManualBackupSpec,
  KubernetesUpgradeStatusSpec,
  MachineInstallDiskConfigSpec,
  MachineSetNodeSpec,
  MachineSetSpec,
  TalosUpgradeStatusSpec,
} from '@/api/omni/specs/omni.pb'
import { FeatureState } from '@/api/omni/specs/omni.pb'
import { withRuntime, withSelectors, withTimeout } from '@/api/options'
import {
  ClusterImportInitialKubernetesVersion,
  ClusterImportInitialTalosVersion,
  ClusterImportIsInProgress,
  ClusterLocked,
  ClusterType,
  ConfigPatchType,
  DefaultNamespace,
  EphemeralNamespace,
  EtcdManualBackupType,
  KubernetesUpgradeStatusType,
  LabelCluster,
  LabelMachine,
  LabelMachineSet,
  LabelManagedByMachineSetNodeController,
  LabelNoKubernetes,
  MachineInstallDiskConfigType,
  MachineSetNodeType,
  MachineSetType,
  TalosUpgradeStatusType,
} from '@/api/resources'
import type { Metadata } from '@/api/v1alpha1/resource.pb'
import { parseLabels } from '@/methods/labels'

const createResources = async (resources: Resource[]) => {
  for (const resource of resources) {
    try {
      await ResourceService.Create(resource, withRuntime(Runtime.Omni))
    } catch (e) {
      throw new ClusterCommandError(
        `Failed to Create ${resource.metadata.type}(${resource.metadata.namespace}/${resource.metadata.id}})`,
        `The resource creation failed with the error: ${e instanceof Error ? e.message : String(e)}`,
      )
    }
  }
}

const updateResource = async <T extends Resource>(
  metadata: Metadata,
  updater: (spec: T) => void,
) => {
  const resource: T = await ResourceService.Get<T>(
    {
      type: metadata.type,
      namespace: metadata.namespace,
      id: metadata.id,
    },
    withRuntime(Runtime.Omni),
  )

  updater(resource)

  await ResourceService.Update<T>(resource, resource.metadata.version, withRuntime(Runtime.Omni))
}

// reconcileInstallDiskConfigs applies the pending install disk selections collected from the
// cluster creation and scaling flows. A dev path creates or updates the MachineInstallDiskConfig
// of the machine, null deletes it (back to automatic selection).
//
// MachineInstallDiskConfig is machine-scoped and survives the cluster membership, so it must
// never go through clusterSync. The generic diff there would fail creating a config surviving
// from a previous cluster, and would delete the configs of the machines outside the synced
// cluster. Also, this must complete BEFORE clusterSync, so that the selection is in place before
// any MachineSetNode makes a machine installable.
export async function reconcileInstallDiskConfigs(
  pendingSelections: Record<string, string | null>,
) {
  for (const [machineID, disk] of Object.entries(pendingSelections)) {
    const metadata = {
      namespace: DefaultNamespace,
      type: MachineInstallDiskConfigType,
      id: machineID,
    }

    try {
      if (disk === null) {
        try {
          await ResourceService.Delete(metadata, withRuntime(Runtime.Omni))
        } catch (e) {
          if (!(e instanceof RequestError) || e.code !== Code.NOT_FOUND) {
            throw e
          }
        }

        continue
      }

      let existing: Resource<MachineInstallDiskConfigSpec> | undefined

      try {
        existing = await ResourceService.Get(metadata, withRuntime(Runtime.Omni))
      } catch (e) {
        if (!(e instanceof RequestError) || e.code !== Code.NOT_FOUND) {
          throw e
        }
      }

      if (existing) {
        await ResourceService.Update(
          {
            ...existing,
            spec: {
              ...existing.spec,
              disk,
              disk_selector: undefined,
            },
          },
          existing.metadata.version,
          withRuntime(Runtime.Omni),
        )
      } else {
        await ResourceService.Create<Resource<MachineInstallDiskConfigSpec>>(
          { metadata, spec: { disk } },
          withRuntime(Runtime.Omni),
        )
      }
    } catch (e) {
      throw new ClusterCommandError(
        `Failed to Update the Install Disk Selection of Machine ${machineID}`,
        `The operation failed with the error: ${e instanceof Error ? e.message : String(e)}`,
      )
    }
  }
}

const timeout = 10 * 60 * 1000 // 10 minutes

export const destroyResources = async (resources: DeleteRequest[], phase?: Ref<string>) => {
  for (const request of resources) {
    try {
      if (phase) {
        phase.value = `Destroying resource ${request.type}(${request.namespace}/${request.id}`
      }

      await ResourceService.Delete(request, withRuntime(Runtime.Omni), withTimeout(timeout))
    } catch (e) {
      if (!(e instanceof RequestError) || e.code !== Code.NOT_FOUND) {
        throw e
      }
    }
  }
}

export const teardownResources = async (resources: DeleteRequest[], phase?: Ref<string>) => {
  for (const request of resources) {
    try {
      if (phase) {
        phase.value = `Tearing down resource ${request.type}(${request.namespace}/${request.id}`
      }

      await ResourceService.Teardown(request, withRuntime(Runtime.Omni), withTimeout(timeout))
    } catch (e) {
      if (!(e instanceof RequestError) || e.code !== Code.NOT_FOUND) {
        throw e
      }
    }
  }
}

export class ClusterCommandError extends Error {
  private title: string

  constructor(title: string, msg: string) {
    super(msg)

    this.title = title

    Object.setPrototypeOf(this, ClusterCommandError.prototype)
  }

  get errorNotification(): { title: string; details: string } {
    return {
      title: this.title,
      details: this.message,
    }
  }
}

export const clusterSync = async (resources: Resource[], old?: Resource[]) => {
  let toCreate = resources
  const toUpdate: Resource[] = []
  const toDestroy: DeleteRequest[] = []

  if (old) {
    const resourcesMap: Record<string, Resource> = {}
    old.forEach((item) => {
      resourcesMap[`${item.metadata.type}/${item.metadata.id}`] = item
    })

    toCreate = []
    resources.forEach((item) => {
      const id = `${item.metadata.type}/${item.metadata.id}`
      const existing = resourcesMap[id]

      delete resourcesMap[id]

      if (!existing) {
        toCreate.push(item)

        return
      }

      if (
        !isEqual(existing.metadata.labels ?? {}, item.metadata.labels ?? {}) ||
        !isEqual(existing.metadata.annotations ?? {}, item.metadata.annotations ?? {}) ||
        !isEqual(existing.spec, item.spec)
      ) {
        toUpdate.push(item)

        return
      }
    })

    for (const key in resourcesMap) {
      const md = resourcesMap[key].metadata

      if (md.labels?.[LabelManagedByMachineSetNodeController] !== undefined) {
        continue
      }

      toDestroy.push({
        id: md.id,
        namespace: md.namespace,
        type: md.type,
      })
    }
  }

  await createResources(toCreate)

  for (const res of toUpdate) {
    await updateResource(res.metadata, (r: Resource) => {
      r.metadata.annotations = res.metadata.annotations
      r.metadata.labels = res.metadata.labels
      r.spec = res.spec
    })
  }

  for (const res of toDestroy) {
    try {
      switch (res.type) {
        case MachineSetType:
        case ClusterType:
          await ResourceService.Teardown(res, withRuntime(Runtime.Omni))

          break
        default:
          await ResourceService.Delete(res, withRuntime(Runtime.Omni))
      }
    } catch (e) {
      if (!(e instanceof RequestError) || e.code !== Code.NOT_FOUND) {
        throw e
      }
    }
  }
}

export const getMachineConfigPatchesToDelete = async (machineID: string) => {
  const resources: DeleteRequest[] = []

  try {
    const patches: Resource[] = await ResourceService.List(
      {
        namespace: DefaultNamespace,
        type: ConfigPatchType,
      },
      withRuntime(Runtime.Omni),
      withSelectors([`${LabelMachine}=${machineID}`]),
    )

    for (const patch of patches) {
      resources.push({
        id: patch.metadata.id!,
        namespace: patch.metadata.namespace!,
        type: patch.metadata.type!,
      })
    }
  } catch {
    throw new ClusterCommandError(
      `Failed to Destroy Machine ${machineID}`,
      'Failed to fetch machine patches for the node',
    )
  }

  return resources
}

export const restoreNode = async (clusterMachine: Resource) => {
  const clusterName = clusterMachine.metadata.labels?.[LabelCluster]
  const machineSetID = clusterMachine.metadata.labels?.[LabelMachineSet]

  try {
    if (!clusterName || !machineSetID) {
      throw new ClusterCommandError(
        'Failed To Rollback Machine Set Node',
        "Corresponding cluster machine doesn't have cluster name or machine set labels",
      )
    }

    const machineSet: Resource<MachineSetSpec> = await ResourceService.Get(
      {
        namespace: DefaultNamespace,
        type: MachineSetType,
        id: machineSetID,
      },
      withRuntime(Runtime.Omni),
    )

    const extraLabels: Record<string, string> = {}

    if (machineSet.spec.machine_allocation?.name) {
      extraLabels[LabelManagedByMachineSetNodeController] = ''
    }

    // the cluster machine keeps its Kubernetes feature until it is torn down, so the node must come back with the same one:
    // a machine without the label runs Kubernetes, which is what the node inherits when the feature is not set on it
    const spec: MachineSetNodeSpec = {}

    if (clusterMachine.metadata.labels?.[LabelNoKubernetes] !== undefined) {
      spec.kubernetes = FeatureState.FEATURE_STATE_DISABLED
    }

    await createResources([
      {
        metadata: {
          namespace: DefaultNamespace,
          type: MachineSetNodeType,
          id: clusterMachine.metadata.id,
          labels: {
            [LabelCluster]: clusterName,
            [LabelMachineSet]: machineSetID,
            ...extraLabels,
          },
        },
        spec,
      },
    ])
  } catch (e) {
    throw new ClusterCommandError(
      'Failed To Rollback Machine Set Node',
      `Failed to restore machine set node ${clusterMachine.metadata.id} for ${clusterName}: ${e instanceof Error ? e.message : String(e)}`,
    )
  }
}

export const clusterDestroy = async (clusterName: string) => {
  await ResourceService.Teardown(
    {
      namespace: DefaultNamespace,
      type: ClusterType,
      id: clusterName,
    },
    withRuntime(Runtime.Omni),
    withTimeout(timeout),
  )
}

export const nextAvailableClusterName = async (prefix: string) => {
  const clusters: Resource<ClusterSpec>[] = await ResourceService.List(
    {
      namespace: DefaultNamespace,
      type: ClusterType,
    },
    withRuntime(Runtime.Omni),
  )

  const nameSet = new Set(clusters.map((item) => item.metadata.id!))

  if (!nameSet.has(prefix)) {
    return prefix
  }

  let lastNum = 0

  while (nameSet.has(`${prefix}-${lastNum + 1}`)) {
    lastNum++
  }

  return `${prefix}-${lastNum + 1}`
}

export const upgradeKubernetes = async (clusterName: string, version: string) => {
  await updateResource<Resource<ClusterSpec>>(
    {
      namespace: DefaultNamespace,
      type: ClusterType,
      id: clusterName,
    },
    (res: Resource<ClusterSpec>) => {
      res.spec.kubernetes_version = version
    },
  )
}

export const updateTalos = async (clusterName: string, version: string) => {
  await updateResource<Resource<ClusterSpec>>(
    {
      namespace: DefaultNamespace,
      type: ClusterType,
      id: clusterName,
    },
    (res: Resource<ClusterSpec>) => {
      res.spec.talos_version = version
    },
  )
}

export const revertKubernetesUpgrade = async (clusterName: string) => {
  const upgradeStatus: Resource<TalosUpgradeStatusSpec | KubernetesUpgradeStatusSpec> =
    await ResourceService.Get(
      {
        namespace: DefaultNamespace,
        type: KubernetesUpgradeStatusType,
        id: clusterName,
      },
      withRuntime(Runtime.Omni),
    )

  await upgradeKubernetes(clusterName, upgradeStatus.spec.last_upgrade_version!)
}

export const revertTalosUpgrade = async (clusterName: string) => {
  const upgradeStatus: Resource<TalosUpgradeStatusSpec | KubernetesUpgradeStatusSpec> =
    await ResourceService.Get(
      {
        namespace: DefaultNamespace,
        type: TalosUpgradeStatusType,
        id: clusterName,
      },
      withRuntime(Runtime.Omni),
    )

  await updateTalos(clusterName, upgradeStatus.spec.last_upgrade_version!)
}

export const addClusterLabels = async (clusterID: string, ...labels: string[]) => {
  const resource: Resource<ClusterSpec> = await ResourceService.Get(
    {
      type: ClusterType,
      namespace: DefaultNamespace,
      id: clusterID,
    },
    withRuntime(Runtime.Omni),
  )

  resource.metadata.labels = {
    ...parseLabels(...labels),
    ...resource.metadata.labels,
  }

  await ResourceService.Update(resource, resource.metadata.version, withRuntime(Runtime.Omni))
}

export const removeClusterLabels = async (clusterID: string, ...keys: string[]) => {
  const resource: Resource<ClusterSpec> = await ResourceService.Get(
    {
      type: ClusterType,
      namespace: DefaultNamespace,
      id: clusterID,
    },
    withRuntime(Runtime.Omni),
  )

  if (!resource.metadata.labels) {
    return
  }

  for (const key of keys) {
    delete resource.metadata.labels[key]
  }

  await ResourceService.Update(resource, undefined, withRuntime(Runtime.Omni))
}

export const triggerEtcdBackup = async (clusterID: string) => {
  const metadata = {
    type: EtcdManualBackupType,
    namespace: EphemeralNamespace,
    id: clusterID,
  }

  let exists = false

  let manualBackup: Resource<EtcdManualBackupSpec>
  try {
    manualBackup = await ResourceService.Get(metadata, withRuntime(Runtime.Omni))

    exists = true
  } catch (e) {
    if (!(e instanceof RequestError) || e.code !== Code.NOT_FOUND) {
      throw e
    }

    manualBackup = {
      metadata,
      spec: {},
    }
  }

  manualBackup.spec.backup_at = new Date().toISOString()

  if (!exists) {
    return await ResourceService.Create(manualBackup, withRuntime(Runtime.Omni))
  }

  return await ResourceService.Update(manualBackup, undefined, withRuntime(Runtime.Omni))
}

export const updateClusterLock = async (id: string, locked: boolean) => {
  const cluster = await ResourceService.Get(
    {
      namespace: DefaultNamespace,
      type: ClusterType,
      id: id,
    },
    withRuntime(Runtime.Omni),
  )

  if (!cluster.metadata.annotations) cluster.metadata.annotations = {}

  if (locked) {
    cluster.metadata.annotations[ClusterLocked] = ''
  } else {
    delete cluster.metadata.annotations[ClusterLocked]
    delete cluster.metadata.annotations[ClusterImportIsInProgress]
    delete cluster.metadata.annotations[ClusterImportInitialTalosVersion]
    delete cluster.metadata.annotations[ClusterImportInitialKubernetesVersion]
  }

  await ResourceService.Update(cluster, undefined, withRuntime(Runtime.Omni))
}

/**
 * Whether the cluster runs Kubernetes, judged by its status.
 *
 * A missing status (still loading) counts as not running Kubernetes, so that nothing Kubernetes specific is shown
 * or watched before it is known. The flag is false when unset, as the JSON omits the zero value.
 */
export const clusterRunsKubernetes = (clusterStatus?: Resource<ClusterStatusSpec>) =>
  !!clusterStatus?.spec.kubernetes_enabled

/**
 * Whether the cluster runs etcd, judged by its status, the same way as {@link clusterRunsKubernetes}.
 *
 * etcd is disabled together with Kubernetes for now, but a cluster can run etcd without Kubernetes in the future.
 */
export const clusterRunsEtcd = (clusterStatus?: Resource<ClusterStatusSpec>) =>
  !!clusterStatus?.spec.etcd_enabled

/**
 * What to call the cluster in the UI: a cluster without Kubernetes is a host pool.
 *
 * A missing status (still loading) is called a cluster, the common case.
 */
export const clusterKind = (clusterStatus?: Resource<ClusterStatusSpec>) =>
  !clusterStatus || clusterRunsKubernetes(clusterStatus) ? 'Cluster' : 'Host Pool'
