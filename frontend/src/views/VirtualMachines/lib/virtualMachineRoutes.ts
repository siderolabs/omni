// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.
import type { LocationQueryRaw } from 'vue-router'

import { VirtualMachineLogPrefix } from '@/methods/virtualMachines'

/** A machine's VM list. Its search, filter and sort live in the query. */
export const virtualMachinesRoute = (
  cluster: string,
  machine: string,
  query?: LocationQueryRaw,
) => ({
  name: 'NodeVirtualMachines' as const,
  params: { cluster, machine },
  query,
})

/** A VM's serial log on the Logs tab. */
export const virtualMachineLogsRoute = (cluster: string, machine: string, vm: string) => ({
  name: 'NodeLogs' as const,
  params: { cluster, machine, service: `${VirtualMachineLogPrefix}${vm}` },
})
