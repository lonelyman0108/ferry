<script setup lang="ts">
import {
  CircleCheckIcon,
  CircleXIcon,
  LoaderCircleIcon,
  PlayIcon,
  RadarIcon,
  TriangleAlertIcon,
} from '@lucide/vue'
import { computed } from 'vue'

import FormField from '@/components/FormField.vue'
import IconTile from '@/components/IconTile.vue'
import KeyValueEditor from '@/components/KeyValueEditor.vue'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { NativeSelect, NativeSelectOption } from '@/components/ui/native-select'
import { Switch } from '@/components/ui/switch'
import { Textarea } from '@/components/ui/textarea'
import type { MatcherDoc, ProbeSpec, TryResult } from '@/types'

const probe = defineModel<ProbeSpec>({ required: true })
const probeOn = defineModel<boolean>('probeOn', { required: true })
const probeIntervalHours = defineModel<number>('probeIntervalHours', { default: 0 })

const props = defineProps<{
  matchers: MatcherDoc[]
  errors: Record<string, string>
  hasSample: boolean
  probing: boolean
  probeResult: TryResult['probe'] | null
}>()

const emit = defineEmits<{
  runProbe: []
}>()

const probeMethods = ['GET', 'POST', 'PUT', 'PATCH', 'DELETE', 'HEAD']

const examples = {
  ref: '{{.字段名}}',
  header: 'Bearer {{.token}}',
}

const expectPresets = [
  { label: '状态码 200', value: 'status == 200' },
  { label: '状态码 200 且 code 为 0', value: 'status == 200 && json.code == 0' },
]

const baseIntervals = [
  { value: 0, label: '仅回传与手动检测' },
  { value: 12, label: '每 12 小时' },
  { value: 24, label: '每 24 小时' },
  { value: 72, label: '每 72 小时' },
]

const intervalStr = computed({
  get: () => String(probeIntervalHours.value || 0),
  set: (v: string) => {
    probeIntervalHours.value = Number(v) || 0
  },
})

const intervalOptions = computed(() => {
  const cur = Number(probeIntervalHours.value) || 0
  if (cur > 0 && !baseIntervals.some((o) => o.value === cur)) {
    return [...baseIntervals, { value: cur, label: `每 ${cur} 小时` }]
  }
  return baseIntervals
})

function hostMatches(pattern: string, host: string): boolean {
  const p = pattern.trim().toLowerCase()
  const h = host.trim().toLowerCase()
  if (!p || !h) return false
  if (p.startsWith('*.')) {
    const suffix = p.slice(1)
    return h.endsWith(suffix) && h.length > suffix.length
  }
  return p === h
}

const hostWarning = computed(() => {
  if (!probeOn.value) return ''
  const raw = probe.value.url.trim()
  if (!raw) return ''
  const schemeMatch = raw.match(/^https?:\/\/([^/?#]+)/i)
  if (!schemeMatch) return ''
  const authority = schemeMatch[1]
  if (authority.includes('{{')) {
    return '检测地址的域名部分不支持使用模板变量，以免展开后超出匹配域名范围。'
  }
  const hostname = authority.replace(/:\d+$/, '').toLowerCase()
  const configuredHosts = props.matchers.map((m) => m.host.trim()).filter(Boolean)
  if (!configuredHosts.length) return ''
  if (!configuredHosts.some((pattern) => hostMatches(pattern, hostname))) {
    return `检测域名「${hostname}」不在匹配规则声明的域名范围（${configuredHosts.join('、')}）内，保存与安全校验将拦截。`
  }
  return ''
})
</script>

<template>
  <section class="grid gap-4">
    <div class="flex items-start gap-3 rounded-xl border p-4">
      <IconTile :icon="RadarIcon" :tone="probeOn ? 'success' : 'neutral'" size="sm" />
      <div class="mr-auto grid gap-0.5">
        <span class="text-sm font-semibold">有效性检测</span>
        <span class="text-muted-foreground text-xs"
          >使用新值请求校验接口，判定通过后生效，用于过滤已失效的登录态</span
        >
      </div>
      <Label class="shrink-0 font-normal"><Switch v-model="probeOn" /> 启用检测</Label>
    </div>

    <template v-if="probeOn">
      <div class="grid gap-4 sm:grid-cols-[8rem_1fr]">
        <FormField label="请求方法" for="p-method" :error="errors['probe.method']">
          <NativeSelect id="p-method" v-model="probe.method" class="w-full">
            <NativeSelectOption v-for="x in probeMethods" :key="x" :value="x">{{
              x
            }}</NativeSelectOption>
          </NativeSelect>
        </FormField>
        <FormField
          label="检测地址"
          for="p-url"
          :error="errors['probe.url']"
          hint="域名须在匹配规则声明的域名范围内，不支持在域名部分使用模板变量，且禁止跨站重定向"
        >
          <Input
            id="p-url"
            v-model="probe.url"
            class="font-mono"
            placeholder="https://api.example.com/user/info"
          />
        </FormField>
      </div>

      <Alert v-if="hostWarning" class="border-warning/40 bg-warning/5">
        <TriangleAlertIcon class="text-warning size-4" />
        <AlertDescription class="text-xs leading-relaxed">{{ hostWarning }}</AlertDescription>
      </Alert>

      <FormField id="p-headers" label="请求头" optional :error="errors['probe.headers']">
        <KeyValueEditor v-model="probe.headers" />
        <template #hint>
          检测地址、请求头、请求体支持字段引用
          <code class="font-mono">{{ examples.ref }}</code
          >，如
          <code class="font-mono">{{ examples.header }}</code>
        </template>
      </FormField>

      <FormField label="请求体" for="p-body" optional :error="errors['probe.body']">
        <Textarea id="p-body" v-model="probe.body" rows="3" class="font-mono" />
      </FormField>

      <FormField label="成功条件" for="p-expect" :error="errors['probe.expect']">
        <div class="flex flex-wrap gap-1">
          <Button
            v-for="p in expectPresets"
            :key="p.value"
            :variant="probe.expect === p.value ? 'secondary' : 'outline'"
            size="xs"
            @click="probe.expect = p.value"
            >{{ p.label }}</Button
          >
        </div>
        <Input id="p-expect" v-model="probe.expect" class="font-mono" />
        <template #hint>
          布尔表达式。变量：<code class="font-mono">status</code> 状态码、<code class="font-mono"
            >headers</code
          >
          响应头（小写键）、<code class="font-mono">body</code> 响应正文、<code class="font-mono"
            >json</code
          >
          解析后的 JSON
        </template>
      </FormField>

      <div class="grid gap-4 sm:grid-cols-[1fr_8rem]">
        <FormField
          label="身份表达式"
          for="p-identity"
          :error="errors['probe.identity']"
          optional
          hint="从响应中读取身份标识，如 json.data.userId"
        >
          <Input
            id="p-identity"
            v-model="probe.identity"
            class="font-mono"
            placeholder="json.data.userId"
          />
        </FormField>
        <FormField label="超时（秒）" for="p-timeout" :error="errors['probe.timeout']">
          <Input
            id="p-timeout"
            v-model.number="probe.timeout"
            type="number"
            min="0"
            max="30"
            placeholder="5"
          />
        </FormField>
      </div>

      <FormField
        label="定时检测"
        for="p-interval"
        :error="errors.probe_interval_hours"
        hint="可选低频复核已生效身份的登录态，判定失效时生成提醒与通知"
      >
        <NativeSelect id="p-interval" v-model="intervalStr" class="w-full sm:w-64">
          <NativeSelectOption v-for="o in intervalOptions" :key="o.value" :value="String(o.value)">
            {{ o.label }}
          </NativeSelectOption>
        </NativeSelect>
      </FormField>

      <div class="grid gap-2 rounded-xl border p-4">
        <div class="flex flex-wrap items-center gap-3">
          <Button variant="outline" :disabled="probing || !hasSample" @click="emit('runProbe')">
            <LoaderCircleIcon v-if="probing" class="animate-spin" /><PlayIcon v-else />
            使用样例测试
          </Button>
          <span v-if="!hasSample" class="text-muted-foreground text-xs">需填写样例请求</span>
          <span v-else class="text-muted-foreground text-xs">使用样例读取的值发起真实请求</span>
        </div>
        <div
          v-if="probeResult"
          class="flex items-start gap-2 text-sm"
          :class="probeResult.ok ? 'text-success' : 'text-destructive'"
        >
          <CircleCheckIcon v-if="probeResult.ok" class="mt-0.5 size-4 shrink-0" />
          <CircleXIcon v-else class="mt-0.5 size-4 shrink-0" />
          <span>
            <template v-if="probeResult.error">检测失败：{{ probeResult.error }}</template>
            <template v-else
              >{{ probeResult.ok ? '检测通过' : '检测未通过' }}（{{ probeResult.detail }}）<template
                v-if="probeResult.identity"
              >
                · 身份
                <span class="font-mono">{{ probeResult.identity }}</span></template
              ></template
            >
          </span>
        </div>
      </div>
    </template>
  </section>
</template>
