// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.
import { faker } from '@faker-js/faker'
import {
  createResourceGetHandler,
  createResourceListHandler,
  createWatchStreamHandler,
} from '@mocks/helpers'
import type { Meta, StoryObj } from '@storybook/vue3-vite'
import { http, HttpResponse } from 'msw'

import type { Resource } from '@/api/grpc'
import type { GetRequest, ListRequest, ListResponse } from '@/api/omni/resources/resources.pb'
import type {
  EtcdBackupOverallStatusSpec,
  FeaturesConfigSpec,
  MachineClassSpec,
  MachineInstallDiskConfigSpec,
  MachineInstallDiskStatusSpec,
  MachineStatusSpec,
  MachineStatusSpecHardwareStatus,
  TalosVersionSpec,
} from '@/api/omni/specs/omni.pb'
import type { PermissionsSpec, VersionContractSpec } from '@/api/omni/specs/virtual.pb'
import {
  ClusterType,
  DefaultNamespace,
  DefaultTalosVersion,
  EtcdBackupOverallStatusID,
  EtcdBackupOverallStatusType,
  FeaturesConfigID,
  FeaturesConfigType,
  MachineInstallDiskConfigType,
  MachineInstallDiskStatusType,
  MachineStatusLabelAvailable,
  MachineStatusLabelReadyToUse,
  MachineStatusLabelReportingEvents,
  MachineStatusType,
  MetricsNamespace,
  PermissionsID,
  PermissionsType,
  TalosVersionType,
  VersionContractType,
  VirtualNamespace,
} from '@/api/resources'

import ClusterCreate from './create.vue'

const meta: Meta<typeof ClusterCreate> = {
  component: ClusterCreate,
  parameters: {
    layout: 'fullscreen',
  },
  decorators: [() => ({ template: '<div class="h-screen"><story/></div>' })],
}

export default meta
type Story = StoryObj<typeof meta>

const machineIDs = faker.helpers.multiple(() => faker.string.uuid(), { count: 8 })

const GiB = 1024 * 1024 * 1024

// a mix of bare metal and VMs, including a VM whose firmware reports no memory modules
const hardwareProfiles: Pick<
  MachineStatusSpecHardwareStatus,
  'processors' | 'memory_modules' | 'memory_total_bytes'
>[] = [
  {
    processors: Array.from({ length: 2 }, () => ({
      frequency: 2000,
      core_count: 32,
      thread_count: 64,
      manufacturer: 'Intel(R) Corporation',
      description: 'Intel(R) Corporation Intel(R) Xeon(R) Gold 6338 CPU @ 2.00GHz',
    })),
    memory_modules: Array.from({ length: 8 }, () => ({ size_mb: 32768, description: 'Samsung' })),
    memory_total_bytes: String(Math.round(251.5 * GiB)),
  },
  {
    processors: [
      {
        frequency: 2850,
        core_count: 24,
        thread_count: 48,
        manufacturer: 'Advanced Micro Devices, Inc.',
        description: 'Advanced Micro Devices, Inc. AMD EPYC 7443P 24-Core Processor',
      },
    ],
    memory_modules: Array.from({ length: 4 }, () => ({ size_mb: 16384, description: 'Micron' })),
    memory_total_bytes: String(Math.round(62.7 * GiB)),
  },
  {
    processors: [
      {
        frequency: 2000,
        core_count: 4,
        thread_count: 4,
        manufacturer: 'QEMU',
        description: 'QEMU pc-i440fx-11.1',
      },
    ],
    memory_modules: [{ size_mb: 8192, description: 'QEMU' }],
    memory_total_bytes: String(Math.round(7.73 * GiB)),
  },
  {
    processors: [{ core_count: 2, thread_count: 2, description: 'QEMU Virtual CPU version 2.5+' }],
    memory_total_bytes: String(Math.round(3.82 * GiB)),
  },
]

const talosVersions = faker.helpers
  .uniqueArray<string>(
    () => `1.${faker.number.int({ min: 6, max: 11 })}.${faker.number.int({ min: 0, max: 10 })}`,
    40,
  )
  .concat(DefaultTalosVersion)
  .map<Resource<TalosVersionSpec>>((version) => ({
    spec: {
      version,
      deprecated: faker.datatype.boolean(),
      unsupported: faker.datatype.boolean(),
      is_enterprise: faker.datatype.boolean(),
      compatible_kubernetes_versions: ['1.32.0', '1.33.0', '1.34.0'],
    },
    metadata: {
      id: version,
      type: TalosVersionType,
      namespace: DefaultNamespace,
    },
  }))

export const Data: Story = {
  beforeEach({ msw }) {
    msw.use(
      createResourceListHandler<TalosVersionSpec>({
        expectedOptions: {
          type: TalosVersionType,
          namespace: DefaultNamespace,
        },
        resources: talosVersions,
      }),
      createResourceGetHandler<TalosVersionSpec>({
        expectedOptions: {
          type: TalosVersionType,
          namespace: DefaultNamespace,
        },
        resources: talosVersions,
      }),
      createWatchStreamHandler<MachineInstallDiskConfigSpec>({
        expectedOptions: {
          type: MachineInstallDiskConfigType,
          namespace: DefaultNamespace,
        },
        // one explicit disk selection and one disk selector, so the dropdown selection kinds render
        initialResources: [
          {
            spec: { disk: '/dev/sdb' },
            metadata: {
              id: machineIDs[1],
              type: MachineInstallDiskConfigType,
              namespace: DefaultNamespace,
            },
          },
          {
            spec: { disk_selector: 'disk.transport == "nvme"' },
            metadata: {
              id: machineIDs[2],
              type: MachineInstallDiskConfigType,
              namespace: DefaultNamespace,
            },
          },
        ],
      }).handler,
      createWatchStreamHandler<MachineInstallDiskStatusSpec>({
        expectedOptions: {
          type: MachineInstallDiskStatusType,
          namespace: DefaultNamespace,
        },
        initialResources: machineIDs.map((id) => ({
          spec: {
            disk: '/dev/sda',
            disks: [
              { dev_path: '/dev/sda', selectable: true },
              { dev_path: '/dev/sdb', selectable: true },
            ],
          },
          metadata: {
            id,
            type: MachineInstallDiskStatusType,
            namespace: DefaultNamespace,
          },
        })),
      }).handler,
      createWatchStreamHandler<MachineStatusSpec>({
        expectedOptions: {
          type: MachineStatusType,
          namespace: DefaultNamespace,
        },
        initialResources: machineIDs.map((id, index) => ({
          spec: {
            talos_version: DefaultTalosVersion,
            connected: true,
            network: {
              hostname: faker.internet.domainWord(),
              addresses: [faker.internet.ipv4()],
            },
            hardware: {
              ...hardwareProfiles[index % hardwareProfiles.length],
              blockdevices: [
                {
                  linux_name: 'sda',
                  size: String(faker.number.int({ min: 100, max: 2000 }) * 1_000_000_000),
                  type: 'ssd',
                },
              ],
            },
          },
          metadata: {
            id,
            type: MachineStatusType,
            namespace: DefaultNamespace,
            labels: {
              [MachineStatusLabelAvailable]: '',
              [MachineStatusLabelReadyToUse]: '',
              [MachineStatusLabelReportingEvents]: '',
              foo: 'bar',
            },
          },
        })),
      }).handler,
      createWatchStreamHandler<MachineClassSpec>({
        expectedOptions: {
          type: MachineStatusType,
          namespace: DefaultNamespace,
        },
        initialResources: [],
      }).handler,
      createWatchStreamHandler<FeaturesConfigSpec>({
        expectedOptions: {
          type: FeaturesConfigType,
          namespace: DefaultNamespace,
          id: FeaturesConfigID,
        },
        initialResources: [
          {
            spec: {
              enable_workload_proxying: true,
              embedded_discovery_service: true,
            },
            metadata: {
              id: FeaturesConfigID,
              type: FeaturesConfigType,
              namespace: DefaultNamespace,
            },
          },
        ],
      }).handler,
      createWatchStreamHandler<EtcdBackupOverallStatusSpec>({
        expectedOptions: {
          type: EtcdBackupOverallStatusType,
          namespace: MetricsNamespace,
          id: EtcdBackupOverallStatusID,
        },
        initialResources: [
          {
            spec: { configuration_name: 's3' },
            metadata: {
              id: EtcdBackupOverallStatusID,
              type: EtcdBackupOverallStatusType,
              namespace: MetricsNamespace,
            },
          },
        ],
      }).handler,
      http.post<never, GetRequest>('/omni.resources.ResourceService/Get', async ({ request }) => {
        const { type, namespace, id } = await request.clone().json()

        if (type !== PermissionsType || namespace !== VirtualNamespace || id !== PermissionsID) {
          return
        }

        return HttpResponse.json({
          body: JSON.stringify({
            spec: {
              can_read_clusters: true,
              can_create_clusters: true,
              can_manage_users: true,
              can_read_machines: true,
              can_remove_machines: true,
              can_read_machine_logs: true,
              can_read_machine_config_patches: true,
              can_manage_machine_config_patches: true,
            } satisfies PermissionsSpec,
            metadata: {
              namespace: VirtualNamespace,
              type: PermissionsType,
              id: PermissionsID,
            },
          } as Resource<PermissionsSpec>),
        })
      }),
      http.post<never, GetRequest>('/omni.resources.ResourceService/Get', async ({ request }) => {
        const { type, namespace, id } = await request.clone().json()

        if (
          type !== VersionContractType ||
          namespace !== VirtualNamespace ||
          id !== DefaultTalosVersion
        ) {
          return
        }

        return HttpResponse.json({
          body: JSON.stringify({
            spec: {
              discovery_service_multidoc_config: true,
              kube_span_multidoc_config: true,
              multidoc_kubernetes_config_supported: true,
              multidoc_network_config_supported: true,
            } satisfies VersionContractSpec,
            metadata: {
              namespace: VirtualNamespace,
              type: VersionContractType,
              id: DefaultTalosVersion,
            },
          } as Resource<VersionContractSpec>),
        })
      }),
      http.post<never, ListRequest, ListResponse>(
        '/omni.resources.ResourceService/List',
        async ({ request }) => {
          const { type, namespace } = await request.clone().json()

          if (type !== ClusterType || namespace !== DefaultNamespace) return

          return HttpResponse.json({ items: [], total: 0 })
        },
      ),
    )
  },
}

export const NoData: Story = {
  beforeEach({ msw }) {
    msw.use(
      createWatchStreamHandler().handler,
      http.post<never, GetRequest>('/omni.resources.ResourceService/Get', async ({ request }) => {
        const { type, namespace, id } = await request.clone().json()

        if (type !== PermissionsType || namespace !== VirtualNamespace || id !== PermissionsID) {
          return
        }

        return HttpResponse.json({
          body: JSON.stringify({
            spec: { can_create_clusters: true } satisfies PermissionsSpec,
            metadata: { namespace: VirtualNamespace, type: PermissionsType, id: PermissionsID },
          } as Resource<PermissionsSpec>),
        })
      }),
      http.post<never, ListRequest, ListResponse>(
        '/omni.resources.ResourceService/List',
        async ({ request }) => {
          const { type, namespace } = await request.clone().json()

          if (type !== ClusterType || namespace !== DefaultNamespace) return

          return HttpResponse.json({ items: [], total: 0 })
        },
      ),
    )
  },
}
