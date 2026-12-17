<!--
Copyright (c) 2026 Sidero Labs, Inc.

Use of this software is governed by the Business Source License
included in the LICENSE file.
-->
<script setup lang="ts">
import { useLocalStorage } from '@vueuse/core'

import { Runtime } from '@/api/common/omni.pb'
import type { MachineStatusMetricsSpec } from '@/api/omni/specs/omni.pb'
import {
  EphemeralNamespace,
  MachineStatusMetricsID,
  MachineStatusMetricsType,
} from '@/api/resources'
import TButton from '@/components/Button/TButton.vue'
import CodeBlock from '@/components/CodeBlock/CodeBlock.vue'
import Tooltip from '@/components/Tooltip/Tooltip.vue'
import { getDocsLink } from '@/methods'
import { usePermissions } from '@/methods/auth'
import { useIsEnterprise } from '@/methods/features'
import { useResourceWatch } from '@/methods/useResourceWatch'

const { canReadInstallationMedia } = usePermissions()
const isEnterpriseFactory = useIsEnterprise()

const isDismissed = useLocalStorage('_add_first_machine_tutorial_dismissed', false)

const { data, loading } = useResourceWatch<MachineStatusMetricsSpec>(() => ({
  skip: isDismissed.value,
  resource: {
    namespace: EphemeralNamespace,
    type: MachineStatusMetricsType,
    id: MachineStatusMetricsID,
  },
  runtime: Runtime.Omni,
}))

const awsCode = `aws ec2 run-instances \\
    --image-id $(aws ec2 describe-images --owners 540036508848     --filters "Name=architecture,Values=x86_64"     --query 'Images | sort_by(@, &CreationDate) | reverse(@) | [?!contains(Name, \`beta\`) && !contains(Name, \`alpha\`) && !contains(Name, \`Beta\`) && !contains(Name, \`Alpha\`)] | [0].[ImageId]'     --output text) \\
    --count 1 \\
    --instance-type t3.small   \\
    --associate-public-ip-address \\
    --user-data "$(omnictl jointoken machine-config)"`

const pxeBootCode =
  'docker run -t --network host ghcr.io/siderolabs/booter:v0.3.0 -k "$(omnictl jointoken kernel-args)"'

const downloadISOCode = `omnictl media preset create iso-amd64 --arch amd64
omnictl media download iso-amd64`
</script>

<template>
  <section
    v-if="
      !isDismissed &&
      !loading &&
      !data?.spec.registered_machines_count &&
      !data?.spec.pending_machines_count
    "
    class="space-y-compact rounded-lg border border-border-accent bg-surface-card p-base"
  >
    <header>
      <h2 class="text-sm font-medium text-content-emphasis">Getting Started: Machines</h2>
    </header>

    <div class="space-y-compact text-xs font-medium">
      <p>To add your first machine create Installation Media and put it onto your machine.</p>

      <div class="space-y-tight">
        <!-- TODO: Update these commands for enterprise support -->
        <template v-if="!isEnterpriseFactory">
          <p>Local testing</p>
          <CodeBlock
            code="talosctl cluster create qemu --omni-api-endpoint $(omnictl jointoken omni-endpoint) --workers 0 --controlplanes 3"
          ></CodeBlock>

          <p>AWS</p>
          <CodeBlock :code="awsCode"></CodeBlock>

          <p>PXE boot</p>
          <CodeBlock :code="pxeBootCode"></CodeBlock>
        </template>

        <p>Download ISO</p>
        <CodeBlock :code="downloadISOCode"></CodeBlock>
      </div>

      <p>
        Read
        <a
          class="link-primary"
          :href="
            getDocsLink(
              'omni',
              '/omni-cluster-setup/registering-machines/register-machines-with-omni',
            )
          "
          target="_blank"
          rel="noopener noreferrer"
        >
          Register machines with Omni
        </a>
        documentation to learn about other options.
      </p>
    </div>

    <div class="flex items-center justify-end gap-tight">
      <TButton icon="close" icon-position="left" variant="secondary" @click="isDismissed = true">
        Dismiss
      </TButton>

      <Tooltip
        :disabled="canReadInstallationMedia"
        description="You do not have permission to view installation media."
      >
        <TButton
          is="router-link"
          icon="long-arrow-down"
          icon-position="left"
          :disabled="!canReadInstallationMedia"
          :to="{ name: 'InstallationMedia' }"
          variant="highlighted"
        >
          Download Installation Media
        </TButton>
      </Tooltip>
    </div>
  </section>
</template>
