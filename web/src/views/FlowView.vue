<script setup lang="ts">
import { ArrowDownIcon, ArrowRightIcon, PlusIcon, SparklesIcon } from '@lucide/vue'
import { onKeyStroke } from '@vueuse/core'
import { computed, nextTick, onMounted, onUnmounted, ref, watch } from 'vue'
import { type RouteLocationRaw, useRoute, useRouter } from 'vue-router'
import { toast } from 'vue-sonner'

import { api, errorText } from '@/api'
import DestinationDetail from '@/components/detail/DestinationDetail.vue'
import DeviceDetail from '@/components/detail/DeviceDetail.vue'
import SourceDetail from '@/components/detail/SourceDetail.vue'
import FlowCanvas from '@/components/flow/FlowCanvas.vue'
import FocusRail from '@/components/flow/FocusRail.vue'
import InboxPanel from '@/components/flow/InboxPanel.vue'
import MiniChain from '@/components/flow/MiniChain.vue'
import { type FocusKind, nodeKey } from '@/components/flow/nodes'
import StatusBadge from '@/components/StatusBadge.vue'
import { Button } from '@/components/ui/button'
import { Skeleton } from '@/components/ui/skeleton'
import { crumbTail } from '@/lib/crumb'
import { icons } from '@/lib/icons'
import { useFlow } from '@/stores/flow'
import { useInbox } from '@/stores/inbox'
import { useOverview } from '@/stores/overview'
import type { Repo, RepoItem, SourceSummary, Subscription } from '@/types'
import SourceDiffDialog from '@/views/sources/SourceDiffDialog.vue'
import SubscriptionInstallDialog from '@/views/SubscriptionInstallDialog.vue'

// 总览与聚焦共用这一页。总览：整页是一张流向图，左上角浮着收件箱，窄于 1280 时收件箱放在图的上面。
// 聚焦（/sources/:id、/subscriptions/:id、/destinations/:id）：图收成左侧窄栏，只留相关节点，详情占主体；
// 内容区不足 56rem 时（手机、平板竖屏、侧栏展开的小屏笔记本）窄栏换成详情顶部的横向链路，把宽度留给详情。
// 两种模式切换时节点卡从原位置滑到新位置。
const route = useRoute()
const router = useRouter()
const overview = useOverview()
const flow = useFlow()
const inbox = useInbox()

// 待处理智能折叠：无待处理项时默认收起释放画布宽度，出现待处理项时自动展开；支持随时手动切换。
const inboxOpen = ref(route.query.inbox === 'open')
let inboxInitialized = false
let prevActionCount = 0

watch(
  () => overview.summary,
  (s) => {
    if (!s) return
    if (!inboxInitialized) {
      inboxInitialized = true
      if (route.query.inbox === 'open') {
        inboxOpen.value = true
      } else {
        inboxOpen.value = s.action > 0
      }
    } else if (prevActionCount === 0 && s.action > 0) {
      inboxOpen.value = true
    }
    prevActionCount = s.action
  },
  { immediate: true },
)

watch(
  () => route.query.inbox,
  (v) => {
    if (v === 'open') inboxOpen.value = true
  },
)

watch(
  () => inbox.openNonce,
  () => {
    inboxOpen.value = true
  },
)

async function load(quiet = false) {
  try {
    await flow.load()
  } catch (e) {
    if (!quiet) toast.error(errorText(e))
  }
}

onMounted(() => {
  void load()
})
onUnmounted(() => {
  crumbTail.value = null
})

// ---- 收件箱就地弹窗（订阅安装引导、仓库差异对比） ----
const installSub = ref<Subscription | null>(null)
const installSources = ref<SourceSummary[]>([])
const diffState = ref<{ open: boolean; repo: Repo | null; item: RepoItem | null }>({
  open: false,
  repo: null,
  item: null,
})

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

async function openDiff(sourceId: number, repoId: number, key: string) {
  try {
    let sourceKey = key || flow.data?.sources.find((s) => s.id === sourceId)?.key || ''
    if (!sourceKey) {
      sourceKey = (await api.get<{ key: string }>(`/sources/${sourceId}`)).data.key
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
  }
}

// 已有来源后按顺序引导后续环节，一次只提示第一项未完成配置；无来源时直接展示三列空状态骨架。
const nextStep = computed<{ text: string; action: string; to: RouteLocationRaw } | null>(() => {
  const c = overview.data?.counts
  if (!c || !c.sources) return null
  if (!c.subscriptions)
    return {
      text: '新建订阅，并安装至设备的代理客户端。',
      action: '新建订阅',
      to: '/subscriptions',
    }
  if (!c.destinations)
    return {
      text: '暂无目的地。新建青龙或 Webhook 目的地，用于接收推送的登录态。',
      action: '新建目的地',
      to: '/destinations',
    }
  if (!c.bindings)
    return {
      text: '暂无推送规则。推送规则指定来源的输出变量推送至哪个目的地。',
      action: '新建推送规则',
      to: { path: '/destinations', query: { tab: 'bindings' } },
    }
  if (!c.rules)
    return {
      text: '暂无通知规则。推送失败或登录态过期时不发送通知。',
      action: c.channels ? '新建通知规则' : '新建通知渠道',
      to: { path: '/notify', query: c.channels ? { tab: 'rules' } : {} },
    }
  return null
})

// ---- 聚焦 ----
const bases: Record<string, FocusKind> = {
  sources: 'source',
  subscriptions: 'device',
  destinations: 'destination',
}
const pathOf: Record<FocusKind, string> = {
  source: 'sources',
  device: 'subscriptions',
  destination: 'destinations',
}
const focus = computed<{ kind: FocusKind; id: number } | null>(() => {
  const m = /^\/(sources|subscriptions|destinations)\/(\d+)/.exec(route.path)
  return m ? { kind: bases[m[1]!]!, id: Number(m[2]) } : null
})

function select(kind: FocusKind, id: number) {
  void router.push(`/${pathOf[kind]}/${id}`)
}
function back() {
  void router.push('/')
}

watch(focus, (f) => {
  if (!f) crumbTail.value = null
})

// 没有弹窗开着时，Esc 回全图。
onKeyStroke('Escape', () => {
  if (focus.value && !document.querySelector('[role="dialog"], [role="alertdialog"]')) back()
})

// ---- 切换动画：记下切换前各节点卡的位置，切换后让同一个节点从旧位置滑过去，新出现的淡入 ----
const host = ref<HTMLElement | null>(null)
let before = new Map<string, DOMRect>()
const reduced = window.matchMedia('(prefers-reduced-motion: reduce)')
const wide = window.matchMedia('(min-width: 768px)')
const focusKey = computed(() => (focus.value ? nodeKey(focus.value.kind, focus.value.id) : ''))

function snapshot() {
  const out = new Map<string, DOMRect>()
  host.value?.querySelectorAll<HTMLElement>('[data-node]').forEach((el) => {
    out.set(el.dataset.node!, el.getBoundingClientRect())
  })
  return out
}

function play() {
  if (reduced.matches || !wide.matches) return
  host.value?.querySelectorAll<HTMLElement>('[data-node]').forEach((el) => {
    const old = before.get(el.dataset.node!)
    if (!old) {
      el.animate([{ opacity: 0 }, { opacity: 1 }], { duration: 240, easing: 'ease-out' })
      return
    }
    const now = el.getBoundingClientRect()
    const dx = old.left - now.left
    const dy = old.top - now.top
    if (Math.abs(dx) < 1 && Math.abs(dy) < 1) return
    el.animate([{ transform: `translate(${dx}px, ${dy}px)` }, { transform: 'none' }], {
      duration: 360,
      easing: 'cubic-bezier(.3,.7,.2,1)',
    })
  })
}

watch(focusKey, () => (before = snapshot()), { flush: 'pre' })
watch(focusKey, () => void nextTick(() => requestAnimationFrame(play)), { flush: 'post' })
</script>

<template>
  <div ref="host" class="flex flex-1 flex-col">
    <!-- 总览 -->
    <div
      v-if="!focus"
      class="relative flex-1 bg-[radial-gradient(var(--canvas-dot)_1px,transparent_1.2px)] [background-size:22px_22px] px-4 pt-4 pb-24 md:px-8 md:pb-10"
    >
      <h1 class="sr-only">总览</h1>

      <!-- 窄于 1280 时自上而下：引导条、收件箱、流向图；宽屏上收件箱浮在左上角，展开时画布让出左侧，收起时画布居中 -->
      <div
        class="transition-[padding] duration-300"
        :class="inboxOpen ? 'xl:pt-10 xl:pl-[372px]' : 'xl:pt-16'"
      >
        <div
          v-if="nextStep"
          class="bg-card mb-6 flex max-w-xl flex-wrap items-center gap-3 rounded-xl border p-4 xl:mx-auto xl:mb-8 xl:max-w-2xl"
        >
          <SparklesIcon class="text-primary size-5 shrink-0" />
          <p class="min-w-0 flex-1 text-sm">{{ nextStep.text }}</p>
          <Button size="sm" class="max-sm:h-11 max-sm:w-full" @click="router.push(nextStep.to)">
            {{ nextStep.action }}<ArrowRightIcon />
          </Button>
        </div>

        <div
          v-if="overview.data"
          class="mb-6 max-w-xl xl:absolute xl:top-4 xl:left-4 xl:z-10 xl:mb-0 xl:flex xl:max-h-[calc(100svh-8rem)] xl:flex-col"
          :class="inboxOpen ? 'xl:w-[340px]' : 'xl:w-auto'"
        >
          <InboxPanel
            v-model:open="inboxOpen"
            :items="overview.data.items"
            @changed="load(true)"
            @install="openInstall"
            @diff="openDiff"
          />
        </div>

        <FlowCanvas
          v-if="flow.data && flow.data.sources.length"
          :flow="flow.data"
          class="mx-auto max-w-5xl"
          @select="select"
          @changed="load(true)"
        >
          <template v-if="overview.data" #summary>
            {{ overview.data.counts.identities }} 个身份 ·
            {{ overview.data.counts.bindings }} 条推送规则
          </template>
        </FlowCanvas>

        <!-- 无来源时的三列引导骨架 -->
        <section
          v-else-if="flow.data && !flow.data.sources.length"
          class="mx-auto max-w-4xl py-6 md:py-12"
          aria-label="初始化引导"
        >
          <div class="mb-8 text-center">
            <h2 class="text-lg font-semibold">暂无来源</h2>
            <p class="text-muted-foreground mt-1 text-sm">
              添加来源后，登录态将按设备订阅、来源与目的地三个环节自动完成回传与推送。
            </p>
          </div>

          <div class="grid items-center gap-3 md:grid-cols-[1fr_auto_1fr_auto_1fr] md:gap-4">
            <div class="bg-card/70 rounded-xl border border-dashed p-5">
              <div class="text-muted-foreground mb-3 flex items-center gap-2 text-xs font-medium">
                <component :is="icons.subscription" class="size-4" />
                <span>设备 · 订阅</span>
              </div>
              <p class="text-sm font-medium">安装代理订阅</p>
              <p class="text-muted-foreground mt-1 text-xs leading-relaxed">
                在设备的代理客户端安装订阅，匹配目标应用请求并回传登录态。
              </p>
            </div>

            <div class="text-muted-foreground flex justify-center" aria-hidden="true">
              <ArrowDownIcon class="size-4 md:hidden" />
              <ArrowRightIcon class="hidden size-4 md:block" />
            </div>

            <div class="bg-card border-primary/40 ring-primary/10 rounded-xl border p-5 ring-4">
              <div class="mb-3 flex items-center justify-between gap-2 text-xs font-medium">
                <span class="text-primary flex items-center gap-2">
                  <component :is="icons.source" class="size-4" />
                  <span>来源</span>
                </span>
                <StatusBadge tone="primary">第一步</StatusBadge>
              </div>
              <p class="text-sm font-medium">配置读取规则</p>
              <p class="text-muted-foreground mt-1 text-xs leading-relaxed">
                定义请求匹配规则、字段读取方式、有效性检测与输出变量。
              </p>
            </div>

            <div class="text-muted-foreground flex justify-center" aria-hidden="true">
              <ArrowDownIcon class="size-4 md:hidden" />
              <ArrowRightIcon class="hidden size-4 md:block" />
            </div>

            <div class="bg-card/70 rounded-xl border border-dashed p-5">
              <div class="text-muted-foreground mb-3 flex items-center gap-2 text-xs font-medium">
                <component :is="icons.destination" class="size-4" />
                <span>目的地</span>
              </div>
              <p class="text-sm font-medium">配置推送规则</p>
              <p class="text-muted-foreground mt-1 text-xs leading-relaxed">
                将生效的登录态自动推送至青龙或 Webhook 目的地。
              </p>
            </div>
          </div>

          <div class="mt-8 flex flex-wrap items-center justify-center gap-3">
            <Button @click="router.push('/sources/hub')"> 从仓库导入来源<ArrowRightIcon /> </Button>
            <Button variant="outline" @click="router.push('/sources/new')">
              <PlusIcon /> 新建自定义来源
            </Button>
          </div>
        </section>

        <div v-else class="@container mx-auto max-w-5xl">
          <div class="grid gap-10 @flow:grid-cols-3">
            <Skeleton v-for="i in 3" :key="i" class="h-64 rounded-xl" />
          </div>
        </div>
      </div>
    </div>

    <!-- 聚焦 -->
    <div v-else class="@container/focus flex flex-1">
      <aside
        aria-label="相关节点"
        class="hidden w-[304px] shrink-0 bg-[radial-gradient(var(--canvas-dot)_1px,transparent_1.2px)] [background-size:22px_22px] @4xl/focus:block"
      >
        <div class="sticky top-14 max-h-[calc(100svh-3.5rem)] overflow-y-auto p-4">
          <FocusRail
            v-if="flow.data"
            :id="focus.id"
            :flow="flow.data"
            :kind="focus.kind"
            @select="select"
            @back="back"
          />
        </div>
      </aside>
      <Transition
        appear
        enter-active-class="transition duration-300 ease-out motion-reduce:transition-none"
        enter-from-class="opacity-0 translate-x-4"
      >
        <div
          :key="focus.kind"
          class="bg-background @container min-w-0 flex-1 px-4 pt-4 pb-24 md:px-8 md:pt-6 md:pb-12 @4xl/focus:border-l"
        >
          <MiniChain
            v-if="flow.data"
            :id="focus.id"
            class="mb-4 @4xl/focus:hidden"
            :flow="flow.data"
            :kind="focus.kind"
            @select="select"
            @back="back"
          />
          <SourceDetail
            v-if="focus.kind === 'source'"
            :id="focus.id"
            @changed="load(true)"
            @focus="select"
            @title="(t) => (crumbTail = t)"
          />
          <DeviceDetail
            v-else-if="focus.kind === 'device'"
            :id="focus.id"
            @changed="load(true)"
            @focus="select"
            @title="(t) => (crumbTail = t)"
          />
          <DestinationDetail
            v-else
            :id="focus.id"
            @changed="load(true)"
            @focus="select"
            @title="(t) => (crumbTail = t)"
          />
        </div>
      </Transition>
    </div>

    <SubscriptionInstallDialog
      :subscription="installSub"
      :sources="installSources"
      @close="installSub = null"
      @updated="
        (s) => {
          installSub = s
          void load(true)
        }
      "
    />
    <SourceDiffDialog
      :open="diffState.open"
      :repo="diffState.repo"
      :item="diffState.item"
      @close="diffState = { open: false, repo: null, item: null }"
      @updated="load(true)"
    />
  </div>
</template>
