<script setup lang="ts">
import {
  CircleAlertIcon,
  FileTextIcon,
  FlaskConicalIcon,
  LoaderCircleIcon,
  RouteIcon,
  Share2Icon,
  Trash2Icon,
  TriangleAlertIcon,
  VariableIcon,
} from '@lucide/vue'
import { useEventListener, useMediaQuery } from '@vueuse/core'
import { computed, nextTick, onMounted, ref, useTemplateRef, watch } from 'vue'
import {
  onBeforeRouteLeave,
  onBeforeRouteUpdate,
  type RouteLocationNormalized,
  useRoute,
  useRouter,
} from 'vue-router'
import { toast } from 'vue-sonner'

import { api, ApiError, errorText } from '@/api'
import ConfirmButton from '@/components/ConfirmButton.vue'
import DialogShell from '@/components/DialogShell.vue'
import IconTile from '@/components/IconTile.vue'
import SourceAvatar from '@/components/SourceAvatar.vue'
import StatusBadge from '@/components/StatusBadge.vue'
import { Alert, AlertDescription, AlertTitle } from '@/components/ui/alert'
import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from '@/components/ui/alert-dialog'
import { Button } from '@/components/ui/button'
import { urlProblem } from '@/lib/form'
import { icons } from '@/lib/icons'
import { useSourceIcons } from '@/stores/sourceIcons'
import type { ProbeSpec, SourceDoc, SourceView, TryResult } from '@/types'

import SourceBasicSection from './editor/SourceBasicSection.vue'
import SourceFieldsSection, { type EditorField } from './editor/SourceFieldsSection.vue'
import SourceMatchersSection, { type EditorMatcher } from './editor/SourceMatchersSection.vue'
import SourceOutputsSection, { type EditorOutput } from './editor/SourceOutputsSection.vue'
import SourceProbeSection from './editor/SourceProbeSection.vue'
import SourceTryPanel from './editor/SourceTryPanel.vue'
import { locate } from './problems'
import SourceExportDialog from './SourceExportDialog.vue'

interface EditorDoc extends SourceDoc {
  matchers: EditorMatcher[]
  fields: EditorField[]
  outputs: EditorOutput[]
}
type SectionId = 'rules' | 'delivery' | 'basic' | 'sample'

const props = defineProps<{ id?: string; initialSection?: string }>()
const emit = defineEmits<{ close: []; saved: [id: number] }>()
const route = useRoute()
const router = useRouter()
const isNew = computed(() => !props.id)
const loaded = ref(false)
const saving = ref(false)
const confirmClose = ref(false)
const showExport = ref(false)
const originVersion = ref(1)
const sampleAside = useMediaQuery('(min-width: 1024px)')

const fieldsRef = useTemplateRef<InstanceType<typeof SourceFieldsSection>>('fieldsSec')
const basicRef = useTemplateRef<InstanceType<typeof SourceBasicSection>>('basicSec')
const tryRef = useTemplateRef<InstanceType<typeof SourceTryPanel>>('tryPanel')
const summaryEl = useTemplateRef<HTMLElement>('summary')

let uidSeq = 0
const uid = (p: string) => `${p}-${++uidSeq}`
const sectionOrder: SectionId[] = ['rules', 'delivery', 'basic', 'sample']
const normSection = (v: unknown): SectionId => {
  if (v === 'rules' || v === 'matchers' || v === 'fields') return 'rules'
  if (v === 'delivery' || v === 'outputs' || v === 'probe') return 'delivery'
  if (v === 'basic' || v === 'sample') return v
  return 'rules'
}
const section = ref<SectionId>(normSection(props.initialSection))
watch(sampleAside, (w) => {
  if (w && section.value === 'sample') section.value = 'rules'
})
const sectionParam = isNew.value ? 'section' : 'edit'
watch(section, (s) => {
  if (route.query[sectionParam] !== s)
    void router.replace({ query: { ...route.query, [sectionParam]: s } })
})
watch(
  () => route.query[sectionParam],
  (v) => {
    if (typeof v === 'string') section.value = normSection(v)
  },
)

const blankProbe = (): ProbeSpec => ({
  method: 'GET',
  url: '',
  headers: undefined,
  body: '',
  expect: 'status == 200',
  identity: '',
  timeout: undefined,
})
const blankDoc = (): EditorDoc => ({
  key: '',
  name: '',
  description: '',
  icon: '',
  enabled: true,
  identity_field: '',
  merge_window: 60,
  notify: 'always',
  min_interval: 60,
  review: 'auto',
  probe_interval_hours: 0,
  matchers: [{ _uid: uid('m'), name: 'main', host: '', path: '', method: '' }],
  fields: [],
  outputs: [],
})

const doc = ref<EditorDoc>(blankDoc())
const probeOn = ref(false)
const probe = ref<ProbeSpec>(blankProbe())
const savedCore = ref('')
const savedIcon = ref('')
const savedHosts = ref('')

const opt = (s?: string) => (s && s.trim() ? s.trim() : undefined)
const posNum = (x: unknown) => {
  const n = Number(x)
  return Number.isFinite(n) && n > 0 ? Math.floor(n) : undefined
}
const hostSig = (ms: { host: string }[]) =>
  ms
    .map((m) => m.host.trim().toLowerCase())
    .sort()
    .join(',')

const payloadCore = computed<SourceDoc>(() => {
  const d = doc.value
  const p = probe.value
  return {
    key: d.key.trim(),
    name: d.name.trim(),
    description: opt(d.description),
    enabled: d.enabled,
    identity_field: opt(d.identity_field),
    merge_window: Number(d.merge_window) || 0,
    notify: d.notify,
    min_interval: Number(d.min_interval) || 0,
    review: d.review,
    probe_interval_hours: probeOn.value ? posNum(d.probe_interval_hours) : undefined,
    probe: probeOn.value
      ? {
          method: opt(p.method),
          url: p.url.trim(),
          headers: p.headers,
          body: opt(p.body),
          expect: p.expect,
          identity: opt(p.identity),
          timeout: posNum(p.timeout),
        }
      : undefined,
    matchers: d.matchers.map((m) => ({
      name: m.name.trim(),
      host: m.host.trim(),
      path: opt(m.path),
      method: opt(m.method),
    })),
    fields: d.fields.map((f) => ({
      key: f.key.trim(),
      name: opt(f.name),
      matcher: opt(f.matcher),
      in: f.in,
      path: f.path,
      regex_on: f.in === 'regex' ? f.regex_on || 'url' : undefined,
      type: f.type,
      sensitive: f.sensitive || undefined,
      min_len: posNum(f.min_len),
      max_len: posNum(f.max_len),
      pattern: opt(f.pattern),
    })),
    outputs: d.outputs.map((o) => ({ name: o.name.trim(), template: o.template })),
  }
})
const payload = (): SourceDoc => ({ ...payloadCore.value, icon: opt(doc.value.icon) })
const matcherUids = computed(() => doc.value.matchers.map((m) => m._uid))

function fill(v: SourceView | SourceDoc) {
  doc.value = {
    ...blankDoc(),
    ...v,
    probe_interval_hours: v.probe_interval_hours ?? 0,
    matchers: v.matchers.map((m) => ({ _uid: uid('m'), path: '', method: '', ...m })),
    fields: v.fields.map((f) => ({
      _uid: uid('f'),
      name: '',
      matcher: '',
      regex_on: '',
      type: 'text',
      sensitive: false,
      min_len: undefined,
      max_len: undefined,
      pattern: '',
      ...f,
    })),
    outputs: (v.outputs ?? []).map((o) => ({ _uid: uid('o'), ...o })),
  }
  probeOn.value = !!v.probe
  probe.value = { ...blankProbe(), ...(v.probe ?? {}) }
  if ('origin' in v && v.origin?.version) originVersion.value = v.origin.version
  savedCore.value = JSON.stringify(payloadCore.value)
  savedIcon.value = (doc.value.icon ?? '').trim()
  savedHosts.value = hostSig(payloadCore.value.matchers)
}

// 单独比对图标引用，避免每击键序列化 64KB base64。
const dirty = computed(
  () =>
    loaded.value &&
    ((doc.value.icon ?? '').trim() !== savedIcon.value ||
      JSON.stringify(payloadCore.value) !== savedCore.value),
)
watch(
  () => doc.value.fields.map((f) => f.key),
  (keys) => {
    if (doc.value.identity_field && !keys.includes(doc.value.identity_field))
      doc.value.identity_field = ''
  },
)

// 离开确认
let discarded = false
let pending: { delta: number } | { to: string } | null = null
let position: unknown = window.history.state?.position
watch(
  () => route.fullPath,
  () => (position = window.history.state?.position),
)
function leaveGuard(to: RouteLocationNormalized, from: RouteLocationNormalized) {
  const stays = to.path === from.path && (isNew.value || !!to.query.edit)
  if (discarded || !dirty.value || stays || to.meta.public) return true
  const now: unknown = window.history.state?.position
  pending =
    typeof now === 'number' && typeof position === 'number' && now !== position
      ? { delta: now - position }
      : { to: to.fullPath }
  confirmClose.value = true
  return false
}
onBeforeRouteLeave(leaveGuard)
onBeforeRouteUpdate(leaveGuard)
useEventListener(window, 'beforeunload', (e: BeforeUnloadEvent) => {
  if (dirty.value && !discarded) {
    e.preventDefault()
    e.returnValue = ''
  }
})
function requestClose() {
  pending = null
  if (dirty.value) confirmClose.value = true
  else emit('close')
}
function discard() {
  discarded = true
  const p = pending
  pending = null
  if (!p) emit('close')
  else if ('delta' in p) window.history.go(p.delta)
  else void router.push(p.to)
}

// 校验与定位
const tried = ref(false)
const flagged = ref<{ path: string; message: string; value: string }[]>([])
const dig = (obj: unknown, path: string) => {
  let v = obj
  for (const k of path.match(/[^.[\]]+/g) ?? []) v = (v as Record<string, unknown> | undefined)?.[k]
  return JSON.stringify(v) ?? ''
}
const localProblems = computed(() => {
  const out: Record<string, string> = {}
  const need = (p: string, v: unknown, m: string) => {
    if (!String(v ?? '').trim()) out[p] = m
  }
  const d = doc.value
  if (isNew.value) need('key', d.key, '请填写来源标识')
  need('name', d.name, '请填写名称')
  d.matchers.forEach((m, i) => {
    need(`matchers[${i}].name`, m.name, '请填写名称')
    need(`matchers[${i}].host`, m.host, '请填写域名')
  })
  if (!d.fields.length) out.fields = '请添加至少一个字段'
  d.fields.forEach((f, i) => {
    need(`fields[${i}].key`, f.key, '请填写字段标识')
    need(`fields[${i}].path`, f.path, f.in === 'regex' ? '请填写正则表达式' : '请填写键名或路径')
  })
  d.outputs.forEach((o, i) => {
    need(`outputs[${i}].name`, o.name, '请填写变量名')
    need(`outputs[${i}].template`, o.template, '请填写变量值')
  })
  if (probeOn.value) {
    const u = urlProblem(probe.value.url, '检测地址')
    if (u) out['probe.url'] = u
    need('probe.expect', probe.value.expect, '请填写成功条件')
  }
  return out
})
const errors = computed(() => {
  const out: Record<string, string> = {}
  if (flagged.value.length) {
    const cur = payload()
    for (const f of flagged.value)
      if (f.path && !out[f.path] && dig(cur, f.path) === f.value) out[f.path] = f.message
  }
  if (tried.value) Object.assign(out, localProblems.value)
  return out
})
function locateSpot(path: string) {
  if (path === 'probe_interval_hours')
    return {
      section: 'delivery' as SectionId,
      id: 'p-interval',
      label: '有效性检测 · 定时检测',
      order: 10099,
    }
  const spot = locate(path)
  if (!spot) return undefined
  const offset = spot.section === 'fields' || spot.section === 'probe' ? 10000 : 0
  return { ...spot, section: normSection(spot.section), order: spot.order + offset }
}
const issues = computed(() =>
  Object.entries(errors.value)
    .flatMap(([path, message]) => {
      const spot = locateSpot(path)
      return spot ? [{ path, message, spot }] : []
    })
    .sort(
      (a, b) =>
        sectionOrder.indexOf(a.spot.section) - sectionOrder.indexOf(b.spot.section) ||
        a.spot.order - b.spot.order,
    ),
)
const general = computed(() =>
  flagged.value
    .filter((f) => !f.path || !locateSpot(f.path))
    .map((f) => (f.path ? `${f.path} ${f.message}` : f.message)),
)
const issueCount = (s: SectionId) => issues.value.filter((x) => x.spot.section === s).length
const sections = computed(() => {
  const s: { value: SectionId; label: string; icon: unknown; count?: number; on?: boolean }[] = [
    {
      value: 'rules',
      label: '匹配与字段',
      icon: RouteIcon,
      count: doc.value.matchers.length + doc.value.fields.length,
    },
    { value: 'delivery', label: '输出与检测', icon: VariableIcon, on: probeOn.value },
    { value: 'basic', label: '基本与高级', icon: FileTextIcon },
  ]
  if (!sampleAside.value) s.push({ value: 'sample', label: '样例测试', icon: FlaskConicalIcon })
  return s
})
async function goto(path?: string) {
  const spot = path ? locateSpot(path) : undefined
  if (spot) section.value = spot.section
  const fieldMatch = path?.match(/^fields\[(\d+)\]/)
  await nextTick()
  if (fieldMatch) {
    fieldsRef.value?.expandIndex(Number(fieldMatch[1]))
    await nextTick()
  }
  if (path === 'merge_window' || path === 'min_interval') {
    basicRef.value?.expandAdvanced()
    await nextTick()
  }
  const el = spot ? document.getElementById(spot.id) : summaryEl.value
  const sel = 'input, textarea, select, button'
  const target = (el?.matches(sel) ? el : el?.querySelector<HTMLElement>(sel)) ?? el
  target?.focus({ preventScroll: true })
  target?.scrollIntoView({ block: 'center' })
}

async function save(): Promise<boolean> {
  tried.value = true
  flagged.value = []
  if (issues.value.length) {
    void goto(issues.value[0].path)
    return false
  }
  saving.value = true
  try {
    const body = payload()
    const creating = isNew.value
    const hostsChanged = !creating && savedHosts.value !== hostSig(body.matchers)
    const res = creating
      ? await api.post<SourceView>('/sources', body)
      : await api.put<SourceView>(`/sources/${props.id}`, body)
    fill(res.data)
    tried.value = false
    if (hostsChanged) {
      toast.success('已保存', {
        description: 'MITM 域名已变更，读取该来源的订阅需在客户端中更新',
        action: {
          label: '接入清单',
          onClick: () =>
            void router.push({ path: `/sources/${res.data.id}`, query: { setup: '1' } }),
        },
      })
    } else toast.success('已保存')
    if (creating) tryRef.value?.storeSamples(String(res.data.id))
    void useSourceIcons().load()
    emit('saved', res.data.id)
    if (creating) {
      discarded = true
      await router.replace({ path: `/sources/${res.data.id}`, query: { setup: '1' } })
    }
    return true
  } catch (e) {
    if (e instanceof ApiError && (e.problems.length || e.details.length)) {
      const cur = payload()
      flagged.value = e.problems.length
        ? e.problems.map((p) => ({
            path: p.path ?? '',
            message: p.message,
            value: p.path ? dig(cur, p.path) : '',
          }))
        : e.details.map((message) => ({ path: '', message, value: '' }))
      void goto(issues.value[0]?.path)
    } else toast.error(errorText(e))
    return false
  } finally {
    saving.value = false
  }
}
const saveFromExport = async () => {
  if ((await save()) && isNew.value) showExport.value = false
}
async function remove() {
  try {
    await api.delete(`/sources/${props.id}`)
    toast.success('已删除')
    discarded = true
    emit('saved', 0)
    emit('close')
  } catch (e) {
    toast.error(errorText(e))
  }
}

const tr = ref<TryResult | null>(null)
const matcherResults = ref<Record<string, { matched: boolean; reason?: string }>>({})
const probeResult = ref<TryResult['probe'] | null>(null)
const probing = ref(false)
const hasSample = ref(false)

onMounted(async () => {
  if (props.id) {
    try {
      fill((await api.get<SourceView>(`/sources/${props.id}`)).data)
    } catch (e) {
      toast.error(errorText(e))
      emit('close')
      return
    }
  } else savedCore.value = JSON.stringify(payloadCore.value)
  loaded.value = true
})
</script>

<template>
  <DialogShell
    :open="true"
    :title="isNew ? '新建来源' : doc.name || doc.key"
    :icon="icons.source"
    size="full"
    bare
    :enabled="loaded ? doc.enabled : undefined"
    enabled-label="启用来源"
    @update:enabled="(v) => (doc.enabled = v)"
    @close="requestClose"
  >
    <template v-if="doc.name || doc.icon" #icon>
      <SourceAvatar
        :name="doc.name"
        :skey="doc.key"
        :icon="doc.icon ?? ''"
        :disabled="doc.enabled === false"
      />
    </template>
    <template #badges><StatusBadge v-if="dirty" tone="warning" dot>未保存</StatusBadge></template>
    <template #description>
      <template v-if="isNew">请求匹配、字段读取与输出变量</template>
      <template v-else
        ><span class="font-mono">{{ doc.key }}</span> · {{ doc.matchers.length }} 条匹配规则 ·
        {{ doc.fields.length }} 个字段 · {{ doc.outputs.length }} 个输出变量</template
      >
    </template>
    <template #header-actions>
      <Button v-if="loaded" variant="outline" size="sm" @click="showExport = true"
        ><Share2Icon /> 导出与分享</Button
      >
    </template>

    <div
      v-if="loaded"
      class="grid h-full min-h-0 grid-rows-[auto_1fr] lg:grid-cols-[11rem_minmax(0,1fr)_20rem] lg:grid-rows-1 xl:grid-cols-[11.5rem_minmax(0,1fr)_24rem]"
    >
      <nav
        aria-label="编辑分区"
        class="no-scrollbar flex gap-1 overflow-x-auto border-b p-2 lg:flex-col lg:border-r lg:border-b-0 lg:p-2.5"
      >
        <button
          v-for="s in sections"
          :key="s.value"
          type="button"
          class="focus-visible:ring-ring/50 relative flex shrink-0 items-center gap-2 rounded-md px-2.5 py-2 text-left text-sm transition outline-none focus-visible:ring-3 max-md:min-h-11"
          :class="
            section === s.value
              ? 'bg-primary/10 text-primary font-medium'
              : 'text-muted-foreground hover:bg-muted hover:text-foreground'
          "
          :aria-current="section === s.value ? 'true' : undefined"
          @click="section = s.value"
        >
          <component :is="s.icon" class="size-4 shrink-0" />
          <span class="mr-auto truncate">{{ s.label }}</span>
          <span
            v-if="issueCount(s.value)"
            class="text-destructive flex items-center gap-0.5 text-xs font-medium tabular-nums"
            ><CircleAlertIcon class="size-3.5" aria-hidden="true" />{{ issueCount(s.value)
            }}<span class="sr-only">项问题</span></span
          >
          <span
            v-else-if="s.count !== undefined"
            class="bg-muted-foreground/15 min-w-5 rounded-full px-1.5 text-center text-xs tabular-nums"
            >{{ s.count }}</span
          >
          <span
            v-else-if="s.on !== undefined"
            aria-hidden="true"
            class="size-1.5 rounded-full"
            :class="s.on ? 'bg-success' : 'bg-muted-foreground/40'"
          />
        </button>
      </nav>

      <div
        class="min-h-0 overflow-y-auto"
        :class="!sampleAside && section === 'sample' ? 'hidden' : ''"
      >
        <div class="mx-auto grid max-w-4xl gap-6 p-5">
          <div
            v-if="issues.length || general.length"
            ref="summary"
            tabindex="-1"
            class="outline-none"
          >
            <Alert variant="destructive">
              <TriangleAlertIcon />
              <AlertTitle>定义校验未通过，共 {{ issues.length + general.length }} 项</AlertTitle>
              <AlertDescription>
                <ul class="grid">
                  <li v-for="x in issues" :key="x.path">
                    <button
                      type="button"
                      class="focus-visible:ring-ring/50 -mx-1 rounded-sm px-1 py-0.5 text-left underline-offset-2 outline-none hover:underline focus-visible:ring-3"
                      @click="goto(x.path)"
                    >
                      <span class="font-medium">{{ x.spot.label }}</span
                      >：{{ x.message }}
                    </button>
                  </li>
                  <li v-for="g in general" :key="g" class="py-0.5">{{ g }}</li>
                </ul>
              </AlertDescription>
            </Alert>
          </div>
          <template v-if="section === 'rules'">
            <SourceMatchersSection
              v-model="doc.matchers"
              :errors="errors"
              :results="matcherResults"
            />
            <SourceFieldsSection
              ref="fieldsSec"
              v-model="doc.fields"
              v-model:identity-field="doc.identity_field"
              :matchers="doc.matchers"
              :errors="errors"
              :field-results="tr?.fields ?? {}"
            />
          </template>
          <template v-else-if="section === 'delivery'">
            <SourceOutputsSection
              v-model="doc.outputs"
              :fields="doc.fields"
              :errors="errors"
              :output-results="tr?.outputs ?? {}"
            />
            <SourceProbeSection
              v-model="probe"
              v-model:probe-on="probeOn"
              v-model:probe-interval-hours="doc.probe_interval_hours"
              :matchers="doc.matchers"
              :errors="errors"
              :has-sample="hasSample"
              :probing="probing"
              :probe-result="probeResult"
              @run-probe="tryRef?.runProbe()"
            />
          </template>
          <SourceBasicSection
            v-else-if="section === 'basic'"
            ref="basicSec"
            v-model="doc"
            :is-new="isNew"
            :errors="errors"
          />
        </div>
      </div>

      <aside
        class="min-h-0 overflow-y-auto"
        :class="sampleAside ? 'border-l' : section === 'sample' ? '' : 'hidden'"
      >
        <div class="p-4">
          <SourceTryPanel
            ref="tryPanel"
            :source-id="id"
            :draft-core="payloadCore"
            :matcher-uids="matcherUids"
            :loaded="loaded"
            :probe-on="probeOn"
            @update:result="tr = $event"
            @update:matcher-results="matcherResults = $event"
            @update:probe-result="probeResult = $event"
            @update:probing="probing = $event"
            @update:has-sample="hasSample = $event"
          />
        </div>
      </aside>
    </div>

    <template #footer-start>
      <ConfirmButton
        v-if="!isNew"
        title="删除来源？"
        description="将同时删除该来源的登录态与推送规则，订阅的 MITM 列表随之更新。此操作不可撤销。"
        confirm-text="删除"
        variant="outline"
        class="text-destructive hover:bg-destructive/10 hover:text-destructive"
        @confirm="remove"
        ><Trash2Icon /> 删除</ConfirmButton
      >
    </template>
    <template #footer>
      <Button variant="outline" @click="requestClose">取消</Button>
      <Button :disabled="saving || !loaded" @click="save"
        ><LoaderCircleIcon v-if="saving" class="animate-spin" /> 保存</Button
      >
    </template>
  </DialogShell>

  <SourceExportDialog
    :open="showExport"
    :source-id="id ? Number(id) : undefined"
    :draft-doc="payload()"
    :initial-version="originVersion"
    :is-dirty="dirty"
    can-save-first
    @close="showExport = false"
    @save-first="saveFromExport"
  />

  <AlertDialog v-model:open="confirmClose">
    <AlertDialogContent class="sm:max-w-md">
      <AlertDialogHeader class="flex flex-row items-start gap-3 text-left">
        <IconTile :icon="TriangleAlertIcon" tone="warning" />
        <div class="grid gap-1">
          <AlertDialogTitle>放弃未保存的修改？</AlertDialogTitle>
          <AlertDialogDescription>未保存的修改将丢失。</AlertDialogDescription>
        </div>
      </AlertDialogHeader>
      <AlertDialogFooter>
        <AlertDialogCancel>继续编辑</AlertDialogCancel>
        <AlertDialogAction @click="discard">放弃修改</AlertDialogAction>
      </AlertDialogFooter>
    </AlertDialogContent>
  </AlertDialog>
</template>
