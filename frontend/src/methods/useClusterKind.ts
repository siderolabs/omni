// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

import { computed, type MaybeRefOrGetter, toValue } from 'vue'

import { Runtime } from '@/api/common/omni.pb'
import type { ClusterStatusSpec } from '@/api/omni/specs/omni.pb'
import { ClusterStatusType, DefaultNamespace } from '@/api/resources'
import { clusterKind } from '@/methods/cluster'
import { useResourceWatch } from '@/methods/useResourceWatch'

/**
 * Watches the cluster status to tell what to call the cluster in the UI: a cluster without Kubernetes is a host pool.
 */
export function useClusterKind(clusterId: MaybeRefOrGetter<string | undefined>) {
  const { data: clusterStatus } = useResourceWatch<ClusterStatusSpec>(() => ({
    skip: !toValue(clusterId),
    runtime: Runtime.Omni,
    resource: {
      type: ClusterStatusType,
      namespace: DefaultNamespace,
      id: toValue(clusterId)!,
    },
  }))

  return computed(() => clusterKind(clusterStatus.value))
}
