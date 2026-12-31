/* 由 ui/lab/product/ 同源复制：设计语言以演示稿为准，改样式请改演示稿再同步。
 * 只允许改数据接线与本文件顶部注释，不改标记与类名。 */

import { useEffect, useRef } from 'react'
import type { ReactNode } from 'react'
import { STATUS_META } from './copy'
import type { AccountStatus } from './types'
import { Icon, type IconName } from '@/components/ui/Icon'

export function Switch({
  on,
  onClick,
  label,
  disabled,
}: {
  on: boolean
  onClick: () => void
  label: string
  disabled?: boolean
}) {
  return (
    <button
      type="button"
      role="switch"
      aria-checked={on}
      aria-label={label}
      className={`d-switch${on ? ' is-on' : ''}`}
      onClick={onClick}
      disabled={disabled}
    >
      <span className="d-switch__knob" />
    </button>
  )
}

export function Chip({ tone, children }: { tone: string; children: ReactNode }) {
  return <span className={`d-chip d-chip--${tone}`}>{children}</span>
}

export function AccountStatusChip({ status }: { status: AccountStatus }) {
  const meta = STATUS_META[status]
  return <Chip tone={meta.tone}>{meta.label}</Chip>
}

export function PageHeader({
  title,
  sub,
  onBack,
  action,
}: {
  title: string
  sub?: string
  onBack?: () => void
  action?: ReactNode
}) {
  return (
    <header className="d-subhead">
      <div className="d-subhead__left">
        {onBack ? (
          <button type="button" className="d-back" aria-label="返回" onClick={onBack}>
            <Icon name="chevronLeft" size={18} className="d-icon" />
            <span>返回</span>
          </button>
        ) : null}
        <div className="d-subhead__titles">
          <h1 className="d-bar__title">{title}</h1>
          {sub ? <p className="d-subhead__sub">{sub}</p> : null}
        </div>
      </div>
      {action ? <div className="d-subhead__action">{action}</div> : null}
    </header>
  )
}

export function EmptyState({
  icon = 'user',
  title,
  body,
  actionLabel,
  onAction,
}: {
  icon?: IconName
  title: string
  body: string
  actionLabel: string
  onAction: () => void
}) {
  return (
    <div className="d-empty">
      <span className="d-empty__icon" aria-hidden="true">
        <Icon name={icon} size={20} className="d-icon" />
      </span>
      <h2>{title}</h2>
      <p>{body}</p>
      <button type="button" className="d-btn d-btn--primary" onClick={onAction}>
        {actionLabel}
      </button>
    </div>
  )
}

export function SheetFrame({
  open = true,
  onClose,
  children,
}: {
  open?: boolean
  onClose: () => void
  children: ReactNode
}) {
  const layerRef = useRef<HTMLDivElement>(null)
  const ref = useRef<HTMLDivElement>(null)
  const closeRef = useRef(onClose)
  closeRef.current = onClose

  useEffect(() => {
    const layer = layerRef.current
    if (!layer) return
    if (!open) layer.setAttribute('inert', '')
    else layer.removeAttribute('inert')
  }, [open])

  useEffect(() => {
    if (!open) return
    const previous =
      document.activeElement instanceof HTMLElement && document.activeElement !== document.body
        ? document.activeElement
        : null
    const dialog = ref.current
    const body = document.body
    const html = document.documentElement
    const prevBodyOverflow = body.style.overflow
    const prevHtmlOverflow = html.style.overflow
    const prevPadding = body.style.paddingRight
    const scrollbar = Math.max(0, window.innerWidth - html.clientWidth)
    body.style.overflow = 'hidden'
    html.style.overflow = 'hidden'
    if (scrollbar > 0) body.style.paddingRight = `${scrollbar}px`

    const focusables = () =>
      Array.from(
        dialog?.querySelectorAll<HTMLElement>(
          'button, [href], input, select, textarea, summary, [tabindex]:not([tabindex="-1"])',
        ) ?? [],
      ).filter((el) => {
        if (el.hasAttribute('disabled') || el.tabIndex === -1) return false
        return el.getClientRects().length > 0
      })

    // 危险按钮默认不聚焦，防止误按回车触发移除等破坏性动作
    const initial = focusables().find((el) => !el.classList.contains('d-btn--danger-solid'))
    if (initial) initial.focus({ preventScroll: true })
    else dialog?.focus({ preventScroll: true })

    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') {
        e.preventDefault()
        closeRef.current()
        return
      }
      if (e.key !== 'Tab') return
      const list = focusables()
      if (!list.length) {
        e.preventDefault()
        dialog?.focus({ preventScroll: true })
        return
      }
      const first = list[0]
      const last = list[list.length - 1]
      const active = document.activeElement
      if (active === dialog) {
        e.preventDefault()
        ;(e.shiftKey ? last : first).focus({ preventScroll: true })
        return
      }
      if (e.shiftKey && (active === first || !dialog?.contains(active))) {
        e.preventDefault()
        last.focus({ preventScroll: true })
      } else if (!e.shiftKey && (active === last || !dialog?.contains(active))) {
        e.preventDefault()
        first.focus({ preventScroll: true })
      }
    }
    document.addEventListener('keydown', onKey)
    return () => {
      document.removeEventListener('keydown', onKey)
      body.style.overflow = prevBodyOverflow
      html.style.overflow = prevHtmlOverflow
      body.style.paddingRight = prevPadding
      if (previous?.isConnected) previous.focus({ preventScroll: true })
    }
  }, [open])

  return (
    <div
      ref={layerRef}
      className="d-sheet-layer"
      data-open={open ? 'true' : 'false'}
      aria-hidden={!open}
    >
      <div className="d-sheet-backdrop" onClick={onClose} />
      <div
        className="d-sheet"
        role="dialog"
        aria-modal="true"
        aria-labelledby="d-sheet-title"
        tabIndex={-1}
        ref={ref}
      >
        <div className="d-sheet__grab" aria-hidden="true" />
        <button type="button" className="d-sheet__x" aria-label="关闭弹窗" onClick={onClose}>
          <Icon name="close" size={16} className="d-icon" />
        </button>
        {children}
      </div>
    </div>
  )
}
