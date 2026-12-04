<script setup lang="ts">
import { ArrowRightIcon, CheckIcon, GitCompareArrowsIcon, RefreshCwIcon, XIcon } from '@lucide/vue'
import { computed, getCurrentInstance, ref } from 'vue'
import { RouterLink, useRoute } from 'vue-router'

import StatusBadge from '@/components/StatusBadge.vue'
import { Button } from '@/components/ui/button'
import { fmtAgo, fmtUntil } from '@/format'
import { icons } from '@/lib/icons'
import { useFlow } from '@/stores/flow'
import type { AttentionItem } from '@/types'

import { clientName, itemLabels, useInboxActions } from './inbox'

// 收件箱里的一条，带就地操作。处理成功后发 done，由外面刷新数据；「忽略」发 dismiss。
// 对象名（订阅、来源、目的地）链到各自的聚焦页；已经在那一页时（详情顶部的待处理事项）只显示文字。
// 调用方绑定了 install / diff 时就地打开弹窗，未绑定时回退为路由跳转。
const props = defineProps<{ item: AttentionItem }>()
const emit = defineEmits<{
  done: []
  dismiss: []
  install: [subscriptionId: number]
  diff: [sourceId: number, repoId: number, key: string]
}>()

const instance = getCurrentInstance()
const flow = useFlow()
const actions = useInboxActions()
const busy = ref(false)
const meta = computed(() => itemLabels[props.item.kind])

const canDismiss = computed(() => Boolean(instance?.vnode.props?.onDismiss))

async function run(fn: () => Promise<boolean>) {
  busy.value = true
  try {
    if (await fn()) emit('done')
  } finally {
    busy.value = false
  }
}

function handleInstall() {
  const subId = props.item.subscription_id
  if (!subId) return
  if (instance?.vnode.props?.onInstall) {
    emit('install', subId)
  } else {
    void actions.openInstall(props.item)
  }
}

function handleDiff() {
  const sourceId = props.item.source_id
  const repoId = props.item.repo_id
  const key = flow.data?.sources.find((s) => s.id === sourceId)?.key ?? ''
  if (sourceId && repoId && instance?.vnode.props?.onDiff) {
    emit('diff', sourceId, repoId, key)
  } else {
    void actions.openHub()
  }
}

const route = useRoute()
const linkTo = (path: string) => (route.path === path ? undefined : path)

const who = computed(() => {
  const it = props.item
  if (it.subscription_id)
    return {
      text: `${it.subscription_name} · ${clientName(it.client)}`,
      to: linkTo(`/subscriptions/${it.subscription_id}`),
    }
  return {
    text: it.source_name ?? '',
    to: it.source_id ? linkTo(`/sources/${it.source_id}`) : undefined,
  }
})
const destTo = computed(() =>
  props.item.destination_id ? linkTo(`/destinations/${props.item.destination_id}`) : undefined,
)
const identity = computed(() =>
  props.item.identity_key && props.item.identity_key !== 'default' ? props.item.identity_key : '',
)
const showTriggerHint = computed(
  () =>
    props.item.kind === 'expiring' ||
    props.item.kind === 'expired' ||
    props.item.kind === 'invalid',
)
const triggerHint = computed(
  () =>
    props.item.source_description?.trim() ||
    `在设备上打开${props.item.source_name || '目标'}相关应用，新的登录态将自动回传`,
)
</script>

<template>
  <div class="grid gap-1.5">
    <div class="flex flex-wrap items-center gap-x-2 gap-y-1">
      <StatusBadge :tone="meta.tone">{{ meta.label }}</StatusBadge>
      <RouterLink
        v-if="who.to"
        :to="who.to"
        class="font-medium underline-offset-2 hover:underline max-md:inline-flex max-md:min-h-11 max-md:items-center"
        >{{ who.text }}</RouterLink
      >
      <span v-else class="font-medium">{{ who.text }}</span>
      <template v-if="item.destination_name">
        <ArrowRightIcon class="text-muted-foreground size-3.5 shrink-0" aria-label="推送至" />
        <RouterLink
          v-if="destTo"
          :to="destTo"
          class="font-medium underline-offset-2 hover:underline max-md:inline-flex max-md:min-h-11 max-md:items-center"
          >{{ item.destination_name }}</RouterLink
        >
        <span v-else class="font-medium">{{ item.destination_name }}</span>
      </template>
    </div>

    <p class="text-muted-foreground text-sm">
      <template v-if="item.kind === 'pending_review'">
        <span class="text-foreground font-mono">{{ item.field }}</span>
        <template v-if="identity"> · {{ identity }}</template>
        · 新值 <span class="text-foreground font-mono break-all">{{ item.value }}</span>
      </template>
      <template v-else-if="item.kind === 'push_failed' || item.kind === 'push_retrying'">
        {{ item.error || '推送失败' }}
        <template v-if="item.attempts"> · 已尝试 {{ item.attempts }} 次</template>
      </template>
      <template v-else-if="item.kind === 'invalid'">
        <template v-if="identity">{{ identity }} · </template>
        {{ item.error || '当前登录态已失效' }}
        <template v-if="item.at"> · {{ fmtAgo(item.at) }}</template>
      </template>
      <template v-else-if="item.kind === 'expiring' || item.kind === 'expired'">
        <span class="text-foreground font-mono">{{ item.field }}</span>
        <template v-if="identity"> · {{ identity }}</template>
        · {{ item.kind === 'expired' ? '已过期' : fmtUntil(item.at) + '过期' }}
      </template>
      <template v-else-if="item.kind === 'rejected'">
        <span class="text-foreground font-mono">{{ item.field }}</span>
        <template v-if="identity"> · {{ identity }}</template>
        · {{ item.error || '校验未通过' }}
        <template v-if="item.at"> · {{ fmtAgo(item.at) }}</template>
      </template>
      <template v-else-if="item.kind === 'awaiting_key'">
        已下载加密订阅文件，需在客户端填入传输密钥以完成连通
      </template>
      <template v-else-if="item.kind === 'outdated'">MITM 域名已变更，需更新订阅</template>
      <template v-else-if="item.kind === 'repo_update'">
        <template v-if="item.repo_name">{{ item.repo_name }} · </template>
        版本 {{ item.current_version }} → {{ item.latest_version }}
      </template>
      <template v-else>创建于 {{ fmtAgo(item.at) }}，未连通</template>
    </p>

    <p v-if="showTriggerHint" class="text-muted-foreground flex items-start gap-1.5 text-sm">
      <component :is="icons.subscription" class="mt-0.5 size-3.5 shrink-0" />
      <span>{{ triggerHint }}</span>
    </p>

    <div class="mt-1 flex flex-wrap gap-2">
      <template v-if="item.kind === 'pending_review'">
        <Button size="sm" :disabled="busy" @click="run(() => actions.review(item, true))"
          ><CheckIcon /> 通过</Button
        >
        <Button
          size="sm"
          variant="outline"
          :disabled="busy"
          @click="run(() => actions.review(item, false))"
          ><XIcon /> 驳回</Button
        >
      </template>
      <template v-else-if="item.kind === 'push_failed' || item.kind === 'push_retrying'">
        <Button size="sm" :disabled="busy" @click="run(() => actions.retry(item))"
          ><RefreshCwIcon :class="busy && 'animate-spin'" /> 立即重试</Button
        >
        <Button v-if="destTo" size="sm" variant="outline" @click="$router.push(destTo)"
          >查看目的地</Button
        >
        <Button
          v-if="item.kind === 'push_retrying' && canDismiss"
          size="sm"
          variant="ghost"
          @click="emit('dismiss')"
          >忽略</Button
        >
      </template>
      <template v-else-if="item.kind === 'invalid'">
        <Button
          v-if="item.identity_id"
          size="sm"
          :disabled="busy"
          @click="run(() => actions.probe(item))"
          ><RefreshCwIcon :class="busy && 'animate-spin'" /> 重新检测</Button
        >
        <Button v-if="who.to" size="sm" variant="outline" @click="$router.push(who.to)"
          >查看来源</Button
        >
      </template>
      <template v-else-if="item.kind === 'outdated'">
        <Button size="sm" variant="outline" @click="handleInstall"
          ><RefreshCwIcon /> 重新安装</Button
        >
        <Button v-if="canDismiss" size="sm" variant="ghost" @click="emit('dismiss')">忽略</Button>
      </template>
      <template v-else-if="item.kind === 'awaiting_key'">
        <Button size="sm" variant="outline" @click="handleInstall">填写密钥</Button>
        <Button v-if="canDismiss" size="sm" variant="ghost" @click="emit('dismiss')">忽略</Button>
      </template>
      <template v-else-if="item.kind === 'never_connected'">
        <Button size="sm" variant="outline" @click="handleInstall">安装引导</Button>
        <Button v-if="canDismiss" size="sm" variant="ghost" @click="emit('dismiss')">忽略</Button>
      </template>
      <template v-else-if="item.kind === 'repo_update'">
        <Button size="sm" variant="outline" @click="handleDiff"
          ><GitCompareArrowsIcon /> 查看差异</Button
        >
        <Button v-if="canDismiss" size="sm" variant="ghost" @click="emit('dismiss')">忽略</Button>
      </template>
      <template v-else-if="item.kind === 'rejected'">
        <Button v-if="who.to" size="sm" variant="outline" @click="$router.push(who.to)"
          >查看来源</Button
        >
        <Button v-if="canDismiss" size="sm" variant="ghost" @click="emit('dismiss')">忽略</Button>
      </template>
      <Button v-else-if="canDismiss" size="sm" variant="outline" @click="emit('dismiss')"
        >忽略</Button
      >
    </div>
  </div>
</template>
