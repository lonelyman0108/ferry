import { defineStore } from 'pinia'
import { computed, ref } from 'vue'

import type { AttentionItem } from '@/types'

const STORAGE_KEY = 'ferry.inbox.dismissed'
const MAX_DISMISSED = 200

// 条目的稳定唯一标识，用于在本地持久化“忽略”状态。
export function inboxItemKey(item: AttentionItem): string {
  if (item.kind === 'repo_update') {
    return `${item.kind}:${item.source_id ?? 0}:${item.latest_version ?? 0}`
  }
  return `${item.kind}:${item.version_id ?? item.push_id ?? item.subscription_id ?? item.source_id ?? 0}:${item.identity_id ?? 0}`
}

function readStored(): string[] {
  try {
    const raw = JSON.parse(localStorage.getItem(STORAGE_KEY) ?? '[]')
    if (!Array.isArray(raw)) return []
    return raw.filter((x): x is string => typeof x === 'string')
  } catch {
    return []
  }
}

function writeStored(keys: string[]) {
  try {
    localStorage.setItem(STORAGE_KEY, JSON.stringify(keys.slice(-MAX_DISMISSED)))
  } catch {
    // 本地存储不可用时仅在当前会话生效
  }
}

// 收件箱的忽略状态仓库：总览收件箱、顶栏状态胶囊与侧栏角标共用，确保计数一致。
export const useInbox = defineStore('inbox', () => {
  const dismissed = ref<string[]>(readStored())
  const dismissedSet = computed(() => new Set(dismissed.value))
  const openNonce = ref(0)

  if (typeof window !== 'undefined') {
    window.addEventListener('storage', (ev) => {
      if (ev.key === STORAGE_KEY) dismissed.value = readStored()
    })
  }

  function keyOf(item: AttentionItem): string {
    return inboxItemKey(item)
  }

  function isDismissed(item: AttentionItem): boolean {
    return dismissedSet.value.has(keyOf(item))
  }

  function dismiss(item: AttentionItem): void {
    const k = keyOf(item)
    if (dismissedSet.value.has(k)) return
    const next = [...dismissed.value, k].slice(-MAX_DISMISSED)
    dismissed.value = next
    writeStored(next)
  }

  function restore(item: AttentionItem): void {
    const k = keyOf(item)
    if (!dismissedSet.value.has(k)) return
    const next = dismissed.value.filter((x) => x !== k)
    dismissed.value = next
    writeStored(next)
  }

  function restoreAll(): void {
    if (!dismissed.value.length) return
    dismissed.value = []
    writeStored([])
  }

  function visibleItems(items: AttentionItem[]): AttentionItem[] {
    return items.filter((it) => !isDismissed(it))
  }

  function dismissedItems(items: AttentionItem[]): AttentionItem[] {
    return items.filter((it) => isDismissed(it))
  }

  function requestOpen(): void {
    openNonce.value++
  }

  return {
    dismissed,
    openNonce,
    keyOf,
    isDismissed,
    dismiss,
    restore,
    restoreAll,
    visibleItems,
    dismissedItems,
    requestOpen,
  }
})
