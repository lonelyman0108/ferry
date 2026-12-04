<script setup lang="ts">
import { RefreshCwIcon } from '@lucide/vue'
import { computed } from 'vue'

import { useInbox } from '@/stores/inbox'
import { useLive } from '@/stores/live'
import { useOverview } from '@/stores/overview'

// 顶栏的一句话状态：实时连接断开时提示重连，正常时显示与收件箱同步的待处理计数，点击前往总览并展开待处理。
const overview = useOverview()
const inbox = useInbox()
const live = useLive()
const s = computed(() => overview.summary)
</script>

<template>
  <button
    v-if="live.status === 'offline'"
    type="button"
    class="bg-card hover:bg-accent border-destructive/40 text-destructive inline-flex h-11 min-w-0 items-center gap-2 rounded-md border px-3 text-sm transition-colors md:h-8"
    title="点击重新建立实时连接"
    @click="live.reconnect()"
  >
    <span class="bg-destructive size-2 shrink-0 rounded-full" aria-hidden="true" />
    <span class="truncate font-medium">实时连接已断开</span>
    <RefreshCwIcon class="size-3.5 shrink-0" aria-hidden="true" />
  </button>
  <router-link
    v-else-if="s"
    :to="{ path: '/', query: { inbox: 'open' } }"
    class="bg-card hover:bg-accent inline-flex h-11 min-w-0 items-center gap-2 rounded-md border px-3 text-sm transition-colors md:h-8"
    @click="inbox.requestOpen()"
  >
    <span class="relative flex size-2 shrink-0" aria-hidden="true">
      <span
        v-if="!s.action && live.status === 'connected'"
        class="bg-success absolute inline-flex h-full w-full animate-ping rounded-full opacity-45 motion-reduce:animate-none"
      />
      <span
        class="relative inline-flex size-2 rounded-full"
        :class="
          s.action
            ? 'bg-warning'
            : live.status === 'reconnecting'
              ? 'bg-warning animate-pulse motion-reduce:animate-none'
              : 'bg-success'
        "
      />
    </span>
    <span class="truncate font-medium">{{ s.action ? `${s.action} 项待处理` : '运行正常' }}</span>
    <span v-if="s.notice" class="text-muted-foreground hidden truncate lg:inline"
      >另有 {{ s.notice }} 条提醒</span
    >
    <span
      v-if="s.action && live.status === 'connected'"
      class="bg-success size-1.5 shrink-0 rounded-full animate-pulse motion-reduce:animate-none"
      title="实时连接已建立"
      aria-hidden="true"
    />
  </router-link>
</template>
