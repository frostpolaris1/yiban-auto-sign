/**
 * **功能**
 * 用户端「我的」页：签到账号入口、偏好、账号安全与常见问题。
 *
 * **归属**
 * user-next/pages；账号与偏好数据仍来自 features/me 查询。
 *
 * **口径**
 * 近 30 天统计只在「记录」页出现一次，这里不再重复。
 * 危险操作单独分组；删除登录账号仍要二次口令。
 */

import { useState } from 'react'
import { Link, useNavigate } from '@tanstack/react-router'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { Icon } from '@/components/ui/Icon'
import { notifySuccess } from '@/components/ui/toast'
import { cx } from '@/lib/cx'
import { deleteMyAccount, logout } from '@/lib/api/auth'
import { ApiError } from '@/lib/api/client'
import { setMailNotify, setPhotoRetention } from '@/lib/api/me'
import {
  displayName,
  userStatusLabel,
  userStatusTone,
} from '@/lib/account-display'
import { clearSessionExpired, useMe } from '@/lib/session'
import { withViewTransition } from '../lib/viewTransition'
import {
  ME_KEYS,
  useMailNotify,
  useMyAccounts,
  usePhotoRetention,
  useSchools,
  useSignStatus,
  useTimePref,
} from '@/features/me/queries'
import { nextRunSummary, schoolLabel, todayKey } from '@/features/me/display'
import { ReauthDialog } from '@/features/me/ReauthDialog'

const RETENTION_OPTIONS = [30, 90, 180, 365] as const

function chipTone(tone: string): string {
  return tone === 'info' ? 'neutral' : tone
}

function deleteErrorText(error: unknown): string {
  if (error instanceof ApiError) {
    if (error.status === 400) return '请输入本站登录密码。'
    if (error.status === 403) return '密码不正确。'
    if (error.status === 429) return '尝试过多，请稍后再试。'
    return '删除没有完成，请稍后再试。'
  }
  return '网络异常，请稍后再试。'
}

export function MePage() {
  const navigate = useNavigate()
  const queryClient = useQueryClient()
  const me = useMe()
  const accountsQuery = useMyAccounts()
  const schoolsQuery = useSchools()
  const timePrefQuery = useTimePref()
  const mailQuery = useMailNotify()
  const signQuery = useSignStatus()
  const retentionQuery = usePhotoRetention()
  const [error, setError] = useState<string | null>(null)
  const [deleteOpen, setDeleteOpen] = useState(false)
  const [deleteError, setDeleteError] = useState<string | null>(null)
  const [deleteReturnFocus, setDeleteReturnFocus] = useState<HTMLElement | null>(null)

  const items = accountsQuery.data?.items ?? []
  const live = items.filter((item) => item.deleted_at === null)
  const account =
    live.find((item) => item.status === 'active') ?? live[0] ?? items[0] ?? null
  const schoolName = schoolLabel(
    schoolsQuery.data,
    schoolsQuery.isError,
    account?.school_id,
  )
  const pref = timePrefQuery.data
  const chosenSlot =
    pref?.slots?.find((slot) => slot.offset_min === pref.offset_min)?.label ?? null
  /* 今日本账号是否已签成：已签成时「下次执行」必须是明天，否则页内两个钟点会互相打架。 */
  const today = todayKey(new Date())
  const signedToday = (signQuery.data?.items ?? []).some(
    (item) =>
      item.account_id === account?.id &&
      item.state === 'success' &&
      item.run_at !== null &&
      todayKey(new Date(item.run_at)) === today,
  )
  const mailEnabled = mailQuery.data?.enabled ?? false
  const retention = retentionQuery.data?.days ?? 90

  const mailMutation = useMutation({
    mutationFn: setMailNotify,
    onSuccess: (data) => {
      queryClient.setQueryData(ME_KEYS.mailNotify, data)
      setError(null)
      notifySuccess(data.enabled ? '已开启失败邮件' : '已关闭失败邮件')
    },
    onError: () => setError('邮件偏好没有保存，请稍后再试。'),
  })

  const retentionMutation = useMutation({
    mutationFn: setPhotoRetention,
    onSuccess: (data) => {
      queryClient.setQueryData(ME_KEYS.photoRetention, data)
      setError(null)
      notifySuccess('照片保留期已设为 ' + data.days + ' 天')
    },
    onError: () => setError('照片保留期没有保存，请稍后再试。'),
  })

  const deleteMutation = useMutation({
    mutationFn: (password: string) => deleteMyAccount({ current_password: password }),
    onSuccess: () => {
      clearSessionExpired()
      queryClient.clear()
      void navigate({ to: '/login', replace: true })
    },
    onError: (err) => setDeleteError(deleteErrorText(err)),
  })

  const logoutMutation = useMutation({
    mutationFn: logout,
    onSuccess: () => {
      clearSessionExpired()
      queryClient.clear()
      void navigate({ to: '/login', replace: true })
    },
    onError: () => setError('退出失败，请检查网络后再试。'),
  })

  if (accountsQuery.isPending) {
    return (
      <div className="un-me vn-me">
        <span className="un-skeleton vn-me__skeleton" />
      </div>
    )
  }

  const accountAction: { to: '/app/me/account/new' | '/app/me/account'; label: string; hash?: string } =
    items.length === 0
      ? { to: '/app/me/account/new', label: '新建账号' }
      : {
          to: '/app/me/account',
          label: account && account.deleted_at === null ? '管理账号' : '恢复账号',
          hash: account && account.deleted_at !== null ? 'restore' : undefined,
        }

  return (
    <div className="un-me vn-me">
      <header className="vn-me__head">
        <p className="vn-records__eyebrow">账号</p>
        <h1 className="vn-records__title">我的</h1>
        <p className="vn-records__note">
          签到账号、时间偏好和账号安全都收在这里。
        </p>
      </header>

      {error ? (
        <p className="vn-inline-error" role="alert">
          {error}
        </p>
      ) : null}

      {accountsQuery.isError ? (
        <div className="vn-empty" role="alert">
          <p>账号信息没有加载成功，请检查网络后再试。</p>
          <button
            type="button"
            className="vn-btn vn-btn--secondary"
            onClick={() => void accountsQuery.refetch()}
          >
            重新加载
          </button>
        </div>
      ) : (
        <div className="vn-me__grid">
          <div className="vn-me__main">
            <section className="vn-card vn-me__account" aria-labelledby="vn-me-account-title">
              <Link
                to={accountAction.to}
                hash={accountAction.hash}
                className="vn-me__account-link"
                onClick={(event) => {
                  if (
                    event.defaultPrevented ||
                    event.button !== 0 ||
                    event.metaKey ||
                    event.ctrlKey ||
                    event.shiftKey ||
                    event.altKey
                  ) {
                    return
                  }
                  event.preventDefault()
                  withViewTransition('identity', () =>
                    navigate({ to: accountAction.to, hash: accountAction.hash }),
                  )
                }}
              >
                <span className="vn-avatar vn-me__avatar un-shared-identity" aria-hidden="true">
                  <span>{monogram(account?.name ?? '')}</span>
                </span>
                <span className="vn-me__account-copy">
                  <span className="vn-me__account-label" id="vn-me-account-title">
                    签到账号
                  </span>
                  <span className="vn-me__account-name">
                    {account
                      ? displayName(account.name, account.phone_masked)
                      : items.length > 0
                        ? '签到账号已删除'
                        : '还没有账号'}
                  </span>
                  <span className="vn-me__account-meta">
                    {account
                      ? schoolName + ' · ' + account.phone_masked
                      : items.length > 0
                        ? '可自助恢复，恢复后从下一次开始'
                        : '绑定易班账号后开始自动签到'}
                  </span>
                </span>
                {account ? (
                  <span
                    className={cx(
                      'vn-chip',
                      'vn-chip--' + chipTone(userStatusTone(account.status, account.deleted_at !== null)),
                    )}
                  >
                    {account.deleted_at !== null
                      ? userStatusLabel(account.status, true)
                      : account.status === 'active'
                        ? '运行中'
                        : userStatusLabel(account.status)}
                  </span>
                ) : null}
                <Icon name="chevronRight" size={16} className="vn-me__chevron" />
              </Link>

              {account ? (
                <dl className="un-profile__facts vn-me__facts">
                  <div>
                    <dt>下次执行</dt>
                    <dd>{nextRunSummary(account.status, account.deleted_at !== null, pref, signedToday)}</dd>
                  </div>
                  <div>
                    <dt>可签到窗口</dt>
                    <dd>{pref?.window ? pref.window.start + '–' + pref.window.end : '未设置'}</dd>
                  </div>
                  <div>
                    <dt>设定时间</dt>
                    <dd>{chosenSlot ?? '自动分配'}</dd>
                  </div>
                </dl>
              ) : null}
            </section>

            {live.length === 0 && items.length > 0 ? (
              <p className="vn-note-banner" role="status">
                签到账号已删除，可自助恢复；恢复后从下一次开始。
                <Link to="/app/me/account" hash="restore" className="vn-link">
                  去恢复
                </Link>
              </p>
            ) : null}

            <section className="vn-panel" aria-labelledby="vn-me-prefs">
              <div className="vn-panel__head">
                <h2 id="vn-me-prefs">签到与提醒</h2>
                <span>开关即时保存</span>
              </div>
              <div className="vn-panel__body">
                <Link to="/app/me/time" className="vn-row">
                  <span className="vn-row__icon"><Icon name="clock" size={18} /></span>
                  <span className="vn-row__copy">
                    <span className="vn-row__label">设定时间</span>
                    <span className="vn-row__sub">
                      {timePrefQuery.isError
                        ? '时间偏好暂时读不到，请稍后刷新。'
                        : timePrefQuery.isPending
                          ? '正在读取时间偏好…'
                          : pref?.window
                            ? !account
                              ? (chosenSlot
                                  ? '偏好 ' + chosenSlot
                                  : '窗口 ' + pref.window.start + '–' + pref.window.end) +
                                '；绑定账号后生效'
                              : account.deleted_at !== null
                                ? (chosenSlot
                                    ? '偏好 ' + chosenSlot
                                    : '窗口 ' + pref.window.start + '–' + pref.window.end) +
                                  '；' +
                                  nextRunSummary(account.status, true, pref)
                                : account.status !== 'active'
                                  ? (chosenSlot
                                      ? '偏好 ' + chosenSlot
                                      : '窗口 ' + pref.window.start + '–' + pref.window.end) +
                                    '；' +
                                    nextRunSummary(account.status, false, pref)
                                  : chosenSlot
                                    ? '每天 ' + chosenSlot + ' 开始；最晚 ' + pref.window.end
                                    : '窗口 ' + pref.window.start + '–' + pref.window.end + ' 内自动执行'
                            : '还没有设置时间窗口'}
                    </span>
                  </span>
                  <span className="vn-row__value">
                    {chosenSlot ?? '自动'}
                    <span className="un-sr-only">调整</span>
                  </span>
                  <Icon name="chevronRight" size={16} className="vn-row__chevron" />
                </Link>

                <div className="vn-row vn-row--static">
                  <span className="vn-row__icon"><Icon name="mail" size={18} /></span>
                  <span className="vn-row__copy">
                    <span className="vn-row__label">失败邮件</span>
                    <span className="vn-row__sub">没签上时，发邮件到登录邮箱</span>
                  </span>
                  <button
                    type="button"
                    role="switch"
                    aria-checked={mailEnabled}
                    aria-label="失败邮件"
                    className="un-switch vn-switch"
                    disabled={mailMutation.isPending || mailQuery.isPending || mailQuery.isError}
                    onClick={() => mailMutation.mutate(!mailEnabled)}
                  />
                </div>

                <div className="vn-row vn-row--static">
                  <span className="vn-row__icon"><Icon name="camera" size={18} /></span>
                  <span className="vn-row__copy">
                    <span className="vn-row__label">照片保留</span>
                    <span className="vn-row__sub">现场照片只用于签到审核，过期自动删除</span>
                  </span>
                  <span className="vn-select-wrap">
                    <select
                      className="un-select vn-select"
                      aria-label="照片保留期"
                      value={retention}
                      disabled={retentionMutation.isPending || retentionQuery.isPending || retentionQuery.isError}
                      onChange={(event) => {
                        const next = Number(event.target.value) as (typeof RETENTION_OPTIONS)[number]
                        retentionMutation.mutate(next)
                      }}
                    >
                      {RETENTION_OPTIONS.map((value) => (
                        <option key={value} value={value}>
                          {value} 天
                        </option>
                      ))}
                    </select>
                    <Icon name="chevronDown" size={14} className="vn-select-icon" aria-hidden="true" />
                  </span>
                </div>
              </div>
            </section>
          </div>

          <aside className="vn-me__side">

            <section className="vn-panel" aria-labelledby="vn-me-security">
              <div className="vn-panel__head">
                <h2 id="vn-me-security">账号与安全</h2>
                {me.data?.email ? <span>{me.data.email}</span> : null}
              </div>
              <div className="vn-panel__body">
                <Link to="/app/me/password" className="vn-row">
                  <span className="vn-row__icon"><Icon name="lock" size={18} /></span>
                  <span className="vn-row__copy">
                    <span className="vn-row__label">登录密码</span>
                    <span className="vn-row__sub">定期更换，不与易班口令相同</span>
                  </span>
                  <Icon name="chevronRight" size={16} className="vn-row__chevron" />
                </Link>
                <Link
                  to={account ? '/app/me/account' : '/app/me/account/new'}
                  hash={
                    account && account.deleted_at !== null
                      ? 'restore'
                      : account
                        ? 'credentials'
                        : undefined
                  }
                  className="vn-row"
                >
                  <span className="vn-row__icon"><Icon name="key" size={18} /></span>
                  <span className="vn-row__copy">
                    <span className="vn-row__label">
                      {!account
                        ? '连接易班账号'
                        : account.deleted_at !== null
                          ? '恢复签到账号'
                          : '易班口令与资料'}
                    </span>
                    <span className="vn-row__sub">
                      {!account
                        ? '绑定后可管理易班口令与资料'
                        : account.deleted_at !== null
                          ? '恢复后可更新易班口令与资料'
                          : '在账号页更新、验证或改手机号'}
                    </span>
                  </span>
                  <Icon name="chevronRight" size={16} className="vn-row__chevron" />
                </Link>
                <button
                  type="button"
                  className="vn-row vn-row--button"
                  disabled={logoutMutation.isPending}
                  onClick={() => logoutMutation.mutate()}
                >
                  <span className="vn-row__icon"><Icon name="logout" size={18} /></span>
                  <span className="vn-row__copy">
                    <span className="vn-row__label">退出登录</span>
                    <span className="vn-row__sub">只退出这台设备</span>
                  </span>
                  <Icon name="chevronRight" size={16} className="vn-row__chevron" />
                </button>
                <button
                  type="button"
                  className="vn-row vn-row--button vn-row--danger"
                  onClick={(event) => {
                    setDeleteReturnFocus(event.currentTarget)
                    setDeleteError(null)
                    setDeleteOpen(true)
                  }}
                >
                  <span className="vn-row__icon"><Icon name="trash" size={18} /></span>
                  <span className="vn-row__copy">
                    <span className="vn-row__label">删除登录账号</span>
                    <span className="vn-row__sub">
                      删除后 7 天内可恢复；
                      <span className="vn-keep">需二次确认</span>
                    </span>
                  </span>
                  <Icon name="chevronRight" size={16} className="vn-row__chevron" />
                </button>
              </div>
            </section>

            <section className="vn-panel" aria-labelledby="vn-me-help">
              <div className="vn-panel__head">
                <h2 id="vn-me-help">常见问题</h2>
              </div>
              <div className="vn-panel__body vn-faq">
                <details>
                  <summary>签到是怎么进行的？<Icon name="chevronRight" size={16} aria-hidden="true" /></summary>
                  <p>到设定时间后，助手在可签到窗口内自动执行；结果会写进「记录」，失败时保留尝试次数与结果。</p>
                </details>
                <details>
                  <summary>为什么今天没有签上？<Icon name="chevronRight" size={16} aria-hidden="true" /></summary>
                  <p>常见原因有登录过期、平台超时、需要人工验证和窗口已关闭。今天页会给出下一步。</p>
                </details>
                <details>
                  <summary>验证码会被代填吗？<Icon name="chevronRight" size={16} aria-hidden="true" /></summary>
                  <p>不会。验证码需要本人完成，助手不识别、不代填、也不绕过。</p>
                </details>
                <details>
                  <summary>修改时间什么时候生效？<Icon name="chevronRight" size={16} aria-hidden="true" /></summary>
                  <p>保存后从下一天开始生效；当天仍按原来的设定执行。</p>
                </details>
              </div>
            </section>

            <p className="vn-me__aside-note">
              <span className="vn-sent">管理端看不到你的易班口令或完整手机号；</span>
              <span className="vn-sent">现场照片只对本人和管理员可见。</span>
            </p>
          </aside>
        </div>
      )}

      <ReauthDialog
        open={deleteOpen}
        onOpenChange={(open) => {
          setDeleteOpen(open)
          if (!open) setDeleteError(null)
        }}
        title="删除登录账号"
        description="会退出登录并删除账号与签到数据；7 天内可用邮箱与密码恢复。需要输入本站登录密码。"
        confirmLabel="删除登录账号"
        danger
        pending={deleteMutation.isPending}
        error={deleteError}
        returnFocusTo={deleteReturnFocus}
        onConfirm={(password) => {
          setDeleteError(null)
          deleteMutation.mutate(password)
        }}
      />
    </div>
  )
}

function monogram(name: string): string {
  const first = Array.from(name.trim())[0]
  return first ?? '我'
}
