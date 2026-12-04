<script setup lang="ts">
import { ChevronDownIcon, CircleCheckIcon, InboxIcon, RotateCcwIcon } from '@lucide/vue'
import { useMediaQuery } from '@vueuse/core'
import { computed, getCurrentInstance, ref, watch } from 'vue'
import { useRouter } from 'vue-router'

import StatusBadge from '@/components/StatusBadge.vue'
import { useInbox } from '@/stores/inbox'
import type { AttentionItem } from '@/types'

import { clientName, itemKey, itemLabels } from './inbox'
import InboxItem from './InboxItem.vue'

// 总览的收件箱：分“待处理”“提醒”两组，每条就地处理。可以折叠成一行。
// 窄于 1280 时收件箱排在流向图上面，“提醒”组默认收起，免得把图挤出首屏；宽屏上收件箱限高、内部滚动，默认展开。
const props = defineProps<{ items: AttentionItem[] }>()
const emit = defineEmits<{
  changed: []
  install: [subscriptionId: number]
  diff: [sourceId: number, repoId: number, key: string]
}>()
const open = defineModel<boolean>('open', { default: true })

const instance = getCurrentInstance()
const router = useRouter()
const inbox = useInbox()

const isWide = useMediaQuery('(min-width: 1280px)')
const noticeOpen = ref(isWide.value)
watch(isWide, (wide) => {
  noticeOpen.value = wide
})

const showDismissed = ref(false)
const visible = computed(() => inbox.visibleItems(props.items))
const dismissedList = computed(() => inbox.dismissedItems(props.items))
const action = computed(() => visible.value.filter((it) => it.severity === 'action'))
const notice = computed(() => visible.value.filter((it) => it.severity === 'notice'))

watch(
  () => dismissedList.value.length,
  (n) => {
    if (!n) showDismissed.value = false
  },
)

function onInstall(subId: number) {
  if (instance?.vnode.props?.onInstall) {
    emit('install', subId)
  } else {
    void router.push({ path: '/subscriptions', query: { install: subId } })
  }
}

function onDiff(sourceId: number, repoId: number, key: string) {
  if (instance?.vnode.props?.onDiff) {
    emit('diff', sourceId, repoId, key)
  } else {
    void router.push('/sources/hub')
  }
}

function dismissedTitle(it: AttentionItem): string {
  if (it.subscription_name) return `${it.subscription_name} · ${clientName(it.client)}`
  return it.source_name || ''
}
</script>

<template>
  <section
    class="bg-card flex max-h-full min-h-0 flex-col overflow-hidden rounded-xl border shadow-lg shadow-black/5 dark:shadow-black/40"
    aria-label="待处理"
  >
    <h2 class="shrink-0">
      <button
        type="button"
        class="hover:bg-accent/50 flex h-12 w-full items-center gap-2.5 px-4 text-left"
        :aria-expanded="open"
        @click="open = !open"
      >
        <InboxIcon class="text-muted-foreground size-4" />
        <span class="font-semibold">待处理</span>
        <span class="text-muted-foreground text-sm">
          {{ action.length ? `${action.length} 项待处理` : '运行正常' }}
          <template v-if="notice.length"> · {{ notice.length }} 条提醒</template>
        </span>
        <ChevronDownIcon
          class="text-muted-foreground ml-auto size-4 transition-transform"
          :class="!open && '-rotate-90'"
        />
      </button>
    </h2>
    <div v-if="open" class="min-h-0 overflow-y-auto border-t">
      <div
        v-if="!visible.length"
        class="text-muted-foreground flex items-start gap-2.5 p-4 text-sm"
      >
        <CircleCheckIcon class="text-success mt-0.5 size-4 shrink-0" />
        暂无待处理事项。
      </div>
      <template
        v-for="group in [
          { label: '待处理', list: action },
          { label: '提醒', list: notice },
        ]"
        :key="group.label"
      >
        <template v-if="group.list.length">
          <h3 v-if="group.label === '提醒'" class="text-muted-foreground text-xs">
            <button
              type="button"
              class="hover:bg-accent/50 flex min-h-11 w-full items-center gap-2 px-4 text-left"
              :class="action.length > 0 && 'border-t'"
              :aria-expanded="noticeOpen"
              @click="noticeOpen = !noticeOpen"
            >
              提醒<span class="tabular-nums">{{ group.list.length }} 条</span>
              <ChevronDownIcon
                class="ml-auto size-4 transition-transform"
                :class="!noticeOpen && '-rotate-90'"
              />
            </button>
          </h3>
          <h3 v-else class="text-muted-foreground px-4 pt-3 pb-1 text-xs">{{ group.label }}</h3>
          <TransitionGroup
            v-if="group.label !== '提醒' || noticeOpen"
            tag="ul"
            leave-active-class="transition duration-200"
            leave-to-class="opacity-0 -translate-x-3"
          >
            <li
              v-for="it in group.list"
              :key="itemKey(it)"
              class="border-b px-4 py-3 last:border-b-0"
            >
              <InboxItem
                :item="it"
                @done="emit('changed')"
                @dismiss="inbox.dismiss(it)"
                @install="onInstall"
                @diff="onDiff"
              />
            </li>
          </TransitionGroup>
        </template>
      </template>

      <div v-if="dismissedList.length" class="border-t">
        <div class="text-muted-foreground flex items-center justify-between px-4 py-2 text-xs">
          <button
            type="button"
            class="hover:text-foreground inline-flex min-h-8 items-center gap-1.5 transition-colors"
            :aria-expanded="showDismissed"
            @click="showDismissed = !showDismissed"
          >
            <span>已忽略 {{ dismissedList.length }} 条</span>
            <ChevronDownIcon
              class="size-3.5 transition-transform"
              :class="!showDismissed && '-rotate-90'"
            />
          </button>
          <button
            type="button"
            class="text-primary hover:underline inline-flex min-h-8 items-center gap-1 font-medium"
            @click="inbox.restoreAll()"
          >
            <RotateCcwIcon class="size-3" /> 恢复
          </button>
        </div>
        <ul v-if="showDismissed" class="bg-muted/30 divide-y border-t">
          <li
            v-for="it in dismissedList"
            :key="itemKey(it)"
            class="flex items-center justify-between gap-2 px-4 py-2 text-xs"
          >
            <div class="flex min-w-0 items-center gap-2">
              <StatusBadge :tone="itemLabels[it.kind].tone">{{
                itemLabels[it.kind].label
              }}</StatusBadge>
              <span class="text-muted-foreground truncate">{{ dismissedTitle(it) }}</span>
            </div>
            <button
              type="button"
              class="text-primary shrink-0 font-medium hover:underline"
              @click="inbox.restore(it)"
            >
              恢复
            </button>
          </li>
        </ul>
      </div>
    </div>
  </section>
</template>
