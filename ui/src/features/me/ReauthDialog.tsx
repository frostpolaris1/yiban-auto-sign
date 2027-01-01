/**
 * **功能**
 * 危险操作的二次口令弹层：删除、恢复、设备刷新、凭据编辑共用。
 *
 * **归属**
 * `features/me` 展示层：只收集本站登录口令，不自己发请求。
 *
 * **口径**
 * 口令只存在于组件内，关闭即清空；不写日志、不进 URL。
 * 400 缺口令、403 口令错、429 连续失败由调用方映射成可见文案。
 * 确认中禁用按钮，避免重复提交。
 */

import { useEffect, useState } from 'react'
import { Icon } from '@/components/ui/Icon'
import { PasswordReveal } from './PasswordReveal'
import { Modal } from '@/components/ui/Modal'

type ReauthDialogProps = {
  open: boolean
  onOpenChange: (open: boolean) => void
  title: string
  description: string
  confirmLabel: string
  pending: boolean
  error: string | null
  onConfirm: (password: string) => void
  /** 打开弹层的控件；关闭时焦点回到它。 */
  returnFocusTo?: HTMLElement | null
  /** 破坏性操作确认键用红色实心，权重高于普通保存。 */
  danger?: boolean
  target?: string
}

export function ReauthDialog({
  open,
  onOpenChange,
  title,
  description,
  confirmLabel,
  pending,
  error: serverError,
  onConfirm,
  returnFocusTo,
  danger = false,
  target,
}: ReauthDialogProps) {
  const [edited, setEdited] = useState(false)
  const error = edited ? null : serverError
  const [password, setPassword] = useState('')
  const [visible, setVisible] = useState(false)

  useEffect(() => {
    if (!open) {
      setPassword('')
      setVisible(false)
    }
  }, [open])

  useEffect(() => {
    if (!error || !open) return
    setVisible(false)
    document.getElementById('uapp-reauth-password')?.focus()
  }, [error, open])

  return (
    <Modal
      open={open}
      onOpenChange={next => { if (!pending) onOpenChange(next) }}
      title={title}
      returnFocusTo={returnFocusTo}
      description={description}
      className="un-dialog un-setting-dialog"
      scrollBody
      footer={
        <>
          <button
            type="button"
            className="un-btn un-btn--ghost"
            disabled={pending}
            onClick={() => onOpenChange(false)}
          >
            取消
          </button>
          <button
            type="submit"
            form="uapp-reauth-form"
            className={danger ? 'un-btn un-btn--danger' : 'un-btn un-btn--primary'}
            aria-busy={pending}
            disabled={pending || password.trim() === ''}
          >
            {pending ? '处理中…' : confirmLabel}
          </button>
        </>
      }
    >
      {target && (
        <p className={'un-setting-target' + (danger ? ' is-danger' : '')}>
          <Icon name={danger ? 'trash' : 'user'} size={18} />{target}
        </p>
      )}
      <form
        id="uapp-reauth-form"
        noValidate
        onSubmit={(event) => {
          event.preventDefault()
          if (pending || password.trim() === '') return
          setEdited(false)
          onConfirm(password)
        }}
      >
        <div className="un-field">
          <label className="un-field__label" htmlFor="uapp-reauth-password">本站登录密码</label>
          <div className="un-field__control">
            <input
              id="uapp-reauth-password"
              className="un-input"
              aria-invalid={!!error || undefined}
              aria-describedby={error ? 'uapp-reauth-error' : undefined}
              readOnly={pending}
              autoFocus
              type={visible ? 'text' : 'password'}
              name="current_password"
              autoComplete="current-password"
              placeholder="输入你登录本站用的密码"
              value={password}
              onChange={(event) => { setEdited(true); setPassword(event.target.value) }}
            />
            <PasswordReveal label="本站登录密码" visible={visible} toggle={() => setVisible(v => !v)} />
          </div>
          {error && <p id="uapp-reauth-error" className="un-field__error" role="alert">{error}</p>}
        </div>
      </form>
    </Modal>
  )
}
