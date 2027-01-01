/* 由 ui/lab/product/ 同源复制：设计语言以演示稿为准，改样式请改演示稿再同步。
 * 只允许改数据接线与本文件顶部注释，不改标记与类名。 */

import type { AccountStatus, DayStatus } from './types'

export const STATUS_LABEL: Record<DayStatus, string> = {
  signed: '已签到',
  missed: '漏签',
  skipped: '未执行',
  pending: '待确认',
  future: '待签到',
  none: '无记录',
}

export const STATUS_META: Record<AccountStatus, { label: string; tone: string }> = {
  active: { label: '运行中', tone: 'success' },
  credential_error: { label: '登录过期', tone: 'danger' },
  rejected: { label: '未通过', tone: 'danger' },
  pending: { label: '待审核', tone: 'pending' },
  paused_user: { label: '已暂停', tone: 'muted' },
  paused_admin: { label: '管理员暂停', tone: 'warning' },
}

export function maskPhone(phone: string) {
  return phone.length === 11 ? phone.slice(0, 3) + '****' + phone.slice(7) : phone
}
