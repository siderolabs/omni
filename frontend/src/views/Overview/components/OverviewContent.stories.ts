// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.
import type { Meta, StoryObj } from '@storybook/vue3-vite'

import type { Resource } from '@/api/grpc'
import type {
  ClusterMachineStatusSpec,
  ClusterSpec,
  KubernetesHealthCheckStatusSpec,
} from '@/api/omni/specs/omni.pb'
import {
  DryRunStatusSpecOutcome,
  KubernetesHealthCheckStatusSpecState,
  KubernetesUpgradeStatusSpecPhase,
  OperationPauseReason,
  SecretRotationSpecComponent,
  SecretRotationSpecPhase,
  TalosUpgradeStatusSpecPhase,
} from '@/api/omni/specs/omni.pb'
import {
  ClusterLocked,
  LabelCluster,
  LabelMachineSet,
  LabelNoKubernetes,
  MachineLocked,
  UpdateLocked,
} from '@/api/resources'

import { CLUSTER_ID, createHandlers, defaultMachines, TALOS_VERSION } from './OverviewContent.mocks'
import OverviewContent from './OverviewContent.vue'

const currentCluster: Resource<ClusterSpec> = {
  metadata: { id: CLUSTER_ID },
  spec: { talos_version: TALOS_VERSION, kubernetes_version: '1.31.2' },
}

const meta: Meta<typeof OverviewContent> = {
  component: OverviewContent,
  args: {
    currentCluster,
  },
}

export default meta
type Story = StoryObj<typeof meta>

export const Default: Story = {
  beforeEach({ msw }) {
    msw.use(...createHandlers())
  },
}

export const KubernetesUpgrading: Story = {
  beforeEach({ msw }) {
    msw.use(
      ...createHandlers({
        kubernetesUpgradeStatus: {
          phase: KubernetesUpgradeStatusSpecPhase.Upgrading,
          step: 'updating kubelet',
          status: 'talos-default-cp-1',
          last_upgrade_version: '1.30.4',
          current_upgrade_version: '1.31.2',
        },
      }),
    )
  },
}

export const KubernetesReverting: Story = {
  beforeEach({ msw }) {
    msw.use(
      ...createHandlers({
        kubernetesUpgradeStatus: {
          phase: KubernetesUpgradeStatusSpecPhase.Reverting,
          step: 'reverting kubelet',
          status: 'talos-default-cp-1',
          last_upgrade_version: '1.30.4',
        },
      }),
    )
  },
}

export const TalosUpgrading: Story = {
  beforeEach({ msw }) {
    msw.use(
      ...createHandlers({
        talosUpgradeStatus: {
          phase: TalosUpgradeStatusSpecPhase.Upgrading,
          status: 'updating machines 1/3',
          step: 'current machine: talos-default-cp-1',
          last_upgrade_version: 'v1.8.4',
          current_upgrade_version: TALOS_VERSION,
        },
      }),
    )
  },
}

export const KubernetesUpgradeMachineLocked: Story = {
  beforeEach({ msw }) {
    msw.use(
      ...createHandlers({
        kubernetesUpgradeStatus: {
          phase: KubernetesUpgradeStatusSpecPhase.Upgrading,
          step: 'updating kubelet to 1.31.2',
          // the backend formats the blocked node names with Go's %q on a []string
          status: `waiting for a machine from ["${CLUSTER_ID}-worker-1" "${CLUSTER_ID}-worker-2"] to be unlocked`,
          last_upgrade_version: '1.30.4',
          current_upgrade_version: '1.31.2',
          pause_reason: OperationPauseReason.OPERATION_PAUSE_REASON_MACHINES_LOCKED,
        },
      }),
    )
  },
}

export const TalosUpgradeMachinesLocked: Story = {
  beforeEach({ msw }) {
    msw.use(
      ...createHandlers({
        talosUpgradeStatus: {
          phase: TalosUpgradeStatusSpecPhase.Upgrading,
          status: 'waiting for machines to be unlocked',
          step: 'all machines are locked',
          pause_reason: OperationPauseReason.OPERATION_PAUSE_REASON_MACHINES_LOCKED,
          last_upgrade_version: 'v1.8.4',
          current_upgrade_version: TALOS_VERSION,
        },
      }),
    )
  },
}

export const SecretRotationMachinesLocked: Story = {
  beforeEach({ msw }) {
    msw.use(
      ...createHandlers({
        secretRotationStatus: {
          phase: SecretRotationSpecPhase.ROTATE,
          component: SecretRotationSpecComponent.TALOS_CA,
          status: 'rotation paused at phase ROTATE',
          step: `waiting for machines: [${CLUSTER_ID}-worker-1]`,
          pause_reason: OperationPauseReason.OPERATION_PAUSE_REASON_MACHINES_LOCKED,
        },
      }),
    )
  },
}

export const ClusterHealthChecks: Story = {
  beforeEach({ msw }) {
    const kubeProxyError = 'daemonset "kube-proxy" is not ready: 2/3 pods ready'
    const longLine = `pods: ${Array.from({ length: 12 }, (_, i) => `kube-proxy-node-${i + 1}=Running`).join(', ')}`

    const healthChecks: Resource<KubernetesHealthCheckStatusSpec>[] = [
      {
        // a previous failure is kept in the status, but not shown once the check passes
        spec: {
          state: KubernetesHealthCheckStatusSpecState.PASSED,
          job_namespace: 'kube-system',
          job_name: 'omni-healthcheck-apiserver-ready',
          last_error: 'apiserver is not ready',
          last_output: 'checking apiserver\napiserver is not ready',
        },
        metadata: { id: 'apiserver-ready', labels: { [LabelCluster]: CLUSTER_ID } },
      },
      {
        // a previous failure stays readable while the next attempt runs
        spec: {
          state: KubernetesHealthCheckStatusSpecState.RUNNING,
          job_namespace: 'kube-system',
          job_name: 'omni-healthcheck-coredns-ready',
          last_error: 'deployment "coredns" is not ready: 1/2 replicas available',
          last_output:
            'checking deployment "coredns"\n1/2 replicas available\ntimed out after 5m0s',
        },
        metadata: { id: 'coredns-ready', labels: { [LabelCluster]: CLUSTER_ID } },
      },
      {
        spec: {
          state: KubernetesHealthCheckStatusSpecState.FAILED,
          job_namespace: 'kube-system',
          job_name: 'omni-healthcheck-kube-proxy-ready',
          last_error: kubeProxyError,
          last_output: `checking daemonset "kube-proxy"\n${kubeProxyError}\n${longLine}\ntimed out after 5m0s`,
        },
        metadata: { id: 'kube-proxy-ready', labels: { [LabelCluster]: CLUSTER_ID } },
      },
    ]

    msw.use(
      ...createHandlers({
        talosUpgradeStatus: {
          phase: TalosUpgradeStatusSpecPhase.Upgrading,
          status: 'updating machines 2/3',
          step: `waiting for healthchecks to pass: "coredns-ready"; "kube-proxy-ready": ${kubeProxyError}`,
          last_upgrade_version: 'v1.8.4',
          current_upgrade_version: TALOS_VERSION,
        },
        healthChecks,
      }),
    )
  },
}

export const ClusterIsLocked: Story = {
  args: {
    currentCluster: {
      ...currentCluster,
      metadata: { ...currentCluster.metadata, annotations: { [ClusterLocked]: '' } },
    },
  },
  beforeEach({ msw }) {
    msw.use(
      ...createHandlers({
        talosUpgradeStatus: {
          phase: TalosUpgradeStatusSpecPhase.Upgrading,
          // machine updates are held while the cluster is locked, so the rollout stays on the
          // machine it was on when the lock was applied
          status: 'updating machines 1/3',
          step: 'current machine: talos-default-cp-1',
          last_upgrade_version: 'v1.8.4',
          current_upgrade_version: TALOS_VERSION,
        },
      }),
    )
  },
}

export const ClusterIsLockedWithDryRunFailures: Story = {
  args: ClusterIsLocked.args,
  beforeEach({ msw }) {
    const outcomes = [
      { outcome: DryRunStatusSpecOutcome.FAILED, error: 'invalid CIDR address: 10.20.0.1/99' },
      { outcome: DryRunStatusSpecOutcome.PASSED, reboot_required: true },
      {
        outcome: DryRunStatusSpecOutcome.FAILED,
        error: '1 error occurred:\n\t* UserVolumeConfig/data-a: disk selector is required',
      },
    ]

    msw.use(
      ...createHandlers({
        clusterAnnotations: { [ClusterLocked]: '' },
        machines: defaultMachines.map((machine) => ({
          ...machine,
          metadata: {
            ...machine.metadata,
            annotations: { ...machine.metadata.annotations, [MachineLocked]: '' },
            labels: { ...machine.metadata.labels, [UpdateLocked]: '' },
          },
        })),
        dryRuns: defaultMachines.map((machine, i) => ({
          metadata: {
            id: machine.metadata.id,
            labels: {
              [LabelCluster]: CLUSTER_ID,
              [LabelMachineSet]: machine.metadata.labels![LabelMachineSet],
            },
          },
          spec: outcomes[i],
        })),
      }),
    )
  },
}

export const MachineWithConfigError: Story = {
  beforeEach({ msw }) {
    const [controlPlaneMachine, ...rest] = defaultMachines

    msw.use(
      ...createHandlers({
        machines: [
          {
            ...controlPlaneMachine,
            spec: {
              ...controlPlaneMachine.spec,
              last_config_error: 'failed to apply config: rpc error: context deadline exceeded',
            },
          },
          ...rest,
        ],
      }),
    )
  },
}

const versionContractCluster = {
  talos_version: '1.14.1',
  initial_talos_version: 'v1.12',
}

const machinesWithVersionContracts = (
  ...versionContracts: (string | undefined)[]
): Resource<ClusterMachineStatusSpec>[] =>
  defaultMachines.map((machine, i) => ({
    ...machine,
    spec: { ...machine.spec, version_contract: versionContracts[i] },
  }))

export const VersionContractBehindTalos: Story = {
  beforeEach({ msw }) {
    msw.use(
      ...createHandlers({
        clusterStatus: { ...versionContractCluster, config_version_contract: 'v1.12' },
      }),
    )
  },
}

export const VersionContractUpdatedWhileLocked: Story = {
  args: ClusterIsLocked.args,
  beforeEach({ msw }) {
    msw.use(
      ...createHandlers({
        clusterAnnotations: { [ClusterLocked]: '' },
        clusterStatus: { ...versionContractCluster, config_version_contract: 'v1.14' },
        machines: machinesWithVersionContracts(undefined, 'v1.12', 'v1.12'),
      }),
    )
  },
}

export const VersionContractRollingOut: Story = {
  beforeEach({ msw }) {
    msw.use(
      ...createHandlers({
        clusterStatus: { ...versionContractCluster, config_version_contract: 'v1.14' },
        machines: machinesWithVersionContracts('v1.12', 'v1.12', 'v1.14'),
      }),
    )
  },
}

export const VersionContractMachineBehind: Story = {
  beforeEach({ msw }) {
    const machines = machinesWithVersionContracts('v1.12', 'v1.14', 'v1.14')

    machines[0].spec.last_config_error =
      'kubelet config is already set in v1alpha1 config (.machine.kubelet)'

    msw.use(
      ...createHandlers({
        clusterStatus: { ...versionContractCluster, config_version_contract: 'v1.14' },
        machines,
      }),
    )
  },
}

const machinesWithoutKubernetes = defaultMachines.map((machine) => ({
  ...machine,
  metadata: {
    ...machine.metadata,
    labels: { ...machine.metadata.labels, [LabelNoKubernetes]: '' },
  },
  spec: { ...machine.spec, kubernetes_enabled: false, etcd_enabled: false },
}))

/** A cluster without Kubernetes and etcd: no Kubernetes stats, versions, control plane or etcd backups */
export const WithoutKubernetes: Story = {
  beforeEach({ msw }) {
    msw.use(
      ...createHandlers({
        clusterStatus: {
          kubernetes_enabled: false,
          etcd_enabled: false,
          controlplaneReady: false,
          kubernetesAPIReady: false,
        },
        machines: machinesWithoutKubernetes,
      }),
    )
  },
}

/** A cluster running etcd without Kubernetes: the control plane and the etcd backups stay */
export const EtcdWithoutKubernetes: Story = {
  beforeEach({ msw }) {
    msw.use(
      ...createHandlers({
        clusterStatus: { kubernetes_enabled: false, etcd_enabled: true, kubernetesAPIReady: false },
        machines: machinesWithoutKubernetes,
      }),
    )
  },
}
