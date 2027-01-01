/* 由 ui/lab/product/ 同源复制：设计语言以演示稿为准，改样式请改演示稿再同步。
 * 只允许改数据接线与本文件顶部注释，不改标记与类名。 */

export type LedgerState = 'signed' | 'waiting' | 'failed'
export type FailureKind = 'auth' | 'timeout' | 'captcha' | 'missed'
export type DayStatus = 'signed' | 'missed' | 'skipped' | 'pending' | 'future' | 'none'
export type AccountStatus = 'active' | 'credential_error' | 'rejected' | 'pending' | 'paused_user' | 'paused_admin'

export type Day = {
  key: string
  month: number
  date: number
  weekday: string
  fullDate: string
  status: DayStatus
  time: string | null
  isToday: boolean
}

export type Account = {
  name: string
  school: string
  phone: string
  status: AccountStatus
  preferred: string
  window: string
}
