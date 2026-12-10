<!--
Copyright (c) 2026 Sidero Labs, Inc.

Use of this software is governed by the Business Source License
included in the LICENSE file.
-->
<script setup lang="ts">
import type { NodeSpec as V1NodeSpec, NodeStatus as V1NodeStatus } from 'kubernetes-types/core/v1'
import { computed } from 'vue'
import { useRoute } from 'vue-router'

import { Runtime } from '@/api/common/omni.pb'
import type { Resource } from '@/api/grpc'
import type { ClusterMachineStatusSpec, ClusterStatusSpec } from '@/api/omni/specs/omni.pb'
import type { RuntimeContext } from '@/api/options'
import {
  ClusterMachineStatusLabelNodeName,
  ClusterMachineStatusType,
  ClusterStatusType,
  DefaultNamespace,
  kubernetes,
  LabelCluster,
  LabelNoKubernetes,
  TalosClusterNamespace,
  TalosMemberType,
} from '@/api/resources'
import type { MemberSpec } from '@/api/talos/cluster.pb'
import TGroupAnimation from '@/components/Animation/TGroupAnimation.vue'
import TList from '@/components/List/TList.vue'
import PageContainer from '@/components/PageContainer/PageContainer.vue'
import PageHeader from '@/components/PageHeader.vue'
import { clusterRunsKubernetes } from '@/methods/cluster'
import { useTitle } from '@/methods/title'
import { useResourceWatch } from '@/methods/useResourceWatch'
import NodesItem from '@/views/Nodes/components/NodesItem.vue'

definePage({ name: 'Nodes' })

const route = useRoute()
const context = computed<RuntimeContext>(() => ({
  cluster: route.params.cluster,
}))

const { data: clusterStatus } = useResourceWatch<ClusterStatusSpec>(() => ({
  runtime: Runtime.Omni,
  resource: {
    type: ClusterStatusType,
    namespace: DefaultNamespace,
    id: route.params.cluster,
  },
}))

// a host pool has no Kubernetes API to watch the nodes in: wait for the status to tell
const kubernetesEnabled = computed(
  () => !!clusterStatus.value && clusterRunsKubernetes(clusterStatus.value),
)

const { data: v1Nodes } = useResourceWatch<V1NodeSpec, V1NodeStatus>(() => ({
  skip: !kubernetesEnabled.value,
  runtime: Runtime.Kubernetes,
  resource: {
    type: kubernetes.node,
  },
  context: context.value,
}))

const { data: talosMembers } = useResourceWatch<MemberSpec>(() => ({
  runtime: Runtime.Talos,
  resource: {
    type: TalosMemberType,
    namespace: TalosClusterNamespace,
  },
  context: context.value,
}))

const v1NodesMap = computed(() =>
  Object.fromEntries(v1Nodes.value.map((n) => [n.metadata.name!, n])),
)

const talosMembersMap = computed(() =>
  Object.fromEntries(talosMembers.value.map((m) => [m.metadata.id!, m])),
)

function getNodeItem(
  item: Resource<ClusterMachineStatusSpec>,
): Resource<ClusterMachineStatusSpec & V1NodeSpec & MemberSpec, V1NodeStatus> {
  const itemID = item.metadata.labels?.[ClusterMachineStatusLabelNodeName] ?? item.metadata.id!

  const v1node = v1NodesMap.value[itemID]
  const talosMember = talosMembersMap.value[itemID]

  return {
    ...item,
    spec: {
      ...item.spec,
      ...v1node?.spec,
      ...talosMember?.spec,
    },
    metadata: {
      ...item.metadata,
      labels: {
        ...item.metadata.labels,
        ...v1node?.metadata.labels,
        ...talosMember?.metadata.labels,
      },
    },
    status: v1node?.status,
  }
}

useTitle('Nodes')
</script>

<template>
  <PageContainer class="flex w-full flex-col gap-compact">
    <PageHeader title="All Nodes" />
    <TList
      :opts="{
        type: undefined as unknown as ClusterMachineStatusSpec,
        runtime: Runtime.Omni,
        resource: {
          type: ClusterMachineStatusType,
          namespace: DefaultNamespace,
        },
        // the machines without Kubernetes are not Kubernetes nodes
        selectors: [`${LabelCluster}=${route.params.cluster}`, `!${LabelNoKubernetes}`],
      }"
      search
      pagination
    >
      <template #default="{ items, searchQuery }">
        <div class="nodes-list">
          <div class="nodes-list-heading">
            <p>Name</p>
            <p>IP</p>
            <p>OS</p>
            <p>Roles</p>
            <p>Status</p>
          </div>
          <TGroupAnimation>
            <NodesItem
              v-for="item in items"
              :key="item.metadata.id!"
              :cluster-id="$route.params.cluster"
              :item="getNodeItem(item)"
              :search-option="searchQuery"
            />
          </TGroupAnimation>
        </div>
      </template>
    </TList>
  </PageContainer>
</template>

<style scoped>
@reference "../../../../index.css";

.nodes-list-heading {
  @apply flex items-center bg-surface-card;
  padding: 10px 16px;
}
.nodes-list-heading > p {
  @apply w-1/5 text-xs text-content-default;
}
</style>
