<script setup lang="ts">
import { ArrowRightIcon, HistoryIcon, PlugZapIcon, PlusIcon } from '@lucide/vue'
import { computed, nextTick, onMounted, reactive, ref, watch } from 'vue'
import { RouterLink, useRoute, useRouter } from 'vue-router'
import { toast } from 'vue-sonner'

import { api, errorText } from '@/api'
import BindingEditDialog from '@/components/dialogs/BindingEditDialog.vue'
import DestinationEditDialog from '@/components/dialogs/DestinationEditDialog.vue'
import EmptyState from '@/components/EmptyState.vue'
import EntityIcon from '@/components/EntityIcon.vue'
import FormDialog from '@/components/FormDialog.vue'
import FormField from '@/components/FormField.vue'
import HintText from '@/components/HintText.vue'
import ListRow from '@/components/ListRow.vue'
import ListSkeleton from '@/components/ListSkeleton.vue'
import PageHeader from '@/components/PageHeader.vue'
import RowActions from '@/components/RowActions.vue'
import SourceAvatar from '@/components/SourceAvatar.vue'
import StatusBadge from '@/components/StatusBadge.vue'
import { Button } from '@/components/ui/button'
import { NativeSelect, NativeSelectOption } from '@/components/ui/native-select'
import { fmtAgo, fmtTime } from '@/format'
import { useFormCheck } from '@/lib/form'
import { destMark, icons } from '@/lib/icons'
import { toneText } from '@/lib/tone'
import { useOverview } from '@/stores/overview'
import {
  type Binding,
  bindingModes,
  type Destination,
  destinationKinds,
  type Identity,
  pushErrored,
  type PushJob,
  pushStateOf,
  pushStates,
  type SourceSummary,
} from '@/types'

const route = useRoute()
const router = useRouter()
const overview = useOverview()

// 来源筛选按来源标识放在地址里，刷新、分享链接或从来源详情跳转过来时保留。
const sourceFilter = computed({
  get: () => (typeof route.query.source === 'string' ? route.query.source : ''),
  set: (v) => void router.replace({ query: { ...route.query, source: v || undefined } }),
})
const filteredSourceID = computed(() => sources.value.find((s) => s.key === sourceFilter.value)?.id)
const pushActivityLink = computed(() => ({
  path: '/activity',
  query: {
    type: 'push',
    ...(sourceFilter.value ? { source: sourceFilter.value } : {}),
  },
}))

const loaded = ref(false)
const dests = ref<Destination[]>([])
const bindings = ref<Binding[]>([])
const sources = ref<SourceSummary[]>([])
const identities = ref<Identity[]>([])
const busy = ref(false)

const sourceOf = (id: number) => sources.value.find((s) => s.id === id)
const sourceName = (id: number) => sourceOf(id)?.name ?? `#${id}`
const destOf = (id: number) => dests.value.find((d) => d.id === id)
const destName = (id: number) => destOf(id)?.name ?? `#${id}`
const bindingLabel = (id: number) => {
  const b = bindings.value.find((x) => x.id === id)
  return b ? `${sourceName(b.source_id)} → ${destName(b.destination_id)}` : `推送规则 #${id}`
}
// 推到这个目的地的推送规则数；为 0 时不会有任何推送，和通知渠道的规则数同一种写法。
const bindingsOf = (d: Destination) =>
  bindings.value.filter((b) => b.destination_id === d.id).length
const shownBindings = computed(() =>
  sourceFilter.value
    ? bindings.value.filter((b) => b.source_id === filteredSourceID.value)
    : bindings.value,
)

async function load() {
  try {
    const [d, b, s, a] = await Promise.all([
      api.get<Destination[]>('/destinations'),
      api.get<Binding[]>('/bindings'),
      api.get<SourceSummary[]>('/sources'),
      api.get<Identity[]>('/identities'),
    ])
    dests.value = d.data
    bindings.value = b.data
    sources.value = s.data
    identities.value = a.data
  } catch (e) {
    toast.error(errorText(e))
  } finally {
    loaded.value = true
  }
}

function scrollToBindingsIfNeeded() {
  if (route.query.tab === 'bindings' || route.hash === '#bindings') {
    void nextTick(() => {
      document.getElementById('bindings')?.scrollIntoView({ behavior: 'smooth', block: 'start' })
    })
  }
}

// 从目的地详情带 ?edit=<目的地 ID> 进来时直接打开编辑表单；带 ?tab=bindings / #bindings / ?source= 时滚动至推送规则分区。
onMounted(async () => {
  await load()
  const id = Number(route.query.edit)
  const target = id ? dests.value.find((d) => d.id === id) : undefined
  if (target) editDest(target)
  if (route.query.edit) void router.replace({ query: { ...route.query, edit: undefined } })
  if (route.query.tab === 'bindings' || route.hash === '#bindings' || route.query.source) {
    void nextTick(() => {
      document.getElementById('bindings')?.scrollIntoView({ behavior: 'smooth', block: 'start' })
    })
  }
})

watch([() => route.query.tab, () => route.hash], scrollToBindingsIfNeeded)

function toastPush(job: PushJob) {
  const state = pushStateOf(job)
  if (state === 'success') toast.success('推送成功')
  else if (state === 'failed' || state === 'retrying')
    toast.error(`推送失败：${job.last_error ?? ''}`)
  else toast.info(`推送状态：${pushStates[state].label}`)
}

// ---- 目的地 ----
const destDialogOpen = ref(false)
const editingDest = ref<Destination | null>(null)

function newDest() {
  editingDest.value = null
  destDialogOpen.value = true
}

function editDest(d: Destination) {
  editingDest.value = d
  destDialogOpen.value = true
}

async function retryDestFailures(destId: number) {
  try {
    const jobs = (await api.get<PushJob[]>('/pushes', { params: { destination: destId } })).data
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
    await Promise.all([load(), overview.load()])
  } catch (e) {
    toast.error(errorText(e))
  }
}

async function onDestSaved(saved: Destination) {
  const isEdit = !!editingDest.value
  await Promise.all([load(), overview.load()])
  if (!isEdit) return
  const refreshed = dests.value.find((d) => d.id === saved.id)
  const failedCount = refreshed?.problems ?? 0
  if (failedCount > 0) {
    toast.success('已保存', {
      description: `该目的地有 ${failedCount} 个推送异常，可立即重试`,
      action: {
        label: '立即重试',
        onClick: () => void retryDestFailures(saved.id),
      },
    })
  } else {
    toast.success('已保存')
  }
}

const testing = ref(0)
async function testDest(d: Destination) {
  testing.value = d.id
  try {
    const r = (await api.post<{ ok: boolean; error?: string }>(`/destinations/${d.id}/test`, {}))
      .data
    if (r.ok) toast.success(`「${d.name}」连接正常`)
    else toast.error(`「${d.name}」连接失败：${r.error}`)
  } catch (e) {
    toast.error(errorText(e))
  } finally {
    testing.value = 0
  }
}

// 列表里的启用开关：切换即保存。密钥不回显，留空由后端沿用旧值。
const toggling = ref('')
async function toggleDest(d: Destination, enabled: boolean) {
  toggling.value = `d${d.id}`
  try {
    await api.put(`/destinations/${d.id}`, {
      name: d.name,
      kind: d.kind,
      enabled,
      config: d.config,
    })
    d.enabled = enabled
    void overview.load()
  } catch (e) {
    toast.error(errorText(e))
  } finally {
    toggling.value = ''
  }
}

async function toggleBinding(b: Binding, enabled: boolean) {
  toggling.value = `b${b.id}`
  try {
    const { source_id, destination_id, mode, rename } = b
    await api.put(`/bindings/${b.id}`, { source_id, destination_id, mode, rename, enabled })
    b.enabled = enabled
    void overview.load()
  } catch (e) {
    toast.error(errorText(e))
  } finally {
    toggling.value = ''
  }
}

async function removeDest(d: Destination) {
  try {
    await api.delete(`/destinations/${d.id}`)
    toast.success('已删除')
    await Promise.all([load(), overview.load()])
  } catch (e) {
    toast.error(errorText(e))
  }
}

// ---- 推送规则 ----
const bindingDialogOpen = ref(false)
const editingBinding = ref<Binding | null>(null)

function newBinding() {
  editingBinding.value = null
  bindingDialogOpen.value = true
}

function editBinding(b: Binding) {
  editingBinding.value = b
  bindingDialogOpen.value = true
}

async function onBindingSaved() {
  await Promise.all([load(), overview.load()])
}

async function removeBinding(b: Binding) {
  try {
    await api.delete(`/bindings/${b.id}`)
    toast.success('已删除')
    await Promise.all([load(), overview.load()])
  } catch (e) {
    toast.error(errorText(e))
  }
}

// ---- 手动推送 ----
const pushForm = reactive({ open: false, binding: null as Binding | null, identity_id: 0 })
const pushIdentities = computed(() =>
  identities.value.filter((a) => a.source_id === pushForm.binding?.source_id),
)

const pushCheck = useFormCheck(() => ({
  identity_id:
    pushForm.binding?.mode === 'per_identity' &&
    !pushForm.identity_id &&
    (pushIdentities.value.length ? '请选择身份' : '该来源暂无登录态，回传后方可推送'),
}))

function openPush(b: Binding) {
  pushCheck.reset()
  pushForm.binding = b
  pushForm.identity_id = identities.value.find((a) => a.source_id === b.source_id)?.id ?? 0
  pushForm.open = true
}

async function runPush() {
  const b = pushForm.binding
  if (!b || !pushCheck.ok()) return
  busy.value = true
  try {
    const job = (
      await api.post<PushJob>('/pushes', {
        binding_id: b.id,
        identity_id: b.mode === 'per_identity' ? pushForm.identity_id : null,
      })
    ).data
    toastPush(job)
    pushForm.open = false
    await Promise.all([load(), overview.load()])
  } catch (e) {
    toast.error(errorText(e))
  } finally {
    busy.value = false
  }
}
</script>

<template>
  <PageHeader>
    <template #actions>
      <Button as-child variant="outline">
        <RouterLink :to="pushActivityLink"><HistoryIcon /> 查看推送记录</RouterLink>
      </Button>
      <Button @click="newDest"><PlusIcon /> 新建目的地</Button>
    </template>
  </PageHeader>

  <div class="grid gap-8">
    <!-- 目的地 -->
    <section id="destinations" class="grid scroll-mt-20 gap-3">
      <div class="flex flex-wrap items-center justify-between gap-2">
        <h2 class="flex items-center gap-2 text-base font-semibold">
          <component :is="icons.destination" class="text-muted-foreground size-4" />
          目的地
          <span
            class="bg-muted text-muted-foreground rounded-full px-2 py-0.5 text-xs font-medium tabular-nums"
            >{{ dests.length }}</span
          >
        </h2>
      </div>
      <HintText>密钥仅可写入，保存后不回显。</HintText>
      <ListSkeleton v-if="!loaded" :rows="2" />
      <EmptyState
        v-else-if="!dests.length"
        :icon="icons.destination"
        title="暂无目的地"
        description="目的地是登录态的最终写入位置，例如青龙环境变量或自定义 Webhook。"
      >
        <Button @click="newDest"><PlusIcon /> 新建目的地</Button>
      </EmptyState>
      <div v-else class="grid gap-3">
        <ListRow v-for="d in dests" :key="d.id" :dim="!d.enabled">
          <template #icon>
            <EntityIcon :mark="destMark(d.kind)" />
          </template>
          <template #title
            ><router-link
              :to="`/destinations/${d.id}`"
              data-row-link
              class="outline-none after:absolute after:inset-0 after:rounded-xl"
              >{{ d.name }}</router-link
            ></template
          >
          <template #badges>
            <StatusBadge v-if="!d.enabled" dot>已停用</StatusBadge>
            <StatusBadge :tone="d.kind === 'qinglong' ? 'emerald' : 'sky'">{{
              destinationKinds[d.kind]
            }}</StatusBadge>
            <StatusBadge v-if="bindingsOf(d)" tone="neutral"
              >{{ bindingsOf(d) }} 条推送规则</StatusBadge
            >
            <StatusBadge v-else tone="warning">未关联推送规则</StatusBadge>
            <StatusBadge v-if="d.problems" tone="danger" dot
              >{{ d.problems }} 个推送异常</StatusBadge
            >
          </template>
          <template #description>
            <span class="font-mono break-all">{{
              d.kind === 'qinglong'
                ? d.config.base_url
                : `${d.config.method ?? 'POST'} ${d.config.url}`
            }}</span>
            <span
              v-if="d.last_push"
              class="flex items-center gap-1"
              :title="fmtTime(d.last_push.finished_at ?? d.last_push.created_at)"
              ><HistoryIcon class="size-3.5" />最近推送
              {{ fmtAgo(d.last_push.finished_at ?? d.last_push.created_at) }} ·
              <span :class="toneText[pushStates[pushStateOf(d.last_push)].tone]">{{
                pushStates[pushStateOf(d.last_push)].label
              }}</span></span
            >
          </template>
          <template #actions>
            <RowActions
              :name="d.name"
              :enabled="d.enabled"
              :toggling="toggling === `d${d.id}`"
              delete-title="删除目的地？"
              delete-description="存在引用该目的地的推送规则时无法删除；已写入目的地的变量将保留。"
              @toggle="(v) => toggleDest(d, v)"
              @edit="editDest(d)"
              @remove="removeDest(d)"
            >
              <Button variant="outline" size="sm" :disabled="testing === d.id" @click="testDest(d)">
                <PlugZapIcon /> 测试连接
              </Button>
            </RowActions>
          </template>
        </ListRow>
      </div>
    </section>

    <!-- 推送规则 -->
    <section id="bindings" class="grid scroll-mt-20 gap-3 border-t pt-8">
      <div class="flex flex-wrap items-center justify-between gap-3">
        <h2 class="flex items-center gap-2 text-base font-semibold">
          <component :is="icons.bindings" class="text-muted-foreground size-4" />
          推送规则
          <span
            class="bg-muted text-muted-foreground rounded-full px-2 py-0.5 text-xs font-medium tabular-nums"
            >{{
              sourceFilter ? `${shownBindings.length} / ${bindings.length}` : bindings.length
            }}</span
          >
        </h2>
        <div class="flex flex-wrap items-center gap-2">
          <NativeSelect v-model="sourceFilter" aria-label="按来源筛选">
            <NativeSelectOption value="">全部来源</NativeSelectOption>
            <NativeSelectOption v-for="s in sources" :key="s.key" :value="s.key">{{
              s.name
            }}</NativeSelectOption>
          </NativeSelect>
          <Button variant="outline" :disabled="!loaded" @click="newBinding"
            ><PlusIcon /> 新建推送规则</Button
          >
        </div>
      </div>
      <HintText>
        仅管理备注以 <code class="bg-muted rounded px-1 font-mono">ferry:</code>
        开头的青龙变量，其余变量不受影响。
      </HintText>
      <ListSkeleton v-if="!loaded" :rows="2" />
      <EmptyState
        v-else-if="!bindings.length"
        :icon="icons.bindings"
        title="暂无推送规则"
        description="推送规则定义各来源的登录态推送至哪个目的地。"
      >
        <Button v-if="!dests.length" @click="newDest"><PlusIcon /> 新建目的地</Button>
        <Button v-else-if="!sources.length" as-child
          ><RouterLink to="/sources/new"><PlusIcon /> 新建来源</RouterLink></Button
        >
        <Button v-else @click="newBinding"><PlusIcon /> 新建推送规则</Button>
      </EmptyState>
      <EmptyState
        v-else-if="!shownBindings.length"
        :icon="icons.bindings"
        title="该来源暂无推送规则"
      >
        <Button @click="newBinding"><PlusIcon /> 新建推送规则</Button>
      </EmptyState>
      <div v-else class="grid gap-2.5">
        <ListRow v-for="b in shownBindings" :key="b.id" :dim="!b.enabled">
          <template #icon>
            <SourceAvatar
              :name="sourceName(b.source_id)"
              :skey="sourceOf(b.source_id)?.key ?? ''"
              :icon="sourceOf(b.source_id)?.icon ?? ''"
              :disabled="sourceOf(b.source_id)?.enabled === false"
            />
          </template>
          <template #title>
            <span class="flex flex-wrap items-center gap-1.5"
              >{{ sourceName(b.source_id) }}
              <ArrowRightIcon class="text-muted-foreground size-3.5" />
              <EntityIcon
                v-if="destOf(b.destination_id)"
                :mark="destMark(destOf(b.destination_id)!.kind)"
                size="xs"
              />
              {{ destName(b.destination_id) }}</span
            >
          </template>
          <template #badges>
            <StatusBadge v-if="!b.enabled" dot>已停用</StatusBadge>
            <StatusBadge :tone="b.mode === 'joined' ? 'indigo' : 'sky'">{{
              bindingModes[b.mode]
            }}</StatusBadge>
          </template>
          <template #description>
            <template v-if="Object.keys(b.rename).length">
              <span v-for="(to, from) in b.rename" :key="from" class="font-mono"
                >{{ from }} → {{ to }}</span
              >
            </template>
            <span v-else>沿用原变量名</span>
          </template>
          <template #actions>
            <RowActions
              :name="bindingLabel(b.id)"
              :enabled="b.enabled"
              :toggling="toggling === `b${b.id}`"
              delete-title="删除推送规则？"
              delete-description="删除后停止推送，已写入目的地的变量将保留。"
              @toggle="(v) => toggleBinding(b, v)"
              @edit="editBinding(b)"
              @remove="removeBinding(b)"
            >
              <Button variant="outline" size="sm" :disabled="!b.enabled" @click="openPush(b)"
                ><component :is="icons.push" /> 手动推送</Button
              >
            </RowActions>
          </template>
        </ListRow>
      </div>
    </section>
  </div>

  <DestinationEditDialog
    v-model:open="destDialogOpen"
    :destination="editingDest"
    :silent-toast="!!editingDest"
    @saved="onDestSaved"
  />

  <BindingEditDialog
    v-model:open="bindingDialogOpen"
    :binding="editingBinding"
    :preset-source-id="filteredSourceID || 0"
    :sources="sources"
    :destinations="dests"
    @saved="onBindingSaved"
  />

  <!-- 手动推送 -->
  <FormDialog
    v-model:open="pushForm.open"
    title="手动推送"
    :description="pushForm.binding ? bindingLabel(pushForm.binding.id) : ''"
    :icon="icons.push"
    size="sm"
    submit-text="执行推送"
    :busy="busy"
    @submit="runPush"
  >
    <FormField
      v-if="pushForm.binding?.mode === 'per_identity'"
      label="身份"
      for="push-identity"
      :error="pushCheck.errors.identity_id"
    >
      <NativeSelect id="push-identity" v-model.number="pushForm.identity_id" class="w-full">
        <NativeSelectOption v-for="a in pushIdentities" :key="a.id" :value="a.id">{{
          a.key === 'default' ? '默认' : a.key
        }}</NativeSelectOption>
      </NativeSelect>
      <template v-if="!pushIdentities.length" #hint>该来源暂无登录态，回传后方可推送</template>
    </FormField>
    <p v-else class="text-muted-foreground text-sm">将全部身份的当前值合并后推送一次。</p>
  </FormDialog>
</template>
