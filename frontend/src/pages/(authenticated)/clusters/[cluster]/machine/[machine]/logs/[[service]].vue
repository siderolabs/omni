<!--
Copyright (c) 2026 Sidero Labs, Inc.

Use of this software is governed by the Business Source License
included in the LICENSE file.
-->
<script setup lang="ts">
import { useRoute } from 'vue-router'

import { TalosContainersLogPrefix } from '@/api/resources'
import PageContainer from '@/components/PageContainer/PageContainer.vue'
import { useTitle } from '@/methods/title'
import { VirtualMachineLogPrefix } from '@/methods/virtualMachines'
import { injectMachineContainers } from '@/views/Containers/lib/machineContainers'
import MachineLogsContainer from '@/views/Machines/MachineLogsContainer.vue'
import { injectMachineVirtualMachines } from '@/views/VirtualMachines/lib/machineVirtualMachines'

definePage({ name: 'NodeLogs' })

const route = useRoute()

// A Talos container's or VM's log goes by its name, without the prefix of its route
useTitle(() => {
  const service = route.params.service
  const prefix = [TalosContainersLogPrefix, VirtualMachineLogPrefix].find((p) =>
    service?.startsWith(p),
  )

  return ['Logs', prefix ? service!.slice(prefix.length) : service]
})

// The machine page watches its containers and VMs for their tabs; offer their logs too
const { data: containers } = injectMachineContainers()
const { data: virtualMachines } = injectMachineVirtualMachines()
</script>

<template>
  <PageContainer class="flex h-full max-h-[calc(100vh-150px)] flex-col overflow-hidden">
    <MachineLogsContainer
      :cluster-id="$route.params.cluster"
      :machine-id="$route.params.machine"
      class="flex grow flex-col"
      :service="$route.params.service"
      :containers
      :virtual-machines
    />
  </PageContainer>
</template>
