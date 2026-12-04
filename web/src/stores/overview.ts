import { defineStore } from 'pinia'
import { computed, ref } from 'vue'

import type { Flow, Overview } from '../types'
import { useFlow } from './flow'
import { useInbox } from './inbox'

// 总览状态：与 /flow 统一快照共用数据，不再重复请求 /overview；并结合收件箱忽略状态计算一致的计数。
export const useOverview = defineStore('overview', () => {
  const data = ref<Overview | null>(null)
  const inbox = useInbox()

  function syncFromFlow(flow: Flow) {
    data.value = {
      window_days: flow.window_days,
      attention: flow.attention,
      counts: flow.counts,
      sources: flow.sources,
      items: flow.items,
    }
  }

  // quiet 为 false 时把错误交给调用方提示；静默刷新失败不打扰。
  function load(quiet = true): Promise<void> {
    const p = useFlow().load()
    return quiet ? p.catch(() => {}) : p
  }

  const visibleItems = computed(() => (data.value ? inbox.visibleItems(data.value.items) : []))

  // 顶栏状态胶囊与收件箱共用口径：只统计未被忽略的待处理项与提醒项。
  const summary = computed(() => {
    if (!data.value) return null
    let action = 0
    let notice = 0
    for (const it of visibleItems.value) {
      if (it.severity === 'action') action++
      else notice++
    }
    return { action, notice }
  })

  return { data, load, syncFromFlow, visibleItems, summary }
})
