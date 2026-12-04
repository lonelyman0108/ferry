import { defineStore } from 'pinia'
import { ref } from 'vue'

import type { SSEEvent } from '@/types'

import { useFlow } from './flow'

export type LiveStatus = 'idle' | 'connected' | 'reconnecting' | 'offline'

const EVENTS_URL = '/api/v1/events'
const BACKOFF_MS = [1000, 2000, 5000, 15000]
const REFRESH_DEBOUNCE_MS = 150

// 实时事件层：维护单条 SSE 连接，收到服务端事件后合并刷新流向快照，并分发给详情页、弹窗等订阅方。
export const useLive = defineStore('live', () => {
  const status = ref<LiveStatus>('idle')
  const lastEvent = ref<SSEEvent | null>(null)

  const listeners = new Set<(ev: SSEEvent) => void>()
  let active = false
  let es: EventSource | null = null
  let retryCount = 0
  let hadConnected = false
  let reconnectTimer: ReturnType<typeof setTimeout> | undefined
  let refreshTimer: ReturnType<typeof setTimeout> | undefined

  function scheduleFlowRefresh() {
    clearTimeout(refreshTimer)
    refreshTimer = setTimeout(() => {
      refreshTimer = undefined
      void useFlow()
        .load()
        .catch(() => {})
    }, REFRESH_DEBOUNCE_MS)
  }

  function closeStream() {
    clearTimeout(reconnectTimer)
    reconnectTimer = undefined
    if (es) {
      es.close()
      es = null
    }
  }

  function connect(isRetry: boolean) {
    closeStream()
    if (!active) return
    if (typeof EventSource === 'undefined') {
      status.value = 'offline'
      return
    }
    if (typeof navigator !== 'undefined' && navigator.onLine === false) {
      status.value = 'offline'
      return
    }
    if (isRetry) status.value = 'reconnecting'

    const source = new EventSource(EVENTS_URL)
    es = source

    source.onopen = () => {
      if (es !== source) return
      const shouldCatchUp = hadConnected || retryCount > 0
      hadConnected = true
      retryCount = 0
      status.value = 'connected'
      if (shouldCatchUp) scheduleFlowRefresh()
    }

    source.onmessage = (msg) => {
      if (es !== source) return
      let ev: SSEEvent
      try {
        ev = JSON.parse(msg.data) as SSEEvent
      } catch {
        return
      }
      if (!ev || typeof ev.type !== 'string') return
      lastEvent.value = ev
      scheduleFlowRefresh()
      for (const fn of listeners) {
        try {
          fn(ev)
        } catch {
          // 单个订阅回调异常不影响其余订阅方
        }
      }
    }

    source.onerror = () => {
      if (es !== source) return
      source.close()
      es = null
      if (!active) return
      if (retryCount < BACKOFF_MS.length) {
        const delay = BACKOFF_MS[retryCount]!
        retryCount++
        status.value = 'reconnecting'
        reconnectTimer = setTimeout(() => connect(true), delay)
      } else {
        status.value = 'offline'
      }
    }
  }

  function onVisibilityChange() {
    if (!active || document.visibilityState !== 'visible') return
    scheduleFlowRefresh()
    if (status.value === 'offline' || !es || es.readyState === EventSource.CLOSED) {
      reconnect()
    }
  }

  function onOnline() {
    if (!active) return
    if (status.value !== 'connected') reconnect()
  }

  function onOffline() {
    if (!active) return
    closeStream()
    status.value = 'offline'
  }

  function start(): void {
    if (active) return
    active = true
    retryCount = 0
    if (typeof document !== 'undefined') {
      document.addEventListener('visibilitychange', onVisibilityChange)
    }
    if (typeof window !== 'undefined') {
      window.addEventListener('online', onOnline)
      window.addEventListener('offline', onOffline)
    }
    connect(false)
  }

  function stop(): void {
    if (!active) return
    active = false
    retryCount = 0
    hadConnected = false
    clearTimeout(refreshTimer)
    refreshTimer = undefined
    closeStream()
    if (typeof document !== 'undefined') {
      document.removeEventListener('visibilitychange', onVisibilityChange)
    }
    if (typeof window !== 'undefined') {
      window.removeEventListener('online', onOnline)
      window.removeEventListener('offline', onOffline)
    }
    status.value = 'idle'
  }

  function reconnect(): void {
    retryCount = 0
    if (!active) {
      start()
      return
    }
    connect(true)
  }

  function subscribe(fn: (ev: SSEEvent) => void): () => void {
    listeners.add(fn)
    return () => {
      listeners.delete(fn)
    }
  }

  return { status, lastEvent, start, stop, reconnect, subscribe }
})
