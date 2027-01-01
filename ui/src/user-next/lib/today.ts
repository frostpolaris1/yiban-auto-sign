/** 仅派生今天页的展示事实。业务日、窗口截止和执行日期统一按上海时间核对。 */
import type { AccountStatus } from '@/lib/api/account'
import { parseTodayState } from '@/lib/account-display'
import type { SignStatusReport, DiagnosticsReport } from '@/lib/api/me'
import type { TimePref } from '@/lib/api/schedule'
import { businessNowMinutes, formatClock } from '@/lib/format'
import { clockMinutes, todayKey } from '@/features/me/display'

/** 业务钟是否已过签到窗口结束时间。 */
function windowEnded(pref: TimePref | undefined, now: Date): boolean {
  if (!pref?.window) return false
  const end = clockMinutes(pref.window.end)
  if (end === null) return false
  return businessNowMinutes(now) >= end
}

// 只有显式 null 代表无任务。报告日期和执行日期都按上海业务日核对。
export function todayFacts(
  account: { id: string; status: AccountStatus; deleted_at: string | null } | null | undefined,
  now: Date,
  pref: TimePref | undefined,
  status: { data?: SignStatusReport; isPending: boolean; isError: boolean },
  diagnostics: { data?: DiagnosticsReport; isError: boolean },
) {
  const accountId = account?.id
  const closed = windowEnded(pref, now)
  const day = todayKey(now)
  const sameDay = (value: string) => {
    const date = new Date(value)
    return Number.isFinite(date.getTime()) && todayKey(date) === day
  }
  const report = status.data
  const item = report && sameDay(report.updated_at)
    ? report.items.find((row) => row.account_id === accountId)
    : undefined
  const state = status.isPending ? 'loading'
    : !item ? (status.isError ? 'error' : 'unknown')
    : item.state === null ? 'empty'
    : item.run_at && !sameDay(item.run_at) ? 'unknown'
    : parseTodayState(item.state) ?? 'unknown'
  const stale = !!item && (status.isError || item.stale)
  const detail = diagnostics.data
  const matched = !diagnostics.isError && detail && sameDay(detail.updated_at)
    ? detail.items.find((row) => row.account_id === accountId && row.state === state &&
        row.run_at === item?.run_at && row.account_status === account?.status && item?.account_status === account?.status)
    : undefined
  // 终态也会过期。匹配的未确认结果仍可提示核对，但过期建议不能恢复写操作。
  const diagnostic = stale ? undefined : matched
  const terminal = state === 'failed' || state === 'skipped'
  const unconfirmed = terminal && matched?.result === 'submit_unconfirmed'
  const needsCheck = terminal && (!matched || unconfirmed)
  const label = {
    loading: '加载中', error: '状态暂不可用', unknown: '暂无法确认', empty: '今日暂无任务',
    pending: '待执行', running: '签到中', skipped: needsCheck ? '签到结果待核对' : '今日未执行',
    failed: needsCheck ? '签到结果待核对' : '今日未签到', success: '今日已签到',
  }[state]
  const active = account?.status === 'active' && account.deleted_at === null
  // 服务端也为首次排队提供未来的 run_at。已有尝试且重新入队才称为重试。
  const requeued = state === 'pending' && (diagnostic?.attempts ?? 0) > 0
  // 到点后服务端会清空 next_retry_at，保留已到期的排队时刻供核对。
  const runAt = item?.run_at
  const plan = state === 'failed' ? diagnostic?.next_retry_at
    : requeued && runAt && (diagnostic?.next_retry_at === runAt ||
        (!diagnostic?.next_retry_at && Date.parse(runAt) <= now.getTime())) ? runAt : null
  const retryAt = active && !needsCheck && !closed && plan &&
    diagnostic?.suggestion !== 're_arm' && diagnostic?.suggestion !== 'contact_admin' &&
    sameDay(plan) && !windowEnded(pref, new Date(plan)) ? plan : null
  const futureRetry = retryAt && Date.parse(retryAt) > now.getTime() ? formatClock(retryAt) : null
  const next = state === 'failed' && closed ? '已截止'
    : stale ? '排期待确认'
    : state === 'running' ? '执行中'
    : futureRetry ? futureRetry + ' 计划重试'
    : state === 'pending' && !retryAt ? '已排队' : '排期待确认'
  return {
    state, label, stale, diagnostic, needsCheck, unconfirmed, next, retryAt, futureRetry, closed,
    reportedStatus: status.isError ? undefined : item?.account_status,
    runAt: state === 'unknown' || state === 'empty' ? null : item?.run_at ?? null,
  }
}
