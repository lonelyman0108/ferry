<script setup lang="ts">
import { PencilIcon, PlugZapIcon, PlusIcon, RefreshCwIcon, TriangleAlertIcon } from '@lucide/vue'
import { computed, onUnmounted, ref, watch } from 'vue'
import { useRouter } from 'vue-router'
import { toast } from 'vue-sonner'

import { api, errorText } from '@/api'
import BindingEditDialog from '@/components/dialogs/BindingEditDialog.vue'
import DestinationEditDialog from '@/components/dialogs/DestinationEditDialog.vue'
import EmptyState from '@/components/EmptyState.vue'
import EntityIcon from '@/components/EntityIcon.vue'
import { itemKey } from '@/components/flow/inbox'
import InboxItem from '@/components/flow/InboxItem.vue'
import { type Badge, bindingBadges, destBadges } from '@/components/flow/nodes'
import SourceAvatar from '@/components/SourceAvatar.vue'
import StatusBadge from '@/components/StatusBadge.vue'
import { Button } from '@/components/ui/button'
import { Skeleton } from '@/components/ui/skeleton'
import { fmtAgo, fmtTime } from '@/format'
import { destMark, icons } from '@/lib/icons'
import { useFlow } from '@/stores/flow'
import { useInbox } from '@/stores/inbox'
import { useLive } from '@/stores/live'
import { useOverview } from '@/stores/overview'
import {
  type Binding,
  bindingModes,
  type Destination,
  type FlowBinding,
  type PushJob,
  pushErrored,
  pushStateOf,
  pushStates,
  pushTrigger,
  type SSEEvent,
} from '@/types'

import DetailSection from './DetailSection.vue'
import SummaryCells from './SummaryCells.vue'

// 目的地详情：推送至此的推送规则与状态、最近推送记录，支持就地编辑目的地、编辑推送规则、测试连接与立即重试。
const props = defineProps<{ id: number }>()
const emit = defineEmits<{ changed: []; focus: [kind: 'source', id: number]; title: [string] }>()

const router = useRouter()
const flow = useFlow()
const overview = useOverview()
const live = useLive()
const inbox = useInbox()

const dest = ref<Destination | null>(null)
const allDestinations = ref<Destination[]>([])
const allBindings = ref<Binding[]>([])
const pushes = ref<PushJob[]>([])
const loading = ref(true)
const notFound = ref(false)
const loadError = ref('')
const busy = ref('')
let reqSeq = 0

const destDialogOpen = ref(false)
const bindingDialogOpen = ref(false)
const editingBinding = ref<Binding | null>(null)

async function load(quiet = false) {
  const seq = ++reqSeq
  if (!quiet) {
    loadError.value = ''
    notFound.value = false
    if (!dest.value) loading.value = true
  }
  try {
    const [d, p, b] = await Promise.all([
      api.get<Destination[]>('/destinations'),
      api.get<PushJob[]>(`/pushes?destination=${props.id}`),
      api.get<Binding[]>('/bindings'),
    ])
    if (seq !== reqSeq) return
    allDestinations.value = d.data
    allBindings.value = b.data
    const found = d.data.find((x) => x.id === props.id) ?? null
    if (!found) {
      dest.value = null
      pushes.value = []
      notFound.value = true
      loadError.value = ''
      return
    }
    dest.value = found
    pushes.value = p.data.slice(0, 20)
    notFound.value = false
    loadError.value = ''
    emit('title', found.name)
  } catch (e) {
    if (seq !== reqSeq) return
    if (!dest.value) {
      loadError.value = errorText(e)
    } else if (!quiet) {
      toast.error(errorText(e))
    }
  } finally {
    if (seq === reqSeq) loading.value = false
  }
}

watch(
  () => props.id,
  () => {
    dest.value = null
    pushes.value = []
    notFound.value = false
    loadError.value = ''
    loading.value = true
    destDialogOpen.value = false
    bindingDialogOpen.value = false
    editingBinding.value = null
    void load()
  },
  { immediate: true },
)

let sseTimer: ReturnType<typeof setTimeout> | undefined
function shouldRefreshForEvent(ev: SSEEvent): boolean {
  if (ev.destination_id) return ev.destination_id === props.id
  if (ev.type === 'push.failed') return true
  if (ev.type === 'value.updated') {
    if (!ev.source_id) return true
    return bindings.value.some((b) => b.source_id === ev.source_id)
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

const node = computed(() => flow.data?.destinations.find((d) => d.id === props.id))
const sourceOf = (id: number) => flow.data?.sources.find((s) => s.id === id)
const sourceName = (id: number) => sourceOf(id)?.name ?? '已删除的来源'

const bindings = computed<FlowBinding[]>(() => {
  if (flow.data) {
    return flow.data.bindings.filter((b) => b.destination_id === props.id)
  }
  const destEnabled = dest.value?.enabled ?? true
  return allBindings.value
    .filter((b) => b.destination_id === props.id)
    .map((b) => ({
      id: b.id,
      source_id: b.source_id,
      destination_id: b.destination_id,
      mode: b.mode,
      enabled: b.enabled && destEnabled,
      state: '',
      last_at: null,
    }))
})

const bindingSourceID = (bindingID: number) =>
  flow.data?.bindings.find((b) => b.id === bindingID)?.source_id ??
  allBindings.value.find((b) => b.id === bindingID)?.source_id ??
  0

const items = computed(() =>
  inbox.visibleItems((overview.data?.items ?? []).filter((it) => it.destination_id === props.id)),
)

const headerBadges = computed<Badge[]>(() => {
  if (flow.data && node.value) return destBadges(flow.data, node.value)
  if (dest.value && !dest.value.enabled) return [{ label: '已停用', tone: 'neutral' }]
  return []
})

const address = computed(() => {
  const c = dest.value?.config
  if (!c) return ''
  return dest.value?.kind === 'webhook'
    ? `${c.method ?? 'POST'} ${c.url ?? ''}`
    : (c.base_url ?? '')
})

const summary = computed(() => {
  const d = dest.value
  if (!d) return []
  const failed = bindings.value.filter((b) => b.state === 'failed').length
  const errored = pushes.value.filter(pushErrored)
  const lastErr = errored[0]
  const lastAt = node.value?.last_at ?? d.last_push?.finished_at ?? d.last_push?.created_at ?? null
  return [
    { label: '类型', value: d.kind === 'webhook' ? 'Webhook' : '青龙' },
    {
      label: '推送规则',
      value: `${bindings.value.length} 条`,
      sub: failed ? `${failed} 条失败` : undefined,
      tone: failed ? ('danger' as const) : undefined,
    },
    { label: '最近推送', value: fmtAgo(lastAt) },
    {
      label: '最近失败',
      value: lastErr ? fmtAgo(lastErr.finished_at ?? lastErr.created_at) : '无',
      sub: errored.length ? `近 ${pushes.value.length} 次中 ${errored.length} 次` : undefined,
    },
  ]
})

async function refresh() {
  await load(true)
  emit('changed')
}

async function test() {
  busy.value = 'test'
  try {
    const { data } = await api.post<{ ok: boolean; error?: string }>(
      `/destinations/${props.id}/test`,
      {},
    )
    if (data.ok) toast.success('连接正常')
    else toast.error(`连接失败：${data.error}`)
  } catch (e) {
    toast.error(errorText(e))
  } finally {
    busy.value = ''
  }
}

async function retry(pushID: number) {
  busy.value = `retry-${pushID}`
  try {
    const { data } = await api.post<PushJob>(`/pushes/${pushID}/retry`, {})
    if (data.status === 'success') toast.success('已推送')
    else toast.error(`推送失败：${data.last_error || '等待自动重试'}`)
    await refresh()
  } catch (e) {
    toast.error(errorText(e))
  } finally {
    busy.value = ''
  }
}

async function retryDestFailures() {
  try {
    const jobs = (await api.get<PushJob[]>('/pushes', { params: { destination: props.id } })).data
    const seen = new Set<string>()
    const targets: PushJob[] = []
    for (const j of jobs) {
      const key = `${j.binding_id}:${j.identity_id ?? 0}`
      if (seen.has(key)) continue
      seen.add(key)
      if (pushErrored(j)) targets.push(j)
    }
    if (!targets.length) {
      toast.info('暂无待重试的失败推送')
      return
    }
    let ok = 0
    for (const j of targets) {
      try {
        const res = (await api.post<PushJob>(`/pushes/${j.id}/retry`, {})).data
        if (res.status === 'success') ok++
      } catch {
        // 单条重试失败不中断其余任务
      }
    }
    if (ok === targets.length) toast.success(`${ok} 条推送全部成功`)
    else toast.error(`已重试 ${targets.length} 条推送，其中 ${targets.length - ok} 条失败`)
    await refresh()
  } catch (e) {
    toast.error(errorText(e))
  }
}

async function onDestSaved() {
  await refresh()
  const failedCount = dest.value?.problems ?? 0
  if (failedCount > 0) {
    toast.success('已保存', {
      description: `该目的地有 ${failedCount} 个推送异常，可立即重试`,
      action: {
        label: '立即重试',
        onClick: () => void retryDestFailures(),
      },
    })
  } else {
    toast.success('已保存')
  }
}

function openNewBinding() {
  editingBinding.value = null
  bindingDialogOpen.value = true
}

async function openEditBinding(bindingId: number) {
  let target = allBindings.value.find((b) => b.id === bindingId) ?? null
  if (!target) {
    try {
      const { data } = await api.get<Binding[]>('/bindings')
      allBindings.value = data
      target = data.find((b) => b.id === bindingId) ?? null
    } catch (e) {
      toast.error(errorText(e))
      return
    }
  }
  if (!target) {
    toast.error('推送规则不存在')
    return
  }
  editingBinding.value = target
  bindingDialogOpen.value = true
}

const jobState = (j: PushJob) => pushStates[pushStateOf(j)]
const jobTime = (j: PushJob) => j.finished_at ?? j.created_at
</script>

<template>
  <EmptyState
    v-if="notFound"
    :icon="icons.destination"
    title="目的地不存在"
    description="该目的地可能已被删除，或访问地址中的标识无效。"
  >
    <Button variant="outline" @click="load()"><RefreshCwIcon /> 重新加载</Button>
    <Button @click="router.push('/')">返回总览</Button>
  </EmptyState>
  <EmptyState
    v-else-if="loadError && !dest"
    :icon="TriangleAlertIcon"
    title="加载失败"
    :description="loadError"
  >
    <Button @click="load()"><RefreshCwIcon /> 重新加载</Button>
    <Button variant="outline" @click="router.push('/')">返回总览</Button>
  </EmptyState>
  <div v-else-if="loading || !dest" class="grid grid-cols-1 gap-4">
    <Skeleton class="h-16" />
    <Skeleton class="h-20" />
    <Skeleton class="h-48" />
  </div>
  <div v-else class="grid grid-cols-1 gap-6">
    <header class="flex flex-wrap items-start gap-x-4 gap-y-3">
      <EntityIcon :mark="destMark(dest.kind)" size="lg" />
      <div class="min-w-0 flex-1">
        <h1 class="flex flex-wrap items-center gap-2 text-xl font-semibold">
          {{ dest.name }}
          <StatusBadge v-for="b in headerBadges" :key="b.label" :tone="b.tone" dot>{{
            b.label
          }}</StatusBadge>
        </h1>
        <p class="text-muted-foreground font-mono text-sm break-all">{{ address }}</p>
      </div>
      <div class="flex w-full flex-wrap gap-2 sm:w-auto">
        <Button variant="outline" size="sm" @click="destDialogOpen = true"
          ><PencilIcon /> 编辑目的地</Button
        >
        <Button size="sm" :disabled="busy === 'test'" @click="test"
          ><PlugZapIcon /> 测试连接</Button
        >
      </div>
    </header>

    <SummaryCells :cells="summary" />

    <section
      v-if="items.length"
      class="bg-card grid grid-cols-1 gap-3 rounded-lg border p-4"
      aria-label="相关待处理事项"
    >
      <h2 class="text-muted-foreground text-xs">相关待处理事项</h2>
      <div v-for="it in items" :key="itemKey(it)" class="border-b pb-3 last:border-b-0 last:pb-0">
        <InboxItem :item="it" @done="refresh" @dismiss="inbox.dismiss(it)" />
      </div>
    </section>

    <div class="grid grid-cols-1 gap-8 @3xl:grid-cols-2">
      <DetailSection title="推送至此的来源">
        <template #aside>
          <Button variant="outline" size="sm" @click="openNewBinding">
            <PlusIcon /> 添加推送规则
          </Button>
        </template>
        <p v-if="!bindings.length" class="text-muted-foreground text-sm">暂无关联的推送规则。</p>
        <!-- 整行可点：来源名的 ::after 铺满一行，操作按钮叠在上面（relative z-10） -->
        <ul v-else class="bg-card divide-y overflow-hidden rounded-lg border">
          <li
            v-for="b in bindings"
            :key="b.id"
            class="has-[[data-row-link]:hover]:bg-accent/50 has-[[data-row-link]:focus-visible]:ring-ring/50 relative flex flex-wrap items-center gap-2 p-3 has-[[data-row-link]:focus-visible]:ring-3 has-[[data-row-link]:focus-visible]:ring-inset"
          >
            <SourceAvatar
              :name="sourceName(b.source_id)"
              :skey="sourceOf(b.source_id)?.key ?? ''"
              size="xs"
              :disabled="sourceOf(b.source_id)?.enabled === false"
            />
            <button
              type="button"
              data-row-link
              class="text-left font-medium outline-none after:absolute after:inset-0"
              @click="emit('focus', 'source', b.source_id)"
            >
              {{ sourceName(b.source_id) }}
            </button>
            <span class="text-muted-foreground text-xs">{{
              bindingModes[b.mode as keyof typeof bindingModes] ?? b.mode
            }}</span>
            <StatusBadge
              v-for="x in bindingBadges(b, sourceOf(b.source_id)?.enabled !== false)"
              :key="x.label"
              :tone="x.tone"
              dot
              >{{ x.label }}</StatusBadge
            >
            <div class="relative z-10 ml-auto flex items-center gap-1">
              <Button
                v-if="b.push_id && (b.state === 'failed' || b.state === 'retrying')"
                size="sm"
                :disabled="!!busy"
                @click="retry(b.push_id)"
              >
                <RefreshCwIcon :class="busy === `retry-${b.push_id}` && 'animate-spin'" /> 立即重试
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
          </li>
        </ul>
      </DetailSection>

      <DetailSection title="最近推送">
        <template #aside>
          <router-link
            :to="{ path: '/destinations', query: { tab: 'pushes', destination: String(dest.id) } }"
            class="text-primary text-sm underline-offset-2 hover:underline max-md:relative max-md:-my-3 max-md:-mr-2 max-md:flex max-md:min-h-11 max-md:items-center max-md:px-2"
            >全部记录</router-link
          >
        </template>
        <p v-if="!pushes.length" class="text-muted-foreground text-sm">暂无推送记录。</p>
        <ul v-else class="bg-card divide-y rounded-lg border text-sm">
          <li v-for="j in pushes" :key="j.id" class="grid grid-cols-1 gap-1 p-3">
            <div class="flex flex-wrap items-center gap-2">
              <StatusBadge :tone="jobState(j).tone" dot>{{ jobState(j).label }}</StatusBadge>
              <button
                v-if="sourceOf(bindingSourceID(j.binding_id))"
                type="button"
                class="text-left underline-offset-2 hover:underline max-md:relative max-md:-my-3 max-md:min-h-11"
                @click="emit('focus', 'source', bindingSourceID(j.binding_id))"
              >
                {{ sourceName(bindingSourceID(j.binding_id)) }}
              </button>
              <span v-else>{{ sourceName(0) }}</span>
              <span class="text-muted-foreground text-xs">{{
                pushTrigger[j.trigger] ?? j.trigger
              }}</span>
              <span class="text-muted-foreground ml-auto text-xs" :title="fmtTime(jobTime(j))">{{
                fmtAgo(jobTime(j))
              }}</span>
            </div>
            <p
              v-if="j.last_error && j.status !== 'success'"
              class="text-xs break-words"
              :class="pushErrored(j) ? 'text-destructive' : 'text-muted-foreground'"
            >
              {{ j.last_error }}
            </p>
            <div v-else-if="j.vars" class="flex flex-wrap gap-1 text-xs">
              <code
                v-for="v in j.vars.split(',')"
                :key="v"
                class="bg-muted rounded px-1.5 py-0.5 font-mono [overflow-wrap:anywhere]"
                >{{ v }}</code
              >
            </div>
          </li>
        </ul>
      </DetailSection>
    </div>
  </div>

  <DestinationEditDialog
    v-if="dest"
    v-model:open="destDialogOpen"
    :destination="dest"
    silent-toast
    @saved="onDestSaved"
  />
  <BindingEditDialog
    v-if="dest"
    v-model:open="bindingDialogOpen"
    :binding="editingBinding"
    :preset-destination-id="dest.id"
    :destinations="allDestinations"
    @saved="refresh"
  />
</template>
