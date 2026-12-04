<script setup lang="ts">
import {
  ClockIcon,
  DownloadIcon,
  EllipsisIcon,
  EyeIcon,
  FileCodeIcon,
  GlobeIcon,
  LinkIcon,
  LockIcon,
  LockOpenIcon,
  PlusIcon,
  RefreshCwIcon,
  TriangleAlertIcon,
} from '@lucide/vue'
import { onMounted, ref } from 'vue'
import { RouterLink, useRoute, useRouter } from 'vue-router'
import { toast } from 'vue-sonner'

import { api, errorText } from '@/api'
import BrandIcon from '@/components/BrandIcon.vue'
import DialogShell from '@/components/DialogShell.vue'
import SubscriptionEditDialog from '@/components/dialogs/SubscriptionEditDialog.vue'
import EmptyState from '@/components/EmptyState.vue'
import IconTile from '@/components/IconTile.vue'
import ListRow from '@/components/ListRow.vue'
import ListSkeleton from '@/components/ListSkeleton.vue'
import PageHeader from '@/components/PageHeader.vue'
import RowActions from '@/components/RowActions.vue'
import StatusBadge from '@/components/StatusBadge.vue'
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
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from '@/components/ui/dropdown-menu'
import { copyText, fmtAgo, fmtTime } from '@/format'
import { icons } from '@/lib/icons'
import type { Tone } from '@/lib/tone'
import { useOverview } from '@/stores/overview'
import type { Endpoint, SourceSummary, Subscription } from '@/types'

import SubscriptionInstallDialog from './SubscriptionInstallDialog.vue'

const overview = useOverview()
const list = ref<Subscription[] | null>(null)
const endpoints = ref<Endpoint[]>([])
const sources = ref<SourceSummary[]>([])
const editingSub = ref<Subscription | null>(null)
const showForm = ref(false)
const installFor = ref<Subscription | null>(null)

const endpointURL = (id: number | null) => endpoints.value.find((e) => e.id === id)?.base_url ?? ''
const isHTTP = (id: number | null) => /^http:\/\//i.test(endpointURL(id))
const endpointName = (id: number | null) => endpoints.value.find((e) => e.id === id)?.name ?? '—'
const sourceName = (k: string) => sources.value.find((s) => s.key === k)?.name ?? k

async function load() {
  try {
    const [s, e, src] = await Promise.all([
      api.get<Subscription[]>('/subscriptions'),
      api.get<Endpoint[]>('/endpoints'),
      api.get<SourceSummary[]>('/sources'),
    ])
    list.value = s.data
    endpoints.value = e.data
    sources.value = src.data
  } catch (e) {
    toast.error(errorText(e))
  }
}
// 从总览的收件箱带 ?install=<订阅 ID> 进来时，直接打开那个订阅的安装引导；
// 从订阅详情带 ?edit=<订阅 ID> 进来时，直接打开它的编辑表单。打开后把参数从地址里去掉，刷新不会重复打开。
const route = useRoute()
const router = useRouter()
onMounted(async () => {
  await load()
  const pick = (key: 'install' | 'edit') => {
    const id = Number(route.query[key])
    return id ? list.value?.find((s) => s.id === id) : undefined
  }
  const install = pick('install')
  const edit = pick('edit')
  if (install) installFor.value = install
  else if (edit) openEdit(edit)
  if (route.query.install || route.query.edit)
    void router.replace({ query: { ...route.query, install: undefined, edit: undefined } })
})

function openCreate() {
  editingSub.value = null
  showForm.value = true
}

function openEdit(s: Subscription) {
  editingSub.value = s
  showForm.value = true
}

// 新建的订阅保存后直接打开安装引导。
async function onFormSaved(sub: Subscription, created: boolean) {
  if (created) installFor.value = sub
  await Promise.all([load(), overview.load()])
}

async function remove(s: Subscription) {
  try {
    await api.delete(`/subscriptions/${s.id}`)
    toast.success('已删除')
    await Promise.all([load(), overview.load()])
  } catch (e) {
    toast.error(errorText(e))
  }
}

const sealed = (s: Subscription) => s.transport.mode === 'sealed'
const awaitingKey = (s: Subscription) =>
  sealed(s) && !!s.file_fetched_at && !s.transport.verified_at

function primaryStatus(s: Subscription): { label: string; tone: Tone } {
  if (awaitingKey(s)) return { label: '待填写密钥', tone: 'warning' }
  if (s.status === 'connected') return { label: '已连通', tone: 'success' }
  return { label: '未连通', tone: s.status === 'installed' ? 'info' : 'neutral' }
}

// 安装引导里刷新到的状态同步回列表。
function onInstallUpdated(s: Subscription) {
  const i = list.value?.findIndex((x) => x.id === s.id) ?? -1
  if (list.value && i >= 0) list.value[i] = s
}
function closeInstall() {
  installFor.value = null
  void overview.load()
}

async function copy(text: string, label: string) {
  try {
    await copyText(text)
    toast.success(`已复制${label}`)
  } catch (e) {
    toast.error(errorText(e))
  }
}

// ---- 预览订阅文件 ----
const preview = ref<{
  name: string
  file_name: string
  content: string
  hostnames: string[]
} | null>(null)
async function openPreview(s: Subscription) {
  try {
    const r = (
      await api.get<{ file_name: string; content: string; hostnames: string[] }>(
        `/subscriptions/${s.id}/preview`,
      )
    ).data
    preview.value = { name: s.name, ...r }
  } catch (e) {
    toast.error(errorText(e))
  }
}

// ---- 更换令牌、密钥：从“更多”菜单里发起，先确认 ----
const confirm = ref<{ title: string; description: string; action: string; run: () => void } | null>(
  null,
)

function askRotate(s: Subscription) {
  confirm.value = {
    title: '更换令牌？',
    description: '原链接将立即失效，需在客户端中重新安装订阅。',
    action: '更换令牌',
    run: () => void rotate(s),
  }
}
async function rotate(s: Subscription) {
  try {
    const v = (await api.post<Subscription>(`/subscriptions/${s.id}/rotate`, {})).data
    toast.success('令牌已更换，请在客户端中重新安装订阅')
    await load()
    installFor.value = v
  } catch (e) {
    toast.error(errorText(e))
  }
}

function askRotateKey(s: Subscription) {
  confirm.value = {
    title: '更换传输密钥？',
    description: '原密钥将立即失效，需在客户端的模块参数中填入新密钥，模块无需重新安装。',
    action: '更换密钥',
    run: () => void rotateKey(s),
  }
}
async function rotateKey(s: Subscription) {
  try {
    const v = (await api.post<Subscription>(`/subscriptions/${s.id}/transport-key/rotate`, {})).data
    toast.success('传输密钥已更换，请在客户端中填入新密钥')
    await load()
    installFor.value = v
  } catch (e) {
    toast.error(errorText(e))
  }
}
</script>

<template>
  <PageHeader>
    <template #actions>
      <Button @click="openCreate"><PlusIcon /> 新建订阅</Button>
    </template>
  </PageHeader>

  <ListSkeleton v-if="!list" :rows="3" />
  <EmptyState
    v-else-if="!list.length && !endpoints.length"
    :icon="GlobeIcon"
    title="暂无访问地址"
    description="订阅需指定访问地址，设备通过该地址拉取读取规则、回传登录态。"
  >
    <Button as-child
      ><RouterLink to="/settings"><PlusIcon /> 添加访问地址</RouterLink></Button
    >
  </EmptyState>
  <EmptyState
    v-else-if="!list.length"
    :icon="icons.subscription"
    title="暂无订阅"
    description="每台设备上的每个代理客户端需单独安装订阅，安装后开始回传登录态。"
  >
    <Button @click="openCreate"><PlusIcon /> 新建订阅</Button>
  </EmptyState>

  <div class="grid gap-3">
    <ListRow v-for="s in list" :key="s.id">
      <template #icon><BrandIcon :brand="s.client" /></template>
      <template #title
        ><router-link
          :to="`/subscriptions/${s.id}`"
          data-row-link
          class="outline-none after:absolute after:inset-0 after:rounded-xl"
          >{{ s.name }}</router-link
        ></template
      >
      <template #badges>
        <StatusBadge :tone="primaryStatus(s).tone" dot>{{ primaryStatus(s).label }}</StatusBadge>
        <StatusBadge v-if="s.outdated" tone="warning" :icon="RefreshCwIcon">待更新</StatusBadge>
        <StatusBadge v-if="sealed(s) && s.transport.verified_at" tone="success" :icon="LockIcon"
          >加密传输</StatusBadge
        >
        <StatusBadge v-else-if="sealed(s) && !awaitingKey(s)" tone="neutral" :icon="LockIcon"
          >加密传输</StatusBadge
        >
        <StatusBadge
          v-else-if="!sealed(s) && isHTTP(s.endpoint_id)"
          tone="warning"
          :icon="LockOpenIcon"
          >明文传输</StatusBadge
        >
      </template>
      <template #description>
        <span class="flex items-center gap-1"
          ><GlobeIcon class="size-3.5" />{{ endpointName(s.endpoint_id)
          }}<template v-if="s.fallback_id">
            / 备用 {{ endpointName(s.fallback_id) }}</template
          ></span
        >
        <span class="flex items-center gap-1"
          ><component :is="icons.source" class="size-3.5" />{{
            s.all_sources ? '全部来源' : s.source_keys.map(sourceName).join('、')
          }}</span
        >
        <span v-if="s.last_seen_at" class="flex items-center gap-1" :title="fmtTime(s.last_seen_at)"
          ><ClockIcon class="size-3.5" />最近连接 {{ fmtAgo(s.last_seen_at) }}</span
        >
      </template>
      <template #actions>
        <RowActions
          :name="s.name"
          delete-title="删除订阅？"
          delete-description="令牌将立即失效，已安装的客户端将无法回传登录态。"
          @edit="openEdit(s)"
          @remove="remove(s)"
        >
          <Button
            :variant="
              s.outdated || awaitingKey(s) || s.status !== 'connected' ? 'default' : 'outline'
            "
            size="sm"
            @click="installFor = s"
          >
            <DownloadIcon />
            {{ s.outdated ? '更新订阅' : awaitingKey(s) ? '填写密钥' : '安装订阅' }}
          </Button>
          <DropdownMenu :modal="false">
            <DropdownMenuTrigger as-child>
              <Button variant="ghost" size="icon-sm" aria-label="更多" title="更多"
                ><EllipsisIcon
              /></Button>
            </DropdownMenuTrigger>
            <DropdownMenuContent align="end" class="w-44">
              <DropdownMenuItem @click="copy(s.links.subscription_url, '订阅链接')"
                ><LinkIcon /> 复制订阅链接</DropdownMenuItem
              >
              <DropdownMenuItem @click="copy(s.links.script_url, '脚本链接')"
                ><FileCodeIcon /> 复制脚本链接</DropdownMenuItem
              >
              <DropdownMenuItem @click="openPreview(s)"><EyeIcon /> 预览订阅文件</DropdownMenuItem>
              <DropdownMenuSeparator />
              <DropdownMenuItem @click="askRotate(s)"
                ><component :is="icons.rotateToken" /> 更换令牌</DropdownMenuItem
              >
              <DropdownMenuItem v-if="sealed(s)" @click="askRotateKey(s)"
                ><LockIcon /> 更换密钥</DropdownMenuItem
              >
            </DropdownMenuContent>
          </DropdownMenu>
        </RowActions>
      </template>
    </ListRow>
  </div>

  <SubscriptionInstallDialog
    :subscription="installFor"
    :sources="sources"
    @close="closeInstall"
    @updated="onInstallUpdated"
  />

  <DialogShell
    :open="!!preview"
    :title="`预览：${preview?.name ?? ''}`"
    :description="preview?.file_name"
    :icon="FileCodeIcon"
    size="lg"
    @close="preview = null"
  >
    <div v-if="preview" class="grid gap-3">
      <div class="grid gap-1.5">
        <span class="text-muted-foreground text-xs">MITM 域名</span>
        <div class="flex flex-wrap gap-1.5">
          <code
            v-for="h in preview.hostnames"
            :key="h"
            class="bg-muted rounded px-1.5 py-0.5 font-mono text-xs"
            >{{ h }}</code
          >
          <span v-if="!preview.hostnames.length" class="text-muted-foreground text-sm">无</span>
        </div>
      </div>
      <!-- 长行（脚本规则、hostname 列表）自动折行，不靠横向滚动，macOS 默认隐藏滚动条时也看得全 -->
      <pre
        class="bg-muted/50 max-h-[50vh] overflow-y-auto rounded-lg border p-3 font-mono text-xs leading-relaxed break-all whitespace-pre-wrap"
        >{{ preview.content }}</pre>
    </div>
    <template #footer>
      <Button variant="outline" @click="preview = null">关闭</Button>
    </template>
  </DialogShell>

  <AlertDialog :open="!!confirm" @update:open="(v: boolean) => !v && (confirm = null)">
    <AlertDialogContent class="sm:max-w-md">
      <AlertDialogHeader class="flex flex-row items-start gap-3 text-left">
        <IconTile :icon="TriangleAlertIcon" tone="warning" />
        <div class="grid gap-1">
          <AlertDialogTitle>{{ confirm?.title }}</AlertDialogTitle>
          <AlertDialogDescription>{{ confirm?.description }}</AlertDialogDescription>
        </div>
      </AlertDialogHeader>
      <AlertDialogFooter>
        <AlertDialogCancel>取消</AlertDialogCancel>
        <AlertDialogAction @click="confirm?.run()">{{ confirm?.action }}</AlertDialogAction>
      </AlertDialogFooter>
    </AlertDialogContent>
  </AlertDialog>

  <SubscriptionEditDialog
    v-model:open="showForm"
    :subscription="editingSub"
    :endpoints="endpoints"
    :sources="sources"
    @saved="onFormSaved"
  />
</template>
