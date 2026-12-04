<script setup lang="ts">
import { ChevronDownIcon } from '@lucide/vue'
import { computed, reactive, ref, watch } from 'vue'
import { toast } from 'vue-sonner'

import { api, errorText } from '@/api'
import ChoiceCards from '@/components/ChoiceCards.vue'
import FormDialog from '@/components/FormDialog.vue'
import FormField from '@/components/FormField.vue'
import FormSection from '@/components/FormSection.vue'
import HintText from '@/components/HintText.vue'
import ToggleChips from '@/components/ToggleChips.vue'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { NativeSelect, NativeSelectOption } from '@/components/ui/native-select'
import { Switch } from '@/components/ui/switch'
import { useFormCheck } from '@/lib/form'
import { icons } from '@/lib/icons'
import {
  clients,
  supportsSealed,
  type Endpoint,
  type SourceSummary,
  type Subscription,
  type SubscriptionInput,
  type TransportMode,
} from '@/types'

const props = withDefaults(
  defineProps<{
    open: boolean
    subscription?: Subscription | null
    endpoints?: Endpoint[]
    sources?: SourceSummary[]
  }>(),
  {
    subscription: null,
    endpoints: undefined,
    sources: undefined,
  },
)

const emit = defineEmits<{
  'update:open': [value: boolean]
  saved: [sub: Subscription, created: boolean]
}>()

const openModel = computed({
  get: () => props.open,
  set: (v: boolean) => emit('update:open', v),
})

const localEndpoints = ref<Endpoint[]>([])
const localSources = ref<SourceSummary[]>([])
const endpointList = computed(() => props.endpoints ?? localEndpoints.value)
const sourceList = computed(() => props.sources ?? localSources.value)

const busy = ref(false)
const showAdvanced = ref(false)
const modeTouched = ref(false)
const isEdit = computed(() => !!props.subscription)

const endpointURL = (id: number | null) =>
  endpointList.value.find((e) => e.id === id)?.base_url ?? ''
const isHTTP = (id: number | null) => /^http:\/\//i.test(endpointURL(id))
const isHTTPS = (id: number | null) => /^https:\/\//i.test(endpointURL(id))

function defaultModeFor(client: string, endpointId: number): TransportMode {
  if (!supportsSealed(client)) return 'plain'
  if (isHTTPS(endpointId)) return 'plain'
  if (isHTTP(endpointId)) return 'sealed'
  return 'sealed'
}

const form = reactive<SubscriptionInput>({
  name: '',
  client: 'surge',
  endpoint_id: 0,
  fallback_id: 0,
  all_sources: true,
  source_keys: [],
  transport_mode: 'sealed',
  script_url: '',
})

const noEndpoints = '暂无访问地址，请在“设置 → 访问地址”中添加'
const formCheck = useFormCheck(() => ({
  name: !form.name.trim() && '请填写名称',
  endpoint_id: !form.endpoint_id && (endpointList.value.length ? '请选择主地址' : noEndpoints),
  sources:
    !form.all_sources &&
    !form.source_keys.length &&
    (sourceList.value.length
      ? '请至少选择一个来源，或开启“包含全部来源”'
      : '暂无来源，可开启“包含全部来源”'),
}))

async function loadMetaIfNeeded() {
  const tasks: Promise<void>[] = []
  if (props.endpoints === undefined) {
    tasks.push(
      api.get<Endpoint[]>('/endpoints').then((r) => {
        localEndpoints.value = r.data
      }),
    )
  }
  if (props.sources === undefined) {
    tasks.push(
      api.get<SourceSummary[]>('/sources').then((r) => {
        localSources.value = r.data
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

function initForm() {
  formCheck.reset()
  modeTouched.value = false
  const s = props.subscription
  if (s) {
    Object.assign(form, {
      name: s.name,
      client: s.client,
      endpoint_id: s.endpoint_id,
      fallback_id: s.fallback_id ?? 0,
      all_sources: s.all_sources,
      source_keys: [...s.source_keys],
      transport_mode: s.transport.mode,
      script_url: s.script_url,
    })
    showAdvanced.value = !!(s.fallback_id || s.script_url.trim())
  } else {
    const firstEndpoint = endpointList.value[0]?.id ?? 0
    Object.assign(form, {
      name: '',
      client: 'surge',
      endpoint_id: firstEndpoint,
      fallback_id: 0,
      all_sources: true,
      source_keys: [],
      transport_mode: defaultModeFor('surge', firstEndpoint),
      script_url: '',
    })
    showAdvanced.value = false
  }
}

watch(
  () => props.open,
  async (opened) => {
    if (!opened) return
    initForm()
    await loadMetaIfNeeded()
    if (props.open && !isEdit.value && !form.endpoint_id && endpointList.value.length) {
      form.endpoint_id = endpointList.value[0]!.id
      if (!modeTouched.value) {
        form.transport_mode = defaultModeFor(form.client, form.endpoint_id)
      }
    }
  },
  { immediate: true },
)

// 主地址变更时：若备用地址与主地址相同则清空；新建模式且未手动切换加密开关时按协议自动调整默认传输方式。
watch(
  () => form.endpoint_id,
  (id) => {
    if (form.fallback_id && form.fallback_id === id) {
      form.fallback_id = 0
    }
    if (!isEdit.value && !modeTouched.value && supportsSealed(form.client)) {
      if (isHTTPS(id)) form.transport_mode = 'plain'
      else if (isHTTP(id)) form.transport_mode = 'sealed'
    }
  },
)

// Quantumult X 不支持模块参数加密，选中时强制为明文；切回支持加密的客户端时按当前地址恢复默认方式。
watch(
  () => form.client,
  (c) => {
    if (!supportsSealed(c)) {
      form.transport_mode = 'plain'
    } else if (!isEdit.value && !modeTouched.value) {
      form.transport_mode = defaultModeFor(c, form.endpoint_id)
    }
  },
)

const sealedSwitch = computed({
  get: () => form.transport_mode === 'sealed',
  set: (v: boolean) => {
    modeTouched.value = true
    form.transport_mode = v ? 'sealed' : 'plain'
  },
})

const scriptAtRisk = computed(() => isHTTP(form.endpoint_id) && !form.script_url.trim())
const clientOptions = clients.map((c) => ({ ...c, brand: c.value }))
const fallbackOptions = computed(() => endpointList.value.filter((e) => e.id !== form.endpoint_id))
const changedMode = computed(
  () => !!props.subscription && props.subscription.transport.mode !== form.transport_mode,
)
const hasAdvancedValues = computed(() => !!(form.fallback_id || form.script_url.trim()))

async function submit() {
  if (!formCheck.ok()) return
  busy.value = true
  try {
    const body = {
      ...form,
      fallback_id: form.fallback_id || null,
      source_keys: form.all_sources ? [] : form.source_keys,
    }
    if (props.subscription) {
      const { data } = await api.put<Subscription>(`/subscriptions/${props.subscription.id}`, body)
      toast.success('已保存')
      emit('saved', data, false)
    } else {
      const { data } = await api.post<Subscription>('/subscriptions', body)
      emit('saved', data, true)
    }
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
    :title="isEdit ? '编辑订阅' : '新建订阅'"
    :description="isEdit ? form.name : '每台设备上的每个代理客户端对应一份订阅，令牌相互独立'"
    :brand="form.client"
    :icon="icons.subscription"
    size="lg"
    :busy="busy"
    @submit="submit"
  >
    <FormSection title="基本" :cols="1">
      <FormField label="名称" for="sub-name" :error="formCheck.errors.name">
        <Input id="sub-name" v-model="form.name" placeholder="设备 · 客户端，如 iPhone · Surge" />
      </FormField>
      <FormField label="客户端">
        <ChoiceCards v-model="form.client" :options="clientOptions" :cols="3" label="客户端" />
      </FormField>
    </FormSection>

    <FormSection title="访问地址" description="设备拉取读取规则、回传登录态所用的地址" :cols="1">
      <FormField
        label="主地址"
        for="sub-endpoint"
        :hint="endpointList.length ? '' : noEndpoints"
        :error="formCheck.errors.endpoint_id"
      >
        <NativeSelect id="sub-endpoint" v-model.number="form.endpoint_id" class="w-full">
          <NativeSelectOption v-for="e in endpointList" :key="e.id" :value="e.id">{{
            e.name
          }}</NativeSelectOption>
        </NativeSelect>
      </FormField>

      <div class="rounded-lg border">
        <button
          type="button"
          class="hover:bg-muted/40 flex w-full items-center justify-between gap-2 px-3.5 py-2.5 text-left text-sm transition"
          :aria-expanded="showAdvanced"
          @click="showAdvanced = !showAdvanced"
        >
          <span class="flex items-center gap-2 font-medium">
            <ChevronDownIcon
              class="text-muted-foreground size-4 transition-transform"
              :class="showAdvanced ? 'rotate-0' : '-rotate-90'"
            />
            高级选项
          </span>
          <span class="text-muted-foreground text-xs">
            {{ hasAdvancedValues ? '已配置' : '备用地址、自定义脚本地址' }}
          </span>
        </button>
        <div v-show="showAdvanced" class="grid gap-4 border-t p-3.5 sm:grid-cols-2">
          <FormField label="备用地址" for="sub-fallback" optional full>
            <NativeSelect id="sub-fallback" v-model.number="form.fallback_id" class="w-full">
              <NativeSelectOption :value="0">无</NativeSelectOption>
              <NativeSelectOption v-for="e in fallbackOptions" :key="e.id" :value="e.id">{{
                e.name
              }}</NativeSelectOption>
            </NativeSelect>
          </FormField>
          <FormField
            label="自定义脚本地址"
            for="sub-script"
            optional
            full
            :hint="scriptAtRisk ? '' : '留空时使用主地址下的 /script/ferry.js'"
          >
            <Input
              id="sub-script"
              v-model="form.script_url"
              placeholder="https://…/ferry.js"
              class="font-mono"
            />
            <HintText v-if="scriptAtRisk" tone="warning">
              主地址使用 http，脚本在传输过程中可能被篡改；建议填写 https 地址（与 Ferry 版本一致的
              ferry.js）。
            </HintText>
          </FormField>
        </div>
      </div>
    </FormSection>

    <FormSection
      title="传输加密"
      :description="form.transport_mode === 'sealed' ? '已开启' : '未开启'"
      :cols="1"
    >
      <Label class="font-normal"
        ><Switch v-model="sealedSwitch" :disabled="!supportsSealed(form.client)" />
        加密回传内容（访问地址为 http 时，内容也无法被读取或篡改）</Label
      >
      <HintText
        v-if="!supportsSealed(form.client)"
        :tone="isHTTP(form.endpoint_id) ? 'warning' : 'info'"
      >
        Quantumult X 不支持模块参数，无法配置传输密钥，仅支持明文传输；建议使用 https 访问地址。
      </HintText>
      <HintText v-else-if="form.transport_mode === 'sealed'">
        保存后将打开安装引导，按步骤将传输密钥填入客户端的模块参数。
      </HintText>
      <HintText v-else-if="isHTTP(form.endpoint_id)" tone="warning">
        主地址使用 http，未加密时同一网络中的其他设备可读取回传的登录态。
      </HintText>
      <HintText v-if="isEdit && changedMode"> 切换传输方式后，需在客户端中重新安装订阅。 </HintText>
    </FormSection>

    <FormSection
      title="来源范围"
      :description="form.all_sources ? '全部来源' : `已选 ${form.source_keys.length} 个`"
      :cols="1"
    >
      <Label class="font-normal"
        ><Switch v-model="form.all_sources" /> 包含全部来源（含后续新增）</Label
      >
      <FormField
        v-if="!form.all_sources"
        :hint="sourceList.length ? '' : '暂无来源。开启“包含全部来源”后，新增的来源将自动纳入'"
        :error="formCheck.errors.sources"
      >
        <ToggleChips
          v-if="sourceList.length"
          v-model="form.source_keys"
          :options="sourceList.map((s) => ({ value: s.key, label: s.name }))"
          label="来源"
        />
      </FormField>
    </FormSection>
  </FormDialog>
</template>
