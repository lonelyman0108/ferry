<script setup lang="ts">
import {
  ChevronDownIcon,
  ChevronRightIcon,
  CircleCheckIcon,
  CircleXIcon,
  EraserIcon,
  FlaskConicalIcon,
  LoaderCircleIcon,
  PlayIcon,
  PlusIcon,
  TerminalIcon,
  TriangleAlertIcon,
  XIcon,
} from '@lucide/vue'
import { computed, onBeforeUnmount, onMounted, reactive, ref, watch } from 'vue'
import { toast } from 'vue-sonner'

import { api, errorText } from '@/api'
import FormField from '@/components/FormField.vue'
import IconTile from '@/components/IconTile.vue'
import StatusBadge from '@/components/StatusBadge.vue'
import { Button } from '@/components/ui/button'
import { NativeSelect, NativeSelectOption } from '@/components/ui/native-select'
import { Textarea } from '@/components/ui/textarea'
import { expiryState, fmtTime } from '@/format'
import { formatHeaders, parseRequestText } from '@/lib/curl'
import type { SourceDoc, TryResult } from '@/types'

export interface TrySample {
  id: string
  name: string
  method: string
  url: string
  headers: string
  body: string
}

const props = defineProps<{
  sourceId?: string
  draftCore: SourceDoc
  matcherUids: string[]
  loaded: boolean
  probeOn: boolean
}>()

const emit = defineEmits<{
  'update:result': [value: TryResult | null]
  'update:matcherResults': [value: Record<string, { matched: boolean; reason?: string }>]
  'update:probeResult': [value: TryResult['probe'] | null]
  'update:probing': [value: boolean]
  'update:hasSample': [value: boolean]
}>()

const methods = ['GET', 'POST', 'PUT', 'PATCH', 'DELETE', 'HEAD', 'OPTIONS']
const maxSamples = 3

let sampleUid = 0
const newSample = (n: number): TrySample => ({
  id: `sample-${++sampleUid}`,
  name: `样例 ${n}`,
  method: 'GET',
  url: '',
  headers: '',
  body: '',
})

const samples = ref<TrySample[]>([newSample(1)])
const activeIdx = ref(0)
const active = computed(() => samples.value[activeIdx.value] ?? samples.value[0])
const hasContent = computed(
  () => !!(active.value && (active.value.url || active.value.headers || active.value.body)),
)
const hasSampleUrl = computed(() => !!active.value?.url.trim())

watch(hasSampleUrl, (v) => emit('update:hasSample', v), { immediate: true })

const trying = ref(false)
const tryError = ref('')
const result = ref<TryResult | null>(null)
const probing = ref(false)
const probeResult = ref<TryResult['probe'] | null>(null)
const tabStates = reactive<Record<string, 'matched' | 'unmatched' | 'idle'>>({})

let trySeq = 0
let tryTimer: ReturnType<typeof setTimeout> | undefined
let tryController: AbortController | null = null

const storageKey = (id = props.sourceId) => `ferry:samples:${id ?? 'new'}`

function loadSamples() {
  try {
    for (const k of Object.keys(localStorage)) {
      if (k.startsWith('ferry:sample')) localStorage.removeItem(k)
    }
    const raw = sessionStorage.getItem(storageKey())
    if (raw) {
      const arr = JSON.parse(raw) as TrySample[]
      if (Array.isArray(arr) && arr.length) {
        samples.value = arr.slice(0, maxSamples).map((s, i) => ({
          ...newSample(i + 1),
          ...s,
          id: s.id || `sample-${++sampleUid}`,
        }))
        return
      }
    }
    const legacy = sessionStorage.getItem(`ferry:sample:${props.sourceId ?? 'new'}`)
    if (legacy) {
      samples.value = [{ ...newSample(1), ...JSON.parse(legacy) }]
    }
  } catch {
    // 浏览器禁用存储时忽略
  }
}

function storeSamples(id = props.sourceId) {
  try {
    if (samples.value.some((s) => s.url.trim() || s.headers.trim() || s.body.trim())) {
      sessionStorage.setItem(storageKey(id), JSON.stringify(samples.value))
    } else {
      sessionStorage.removeItem(storageKey(id))
    }
  } catch {
    // 同上
  }
}

function parseHeaders(text: string): Record<string, string> {
  const out: Record<string, string> = {}
  for (const line of text.split('\n')) {
    const i = line.indexOf(':')
    if (i > 0) out[line.slice(0, i).trim()] = line.slice(i + 1).trim()
  }
  return out
}

function tryBody(withProbe: boolean) {
  const cur = active.value
  return {
    source: props.draftCore,
    method: cur.method,
    url: cur.url.trim(),
    headers: parseHeaders(cur.headers),
    body: cur.body,
    probe: withProbe,
  }
}

function resetTryState() {
  tryController?.abort()
  tryController = null
  clearTimeout(tryTimer)
  trying.value = false
  tryError.value = ''
  result.value = null
  probeResult.value = null
  emit('update:result', null)
  emit('update:matcherResults', {})
  emit('update:probeResult', null)
  if (active.value) tabStates[active.value.id] = 'idle'
}

function clearSample() {
  Object.assign(active.value, { method: 'GET', url: '', headers: '', body: '' })
  resetTryState()
  storeSamples()
}

function addSample() {
  if (samples.value.length >= maxSamples) return
  samples.value.push(newSample(samples.value.length + 1))
  activeIdx.value = samples.value.length - 1
}

function removeSample(idx: number) {
  if (samples.value.length <= 1) return
  const [rm] = samples.value.splice(idx, 1)
  delete tabStates[rm.id]
  activeIdx.value = Math.min(activeIdx.value, samples.value.length - 1)
  storeSamples()
}

async function runTry() {
  const cur = active.value
  if (!cur?.url.trim()) {
    resetTryState()
    return
  }
  tryController?.abort()
  const controller = new AbortController()
  tryController = controller
  const seq = ++trySeq
  const sentUids = [...props.matcherUids]
  const sid = cur.id
  trying.value = true
  try {
    const { data } = await api.post<TryResult>('/sources/try', tryBody(false), {
      signal: controller.signal,
    })
    if (controller.signal.aborted || seq !== trySeq) return
    result.value = data
    tryError.value = ''
    const byUid: Record<string, { matched: boolean; reason?: string }> = {}
    data.matchers.forEach((m, i) => {
      const uid = sentUids[i]
      if (uid) byUid[uid] = { matched: m.matched, reason: m.reason }
    })
    emit('update:result', data)
    emit('update:matcherResults', byUid)
    tabStates[sid] = data.matched.length ? 'matched' : 'unmatched'
  } catch (e) {
    if (controller.signal.aborted || seq !== trySeq) return
    tryError.value = errorText(e)
  } finally {
    if (seq === trySeq) trying.value = false
  }
}

async function runProbe() {
  if (!hasSampleUrl.value) return
  probing.value = true
  emit('update:probing', true)
  try {
    const res = (await api.post<TryResult>('/sources/try', tryBody(true))).data.probe ?? null
    probeResult.value = res
    emit('update:probeResult', res)
  } catch (e) {
    toast.error(errorText(e))
  } finally {
    probing.value = false
    emit('update:probing', false)
  }
}

watch(
  () => [JSON.stringify(props.draftCore), JSON.stringify(active.value)],
  () => {
    if (!props.loaded) return
    storeSamples()
    clearTimeout(tryTimer)
    if (!active.value?.url.trim()) {
      resetTryState()
      return
    }
    tryTimer = setTimeout(runTry, 400)
  },
)

watch(activeIdx, () => {
  if (!props.loaded) return
  probeResult.value = null
  tryError.value = ''
  emit('update:probeResult', null)
  void runTry()
})

watch(
  () => props.loaded,
  (v) => {
    if (v) void runTry()
  },
)

onMounted(loadSamples)
onBeforeUnmount(() => {
  tryController?.abort()
  clearTimeout(tryTimer)
})

const pasteOpen = ref(false)
const pasteText = ref('')
const pasteError = ref('')

function applyPaste() {
  pasteError.value = ''
  const parsed = parseRequestText(pasteText.value)
  if (!parsed.ok) {
    pasteError.value = parsed.error
    return
  }
  const cur = active.value
  if (!cur) return
  cur.method = parsed.method
  cur.url = parsed.url
  cur.headers = formatHeaders(parsed.headers)
  cur.body = parsed.body
  pasteText.value = ''
  pasteOpen.value = false
  toast.success('已解析并填入样例')
  void runTry()
}

const fieldsList = computed(() => (result.value ? Object.entries(result.value.fields) : []))
const fieldsHit = computed(() => fieldsList.value.filter(([, v]) => v.ok && !v.invalid).length)
const outputsList = computed(() => (result.value ? Object.entries(result.value.outputs) : []))
const outputsHit = computed(() => outputsList.value.filter(([, v]) => v.ok).length)
const outputCount = computed(() => props.draftCore.outputs?.length ?? 0)

function jwtExpiryClass(v: string): string {
  const st = expiryState(v)
  if (st === 'expired') return 'text-destructive'
  if (st === 'expiring') return 'text-warning'
  return 'text-muted-foreground'
}

defineExpose({ runProbe, storeSamples })
</script>

<template>
  <div v-if="active" class="@container grid gap-4">
    <div class="flex items-start gap-2.5">
      <IconTile :icon="FlaskConicalIcon" size="sm" />
      <div class="grid min-w-0 flex-1 gap-0.5">
        <span class="text-sm font-semibold">样例测试</span>
        <span class="text-muted-foreground text-xs"
          >实时验证匹配、取值、输出与检测；仅保存在当前标签页</span
        >
      </div>
      <Button
        v-if="hasContent"
        variant="ghost"
        size="xs"
        class="text-muted-foreground shrink-0"
        @click="clearSample"
      >
        <EraserIcon /> 清除样例
      </Button>
    </div>

    <!-- 多样例标签切换（支持跨请求来源的多样例验证） -->
    <div
      class="flex flex-wrap items-center gap-1 border-b pb-2"
      role="tablist"
      aria-label="测试样例"
    >
      <div
        v-for="(s, idx) in samples"
        :key="s.id"
        class="inline-flex items-center rounded-md border text-xs transition-colors"
        :class="
          idx === activeIdx
            ? 'border-primary/40 bg-primary/10 text-primary font-medium'
            : 'text-muted-foreground hover:bg-muted border-transparent'
        "
      >
        <button
          type="button"
          role="tab"
          :aria-selected="idx === activeIdx"
          class="flex items-center gap-1.5 px-2.5 py-1 outline-none"
          @click="activeIdx = idx"
        >
          <span
            v-if="tabStates[s.id] && tabStates[s.id] !== 'idle'"
            class="size-1.5 rounded-full"
            :class="tabStates[s.id] === 'matched' ? 'bg-success' : 'bg-muted-foreground/50'"
          />
          <span>{{ s.name }}</span>
        </button>
        <button
          v-if="samples.length > 1"
          type="button"
          class="hover:text-foreground pr-1.5 pl-0.5 opacity-70 hover:opacity-100"
          :aria-label="`移除${s.name}`"
          @click="removeSample(idx)"
        >
          <XIcon class="size-3" />
        </button>
      </div>
      <Button
        v-if="samples.length < maxSamples"
        type="button"
        variant="ghost"
        size="xs"
        class="text-muted-foreground"
        @click="addSample"
      >
        <PlusIcon class="size-3.5" /> 添加样例
      </Button>
    </div>

    <!-- 粘贴 cURL / 原始 HTTP 折叠栏 -->
    <div class="rounded-lg border">
      <button
        type="button"
        class="text-muted-foreground hover:text-foreground flex w-full items-center gap-1.5 px-3 py-2 text-left text-xs font-medium"
        :aria-expanded="pasteOpen"
        @click="((pasteOpen = !pasteOpen), (pasteError = ''))"
      >
        <TerminalIcon class="size-3.5 shrink-0" />
        <span>粘贴 cURL / 原始 HTTP</span>
        <ChevronDownIcon v-if="pasteOpen" class="ml-auto size-3.5 shrink-0" />
        <ChevronRightIcon v-else class="ml-auto size-3.5 shrink-0" />
      </button>
      <div v-if="pasteOpen" class="grid gap-2 border-t p-3">
        <Textarea
          v-model="pasteText"
          rows="4"
          class="font-mono text-xs"
          aria-label="cURL 命令或原始 HTTP 请求"
          placeholder="curl 'https://api.example.com/user' -H 'Authorization: Bearer ...'&#10;或&#10;POST /user HTTP/1.1&#10;Host: api.example.com"
        />
        <p v-if="pasteError" class="text-destructive text-xs">{{ pasteError }}</p>
        <div class="flex items-center justify-end gap-2">
          <Button type="button" variant="ghost" size="xs" @click="pasteOpen = false">收起</Button>
          <Button type="button" size="xs" @click="applyPaste">解析并填入</Button>
        </div>
      </div>
    </div>

    <!-- 样例请求表单 -->
    <div class="grid items-start gap-2 @md:grid-cols-[6.5rem_1fr]">
      <NativeSelect v-model="active.method" aria-label="请求方法" class="w-[6.5rem]">
        <NativeSelectOption v-for="x in methods" :key="x" :value="x">{{ x }}</NativeSelectOption>
      </NativeSelect>
      <Textarea
        :model-value="active.url"
        aria-label="URL"
        rows="2"
        class="font-mono text-xs break-all"
        placeholder="https://api.example.com/user?id=1"
        @update:model-value="(v) => (active.url = String(v).replace(/[\r\n]+/g, ''))"
        @keydown.enter.prevent
      />
    </div>
    <FormField label="请求头" for="s-headers" hint="每行一条，格式为「名称: 值」">
      <Textarea
        id="s-headers"
        v-model="active.headers"
        rows="4"
        class="font-mono text-xs"
        placeholder="Authorization: Bearer …&#10;Cookie: a=1; b=2"
      />
    </FormField>
    <FormField label="请求体" for="s-body" optional>
      <Textarea id="s-body" v-model="active.body" rows="3" class="font-mono text-xs" />
    </FormField>

    <!-- 四级流水线实时结果 -->
    <div v-if="hasSampleUrl" class="grid gap-3 rounded-xl border p-3 text-xs">
      <div class="flex items-center gap-2 text-sm font-medium">
        <span>试跑流水线</span>
        <LoaderCircleIcon v-if="trying" class="text-muted-foreground size-3.5 animate-spin" />
      </div>

      <p v-if="tryError" class="text-destructive text-xs">{{ tryError }}</p>

      <template v-else-if="result">
        <!-- ① 请求匹配 -->
        <div class="grid gap-1.5 border-t pt-2.5">
          <div class="flex items-center justify-between gap-2">
            <span class="font-medium">① 请求匹配</span>
            <StatusBadge v-if="result.matched.length" tone="success"
              >命中 {{ result.matched.length }} 条</StatusBadge
            >
            <StatusBadge v-else tone="neutral">未命中</StatusBadge>
          </div>
          <ul class="grid gap-1 pl-1">
            <li
              v-for="(m, idx) in result.matchers"
              :key="`${m.name}-${idx}`"
              class="flex items-start gap-1.5"
            >
              <CircleCheckIcon v-if="m.matched" class="text-success mt-0.5 size-3.5 shrink-0" />
              <CircleXIcon v-else class="text-muted-foreground mt-0.5 size-3.5 shrink-0" />
              <span class="min-w-0 break-all">
                <span class="font-mono font-medium">{{ m.name || '未命名' }}</span>
                <span v-if="!m.matched && m.reason" class="text-muted-foreground">
                  · {{ m.reason }}</span
                >
              </span>
            </li>
          </ul>
        </div>

        <!-- ② 字段提取与校验 -->
        <div class="grid gap-1.5 border-t pt-2.5">
          <div class="flex items-center justify-between gap-2">
            <span class="font-medium">② 字段提取与校验</span>
            <StatusBadge :tone="fieldsHit ? 'success' : 'neutral'"
              >{{ fieldsHit }} / {{ fieldsList.length }}</StatusBadge
            >
          </div>
          <p v-if="!fieldsList.length" class="text-muted-foreground pl-1">未声明字段</p>
          <ul v-else class="grid gap-1.5 pl-1">
            <li
              v-for="[k, v] in fieldsList"
              :key="k"
              class="grid grid-cols-[auto_1fr] items-start gap-x-1.5"
            >
              <CircleCheckIcon
                v-if="v.ok && !v.invalid"
                class="text-success mt-0.5 size-3.5 shrink-0"
              />
              <TriangleAlertIcon v-else-if="v.ok" class="text-warning mt-0.5 size-3.5 shrink-0" />
              <CircleXIcon v-else class="text-muted-foreground mt-0.5 size-3.5 shrink-0" />
              <div class="grid min-w-0 gap-0.5">
                <span class="font-mono font-medium">{{ k }}</span>
                <template v-if="v.ok">
                  <span
                    class="text-muted-foreground line-clamp-2 font-mono break-all"
                    :title="v.value"
                    >{{ v.value }}</span
                  >
                  <span v-if="v.invalid" class="text-warning">校验未通过：{{ v.invalid }}</span>
                  <span v-else-if="v.expires_at" :class="jwtExpiryClass(v.expires_at)">
                    JWT 过期时间：{{ fmtTime(v.expires_at) }}
                  </span>
                </template>
                <span v-else class="text-muted-foreground">{{ v.error }}</span>
              </div>
            </li>
          </ul>
        </div>

        <!-- ③ 输出变量预览 -->
        <div class="grid gap-1.5 border-t pt-2.5">
          <div class="flex items-center justify-between gap-2">
            <span class="font-medium">③ 输出变量预览</span>
            <StatusBadge
              v-if="outputsList.length"
              :tone="outputsHit === outputsList.length ? 'success' : 'neutral'"
              >{{ outputsHit }} / {{ outputsList.length }}</StatusBadge
            >
          </div>
          <p v-if="!outputsList.length && !outputCount" class="text-muted-foreground pl-1">
            未配置输出变量
          </p>
          <p v-else-if="!outputsList.length" class="text-muted-foreground pl-1">
            请填写输出变量名称
          </p>
          <ul v-else class="grid gap-1.5 pl-1">
            <li
              v-for="[name, v] in outputsList"
              :key="name"
              class="grid grid-cols-[auto_1fr] items-start gap-x-1.5"
            >
              <CircleCheckIcon v-if="v.ok" class="text-success mt-0.5 size-3.5 shrink-0" />
              <CircleXIcon v-else class="text-muted-foreground mt-0.5 size-3.5 shrink-0" />
              <div class="grid min-w-0 gap-0.5">
                <span class="font-mono font-medium">{{ name }}</span>
                <span
                  v-if="v.ok"
                  class="text-muted-foreground line-clamp-2 font-mono break-all"
                  :title="v.value"
                  >{{ v.value }}</span
                >
                <span v-else class="text-muted-foreground">{{ v.error }}</span>
              </div>
            </li>
          </ul>
        </div>

        <!-- ④ 有效性检测 -->
        <div class="grid gap-1.5 border-t pt-2.5">
          <div class="flex items-center justify-between gap-2">
            <span class="font-medium">④ 有效性检测</span>
            <Button
              v-if="probeOn"
              type="button"
              variant="outline"
              size="xs"
              :disabled="probing"
              @click="runProbe"
            >
              <LoaderCircleIcon v-if="probing" class="size-3 animate-spin" />
              <PlayIcon v-else class="size-3" />
              执行检测
            </Button>
          </div>
          <p v-if="!probeOn" class="text-muted-foreground pl-1">未启用有效性检测</p>
          <p v-else-if="!probeResult" class="text-muted-foreground pl-1">
            点击「执行检测」使用当前样例提取值发起真实校验请求
          </p>
          <div
            v-else
            class="flex items-start gap-1.5 pl-1"
            :class="probeResult.ok ? 'text-success' : 'text-destructive'"
          >
            <CircleCheckIcon v-if="probeResult.ok" class="mt-0.5 size-3.5 shrink-0" />
            <CircleXIcon v-else class="mt-0.5 size-3.5 shrink-0" />
            <span class="min-w-0 break-all">
              <template v-if="probeResult.error">检测失败：{{ probeResult.error }}</template>
              <template v-else>
                {{ probeResult.ok ? '检测通过' : '检测未通过' }}（{{ probeResult.detail }}）
                <template v-if="probeResult.identity">
                  · 身份 <span class="font-mono">{{ probeResult.identity }}</span>
                </template>
              </template>
            </span>
          </div>
        </div>
      </template>
    </div>
  </div>
</template>
