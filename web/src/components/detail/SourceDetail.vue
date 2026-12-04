<script setup lang="ts">
import {
  CheckIcon,
  CopyIcon,
  ExternalLinkIcon,
  EyeIcon,
  EyeOffIcon,
  GitCompareArrowsIcon,
  HistoryIcon,
  LoaderCircleIcon,
  MoreHorizontalIcon,
  PencilIcon,
  PlayIcon,
  PlusIcon,
  RadarIcon,
  RefreshCwIcon,
  Share2Icon,
  Trash2Icon,
  TriangleAlertIcon,
  XIcon,
} from '@lucide/vue'
import { computed, nextTick, onUnmounted, reactive, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { toast } from 'vue-sonner'

import { api, ApiError, errorText } from '@/api'
import ConfirmButton from '@/components/ConfirmButton.vue'
import BindingEditDialog from '@/components/dialogs/BindingEditDialog.vue'
import EmptyState from '@/components/EmptyState.vue'
import EntityIcon from '@/components/EntityIcon.vue'
import ActivityList from '@/components/flow/ActivityList.vue'
import { clientName, itemKey } from '@/components/flow/inbox'
import InboxItem from '@/components/flow/InboxItem.vue'
import { bindingBadges, deviceBadges, destStates, expiryTone } from '@/components/flow/nodes'
import SourceAvatar from '@/components/SourceAvatar.vue'
import StatusBadge from '@/components/StatusBadge.vue'
import { Button } from '@/components/ui/button'
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuTrigger,
} from '@/components/ui/dropdown-menu'
import { Input } from '@/components/ui/input'
import { Skeleton } from '@/components/ui/skeleton'
import { copyText, expiryState, fmtAgo, fmtTime, fmtUntil, secondaryKey } from '@/format'
import { destMark, deviceMark, icons } from '@/lib/icons'
import type { Tone } from '@/lib/tone'
import { useInbox } from '@/stores/inbox'
import { useLive } from '@/stores/live'
import {
  type Batch,
  type Binding,
  bindingModes,
  type IdentityPush,
  type Lane,
  type LaneIdentity,
  type ProbeResult,
  type PushJob,
  pushErrored,
  pushStates,
  type Repo,
  type RepoItem,
  type SourceSummary,
  type SSEEvent,
  type Subscription,
  type Version,
} from '@/types'
import IdentityDialog from '@/views/IdentityDialog.vue'
import SourceDiffDialog from '@/views/sources/SourceDiffDialog.vue'
import SourceEditor from '@/views/sources/SourceEditor.vue'
import SourceExportDialog from '@/views/sources/SourceExportDialog.vue'
import SourceSetup from '@/views/sources/SourceSetup.vue'
import SubscriptionInstallDialog from '@/views/SubscriptionInstallDialog.vue'

import DetailSection from './DetailSection.vue'
import SummaryCells from './SummaryCells.vue'

// 来源详情：从设备订阅到目的地的完整链路。左栏展示身份、字段值与推送规则，右栏展示覆盖订阅、收集中的回传与最近记录。
// 地址带 ?edit=<分区> 打开读取规则编辑器，带 ?identity=<ID> 打开历史版本与审核弹窗，带 ?setup=1 展开内联接入清单。
// 左侧聚焦窄栏显示时（容器 focus 足够宽），覆盖该来源的订阅已列在栏内，详情不再重复展示。
const props = defineProps<{ id: number }>()
const emit = defineEmits<{ changed: []; focus: [kind: 'device', id: number]; title: [string] }>()

const route = useRoute()
const router = useRouter()
const live = useLive()
const inbox = useInbox()

const lane = ref<Lane | null>(null)
const loading = ref(true)
const notFound = ref(false)
const loadError = ref('')
let reqSeq = 0

// 内联接入清单：未完成接入或带 ?setup=1 时显示，支持手动展开、收起。
const setupPinned = ref(false)
const setupOpen = ref(false)
let setupInitialized = false

const setupIncomplete = computed(() => {
  const l = lane.value
  if (!l) return false
  return (
    l.devices.length === 0 ||
    l.devices.some((d) => d.outdated) ||
    l.bindings.length === 0 ||
    l.identities.length === 0
  )
})
const setupQuery = computed(() => route.query.setup === '1')
const setupVisible = computed(() => setupIncomplete.value || setupQuery.value || setupPinned.value)

async function load(quiet = false) {
  const seq = ++reqSeq
  if (!quiet) {
    loadError.value = ''
    notFound.value = false
    if (!lane.value) loading.value = true
  }
  try {
    const { data } = await api.get<Lane>(`/sources/${props.id}/lane`)
    if (seq !== reqSeq) return
    lane.value = data
    notFound.value = false
    loadError.value = ''
    emit('title', data.source.name)
    if (!setupInitialized) {
      setupInitialized = true
      setupOpen.value = setupQuery.value || data.identities.length === 0
    }
  } catch (e) {
    if (seq !== reqSeq) return
    if (e instanceof ApiError && e.status === 404) {
      lane.value = null
      notFound.value = true
      loadError.value = ''
    } else if (!lane.value) {
      loadError.value = errorText(e)
    } else if (!quiet) {
      toast.error(errorText(e))
    }
  } finally {
    if (seq === reqSeq) loading.value = false
  }
}

watch(setupQuery, (on) => {
  if (on) setupOpen.value = true
})

// 订阅实时事件流：收到与当前来源或覆盖订阅相关的事件，以及仓库更新通知时防抖刷新。
let sseTimer: ReturnType<typeof setTimeout> | undefined
function shouldRefreshForEvent(ev: SSEEvent): boolean {
  if (ev.source_id === props.id) return true
  if (ev.type === 'repo.update_available') return true
  if (ev.type.startsWith('subscription.')) {
    if (!ev.subscription_id || !lane.value) return true
    return lane.value.devices.some((d) => d.id === ev.subscription_id)
  }
  return false
}
const unsubLive = live.subscribe((ev) => {
  if (!shouldRefreshForEvent(ev)) return
  clearTimeout(sseTimer)
  sseTimer = setTimeout(() => {
    sseTimer = undefined
    void load(true)
  }, 200)
})
onUnmounted(() => {
  unsubLive()
  clearTimeout(sseTimer)
})

// 处理完一件事：自己刷新，同时通知外层刷新流向图与顶栏计数。
async function refresh() {
  await load(true)
  emit('changed')
}

const src = computed(() => lane.value?.source)
const batches = computed(() => lane.value?.batches ?? [])
const visibleItems = computed(() => inbox.visibleItems(lane.value?.items ?? []))
const editSection = computed(() =>
  typeof route.query.edit === 'string' && route.query.edit !== 'setup' ? route.query.edit : '',
)
const identityOpen = computed(() =>
  typeof route.query.identity === 'string' ? route.query.identity : '',
)
const setQuery = (q: Record<string, string | undefined>) =>
  router.replace({ query: { ...route.query, ...q } })

function toggleSetupCard() {
  if (setupVisible.value) {
    setupOpen.value = !setupOpen.value
  } else {
    setupPinned.value = true
    setupOpen.value = true
  }
}

// 编辑器删除来源后回到来源列表。用 replace 顶替当前历史记录，后退不会回到已删除来源的详情。
let removed = false
function onEditorSaved(sid: number) {
  if (sid) return void refresh()
  removed = true
  void router.replace('/sources')
}
function onEditorClose() {
  if (!removed) void setQuery({ edit: undefined })
}

const summary = computed(() => {
  const s = src.value
  const l = lane.value
  if (!s || !l) return []
  const failed = l.bindings.filter((b) => b.state === 'failed').length
  const pushed = l.bindings
    .map((b) => b.last_at)
    .filter((x): x is string => !!x)
    .sort()
    .pop()
  return [
    {
      label: '身份',
      value: `${s.identities} 个`,
      sub: s.pending_review ? `${s.pending_review} 个值待审核` : undefined,
    },
    {
      label: '最早过期',
      value: s.expires_at ? fmtUntil(s.expires_at) : '—',
      tone: expiryTone(s.expires_at),
    },
    { label: '最近回传', value: fmtAgo(s.last_seen_at) },
    {
      label: '推送规则',
      value: `${l.bindings.length} 条`,
      sub: failed ? `${failed} 条失败` : pushed ? `最近 ${fmtAgo(pushed)}` : undefined,
      tone: failed ? ('danger' as const) : undefined,
    },
  ]
})

// ---- 就地查看原值与复制（按版本 ID 缓存，重复切换或复制不产生重复审计记录） ----
const revealed = reactive<Record<number, string>>({})
const shownIds = reactive<Record<number, boolean>>({})
const revealingId = ref(0)
const inflightReveal = new Map<number, Promise<string>>()

async function ensureRevealed(v: Version): Promise<string> {
  if (!v.masked) return v.value
  if (revealed[v.id] !== undefined) return revealed[v.id]!
  let req = inflightReveal.get(v.id)
  if (!req) {
    req = api
      .post<{ value: string }>(`/versions/${v.id}/reveal`, {})
      .then((res) => {
        revealed[v.id] = res.data.value
        return res.data.value
      })
      .finally(() => {
        inflightReveal.delete(v.id)
      })
    inflightReveal.set(v.id, req)
  }
  return req
}

async function toggleReveal(v: Version) {
  if (shownIds[v.id]) {
    shownIds[v.id] = false
    return
  }
  revealingId.value = v.id
  try {
    await ensureRevealed(v)
    shownIds[v.id] = true
  } catch (e) {
    toast.error(errorText(e))
  } finally {
    if (revealingId.value === v.id) revealingId.value = 0
  }
}

async function copyFieldValue(v: Version) {
  revealingId.value = v.id
  try {
    const val = await ensureRevealed(v)
    await copyText(val)
    toast.success('已复制原值')
  } catch (e) {
    toast.error(errorText(e))
  } finally {
    if (revealingId.value === v.id) revealingId.value = 0
  }
}

function shownValue(v: Version): string {
  return shownIds[v.id] && revealed[v.id] !== undefined ? revealed[v.id]! : v.value
}

// ---- 身份备注编辑、主动有效性检测与删除 ----
const busy = ref('')
const editingNoteId = ref<number | null>(null)
const editingNoteText = ref('')

async function startEditNote(a: LaneIdentity) {
  editingNoteId.value = a.id
  editingNoteText.value = a.note ?? ''
  await nextTick()
  document.getElementById(`identity-note-${a.id}`)?.focus()
}

function cancelEditNote() {
  editingNoteId.value = null
  editingNoteText.value = ''
}

watch(
  () => props.id,
  () => {
    lane.value = null
    notFound.value = false
    loadError.value = ''
    loading.value = true
    setupPinned.value = false
    setupInitialized = false
    setupOpen.value = setupQuery.value
    cancelEditNote()
    for (const k of Object.keys(shownIds)) delete shownIds[Number(k)]
    void load()
  },
  { immediate: true },
)

// 兼容旧的 ?edit=setup 地址，转为展开内联接入清单。
watch(
  () => route.query.edit,
  (v) => {
    if (v === 'setup') {
      void setQuery({ edit: undefined, setup: '1' })
    }
  },
  { immediate: true },
)

async function saveNote(a: LaneIdentity) {
  const note = editingNoteText.value.trim()
  if (note === (a.note ?? '')) {
    cancelEditNote()
    return
  }
  busy.value = `note-${a.id}`
  try {
    await api.patch(`/identities/${a.id}`, { note })
    toast.success('已保存备注')
    cancelEditNote()
    await refresh()
  } catch (e) {
    toast.error(errorText(e))
  } finally {
    busy.value = ''
  }
}

async function deleteIdentity(a: LaneIdentity) {
  busy.value = `del-ident-${a.id}`
  try {
    await api.delete(`/identities/${a.id}`)
    toast.success('已删除身份')
    await refresh()
  } catch (e) {
    toast.error(errorText(e))
  } finally {
    busy.value = ''
  }
}

function probeBadge(a: LaneIdentity): { label: string; tone: Tone } | null {
  if (a.probe_status === 'valid') return { label: '有效', tone: 'success' }
  if (a.probe_status === 'invalid') return { label: '已失效', tone: 'danger' }
  if (a.probe_status === 'error') return { label: '检测异常', tone: 'warning' }
  return null
}

function probeMessageClass(status?: string): string {
  if (status === 'invalid') return 'text-destructive'
  if (status === 'error') return 'text-warning'
  return 'text-muted-foreground'
}

async function probeIdentity(a: LaneIdentity) {
  busy.value = `probe-${a.id}`
  try {
    const { data } = await api.post<ProbeResult>(`/identities/${a.id}/probe`, {})
    const latency = `${data.duration_ms} ms`
    if (data.status === 'valid') {
      toast.success(`有效性检测通过（${latency}）`, { description: data.message || undefined })
    } else if (data.status === 'invalid') {
      toast.error(`登录态已失效（${latency}）`, { description: data.message || undefined })
    } else {
      toast.warning(`检测异常（${latency}）`, { description: data.message || undefined })
    }
    await refresh()
  } catch (e) {
    toast.error(errorText(e))
  } finally {
    busy.value = ''
  }
}

// ---- 推送与推送规则就地弹窗 ----
const bindingDialogOpen = ref(false)
const editingBinding = ref<Binding | null>(null)

function openNewBinding() {
  editingBinding.value = null
  bindingDialogOpen.value = true
}

async function openEditBinding(bindingId: number) {
  busy.value = `edit-binding-${bindingId}`
  try {
    const { data } = await api.get<Binding[]>('/bindings')
    const target = data.find((x) => x.id === bindingId) ?? null
    if (!target) {
      toast.error('推送规则不存在')
      return
    }
    editingBinding.value = target
    bindingDialogOpen.value = true
  } catch (e) {
    toast.error(errorText(e))
  } finally {
    busy.value = ''
  }
}

async function pushNow(p: IdentityPush, identityID: number) {
  busy.value = `push-${p.binding_id}-${identityID}`
  try {
    const { data } = await api.post<PushJob>('/pushes', {
      binding_id: p.binding_id,
      identity_id: p.mode === 'per_identity' ? identityID : null,
    })
    if (data.status === 'success') toast.success(`已推送至 ${p.destination_name}`)
    else
      toast.error(
        `推送失败：${data.last_error || pushStates[data.status === 'queued' ? 'retrying' : 'failed'].label}`,
      )
    await refresh()
  } catch (e) {
    toast.error(errorText(e))
  } finally {
    busy.value = ''
  }
}

async function retry(pushID: number, dest: string) {
  busy.value = `retry-${pushID}`
  try {
    const { data } = await api.post<PushJob>(`/pushes/${pushID}/retry`, {})
    if (data.status === 'success') toast.success(`已推送至 ${dest}`)
    else toast.error(`推送失败：${data.last_error || '等待自动重试'}`)
    await refresh()
  } catch (e) {
    toast.error(errorText(e))
  } finally {
    busy.value = ''
  }
}

function pushState(p: IdentityPush) {
  if (!p.enabled) return { label: '已停用', tone: 'neutral' as const }
  if (!p.last) return destStates.none!
  const st =
    p.last.status === 'queued' && p.last.last_error
      ? 'retrying'
      : p.last.status === 'running'
        ? 'queued'
        : p.last.status
  return pushStates[st]
}

// ---- 订阅安装引导、仓库差异对比与导出分享就地弹窗 ----
const installSub = ref<Subscription | null>(null)
const installSources = ref<SourceSummary[]>([])
const exportOpen = ref(false)
const diffState = ref<{ open: boolean; repo: Repo | null; item: RepoItem | null }>({
  open: false,
  repo: null,
  item: null,
})
const openingDiff = ref(false)

async function openInstall(subId: number) {
  try {
    const [subRes, srcRes] = await Promise.all([
      api.get<Subscription>(`/subscriptions/${subId}`),
      installSources.value.length
        ? Promise.resolve({ data: installSources.value })
        : api.get<SourceSummary[]>('/sources'),
    ])
    installSources.value = srcRes.data
    installSub.value = subRes.data
  } catch (e) {
    toast.error(errorText(e))
  }
}

async function openDiff(repoId: number, key: string) {
  if (openingDiff.value) return
  openingDiff.value = true
  try {
    const sourceKey = key || src.value?.key || ''
    if (!sourceKey) {
      toast.error('缺少来源标识')
      return
    }
    const [reposRes, itemRes] = await Promise.all([
      api.get<Repo[]>('/repos'),
      api.get<RepoItem>(`/repos/${repoId}/items/${encodeURIComponent(sourceKey)}`),
    ])
    const repo = reposRes.data.find((r) => r.id === repoId) ?? null
    if (!repo) {
      toast.error('未找到对应仓库')
      return
    }
    diffState.value = { open: true, repo, item: itemRes.data }
  } catch (e) {
    toast.error(errorText(e))
  } finally {
    openingDiff.value = false
  }
}

function openOriginDiff() {
  const origin = lane.value?.origin
  if (!origin?.repo_id || !src.value) return
  void openDiff(origin.repo_id, src.value.key)
}

function openDiffFromItem(_sourceId: number, repoId: number, key: string) {
  void openDiff(repoId, key || src.value?.key || '')
}

// ---- 收集中的回传 ----
async function processBatch(b: Batch) {
  busy.value = `batch-${b.id}`
  try {
    await api.post(`/batches/${b.id}/process`, {})
    toast.success('已处理')
    await refresh()
  } catch (e) {
    toast.error(errorText(e))
  } finally {
    busy.value = ''
  }
}

const identityLabel = (key: string) => (key === 'default' ? '默认身份' : key)

function fieldExpiryClass(v?: string | null) {
  const st = expiryState(v)
  if (st === 'expired') return 'text-destructive'
  if (st === 'expiring') return 'text-warning'
  return 'text-muted-foreground'
}

function fieldExpiryText(v?: string | null) {
  if (!v || v.startsWith('0001-')) return ''
  if (expiryState(v) === 'expired') return '已过期'
  const until = fmtUntil(v)
  if (until === '—') return ''
  return until === '已过期' ? '已过期' : `${until}过期`
}
</script>

<template>
  <EmptyState
    v-if="notFound"
    :icon="icons.source"
    title="来源不存在"
    description="该来源可能已被删除，或访问地址中的标识无效。"
  >
    <Button variant="outline" @click="load()"><RefreshCwIcon /> 重新加载</Button>
    <Button @click="router.push('/')">返回总览</Button>
  </EmptyState>
  <EmptyState
    v-else-if="loadError && !lane"
    :icon="TriangleAlertIcon"
    title="加载失败"
    :description="loadError"
  >
    <Button @click="load()"><RefreshCwIcon /> 重新加载</Button>
    <Button variant="outline" @click="router.push('/')">返回总览</Button>
  </EmptyState>
  <div v-else-if="loading || !lane || !src" class="grid grid-cols-1 gap-4">
    <Skeleton class="h-16" />
    <Skeleton class="h-20" />
    <Skeleton class="h-64" />
  </div>
  <div v-else class="grid grid-cols-1 gap-6">
    <header class="flex flex-wrap items-start gap-x-4 gap-y-3">
      <SourceAvatar :name="src.name" :skey="src.key" :disabled="!src.enabled" size="lg" />
      <div class="min-w-0 flex-1">
        <h1 class="flex flex-wrap items-center gap-2 text-xl font-semibold">
          {{ src.name }}
          <StatusBadge v-if="!src.enabled" tone="neutral" dot>已停用</StatusBadge>
          <StatusBadge v-if="lane.review === 'manual'" tone="warning" dot>人工审核</StatusBadge>
          <StatusBadge v-if="lane.probe" tone="info" dot>有效性检测</StatusBadge>
          <StatusBadge v-if="lane.origin?.latest_version" tone="warning" dot>
            有更新 v{{ lane.origin.latest_version }}
          </StatusBadge>
        </h1>
        <div class="text-muted-foreground mt-0.5 flex flex-wrap items-center gap-x-2 text-sm">
          <span class="font-mono">{{ src.key }}</span>
          <span v-if="lane.origin?.version" class="font-mono text-xs"
            >v{{ lane.origin.version }}</span
          >
          <span v-if="lane.origin?.repo_name" class="text-xs"
            >· 出自 {{ lane.origin.repo_name }}</span
          >
          <span v-if="lane.origin?.local_modified" class="text-warning text-xs">· 本地已修改</span>
          <a
            v-if="lane.origin?.readme_url"
            :href="lane.origin.readme_url"
            target="_blank"
            rel="noopener"
            class="text-primary inline-flex items-center gap-0.5 text-xs underline-offset-2 hover:underline"
            ><ExternalLinkIcon class="size-3" /> 查看仓库说明</a
          >
          <button
            v-if="
              lane.origin?.repo_id && (lane.origin.latest_version || lane.origin.local_modified)
            "
            type="button"
            class="text-primary inline-flex items-center gap-0.5 text-xs underline-offset-2 hover:underline disabled:opacity-50"
            :disabled="openingDiff"
            @click="openOriginDiff"
          >
            <LoaderCircleIcon v-if="openingDiff" class="size-3 animate-spin" />
            <GitCompareArrowsIcon v-else class="size-3" />
            {{ lane.origin.latest_version ? '查看更新' : '查看差异' }}
          </button>
        </div>
      </div>
      <div class="flex w-full flex-wrap gap-2 sm:w-auto">
        <Button variant="outline" size="sm" @click="toggleSetupCard"
          ><component :is="icons.checklist" /> 接入清单</Button
        >
        <Button size="sm" @click="setQuery({ edit: 'rules' })"><PencilIcon /> 编辑读取规则</Button>
        <DropdownMenu>
          <DropdownMenuTrigger as-child>
            <Button variant="outline" size="icon-sm" aria-label="更多操作" title="更多">
              <MoreHorizontalIcon />
            </Button>
          </DropdownMenuTrigger>
          <DropdownMenuContent align="end">
            <DropdownMenuItem @select="exportOpen = true">
              <Share2Icon /> 导出与分享
            </DropdownMenuItem>
          </DropdownMenuContent>
        </DropdownMenu>
      </div>
    </header>

    <SourceSetup
      v-if="setupVisible"
      v-model:open="setupOpen"
      :lane="lane"
      @changed="refresh"
      @install="openInstall"
      @add-binding="openNewBinding"
    />

    <SummaryCells :cells="summary" />

    <section
      v-if="visibleItems.length"
      class="bg-card grid grid-cols-1 gap-3 rounded-lg border p-4"
      aria-label="相关待处理事项"
    >
      <h2 class="text-muted-foreground text-xs">相关待处理事项</h2>
      <div
        v-for="it in visibleItems"
        :key="itemKey(it)"
        class="border-b pb-3 last:border-b-0 last:pb-0"
      >
        <InboxItem
          :item="it"
          @done="refresh"
          @dismiss="inbox.dismiss(it)"
          @install="openInstall"
          @diff="openDiffFromItem"
        />
      </div>
    </section>

    <div class="grid grid-cols-1 gap-8 @3xl:grid-cols-[minmax(0,1.25fr)_minmax(0,1fr)]">
      <div class="grid grid-cols-1 content-start gap-8">
        <DetailSection title="身份与当前值" aside="敏感值仅显示首尾字符">
          <p v-if="!lane.identities.length" class="text-muted-foreground text-sm">
            暂无回传。设备安装订阅并打开对应 App 后，登录态将自动回传。
          </p>
          <article
            v-for="a in lane.identities"
            :key="a.id"
            class="bg-card grid grid-cols-1 gap-3 rounded-lg border p-4"
          >
            <div class="flex flex-wrap items-center gap-2">
              <div
                v-if="editingNoteId === a.id"
                class="flex min-w-0 flex-1 flex-wrap items-center gap-1.5"
              >
                <Input
                  :id="`identity-note-${a.id}`"
                  v-model="editingNoteText"
                  maxlength="128"
                  class="h-8 w-44 text-sm sm:w-56"
                  placeholder="备注名，如 主力账号"
                  aria-label="身份备注"
                  @keydown.enter.prevent="saveNote(a)"
                  @keydown.esc.stop.prevent="cancelEditNote()"
                />
                <Button
                  size="icon-sm"
                  :disabled="busy === `note-${a.id}`"
                  aria-label="保存备注"
                  title="保存备注"
                  @click="saveNote(a)"
                >
                  <LoaderCircleIcon v-if="busy === `note-${a.id}`" class="animate-spin" />
                  <CheckIcon v-else />
                </Button>
                <Button
                  variant="ghost"
                  size="icon-sm"
                  aria-label="取消编辑"
                  title="取消编辑"
                  @click="cancelEditNote"
                >
                  <XIcon />
                </Button>
              </div>
              <template v-else>
                <h3
                  class="font-medium break-all"
                  :class="!a.note && a.key !== 'default' && 'font-mono'"
                >
                  {{ a.note || identityLabel(a.key) }}
                </h3>
                <span
                  v-if="a.note"
                  class="text-muted-foreground text-xs"
                  :class="a.key !== 'default' && 'font-mono'"
                >
                  {{ identityLabel(a.key) }}
                </span>
                <Button
                  variant="ghost"
                  size="icon-sm"
                  aria-label="编辑备注"
                  title="编辑备注"
                  :disabled="!!busy"
                  @click="startEditNote(a)"
                >
                  <PencilIcon />
                </Button>
              </template>
              <StatusBadge v-if="a.fields.some((f) => f.pending)" tone="warning" dot
                >{{ a.fields.reduce((n, f) => n + f.pending, 0) }} 个值待审核</StatusBadge
              >
              <StatusBadge
                v-if="probeBadge(a)"
                :tone="probeBadge(a)!.tone"
                dot
                :title="a.probe_checked_at ? `最近检测 ${fmtTime(a.probe_checked_at)}` : undefined"
              >
                {{ probeBadge(a)!.label }}
              </StatusBadge>
              <span class="text-muted-foreground text-xs" :title="fmtTime(a.last_seen_at)"
                >最近回传 {{ fmtAgo(a.last_seen_at) }}</span
              >
              <div class="ml-auto flex flex-wrap items-center gap-1">
                <Button
                  v-if="lane.probe"
                  variant="outline"
                  size="sm"
                  :disabled="!!busy"
                  @click="probeIdentity(a)"
                >
                  <LoaderCircleIcon v-if="busy === `probe-${a.id}`" class="animate-spin" />
                  <RadarIcon v-else /> 立即检测
                </Button>
                <Button variant="ghost" size="sm" @click="setQuery({ identity: String(a.id) })"
                  ><HistoryIcon /> 历史与审核</Button
                >
                <ConfirmButton
                  title="删除身份？"
                  description="将删除该身份及其全部历史版本与未执行的推送任务。此操作不可撤销。"
                  confirm-text="删除"
                  variant="ghost"
                  size="icon-sm"
                  class="text-muted-foreground hover:bg-destructive/10 hover:text-destructive"
                  aria-label="删除身份"
                  :disabled="!!busy"
                  @confirm="deleteIdentity(a)"
                >
                  <Trash2Icon />
                </ConfirmButton>
              </div>
            </div>

            <p
              v-if="a.probe_status && a.probe_message"
              class="text-xs [overflow-wrap:anywhere]"
              :class="probeMessageClass(a.probe_status)"
            >
              有效性检测：{{ a.probe_message
              }}<template v-if="a.probe_checked_at"> · {{ fmtAgo(a.probe_checked_at) }}</template>
            </p>

            <dl class="grid grid-cols-1 gap-2 text-sm">
              <div
                v-for="f in a.fields"
                :key="f.key"
                class="grid grid-cols-1 gap-1 sm:grid-cols-[minmax(0,8rem)_minmax(0,1fr)_auto] sm:items-center sm:gap-3"
              >
                <dt class="text-muted-foreground min-w-0">
                  <span class="block truncate">{{ f.name || f.key }}</span>
                  <span
                    v-if="secondaryKey(f.name, f.key)"
                    class="block truncate font-mono text-xs"
                    >{{ f.key }}</span
                  >
                </dt>
                <dd class="min-w-0 font-mono [overflow-wrap:anywhere]">
                  {{ f.current ? shownValue(f.current) : '—' }}
                </dd>
                <dd class="flex shrink-0 items-center gap-1">
                  <span
                    v-if="fieldExpiryText(f.current?.expires_at)"
                    class="mr-1 text-xs whitespace-nowrap"
                    :class="fieldExpiryClass(f.current?.expires_at)"
                  >
                    {{ fieldExpiryText(f.current?.expires_at) }}
                  </span>
                  <template v-if="f.current">
                    <Button
                      v-if="f.current.masked"
                      variant="ghost"
                      size="icon-sm"
                      :disabled="revealingId === f.current.id"
                      :aria-label="shownIds[f.current.id] ? '隐藏原值' : '显示原值'"
                      :title="shownIds[f.current.id] ? '隐藏原值' : '显示原值'"
                      @click="toggleReveal(f.current)"
                    >
                      <EyeOffIcon v-if="shownIds[f.current.id]" />
                      <EyeIcon v-else />
                    </Button>
                    <Button
                      variant="ghost"
                      size="icon-sm"
                      :disabled="revealingId === f.current.id"
                      :aria-label="`复制${f.name || f.key}的原值`"
                      title="复制原值"
                      @click="copyFieldValue(f.current)"
                    >
                      <CopyIcon />
                    </Button>
                  </template>
                </dd>
              </div>
            </dl>
            <ul v-if="a.pushes.length" class="grid grid-cols-1 gap-1.5 border-t pt-3">
              <li
                v-for="p in a.pushes"
                :key="p.binding_id"
                class="grid grid-cols-[minmax(0,1fr)_auto] items-center gap-x-2 text-sm"
              >
                <span class="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1">
                  <EntityIcon :mark="destMark(p.destination_kind)" size="xs" />
                  <span class="min-w-0 [overflow-wrap:anywhere]">{{ p.destination_name }}</span>
                  <StatusBadge :tone="pushState(p).tone" dot>{{ pushState(p).label }}</StatusBadge>
                  <span v-if="p.last" class="text-muted-foreground text-xs">{{
                    fmtAgo(p.last.finished_at ?? p.last.created_at)
                  }}</span>
                </span>
                <Button
                  v-if="p.enabled"
                  variant="ghost"
                  size="sm"
                  :disabled="!!busy"
                  @click="pushNow(p, a.id)"
                >
                  <LoaderCircleIcon
                    v-if="busy === `push-${p.binding_id}-${a.id}`"
                    class="animate-spin"
                  /><component :is="icons.push" v-else /> 手动推送
                </Button>
                <span
                  v-if="p.last?.last_error && p.last.status !== 'success'"
                  class="col-span-2 pl-5 text-xs [overflow-wrap:anywhere]"
                  :class="pushErrored(p.last) ? 'text-destructive' : 'text-muted-foreground'"
                  >{{ p.last.last_error }}</span
                >
              </li>
            </ul>
          </article>
        </DetailSection>

        <DetailSection title="推送规则">
          <template #aside>
            <Button variant="outline" size="sm" @click="openNewBinding">
              <PlusIcon /> 添加推送规则
            </Button>
          </template>
          <p v-if="!lane.bindings.length" class="text-muted-foreground text-sm">
            暂无推送规则。登录态仅保存在 Ferry 中，不推送至任何目的地。
          </p>
          <!-- 整行可点：目的地名的 ::after 铺满一行，操作按钮与出错原因叠在上面（relative z-10） -->
          <ul v-else class="bg-card divide-y overflow-hidden rounded-lg border">
            <li
              v-for="b in lane.bindings"
              :key="b.id"
              class="has-[[data-row-link]:hover]:bg-accent/50 has-[[data-row-link]:focus-visible]:ring-ring/50 relative flex flex-wrap items-center gap-2 p-3 has-[[data-row-link]:focus-visible]:ring-3 has-[[data-row-link]:focus-visible]:ring-inset"
            >
              <EntityIcon :mark="destMark(b.destination_kind)" size="xs" />
              <button
                type="button"
                data-row-link
                class="text-left font-medium outline-none after:absolute after:inset-0"
                @click="router.push(`/destinations/${b.destination_id}`)"
              >
                {{ b.destination_name }}
              </button>
              <span class="text-muted-foreground text-xs">{{
                bindingModes[b.mode as keyof typeof bindingModes] ?? b.mode
              }}</span>
              <StatusBadge v-for="x in bindingBadges(b)" :key="x.label" :tone="x.tone" dot>{{
                x.label
              }}</StatusBadge>
              <span v-if="b.last_at" class="text-muted-foreground text-xs">{{
                fmtAgo(b.last_at)
              }}</span>
              <div class="relative z-10 ml-auto flex items-center gap-1">
                <Button
                  v-if="b.push_id && (b.state === 'failed' || b.state === 'retrying')"
                  size="sm"
                  :disabled="!!busy"
                  @click="retry(b.push_id, b.destination_name)"
                >
                  <RefreshCwIcon :class="busy === `retry-${b.push_id}` && 'animate-spin'" />
                  立即重试
                </Button>
                <Button
                  variant="ghost"
                  size="icon-sm"
                  aria-label="编辑推送规则"
                  title="编辑推送规则"
                  :disabled="!!busy"
                  @click.stop="openEditBinding(b.id)"
                >
                  <PencilIcon />
                </Button>
              </div>
              <p
                v-if="b.last_error && (b.state === 'failed' || b.state === 'retrying')"
                class="text-destructive relative z-10 w-full text-sm break-words"
              >
                {{ b.last_error }}
              </p>
            </li>
          </ul>
        </DetailSection>
      </div>

      <div class="grid grid-cols-1 content-start gap-8">
        <DetailSection
          title="覆盖此来源的订阅"
          :aside="`${lane.devices.length} 台`"
          class="@4xl/focus:hidden"
        >
          <p v-if="!lane.devices.length" class="text-muted-foreground text-sm">
            暂无覆盖此来源的订阅。
          </p>
          <ul v-else class="bg-card divide-y rounded-lg border">
            <li v-for="d in lane.devices" :key="d.id">
              <button
                type="button"
                class="hover:bg-accent/50 flex w-full flex-wrap items-center gap-2 p-3 text-left"
                @click="emit('focus', 'device', d.id)"
              >
                <EntityIcon :mark="deviceMark(d.client)" size="xs" />
                <span class="font-medium">{{ d.name }}</span>
                <span class="text-muted-foreground text-xs">{{ clientName(d.client) }}</span>
                <StatusBadge v-for="b in deviceBadges(d)" :key="b.label" :tone="b.tone" dot>{{
                  b.label
                }}</StatusBadge>
                <span v-if="d.last_seen_at" class="text-muted-foreground ml-auto text-xs"
                  >最近连接 {{ fmtAgo(d.last_seen_at) }}</span
                >
              </button>
            </li>
          </ul>
        </DetailSection>

        <DetailSection v-if="batches.length" title="收集中的回传" aside="待其余字段到齐后统一处理">
          <ul class="bg-card divide-y rounded-lg border">
            <li
              v-for="b in batches"
              :key="b.id"
              class="flex flex-wrap items-center gap-2 p-3 text-sm"
            >
              <span>来自 {{ b.subscription_name }}</span>
              <span class="text-muted-foreground text-xs">{{ fmtAgo(b.created_at) }}</span>
              <span v-if="b.missing.length" class="text-muted-foreground w-full text-xs"
                >缺少 {{ b.missing.join('、') }}</span
              >
              <Button
                variant="outline"
                size="sm"
                class="ml-auto"
                :disabled="!!busy"
                @click="processBatch(b)"
                ><PlayIcon /> 立即处理</Button
              >
            </li>
          </ul>
        </DetailSection>

        <DetailSection title="最近记录">
          <template #aside>
            <router-link
              :to="{ path: '/activity', query: { source: src.key } }"
              class="text-primary text-sm underline-offset-2 hover:underline max-md:relative max-md:-my-3 max-md:-mr-2 max-md:flex max-md:min-h-11 max-md:items-center max-md:px-2"
              >全部记录</router-link
            >
          </template>
          <p v-if="!lane.recent.length" class="text-muted-foreground text-sm">暂无记录。</p>
          <ActivityList v-else :items="lane.recent" compact />
        </DetailSection>
      </div>
    </div>
  </div>

  <SourceEditor
    v-if="editSection"
    :id="String(id)"
    :key="`edit-${id}`"
    :initial-section="editSection"
    @close="onEditorClose"
    @saved="onEditorSaved"
  />
  <IdentityDialog
    v-if="identityOpen"
    :id="identityOpen"
    :key="`identity-${identityOpen}`"
    :source-enabled="src?.enabled"
    @close="setQuery({ identity: undefined })"
    @changed="refresh"
  />
  <BindingEditDialog
    v-if="src"
    v-model:open="bindingDialogOpen"
    :binding="editingBinding"
    :preset-source-id="src.id"
    @saved="refresh"
  />
  <SubscriptionInstallDialog
    :subscription="installSub"
    :sources="installSources"
    @close="installSub = null"
    @updated="
      (s) => {
        installSub = s
        void refresh()
      }
    "
  />
  <SourceDiffDialog
    :open="diffState.open"
    :repo="diffState.repo"
    :item="diffState.item"
    @close="diffState = { open: false, repo: null, item: null }"
    @updated="refresh"
  />
  <SourceExportDialog
    v-if="src"
    :open="exportOpen"
    :source-id="src.id"
    @close="exportOpen = false"
  />
</template>
