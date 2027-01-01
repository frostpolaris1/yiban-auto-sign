/**
 * **功能**
 * 用户端「修改密码」页：按服务端策略校验，提交后回到我的。
 *
 * **归属**
 * user-next/pages；策略与会话动作复用 lib/api/auth。
 *
 * **口径**
 * 规则来自 GET /api/auth/password-policy，不硬编码。
 * 口令不留在页面关闭后的状态里；401 先经 me 探针定论。
 */

import { useRef, useState } from 'react'
import { Icon } from '@/components/ui/Icon'
import { PasswordReveal } from '@/features/me/PasswordReveal'
import { Modal } from '@/components/ui/Modal'
import { Link, useNavigate } from '@tanstack/react-router'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { notifySuccess } from '@/components/ui/toast'
import {
  changePassword,
  getPasswordPolicy,
  logout,
  SessionExpiredError,
  type SessionUser,
} from '@/lib/api/auth'
import { ApiError } from '@/lib/api/client'
import { expireSession, ME_QUERY_KEY, useMe } from '@/lib/session'

function classCount(value: string): number {
  return (
    Number(/[A-Z]/.test(value)) +
    Number(/[a-z]/.test(value)) +
    Number(/[0-9]/.test(value)) +
    Number(/[^A-Za-z0-9]/.test(value))
  )
}

function byteLength(value: string): number {
  return new TextEncoder().encode(value).length
}

function Rule({ met, warn, label, count }: { met: boolean; warn: boolean; label: string; count: string }) {
  return (
    <li className={met ? 'is-ok' : warn ? 'is-bad' : ''}>
      <Icon key={String(met)} name={met ? 'checkCircle' : warn ? 'alertCircle' : 'trendFlat'} size={15} />
      <span>{label}<span className="un-sr-only">{met ? '，已满足' : '，尚未满足'}</span></span>
      <b>{count}</b>
    </li>
  )
}

export function PasswordPage() {
  const navigate = useNavigate()
  const queryClient = useQueryClient()
  const me = useMe()
  const policyQuery = useQuery({
    queryKey: ['password-policy'],
    queryFn: getPasswordPolicy,
    staleTime: 60_000,
    retry: false,
  })
  const [current, setCurrent] = useState('')
  const [next, setNext] = useState('')
  const [confirm, setConfirm] = useState('')
  const [error, setError] = useState<string | null>(null)
  const [currentError, setCurrentError] = useState<string | null>(null)
  const [confirmBlurred, setConfirmBlurred] = useState(false)
  const [nextError, setNextError] = useState<string | null>(null)
  const [attempted, setAttempted] = useState(false)
  const [showCurrent, setShowCurrent] = useState(false)
  const [showNext, setShowNext] = useState(false)
  const [showConfirm, setShowConfirm] = useState(false)
  const [forgotOpen, setForgotOpen] = useState(false)
  const forgotTriggerRef = useRef<HTMLButtonElement | null>(null)

  const policy = policyQuery.data
  const classes = classCount(next)
  const charCount = Array.from(next).length
  const lengthOk = policy ? charCount >= policy.min_chars : false
  const classesOk = policy ? classes >= policy.min_classes : false
  const bytesOk = policy ? next.length > 0 && byteLength(next) <= policy.max_bytes : false
  const matched = confirm !== '' && next === confirm
  const confirmMismatch = confirm !== '' && !matched && (confirmBlurred || attempted || !next.startsWith(confirm))
  const nextInvalid = !!nextError || (attempted && (!lengthOk || !classesOk || !bytesOk))
  const rejectNext = (message: string) => {
    setNextError(message)
    requestAnimationFrame(() => document.getElementById('un-pw-next')?.focus())
  }
  const complete = current !== '' && next !== '' && confirm !== ''

  const mutation = useMutation({
    networkMode: 'always',
    mutationFn: () => changePassword({ current_password: current, new_password: next }),
    onSuccess: () => {
      queryClient.setQueryData<SessionUser>(ME_QUERY_KEY, (previous) =>
        previous ? { ...previous, must_change_password: false } : previous,
      )
      notifySuccess('密码已修改')
      void navigate({ to: '/app/me', replace: true })
    },
    onError: (err) => {
      if (err instanceof SessionExpiredError) {
        expireSession((options) => void navigate(options))
        return
      }
      if (err instanceof ApiError) {
        if (err.status === 401) {
          setCurrentError('当前密码不正确')
          requestAnimationFrame(() => document.getElementById('un-pw-current')?.focus())
          return
        }
        if (err.status === 409) {
          rejectNext('新密码不能与当前密码相同。')
          return
        }
        if (err.status === 429) {
          setError('尝试过多，请稍后再试。')
          return
        }
        if (err.status === 400) {
          rejectNext('新密码不符合规则，请按页面提示调整。')
          return
        }
      }
      setError('修改失败，请稍后重试。')
    },
  })

  // 已登录时 /login 会被弹回 /app，因此“忘记密码”必须先退出再走公开的邮箱重置。
  const forgotMutation = useMutation({
    networkMode: 'always',
    mutationFn: logout,
    onSuccess: () => {
      queryClient.clear()
      void navigate({ to: '/forgot-password', replace: true })
    },
  })

  const submit = () => {
    setError(null)
    setCurrentError(null)
    setNextError(null)
    setAttempted(true)
    if (!policy || policyQuery.isError) {
      setError('密码规则还没读到，请重试。')
      return
    }
    if (current === '') {
      setCurrentError('请输入当前密码。')
      document.getElementById('un-pw-current')?.focus()
      return
    }
    if (!bytesOk) {
      rejectNext('新密码超出系统长度上限，请精简后再试。')
      return
    }
    if (!lengthOk || !classesOk) {
      rejectNext('新密码不符合规则，请按页面提示调整。')
      return
    }
    if (next !== confirm) {
      document.getElementById('un-pw-confirm')?.focus()
      return
    }
    if (next === current) {
      rejectNext('新密码不能与当前密码相同。')
      return
    }
    mutation.mutate()
  }

  return (
    <div className="un-security-page vn-password un-settings">
      <header className="un-security-page__head">
        <Link to="/app/me" className="un-page-back">
          <Icon name="chevronLeft" size={16} /> 返回我的
        </Link>
        <h1 className="un-security-page__title">修改密码</h1>
        <p className="un-security-page__lede">只修改本站登录密码，易班口令保持不变。</p>
      </header>

      {me.data?.must_change_password && (
        <p className="un-alert un-alert--warning">当前账号需要先完成密码修改，才能继续使用。</p>
      )}

      <form className="un-password-form" noValidate onSubmit={event => {
        event.preventDefault()
        if (!mutation.isPending && !forgotMutation.isPending) submit()
      }}>
        <div className="un-field un-password-current">
          <div className="un-setting-label">
            <label className="un-field__label" htmlFor="un-pw-current">当前密码</label>
            <button type="button" ref={forgotTriggerRef} className="un-forgot-link"
              disabled={mutation.isPending || forgotMutation.isPending}
              onClick={() => { forgotMutation.reset(); setForgotOpen(true) }}>
              忘记当前密码？
            </button>
          </div>
          <div className="un-field__control">
            <input id="un-pw-current" className={'un-input' + (currentError ? ' has-error' : '')}
              readOnly={mutation.isPending} type={showCurrent ? 'text' : 'password'} autoComplete="current-password"
              placeholder="输入本站登录密码" value={current}
              aria-invalid={currentError ? true : undefined}
              aria-describedby={currentError ? 'un-pw-current-error' : undefined}
              onChange={event => {
                setCurrent(event.target.value)
                setCurrentError(null)
                setNextError(null)
                setError(null)
              }} />
            <PasswordReveal label="当前密码" visible={showCurrent} toggle={() => setShowCurrent(v => !v)} />
          </div>
          {currentError && <p id="un-pw-current-error" className="un-field__error" role="alert">{currentError}</p>}
        </div>

        <div className="un-field un-password-next">
          <label className="un-field__label" htmlFor="un-pw-next">新密码</label>
          {policy && (
            <span id="un-pw-description" className="un-sr-only">
              至少 {policy.min_chars} 个字符，至少 {policy.min_classes} 类（大写、小写、数字或符号），最多 {policy.max_bytes} 字节。
            </span>
          )}
          <div className="un-field__control">
            <input id="un-pw-next" className={'un-input' + (nextInvalid ? ' has-error' : '')}
              readOnly={mutation.isPending} type={showNext ? 'text' : 'password'} autoComplete="new-password"
              placeholder="设置新的登录密码" value={next}
              aria-invalid={nextInvalid || undefined}
              aria-describedby={nextError ? 'un-pw-next-error un-pw-description' : policy ? 'un-pw-description' : undefined}
              onChange={event => {
                setNext(event.target.value)
                setNextError(null)
                setError(null)
              }} />
            <PasswordReveal label="新密码" visible={showNext} toggle={() => setShowNext(v => !v)} />
          </div>
          {nextError && <p id="un-pw-next-error" className="un-field__error" role="alert">{nextError}</p>}
        </div>

        <section className="un-password-guide" aria-label="密码规则">
          <h2><Icon name="shield" size={18} />密码规则</h2>
          {policyQuery.isError ? (
            <p className="un-field__error" role="alert">
              密码规则读取失败，暂时不能修改。
              <button type="button" className="un-link" disabled={policyQuery.isFetching} onClick={() => void policyQuery.refetch()}>
                {policyQuery.isFetching ? '读取中…' : '重试'}
              </button>
            </p>
          ) : policy ? (
            <ul id="un-pw-policy">
              <Rule met={lengthOk} warn={attempted} label={'至少 ' + policy.min_chars + ' 个字符'}
                count={charCount + ' 个'} />
              <Rule met={classesOk} warn={attempted} label={'大写、小写、数字、符号至少 ' + policy.min_classes + ' 类'}
                count={classes + ' 类'} />
              <Rule met={bytesOk} warn={next.length > 0} label="长度上限"
                count={byteLength(next) + '/' + policy.max_bytes + ' 字节'} />
            </ul>
          ) : <p role="status">正在读取规则…</p>}
          <p className="un-password-guide__hint">建议使用与易班不同的密码。下次登录本站时，请使用新密码。</p>
        </section>

        <div className="un-field un-password-confirm">
          <div className="un-setting-label">
            <label className="un-field__label" htmlFor="un-pw-confirm">确认新密码</label>
            <span className="un-match" role="status">{matched && <><Icon name="check" size={16} />两次输入一致</>}</span>
          </div>
          <div className="un-field__control">
            <input id="un-pw-confirm" className={'un-input' + (confirmMismatch ? ' has-error' : '')}
              readOnly={mutation.isPending} type={showConfirm ? 'text' : 'password'} autoComplete="new-password"
              placeholder="再输入一次新密码" value={confirm}
              aria-invalid={confirmMismatch || undefined}
              aria-describedby={confirmMismatch ? 'un-pw-confirm-error' : undefined}
              onBlur={() => setConfirmBlurred(true)}
              onChange={event => { setConfirm(event.target.value); setConfirmBlurred(false); setError(null) }} />
            <PasswordReveal label="确认密码" visible={showConfirm} toggle={() => setShowConfirm(v => !v)} />
          </div>
          {confirmMismatch && <p id="un-pw-confirm-error" className="un-field__error" role="alert">两次输入的新密码不一致。</p>}
        </div>

        <div className="un-security-page__actions">
          {error && <p className="un-field__error" role="alert">{error}</p>}
          <button type="submit" className="un-btn un-btn--primary" aria-busy={mutation.isPending}
            disabled={mutation.isPending || !policy || policyQuery.isError || !complete}>
            <Icon name={mutation.isPending ? 'refresh' : 'lock'} size={16} />
            {mutation.isPending ? '保存中…' : '保存新密码'}
          </button>
          <Link to="/app/me" className="un-btn un-btn--ghost">取消</Link>
        </div>
      </form>

      <Modal
        open={forgotOpen}
        onOpenChange={open => { if (!forgotMutation.isPending) setForgotOpen(open) }}
        title="退出当前登录？"
        description="退出后，用注册邮箱重置本站登录密码。当前填写的内容会清空。"
        className="un-dialog un-setting-dialog"
        returnFocusTo={forgotTriggerRef.current}
        footer={
          <>
            <button
              type="button"
              className="un-btn un-btn--secondary" disabled={forgotMutation.isPending}
              onClick={() => setForgotOpen(false)}
            >
              取消
            </button>
            <button
              type="button"
              className="un-btn un-btn--primary"
              disabled={forgotMutation.isPending}
              aria-busy={forgotMutation.isPending}
              onClick={() => forgotMutation.mutate()}
            >
              {forgotMutation.isPending ? '正在退出…' : '退出并去重置'}
            </button>
          </>
        }
      >
        <p className="un-setting-target"><Icon name="mail" size={18} />邮箱重置不会修改易班口令。</p>
        {forgotMutation.isError && <p className="un-field__error" role="alert">退出登录失败，请检查网络后再试。</p>}
      </Modal>
    </div>
  )
}
