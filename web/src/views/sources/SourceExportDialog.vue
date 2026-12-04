<script setup lang="ts">
import {
  ChevronDownIcon,
  ChevronRightIcon,
  CircleAlertIcon,
  CircleCheckIcon,
  CopyIcon,
  DownloadIcon,
  LoaderCircleIcon,
  Share2Icon,
  ShieldAlertIcon,
  TriangleAlertIcon,
} from '@lucide/vue'
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { toast } from 'vue-sonner'

import { api, errorText } from '@/api'
import DialogShell from '@/components/DialogShell.vue'
import FormField from '@/components/FormField.vue'
import StatusBadge from '@/components/StatusBadge.vue'
import { Alert, AlertDescription, AlertTitle } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Skeleton } from '@/components/ui/skeleton'
import { copyText } from '@/format'
import type {
  SourceDoc,
  SourceImportPreviewItem,
  SourceImportPreviewOutput,
  SourceMeta,
  SourceView,
} from '@/types'

const props = defineProps<{
  open: boolean
  sourceId?: number
  draftDoc?: SourceDoc | null
  initialVersion?: number
  isDirty?: boolean
  canSaveFirst?: boolean
}>()

const emit = defineEmits<{
  close: []
  saveFirst: []
}>()

const SCHEMA_URL =
  'https://raw.githubusercontent.com/lonelyman0108/ferry/main/schema/source.v1.json'

const loadingDoc = ref(false)
const loadError = ref('')
const loadedDoc = ref<SourceDoc | null>(null)

const version = ref(1)
const author = ref('')
const homepage = ref('')
const tagsText = ref('')
const showJson = ref(false)

const checking = ref(false)
const checkError = ref('')
const preview = ref<SourceImportPreviewItem | null>(null)

let checkSeq = 0
let checkTimer: ReturnType<typeof setTimeout> | undefined
let checkController: AbortController | null = null

function cleanDoc(raw: SourceDoc): SourceDoc {
  const opt = (s?: string) => (s && s.trim() ? s.trim() : undefined)
  const posInt = (n?: number) =>
    typeof n === 'number' && Number.isFinite(n) && n > 0 ? Math.floor(n) : undefined
  const nonNegInt = (n?: number) =>
    typeof n === 'number' && Number.isFinite(n) && n >= 0 ? Math.floor(n) : undefined

  const doc: SourceDoc = {
    key: raw.key.trim(),
    name: raw.name.trim(),
    matchers: (raw.matchers ?? []).map((m) => ({
      name: m.name.trim(),
      host: m.host.trim(),
      ...(opt(m.path) ? { path: opt(m.path) } : {}),
      ...(opt(m.method) ? { method: opt(m.method) } : {}),
    })),
    fields: (raw.fields ?? []).map((f) => ({
      key: f.key.trim(),
      ...(opt(f.name) ? { name: opt(f.name) } : {}),
      ...(opt(f.matcher) ? { matcher: opt(f.matcher) } : {}),
      in: f.in,
      path: f.path,
      ...(f.in === 'regex' && opt(f.regex_on) ? { regex_on: opt(f.regex_on) } : {}),
      ...(opt(f.type) ? { type: opt(f.type) } : {}),
      ...(f.sensitive ? { sensitive: true } : {}),
      ...(posInt(f.min_len) ? { min_len: posInt(f.min_len) } : {}),
      ...(posInt(f.max_len) ? { max_len: posInt(f.max_len) } : {}),
      ...(opt(f.pattern) ? { pattern: opt(f.pattern) } : {}),
    })),
  }

  if (opt(raw.description)) doc.description = opt(raw.description)
  if (opt(raw.icon)) doc.icon = opt(raw.icon)
  if (raw.enabled !== undefined) doc.enabled = raw.enabled
  if (opt(raw.identity_field)) doc.identity_field = opt(raw.identity_field)
  if (nonNegInt(raw.merge_window) !== undefined) doc.merge_window = nonNegInt(raw.merge_window)
  if (opt(raw.notify)) doc.notify = opt(raw.notify)
  if (nonNegInt(raw.min_interval) !== undefined) doc.min_interval = nonNegInt(raw.min_interval)
  if (opt(raw.review)) doc.review = opt(raw.review)
  if (posInt(raw.probe_interval_hours)) {
    doc.probe_interval_hours = posInt(raw.probe_interval_hours)
  }
  if (raw.probe) {
    doc.probe = {
      ...(opt(raw.probe.method) ? { method: opt(raw.probe.method) } : {}),
      url: raw.probe.url.trim(),
      ...(raw.probe.headers && Object.keys(raw.probe.headers).length
        ? { headers: raw.probe.headers }
        : {}),
      ...(opt(raw.probe.body) ? { body: opt(raw.probe.body) } : {}),
      expect: raw.probe.expect,
      ...(opt(raw.probe.identity) ? { identity: opt(raw.probe.identity) } : {}),
      ...(posInt(raw.probe.timeout) ? { timeout: posInt(raw.probe.timeout) } : {}),
    }
  }
  if (raw.outputs?.length) {
    doc.outputs = raw.outputs.map((o) => ({
      name: o.name.trim(),
      template: o.template,
    }))
  }
  return doc
}

const activeDoc = computed<SourceDoc | null>(() => {
  if (props.draftDoc) return cleanDoc(props.draftDoc)
  return loadedDoc.value ? cleanDoc(loadedDoc.value) : null
})

const parsedTags = computed(() =>
  tagsText.value
    .split(/[,，\n]+/)
    .map((s) => s.trim())
    .filter(Boolean),
)

const builtMeta = computed<SourceMeta>(() => {
  const ver = Number(version.value)
  const meta: SourceMeta = {
    version: Number.isFinite(ver) && ver >= 1 ? Math.floor(ver) : 0,
  }
  if (author.value.trim()) meta.author = author.value.trim()
  if (homepage.value.trim()) meta.homepage = homepage.value.trim()
  if (parsedTags.value.length) meta.tags = parsedTags.value
  return meta
})

const envelopeJson = computed(() => {
  if (!activeDoc.value) return ''
  return (
    JSON.stringify(
      {
        $schema: SCHEMA_URL,
        format: 1,
        meta: builtMeta.value,
        source: activeDoc.value,
      },
      null,
      2,
    ) + '\n'
  )
})

function cancelCheck() {
  clearTimeout(checkTimer)
  checkTimer = undefined
  checkController?.abort()
  checkController = null
}

async function runCheck() {
  if (!props.open || !envelopeJson.value) return
  cancelCheck()
  const seq = ++checkSeq
  const controller = new AbortController()
  checkController = controller
  checking.value = true
  checkError.value = ''
  try {
    const { data } = await api.post<SourceImportPreviewOutput>(
      '/sources/import/preview',
      { text: envelopeJson.value },
      { signal: controller.signal },
    )
    if (controller.signal.aborted || seq !== checkSeq) return
    preview.value = data.items[0] ?? null
  } catch (e) {
    if (controller.signal.aborted || seq !== checkSeq) return
    preview.value = null
    checkError.value = errorText(e)
  } finally {
    if (seq === checkSeq) checking.value = false
  }
}

function scheduleCheck(immediate = false) {
  cancelCheck()
  if (!props.open || !envelopeJson.value) return
  if (immediate) {
    void runCheck()
    return
  }
  checkTimer = setTimeout(() => {
    checkTimer = undefined
    void runCheck()
  }, 350)
}

async function loadFromServer(id: number) {
  loadingDoc.value = true
  loadError.value = ''
  loadedDoc.value = null
  try {
    const { data } = await api.get<SourceView>(`/sources/${id}`)
    loadedDoc.value = data
    if (data.origin?.version && data.origin.version >= 1) {
      version.value = data.origin.version
    }
    scheduleCheck(true)
  } catch (e) {
    loadError.value = errorText(e)
  } finally {
    loadingDoc.value = false
  }
}

watch(
  () => props.open,
  (isOpen) => {
    cancelCheck()
    if (!isOpen) return
    loadError.value = ''
    checkError.value = ''
    preview.value = null
    showJson.value = false
    version.value = props.initialVersion && props.initialVersion >= 1 ? props.initialVersion : 1
    author.value = ''
    homepage.value = ''
    tagsText.value = ''

    if (props.draftDoc) {
      loadedDoc.value = null
      scheduleCheck(true)
    } else if (props.sourceId) {
      void loadFromServer(props.sourceId)
    }
  },
  { immediate: true },
)

watch(envelopeJson, () => {
  if (!props.open || loadingDoc.value) return
  scheduleCheck(false)
})

onBeforeUnmount(cancelCheck)

const allPassed = computed(
  () =>
    !!preview.value &&
    preview.value.valid &&
    !preview.value.violations?.length &&
    !preview.value.warnings?.length &&
    !checkError.value,
)

const hasBlockingIssues = computed(
  () =>
    !!checkError.value ||
    (!!preview.value && (!preview.value.valid || !!preview.value.violations?.length)),
)

async function copyJson() {
  if (!envelopeJson.value) return
  try {
    await copyText(envelopeJson.value)
    toast.success('已复制来源定义 JSON')
  } catch (e) {
    toast.error(errorText(e))
  }
}

function downloadJson() {
  if (!envelopeJson.value) return
  const key = activeDoc.value?.key || 'source'
  const blob = new Blob([envelopeJson.value], { type: 'application/json;charset=utf-8' })
  const url = URL.createObjectURL(blob)
  const link = document.createElement('a')
  link.href = url
  link.download = `ferry-${key}.json`
  document.body.appendChild(link)
  link.click()
  link.remove()
  URL.revokeObjectURL(url)
  toast.success(`已下载 ferry-${key}.json`)
}
</script>

<template>
  <DialogShell
    :open="open"
    title="导出与分享"
    description="补充元信息并执行定义与安全校验，生成可导入或发布的来源定义 JSON"
    :icon="Share2Icon"
    size="lg"
    @close="emit('close')"
  >
    <div v-if="loadingDoc" class="grid gap-3">
      <Skeleton class="h-16" />
      <Skeleton class="h-28" />
    </div>
    <Alert v-else-if="loadError" variant="destructive">
      <CircleAlertIcon />
      <AlertTitle>加载来源失败</AlertTitle>
      <AlertDescription>{{ loadError }}</AlertDescription>
    </Alert>
    <div v-else-if="activeDoc" class="grid gap-4">
      <Alert v-if="isDirty" class="border-warning/40 bg-warning/5">
        <TriangleAlertIcon class="text-warning size-4" />
        <AlertTitle>当前存在未保存的修改</AlertTitle>
        <AlertDescription class="flex flex-wrap items-center gap-2 text-xs">
          <span>以下校验与导出内容基于当前编辑草稿，不会自动写入已保存定义。</span>
          <Button
            v-if="canSaveFirst"
            type="button"
            variant="outline"
            size="xs"
            @click="emit('saveFirst')"
          >
            先保存更改
          </Button>
        </AlertDescription>
      </Alert>

      <section class="grid gap-3 rounded-xl border p-4">
        <div class="flex flex-wrap items-center gap-2">
          <h3 class="text-sm font-semibold">分享元信息</h3>
          <span class="text-muted-foreground font-mono text-xs">{{
            activeDoc.key || '未命名'
          }}</span>
        </div>
        <div class="grid gap-3 sm:grid-cols-2">
          <FormField label="版本号" for="export-version" hint="正整数，更新分享规则时递增">
            <Input id="export-version" v-model.number="version" type="number" min="1" step="1" />
          </FormField>
          <FormField label="作者" for="export-author" optional hint="维护者名称或账号标识">
            <Input id="export-author" v-model="author" placeholder="如 ferry-user" />
          </FormField>
          <FormField
            label="主页"
            for="export-homepage"
            optional
            hint="说明或发布页面地址，须以 http:// 或 https:// 开头"
          >
            <Input
              id="export-homepage"
              v-model="homepage"
              type="url"
              class="font-mono text-xs"
              placeholder="https://github.com/..."
            />
          </FormField>
          <FormField label="标签" for="export-tags" optional hint="多个标签以逗号分隔，最多 10 个">
            <Input id="export-tags" v-model="tagsText" placeholder="签到, 社区" />
          </FormField>
        </div>
      </section>

      <section class="grid gap-3 rounded-xl border p-4">
        <div class="flex flex-wrap items-center gap-2">
          <h3 class="text-sm font-semibold">分享前自检</h3>
          <LoaderCircleIcon v-if="checking" class="text-muted-foreground size-3.5 animate-spin" />
          <StatusBadge v-else-if="allPassed" tone="success" :icon="CircleCheckIcon"
            >校验通过</StatusBadge
          >
          <StatusBadge v-else-if="hasBlockingIssues" tone="danger" :icon="ShieldAlertIcon"
            >存在问题</StatusBadge
          >
          <StatusBadge
            v-else-if="preview?.warnings?.length"
            tone="warning"
            :icon="TriangleAlertIcon"
            >有注意事项</StatusBadge
          >
        </div>

        <div
          v-if="checkError"
          class="border-destructive/40 bg-destructive/5 text-destructive flex items-start gap-2 rounded-lg border p-3 text-xs"
        >
          <CircleAlertIcon class="mt-0.5 size-4 shrink-0" />
          <span>{{ checkError }}</span>
        </div>

        <template v-else-if="preview">
          <div
            v-if="!preview.valid && preview.details?.length"
            class="border-destructive/40 bg-destructive/5 text-destructive grid gap-1 rounded-lg border p-3 text-xs"
          >
            <div class="flex items-center gap-1.5 font-medium">
              <CircleAlertIcon class="size-4 shrink-0" />
              <span>来源定义存在错误：</span>
            </div>
            <ul class="ml-5 list-disc space-y-0.5">
              <li v-for="(d, i) in preview.details" :key="i">{{ d }}</li>
            </ul>
          </div>

          <div
            v-if="preview.violations?.length"
            class="border-destructive/40 bg-destructive/5 text-destructive grid gap-1 rounded-lg border p-3 text-xs"
          >
            <div class="flex items-center gap-1.5 font-medium">
              <ShieldAlertIcon class="size-4 shrink-0" />
              <span>安全与兼容性规则未通过：</span>
            </div>
            <ul class="ml-5 list-disc space-y-0.5">
              <li v-for="(v, i) in preview.violations" :key="i">
                <span v-if="v.path" class="font-mono">{{ v.path }}：</span>{{ v.message }}
              </li>
            </ul>
          </div>

          <div
            v-if="preview.warnings?.length"
            class="border-warning/40 bg-warning/5 text-warning grid gap-1 rounded-lg border p-3 text-xs"
          >
            <div class="flex items-center gap-1.5 font-medium">
              <TriangleAlertIcon class="size-4 shrink-0" />
              <span>注意事项：</span>
            </div>
            <ul class="ml-5 list-disc space-y-0.5">
              <li v-for="(w, i) in preview.warnings" :key="i">{{ w.message }}</li>
            </ul>
          </div>

          <div
            v-if="allPassed"
            class="border-success/30 bg-success/5 text-success flex items-center gap-2 rounded-lg border p-3 text-xs"
          >
            <CircleCheckIcon class="size-4 shrink-0" />
            <span>定义结构、安全规则与移动端正则兼容性均已通过校验。</span>
          </div>

          <dl class="bg-muted/30 grid gap-2 rounded-lg p-3 text-xs sm:grid-cols-2">
            <div>
              <dt class="text-muted-foreground">匹配域名</dt>
              <dd class="mt-0.5 font-mono break-all">
                {{ preview.hosts?.length ? preview.hosts.join('、') : '—' }}
              </dd>
            </div>
            <div>
              <dt class="text-muted-foreground">有效性检测域名</dt>
              <dd class="mt-0.5 font-mono break-all">{{ preview.probe_host || '未配置' }}</dd>
            </div>
          </dl>
        </template>
      </section>

      <div class="grid gap-2">
        <button
          type="button"
          class="text-muted-foreground hover:text-foreground inline-flex w-fit items-center gap-1 text-xs font-medium"
          @click="showJson = !showJson"
        >
          <ChevronDownIcon v-if="showJson" class="size-3.5" />
          <ChevronRightIcon v-else class="size-3.5" />
          {{ showJson ? '收起来源定义 JSON 预览' : '查看来源定义 JSON 预览' }}
        </button>
        <pre
          v-if="showJson"
          class="bg-muted/40 max-h-64 overflow-auto rounded-lg border p-3 font-mono text-xs leading-relaxed"
          >{{ envelopeJson }}</pre>
      </div>
    </div>

    <template #footer>
      <Button variant="outline" @click="emit('close')">关闭</Button>
      <Button variant="outline" :disabled="loadingDoc || !envelopeJson" @click="copyJson">
        <CopyIcon /> 复制 JSON
      </Button>
      <Button :disabled="loadingDoc || !envelopeJson" @click="downloadJson">
        <DownloadIcon /> 下载 JSON 文件
      </Button>
    </template>
  </DialogShell>
</template>
