<script setup lang="ts">
import { AlertCircleIcon, RefreshCwIcon, XIcon } from '@lucide/vue'
import { onClickOutside, onKeyStroke, useResizeObserver } from '@vueuse/core'
import { computed, nextTick, onMounted, onUnmounted, ref, watch } from 'vue'
import { toast } from 'vue-sonner'

import { api, errorText } from '@/api'
import { Button } from '@/components/ui/button'
import { destMark, deviceMark, sourceMark } from '@/lib/icons'
import { useFlow } from '@/stores/flow'
import type { Flow, PushJob } from '@/types'

import FlowNode from './FlowNode.vue'
import { clientName } from './inbox'
import {
  bindingState,
  coverState,
  deviceBadges,
  destBadges,
  destLine,
  type EdgeState,
  edgeClass,
  sourceBadges,
  sourceLine,
  sourceMeta,
} from './nodes'

// 三列流向图：设备（订阅）→ 来源 → 目的地。连线画在一层 SVG 上，端点位置按节点卡实际渲染的位置量出来。
// 线型表示连通与推送状态：实线正常，红虚线失败，琥珀虚线等待重试，灰虚线未连通或未推送。
// 停用的来源不接设备连线。未连通的设备到各来源的灰点线平时不画，悬停或聚焦相关节点时显示。
// 失败与等待重试的连线支持悬停或点击查看失败原因并直接重试。
const props = defineProps<{ flow: Flow }>()
const emit = defineEmits<{
  select: [kind: 'device' | 'source' | 'destination', id: number]
  changed: []
}>()

const flowStore = useFlow()

interface Edge {
  id: string
  from: string
  to: string
  state: EdgeState
  label?: string
  pushId?: number
  lastError?: string
  destinationName?: string
  // 只在悬停或聚焦到两端之一时才画
  lazy?: boolean
}

const sources = computed(() =>
  [...props.flow.sources].sort((a, b) => Number(b.enabled) - Number(a.enabled)),
)
const devices = computed(() => props.flow.devices)
const dests = computed(() =>
  [...props.flow.destinations].sort((a, b) => Number(b.enabled) - Number(a.enabled)),
)
const sourceOn = computed(() => new Map(props.flow.sources.map((s) => [s.id, s.enabled])))

const repoUpdateSourceIds = computed(() => {
  const ids = new Set<number>()
  for (const it of props.flow.items ?? []) {
    if (it.kind === 'repo_update' && it.source_id) ids.add(it.source_id)
  }
  return ids
})

const edges = computed<Edge[]>(() => {
  const out: Edge[] = []
  const destName = new Map(props.flow.destinations.map((d) => [d.id, d.name]))
  for (const d of devices.value)
    for (const sid of d.source_ids) {
      if (!sourceOn.value.get(sid)) continue
      const state = coverState(props.flow, d, sid)
      out.push({
        id: `c${d.id}-${sid}`,
        from: `dev-${d.id}`,
        to: `src-${sid}`,
        state,
        lazy: state === 'idle',
      })
    }
  for (const b of props.flow.bindings) {
    const state = bindingState(props.flow, b)
    out.push({
      id: `b${b.id}`,
      from: `src-${b.source_id}`,
      to: `dst-${b.destination_id}`,
      state,
      label: state === 'fail' ? '推送失败' : state === 'warn' ? '等待重试' : undefined,
      pushId: b.push_id,
      lastError: b.last_error,
      destinationName: destName.get(b.destination_id),
    })
  }
  return out
})

// ---- 端口位置 ----
const root = ref<HTMLElement | null>(null)
const ports = ref(new Map<string, { l: [number, number]; r: [number, number] }>())
const size = ref({ w: 0, h: 0 })

function measure() {
  const el = root.value
  if (!el) return
  const base = el.getBoundingClientRect()
  const next = new Map<string, { l: [number, number]; r: [number, number] }>()
  el.querySelectorAll<HTMLElement>('[data-node]').forEach((n) => {
    const r = n.getBoundingClientRect()
    const y = r.top - base.top + r.height / 2
    next.set(n.dataset.node!, { l: [r.left - base.left, y], r: [r.right - base.left, y] })
  })
  ports.value = next
  size.value = { w: base.width, h: base.height }
}

useResizeObserver(root, () => measure())
onMounted(() => {
  measure()
  void document.fonts?.ready.then(measure)
})
watch(
  () => props.flow,
  () => void nextTick(measure),
  { deep: true },
)

const legend = [
  { label: '正常', cls: 'border-(--edge)' },
  { label: '失败', cls: 'border-(--edge-failed) border-dashed' },
  { label: '等待重试', cls: 'border-warning border-dashed' },
  { label: '未连通或未推送', cls: 'border-(--edge-idle) border-dotted' },
]

const hovered = ref<string | null>(null)
// 键盘焦点和鼠标悬停分开记，离开时各清各的：焦点从一个节点移走时，鼠标仍停着的节点保持高亮。
// 两者同时存在时取最近发生的那个。
const focused = ref<string | null>(null)
const byFocus = ref(false)
const focus = computed(
  () =>
    (byFocus.value ? (focused.value ?? hovered.value) : (hovered.value ?? focused.value)) ?? null,
)
function hoverOn(node: string) {
  hovered.value = node
  byFocus.value = false
}
function focusOn(node: string) {
  focused.value = node
  byFocus.value = true
}

const paths = computed(() =>
  edges.value.flatMap((e) => {
    const hl = focus.value === e.from || focus.value === e.to
    if (e.lazy && !hl) return []
    const a = ports.value.get(e.from)
    const b = ports.value.get(e.to)
    if (!a || !b) return []
    const [x1, y1] = a.r
    const [x2, y2] = b.l
    const dx = Math.max(24, (x2 - x1) / 2)
    return [
      {
        ...e,
        d: `M${x1},${y1} C${x1 + dx},${y1} ${x2 - dx},${y2} ${x2},${y2}`,
        mid: [(x1 + x2) / 2, (y1 + y2) / 2] as [number, number],
        compactPill: x2 - x1 < 96,
        interactive: e.state === 'fail' || e.state === 'warn',
        hl,
      },
    ]
  }),
)

// ---- 异常连线浮层（悬停预览，点击固定，支持就地重试） ----
const activeEdgeId = ref<string | null>(null)
const pinnedEdgeId = ref<string | null>(null)
const retryingEdgeId = ref<string | null>(null)
const popoverEl = ref<HTMLElement | null>(null)
let hideTimer: ReturnType<typeof setTimeout> | undefined

const openEdgeId = computed(() => pinnedEdgeId.value ?? activeEdgeId.value)
const openEdge = computed(() =>
  openEdgeId.value
    ? (paths.value.find((p) => p.id === openEdgeId.value && p.interactive) ?? null)
    : null,
)

function cancelHide() {
  clearTimeout(hideTimer)
  hideTimer = undefined
}
function enterEdge(id: string) {
  cancelHide()
  activeEdgeId.value = id
}
function leaveEdge() {
  cancelHide()
  hideTimer = setTimeout(() => {
    activeEdgeId.value = null
  }, 180)
}
function togglePinEdge(id: string) {
  cancelHide()
  pinnedEdgeId.value = pinnedEdgeId.value === id ? null : id
  activeEdgeId.value = pinnedEdgeId.value
}
function closePopover() {
  cancelHide()
  pinnedEdgeId.value = null
  activeEdgeId.value = null
}

onClickOutside(popoverEl, () => {
  if (pinnedEdgeId.value) closePopover()
})
onKeyStroke('Escape', () => {
  if (openEdgeId.value) closePopover()
})
onUnmounted(() => cancelHide())

const popoverStyle = computed(() => {
  const edge = openEdge.value
  if (!edge) return {}
  const halfWidth = 140
  const maxX = Math.max(halfWidth, size.value.w - halfWidth)
  const left = Math.min(Math.max(edge.mid[0], halfWidth), maxX)
  const placeBelow = edge.mid[1] < 140
  return {
    left: `${left}px`,
    top: `${edge.mid[1]}px`,
    transform: placeBelow ? 'translate(-50%, 18px)' : 'translate(-50%, calc(-100% - 18px))',
  }
})

async function retryEdge(edge: { id: string; pushId?: number; destinationName?: string }) {
  if (!edge.pushId || retryingEdgeId.value) return
  retryingEdgeId.value = edge.id
  try {
    const { data } = await api.post<PushJob>(`/pushes/${edge.pushId}/retry`, {})
    if (data.status === 'success') {
      toast.success(`已推送至 ${edge.destinationName || '目的地'}`)
    } else {
      toast.error(`推送失败：${data.last_error || '等待自动重试'}`)
    }
    closePopover()
    emit('changed')
    void flowStore.load().catch(() => {})
  } catch (e) {
    toast.error(errorText(e))
  } finally {
    retryingEdgeId.value = null
  }
}
</script>

<template>
  <div ref="root" class="@container relative">
    <svg
      class="pointer-events-none absolute inset-0 hidden overflow-visible @flow:block"
      :width="size.w"
      :height="size.h"
      aria-hidden="true"
    >
      <path
        v-for="p in paths"
        :key="p.id"
        :d="p.d"
        fill="none"
        class="transition-[stroke] duration-200"
        :class="[edgeClass[p.state], p.hl && p.state === 'ok' && 'stroke-(--edge-active)']"
        :stroke-width="p.hl || openEdgeId === p.id ? 2 : 1.5"
      />
      <path
        v-for="p in paths.filter((x) => x.interactive)"
        :key="`hit-${p.id}`"
        :d="p.d"
        fill="none"
        stroke="transparent"
        stroke-width="14"
        class="pointer-events-auto cursor-pointer"
        @mouseenter="enterEdge(p.id)"
        @mouseleave="leaveEdge"
        @click.stop="togglePinEdge(p.id)"
      />
    </svg>

    <div class="pointer-events-none absolute inset-0 z-10 hidden @flow:block">
      <button
        v-for="p in paths.filter((x) => x.interactive)"
        :key="p.id"
        type="button"
        class="bg-background hover:bg-accent focus-visible:ring-ring/50 pointer-events-auto absolute -translate-x-1/2 -translate-y-1/2 rounded-md border text-xs leading-5 whitespace-nowrap shadow-xs transition-colors outline-none focus-visible:ring-[3px]"
        :class="[
          p.state === 'fail'
            ? 'text-destructive border-destructive/40'
            : 'text-warning border-warning/40',
          p.compactPill ? 'inline-flex size-6 items-center justify-center p-0' : 'px-2',
        ]"
        :style="{ left: `${p.mid[0]}px`, top: `${p.mid[1]}px` }"
        :aria-label="`${p.label}：${p.lastError || '点击查看详情并重试'}`"
        :aria-expanded="openEdgeId === p.id"
        @mouseenter="enterEdge(p.id)"
        @mouseleave="leaveEdge"
        @focus="enterEdge(p.id)"
        @click.stop="togglePinEdge(p.id)"
      >
        <AlertCircleIcon v-if="p.compactPill" class="size-3.5" aria-hidden="true" />
        <span v-else>{{ p.label }}</span>
      </button>

      <div
        v-if="openEdge"
        ref="popoverEl"
        role="dialog"
        aria-label="推送异常详情"
        class="bg-popover text-popover-foreground pointer-events-auto absolute z-20 w-[264px] rounded-lg border p-3 shadow-lg"
        :style="popoverStyle"
        @mouseenter="enterEdge(openEdge.id)"
        @mouseleave="leaveEdge"
        @click.stop
      >
        <div class="flex items-start justify-between gap-2">
          <div class="min-w-0">
            <p
              class="text-xs font-semibold"
              :class="openEdge.state === 'fail' ? 'text-destructive' : 'text-warning'"
            >
              {{ openEdge.label }}
            </p>
            <p v-if="openEdge.destinationName" class="text-muted-foreground truncate text-xs">
              推送至 {{ openEdge.destinationName }}
            </p>
          </div>
          <button
            type="button"
            class="text-muted-foreground hover:text-foreground -mt-0.5 -mr-1 inline-flex size-6 shrink-0 items-center justify-center rounded-md"
            aria-label="关闭"
            @click="closePopover"
          >
            <XIcon class="size-3.5" />
          </button>
        </div>
        <p class="text-muted-foreground mt-2 text-xs leading-relaxed break-words">
          {{ openEdge.lastError || '推送失败' }}
        </p>
        <div v-if="openEdge.pushId" class="mt-3 flex justify-end">
          <Button size="xs" :disabled="retryingEdgeId === openEdge.id" @click="retryEdge(openEdge)">
            <RefreshCwIcon :class="retryingEdgeId === openEdge.id && 'animate-spin'" /> 立即重试
          </Button>
        </div>
      </div>
    </div>

    <div class="mb-6 hidden justify-end @flow:flex">
      <p
        class="bg-card text-muted-foreground flex flex-wrap items-center gap-x-4 gap-y-1 rounded-lg border px-3 py-1.5 text-xs"
      >
        <span v-for="l in legend" :key="l.label" class="flex items-center gap-1.5">
          <span class="w-5 border-t-2" :class="l.cls" />{{ l.label }}
        </span>
        <span v-if="$slots.summary" class="border-l pl-4"><slot name="summary" /></span>
      </p>
    </div>
    <p
      v-if="$slots.summary"
      class="text-muted-foreground mb-6 flex justify-end px-0.5 text-xs @flow:hidden"
    >
      <slot name="summary" />
    </p>

    <div
      class="relative grid gap-6 @flow:grid-cols-[minmax(150px,190px)_minmax(200px,250px)_minmax(150px,200px)] @flow:items-center @flow:justify-between @flow:gap-8"
    >
      <section class="grid min-w-0 grid-cols-1 content-center gap-3" aria-label="设备">
        <h2 class="text-muted-foreground flex justify-between px-0.5 text-xs">
          设备 · 订阅<span>{{ devices.length }} 台</span>
        </h2>
        <div
          v-for="d in devices"
          :key="d.id"
          @mouseenter="hoverOn(`dev-${d.id}`)"
          @mouseleave="hovered = null"
          @focusin="focusOn(`dev-${d.id}`)"
          @focusout="focused = null"
        >
          <FlowNode
            :mark="deviceMark(d.client)"
            :title="d.name"
            :subtitle="clientName(d.client)"
            :badges="deviceBadges(d)"
            :line="`覆盖 ${d.source_ids.length} 个来源`"
            :muted="d.status === 'not_installed'"
            :data-node="`dev-${d.id}`"
            port-right
            @select="emit('select', 'device', d.id)"
          />
        </div>
      </section>

      <section class="grid min-w-0 grid-cols-1 content-center gap-3" aria-label="来源">
        <h2 class="text-muted-foreground flex justify-between px-0.5 text-xs">
          来源<span>已启用 {{ sources.filter((s) => s.enabled).length }} 个</span>
        </h2>
        <div
          v-for="s in sources"
          :key="s.id"
          @mouseenter="hoverOn(`src-${s.id}`)"
          @mouseleave="hovered = null"
          @focusin="focusOn(`src-${s.id}`)"
          @focusout="focused = null"
        >
          <FlowNode
            :mark="sourceMark(s)"
            :title="s.name"
            :subtitle="s.key"
            mono
            :badges="
              sourceBadges(s, {
                collecting: flowStore.collectingSourceIds.has(s.id),
                repoUpdate: repoUpdateSourceIds.has(s.id),
              })
            "
            :meta="sourceMeta(s)"
            :line="s.enabled ? sourceLine(flow, s) : undefined"
            :muted="!s.enabled"
            :data-node="`src-${s.id}`"
            port-left
            port-right
            @select="emit('select', 'source', s.id)"
          />
        </div>
      </section>

      <section class="grid min-w-0 grid-cols-1 content-center gap-3" aria-label="目的地">
        <h2 class="text-muted-foreground flex justify-between px-0.5 text-xs">
          目的地<span>{{ dests.length }} 个</span>
        </h2>
        <div
          v-for="d in dests"
          :key="d.id"
          @mouseenter="hoverOn(`dst-${d.id}`)"
          @mouseleave="hovered = null"
          @focusin="focusOn(`dst-${d.id}`)"
          @focusout="focused = null"
        >
          <FlowNode
            :mark="destMark(d.kind)"
            :title="d.name"
            :subtitle="d.kind === 'webhook' ? 'Webhook' : '青龙'"
            :badges="destBadges(flow, d)"
            :line="destLine(d)"
            :muted="!d.enabled"
            :data-node="`dst-${d.id}`"
            port-left
            @select="emit('select', 'destination', d.id)"
          />
        </div>
      </section>
    </div>
  </div>
</template>
