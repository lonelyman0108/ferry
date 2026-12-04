<script setup lang="ts">
import { ArrowRightIcon, MergeIcon, SplitIcon } from '@lucide/vue'
import { computed, nextTick, reactive, ref, watch } from 'vue'
import { toast } from 'vue-sonner'

import { api, errorText } from '@/api'
import ChoiceCards from '@/components/ChoiceCards.vue'
import FormDialog from '@/components/FormDialog.vue'
import FormField from '@/components/FormField.vue'
import FormSection from '@/components/FormSection.vue'
import { Input } from '@/components/ui/input'
import { NativeSelect, NativeSelectOption } from '@/components/ui/native-select'
import { useFormCheck } from '@/lib/form'
import { icons } from '@/lib/icons'
import type { Binding, Destination, SourceSummary, SourceView } from '@/types'

const props = withDefaults(
  defineProps<{
    open: boolean
    binding?: Binding | null
    presetSourceId?: number
    presetDestinationId?: number
    sources?: SourceSummary[]
    destinations?: Destination[]
  }>(),
  {
    binding: null,
    presetSourceId: 0,
    presetDestinationId: 0,
    sources: undefined,
    destinations: undefined,
  },
)

const emit = defineEmits<{
  'update:open': [value: boolean]
  saved: [binding: Binding]
}>()

const openModel = computed({
  get: () => props.open,
  set: (v: boolean) => emit('update:open', v),
})

const localSources = ref<SourceSummary[]>([])
const localDestinations = ref<Destination[]>([])
const sourceList = computed(() => props.sources ?? localSources.value)
const destList = computed(() => props.destinations ?? localDestinations.value)

const busy = ref(false)
const outputs = ref<string[]>([])
let outputReqSeq = 0

const modeOptions = [
  {
    value: 'per_identity' as const,
    label: '每个身份一条',
    description: '按身份分别写入，备注',
    code: 'ferry:<来源>:<身份>',
    icon: SplitIcon,
  },
  {
    value: 'joined' as const,
    label: '合并为一条',
    description: '多个身份以 & 连接，备注',
    code: 'ferry:<来源>',
    icon: MergeIcon,
  },
]

const form = reactive({
  id: 0,
  source_id: 0,
  destination_id: 0,
  mode: 'per_identity' as Binding['mode'],
  rename: {} as Record<string, string>,
  enabled: true,
})

const noSources = '暂无来源，请在“来源”页面新建'
const noDests = '暂无目的地，请在“推送”页面新建'
const formCheck = useFormCheck(() => ({
  source_id: !form.source_id && (sourceList.value.length ? '请选择来源' : noSources),
  destination_id: !form.destination_id && (destList.value.length ? '请选择目的地' : noDests),
}))

const sourceName = (id: number) => sourceList.value.find((s) => s.id === id)?.name ?? `#${id}`
const destName = (id: number) => destList.value.find((d) => d.id === id)?.name ?? `#${id}`

async function loadMetaIfNeeded() {
  const tasks: Promise<void>[] = []
  if (props.sources === undefined) {
    tasks.push(
      api.get<SourceSummary[]>('/sources').then((r) => {
        localSources.value = r.data
      }),
    )
  }
  if (props.destinations === undefined) {
    tasks.push(
      api.get<Destination[]>('/destinations').then((r) => {
        localDestinations.value = r.data
      }),
    )
  }
  if (!tasks.length) return
  try {
    await Promise.all(tasks)
  } catch (e) {
    toast.error(errorText(e))
  }
}

async function loadOutputs(sourceID: number) {
  const seq = ++outputReqSeq
  outputs.value = []
  if (!sourceID) return
  try {
    const { data } = await api.get<SourceView>(`/sources/${sourceID}`)
    if (seq === outputReqSeq) {
      outputs.value = (data.outputs ?? []).map((o) => o.name)
    }
  } catch (e) {
    if (seq === outputReqSeq) toast.error(errorText(e))
  }
}

watch(
  () => props.open,
  async (opened) => {
    if (!opened) return
    formCheck.reset()
    await loadMetaIfNeeded()
    if (!props.open) return
    const b = props.binding
    if (b) {
      Object.assign(form, {
        id: b.id,
        source_id: b.source_id,
        destination_id: b.destination_id,
        mode: b.mode,
        rename: { ...b.rename },
        enabled: b.enabled,
      })
      await loadOutputs(b.source_id)
    } else {
      Object.assign(form, {
        id: 0,
        source_id: props.presetSourceId || sourceList.value[0]?.id || 0,
        destination_id: props.presetDestinationId || destList.value[0]?.id || 0,
        mode: 'per_identity',
        rename: {},
        enabled: true,
      })
      await loadOutputs(form.source_id)
    }
  },
  { immediate: true },
)

// 父组件异步加载来源或目的地列表时，若新建弹窗已打开且尚未选中默认项，自动回填首项。
watch(sourceList, (list) => {
  if (!props.open || form.id || form.source_id || !list.length) return
  form.source_id = props.presetSourceId || list[0]?.id || 0
  if (form.source_id) void loadOutputs(form.source_id)
})

watch(destList, (list) => {
  if (!props.open || form.id || form.destination_id || !list.length) return
  form.destination_id = props.presetDestinationId || list[0]?.id || 0
})

// 切换来源后输出变量会变化，重命名映射随之清空；change 事件早于 v-model 更新，等待一拍后读取新值。
async function pickSource() {
  await nextTick()
  form.rename = {}
  await loadOutputs(form.source_id)
}

async function submit() {
  if (!formCheck.ok()) return
  busy.value = true
  try {
    const rename: Record<string, string> = {}
    for (const [k, v] of Object.entries(form.rename)) {
      if (v.trim()) rename[k] = v.trim()
    }
    const body = {
      source_id: form.source_id,
      destination_id: form.destination_id,
      mode: form.mode,
      rename,
      enabled: form.enabled,
    }
    const { data } = form.id
      ? await api.put<Binding>(`/bindings/${form.id}`, body)
      : await api.post<Binding>('/bindings', body)
    toast.success('已保存')
    emit('saved', data)
    emit('update:open', false)
  } catch (e) {
    toast.error(errorText(e))
  } finally {
    busy.value = false
  }
}
</script>

<template>
  <FormDialog
    v-model:open="openModel"
    v-model:enabled="form.enabled"
    :title="form.id ? '编辑推送规则' : '新建推送规则'"
    :description="
      form.id
        ? `${sourceName(form.source_id)} → ${destName(form.destination_id)}`
        : '将来源的输出变量推送至目的地'
    "
    :icon="icons.bindings"
    :busy="busy"
    @submit="submit"
  >
    <FormSection title="来源与目的地" :description="form.id ? '创建后不可修改' : ''">
      <FormField
        label="来源"
        for="b-source"
        :hint="sourceList.length ? '' : noSources"
        :error="formCheck.errors.source_id"
      >
        <NativeSelect
          id="b-source"
          v-model.number="form.source_id"
          :disabled="!!form.id"
          class="w-full"
          @change="pickSource"
        >
          <NativeSelectOption v-for="s in sourceList" :key="s.id" :value="s.id">{{
            s.name
          }}</NativeSelectOption>
        </NativeSelect>
      </FormField>
      <FormField
        label="目的地"
        for="b-dest"
        :hint="destList.length ? '' : noDests"
        :error="formCheck.errors.destination_id"
      >
        <NativeSelect
          id="b-dest"
          v-model.number="form.destination_id"
          :disabled="!!form.id"
          class="w-full"
        >
          <NativeSelectOption v-for="d in destList" :key="d.id" :value="d.id">{{
            d.name
          }}</NativeSelectOption>
        </NativeSelect>
      </FormField>
    </FormSection>

    <FormSection title="写入方式" :cols="1">
      <ChoiceCards v-model="form.mode" :options="modeOptions" label="写入方式" />
    </FormSection>

    <FormSection title="变量重命名" description="留空则沿用原变量名" :cols="1">
      <!-- 手机上原变量名在上、输入框在下，完整显示不截断 -->
      <div
        v-for="o in outputs"
        :key="o"
        class="grid grid-cols-1 items-center gap-1.5 sm:grid-cols-[1fr_auto_1fr] sm:gap-2"
      >
        <code
          class="bg-muted justify-self-start rounded px-2 py-1.5 font-mono text-xs break-all sm:justify-self-stretch sm:truncate sm:break-normal"
          :title="o"
          >{{ o }}</code
        >
        <ArrowRightIcon class="text-muted-foreground size-4 max-sm:hidden" />
        <Input
          v-model="form.rename[o]"
          :aria-label="`${o} 重命名为`"
          class="font-mono"
          :placeholder="o"
        />
      </div>
      <p v-if="!outputs.length" class="text-muted-foreground text-sm">该来源未定义输出变量</p>
    </FormSection>
  </FormDialog>
</template>
