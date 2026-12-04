<script setup lang="ts">
import {
  CheckIcon,
  ClockIcon,
  CopyIcon,
  DatabaseIcon,
  EyeIcon,
  EyeOffIcon,
  HistoryIcon,
  KeyRoundIcon,
  LockIcon,
  ShieldAlertIcon,
  Undo2Icon,
  XIcon,
} from '@lucide/vue'
import { useMediaQuery } from '@vueuse/core'
import { computed, nextTick, onMounted, reactive, ref } from 'vue'
import { toast } from 'vue-sonner'

import { api, errorText } from '@/api'
import ConfirmButton from '@/components/ConfirmButton.vue'
import DialogShell from '@/components/DialogShell.vue'
import ListSkeleton from '@/components/ListSkeleton.vue'
import SectionHeading from '@/components/SectionHeading.vue'
import SourceAvatar from '@/components/SourceAvatar.vue'
import StatusBadge from '@/components/StatusBadge.vue'
import { Button } from '@/components/ui/button'
import { Card, CardContent, CardHeader, CardTitle } from '@/components/ui/card'
import { Tabs, TabsList, TabsTrigger } from '@/components/ui/tabs'
import { copyText, expiryState, fmtAgo, fmtTime, secondaryKey } from '@/format'
import { type Tone, toneDot, toneText } from '@/lib/tone'
import { type Identity, type Version, versionStatus } from '@/types'

// 身份的历史版本与审核弹窗，作为来源详情的弹窗打开，地址带 ?identity=<ID> 可直接定位。
// 上方展示各字段当前值，下方历史值仅列出当前值以外的版本（已替换、待审核、已驳回）。
// sourceEnabled 由所属来源详情传入，停用时头像灰显。
const props = defineProps<{ id: string; sourceEnabled?: boolean }>()
const emit = defineEmits<{ close: []; changed: [] }>()

const identity = ref<Identity | null>(null)
const versions = ref<Version[]>([])
const field = ref('')
const more = ref(false)
const revealed = reactive<Record<number, string>>({})
const shownIds = reactive<Record<number, boolean>>({})
const revealingId = ref(0)
const inflightReveal = new Map<number, Promise<string>>()
const busy = ref(false)
const wide = useMediaQuery('(min-width: 640px)')

const fieldName = (key: string) => identity.value?.fields?.find((f) => f.key === key)?.name || key
const history = computed(() => versions.value.filter((v) => !v.current))
const pendingTotal = computed(() =>
  (identity.value?.fields ?? []).reduce((n, f) => n + f.pending, 0),
)

async function loadIdentity() {
  identity.value = (await api.get<Identity>(`/identities/${props.id}`)).data
}

const pageSize = 100

async function loadVersions(append = false) {
  const params: Record<string, string | number> = {}
  if (field.value) params.field = field.value
  if (append && versions.value.length) params.before = versions.value[versions.value.length - 1].id
  const page = (await api.get<Version[]>(`/identities/${props.id}/versions`, { params })).data
  versions.value = append ? [...versions.value, ...page] : page
  more.value = page.length === pageSize
}

async function refresh() {
  try {
    await Promise.all([loadIdentity(), loadVersions()])
  } catch (e) {
    toast.error(errorText(e))
  }
}
onMounted(refresh)

async function pickField(v: string | number) {
  field.value = String(v)
  try {
    await loadVersions()
  } catch (e) {
    toast.error(errorText(e))
  }
}

// 前往审核：切到该字段的历史，滚动到第一条待审核并将焦点移至「通过」按钮。
const reduceMotion = useMediaQuery('(prefers-reduced-motion: reduce)')
async function goReview(key: string) {
  await pickField(key)
  await nextTick()
  const card = document.querySelector<HTMLElement>('[data-pending-review]')
  if (!card) return
  card.scrollIntoView({ block: 'center', behavior: reduceMotion.value ? 'auto' : 'smooth' })
  card.querySelector<HTMLElement>('[data-approve]')?.focus({ preventScroll: true })
}

// 原值按版本 ID 缓存在 revealed 中，首次查看或复制向后端请求并写入审计，后续切换显示或再次复制复用缓存。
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

async function copyValue(v: Version) {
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

async function act(v: Version, action: 'approve' | 'reject' | 'activate', done: string) {
  busy.value = true
  try {
    await api.post(`/versions/${v.id}/${action}`, {})
    toast.success(done)
    await refresh()
    emit('changed')
  } catch (e) {
    toast.error(errorText(e))
  } finally {
    busy.value = false
  }
}

async function reviewAll(action: 'approve' | 'reject') {
  busy.value = true
  try {
    const { data } = await api.post<{ ok: boolean; reviewed: number }>(
      `/identities/${props.id}/review`,
      { action },
    )
    toast.success(
      action === 'approve'
        ? `已全部通过 ${data.reviewed} 个待审核版本`
        : `已全部驳回 ${data.reviewed} 个待审核版本`,
    )
    await refresh()
    emit('changed')
  } catch (e) {
    toast.error(errorText(e))
  } finally {
    busy.value = false
  }
}

// 过期提示：已过期标红，即将过期标黄（时长见 expiringWithinMs）。
function expiry(v: Version): { text: string; tone: Tone } | null {
  if (!v.expires_at) return null
  const state = expiryState(v.expires_at)
  if (state === 'expired') return { text: `已过期 · ${fmtTime(v.expires_at)}`, tone: 'danger' }
  if (state === 'expiring') return { text: `即将过期 · ${fmtTime(v.expires_at)}`, tone: 'warning' }
  return { text: `到期 ${fmtTime(v.expires_at)}`, tone: 'neutral' }
}

function shown(v: Version) {
  return shownIds[v.id] && revealed[v.id] !== undefined ? revealed[v.id]! : v.value
}
</script>

<template>
  <DialogShell
    :open="true"
    :title="identity?.source_name ?? '历史版本与审核'"
    :icon="DatabaseIcon"
    size="xl"
    @close="emit('close')"
  >
    <template v-if="identity" #icon>
      <SourceAvatar
        :name="identity.source_name"
        :skey="identity.source_key"
        :disabled="sourceEnabled === false"
      />
    </template>
    <template #badges>
      <span v-if="identity?.note" class="text-foreground text-sm font-normal">{{
        identity.note
      }}</span>
      <span v-if="identity" class="text-muted-foreground font-mono text-sm font-normal">{{
        identity.key === 'default' ? '默认' : identity.key
      }}</span>
      <StatusBadge v-if="pendingTotal" tone="warning" :icon="ShieldAlertIcon"
        >{{ pendingTotal }} 个值待审核</StatusBadge
      >
    </template>
    <template #description>
      <template v-if="identity"
        >最近回传 {{ fmtAgo(identity.last_seen_at) }}（{{
          fmtTime(identity.last_seen_at)
        }}）</template
      >
    </template>
    <template v-if="identity">
      <div
        v-if="pendingTotal"
        class="border-warning/30 bg-warning/5 mb-6 flex flex-wrap items-center gap-3 rounded-xl border px-4 py-3"
      >
        <ShieldAlertIcon class="text-warning size-4 shrink-0" />
        <span class="min-w-0 flex-1 text-sm font-medium">
          该身份有 {{ pendingTotal }} 个待审核版本
        </span>
        <div class="flex flex-wrap items-center gap-2">
          <Button size="sm" :disabled="busy" @click="reviewAll('approve')">
            <CheckIcon /> 全部通过
          </Button>
          <ConfirmButton
            title="驳回全部待审核版本？"
            :description="`将驳回该身份下全部 ${pendingTotal} 个待审核版本，当前生效值保持不变。`"
            confirm-text="全部驳回"
            variant="outline"
            size="sm"
            class="text-destructive hover:bg-destructive/10 hover:text-destructive"
            :disabled="busy"
            @confirm="reviewAll('reject')"
          >
            <XIcon /> 全部驳回
          </ConfirmButton>
        </div>
      </div>

      <SectionHeading title="当前值" :icon="KeyRoundIcon" />
      <div class="mb-8 grid gap-3 md:grid-cols-2">
        <Card
          v-for="f in identity.fields"
          :key="f.key"
          size="sm"
          :class="f.current ? '' : 'border border-dashed ring-0'"
        >
          <CardHeader class="flex flex-wrap items-center gap-2">
            <CardTitle>{{ f.name || f.key }}</CardTitle>
            <span
              v-if="secondaryKey(f.name, f.key)"
              class="text-muted-foreground font-mono text-xs"
              >{{ f.key }}</span
            >
            <StatusBadge v-if="f.sensitive" tone="warning" :icon="LockIcon">敏感</StatusBadge>
            <StatusBadge v-if="f.pending" tone="warning" dot class="ml-auto"
              >{{ f.pending }} 个待审核</StatusBadge
            >
          </CardHeader>
          <CardContent class="grid gap-2 text-sm">
            <template v-if="f.current">
              <div class="flex items-center gap-1">
                <code
                  class="bg-muted/70 flex-1 rounded-md border px-2 py-1.5 font-mono text-xs break-all"
                  >{{ shown(f.current) }}</code
                >
                <Button
                  v-if="f.current.masked"
                  variant="ghost"
                  size="icon-sm"
                  :disabled="revealingId === f.current.id"
                  :aria-label="shownIds[f.current.id] ? '隐藏原值' : '显示原值'"
                  @click="toggleReveal(f.current)"
                >
                  <EyeOffIcon v-if="shownIds[f.current.id]" /><EyeIcon v-else />
                </Button>
                <Button
                  variant="ghost"
                  size="icon-sm"
                  :disabled="revealingId === f.current.id"
                  :aria-label="`复制${f.name || f.key}的原值`"
                  title="复制原值"
                  @click="copyValue(f.current)"
                >
                  <CopyIcon />
                </Button>
              </div>
              <div class="text-muted-foreground flex flex-wrap items-center gap-2 text-xs">
                <span class="flex items-center gap-1"
                  ><ClockIcon class="size-3.5" />生效于 {{ fmtTime(f.current.activated_at) }}</span
                >
                <StatusBadge v-if="expiry(f.current)" :tone="expiry(f.current)!.tone">{{
                  expiry(f.current)!.text
                }}</StatusBadge>
              </div>
            </template>
            <span v-else class="text-muted-foreground">暂无生效值</span>
            <div v-if="f.pending">
              <Button variant="outline" size="sm" @click="goReview(f.key)"
                ><ShieldAlertIcon /> 前往审核</Button
              >
            </div>
          </CardContent>
        </Card>
      </div>

      <SectionHeading title="历史值" :icon="HistoryIcon">
        <template #actions>
          <Tabs :model-value="field" @update:model-value="pickField">
            <TabsList class="no-scrollbar max-w-full justify-start scroll-px-0.75 overflow-x-auto">
              <TabsTrigger value="">全部字段</TabsTrigger>
              <TabsTrigger v-for="f in identity.fields" :key="f.key" :value="f.key">{{
                f.name || f.key
              }}</TabsTrigger>
            </TabsList>
          </Tabs>
        </template>
      </SectionHeading>

      <ol class="relative ml-1.5 grid gap-3 border-l-2 pl-6">
        <li
          v-for="v in history"
          :key="v.id"
          class="relative scroll-mt-4"
          :data-pending-review="v.status === 'pending_review' ? '' : undefined"
        >
          <span
            class="ring-background absolute top-4 -left-[1.95rem] size-3 rounded-full ring-4"
            :class="toneDot[versionStatus[v.status]?.tone ?? 'neutral']"
          />
          <Card size="sm">
            <CardContent class="grid gap-2 text-sm">
              <div class="flex flex-wrap items-center gap-2">
                <span class="font-medium">{{ fieldName(v.field) }}</span>
                <StatusBadge :tone="versionStatus[v.status]?.tone ?? 'neutral'" dot>{{
                  versionStatus[v.status]?.label ?? v.status
                }}</StatusBadge>
                <span class="text-muted-foreground ml-auto text-xs" :title="fmtTime(v.created_at)">
                  {{ fmtAgo(v.created_at) }} · 回传 {{ v.seen_count }} 次
                </span>
              </div>
              <div class="flex items-center gap-1">
                <code
                  class="bg-muted/70 flex-1 rounded-md border px-2 py-1.5 font-mono text-xs break-all"
                  >{{ shown(v) }}</code
                >
                <Button
                  v-if="v.masked"
                  variant="ghost"
                  size="icon-sm"
                  :disabled="revealingId === v.id"
                  :aria-label="shownIds[v.id] ? '隐藏原值' : '显示原值'"
                  @click="toggleReveal(v)"
                >
                  <EyeOffIcon v-if="shownIds[v.id]" /><EyeIcon v-else />
                </Button>
              </div>
              <p
                v-if="v.reason"
                class="flex items-center gap-1.5 rounded-md border px-2 py-1 text-xs"
                :class="
                  v.status === 'rejected'
                    ? 'border-destructive/25 bg-destructive/5 text-destructive'
                    : 'border-warning/30 bg-warning/5 text-warning'
                "
              >
                <ShieldAlertIcon class="size-3.5 shrink-0" />{{ v.reason }}
              </p>
              <div
                class="text-muted-foreground flex flex-wrap items-center gap-x-3 gap-y-1 text-xs"
              >
                <span>最近回传 {{ fmtTime(v.last_seen_at) }}</span>
                <span v-if="v.activated_at">生效于 {{ fmtTime(v.activated_at) }}</span>
                <span v-if="expiry(v)" :class="toneText[expiry(v)!.tone]">{{
                  expiry(v)!.text
                }}</span>
                <div class="ml-auto flex gap-1">
                  <Button
                    variant="ghost"
                    size="xs"
                    :disabled="revealingId === v.id"
                    @click="copyValue(v)"
                    ><CopyIcon /> 复制</Button
                  >
                  <template v-if="v.status === 'pending_review'">
                    <Button
                      size="sm"
                      data-approve
                      :disabled="busy"
                      @click="act(v, 'approve', '已通过')"
                    >
                      <CheckIcon /> 通过
                    </Button>
                    <Button
                      variant="destructive"
                      size="sm"
                      :disabled="busy"
                      @click="act(v, 'reject', '已驳回')"
                    >
                      <XIcon /> 驳回
                    </Button>
                  </template>
                  <ConfirmButton
                    v-else-if="v.status === 'valid'"
                    title="恢复此值？"
                    description="设为当前值，并按推送规则重新推送。"
                    confirm-text="恢复"
                    :danger="false"
                    variant="outline"
                    size="xs"
                    @confirm="act(v, 'activate', '已恢复')"
                  >
                    <Undo2Icon /> 恢复
                  </ConfirmButton>
                </div>
              </div>
            </CardContent>
          </Card>
        </li>
        <li v-if="!history.length" class="text-muted-foreground text-sm">暂无历史值</li>
      </ol>
      <div v-if="more" class="mt-3">
        <Button variant="outline" @click="loadVersions(true)">加载更多</Button>
      </div>
    </template>
    <ListSkeleton v-else :rows="2" class="md:grid-cols-2" item-class="h-32" />
    <!-- 手机上弹窗高度有限，右上角已有关闭按钮，不再占一行底部栏 -->
    <template v-if="wide" #footer>
      <Button variant="outline" @click="emit('close')">关闭</Button>
    </template>
  </DialogShell>
</template>
