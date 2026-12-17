<!--
Copyright (c) 2026 Sidero Labs, Inc.

Use of this software is governed by the Business Source License
included in the LICENSE file.
-->
<script setup lang="ts">
import { dump, load } from 'js-yaml'
import type { Ref } from 'vue'
import { computed, nextTick, ref, useTemplateRef, watch } from 'vue'
import { useRouter } from 'vue-router'

import { Runtime } from '@/api/common/omni.pb'
import type { Resource } from '@/api/grpc'
import { ResourceService } from '@/api/grpc'
import type { InfraProviderStatusSpec } from '@/api/omni/specs/infra.pb'
import type { MachineClassSpec } from '@/api/omni/specs/omni.pb'
import { GrpcTunnelMode, type MachineStatusSpec } from '@/api/omni/specs/omni.pb'
import { withRuntime } from '@/api/options'
import {
  DefaultNamespace,
  InfraProviderNamespace,
  InfraProviderStatusType,
  LabelNoManualAllocation,
  LabelsMeta,
  MachineClassType,
  MachineStatusType,
} from '@/api/resources'
import IconButton from '@/components/Button/IconButton.vue'
import TButton from '@/components/Button/TButton.vue'
import TButtonGroup from '@/components/Button/TButtonGroup.vue'
import TIcon from '@/components/Icon/TIcon.vue'
import type { LabelSelectItem } from '@/components/Labels/Labels.vue'
import PageContainer from '@/components/PageContainer/PageContainer.vue'
import PageHeader from '@/components/PageHeader.vue'
import TSpinner from '@/components/Spinner/TSpinner.vue'
import TAlert from '@/components/TAlert.vue'
import TInput from '@/components/TInput/TInput.vue'
import Tooltip from '@/components/Tooltip/Tooltip.vue'
import { usePermissions } from '@/methods/auth'
import { sanitizeLabelValue } from '@/methods/labels'
import { useResourceWatch } from '@/methods/useResourceWatch'
import { showError } from '@/notification'

import MachineMatchItem from './MachineMatchItem.vue'
import MachineTemplate from './MachineTemplate.vue'
import ProviderConfig from './ProviderConfig.vue'

const { machineClassEditId } = defineProps<{
  machineClassEditId?: string
}>()

enum MachineClassMode {
  Manual = 'Manual',
  AutoProvision = 'Auto Provision',
}

const conditions = ref([''])
const machineClassName = ref<string>()
const machineClassMode = ref(MachineClassMode.Manual)

const machineClassModeOptions = [
  {
    label: MachineClassMode.Manual,
    value: MachineClassMode.Manual,
    tooltip: 'Use machines from the existing pool by selecting them using labels',
  },
  {
    label: MachineClassMode.AutoProvision,
    value: MachineClassMode.AutoProvision,
    tooltip: 'Automatically provision machines from an infra provider',
  },
]

const { data: infraProviders } = useResourceWatch<InfraProviderStatusSpec>({
  resource: {
    type: InfraProviderStatusType,
    namespace: InfraProviderNamespace,
  },
  runtime: Runtime.Omni,
})

const { canManageMachineConfigPatches, canReadMachines } = usePermissions()

const router = useRouter()
const lastFocused = ref(0)

const infraProvider = ref<string>()
const kernelArguments = ref<string>('')
const initialLabels = ref<Record<string, LabelSelectItem>>({})
const grpcTunnelMode = ref<GrpcTunnelMode>(GrpcTunnelMode.UNSET)

const providerConfigs: Ref<Record<string, Record<string, unknown>>> = ref({})

let resourceVersion: string | undefined

type Caret = {
  pos: number
  done?: boolean
}

// get the cursor position from element start
const getCursorPosition = (parent: Node, node: Node | null, offset: number, stat: Caret) => {
  if (stat.done) return stat

  let currentNode: Node | undefined
  if (parent.childNodes.length === 0) {
    stat.pos += parent.textContent?.length ?? 0

    return stat
  }

  for (let i = 0; i < parent.childNodes.length && !stat.done; i++) {
    currentNode = parent.childNodes[i]

    if (currentNode === node) {
      stat.pos += offset
      stat.done = true

      return stat
    }

    getCursorPosition(currentNode, node, offset, stat)
  }

  return stat
}

// find the child node and relative position and set it on range
const setCursorPosition = (parent: Node, range: Range, stat: Caret) => {
  if (stat.done) return range

  if (parent.childNodes.length === 0) {
    if ((parent.textContent?.length ?? 0) >= stat.pos) {
      range.setStart(parent, stat.pos)
      stat.done = true
    } else {
      stat.pos = stat.pos - (parent.textContent?.length ?? 0)
    }

    return range
  }

  for (let i = 0; i < parent.childNodes.length && !stat.done; i++) {
    const currentNode = parent.childNodes[i]

    setCursorPosition(currentNode, range, stat)
  }

  return range
}

// contains FF workaround: editable spans are losing caret position after getting vue reactive updates
// it has to save current element caret index before applying the change
// then apply the change and return caret position back
const updateContent = (i: number, event: KeyboardEvent) => {
  if (conditions.value[i] === (event.target as HTMLSpanElement).textContent) {
    return
  }

  const sel = window.getSelection?.()
  let caret: Caret | undefined

  if (sel) {
    const node = sel.focusNode
    const offset = sel.focusOffset

    caret = getCursorPosition(event.target as Element, node, offset, { pos: 0, done: false })
  }

  conditions.value[i] = (event.target as HTMLSpanElement).textContent ?? ''

  nextTick(() => {
    if (sel && caret) {
      sel.removeAllRanges()

      const range = setCursorPosition(event.target as Node, document.createRange(), {
        pos: caret.pos,
        done: false,
      })

      range.collapse(true)
      sel.addRange(range)
    }
  })
}

let labels: Record<string, string> | undefined

const { data: machineClass, loading } = useResourceWatch<MachineClassSpec>(() => ({
  skip: !machineClassEditId,
  resource: {
    namespace: DefaultNamespace,
    type: MachineClassType,
    id: machineClassEditId!,
  },
  runtime: Runtime.Omni,
}))

const notFound = computed(() => !!machineClassEditId && !machineClass.value)

watch(machineClass, () => {
  if (!machineClassEditId) return

  machineClassName.value ||= machineClassEditId

  machineClassMode.value = machineClass.value?.spec?.auto_provision
    ? MachineClassMode.AutoProvision
    : MachineClassMode.Manual
  infraProvider.value = machineClass.value?.spec?.auto_provision?.provider_id
  resourceVersion = machineClass.value?.metadata.version
  labels = machineClass.value?.metadata.labels

  kernelArguments.value = machineClass.value?.spec.auto_provision?.kernel_args?.join(' ') ?? ''

  const labelsMeta = machineClass.value?.spec.auto_provision?.meta_values?.find(
    (item) => item.key === LabelsMeta,
  )
  if (labelsMeta?.value) {
    initialLabels.value = {}

    const { machineLabels: l } = load(labelsMeta.value) as { machineLabels: Record<string, string> }

    for (const key in l) {
      initialLabels.value[key] = {
        value: l[key],
        canRemove: true,
      }
    }
  }

  if (
    machineClass.value?.spec.auto_provision?.provider_id &&
    machineClass.value.spec.auto_provision.provider_data
  ) {
    providerConfigs.value[machineClass.value.spec.auto_provision.provider_id] = load(
      machineClass.value.spec.auto_provision.provider_data,
    ) as Record<string, unknown>
  }

  const matchLabels = machineClass.value?.spec?.match_labels
  if (!matchLabels) {
    return
  }

  conditions.value = matchLabels
})

const placeCaretAtEnd = (el: HTMLElement) => {
  const range = document.createRange()
  range.selectNodeContents(el)
  range.collapse(false)
  const sel = window.getSelection()
  sel?.removeAllRanges()
  sel?.addRange(range)
}

const conditionElements = useTemplateRef('conditionElements')

const updateFocus = () => {
  nextTick(() => {
    const node = conditionElements.value?.[conditions.value.length - 1]
    if (!node) {
      return
    }

    node?.focus()
    placeCaretAtEnd(node)
  })
}

const addCondition = () => {
  conditions.value.push('')
  updateFocus()
}

const deleteCondition = (i: number) => {
  if (conditions.value.length === 1) {
    conditions.value[0] = ''

    return
  }

  conditions.value.splice(i, 1)
}

const handleBackspace = (event: KeyboardEvent, i: number) => {
  if (conditions.value[i] !== '' || conditions.value.length < 2) {
    return
  }

  event.preventDefault()
  conditions.value.splice(i, 1)
  updateFocus()
}

const copyLabel = (label: { key: string; value: string }) => {
  const value = sanitizeLabelValue(label.value)
  const block = `${label.key}${label.value ? ' = ' + value : ''}`

  if (lastFocused.value >= conditions.value.length) {
    lastFocused.value = conditions.value.length - 1
  }

  if (conditions.value[lastFocused.value].trim() === '') {
    conditions.value[lastFocused.value] = block

    return
  }

  conditions.value[lastFocused.value] += ', ' + block
}

const nonEmptyConditions = computed(() => {
  return conditions.value.filter((value) => value.trim())
})

const {
  data: machines,
  loading: machinesLoading,
  err: machinesErr,
} = useResourceWatch<MachineStatusSpec>(() => ({
  skip: machineClassMode.value !== MachineClassMode.Manual || !canReadMachines.value,
  resource: {
    namespace: DefaultNamespace,
    type: MachineStatusType,
  },
  selectors: nonEmptyConditions.value.map((c) => c + `,!${LabelNoManualAllocation}`),
  selectUsingOR: true,
  runtime: Runtime.Omni,
}))

const canSubmit = computed(() => {
  if (!machineClassName.value) {
    return false
  }

  switch (machineClassMode.value) {
    case MachineClassMode.Manual:
      return nonEmptyConditions.value.length !== 0
    case MachineClassMode.AutoProvision:
      return infraProvider.value !== undefined
    default:
      return false
  }
})

const submitDisabled = computed(() => !canManageMachineConfigPatches.value || !canSubmit.value)

const submit = async () => {
  const machineClass: Resource<MachineClassSpec> = {
    metadata: {
      id: machineClassName.value,
      namespace: DefaultNamespace,
      type: MachineClassType,
      version: resourceVersion,
      labels,
    },
    spec: {
      match_labels: nonEmptyConditions.value,
    },
  }

  if (machineClassMode.value === MachineClassMode.AutoProvision && infraProvider.value) {
    machineClass.spec.auto_provision = {
      provider_id: infraProvider.value,
      grpc_tunnel: grpcTunnelMode.value,
    }

    if (kernelArguments.value.length > 0) {
      machineClass.spec.auto_provision.kernel_args = kernelArguments.value.split(' ')
    }

    if (Object.keys(initialLabels.value).length > 0) {
      const l: Record<string, string> = {}
      for (const k in initialLabels.value) {
        l[k] = initialLabels.value[k].value
      }

      machineClass.spec.auto_provision.meta_values = [
        {
          key: LabelsMeta,
          value: dump({
            machineLabels: l,
          }),
        },
      ]
    }

    const providerConfig = providerConfigs.value[infraProvider.value]

    if (providerConfig) {
      machineClass.spec.auto_provision.provider_data = dump(providerConfig)
    }
  }

  try {
    if (machineClassEditId) {
      await ResourceService.Update(machineClass, resourceVersion, withRuntime(Runtime.Omni))
    } else {
      await ResourceService.Create(machineClass, withRuntime(Runtime.Omni))
    }
  } catch (e) {
    showError('Failed to Create Machine Class', e.message)

    return
  }

  router.push({
    name: 'MachineClasses',
  })
}
</script>

<template>
  <PageContainer disable-padding class="flex h-full flex-col overflow-hidden">
    <div class="grow overflow-auto p-base">
      <PageHeader
        :title="`${machineClassEditId ? 'Edit' : 'Create'} Machine Class`"
        :subtitle="machineClassEditId ? `name: ${machineClassEditId}` : ''"
      />

      <TSpinner v-if="loading" class="mx-auto size-6" />

      <TAlert v-else-if="notFound" title="Not Found" type="error">
        The
        <code>MachineClass</code>
        {{ machineClassEditId }} does not exist
      </TAlert>

      <template v-else>
        <div class="flex flex-col gap-tight">
          <TInput
            v-if="!machineClassEditId"
            v-model.trim="machineClassName"
            title="Machine Class Name"
          />
          <div v-if="infraProviders.length > 0" class="flex items-center gap-tight text-xs">
            <span>Machine Class Type:</span>
            <TButtonGroup v-model="machineClassMode" :options="machineClassModeOptions" />
          </div>
          <template v-if="machineClassMode === MachineClassMode.Manual">
            <div class="text-content-default">Conditions</div>
            <div class="flex flex-wrap items-center gap-tight">
              <template v-for="(_, i) in conditions" :key="i">
                <div
                  class="flex gap-px rounded-md border border-transparent transition-colors focus-within:border-border-accent"
                >
                  <div
                    class="flex cursor-pointer items-center rounded-l-md bg-surface-raised px-tight transition-colors hover:bg-surface-inert hover:text-content-emphasis"
                    @click="deleteCondition(i)"
                  >
                    <TIcon icon="delete" class="h-4 w-4" />
                  </div>
                  <span
                    ref="conditionElements"
                    role="textbox"
                    style="min-width: 28px"
                    spellcheck="false"
                    class="rounded-r-md bg-surface-raised px-tight py-micro font-mono text-sm whitespace-pre text-content-emphasis"
                    contenteditable
                    @focus="lastFocused = i"
                    @keyup="(event) => updateContent(i, event)"
                    @keydown.enter.prevent="addCondition"
                    @keydown.backspace="(event) => handleBackspace(event, i)"
                  >
                    {{ conditions[i] }}
                  </span>
                </div>
                <div v-if="i !== conditions.length - 1">OR</div>
              </template>
              <IconButton icon="plus" @click="addCondition" />
            </div>
            <div class="flex flex-col gap-micro text-xs">
              <p>
                Click or type a node label to match nodes with those labels. Multiple labels in the
                same condition, joined by
                <code>,</code>
                will only match nodes that match all labels. i.e. Logical
                <code>AND</code>
                operator.
              </p>
              <p>
                Separate conditions are matched using
                <code>OR</code>
                .
              </p>
              <p>
                Allowed operators are
                <code>&gt;</code>
                ,
                <code>&gt;=</code>
                ,
                <code>&lt;</code>
                ,
                <code>&lt;=</code>
                ,
                <code>=</code>
                ,
                <code>==</code>
                ,
                <code>!=</code>
                ,
                <code>in</code>
                ,
                <code>notin</code>
                . e.g.
                <code>omni.sidero.dev/cluster in (talos,talos-default)</code>
              </p>
              <p>
                Excluding a label can be done by prepending
                <code>!</code>
                to the label key, example:
                <code>!omni.sidero.dev/available</code>
                .
              </p>
            </div>
          </template>
          <template v-else>
            <ProviderConfig v-model:infra-provider="infraProvider" />
          </template>
        </div>

        <div class="flex flex-1 flex-col gap-tight">
          <div v-if="machineClassMode === MachineClassMode.Manual">
            <div class="text-content-default">Matches</div>

            <div v-if="machinesLoading" class="flex size-full items-center justify-center">
              <TSpinner class="size-6" />
            </div>

            <TAlert v-else-if="machinesErr" title="Failed to Fetch Data" type="error">
              {{ machinesErr }}
            </TAlert>

            <TAlert v-else-if="!machines.length" type="info" title="No Records">
              No entries of the requested resource type are found on the server.
            </TAlert>

            <MachineMatchItem
              v-for="item in machines"
              :key="item.metadata.id"
              :machine="item"
              @filter-labels="copyLabel"
            />
          </div>
          <template v-else>
            <MachineTemplate
              v-if="infraProvider"
              :key="infraProvider"
              v-model:kernel-arguments="kernelArguments"
              v-model:grpc-tunnel="grpcTunnelMode"
              v-model:initial-labels="initialLabels"
              :infra-provider="infraProvider"
              :provider-config="providerConfigs[infraProvider] || {}"
              @update:provider-config="
                (value) => {
                  providerConfigs[infraProvider!] = value
                }
              "
            />
          </template>
        </div>
      </template>
    </div>

    <div
      class="flex h-16 items-center justify-end gap-tight border-t border-border-strong bg-surface-chrome px-section py-base text-xs"
    >
      <Tooltip
        :disabled="!submitDisabled"
        :description="
          !canManageMachineConfigPatches
            ? 'You do not have permission to manage machine classes.'
            : !machineClassName
              ? 'Enter a machine class name.'
              : machineClassMode === MachineClassMode.Manual
                ? 'Add at least one match label.'
                : 'Select an infrastructure provider.'
        "
      >
        <TButton variant="highlighted" :disabled="submitDisabled" @click="submit">
          {{ machineClassEditId ? 'Update Machine Class' : 'Create Machine Class' }}
        </TButton>
      </Tooltip>
    </div>
  </PageContainer>
</template>

<style scoped>
@reference "../../index.css";

code {
  @apply rounded bg-surface-inert px-micro py-0.5 font-mono text-content-default;
}
</style>
