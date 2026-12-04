<script setup lang="ts">
import { PencilIcon, QrCodeIcon, RefreshCwIcon, TriangleAlertIcon } from '@lucide/vue'
import { computed, onUnmounted, ref, watch } from 'vue'
import { useRouter } from 'vue-router'
import { toast } from 'vue-sonner'

import { api, ApiError, errorText } from '@/api'
import SubscriptionEditDialog from '@/components/dialogs/SubscriptionEditDialog.vue'
import EmptyState from '@/components/EmptyState.vue'
import EntityIcon from '@/components/EntityIcon.vue'
import { clientName, itemKey } from '@/components/flow/inbox'
import InboxItem from '@/components/flow/InboxItem.vue'
import { sourceBadges } from '@/components/flow/nodes'
import SourceAvatar from '@/components/SourceAvatar.vue'
import StatusBadge from '@/components/StatusBadge.vue'
import { Button } from '@/components/ui/button'
import { Skeleton } from '@/components/ui/skeleton'
import { fmtAgo, fmtTime } from '@/format'
import { deviceMark, icons } from '@/lib/icons'
import type { Tone } from '@/lib/tone'
import { useFlow } from '@/stores/flow'
import { useInbox } from '@/stores/inbox'
import { useLive } from '@/stores/live'
import { useOverview } from '@/stores/overview'
import { useSourceIcons } from '@/stores/sourceIcons'
import type { SourceSummary, SSEEvent, Subscription } from '@/types'
import SubscriptionInstallDialog from '@/views/SubscriptionInstallDialog.vue'

import DetailSection from './DetailSection.vue'
import SummaryCells from './SummaryCells.vue'

// 设备（订阅）详情：安装与连通状态、传输方式、覆盖的来源与 MITM 域名。
// 左侧聚焦窄栏显示时，覆盖的来源已列在栏内，详情不再重复展示。
const props = defineProps<{ id: number }>()
const emit = defineEmits<{ changed: []; focus: [kind: 'source', id: number]; title: [string] }>()

const router = useRouter()
const flow = useFlow()
const overview = useOverview()
const live = useLive()
const inbox = useInbox()

const sub = ref<Subscription | null>(null)
const sources = ref<SourceSummary[]>([])
const loading = ref(true)
const notFound = ref(false)
const loadError = ref('')
const editing = ref(false)
const installing = ref(false)
let reqSeq = 0

async function load(quiet = false) {
  const seq = ++reqSeq
  if (!quiet) {
    loadError.value = ''
    notFound.value = false
    if (!sub.value) loading.value = true
  }
  try {
    const [s, src] = await Promise.all([
      api.get<Subscription>(`/subscriptions/${props.id}`),
      api.get<SourceSummary[]>('/sources'),
    ])
    if (seq !== reqSeq) return
    sub.value = s.data
    sources.value = src.data
    notFound.value = false
    loadError.value = ''
    useSourceIcons().set(src.data)
    emit('title', s.data.name)
  } catch (e) {
    if (seq !== reqSeq) return
    if (e instanceof ApiError && e.status === 404) {
      sub.value = null
      notFound.value = true
      loadError.value = ''
    } else if (!sub.value) {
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
    sub.value = null
    notFound.value = false
    loadError.value = ''
    loading.value = true
    editing.value = false
    installing.value = false
    void load()
  },
  { immediate: true },
)

let sseTimer: ReturnType<typeof setTimeout> | undefined
function shouldRefreshForEvent(ev: SSEEvent): boolean {
  if (ev.subscription_id) return ev.subscription_id === props.id
  if (ev.type.startsWith('subscription.')) return true
  if (
    ev.type === 'identity.new' ||
    ev.type === 'value.updated' ||
    ev.type === 'value.pending_review' ||
    ev.type === 'value.rejected'
  ) {
    if (!ev.source_id || !node.value) return true
    return node.value.source_ids.includes(ev.source_id)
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

const node = computed(() => flow.data?.devices.find((d) => d.id === props.id))
const covered = computed(() =>
  (flow.data?.sources ?? []).filter((s) => node.value?.source_ids.includes(s.id)),
)
const items = computed(() =>
  inbox.visibleItems((overview.data?.items ?? []).filter((it) => it.subscription_id === props.id)),
)

const isSealed = computed(() => sub.value?.transport.mode === 'sealed')
const awaitingKey = computed(
  () =>
    !!sub.value &&
    isSealed.value &&
    !!sub.value.file_fetched_at &&
    !sub.value.transport.verified_at,
)

const statusBadges = computed<{ label: string; tone: Tone }[]>(() => {
  const s = sub.value
  if (!s) return []
  const out: { label: string; tone: Tone }[] = []
  if (awaitingKey.value) {
    out.push({ label: '待填写密钥', tone: 'warning' })
  } else if (s.status === 'connected') {
    out.push({ label: '已连通', tone: 'success' })
  } else {
    out.push({ label: '未连通', tone: s.status === 'installed' ? 'info' : 'neutral' })
  }
  if (s.outdated) out.push({ label: '待更新', tone: 'warning' })
  return out
})

const installButtonLabel = computed(() => {
  const s = sub.value
  if (!s) return '安装引导'
  if (s.outdated) return '更新订阅'
  if (awaitingKey.value) return '填写密钥'
  return '安装引导'
})

const summary = computed(() => {
  const s = sub.value
  if (!s) return []
  const coveredCount = node.value
    ? covered.value.length
    : s.all_sources
      ? sources.value.length
      : s.source_keys.length
  return [
    { label: '最近连接', value: fmtAgo(s.last_seen_at) },
    {
      label: '下载订阅',
      value: fmtAgo(s.file_fetched_at),
      sub: s.outdated ? 'MITM 域名已变更，需更新订阅' : undefined,
      tone: s.outdated ? ('warning' as const) : undefined,
    },
    { label: '传输方式', value: isSealed.value ? '加密' : '明文' },
    {
      label: '覆盖来源',
      value: s.all_sources ? `全部（${coveredCount} 个）` : `${coveredCount} 个`,
    },
  ]
})

async function onUpdated() {
  await load(true)
  emit('changed')
}

async function onEdited(saved: Subscription) {
  sub.value = saved
  await onUpdated()
}

function onInstallUpdated(updated: Subscription) {
  sub.value = updated
  emit('changed')
}
</script>

<template>
  <EmptyState
    v-if="notFound"
    :icon="icons.subscription"
    title="订阅不存在"
    description="该订阅可能已被删除，或访问地址中的标识无效。"
  >
    <Button variant="outline" @click="load()"><RefreshCwIcon /> 重新加载</Button>
    <Button @click="router.push('/')">返回总览</Button>
  </EmptyState>
  <EmptyState
    v-else-if="loadError && !sub"
    :icon="TriangleAlertIcon"
    title="加载失败"
    :description="loadError"
  >
    <Button @click="load()"><RefreshCwIcon /> 重新加载</Button>
    <Button variant="outline" @click="router.push('/')">返回总览</Button>
  </EmptyState>
  <div v-else-if="loading || !sub" class="grid grid-cols-1 gap-4">
    <Skeleton class="h-16" />
    <Skeleton class="h-20" />
    <Skeleton class="h-48" />
  </div>
  <div v-else class="grid grid-cols-1 gap-6">
    <header class="flex flex-wrap items-start gap-x-4 gap-y-3">
      <EntityIcon :mark="deviceMark(sub.client)" size="lg" />
      <div class="min-w-0 flex-1">
        <h1 class="flex flex-wrap items-center gap-2 text-xl font-semibold">
          {{ sub.name }}
          <StatusBadge v-for="b in statusBadges" :key="b.label" :tone="b.tone" dot>{{
            b.label
          }}</StatusBadge>
        </h1>
        <p class="text-muted-foreground text-sm">
          {{ clientName(sub.client) }} · 令牌 <span class="font-mono">{{ sub.token_prefix }}…</span>
        </p>
      </div>
      <div class="flex w-full flex-wrap gap-2 sm:w-auto">
        <Button variant="outline" size="sm" @click="editing = true"><PencilIcon /> 编辑订阅</Button>
        <Button size="sm" @click="installing = true"
          ><QrCodeIcon /> {{ installButtonLabel }}</Button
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
        <InboxItem
          :item="it"
          @done="onUpdated"
          @dismiss="inbox.dismiss(it)"
          @install="installing = true"
        />
      </div>
    </section>

    <div class="grid grid-cols-1 gap-8 @3xl:grid-cols-2 @4xl/focus:grid-cols-1">
      <DetailSection title="覆盖的来源" :aside="`${covered.length} 个`" class="@4xl/focus:hidden">
        <p v-if="!covered.length" class="text-muted-foreground text-sm">暂无覆盖的来源。</p>
        <ul v-else class="bg-card divide-y rounded-lg border">
          <li v-for="s in covered" :key="s.id">
            <button
              type="button"
              class="hover:bg-accent/50 flex w-full flex-wrap items-center gap-2 p-3 text-left"
              @click="emit('focus', 'source', s.id)"
            >
              <SourceAvatar :name="s.name" :skey="s.key" :disabled="!s.enabled" size="xs" />
              <span class="font-medium">{{ s.name }}</span>
              <span class="text-muted-foreground font-mono text-xs">{{ s.key }}</span>
              <StatusBadge v-for="b in sourceBadges(s)" :key="b.label" :tone="b.tone" dot>{{
                b.label
              }}</StatusBadge>
            </button>
          </li>
        </ul>
      </DetailSection>

      <DetailSection title="需解密的域名" aside="须加入代理客户端的 MITM 主机名列表">
        <ul class="bg-card grid grid-cols-1 gap-1 rounded-lg border p-3 font-mono text-sm">
          <li v-for="h in sub.hostnames" :key="h">{{ h }}</li>
          <li v-if="!sub.hostnames.length" class="text-muted-foreground font-sans">
            覆盖的来源均未配置匹配规则
          </li>
        </ul>
        <p v-if="isSealed" class="text-muted-foreground text-xs">
          <template v-if="sub.transport.verified_at"
            >加密传输：密钥更换后首次解密成功于 {{ fmtTime(sub.transport.verified_at) }}</template
          >
          <template v-else>加密传输：密钥更换后尚未成功解密该设备的报文</template>
        </p>
      </DetailSection>
    </div>
  </div>

  <SubscriptionEditDialog
    v-if="sub"
    v-model:open="editing"
    :subscription="sub"
    :sources="sources"
    @saved="onEdited"
  />
  <SubscriptionInstallDialog
    :subscription="installing ? sub : null"
    :sources="sources"
    @close="installing = false"
    @updated="onInstallUpdated"
  />
</template>
