// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.
import { createWatchStreamHandler } from '@mocks/helpers'
import { vueRouter } from '@mocks/vueRouter'
import type { Meta, StoryObj } from '@storybook/vue3-vite'
import type { NodeSpec as V1NodeSpec, NodeStatus as V1NodeStatus } from 'kubernetes-types/core/v1'
import { http, HttpResponse } from 'msw'
import { RouterView } from 'vue-router'

import { Code } from '@/api/google/rpc/code.pb'
import type { Resource } from '@/api/grpc'
import type { MachineStatusLinkSpec } from '@/api/omni/specs/ephemeral.pb'
import {
  type ClusterMachineStatusSpec,
  ClusterMachineStatusSpecStage,
  ConfigApplyStatus,
  type MachineOperationStatusSpec,
  MachineOperationStatusSpecStage,
} from '@/api/omni/specs/omni.pb'
import {
  ClusterMachineStatusType,
  DefaultNamespace,
  EphemeralNamespace,
  kubernetes,
  LabelCluster,
  LabelControlPlaneRole,
  MachineOperationStatusType,
  MachineStatusLabelConnected,
  MachineStatusLinkType,
  MetricsNamespace,
  TalosAddressRoutedNoK8s,
  TalosContainersNamespace,
  TalosContainerStatusType,
  TalosHypervisorNamespace,
  TalosK8sNamespace,
  TalosMachineStatusID,
  TalosMachineStatusType,
  TalosNetworkNamespace,
  TalosNodeAddressType,
  TalosNodenameID,
  TalosNodenameType,
  TalosRuntimeNamespace,
  TalosVirtualMachinePowerOverrideType,
  TalosVirtualMachineStatusType,
} from '@/api/resources'
import type { ContainerStatusSpec } from '@/api/talos/containers.pb'
import type {
  VirtualMachinePowerOverrideSpec,
  VirtualMachineStatusSpec,
} from '@/api/talos/hypervisor.pb'
import type { NodenameSpec } from '@/api/talos/k8s.pb'
import type {
  ServiceInfo,
  ServiceListResponse,
  SystemStatResponse,
} from '@/api/talos/machine/machine.pb'
import type { NodeAddressSpec } from '@/api/talos/network.pb'
import type { MachineStatusSpec as TalosMachineStatusSpec } from '@/api/talos/runtime.pb'
import { provideMachineContainers } from '@/views/Containers/lib/machineContainers'
import { provideMachineVirtualMachines } from '@/views/VirtualMachines/lib/machineVirtualMachines'

import NodeOverview from './index.vue'

const clusterId = 'talos-default'
const machineId = '4c4c4544-0039-3010-8048-b7c04f565432'
const nodename = 'talos-cp-1'
const talosVersion = 'v1.15.0'

const ago = (seconds: number) => new Date(Date.now() - seconds * 1000).toISOString()

/** A watch handler serving the given resources of one type, matched on type alone. */
const watchHandler = <T, S = unknown>(
  type: string,
  namespace: string | undefined,
  resources: { id: string; spec: T; status?: S; labels?: Record<string, string> }[],
) =>
  createWatchStreamHandler<T, S>({
    expectedOptions: { type },
    initialResources: resources.map(({ id, spec, status, labels }) => ({
      metadata: { id, namespace, type, labels },
      spec,
      status,
    })),
  }).handler

const clusterMachine = (
  spec: Partial<ClusterMachineStatusSpec> = {},
): Resource<ClusterMachineStatusSpec> => ({
  metadata: {
    id: machineId,
    namespace: DefaultNamespace,
    type: ClusterMachineStatusType,
    labels: { [LabelCluster]: clusterId, [MachineStatusLabelConnected]: '' },
  },
  spec: {
    ready: true,
    stage: ClusterMachineStatusSpecStage.RUNNING,
    config_up_to_date: true,
    config_apply_status: ConfigApplyStatus.APPLIED,
    kubernetes_enabled: true,
    etcd_enabled: true,
    ...spec,
  },
})

/** What Omni knows about the machine: its hardware, labels and diagnostics. */
const machineStatusLink = (
  status: Partial<NonNullable<MachineStatusLinkSpec['message_status']>> = {},
): MachineStatusLinkSpec => ({
  siderolink_counter: { last_alive: ago(4) },
  message_status: {
    talos_version: talosVersion,
    connected: true,
    maintenance: false,
    cluster: clusterId,
    hardware: {
      arch: 'amd64',
      processors: [
        { manufacturer: 'Intel(R) Corporation', core_count: 16, frequency: 2400 },
        { manufacturer: 'Intel(R) Corporation', core_count: 16, frequency: 2400 },
      ],
      memory_modules: Array.from({ length: 4 }, () => ({ size_mb: 16384 })),
      // what the kernel sees of the 64 GiB installed
      memory_total_bytes: String(63 * 1024 * 1024 * 1024),
    },
    security_state: { secure_boot: true, booted_with_uki: true },
    ...status,
  },
})

const kubernetesNode = (ready: boolean): { spec: V1NodeSpec; status: V1NodeStatus } => ({
  spec: {},
  status: {
    conditions: [{ type: 'Ready', status: ready ? 'True' : 'False' }],
    nodeInfo: {
      architecture: 'amd64',
      bootID: '',
      containerRuntimeVersion: 'containerd://2.1.5',
      kernelVersion: '6.18.1-talos',
      kubeProxyVersion: '',
      kubeletVersion: 'v1.35.0',
      machineID: '',
      operatingSystem: 'linux',
      osImage: `Talos (${talosVersion})`,
      systemUUID: machineId,
    },
  },
})

const service = (
  id: string,
  { state = 'Running', healthy = true as boolean | undefined, since = 9 * 86400 } = {},
): ServiceInfo => ({
  id,
  state,
  health: healthy === undefined ? { unknown: true } : { healthy },
  events: {
    events: [
      { msg: 'Starting service', state: 'Starting', ts: ago(since + 3) },
      { msg: 'Service started as goroutine', state: 'Running', ts: ago(since) },
    ],
  },
})

const services: ServiceInfo[] = [
  service('apid'),
  service('auditd'),
  service('containerd'),
  service('cri'),
  service('dashboard', { healthy: undefined }),
  service('etcd'),
  service('kubelet'),
  service('machined'),
  service('syslogd'),
  service('trustd'),
  service('udevd'),
]

interface Mock {
  /** Talos's API answers. Down, its resources are empty and its calls fail. */
  talosUp?: boolean
  /** The Kubernetes node is ready. */
  ready?: boolean
  /** Talos's own machine status. */
  talosStatus?: TalosMachineStatusSpec
  link?: MachineStatusLinkSpec
  operation?: MachineOperationStatusSpec
  services?: ServiceInfo[]
  containers?: { id: string; spec: ContainerStatusSpec }[]
  virtualMachines?: { id: string; spec: VirtualMachineStatusSpec }[]
  overrides?: { id: string; spec: VirtualMachinePowerOverrideSpec }[]
  /** How long ago the machine booted, in seconds. */
  uptime?: number
}

const unavailable = () =>
  HttpResponse.json({ code: Code.UNAVAILABLE, message: 'connection refused' }, { status: 503 })

const handlers = ({
  talosUp = true,
  ready = true,
  talosStatus = { stage: 'running', status: { ready: true, unmetConditions: [] } },
  link = machineStatusLink(),
  operation,
  services: serviceList = services,
  containers = [],
  virtualMachines = [],
  overrides = [],
  uptime = 9 * 86400 + 2 * 3600 + 17 * 60,
}: Mock = {}) => [
  watchHandler<NodenameSpec>(
    TalosNodenameType,
    TalosK8sNamespace,
    talosUp ? [{ id: TalosNodenameID, spec: { nodename } }] : [],
  ),
  createWatchStreamHandler<V1NodeSpec, V1NodeStatus>({
    expectedOptions: { type: kubernetes.node },
    initialResources: [
      {
        metadata: {
          name: nodename,
          labels: {
            'node-role.kubernetes.io/control-plane': '',
            'kubernetes.io/hostname': nodename,
          },
        },
        ...kubernetesNode(ready),
      },
    ],
  }).handler,
  watchHandler<NodeAddressSpec>(
    TalosNodeAddressType,
    TalosNetworkNamespace,
    talosUp
      ? [
          {
            id: TalosAddressRoutedNoK8s,
            spec: { addresses: ['10.5.0.2/24', 'fd7a:115c:a1e0:ab12:4843:cd96:6253:2e85/128'] },
          },
        ]
      : [],
  ),
  watchHandler<TalosMachineStatusSpec>(
    TalosMachineStatusType,
    TalosRuntimeNamespace,
    talosUp ? [{ id: TalosMachineStatusID, spec: talosStatus }] : [],
  ),
  watchHandler<MachineStatusLinkSpec>(MachineStatusLinkType, MetricsNamespace, [
    {
      id: machineId,
      spec: link,
      // Omni's own labels, which the card shows apart, and the user's
      labels: {
        [LabelCluster]: clusterId,
        [LabelControlPlaneRole]: '',
        rack: 'r12',
        zone: 'eu-west-1a',
      },
    },
  ]),
  watchHandler<MachineOperationStatusSpec>(
    MachineOperationStatusType,
    EphemeralNamespace,
    operation ? [{ id: machineId, spec: operation }] : [],
  ),
  watchHandler(TalosContainerStatusType, TalosContainersNamespace, containers),
  watchHandler(TalosVirtualMachineStatusType, TalosHypervisorNamespace, virtualMachines),
  watchHandler(TalosVirtualMachinePowerOverrideType, TalosHypervisorNamespace, overrides),
  http.post('/machine.MachineService/SystemStat', () =>
    talosUp
      ? HttpResponse.json<SystemStatResponse>({
          messages: [{ boot_time: String(Math.floor(Date.now() / 1000) - uptime) }],
        })
      : unavailable(),
  ),
  http.post('/machine.MachineService/ServiceList', () =>
    talosUp
      ? HttpResponse.json<ServiceListResponse>({ messages: [{ services: serviceList }] })
      : unavailable(),
  ),
  // Service state events: an open stream that never sends any
  http.post(
    '/machine.MachineService/Events',
    () =>
      new HttpResponse(new ReadableStream(), {
        headers: { 'content-type': 'application/json' },
      }),
  ),
]

const containers: Mock['containers'] = [
  { id: 'node-exporter', spec: { state: 'running', health: 'healthy' } },
  { id: 'web', spec: { state: 'running', health: 'healthy' } },
  { id: 'db-migrate', spec: { state: 'succeeded', health: 'healthy' } },
  {
    id: 'fluent-bit',
    spec: { state: 'backoff', health: 'degraded', error: 'task "fluent-bit" failed: exit code 1' },
  },
  {
    id: 'backup-agent',
    spec: {
      state: 'pending',
      health: 'pending',
      waitingFor: ['volume backup-cache', 'network online'],
    },
  },
  { id: 'metrics-relay', spec: { state: 'pending', health: 'pending', waitingFor: ['web'] } },
  { id: 'tailscale', spec: { state: 'pulling', health: 'pulling' } },
]

const virtualMachines: Mock['virtualMachines'] = [
  { id: 'pos-gateway', spec: { stage: 'ready', powerState: 'running', stateSince: ago(86400) } },
  { id: 'camera-nvr', spec: { stage: 'ready', powerState: 'running', stateSince: ago(86400) } },
  { id: 'legacy-erp', spec: { stage: 'ready', powerState: 'running', stateSince: ago(86400) } },
  { id: 'win-kiosk', spec: { stage: 'ready', powerState: 'stopped', stateSince: ago(7200) } },
  {
    id: 'scada-hmi',
    spec: {
      stage: 'error',
      powerState: 'unknown',
      error: 'disk system: image hmi-2025.4.qcow2 not found in content library default',
      stateSince: ago(360),
    },
  },
]

const meta: Meta<typeof NodeOverview> = {
  component: NodeOverview,
  args: { clusterMachine: clusterMachine() },
  decorators: [
    // The machine page provides the container and VM watches; stand in for it
    (story) => ({
      components: { story },
      setup() {
        provideMachineContainers(machineId, talosVersion)
        provideMachineVirtualMachines(machineId, talosVersion)
      },
      template: '<story />',
    }),
    // Stubs for the routes the page links to
    vueRouter(
      [
        { path: '/:cluster/:machine', name: 'NodeOverview', component: RouterView },
        { path: '/:cluster/:machine/containers', name: 'NodeContainers', component: RouterView },
        {
          path: '/:cluster/:machine/virtual-machines',
          name: 'NodeVirtualMachines',
          component: RouterView,
        },
        { path: '/:cluster/:machine/logs/:service', name: 'NodeLogs', component: RouterView },
      ],
      { initialRoute: `/${clusterId}/${machineId}` },
    ),
  ],
}

export default meta
type Story = StoryObj<typeof meta>

/** A healthy control plane node running containers and virtual machines */
export const Default: Story = {
  beforeEach({ msw }) {
    msw.use(
      ...handlers({
        containers,
        virtualMachines,
        overrides: [{ id: 'win-kiosk', spec: { powerState: 'stopped' } }],
      }),
    )
  },
}

/** A phone's width, where the cards stack */
export const Narrow: Story = {
  ...Default,
  globals: { viewport: { value: 'mobile2', isRotated: false } },
}

/** No containers or virtual machines, so their cards are left out */
export const NoWorkloads: Story = {
  beforeEach({ msw }) {
    msw.use(...handlers())
  },
}

/** Mid-upgrade: an operation in progress, unmet conditions, the node not ready and config pending */
export const Upgrading: Story = {
  args: {
    clusterMachine: clusterMachine({
      ready: false,
      stage: ClusterMachineStatusSpecStage.UPGRADING,
      config_up_to_date: false,
      config_apply_status: ConfigApplyStatus.PENDING,
    }),
  },
  beforeEach({ msw }) {
    msw.use(
      ...handlers({
        ready: false,
        uptime: 47,
        talosStatus: {
          stage: 'booting',
          status: {
            ready: false,
            unmetConditions: [
              { name: 'nodeReady', reason: 'node "talos-cp-1" status is not available yet' },
              { name: 'staticPods', reason: 'static pods are not running yet' },
            ],
          },
        },
        operation: {
          stage: MachineOperationStatusSpecStage.PULLING_IMAGE,
          message:
            'pulling factory.talos.dev/metal-installer/376567988ad370138ad8b2698212367b8edcb69b5fd68c80be1f2ec7d603b4ba:v1.15.1: 412 MiB of 731 MiB',
          stage_started_at: ago(38),
        },
        services: [
          service('apid', { since: 40 }),
          service('containerd', { since: 41 }),
          service('cri', { since: 39 }),
          service('etcd', { state: 'Preparing', healthy: undefined, since: 12 }),
          service('kubelet', { state: 'Running', healthy: false, since: 20 }),
          service('machined', { since: 44 }),
          service('trustd', { since: 40 }),
          service('udevd', { since: 43 }),
        ],
      }),
    )
  },
}

/** Diagnostic warnings from Omni, with secure boot off */
export const Diagnostics: Story = {
  beforeEach({ msw }) {
    msw.use(
      ...handlers({
        link: machineStatusLink({
          security_state: { secure_boot: false },
          diagnostics: [
            {
              id: 'address-overlap',
              message: 'host and Kubernetes pod/service CIDR addresses overlap',
              details: [
                'host routed addresses: ["10.244.0.5/24"]',
                'Kubernetes pod CIDRs: ["10.244.0.0/16"]',
              ],
            },
            {
              id: 'kubelet-csr',
              message: 'kubelet server certificate rotation is enabled, but CSR is not approved',
              details: ['kubelet CSR "csr-7xk2p" is pending'],
            },
          ],
        }),
      }),
    )
  },
}

/** Talos's API is not up yet: no services, Talos data or uptime */
export const TalosUnavailable: Story = {
  args: {
    clusterMachine: clusterMachine({
      ready: false,
      stage: ClusterMachineStatusSpecStage.BOOTING,
      config_apply_status: ConfigApplyStatus.UNKNOWN,
    }),
  },
  beforeEach({ msw }) {
    msw.use(...handlers({ talosUp: false, link: machineStatusLink({ connected: false }) }))
  },
}

/** A machine without Kubernetes: no Kubernetes card, and none of the node info from Kubernetes */
export const WithoutKubernetes: Story = {
  args: { clusterMachine: clusterMachine({ kubernetes_enabled: false, etcd_enabled: false }) },
  beforeEach({ msw }) {
    msw.use(...handlers({ containers, virtualMachines }))
  },
}
