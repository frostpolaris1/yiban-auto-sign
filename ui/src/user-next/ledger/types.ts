/* 由 ui/lab/product/ 同源复制：设计语言以演示稿为准，改样式请改演示稿再同步。
 * 只允许改数据接线与本文件顶部注释，不改标记与类名。 */

export type DemoState = 'signed' | 'waiting' | 'failed'
export type Theme = 'light' | 'dark'
export type Tab = 'today' | 'records' | 'me'
export type Page = 'today' | 'records' | 'me' | 'accounts' | 'account' | 'settings'
export type FailureKind = 'auth' | 'timeout' | 'captcha' | 'missed'
export type DayStatus = 'signed' | 'missed' | 'skipped' | 'pending' | 'future' | 'none'
export type AccountMode = 'single' | 'multi' | 'empty'
export type AccountStatus = 'active' | 'credential_error' | 'rejected' | 'pending' | 'paused_user' | 'paused_admin'

export type Day = {
  key: string
  month: number
  date: number
  weekday: string
  fullDate: string
  status: DayStatus
  time: string | null
  reason?: string
  isToday: boolean
}

export type AccountToday = {
  label: string
  time: string | null
  tone: 'success' | 'pending' | 'danger' | 'muted'
}

export type Account = {
  id: string
  name: string
  school: string
  phone: string
  status: AccountStatus
  preferred: string
  todayPreferred: string
  window: string
  nextRun: string
  today: AccountToday
  isPrimary?: boolean
}

export type SheetKind =
  | 'receipt'
  | 'attempts'
  | 'verify'
  | 'help'
  | 'day'
  | 'time'
  | 'relogin'
  | 'pause'
  | 'remove'
  | 'add'
  | 'limit'
  | 'privacy'

export type SheetState =
  | { kind: 'receipt' }
  | { kind: 'attempts' }
  | { kind: 'verify' }
  | { kind: 'help' }
  | { kind: 'day'; day: Day }
  | { kind: 'time'; accountId: string }
  | { kind: 'relogin'; accountId: string }
  | { kind: 'pause'; accountId: string }
  | { kind: 'remove'; accountId: string }
  | { kind: 'add' }
  | { kind: 'limit' }
  | { kind: 'changelog' }