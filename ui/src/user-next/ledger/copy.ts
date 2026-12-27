/* 由 ui/lab/product/ 同源复制：设计语言以演示稿为准，改样式请改演示稿再同步。
 * 只允许改数据接线与本文件顶部注释，不改标记与类名。 */

import type {
  Account,
  AccountMode,
  AccountStatus,
  AccountToday,
  Day,
  DayStatus,
  DemoState,
  FailureKind,
} from './types'

export const WD = ['日', '一', '二', '三', '四', '五', '六']
export const TIMES = ['06:58', '07:01', '06:57', '07:03', '07:00', '06:59', '07:02']
export const STATUS_LABEL: Record<DayStatus, string> = {
  signed: '已签到',
  missed: '漏签',
  skipped: '无需签到',
  pending: '自动重试',
  future: '待签到',
  none: '无记录',
}

export const HERO: Record<DemoState, {
  tone: 'success' | 'pending' | 'danger'
  label: string
  time: string | null
  timeSub: string | null
  evidence: string
  updated: string
}> = {
  signed: {
    tone: 'success',
    label: '今日已签到',
    time: '07:02',
    timeSub: '北京时间',
    evidence: '1 次自动签到完成，较设定时间晚 17 分钟。',
    updated: '07:02',
  },
  waiting: {
    tone: 'pending',
    label: '等待自动签到',
    time: '07:02',
    timeSub: '预计完成 · 北京时间',
    evidence: '10 分钟后自动签到（当前 06:52）。到点在可签到窗口内执行。',
    updated: '06:52',
  },
  failed: {
    tone: 'danger',
    label: '今日未签到',
    time: null,
    timeSub: null,
    evidence: '',
    updated: '07:32',
  },
}

export type FailureCopy = {
  short: string
  title: string
  body: string
  note: string
  fact: string
  action: string
  updated: string
  next: string
  attempts: Array<{ time: string; text: string; result: string; tone: 'danger' | 'muted' }>
}

export const FAILURES: Record<FailureKind, FailureCopy> = {
  auth: {
    short: '登录过期',
    title: '易班登录过期',
    body: '2 次自动签到因登录过期未成功。重新登录后立即自动重试。',
    note: '剩余 18 分钟截止（当前 07:32，可签到窗口至 07:50）',
    fact: '07:12 第 2 次自动重试失败',
    action: '重新登录',
    updated: '07:32',
    next: '07:50 可签到窗口截止',
    attempts: [
      { time: '07:02', text: '自动签到', result: '登录过期', tone: 'danger' },
      { time: '07:12', text: '自动重试', result: '登录过期', tone: 'danger' },
      { time: '07:32', text: '等待重新登录', result: '07:50 可签到窗口截止', tone: 'muted' },
    ],
  },
  timeout: {
    short: '平台超时',
    title: '签到平台响应超时',
    body: '3 次签到请求均超时。可先手动签到，或等待 07:38 自动重试。',
    note: '剩余 21 分钟截止（当前 07:29，可签到窗口至 07:50）',
    fact: '07:29 第 3 次自动重试超时',
    action: '手动签到',
    updated: '07:29',
    next: '07:38 自动重试',
    attempts: [
      { time: '06:45', text: '第 1 次自动签到', result: '平台响应超时', tone: 'danger' },
      { time: '07:05', text: '第 2 次自动重试', result: '平台响应超时', tone: 'danger' },
      { time: '07:29', text: '第 3 次自动重试', result: '平台响应超时', tone: 'danger' },
    ],
  },
  captcha: {
    short: '人工验证',
    title: '需要人工验证',
    body: '学校平台触发验证码，助手不自动识别。完成验证后立即自动重试。',
    note: '剩余 18 分钟截止（当前 07:32，可签到窗口至 07:50）',
    fact: '07:02 自动签到触发验证码',
    action: '前往验证',
    updated: '07:32',
    next: '验证后立即自动重试',
    attempts: [
      { time: '07:02', text: '自动签到', result: '平台触发验证码', tone: 'danger' },
      { time: '07:32', text: '等待人工验证', result: '07:50 可签到窗口截止', tone: 'muted' },
    ],
  },
  missed: {
    short: '窗口已过',
    title: '今日可签到窗口已截止',
    body: '07:49 末次自动重试未成功，今日记为漏签。明天 06:45 按设定时间继续。',
    note: '07:50 可签到窗口已截止',
    fact: '07:49 末次自动重试未完成',
    action: '查看记录',
    updated: '07:50',
    next: '明天 06:45 自动签到',
    attempts: [
      { time: '06:45', text: '自动签到', result: '平台繁忙', tone: 'danger' },
      { time: '07:20', text: '自动重试', result: '平台繁忙', tone: 'danger' },
      { time: '07:49', text: '末次自动重试', result: '未完成签到', tone: 'danger' },
      { time: '07:50', text: '可签到窗口截止', result: '今日记为漏签', tone: 'muted' },
    ],
  },
}

export const STATUS_META: Record<AccountStatus, { label: string; tone: string; body: string }> = {
  active: { label: '运行中', tone: 'success', body: '自动签到已开启。每日在可签到窗口内按设定时间执行。' },
  credential_error: { label: '登录过期', tone: 'danger', body: '易班登录过期，当前无法签到。重新登录后立即自动重试。' },
  rejected: { label: '未通过', tone: 'danger', body: '账号资料未通过审核。核对后可重新提交。' },
  pending: { label: '待审核', tone: 'pending', body: '账号资料审核中，暂不签到。通过后按设定时间运行。' },
  paused_user: { label: '已暂停', tone: 'muted', body: '自动签到已暂停。随时可在此恢复。' },
  paused_admin: { label: '管理员暂停', tone: 'warning', body: '管理员已暂停该账号，暂不签到。请联系管理员恢复。' },
}

export const MODE_LABEL: Record<AccountMode, string> = {
  single: '单账号',
  multi: '多账号',
  empty: '空账号',
}

function pad(n: number) {
  return String(n).padStart(2, '0')
}

export function maskPhone(phone: string) {
  return phone.length === 11 ? phone.slice(0, 3) + '****' + phone.slice(7) : phone
}

export function makeDays(state: DemoState, fail: FailureKind = 'auth', recovering = false): Day[] {
  const today = new Date()
  return Array.from({ length: 7 }, (_, i) => {
    const d = new Date(today)
    d.setDate(today.getDate() - (6 - i))
    const isToday = i === 6
    const status: DayStatus = !isToday
      ? 'signed'
      : state === 'waiting'
        ? (recovering ? 'pending' : 'future')
        : state === 'failed'
          ? 'missed'
          : 'signed'
    return {
      key: `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}`,
      month: d.getMonth() + 1,
      date: d.getDate(),
      weekday: `周${WD[d.getDay()]}`,
      fullDate: `${d.getFullYear()}年${d.getMonth() + 1}月${d.getDate()}日`,
      status,
      time: status === 'signed' ? (isToday ? '07:02' : TIMES[i]) : null,
      reason: status === 'missed' ? FAILURES[fail].short : undefined,
      isToday,
    }
  })
}

export function makeHistory(state: DemoState, fail: FailureKind = 'auth', recovering = false): Day[] {
  const today = new Date()
  const week = makeDays(state, fail, recovering)
  const sevenKeys = new Set(week.map((d) => d.key))
  const recent = new Map(week.map((d) => [d.key, d]))
  const missedOffsets = new Set([18, 10])
  return Array.from({ length: 30 }, (_, i) => {
    const offset = 29 - i
    const d = new Date(today)
    d.setDate(today.getDate() - offset)
    const key = `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}`
    if (sevenKeys.has(key)) return recent.get(key) as Day
    let status: DayStatus = 'signed'
    if (d.getDay() === 0) status = 'skipped'
    else if (missedOffsets.has(offset)) status = 'missed'
    return {
      key,
      month: d.getMonth() + 1,
      date: d.getDate(),
      weekday: `周${WD[d.getDay()]}`,
      fullDate: `${d.getFullYear()}年${d.getMonth() + 1}月${d.getDate()}日`,
      status,
      time: status === 'signed' ? TIMES[(offset * 3) % 7] : null,
      reason: status === 'missed' ? '平台繁忙' : undefined,
      isToday: false,
    }
  })
}

function todayOf(state: DemoState, fail: FailureKind): AccountToday {
  if (state === 'signed') return { label: '07:02 已签到', time: '07:02', tone: 'success' }
  if (state === 'waiting') return { label: '预计 07:02 自动签到', time: '07:02', tone: 'pending' }
  const map: Record<FailureKind, string> = {
    auth: '登录过期，今日未签到',
    timeout: '平台超时，等待自动重试',
    captcha: '触发验证码，等待人工验证',
    missed: '07:50 可签到窗口已过，今日漏签',
  }
  return { label: map[fail], time: null, tone: 'danger' }
}

export function makeAccounts(mode: AccountMode, state: DemoState, fail: FailureKind): Account[] {
  if (mode === 'empty') return []
  const primary: Account = {
    id: 'a-primary',
    name: '校园账号',
    school: '示例大学',
    phone: '13800138001',
    status: state === 'failed' && fail === 'auth' ? 'credential_error' : 'active',
    preferred: '06:45',
    todayPreferred: '06:45',
    window: '06:30–07:50',
    nextRun: state === 'failed' && fail === 'auth' ? '重新登录后自动重试' : '明天 06:45',
    today: todayOf(state, fail),
    isPrimary: true,
  }
  if (mode === 'single') return [primary]
  return [
    primary,
    {
      id: 'a-dorm',
      name: '东区宿舍',
      school: '东区学院',
      phone: '13800138002',
      status: 'credential_error',
      preferred: '07:00',
      todayPreferred: '07:00',
      window: '06:30–07:50',
      nextRun: '需重新登录',
      today: { label: '07:12 登录过期，需重新登录', time: null, tone: 'danger' },
    },
    {
      id: 'a-lab',
      name: '实验楼',
      school: '实验楼校区',
      phone: '13800138003',
      status: 'pending',
      preferred: '06:50',
      todayPreferred: '06:50',
      window: '06:30–07:50',
      nextRun: '审核通过后开始',
      today: { label: '待审核，暂不签到', time: null, tone: 'muted' },
    },
  ]
}

export function accountById(accounts: Account[], id: string | null) {
  return accounts.find((a) => a.id === id) ?? accounts[0]
}
