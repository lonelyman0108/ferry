import { defineStore } from 'pinia'
import { computed, ref } from 'vue'

import { api } from '../api'
import type { Batch, Flow } from '../types'
import { useOverview } from './overview'

// 流向图统一快照：总览画布、收件箱、顶栏状态、侧栏角标与聚焦窄栏共用。同一时刻只发一个请求，失败时保留上一次的结果。
export const useFlow = defineStore('flow', () => {
  const data = ref<Flow | null>(null)
  const collectingIds = ref<number[]>([])
  const collectingSourceIds = computed(() => new Set(collectingIds.value))
  let pending: Promise<void> | null = null
  let batchReqSeq = 0

  function syncCollecting(count: number) {
    const seq = ++batchReqSeq
    if (!count) {
      collectingIds.value = []
      return
    }
    void api
      .get<Batch[]>('/batches')
      .then((res) => {
        if (seq !== batchReqSeq) return
        collectingIds.value = [...new Set(res.data.map((b) => b.source_id))]
      })
      .catch(() => {})
  }

  function load(): Promise<void> {
    if (!pending) {
      pending = api
        .get<Flow>('/flow')
        .then((r) => {
          data.value = r.data
          useOverview().syncFromFlow(r.data)
          syncCollecting(r.data.attention?.collecting ?? 0)
        })
        .finally(() => {
          pending = null
        })
    }
    return pending
  }

  return { data, collectingSourceIds, load }
})
