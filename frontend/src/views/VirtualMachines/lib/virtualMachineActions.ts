// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.
import type { IconType } from '@/components/Icon/TIcon.vue'
import type { VirtualMachineRow } from '@/views/VirtualMachines/lib/virtualMachineRows'

/** A power action on a virtual machine. Shut down asks the guest; force stop pulls the plug. */
export type VirtualMachineAction = 'start' | 'reboot' | 'shut-down' | 'force-stop'

export interface VirtualMachineActionItem {
  label: string
  icon: IconType
  danger?: boolean
  /** What the confirmation says; start needs none. */
  confirm?: string
}

/** How each action shows in the row menu and its confirmation. */
export const virtualMachineActionItems: Record<VirtualMachineAction, VirtualMachineActionItem> = {
  start: { label: 'Start', icon: 'play-circle' },
  reboot: {
    label: 'Reboot',
    icon: 'arrow-path-circle',
    confirm: 'The guest is asked to restart.',
  },
  'shut-down': {
    label: 'Shut down',
    icon: 'power',
    confirm:
      'The guest is asked to power off. It stays off until you start it or the machine reboots.',
  },
  'force-stop': {
    label: 'Force stop',
    icon: 'stop',
    danger: true,
    confirm:
      'The virtual machine is powered off without asking the guest, like pulling the plug: the guest gets no chance to shut down. It stays off until you start it or the machine reboots.',
  },
}

/**
 * A graceful stop the guest hasn't carried out yet. Talos reports the VM as pending until it powers
 * off, which a guest with no OS never does.
 */
export function gracefulStopPending({
  state,
  override,
}: Pick<VirtualMachineRow, 'state' | 'override'>) {
  return (
    state !== 'stopped' &&
    override?.powerState === 'stopped' &&
    !!override.stopRequest?.startsWith('graceful/')
  )
}

/**
 * The actions a virtual machine's menu offers, as in the Talos dashboard: a running VM reboots or
 * stops, a stopped one starts. Pending and errored VMs get none, except force stop for a graceful
 * stop the guest ignores.
 */
export function virtualMachineActions(
  row: Pick<VirtualMachineRow, 'state' | 'override'>,
): VirtualMachineAction[] {
  if (gracefulStopPending(row)) return ['force-stop']

  switch (row.state) {
    case 'running':
      return ['reboot', 'shut-down', 'force-stop']
    case 'stopped':
      return ['start']
    default:
      return []
  }
}
