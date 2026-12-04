<script setup lang="ts">
import {
  ActivityIcon,
  CheckCheckIcon,
  DownloadIcon,
  RefreshCwIcon,
  ScrollTextIcon,
} from '@lucide/vue'
import { computed, onMounted, onUnmounted, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { toast } from 'vue-sonner'

import { api, errorText } from '@/api'
import EmptyState from '@/components/EmptyState.vue'
import HintText from '@/components/HintText.vue'
import ListSkeleton from '@/components/ListSkeleton.vue'
import PageHeader from '@/components/PageHeader.vue'
import StatusBadge from '@/components/StatusBadge.vue'
import { Button } from '@/components/ui/button'
import { NativeSelect, NativeSelectOption } from '@/components/ui/native-select'
import { Switch } from '@/components/ui/switch'
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs'
import { fmtAgo, fmtTime } from '@/format'
import { icons } from '@/lib/icons'
import type { Tone } from '@/lib/tone'
import { useLive } from '@/stores/live'
import { useOverview } from '@/stores/overview'
import {
  type ActivityItem,
  type ActivityPage,
  type Destination,
  type PushJob,
  pushStateOf,
  pushStates,
  type SourceSummary,
} from '@/types'

import AuditList from './settings/AuditList.vue'

type ActivityResponse = ActivityPage & {
  next_before?: string | null
}

// 统一记录页：「同步与推送」汇总回传、审核、推送与通知，「审计日志」记录完整安全审计。
// 筛选条件保存在 URL 查询参数中（?tab=、?type=、?source=、?destination=、?result=），刷新与分享链接时保留。
const route = useRoute()
const router = useRouter()
const overview = useOverview()

const validTypes = ['ingest', 'review', 'push', 'notify'] as const

const tab = computed({
  get: () => (route.query.tab === 'audit' ? 'audit' : 'timeline'),
  set: (v) => void router.replace({ query: v === 'audit' ? { tab: 'audit' } : {} }),
})

const eventType = computed({
  get: () => {
    const raw = typeof route.query.type === 'string' ? route.query.type : ''
    if (raw === 'sync') return 'ingest'
    return (validTypes as readonly string[]).includes(raw) ? raw : ''
  },
  set: (v: string) => {
    void router.replace({
      query: {
        ...route.query,
        type: v || undefined,
        ...(v && v !== 'push' ? { destination: undefined } : {}),
      },
    })
  },
})

const rawSource = computed(() => (typeof route.query.source === 'string' ? route.query.source : ''))
const source = computed({
  get: () => {
    const raw = rawSource.value
    if (!raw) return ''
    if (/^\d+$/.test(raw)) {
      return sources.value.find((s) => String(s.id) === raw)?.key ?? raw
    }
    return raw
  },
  set: (v: string) => void router.replace({ query: { ...route.query, source: v || undefined } }),
})

const destination = computed({
  get: () =>
    typeof route.query.destination === 'string' && /^\d+$/.test(route.query.destination)
      ? route.query.destination
      : '',
  set: (v: string) => {
    void router.replace({
      query: {
        ...route.query,
        destination: v || undefined,
        ...(v && eventType.value && eventType.value !== 'push' ? { type: undefined } : {}),
      },
    })
  },
})

const problems = computed({
  get: () => route.query.result === 'problem',
  set: (v: boolean) =>
    void router.replace({ query: { ...route.query, result: v ? 'problem' : undefined } }),
})

const hasFilter = computed(() =>
  Boolean(eventType.value || rawSource.value || destination.value || problems.value),
)

function clearFilters() {
  void router.replace({ query: tab.value === 'audit' ? { tab: 'audit' } : {} })
}

const sources = ref<SourceSummary[]>([])
const destinations = ref<Destination[]>([])

const sourcesLoaded = api
  .get<SourceSummary[]>('/sources')
  .then((r) => {
    sources.value = r.data
  })
  .catch(() => {
    // 拉取来源列表失败时仅缺少筛选项
  })

void api
  .get<Destination[]>('/destinations')
  .then((r) => {
    destinations.value = r.data
  })
  .catch(() => {
    // 拉取目的地列表失败时仅缺少筛选项
  })

async function sourceID(v: string): Promise<string> {
  if (/^\d+$/.test(v)) return v
  await sourcesLoaded
  const id = sources.value.find((s) => s.key === v)?.id
  return id ? String(id) : ''
}

const items = ref<ActivityItem[] | null>(null)
const nextCursor = ref<string | null>(null)
const nextBefore = ref<string | null>(null)
const hasMore = computed(() => Boolean(nextCursor.value || nextBefore.value))
const loading = ref(false)
let loadSeq = 0

async function load(append = false) {
  const seq = ++loadSeq
  loading.value = true
  try {
    const params: Record<string, string> = {}
    if (eventType.value) params.type = eventType.value
    if (rawSource.value) {
      const id = await sourceID(rawSource.value)
      if (id) params.source = id
    }
    if (destination.value) params.destination = destination.value
    if (problems.value) params.result = 'problem'
    if (append) {
      if (nextCursor.value) params.cursor = nextCursor.value
      else if (nextBefore.value) params.before = nextBefore.value
    }
    const { data } = await api.get<ActivityResponse>('/activity', { params })
    if (seq !== loadSeq) return
    items.value = append && items.value ? [...items.value, ...data.items] : data.items
    nextCursor.value = data.next_cursor || null
    nextBefore.value = data.next_before || data.next || null
  } catch (e) {
    if (seq !== loadSeq) return
    toast.error(errorText(e))
  } finally {
    if (seq === loadSeq) loading.value = false
  }
}

watch([eventType, rawSource, destination, problems], () => {
  if (tab.value !== 'timeline') return
  items.value = null
  nextCursor.value = null
  nextBefore.value = null
  void load()
})

watch(tab, (v) => {
  if (v === 'timeline' && items.value === null) {
    void load()
  }
})

// 行内立即重试失败或等待重试的推送任务。
const retryingId = ref(0)
function canRetry(it: ActivityItem): boolean {
  return (
    it.kind === 'push' &&
    Boolean(it.push_id) &&
    Boolean(it.destination_id) &&
    (it.outcome === 'failure' || it.outcome === 'warning')
  )
}

async function retryPush(it: ActivityItem) {
  if (!it.push_id) return
  retryingId.value = it.push_id
  try {
    const job = (await api.post<PushJob>(`/pushes/${it.push_id}/retry`, {})).data
    const state = pushStateOf(job)
    if (state === 'success') toast.success('推送成功')
    else if (state === 'failed' || state === 'retrying')
      toast.error(`推送失败：${job.last_error ?? ''}`)
    else toast.info(`推送状态：${pushStates[state].label}`)
    await Promise.all([load(), overview.load()])
  } catch (e) {
    toast.error(errorText(e))
  } finally {
    retryingId.value = 0
  }
}

const kindIcons = {
  sync: DownloadIcon,
  review: CheckCheckIcon,
  push: icons.push,
  notify: icons.notify,
}

const outcomeMeta: Record<string, { dot: string; label: string; badge?: Tone }> = {
  success: { dot: 'bg-success', label: '成功' },
  warning: { dot: 'bg-warning', label: '异常', badge: 'warning' },
  failure: { dot: 'bg-destructive', label: '失败', badge: 'danger' },
  '': { dot: 'bg-muted-foreground/50', label: '' },
}

const varsOf = (it: ActivityItem) =>
  it.kind === 'push' && it.outcome === 'success' && it.detail ? it.detail.split(',') : null

const who = (it: ActivityItem) =>
  [
    it.source_name,
    it.identity_key && it.identity_key !== 'default' ? it.identity_key : '',
    it.device_name ? `来自 ${it.device_name}` : '',
  ]
    .filter(Boolean)
    .join(' · ')

const live = useLive()
let liveTimer: ReturnType<typeof setTimeout> | undefined
const unsubLive = live.subscribe(() => {
  if (tab.value !== 'timeline' || retryingId.value) return
  clearTimeout(liveTimer)
  liveTimer = setTimeout(() => {
    liveTimer = undefined
    void load()
  }, 400)
})

onMounted(() => {
  if (tab.value === 'timeline') void load()
})
onUnmounted(() => {
  unsubLive()
  clearTimeout(liveTimer)
})
</script>

<template>
  <PageHeader />

  <Tabs v-model="tab">
    <TabsList class="mb-4">
      <TabsTrigger value="timeline"><ActivityIcon /> 同步与推送</TabsTrigger>
      <TabsTrigger value="audit"><ScrollTextIcon /> 审计日志</TabsTrigger>
    </TabsList>

    <TabsContent value="timeline" class="grid gap-4">
      <div class="grid gap-2">
        <div class="flex flex-wrap items-center gap-x-3 gap-y-2">
          <NativeSelect v-model="eventType" class="w-36" aria-label="按事件类型筛选">
            <NativeSelectOption value="">全部类型</NativeSelectOption>
            <NativeSelectOption value="ingest">回传</NativeSelectOption>
            <NativeSelectOption value="review">审核</NativeSelectOption>
            <NativeSelectOption value="push">推送</NativeSelectOption>
            <NativeSelectOption value="notify">通知</NativeSelectOption>
          </NativeSelect>
          <NativeSelect v-model="source" class="w-44" aria-label="按来源筛选">
            <NativeSelectOption value="">全部来源</NativeSelectOption>
            <NativeSelectOption v-for="s in sources" :key="s.id" :value="s.key">{{
              s.name
            }}</NativeSelectOption>
          </NativeSelect>
          <NativeSelect v-model="destination" class="w-44" aria-label="按目的地筛选">
            <NativeSelectOption value="">全部目的地</NativeSelectOption>
            <NativeSelectOption v-for="d in destinations" :key="d.id" :value="String(d.id)">{{
              d.name
            }}</NativeSelectOption>
          </NativeSelect>
          <label class="flex cursor-pointer items-center gap-2 text-sm">
            <Switch v-model="problems" /> 仅看异常与失败
          </label>
          <Button v-if="hasFilter" variant="ghost" size="sm" @click="clearFilters">重置筛选</Button>
        </div>
        <HintText>按来源筛选不含通知；按目的地筛选仅显示推送记录。</HintText>
      </div>

      <ListSkeleton v-if="!items" :rows="5" />
      <EmptyState
        v-else-if="!items.length"
        :icon="ActivityIcon"
        :title="problems ? '暂无异常或失败记录' : '暂无记录'"
        description="此处记录回传、审核、推送与通知事件。"
      >
        <Button v-if="hasFilter" variant="outline" @click="clearFilters">清除筛选条件</Button>
      </EmptyState>
      <div v-else class="bg-card rounded-lg border p-4">
        <ol class="grid">
          <li
            v-for="(it, i) in items"
            :key="`${it.kind}-${it.batch_id ?? it.push_id ?? i}-${it.at}`"
            class="relative grid grid-cols-[1.75rem_1fr] gap-x-3 pb-4 last:pb-0"
          >
            <span
              v-if="i < items.length - 1"
              class="bg-border absolute top-7 bottom-0 left-3.5 w-px"
              aria-hidden="true"
            />
            <span
              class="bg-card text-muted-foreground relative flex size-7 items-center justify-center rounded-full border"
            >
              <component :is="kindIcons[it.kind]" class="size-3.5" />
              <span
                class="ring-card absolute -right-0.5 -bottom-0.5 size-2 rounded-full ring-2"
                :class="outcomeMeta[it.outcome]?.dot"
              />
            </span>
            <div class="min-w-0">
              <div class="flex flex-wrap items-center justify-between gap-2">
                <p class="flex flex-wrap items-baseline gap-x-2 text-sm">
                  <span class="font-medium">{{ it.title }}</span>
                  <StatusBadge
                    v-if="outcomeMeta[it.outcome]?.badge"
                    :tone="outcomeMeta[it.outcome]!.badge"
                    >{{ outcomeMeta[it.outcome]!.label }}</StatusBadge
                  >
                  <span v-else-if="outcomeMeta[it.outcome]?.label" class="sr-only">{{
                    outcomeMeta[it.outcome]!.label
                  }}</span>
                  <span class="text-muted-foreground text-xs" :title="fmtTime(it.at)">{{
                    fmtAgo(it.at)
                  }}</span>
                </p>
                <Button
                  v-if="canRetry(it)"
                  variant="outline"
                  size="xs"
                  :disabled="retryingId === it.push_id"
                  @click="retryPush(it)"
                >
                  <RefreshCwIcon :class="retryingId === it.push_id && 'animate-spin'" />
                  立即重试
                </Button>
              </div>
              <p v-if="who(it)" class="text-muted-foreground text-xs">{{ who(it) }}</p>
              <div v-if="varsOf(it)" class="mt-1 flex flex-wrap gap-1 text-xs">
                <code
                  v-for="v in varsOf(it)"
                  :key="v"
                  class="bg-muted text-muted-foreground rounded px-1.5 py-0.5 font-mono [overflow-wrap:anywhere]"
                  >{{ v }}</code
                >
              </div>
              <p
                v-else-if="it.detail"
                class="text-sm break-words"
                :class="it.outcome === 'failure' ? 'text-destructive' : 'text-muted-foreground'"
              >
                {{ it.detail }}
              </p>
            </div>
          </li>
        </ol>
        <div v-if="hasMore" class="mt-4 flex justify-center">
          <Button variant="outline" size="sm" :disabled="loading" @click="load(true)">
            {{ loading ? '正在加载…' : '加载更多' }}
          </Button>
        </div>
      </div>
    </TabsContent>

    <TabsContent value="audit" class="grid gap-4">
      <AuditList />
    </TabsContent>
  </Tabs>
</template>
