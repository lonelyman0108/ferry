<script setup lang="ts">
import { AlertTriangleIcon, CheckCircle2Icon, LoaderCircleIcon, PlugZapIcon } from '@lucide/vue'
import { computed, reactive, ref, watch } from 'vue'
import { toast } from 'vue-sonner'

import { api, errorText } from '@/api'
import ChoiceCards from '@/components/ChoiceCards.vue'
import FormDialog from '@/components/FormDialog.vue'
import FormField from '@/components/FormField.vue'
import FormSection from '@/components/FormSection.vue'
import KeyValueEditor from '@/components/KeyValueEditor.vue'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { NativeSelect, NativeSelectOption } from '@/components/ui/native-select'
import { Textarea } from '@/components/ui/textarea'
import { urlProblem, useFormCheck } from '@/lib/form'
import { icons } from '@/lib/icons'
import { cn } from '@/lib/utils'
import type { DestConfig, Destination } from '@/types'

const props = withDefaults(
  defineProps<{
    open: boolean
    destination?: Destination | null
    silentToast?: boolean
  }>(),
  {
    destination: null,
    silentToast: false,
  },
)

const emit = defineEmits<{
  'update:open': [value: boolean]
  saved: [dest: Destination]
}>()

const openModel = computed({
  get: () => props.open,
  set: (v: boolean) => emit('update:open', v),
})

const busy = ref(false)
const testing = ref(false)
const testResult = ref<{ ok: boolean; message: string } | null>(null)

// 模板语法与 Vue 插值冲突，示例放在脚本中输出。
const bodyExample = '{{index .VarMap "JD_COOKIE"}}'
const kindOptions = [
  {
    value: 'qinglong' as const,
    label: '青龙',
    description: '通过 OpenAPI 写入环境变量',
    brand: 'qinglong',
  },
  {
    value: 'webhook' as const,
    label: 'Webhook',
    description: 'HTTP 请求，可选 HMAC 签名',
    icon: icons.webhook,
  },
]

const form = reactive({
  id: 0,
  name: '',
  kind: 'qinglong' as Destination['kind'],
  enabled: true,
  config: {} as DestConfig,
  secrets: {} as Record<string, boolean>,
})

const formCheck = useFormCheck(() => {
  const c = form.config
  const q = form.kind === 'qinglong'
  return {
    name: !form.name.trim() && '请填写名称',
    base_url: q && urlProblem(c.base_url),
    client_id: q && !c.client_id?.trim() && '请填写 Client ID',
    // 编辑时密钥不回显，留空沿用旧值。
    client_secret: q && !c.client_secret && !form.secrets.client_secret && '请填写 Client Secret',
    url: !q && urlProblem(c.url, 'URL'),
  }
})

function buildConfig(): DestConfig {
  const c = form.config
  return form.kind === 'qinglong'
    ? {
        base_url: c.base_url,
        client_id: c.client_id,
        client_secret: c.client_secret || undefined,
      }
    : {
        url: c.url,
        method: c.method,
        headers: c.headers,
        body: c.body || undefined,
        secret: c.secret || undefined,
      }
}

watch(
  () => props.open,
  (opened) => {
    if (!opened) return
    formCheck.reset()
    testResult.value = null
    const d = props.destination
    if (d) {
      Object.assign(form, {
        id: d.id,
        name: d.name,
        kind: d.kind,
        enabled: d.enabled,
        config: { ...d.config, headers: d.config.headers ? { ...d.config.headers } : undefined },
        secrets: { ...d.secrets_set },
      })
    } else {
      Object.assign(form, {
        id: 0,
        name: '',
        kind: 'qinglong',
        enabled: true,
        config: { method: 'POST' },
        secrets: {},
      })
    }
  },
  { immediate: true },
)

watch(
  () => [form.kind, form.config],
  () => {
    testResult.value = null
  },
  { deep: true },
)

async function testDraft() {
  testing.value = true
  testResult.value = null
  try {
    const payload = {
      ...(form.id ? { id: form.id } : {}),
      name: form.name.trim() || undefined,
      kind: form.kind,
      config: buildConfig(),
    }
    const { data } = await api.post<{ ok: boolean; error?: string }>('/destinations/test', payload)
    if (data.ok) {
      testResult.value = { ok: true, message: '连接正常' }
    } else {
      testResult.value = { ok: false, message: `连接失败：${data.error || '请检查地址与密钥'}` }
    }
  } catch (e) {
    testResult.value = { ok: false, message: errorText(e) }
  } finally {
    testing.value = false
  }
}

async function submit() {
  if (!formCheck.ok()) return
  busy.value = true
  try {
    const body = {
      name: form.name,
      kind: form.kind,
      enabled: form.enabled,
      config: buildConfig(),
    }
    const { data } = form.id
      ? await api.put<Destination>(`/destinations/${form.id}`, body)
      : await api.post<Destination>('/destinations', body)
    if (!props.silentToast) toast.success('已保存')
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
    :title="form.id ? '编辑目的地' : '新建目的地'"
    :description="form.id ? form.name : '登录态更新后的推送目标'"
    :brand="form.kind === 'qinglong' ? 'qinglong' : undefined"
    :icon="icons.webhook"
    :busy="busy"
    @submit="submit"
  >
    <FormSection title="基本" :cols="1">
      <FormField label="类型" :hint="form.id ? '创建后不可修改' : ''">
        <ChoiceCards
          v-model="form.kind"
          :options="kindOptions"
          :disabled="!!form.id"
          label="类型"
        />
      </FormField>
      <FormField label="名称" for="d-name" :error="formCheck.errors.name">
        <Input id="d-name" v-model="form.name" placeholder="如 青龙-家庭" />
      </FormField>
    </FormSection>

    <FormSection
      v-if="form.kind === 'qinglong'"
      title="连接"
      description="在青龙的“应用设置”中创建应用，授权范围选择“环境变量”"
    >
      <FormField label="地址" for="d-base" full :error="formCheck.errors.base_url">
        <Input
          id="d-base"
          v-model="form.config.base_url"
          class="font-mono"
          placeholder="http://host:5700"
        />
      </FormField>
      <FormField label="Client ID" for="d-cid" :error="formCheck.errors.client_id">
        <Input id="d-cid" v-model="form.config.client_id" class="font-mono" />
      </FormField>
      <FormField label="Client Secret" for="d-csecret" :error="formCheck.errors.client_secret">
        <Input
          id="d-csecret"
          v-model="form.config.client_secret"
          type="password"
          autocomplete="new-password"
          :placeholder="form.secrets.client_secret ? '已设置，留空不修改' : ''"
        />
      </FormField>
    </FormSection>

    <template v-else>
      <FormSection title="请求">
        <div class="grid gap-4 sm:col-span-2 sm:grid-cols-[7rem_1fr]">
          <FormField label="方法" for="d-method">
            <NativeSelect id="d-method" v-model="form.config.method" class="w-full">
              <NativeSelectOption v-for="m in ['POST', 'PUT', 'PATCH']" :key="m" :value="m">{{
                m
              }}</NativeSelectOption>
            </NativeSelect>
          </FormField>
          <FormField label="URL" for="d-url" :error="formCheck.errors.url">
            <Input
              id="d-url"
              v-model="form.config.url"
              class="font-mono"
              placeholder="https://host/path"
            />
          </FormField>
        </div>
        <FormField label="请求头" optional full>
          <KeyValueEditor v-model="form.config.headers" />
        </FormField>
        <FormField label="请求体模板" for="d-body" optional full>
          <Textarea id="d-body" v-model="form.config.body" rows="4" class="font-mono" />
          <template #hint>
            Go 模板；留空时发送默认 JSON（source、identity、vars）。变量引用示例：<code
              class="font-mono"
              >{{ bodyExample }}</code
            >
          </template>
        </FormField>
      </FormSection>
      <FormSection title="签名" :cols="1">
        <FormField
          label="HMAC 密钥"
          for="d-secret"
          optional
          hint="设置后请求头携带 X-Ferry-Signature（HMAC-SHA256）"
        >
          <Input
            id="d-secret"
            v-model="form.config.secret"
            type="password"
            autocomplete="new-password"
            :placeholder="form.secrets.secret ? '已设置，留空不修改' : ''"
          />
        </FormField>
      </FormSection>
    </template>

    <div
      v-if="testResult"
      :class="
        cn(
          'flex items-start gap-2 rounded-lg border px-3 py-2.5 text-xs',
          testResult.ok
            ? 'border-success/40 bg-success/5 text-foreground'
            : 'border-destructive/40 bg-destructive/5 text-destructive',
        )
      "
    >
      <CheckCircle2Icon v-if="testResult.ok" class="text-success mt-0.5 size-4 shrink-0" />
      <AlertTriangleIcon v-else class="text-destructive mt-0.5 size-4 shrink-0" />
      <span class="min-w-0 flex-1 break-words">{{ testResult.message }}</span>
    </div>

    <template #footer-start>
      <Button type="button" variant="outline" :disabled="busy || testing" @click="testDraft">
        <LoaderCircleIcon v-if="testing" class="animate-spin" />
        <PlugZapIcon v-else />
        测试连接
      </Button>
    </template>
  </FormDialog>
</template>
