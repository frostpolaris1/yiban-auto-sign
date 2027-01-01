/** 今天页的异常提示。只展示可用操作，回执与操作反馈各自播报。 */
import { useEffect, useState } from 'react'
import { useOnline } from '@/components/ui/ConnectionNotice'
import { Icon, type IconName } from '@/components/ui/Icon'
import type { Recovery, RecoveryAction } from '../lib/recovery'

const marks: Record<RecoveryAction, IconName> = {
  credentials: 'key', admin: 'userCog', retry: 'rotateCcw',
  refresh: 'refresh', records: 'history', resume: 'pause',
}

export function RecoveryNotice({ notice, busy, error, receipt, refreshed, onAction, onDetails }: {
  notice: Recovery
  busy: boolean
  error: string | null
  receipt: boolean
  refreshed: boolean
  onAction: () => void
  onDetails?: () => void
}) {
  const { action, title, body, label, tone } = notice
  const online = useOnline()
  const needsNetwork = action === 'retry' || action === 'resume' || action === 'refresh'
  const updated = action === 'refresh' && refreshed && !busy
  const waiting = busy ? action === 'resume' ? '恢复中…' : action === 'retry' ? '提交中…' : '读取中…' : label
  return (
    <div className="un-recovery" data-tone={tone} data-action={action}>
      <div className="un-recovery__message" role="status" aria-atomic="true">
        <span className="un-recovery__mark" aria-hidden="true">
          <Icon name={tone === 'pending' ? 'clock' : marks[action]} size={20} />
        </span>
        <h1>{title}</h1>
        <p>{body}</p>
      </div>
      {error ? <p className="un-recovery__error" role="alert"><Icon name="alertCircle" size={16} />{error}</p> : null}
      <div className="d-hero__acts">
        <button className="un-btn un-btn--primary" type="button" onClick={onAction} disabled={busy || (!online && needsNetwork)} aria-busy={busy} aria-label={updated ? label : undefined}>
          {busy || action === 'refresh' || action === 'retry'
            ? <Icon name={updated ? 'check' : busy || action === 'refresh' ? 'refresh' : 'rotateCcw'} size={16} /> : null}
          {updated ? <span role="status">已刷新</span> : waiting}
          {!busy && action !== 'refresh' && action !== 'retry' && <Icon name="chevronRight" size={16} />}
        </button>
        {onDetails && <button className="un-btn un-btn--secondary" type="button" onClick={onDetails}>
          {receipt ? '查看回执' : action === 'records' ? '尝试详情' : '查看尝试记录'}
        </button>}
      </div>
    </div>
  )
}

/** 未读到数据时保留原页面和重试入口，避免错误地引导登录或新建账号。 */
export function ReadFailure({ title, body, busy, retry, label = '重新读取', heading: Heading = 'h1' }: {
  title: string
  body: string
  busy: boolean
  retry: () => void
  heading?: 'h1' | 'h2'
  label?: string
}) {
  return (
    <section className="un-read-failure" aria-labelledby="un-read-title">
      <span className="un-recovery__mark"><Icon name="alertCircle" size={20} /></span>
      <Heading id="un-read-title">{title}</Heading>
      <p role="alert">{body}</p>
      <button className="un-btn un-btn--primary" type="button" onClick={retry} disabled={busy} aria-busy={busy}>
        <Icon name="refresh" size={16} />{busy ? '正在连接…' : label}
      </button>
    </section>
  )
}

/** 数据未返回前不显示默认值或初次绑定入口。慢请求给出解释，不伪造进度。 */
export function ReadProgress({ label }: { label: string }) {
  const online = useOnline()
  const [slow, setSlow] = useState(false)
  useEffect(() => {
    const timer = window.setTimeout(() => setSlow(true), 1800)
    return () => window.clearTimeout(timer)
  }, [])
  return (
    <section className="un-reading">
      <div className="un-reading__state" role="status" aria-atomic="true">
        <span className="un-reading__mark" data-active={online} aria-hidden="true">
          <Icon name={online ? 'refresh' : 'clock'} size={19} />
        </span>
        <div>
          <strong>{label}</strong>
          <p>{!online ? '等待网络恢复，联网后会继续读取。'
            : slow ? '这次比平时久一些，正在等待服务响应。' : '正在连接，请稍候…'}</p>
        </div>
      </div>
      <div className="un-reading__lines" aria-hidden="true">
        <span className="un-skeleton" /><span className="un-skeleton" /><span className="un-skeleton" />
      </div>
    </section>
  )
}
