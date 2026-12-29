// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

import crypto from 'crypto'
import { describe, expect, test, vi } from 'vitest'

import { type Resource, ResourceService } from '@/api/grpc'
import {
  type ClusterSpec,
  type ConfigPatchSpec,
  type MachineSetNodeSpec,
  type MachineSetSpec,
  MachineSetSpecMachineAllocationType,
  MachineSetSpecUpdateStrategy,
} from '@/api/omni/specs/omni.pb'
import {
  ClusterType,
  ConfigPatchType,
  DefaultNamespace,
  LabelCluster,
  LabelClusterMachine,
  LabelControlPlaneRole,
  LabelMachineSet,
  LabelWorkerRole,
  MachineSetNodeType,
  MachineSetType,
} from '@/api/resources'
import {
  type Cluster,
  initState,
  type MachineSet,
  PatchID,
  populateExisting,
  state,
  typesOrder,
} from '@/states/cluster-management'

vi.stubGlobal('crypto', {
  getRandomValues: (arr: unknown[]) => crypto.randomBytes(arr.length),
})

describe('cluster-management-state', () => {
  initState()

  const tests: {
    name: string
    cluster: Cluster
    machineSets?: Partial<MachineSet>[]
    shouldFail?: boolean
    base?: Resource[]
    expectedResources?: {
      [ConfigPatchType]?: Record<string, Partial<Resource<ConfigPatchSpec>>>
      [MachineSetType]?: Record<string, Partial<Resource<MachineSetSpec>>>
      [ClusterType]?: Record<string, Partial<Resource<ClusterSpec>>>
      [MachineSetNodeType]?: Record<string, Partial<Resource<MachineSetNodeSpec>>>
    }
  }[] = [
    {
      name: 'no cluster name',
      cluster: {
        patches: {},
        features: {},
      },
      shouldFail: true,
    },
    {
      name: 'everything set',
      cluster: {
        patches: {
          [PatchID.Default]: {
            weight: 400,
            data: 'abcd',
          },
          additional: {
            weight: 200,
            data: 'aaaa',
          },
        },
        features: {
          enableWorkloadProxy: true,
          useEmbeddedDiscoveryService: true,
          disablePublicDiscoveryService: true,
          encryptDisks: true,
          enableNodeAuditSkip: true,
        },
        labels: {
          my: 'label',
        },
        annotations: {
          my: 'annotation',
        },
        kubernetesVersion: '1.24.0',
        talosVersion: '1.5.3',
        etcdBackupConfig: {
          enabled: true,
          interval: '100s',
        },
        talosCAPostQuantum: true,
        name: 'talos-default',
      },
      machineSets: [
        {
          machineAllocation: {
            name: 'mc1',
            size: 'unlimited',
          },
          machines: {
            node4: {
              patches: {},
            },
          },
          bootstrapSpec: {
            cluster_uuid: 'abcd',
            snapshot: 'dcba',
          },
        },
        {
          machineAllocation: {
            name: 'mc2',
            size: 3,
          },
          patches: {
            [PatchID.Default]: {
              data: 'works',
              weight: 200,
            },
            [PatchID.Untaint]: {
              data: 'untaint',
              weight: 1,
            },
          },
        },
        {
          machines: {
            node1: {
              patches: {
                'cm-node1': {
                  weight: 100,
                  data: 'works',
                },
              },
            },
          },
        },
      ],
      expectedResources: {
        [ClusterType]: {
          'talos-default': {
            metadata: {
              labels: {
                my: 'label',
              },
              annotations: {
                my: 'annotation',
              },
            },
            spec: {
              features: {
                disk_encryption: true,
                enable_workload_proxy: true,
                use_embedded_discovery_service: true,
                disable_public_discovery_service: true,
                enable_node_audit_skip: true,
              },
              kubernetes_version: '1.24.0',
              talos_version: '1.5.3',
              backup_configuration: {
                enabled: true,
                interval: '100s',
              },
              secrets_options: {
                talos_ca_post_quantum: true,
              },
            },
          },
        },
        [MachineSetNodeType]: {
          node1: {
            metadata: {
              labels: {
                [LabelCluster]: 'talos-default',
                [LabelMachineSet]: 'talos-default-w000000',
                [LabelWorkerRole]: '',
              },
            },
            spec: {},
          },
        },
        [MachineSetType]: {
          'talos-default-control-planes': {
            metadata: {
              labels: {
                [LabelCluster]: 'talos-default',
                [LabelControlPlaneRole]: '',
              },
            },
            spec: {
              bootstrap_spec: {
                cluster_uuid: 'abcd',
                snapshot: 'dcba',
              },
              update_strategy: MachineSetSpecUpdateStrategy.Rolling,
              machine_allocation: {
                name: 'mc1',
                allocation_type: MachineSetSpecMachineAllocationType.Unlimited,
              },
              machine_class: undefined,
            },
          },
          'talos-default-workers': {
            metadata: {
              labels: {
                [LabelCluster]: 'talos-default',
                [LabelWorkerRole]: '',
              },
            },
            spec: {
              bootstrap_spec: undefined,
              update_strategy: MachineSetSpecUpdateStrategy.Rolling,
              machine_allocation: {
                name: 'mc2',
                machine_count: 3,
              },
              machine_class: undefined,
            },
          },
          'talos-default-w000000': {
            metadata: {
              labels: {
                [LabelCluster]: 'talos-default',
                [LabelWorkerRole]: '',
              },
            },
            spec: {
              bootstrap_spec: undefined,
              update_strategy: MachineSetSpecUpdateStrategy.Rolling,
              machine_class: undefined,
            },
          },
        },
        [ConfigPatchType]: {
          '400-talos-default': {
            metadata: {
              labels: {
                [LabelCluster]: 'talos-default',
              },
            },
            spec: {
              data: 'abcd',
            },
          },
          '200-talos-default-additional': {
            metadata: {
              labels: {
                [LabelCluster]: 'talos-default',
              },
            },
            spec: {
              data: 'aaaa',
            },
          },
          '200-talos-default-workers': {
            metadata: {
              labels: {
                [LabelCluster]: 'talos-default',
                [LabelMachineSet]: 'talos-default-workers',
              },
            },
            spec: {
              data: 'works',
            },
          },
          '001-talos-default-workers-untaint': {
            metadata: {
              labels: {
                [LabelCluster]: 'talos-default',
                [LabelMachineSet]: 'talos-default-workers',
              },
            },
            spec: {
              data: 'untaint',
            },
          },
          '100-cm-node1': {
            metadata: {
              labels: {
                [LabelCluster]: 'talos-default',
                [LabelClusterMachine]: 'node1',
              },
            },
            spec: {
              data: 'works',
            },
          },
        },
      },
    },
    {
      name: 'update base',
      cluster: {
        name: 'talos-default',
        kubernetesVersion: '1.29.0',
        talosVersion: '1.4.5',
        patches: {},
        features: {},
      },
      base: [
        {
          metadata: {
            type: ClusterType,
            id: 'talos-default',
            labels: {
              my: 'label',
            },
            annotations: {
              my: 'annotation',
            },
          },
          spec: {
            features: {
              disk_encryption: true,
              enable_workload_proxy: true,
            },
            kubernetes_version: '1.24.0',
            talos_version: '1.5.3',
            backup_configuration: {
              enabled: true,
              interval: '100s',
            },
            secrets_options: {
              talos_ca_post_quantum: true,
            },
          },
        },
      ],
      expectedResources: {
        [ClusterType]: {
          'talos-default': {
            metadata: {
              annotations: undefined,
              labels: undefined,
            },
            spec: {
              kubernetes_version: '1.29.0',
              talos_version: '1.4.5',
              backup_configuration: undefined,
              features: {},
              secrets_options: {
                talos_ca_post_quantum: true,
              },
            },
          },
        },
        [MachineSetType]: {
          'talos-default-control-planes': {
            metadata: {
              labels: {
                [LabelCluster]: 'talos-default',
                [LabelControlPlaneRole]: '',
              },
            },
            spec: {
              bootstrap_spec: undefined,
              update_strategy: MachineSetSpecUpdateStrategy.Rolling,
              machine_class: undefined,
              machine_allocation: undefined,
            },
          },
          'talos-default-workers': {
            metadata: {
              labels: {
                [LabelCluster]: 'talos-default',
                [LabelWorkerRole]: '',
              },
            },
            spec: {
              bootstrap_spec: undefined,
              update_strategy: MachineSetSpecUpdateStrategy.Rolling,
              machine_class: undefined,
              machine_allocation: undefined,
            },
          },
        },
      },
    },
    {
      name: 'upgrade strategy set',
      cluster: {
        name: 'talos-default',
        patches: {},
        features: {},
      },
      machineSets: [
        {
          upgradeStrategy: {
            type: MachineSetSpecUpdateStrategy.Rolling,
            config: { rolling: { max_parallelism: 2 } },
          },
        },
        {
          upgradeStrategy: {
            type: MachineSetSpecUpdateStrategy.Rolling,
            config: { rolling: { max_parallelism: 3 } },
          },
        },
      ],
      expectedResources: {
        [ClusterType]: {
          'talos-default': {
            spec: {
              talos_version: undefined,
              kubernetes_version: undefined,
              features: {},
              backup_configuration: undefined,
            },
          },
        },
        [MachineSetType]: {
          'talos-default-control-planes': {
            metadata: {
              labels: {
                [LabelCluster]: 'talos-default',
                [LabelControlPlaneRole]: '',
              },
            },
            spec: {
              update_strategy: MachineSetSpecUpdateStrategy.Rolling,
              bootstrap_spec: undefined,
              machine_class: undefined,
              machine_allocation: undefined,
              upgrade_strategy: MachineSetSpecUpdateStrategy.Rolling,
              upgrade_strategy_config: { rolling: { max_parallelism: 2 } },
            },
          },
          'talos-default-workers': {
            metadata: {
              labels: {
                [LabelCluster]: 'talos-default',
                [LabelWorkerRole]: '',
              },
            },
            spec: {
              update_strategy: MachineSetSpecUpdateStrategy.Rolling,
              bootstrap_spec: undefined,
              machine_class: undefined,
              machine_allocation: undefined,
              upgrade_strategy: MachineSetSpecUpdateStrategy.Rolling,
              upgrade_strategy_config: { rolling: { max_parallelism: 3 } },
            },
          },
        },
      },
    },
  ]

  for (const tt of tests) {
    test(`resource generation: ${tt.name}`, () => {
      const run = () => {
        initState()

        state.value.cluster = tt.cluster

        if (tt.machineSets) {
          for (let i = 0; i < tt.machineSets.length; i++) {
            const machineSet = tt.machineSets[i]

            if (state.value.machineSets.length <= i) {
              state.value.addMachineSet(LabelWorkerRole)
            }

            state.value.machineSets[i].machineAllocation = machineSet.machineAllocation
            state.value.machineSets[i].machines = machineSet.machines ?? {}
            state.value.machineSets[i].patches = machineSet.patches ?? {}

            if (machineSet.bootstrapSpec) {
              state.value.machineSets[i].bootstrapSpec = machineSet.bootstrapSpec
            }

            if (machineSet.upgradeStrategy) {
              state.value.machineSets[i].upgradeStrategy = machineSet.upgradeStrategy
            }
          }
        }

        state.value.baseResources = tt.base
        const resources = state.value.resources()

        expect(resources.length).toBeGreaterThan(0)

        const empty: Record<string, Record<string, never>> = {}

        for (const key in tt.expectedResources) {
          empty[key] = {}
        }

        type TypeKey = keyof typeof typesOrder

        for (let i = 1; i < resources.length; i++) {
          expect(
            typesOrder[resources[i - 1].metadata.type as TypeKey],
            `${resources[i].metadata.type} is not expected after ${resources[i - 1].metadata.type}`,
          ).toBeGreaterThanOrEqual(typesOrder[resources[i].metadata.type as TypeKey])
        }

        for (const res of resources) {
          const expected = tt.expectedResources?.[res.metadata.type as TypeKey]?.[res.metadata.id!]

          expect(
            expected,
            `should have resource ${res.metadata.type}/${res.metadata.id}`,
          ).toBeDefined()

          delete tt.expectedResources?.[res.metadata.type as TypeKey]?.[res.metadata.id!]

          expect(res).toEqual({
            metadata: {
              id: res.metadata.id,
              namespace: DefaultNamespace,
              type: res.metadata.type,
              ...expected?.metadata,
            },
            spec: expected?.spec,
          })
        }

        expect(tt.expectedResources).toStrictEqual(empty)
      }

      if (tt.shouldFail) {
        // eslint-disable-next-line vitest/no-conditional-expect
        expect(run).toThrowError()

        return
      }

      run()
    })
  }
})

test('an existing cluster keeps the features which are not in the UI', async () => {
  const features: ClusterSpec['features'] = {
    enable_workload_proxy: true,
    omni_api_access: {
      enabled: true,
      allowed_namespaces: ['monitoring'],
      allowed_roles: ['cluster-viewer'],
    },
  }

  vi.spyOn(ResourceService, 'List').mockResolvedValue([])
  vi.spyOn(ResourceService, 'Get').mockResolvedValue({
    metadata: { id: 'talos-default', namespace: DefaultNamespace, type: ClusterType },
    spec: { talos_version: '1.14.8', kubernetes_version: '1.37.4', features },
  })

  await populateExisting('talos-default')

  const cluster = state.value
    .resources()
    .find((res): res is Resource<ClusterSpec> => res.metadata.type === ClusterType)

  expect(cluster?.spec.features).toEqual(features)

  vi.restoreAllMocks()
})

test('an existing autoscaled machine set keeps its allocation', async () => {
  const machine_allocation: MachineSetSpec['machine_allocation'] = {
    name: 'mc',
    allocation_type: MachineSetSpecMachineAllocationType.Auto,
    autoscaling: { min_count: 1, max_count: 5, scale_down_unneeded_time: '60s' },
  }

  const workers: Resource<MachineSetSpec> = {
    metadata: {
      id: 'talos-default-workers',
      namespace: DefaultNamespace,
      type: MachineSetType,
      labels: { [LabelCluster]: 'talos-default', [LabelWorkerRole]: '' },
    },
    spec: { update_strategy: MachineSetSpecUpdateStrategy.Rolling, machine_allocation },
  }

  vi.spyOn(ResourceService, 'List').mockImplementation((async (request: { type?: string }) =>
    request.type === MachineSetType ? [workers] : []) as typeof ResourceService.List)
  vi.spyOn(ResourceService, 'Get').mockResolvedValue({
    metadata: { id: 'talos-default', namespace: DefaultNamespace, type: ClusterType },
    spec: { talos_version: '1.14.8', kubernetes_version: '1.37.4' },
  })

  await populateExisting('talos-default')

  const machineSet = state.value
    .resources()
    .find((res): res is Resource<MachineSetSpec> => res.metadata.id === 'talos-default-workers')

  expect(machineSet?.spec.machine_allocation).toEqual(machine_allocation)
  expect(state.value.workersCount).toBe('1-5 Machines From Class "mc"')
  expect(state.value.untaintSingleNode()).toBe(false)

  vi.restoreAllMocks()
})
