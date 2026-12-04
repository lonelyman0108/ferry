<script setup lang="ts">
import {
  CheckIcon,
  ChevronDownIcon,
  DownloadIcon,
  LoaderCircleIcon,
  PlusIcon,
  TriangleAlertIcon,
} from '@lucide/vue'
import { computed, onUnmounted, ref, watch } from 'vue'
import { toast } from 'vue-sonner'

import { api, errorText } from '@/api'
import BrandIcon from '@/components/BrandIcon.vue'
import SubscriptionEditDialog from '@/components/dialogs/SubscriptionEditDialog.vue'
import { isDeviceAwaitingKey } from '@/components/flow/nodes'
import StatusBadge from '@/components/StatusBadge.vue'
import { Button } from '@/components/ui/button'
import { Switch } from '@/components/ui/switch'
import { fmtAgo } from '@/format'
import { icons } from '@/lib/icons'
import { cn } from '@/lib/utils'
import { useLive } from '@/stores/live'
import { bindingModes, type Endpoint, type FlowDevice, type Lane, type Subscription } from '@/types'

// 来源详情顶部的内联可折叠接入清单：加入订阅 → 客户端安装或更新 → 推送至目的地 → 等待首次回传。
// 四步状态直接从 lane 计算并随 SSE 实时刷新，不再轮询；展开时按需读取订阅与访问地址列表以支持快速勾选。
const props = defineProps<{
  lane: Lane
  open: boolean
}>()

const emit = defineEmits<{
  'update:open': [value: boolean]
  changed: []
  install: [subscriptionId: number]
  'add-binding': []
}>()

const live = useLive()
const subs = ref<Subscription[]>([])
const endpoints = ref<Endpoint[]>([])
const metaLoaded = ref(false)
const metaLoading = ref(false)
const busySubId = ref(0)
const subDialogOpen = ref(false)

async function loadMeta(quiet = false) {
  if (metaLoading.value) return
  metaLoading.value = true
  try {
    const [subRes, epRes] = await Promise.all([
      api.get<Subscription[]>('/subscriptions'),
      api.get<Endpoint[]>('/endpoints'),
    ])
    subs.value = subRes.data
    endpoints.value = epRes.data
    metaLoaded.value = true
  } catch (e) {
    if (!quiet) toast.error(errorText(e))
  } finally {
    metaLoading.value = false
  }
}

watch(
  () => props.open,
  (opened) => {
    if (opened && !metaLoaded.value) void loadMeta()
  },
  { immediate: true },
)

let refreshTimer: ReturnType<typeof setTimeout> | undefined
const unsubLive = live.subscribe((ev) => {
  if (!props.open) return
  if (ev.type.startsWith('subscription.')) {
    clearTimeout(refreshTimer)
    refreshTimer = setTimeout(() => {
      refreshTimer = undefined
      void loadMeta(true)
    }, 200)
  }
})

onUnmounted(() => {
  unsubLive()
  clearTimeout(refreshTimer)
})

const source = computed(() => props.lane.source)
const included = (s: Subscription) => s.all_sources || s.source_keys.includes(source.value.key)

const pendingDevices = computed(() =>
  props.lane.devices.filter(
    (d) => d.outdated || d.status === 'not_installed' || isDeviceAwaitingKey(d),
  ),
)

const done = computed(() => ({
  subscribe: props.lane.devices.length > 0,
  install: props.lane.devices.length > 0 && pendingDevices.value.length === 0,
  push: props.lane.bindings.length > 0,
  data: props.lane.identities.length > 0,
}))

const doneCount = computed(
  () =>
    [done.value.subscribe, done.value.install, done.value.push, done.value.data].filter(Boolean)
      .length,
)

const nextStepLabel = computed(() => {
  if (!done.value.subscribe) return '加入订阅'
  if (!done.value.install) return '在客户端中安装或更新'
  if (!done.value.push) return '推送至目的地'
  if (!done.value.data) return '等待首次回传'
  return ''
})

const stepClass = (ok: boolean) =>
  cn(
    'flex size-6 shrink-0 items-center justify-center rounded-full border text-xs font-semibold',
    ok ? 'border-success bg-success text-primary-foreground' : 'text-muted-foreground',
  )

function deviceStatusBadge(d: FlowDevice): { label: string; tone: 'warning' | 'neutral' | 'info' } {
  if (d.outdated) return { label: '待更新', tone: 'warning' }
  if (isDeviceAwaitingKey(d)) return { label: '待填写密钥', tone: 'warning' }
  if (d.status === 'installed') return { label: '未连通', tone: 'info' }
  return { label: '未安装', tone: 'neutral' }
}

function deviceActionLabel(d: FlowDevice): string {
  if (d.outdated) return '更新订阅'
  if (isDeviceAwaitingKey(d)) return '填写密钥'
  return '安装引导'
}

// 勾选、取消一个订阅：只改它的来源列表，其余设置原样提交。
async function toggleSubscription(s: Subscription, on: boolean) {
  busySubId.value = s.id
  try {
    const keys = on
      ? [...s.source_keys, source.value.key]
      : s.source_keys.filter((k) => k !== source.value.key)
    await api.put(`/subscriptions/${s.id}`, {
      name: s.name,
      client: s.client,
      endpoint_id: s.endpoint_id,
      fallback_id: s.fallback_id || null,
      all_sources: false,
      source_keys: keys,
      transport_mode: s.transport.mode,
      script_url: s.script_url,
    })
    await loadMeta(true)
    emit('changed')
  } catch (e) {
    toast.error(errorText(e))
  } finally {
    busySubId.value = 0
  }
}

async function onSubCreated(sub: Subscription, created: boolean) {
  await loadMeta(true)
  emit('changed')
  if (created) emit('install', sub.id)
}
</script>

<template>
  <section class="bg-card overflow-hidden rounded-xl border" aria-label="接入清单">
    <button
      type="button"
      class="hover:bg-accent/40 flex w-full flex-wrap items-center gap-x-2.5 gap-y-1 px-4 py-3 text-left transition"
      :aria-expanded="open"
      @click="emit('update:open', !open)"
    >
      <component :is="icons.checklist" class="text-muted-foreground size-4 shrink-0" />
      <span class="text-sm font-semibold">接入清单</span>
      <StatusBadge v-if="doneCount === 4" tone="success" dot>已就绪</StatusBadge>
      <span v-else class="text-muted-foreground text-xs">
        已完成 {{ doneCount }} / 4 步<template v-if="!open && nextStepLabel">
          · 待完成：{{ nextStepLabel }}</template
        >
      </span>
      <ChevronDownIcon
        class="text-muted-foreground ml-auto size-4 shrink-0 transition-transform"
        :class="!open && '-rotate-90'"
      />
    </button>

    <div v-if="open" class="grid gap-4 border-t p-4">
      <p
        v-if="!source.enabled"
        class="border-warning/30 bg-warning/5 text-warning flex items-center gap-2 rounded-lg border px-3 py-2 text-xs"
      >
        <TriangleAlertIcon class="size-4 shrink-0" />来源已停用：订阅不读取该来源，也不接收其回传。
      </p>

      <ol class="grid gap-4">
        <li class="grid grid-cols-[1.5rem_1fr] gap-3">
          <span :class="stepClass(done.subscribe)">
            <CheckIcon v-if="done.subscribe" class="size-3.5" /><template v-else>1</template>
          </span>
          <div class="grid min-w-0 gap-2">
            <div>
              <div class="text-sm font-medium">加入订阅</div>
              <p class="text-muted-foreground text-xs">
                选择读取该来源的订阅。变更后，订阅的 MITM 域名随之更新。
              </p>
            </div>
            <div
              v-if="metaLoading && !metaLoaded"
              class="text-muted-foreground flex items-center gap-1.5 text-xs"
            >
              <LoaderCircleIcon class="size-3.5 animate-spin" />正在加载订阅列表…
            </div>
            <div v-else-if="subs.length" class="divide-y rounded-lg border">
              <div v-for="s in subs" :key="s.id" class="flex items-center gap-2.5 px-3 py-2">
                <BrandIcon :brand="s.client" size="sm" />
                <span class="min-w-0 flex-1 truncate text-sm">{{ s.name }}</span>
                <span v-if="s.all_sources" class="text-muted-foreground text-xs">包含全部来源</span>
                <Switch
                  :model-value="included(s)"
                  :disabled="s.all_sources || busySubId === s.id"
                  :aria-label="`${s.name} 读取该来源`"
                  @update:model-value="(v: boolean) => toggleSubscription(s, v)"
                />
              </div>
            </div>
            <p v-else-if="!endpoints.length" class="text-muted-foreground text-xs">
              暂无访问地址，请在
              <router-link to="/settings" class="text-primary underline-offset-2 hover:underline"
                >设置 → 访问地址</router-link
              >
              中添加。
            </p>
            <div v-else class="flex flex-wrap items-center gap-2 text-xs">
              <span class="text-muted-foreground">暂无订阅。</span>
              <Button variant="outline" size="sm" @click="subDialogOpen = true">
                <PlusIcon /> 新建订阅
              </Button>
            </div>
          </div>
        </li>

        <li class="grid grid-cols-[1.5rem_1fr] gap-3">
          <span :class="stepClass(done.install)">
            <CheckIcon v-if="done.install" class="size-3.5" /><template v-else>2</template>
          </span>
          <div class="grid min-w-0 gap-2">
            <div>
              <div class="text-sm font-medium">在客户端中安装或更新</div>
              <p class="text-muted-foreground text-xs">
                订阅须安装至设备的代理客户端；MITM 域名变更后，需在客户端中更新订阅。
              </p>
            </div>
            <div v-if="pendingDevices.length" class="divide-y rounded-lg border">
              <div
                v-for="d in pendingDevices"
                :key="d.id"
                class="flex flex-wrap items-center gap-2.5 px-3 py-2"
              >
                <BrandIcon :brand="d.client" size="sm" />
                <span class="min-w-0 flex-1 truncate text-sm">{{ d.name }}</span>
                <StatusBadge :tone="deviceStatusBadge(d).tone" dot>{{
                  deviceStatusBadge(d).label
                }}</StatusBadge>
                <Button size="sm" @click="emit('install', d.id)">
                  <DownloadIcon /> {{ deviceActionLabel(d) }}
                </Button>
              </div>
            </div>
            <p
              v-else-if="lane.devices.length"
              class="text-success flex items-center gap-1.5 text-xs"
            >
              <CheckIcon class="size-3.5 shrink-0" />已覆盖该来源的订阅均已安装，且为最新版本。
            </p>
            <p v-else class="text-muted-foreground text-xs">请完成上一步。</p>
          </div>
        </li>

        <li class="grid grid-cols-[1.5rem_1fr] gap-3">
          <span :class="stepClass(done.push)">
            <CheckIcon v-if="done.push" class="size-3.5" /><template v-else>3</template>
          </span>
          <div class="grid min-w-0 gap-2">
            <div>
              <div class="text-sm font-medium">推送至目的地</div>
              <p class="text-muted-foreground text-xs">
                新值生效后自动推送至目的地，例如青龙或 Webhook。
              </p>
            </div>
            <div v-if="lane.bindings.length" class="divide-y rounded-lg border">
              <div
                v-for="b in lane.bindings"
                :key="b.id"
                class="flex flex-wrap items-center gap-2 px-3 py-2 text-sm"
              >
                <span class="min-w-0 flex-1 truncate">{{ b.destination_name }}</span>
                <StatusBadge :tone="b.mode === 'joined' ? 'indigo' : 'sky'">{{
                  bindingModes[b.mode as keyof typeof bindingModes] ?? b.mode
                }}</StatusBadge>
                <StatusBadge v-if="!b.enabled" tone="neutral" dot>已停用</StatusBadge>
              </div>
            </div>
            <div>
              <Button variant="outline" size="sm" @click="emit('add-binding')">
                <PlusIcon /> 添加推送规则
              </Button>
            </div>
          </div>
        </li>

        <li class="grid grid-cols-[1.5rem_1fr] gap-3">
          <span :class="stepClass(done.data)">
            <CheckIcon v-if="done.data" class="size-3.5" /><template v-else>4</template>
          </span>
          <div class="grid min-w-0 gap-2">
            <div>
              <div class="text-sm font-medium">等待首次回传</div>
              <p class="text-muted-foreground text-xs">
                在设备上打开「{{ source.name }}」对应的 App，发起符合匹配规则的请求。
              </p>
            </div>
            <div
              class="flex flex-wrap items-center gap-2 rounded-lg border px-3 py-2.5 text-xs"
              :class="done.data ? 'border-success/30 bg-success/5' : ''"
            >
              <template v-if="done.data">
                <CheckIcon class="text-success size-3.5 shrink-0" />已收到
                {{ lane.identities.length }} 个身份 · 最近回传 {{ fmtAgo(source.last_seen_at) }}
              </template>
              <template v-else-if="lane.batches.length">
                <LoaderCircleIcon
                  class="text-info size-3.5 shrink-0 animate-spin"
                />已收到回传，正在收集…
              </template>
              <template v-else>
                <LoaderCircleIcon
                  class="text-muted-foreground size-3.5 shrink-0 animate-spin"
                />暂未收到回传
              </template>
            </div>
          </div>
        </li>
      </ol>
    </div>
  </section>

  <SubscriptionEditDialog
    v-model:open="subDialogOpen"
    :endpoints="endpoints"
    @saved="onSubCreated"
  />
</template>
