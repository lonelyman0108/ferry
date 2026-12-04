import { useRouter } from 'vue-router'
import { toast } from 'vue-sonner'

import { api, errorText } from '@/api'
import { inboxItemKey } from '@/stores/inbox'
import {
  type AttentionItem,
  type AttentionKind,
  clients,
  type ProbeResult,
  type PushJob,
} from '@/types'

export { inboxItemKey as itemKey }

// 收件箱条目的标签和颜色，总览浮层和详情顶部共用。
export const itemLabels: Record<
  AttentionKind,
  { label: string; tone: 'danger' | 'warning' | 'info' | 'neutral' }
> = {
  push_failed: { label: '推送失败', tone: 'danger' },
  pending_review: { label: '新值待审核', tone: 'warning' },
  invalid: { label: '有效性检测未通过', tone: 'danger' },
  push_retrying: { label: '等待重试', tone: 'warning' },
  expired: { label: '已过期', tone: 'danger' },
  expiring: { label: '即将过期', tone: 'warning' },
  rejected: { label: '新值被驳回', tone: 'danger' },
  awaiting_key: { label: '待填写密钥', tone: 'warning' },
  outdated: { label: '订阅待更新', tone: 'warning' },
  never_connected: { label: '未连通', tone: 'neutral' },
  repo_update: { label: '仓库有更新', tone: 'info' },
}

export const clientName = (v?: string) => clients.find((c) => c.value === v)?.label ?? v ?? ''

// 收件箱的就地操作。每个操作成功后返回 true，调用方据此刷新数据。
export function useInboxActions() {
  const router = useRouter()

  async function review(it: AttentionItem, approve: boolean) {
    try {
      await api.post(`/versions/${it.version_id}/${approve ? 'approve' : 'reject'}`, {})
      toast.success(approve ? '已通过，新值生效后将自动推送' : '已驳回')
      return true
    } catch (e) {
      toast.error(errorText(e))
      return false
    }
  }

  async function retry(it: AttentionItem) {
    try {
      const { data } = await api.post<PushJob>(`/pushes/${it.push_id}/retry`, {})
      if (data.status === 'success') toast.success(`已推送至 ${it.destination_name}`)
      else toast.error(`推送失败：${data.last_error || '等待自动重试'}`)
      return true
    } catch (e) {
      toast.error(errorText(e))
      return false
    }
  }

  async function probe(it: AttentionItem) {
    if (!it.identity_id) return false
    try {
      const { data } = await api.post<ProbeResult>(`/identities/${it.identity_id}/probe`, {})
      if (data.status === 'valid') toast.success('有效性检测通过')
      else toast.error(`有效性检测未通过：${data.message || '登录态已失效'}`)
      return true
    } catch (e) {
      toast.error(errorText(e))
      return false
    }
  }

  // 一次重试多个失败的推送，返回成功的个数。
  async function retryAll(items: AttentionItem[]) {
    let ok = 0
    for (const it of items) {
      try {
        const { data } = await api.post<PushJob>(`/pushes/${it.push_id}/retry`, {})
        if (data.status === 'success') ok++
      } catch {
        // 单个失败不打断其余的
      }
    }
    if (ok === items.length) toast.success(`${ok} 条推送全部成功`)
    else toast.error(`已重试 ${items.length} 条推送，其中 ${items.length - ok} 条失败`)
    return ok
  }

  const openInstall = (it: AttentionItem) =>
    router.push({ path: '/subscriptions', query: { install: it.subscription_id } })

  const openHub = () => router.push('/sources/hub')

  return { review, retry, probe, retryAll, openInstall, openHub }
}
