/* 由 ui/lab/product/ 同源复制：设计语言以演示稿为准，改样式请改演示稿再同步。
 * 只允许改数据接线与本文件顶部注释，不改标记与类名。 */

import type { ReactNode } from 'react'
import { STATUS_META } from './copy'
import type { AccountStatus } from './types'
function Chip({ tone, children }: { tone: string; children: ReactNode }) {
  return <span className={`d-chip d-chip--${tone}`}>{children}</span>
}

export function AccountStatusChip({ status }: { status: AccountStatus }) {
  const meta = STATUS_META[status]
  return <Chip tone={meta.tone}>{meta.label}</Chip>
}
