/**
 * 把经过业务日、账号和尝试时间校验的结论翻译成今天页的下一步。
 * 口令失效由账号状态给出。诊断 re_arm 只表示等待重排。
 */
import type { AccountStatus } from '@/lib/api/account'
import type { DiagnosticsSuggestion } from '@/lib/api/me'
import type { todayFacts } from './today'

export type RecoveryAction = 'credentials' | 'admin' | 'retry' | 'refresh' | 'records' | 'resume'
export type Recovery = {
  title: string
  body: string
  action: RecoveryAction
  label: string
  badge: string
  tone: 'muted' | 'pending' | 'danger'
  next: string
}

export function recoveryFor(
  account: AccountStatus,
  facts: ReturnType<typeof todayFacts>,
  suggestion: DiagnosticsSuggestion | null,
  submitted: boolean,
  conflict: string | null,
): Recovery | null {
  const { state, closed, futureRetry, next } = facts
  if (account === 'credential_error') {
    return {
      title: '易班口令已失效', body: '更新易班口令后才能继续自动签到。保存时请用本站登录密码确认身份。',
      action: 'credentials', label: '去更新口令', badge: '需更新', tone: 'danger', next: '更新口令',
    }
  }
  if (account === 'paused_admin') {
    return {
      title: '需要管理员恢复', body: '暂停期间不会自动签到。请联系管理员确认原因和恢复时间。',
      action: 'admin', label: '如何联系管理员', badge: '已暂停', tone: 'muted', next: '等待恢复',
    }
  }
  if (account === 'paused_user') {
    return {
      title: '自动签到已暂停', body: '恢复后从下一次签到开始，已完成的记录会保留。',
      action: 'resume', label: '恢复自动签到', badge: '已暂停', tone: 'muted', next: '已暂停',
    }
  }
  if (account !== 'active') return null
  if (state === 'error' || state === 'unknown') {
    return {
      title: state === 'error' ? '暂时没能读取签到结果' : '暂时没有最新结果',
      body: '今天是否签上还不能确定。请稍后重新读取，无需重复提交。',
      action: 'refresh', label: '重新读取', badge: '待确认', tone: 'muted', next: '待确认',
    }
  }
  if (facts.unconfirmed) return {
    title: '提交结果未确认', body: '易班可能已收到签到请求。请先到易班核对，避免重复签到。',
    action: 'refresh', label: '刷新结果', badge: '待核对', tone: 'muted', next: '核对结果',
  }
  if (facts.needsCheck) return {
    title: '还不能确认签到结果', body: '暂时没有匹配的回执。请先查看记录或到易班核对。',
    action: 'records', label: '查看今日记录', badge: '待核对', tone: 'muted', next: '核对结果',
  }
  if (state !== 'failed' && !(state === 'pending' && facts.retryAt)) return null
  if (conflict === 'unconfirmed') return {
    title: '暂时无法确认是否已提交', body: '没有收到提交结果。请先刷新核对，避免重复签到。',
    action: 'refresh', label: '刷新结果', badge: '待核对', tone: 'muted', next: '核对结果',
  }
  if (conflict === 'task_ambiguous') return {
    title: '存在多个签到任务', body: '请联系管理员核对今天的任务，暂时不用再次提交。',
    action: 'admin', label: '如何联系管理员', badge: '需协助', tone: 'danger', next: '联系管理员',
  }
  if (conflict) return {
    title: conflict === 'window_closed' ? '今日签到已截止'
      : conflict === 'sign_running' ? '签到正在进行' : conflict === 'already_signed' ? '已有签到结果，正在核对' : '签到状态已变化',
    body: '无需重复提交。请刷新结果，查看最新回执。',
    action: 'refresh', label: '刷新结果', badge: '待核对', tone: 'muted', next: '核对结果',
  }
  if (submitted) return {
    title: '已提交，等待结果', body: '页面会自动更新。收到新的回执前，无需再次提交。',
    action: 'refresh', label: '刷新结果', badge: '已提交', tone: 'pending', next: '等待结果',
  }
  if (suggestion === 'contact_admin') return {
    title: '需要管理员协助', body: '请把账号尾号和任务时间告诉管理员，方便核查。请勿发送密码或验证码。',
    action: 'admin', label: '如何联系管理员', badge: '需协助', tone: 'danger', next: '联系管理员',
  }
  if (closed || suggestion === 're_arm') return {
    title: closed ? '今日签到已截止' : '等待系统重新安排',
    body: closed ? '今天未签上，已无法再次尝试。可以查看今天的执行记录。' : '本次未签上，暂时无法手动重试。下次安排以系统更新为准。',
    action: 'records', label: '查看今日记录', badge: closed ? '已截止' : '等待安排', tone: 'muted',
    next: closed ? '已截止' : '等待安排',
  }
  if (futureRetry) return {
    title: '已安排自动重试', body: '系统计划在 ' + futureRetry + ' 再试，无需手动操作。稍后回来查看结果即可。',
    action: suggestion === 'retry_now' ? 'retry' : 'refresh',
    label: suggestion === 'retry_now' ? '再试一次' : '刷新结果', badge: '等待重试', tone: 'pending', next,
  }
  if (state === 'pending') return {
    title: '正在等待重试结果', body: '计划时间已到，暂时还没有新的回执。页面会自动更新。',
    action: 'refresh', label: '刷新结果', badge: '等待结果', tone: 'pending', next: '待确认',
  }
  if (suggestion === 'retry_now') return {
    title: '本次签到未成功', body: '可以手动再试一次，提交后请等待回执。',
    action: 'retry', label: '再试一次', badge: '可重试', tone: 'danger', next: facts.retryAt ? next : '可手动重试',
  }
  return {
    title: '本次签到未成功',
    body: facts.retryAt ? '计划时间已过，还没有新的结果。请稍后查看今天的记录。' : '暂时没有新的执行安排，可以查看今天的记录了解详情。',
    action: 'records', label: '查看今日记录', badge: '待确认', tone: 'muted', next,
  }
}
