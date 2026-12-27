/**
 * **功能**
 * 我的账号：身份、资料、设备、照片与控制。
 *
 * **归属**
 * user-next 页面层。取数与动作复用 features/me 的查询口径。
 *
 * **口径**
 * 一人一号；没有账号时给创建入口，不伪造控制台。
 * 改手机号/口令/机型需要本站口令；只改备注名不需要。
 * 删除是软删除，恢复与刷新设备同样要二次口令。
 */

import { useEffect, useRef, useState } from 'react'
import { Icon } from '@/components/ui/Icon'
import { Link, useNavigate } from '@tanstack/react-router'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Modal } from '@/components/ui/Modal'
import { notifySuccess } from '@/components/ui/toast'
import { ReauthDialog } from '@/features/me/ReauthDialog'
import {
  getAccountLocation,
  getPersonName,
  pauseAccount,
  refreshDevice,
  selfDeleteAccount,
  selfRestoreAccount,
  updateAccount,
  verifyAccount,
} from '@/lib/api/account'
import type { Account } from '@/lib/api/account'
import { ApiError } from '@/lib/api/client'
import { formatClock } from '@/lib/format'
import {
  deletePhoto,
  listAccountPhotos,
  photoBytesPath,
  uploadPhoto,
} from '@/lib/api/photo'
import type { Photo } from '@/lib/api/photo'
import {
  displayName,
  userStatusLabel,
  userStatusTone,
} from '@/lib/account-display'
import {
  nextRunSummary,
  photoUploadErrorText,
  todayKey,
} from '@/features/me/display'
import { windowEnded } from '../lib/today'
import {
  ME_KEYS,
  useDiagnostics,
  useMyAccounts,
  useSchools,
  useSignStatus,
  useTimePref,
} from '@/features/me/queries'

type EditKind = 'remark' | 'credentials'
type ReauthKind = 'delete' | 'restore' | 'refresh'

function authErrorText(error: unknown): string {
  if (error instanceof Error) {
    if (error.message === 'nothing to update') return '没有需要保存的修改。'
    if (error.message === 'missing current password') return '请输入本站登录密码。'
  }
  if (error instanceof ApiError) {
    if (error.status === 400) return '填写内容不合法，或缺少本站登录密码。'
    if (error.status === 403) return '密码不正确，或当前状态不允许这个操作。'
    if (error.status === 409) return '记录已被他人修改，请刷新后重试。'
    if (error.status === 429) return '尝试过多，请稍后再试。'
    if (error.status === 502) return '平台暂时不可用，请稍后再试。'
    if (error.status === 503) return '系统维护中，请稍后再试。'
    return '操作失败，请稍后重试。'
  }
  return '网络异常，请稍后重试。'
}

function verifyText(result: {
  ok: boolean
  code: string
  identity?: { university_name: string }
}): string {
  if (result.ok) {
    return result.identity
      ? '凭据有效 · ' + result.identity.university_name
      : '凭据有效'
  }
  switch (result.code) {
    case 'credential_invalid':
      return '易班账号或口令失效，请更新后再试。'
    case 'challenge':
      return '平台要求验证码或人工验证，请按平台提示处理。'
    case 'blocked':
      return '触发平台限制，暂时无法验证。'
    case 'device_unbound':
      return '设备未绑定，请刷新设备后再试。'
    case 'transient':
      return '平台暂时不可用，请稍后再试。'
    case 'rejected':
      return '平台拒绝了本次验证。'
    default:
      return '未知结果，请稍后再试。'
  }
}

function monogram(account: Account): string {
  const text = account.name.trim() || account.phone_masked.trim() || '易'
  return text.slice(0, 1)
}

function monthDay(value: string): string {
  const [, month, day] = value.slice(0, 10).split('-')
  return `${Number(month)}月${Number(day)}日`
}

function chipClass(tone: string): string {
  if (tone === 'success' || tone === 'danger' || tone === 'warning') {
    return 'un-chip un-chip--' + tone
  }
  return 'un-chip un-chip--blue'
}

export function AccountPage() {
  const navigate = useNavigate()
  const queryClient = useQueryClient()
  const accountsQuery = useMyAccounts()
  const schoolsQuery = useSchools()
  const accounts = accountsQuery.data?.items ?? []
  const live = accounts.find((item) => item.deleted_at === null) ?? null
  const deleted =
    live === null ? (accounts.find((item) => item.deleted_at !== null) ?? null) : null
  const account = live ?? deleted
  const isDeleted = account?.deleted_at !== null && account?.deleted_at !== undefined

  const [editKind, setEditKind] = useState<EditKind | null>(null)
  const [reauthKind, setReauthKind] = useState<ReauthKind | null>(null)
  const [actionError, setActionError] = useState<string | null>(null)
  const [controlError, setControlError] = useState<string | null>(null)
  const [pauseError, setPauseError] = useState<string | null>(null)
  const [reauthError, setReauthError] = useState<string | null>(null)
  const [verifyOpen, setVerifyOpen] = useState(false)
  const [personOpen, setPersonOpen] = useState(false)
  const [personName, setPersonName] = useState<string | null>(null)
  const [deviceMasked, setDeviceMasked] = useState<string | null>(null)
  const [photoBusy, setPhotoBusy] = useState(false)
  const [photoError, setPhotoError] = useState<string | null>(null)
  const [photoToDelete, setPhotoToDelete] = useState<Photo | null>(null)
  const [pauseConfirmOpen, setPauseConfirmOpen] = useState(false)
  const pauseReturnFocus = useRef<HTMLElement | null>(null)
  const triggerRef = useRef<HTMLElement | null>(null)
  const uploadRef = useRef<HTMLInputElement | null>(null)

  const [editName, setEditName] = useState('')
  const [editPhone, setEditPhone] = useState('')
  const [editPassword, setEditPassword] = useState('')
  const [editModel, setEditModel] = useState('')
  const [editCurrent, setEditCurrent] = useState('')
  const [showEditPassword, setShowEditPassword] = useState(false)
  const [showEditCurrent, setShowEditCurrent] = useState(false)
  const [editLocalError, setEditLocalError] = useState<string | null>(null)

  const photosQuery = useQuery({
    queryKey: ME_KEYS.photos(account?.id ?? 'none', 20),
    queryFn: () => listAccountPhotos(account!.id, { limit: 20 }),
    enabled: account !== null,
    staleTime: 0,
    retry: false,
  })
  const locationQuery = useQuery({
    queryKey: ['account-location', account?.id ?? 'none'],
    queryFn: () => getAccountLocation(account!.id),
    enabled: account !== null,
    staleTime: 0,
    retry: false,
  })

  const statusQuery = useSignStatus()
  const diagnosticsQuery = useDiagnostics()
  const prefQuery = useTimePref()
  const pref = prefQuery.data
  const schools = schoolsQuery.data ?? []
  const schoolName = account
    ? (schools.find((item) => item.id === account.school_id)?.name ?? '')
    : ''
  const photos = photosQuery.data?.items ?? []
  const todayItem = account && statusQuery.data
    ? (statusQuery.data.items.find((item) => item.account_id === account.id) ?? null)
    : null
  const diagnosticItem = account && diagnosticsQuery.data
    ? (diagnosticsQuery.data.items.find((item) => item.account_id === account.id) ?? null)
    : null
  /* 与「我的」页同一口径：当天已签成时「下次执行」必须指向明天。 */
  const signedToday =
    todayItem?.state === 'success' &&
    todayItem.run_at !== null &&
    todayKey(new Date(todayItem.run_at)) === todayKey(new Date())
  let todayTone = 'quiet'
  let todayLabel = '暂无记录'
  if (account && (isDeleted || account.status !== 'active')) {
    todayLabel = userStatusLabel(account.status, account.deleted_at !== null)
  } else if (todayItem) {
    if (todayItem.state === 'success') {
      todayTone = 'success'
      todayLabel = todayItem.run_at ? '已签到 · ' + formatClock(todayItem.run_at) : '已签到'
    } else if (todayItem.state === 'failed') {
      todayTone = 'failed'
      todayLabel = windowEnded(pref, new Date())
        ? '未完成，窗口已结束'
        : diagnosticItem?.next_retry_at
          ? '未完成，' + formatClock(diagnosticItem.next_retry_at) + ' 重试'
          : diagnosticItem?.suggestion === 're_arm'
            ? '未完成，需重新登录'
            : '未完成，等待重试'
    } else if (todayItem.state === 'skipped') {
      todayTone = 'warning'
      todayLabel = '未执行'
    } else if (todayItem.state === 'running') {
      todayLabel = '进行中'
    } else if (todayItem.state === 'pending') {
      todayTone = 'info'
      todayLabel = '排队中'
    }
  }

  const invalidateAccount = () => {
    void queryClient.invalidateQueries({ queryKey: ME_KEYS.accounts })
    void queryClient.invalidateQueries({ queryKey: ME_KEYS.signStatus })
    void queryClient.invalidateQueries({ queryKey: ME_KEYS.diagnostics })
  }

  const closeEdit = () => {
    setEditKind(null)
    setEditLocalError(null)
    setActionError(null)
    setEditPassword('')
    setEditCurrent('')
    setShowEditPassword(false)
    setShowEditCurrent(false)
  }

  const openEdit = (kind: EditKind) => {
    if (!account) return
    triggerRef.current = document.activeElement as HTMLElement | null
    setEditName(account.name)
    setEditPhone('')
    setEditPassword('')
    setEditModel(account.phone_model ?? '')
    setEditCurrent('')
    setShowEditPassword(false)
    setShowEditCurrent(false)
    setEditLocalError(null)
    setActionError(null)
    setEditKind(kind)
  }

  const openedFromHash = useRef(false)
  useEffect(() => {
    if (openedFromHash.current || !account) return
    const hash = window.location.hash
    if (hash !== '#credentials' && hash !== '#restore') return
    openedFromHash.current = true
    window.history.replaceState(null, '', window.location.pathname + window.location.search)
    if (hash === '#credentials' && !isDeleted) openEdit('credentials')
    if (hash === '#restore' && isDeleted) openReauth('restore')
    // openEdit/openReauth 依赖当前 account；只在账号首次可用时执行一次。
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [account, isDeleted])

  const closeReauth = () => {
    setReauthKind(null)
    setReauthError(null)
  }

  const openReauth = (kind: ReauthKind) => {
    triggerRef.current = document.activeElement as HTMLElement | null
    setReauthError(null)
    setActionError(null)
    setReauthKind(kind)
  }

  // 从深链或“易班口令与资料”进入时，焦点落在要改的口令上，而不是关闭键。
  useEffect(() => {
    if (editKind !== 'credentials') return
    const frame = requestAnimationFrame(() => {
      document.getElementById('uapp-edit-password')?.focus()
    })
    return () => cancelAnimationFrame(frame)
  }, [editKind])

  const updateMutation = useMutation({
    mutationFn: ({ kind }: { kind: EditKind }) => {
      if (!account) throw new Error('no account')
      const body: Record<string, string> = {
        expected_updated_at: account.updated_at,
      }
      const trimmedName = editName.trim()
      const nameChanged = trimmedName !== account.name
      if (kind === 'remark') {
        if (!nameChanged) throw new Error('nothing to update')
        body.name = trimmedName
      } else {
        if (nameChanged) body.name = trimmedName
        if (editPhone.trim() !== '') body.phone = editPhone.trim()
        if (editPassword !== '') body.password = editPassword
        const nextModel = editModel.trim()
        if (nextModel !== (account.phone_model ?? '')) body.phone_model = nextModel
        if (
          body.name === undefined &&
          !body.phone &&
          !body.password &&
          body.phone_model === undefined
        ) {
          throw new Error('nothing to update')
        }
        const needsAuth =
          body.phone !== undefined ||
          body.password !== undefined ||
          body.phone_model !== undefined
        if (needsAuth) {
          if (editCurrent === '') throw new Error('missing current password')
          body.current_password = editCurrent
        }
      }
      return updateAccount(account.id, body)
    },
    onSuccess: (updated) => {
      setActionError(null)
      setEditKind(null)
      notifySuccess(updated.status === 'pending' ? '已保存，等待重新审核' : '已保存')
      invalidateAccount()
    },
    onError: (error) => {
      if (error instanceof ApiError && error.status === 409) {
        setEditKind(null)
        setActionError('记录已被他人修改，已刷新；请重新打开编辑。')
        invalidateAccount()
        return
      }
      setActionError(authErrorText(error))
    },
  })

  const pauseMutation = useMutation({
    mutationFn: (paused: boolean) => pauseAccount(account!.id, { paused }),
    onSuccess: (_data, paused) => {
      setPauseError(null)
      setPauseConfirmOpen(false)
      notifySuccess(paused ? '已暂停签到' : '已恢复签到')
      invalidateAccount()
    },
    onError: (error) => setPauseError(authErrorText(error)),
  })

  const reauthMutation = useMutation({
    mutationFn: async ({ kind, password }: { kind: ReauthKind; password: string }) => {
      if (!account) throw new Error('no account')
      if (kind === 'delete') return selfDeleteAccount(account.id, password)
      if (kind === 'restore') return selfRestoreAccount(account.id, password)
      return refreshDevice(account.id, password)
    },
    onSuccess: (result, variables) => {
      setReauthError(null)
      setReauthKind(null)
      if (variables.kind === 'delete') {
        notifySuccess('账号已移除')
        invalidateAccount()
        void navigate({ to: '/app' })
        return
      }
      if (variables.kind === 'restore') {
        notifySuccess('已恢复签到账号')
        invalidateAccount()
        return
      }
      const device = result as { device_code_masked?: string }
      setDeviceMasked(device.device_code_masked ?? null)
      notifySuccess('设备已刷新')
      invalidateAccount()
    },
    onError: (error) => setReauthError(authErrorText(error)),
  })

  const verifyMutation = useMutation({
    mutationFn: () => verifyAccount(account!.id),
    onSuccess: () => {
      setControlError(null)
      setVerifyOpen(true)
    },
    onError: (error) => setControlError(authErrorText(error)),
  })

  const personMutation = useMutation({
    mutationFn: () => getPersonName(account!.id),
    onSuccess: (result) => {
      setControlError(null)
      setPersonName(result.person_name)
      setPersonOpen(true)
    },
    onError: (error) => setControlError(authErrorText(error)),
  })

  const refreshPhotos = () => {
    if (!account) return
    void queryClient.invalidateQueries({ queryKey: ME_KEYS.photosBase(account.id) })
  }

  const onUpload = async (file: File) => {
    setPhotoError(null)
    setPhotoBusy(true)
    try {
      await uploadPhoto(file)
      refreshPhotos()
      notifySuccess('照片已上传')
    } catch (error) {
      setPhotoError(photoUploadErrorText(error))
    } finally {
      setPhotoBusy(false)
      if (uploadRef.current) uploadRef.current.value = ''
    }
  }

  const onDeletePhoto = async (photo: Photo) => {
    setPhotoError(null)
    try {
      await deletePhoto(photo.id)
      refreshPhotos()
      notifySuccess('照片已删除')
    } catch (error) {
      setPhotoError(authErrorText(error))
    }
  }

  if (accountsQuery.isPending) {
    return (
      <div className="un-account vn-account" aria-busy="true">
        <div className="un-skeleton" style={{ width: 160, height: 36 }} />
        <div className="un-skeleton" style={{ width: '100%', height: 240, marginTop: 24 }} />
      </div>
    )
  }

  if (accountsQuery.isError) {
    return (
      <div className="un-account vn-account">
        <header className="un-account__head">
          <Link className="un-page-back" to="/app/me">
            <Icon name="chevronLeft" size={16} /> 返回我的
          </Link>
          <h1 className="un-account__title">签到账号</h1>
        </header>
        <div className="un-alert un-alert--danger" role="alert">
          账号读取失败。请检查网络后重试；这不是「没有账号」。
        </div>
        <button
          type="button"
          className="un-btn un-btn--secondary"
          style={{ marginTop: 16 }}
          onClick={() => void accountsQuery.refetch()}
        >
          重试
        </button>
      </div>
    )
  }

  if (!account) {
    return (
      <div className="un-account vn-account">
        <header className="un-account__head">
          <Link className="un-page-back" to="/app/me">
            <Icon name="chevronLeft" size={16} /> 返回我的
          </Link>
          <h1 className="un-account__title">签到账号</h1>
        </header>
        <section className="un-account-empty">
          <span className="un-account-empty__mark" aria-hidden="true">未</span>
          <div>
            <h2 className="un-account-empty__title">还没有签到账号</h2>
            <p className="un-account-empty__text">
              绑定易班后，每天在窗口内自动签到。只需要手机号和一次易班口令。
            </p>
            <div className="un-account__actions">
              <Link className="un-btn un-btn--primary" to="/app/me/account/new">
                连接易班账号
              </Link>
              <Link className="un-btn un-btn--ghost" to="/app">
                回到今天
              </Link>
            </div>
          </div>
        </section>
      </div>
    )
  }

  const isPaused = account.status === 'paused_user'
  const pausedByAdmin = account.status === 'paused_admin'
  const canPause = !isDeleted && (account.status === 'active' || isPaused)

  return (
    <div className="un-account vn-account">
      <header className="un-account__head vn-account__head">
        <Link className="un-page-back" to="/app/me">
          <Icon name="chevronLeft" size={16} /> 返回我的
        </Link>
        <h1 className="un-account__title">签到账号</h1>
      </header>

      <section className="un-account-hero" aria-label="账号身份">
        <span className="vn-avatar un-avatar un-avatar--xl un-account-hero__avatar un-shared-identity" aria-hidden="true">
          {monogram(account)}
        </span>
        <div className="un-account-hero__text">
          <h2 className="un-account-hero__name">
            {displayName(account.name, account.phone_masked)}
          </h2>
          <p className="un-account-hero__meta">
            {schoolName ? schoolName + ' · ' : ''}
            {account.phone_masked}
          </p>
          <p className="un-account-hero__dates">
            <span>{monthDay(account.updated_at)} 更新</span>
            <span aria-hidden="true"> · </span>
            <span>{monthDay(account.created_at)} 创建</span>
            {account.reviewed_at ? (
              <>
                <span aria-hidden="true"> · </span>
                <span>{monthDay(account.reviewed_at)} 审核</span>
              </>
            ) : null}
          </p>
        </div>
        <div className="un-account-hero__side">
          <span className={chipClass(userStatusTone(account.status, isDeleted))}>
            {isDeleted || account.status !== 'active' ? userStatusLabel(account.status, isDeleted) : '运行中'}
          </span>
        </div>
        {isDeleted ? (
          <>
            <p className="un-account-hero__note">可自助恢复，恢复后从下一次开始</p>
            <div className="un-account-hero__actions">
              <button
                type="button"
                className="un-btn un-btn--primary"
                onClick={() => openReauth('restore')}
              >
                恢复签到账号
              </button>
              <span>需要本站登录密码，不会补签今天</span>
            </div>
          </>
        ) : null}
        <dl className="vn-account__facts">
          <div>
            <dt>{isDeleted ? '账号' : '今天'}</dt>
            <dd className={'is-' + todayTone}>{todayLabel}</dd>
          </div>
          <div>
            <dt>下次执行</dt>
            <dd>{nextRunSummary(account.status, isDeleted, pref, signedToday)}</dd>
          </div>
          <div>
            <dt>可签到窗口</dt>
            <dd>{pref?.window ? pref.window.start + '–' + pref.window.end : '—'}</dd>
          </div>
        </dl>
        {account.reject_reason ? (
          <p className="un-account-hero__reject">
            <strong>驳回理由：</strong>
            {account.reject_reason}
          </p>
        ) : null}
      </section>

      {actionError ? (
        <div className="un-alert un-alert--danger un-account__alert" role="alert">
          {actionError}
        </div>
      ) : null}

      <div className="un-account__grid">
        <div className="un-account__main">
          <section className="un-section">
            <div className="un-section__head">
              <h2 className="un-section__title">资料</h2>
              <span className="un-section__hint">备注名不影响审核</span>
            </div>
            <div className="un-rows">
              <button
                type="button"
                className="un-row"
                disabled={isDeleted}
                onClick={() => openEdit('remark')}
              >
                <span className="un-row__label">备注名</span>
                <span className="un-row__value">
                  {account.name || '未设置'}
                </span>
                <span className="un-row__sub">只影响你自己的界面</span>
                <Icon name="chevronRight" size={16} className="un-row__chevron" />
              </button>
              <button
                type="button"
                className="un-row"
                disabled={isDeleted}
                onClick={() => openEdit('credentials')}
              >
                <span className="un-row__label">易班口令与资料</span>
                <span className="un-row__value">{account.phone_masked}</span>
                <span className="un-row__sub">手机号、口令与机型；保存后可能重审</span>
                <Icon name="chevronRight" size={16} className="un-row__chevron" />
              </button>
            </div>
          </section>

          <section className="un-section">
            <div className="un-section__head">
              <h2 className="un-section__title">设备</h2>
              <span className="un-section__hint">只读</span>
            </div>
            <dl className="un-pairs">
              <div>
                <dt>机型</dt>
                <dd>{account.phone_model || '未知'}</dd>
              </div>
              <div>
                <dt>设备码</dt>
                <dd>{deviceMasked ?? '刷新后读取'}</dd>
              </div>
            </dl>
            <button
              type="button"
              className="un-row"
              disabled={isDeleted}
              onClick={() => openReauth('refresh')}
            >
              <span className="un-row__label">刷新设备</span>
              <span className="un-row__value">从易班重新读取</span>
              <span className="un-row__sub">不修改账号资料；需要本站登录密码</span>
              <Icon name="chevronRight" size={16} className="un-row__chevron" />
            </button>
          </section>

        </div>

        <aside className="un-account__rail">
          <section className="un-section un-account__controls">
            <div className="un-section__head">
              <h2 className="un-section__title">控制</h2>
            </div>
            <div className="un-rows">
              <button
                type="button"
                className="un-row"
                disabled={!canPause || pausedByAdmin || pauseMutation.isPending}
                onClick={(event) => {
                  pauseReturnFocus.current = event.currentTarget
                  setPauseError(null)
                  setPauseConfirmOpen(true)
                }}
              >
                <span className="un-row__label">{isPaused ? '恢复签到' : '暂停签到'}</span>
                <span className="un-row__value">
                  {pauseMutation.isPending
                    ? '处理中…'
                    : isDeleted
                      ? '已移除'
                      : pausedByAdmin
                        ? '管理员暂停'
                        : isPaused
                          ? '已暂停'
                          : account.status === 'active'
                            ? '运行中'
                            : userStatusLabel(account.status)}
                </span>
                <span className="un-row__sub">
                  {isDeleted
                    ? '账号已移除，不能暂停'
                    : pausedByAdmin
                      ? '管理员暂停，请联系管理员'
                      : isPaused
                        ? '恢复后从下一次开始'
                        : account.status === 'active'
                          ? '暂停期间不签到'
                          : '账号可用后可暂停'}
                </span>
                <Icon name="chevronRight" size={16} className="un-row__chevron" />
              </button>
              <button
                type="button"
                className="un-row"
                disabled={isDeleted || verifyMutation.isPending}
                onClick={() => {
                  triggerRef.current = document.activeElement as HTMLElement | null
                  setControlError(null)
                  verifyMutation.mutate()
                }}
              >
                <span className="un-row__label">验证凭据</span>
                <span className="un-row__value">
                  {verifyMutation.isPending ? '检查中' : '检查'}
                </span>
                <span className="un-row__sub">只读验证，不修改账号</span>
                <Icon name="chevronRight" size={16} className="un-row__chevron" />
              </button>
              <button
                type="button"
                className="un-row"
                disabled={isDeleted || personMutation.isPending}
                onClick={() => {
                  triggerRef.current = document.activeElement as HTMLElement | null
                  setControlError(null)
                  personMutation.mutate()
                }}
              >
                <span className="un-row__label">查看平台姓名</span>
                <span className="un-row__value">
                  {personMutation.isPending ? '读取中' : '读取'}
                </span>
                <span className="un-row__sub">按需读取，不保存</span>
                <Icon name="chevronRight" size={16} className="un-row__chevron" />
              </button>
              <div className="un-row un-row--static">
                <span className="un-row__label">签到地点</span>
                <span className="un-row__value">
                  {locationQuery.isError
                    ? '读取失败'
                    : locationQuery.data?.mode === 'fixed'
                      ? '固定位置'
                      : '自动定位'}
                </span>
                <span className="un-row__sub">
                  {locationQuery.isError
                    ? '地点读取失败，可稍后重试'
                    : locationQuery.data?.mode === 'fixed'
                      ? '位置由管理员设置'
                      : '按设备当前位置签到'}
                </span>
              </div>
              <button
                type="button"
                className={'un-row' + (isDeleted ? '' : ' un-row--danger')}
                onClick={() => openReauth(isDeleted ? 'restore' : 'delete')}
              >
                <span className="un-row__label">{isDeleted ? '恢复签到账号' : '删除签到账号'}</span>
                <span className="un-row__value">{isDeleted ? '可自助恢复' : '需验证'}</span>
                <span className="un-row__sub">
                  {isDeleted ? '恢复后从下一次开始' : '停止签到，移出列表'}
                </span>
                <Icon name="chevronRight" size={16} className="un-row__chevron" />
              </button>
            </div>
            {controlError ? (
              <p className="un-account__inline-error" role="alert">{controlError}</p>
            ) : null}
          </section>
          <section className="un-section">
            <div className="un-section__head">
              <h2 className="un-section__title">现场照片</h2>
              <span className="un-section__hint">
                {photos.length} 张 · 审核可见
              </span>
            </div>
            <input
              ref={uploadRef}
              type="file"
              accept="image/png,image/jpeg"
              hidden
              onChange={(event) => {
                const file = event.target.files?.[0]
                if (file) void onUpload(file)
              }}
            />
            {photosQuery.isError ? (
              <div className="un-photos__error">
                <p>照片读取失败。</p>
                <button
                  type="button"
                  className="un-linkbtn"
                  onClick={() => void photosQuery.refetch()}
                >
                  重试
                </button>
              </div>
            ) : photos.length === 0 ? (
              <button
                type="button"
                className="un-photos__empty"
                disabled={photoBusy || isDeleted}
                onClick={() => uploadRef.current?.click()}
              >
                <span className="un-photos__empty-mark" aria-hidden="true">+</span>
                <span>添加第一张现场照片</span>
                <small>PNG / JPEG</small>
              </button>
            ) : (
              <div className="un-photos">
                {photos.map((photo) => (
                  <figure className="un-photos__tile" key={photo.id}>
                    <img src={photoBytesPath(photo.id)} alt="现场照片" />
                    <button
                      type="button"
                      className="un-photos__remove"
                      aria-label="删除照片"
                      disabled={isDeleted || photoBusy}
                      onClick={() => {
                        triggerRef.current = document.activeElement as HTMLElement | null
                        setPhotoToDelete(photo)
                      }}
                    >
                      删除
                    </button>
                  </figure>
                ))}
                <button
                  type="button"
                  className="un-photos__add"
                  disabled={photoBusy || isDeleted}
                  onClick={() => uploadRef.current?.click()}
                >
                  {photoBusy ? '上传中…' : '添加照片'}
                </button>
              </div>
            )}
            {photoError ? (
              <p className="un-field__error" role="alert">{photoError}</p>
            ) : null}
            <p className="un-section__foot">
              仅用于签到审核，保留期在「我的」里调整。
            </p>
          </section>
        </aside>
      </div>

      <Modal
        open={editKind !== null}
        onOpenChange={(open) => {
          if (!open) closeEdit()
        }}
        title={editKind === 'credentials' ? '更新易班口令与资料' : '修改备注名'}
        description={
          editKind === 'credentials'
            ? '改手机号、易班口令或机型需要填写本站登录密码；保存后可能需要重新审核。只改备注名不需要。'
            : '备注名只用于显示，不会触发重新审核。'
        }
        className="un-dialog"
        wide={editKind === 'credentials'}
        scrollBody={editKind === 'credentials'}
        returnFocusTo={triggerRef.current}
        footer={
          <>
            <button type="button" className="un-btn un-btn--ghost" disabled={updateMutation.isPending} onClick={closeEdit}>
              取消
            </button>
            <button
              type="submit"
              form="un-account-edit"
              className="un-btn un-btn--primary"
              disabled={updateMutation.isPending}
            >
              {updateMutation.isPending ? '保存中…' : '保存'}
            </button>
          </>
        }
      >
        <form
          id="un-account-edit"
          className="un-form"
          noValidate
          onSubmit={(event) => {
            event.preventDefault()
            if (updateMutation.isPending || editKind === null) return
            const trimmedPhone = editPhone.trim()
            const nextModel = editModel.trim()
            const nameChanged = editName.trim() !== account.name
            if (editKind === 'credentials') {
              if (trimmedPhone !== '' && !/^1[0-9]{10}$/.test(trimmedPhone)) {
                setEditLocalError('手机号应为 11 位数字。')
                return
              }
              const needsAuth =
                trimmedPhone !== '' ||
                editPassword !== '' ||
                nextModel !== (account.phone_model ?? '')
              if (!needsAuth && !nameChanged) {
                setEditLocalError('没有需要保存的修改。')
                return
              }
              if (needsAuth && editCurrent === '') {
                setEditLocalError('请输入本站登录密码。')
                return
              }
            } else if (!nameChanged) {
              setEditLocalError('没有需要保存的修改。')
              return
            }
            setEditLocalError(null)
            updateMutation.mutate({ kind: editKind })
          }}
        >
          {editKind === 'credentials' ? (
            <>
              <div className="un-field">
                <label className="un-field__label" htmlFor="uapp-edit-password">新的易班登录口令</label>
                <div className="un-field__control">
                  <input
                    id="uapp-edit-password"
                    className="un-input"
                    type={showEditPassword ? 'text' : 'password'}
                    autoComplete="new-password"
                    value={editPassword}
                    placeholder="留空表示不修改"
                    onChange={(event) => setEditPassword(event.target.value)}
                  />
                  <button
                    type="button"
                    className="un-field__reveal"
                    aria-label={showEditPassword ? '隐藏易班口令' : '显示易班口令'}
                    aria-pressed={showEditPassword}
                    onClick={() => setShowEditPassword((value) => !value)}
                  >
                    {showEditPassword ? '隐藏' : '显示'}
                  </button>
                </div>
              </div>
              <div className="un-field">
                <label className="un-field__label" htmlFor="uapp-edit-current">本站登录密码</label>
                <div className="un-field__control">
                  <input
                    id="uapp-edit-current"
                    className="un-input"
                    type={showEditCurrent ? 'text' : 'password'}
                    autoComplete="current-password"
                    value={editCurrent}
                    placeholder="修改凭据需要确认本人"
                    onChange={(event) => setEditCurrent(event.target.value)}
                  />
                  <button
                    type="button"
                    className="un-field__reveal"
                    aria-label={showEditCurrent ? '隐藏本站登录密码' : '显示本站登录密码'}
                    aria-pressed={showEditCurrent}
                    onClick={() => setShowEditCurrent((value) => !value)}
                  >
                    {showEditCurrent ? '隐藏' : '显示'}
                  </button>
                </div>
              </div>
              <div className="un-field">
                <label className="un-field__label" htmlFor="uapp-edit-phone">新的易班手机号</label>
                <input
                  id="uapp-edit-phone"
                  className="un-input"
                  type="tel"
                  inputMode="numeric"
                  value={editPhone}
                  placeholder="留空表示不修改"
                  onChange={(event) => setEditPhone(event.target.value)}
                />
              </div>
              <div className="un-field">
                <label className="un-field__label" htmlFor="uapp-edit-model">机型</label>
                <input
                  id="uapp-edit-model"
                  className="un-input"
                  value={editModel}
                  maxLength={64}
                  onChange={(event) => setEditModel(event.target.value)}
                />
                <p className="un-field__hint">机型不是设备码；设备码只能通过刷新设备读取。</p>
              </div>
              <div className="un-field">
                <label className="un-field__label" htmlFor="uapp-edit-name">备注名</label>
                <input
                  id="uapp-edit-name"
                  className="un-input"
                  value={editName}
                  maxLength={50}
                  placeholder="留空显示为账号 + 手机尾号"
                  onChange={(event) => setEditName(event.target.value)}
                />
              </div>
            </>
          ) : (
            <div className="un-field">
              <label className="un-field__label" htmlFor="uapp-edit-name">备注名</label>
              <input
                id="uapp-edit-name"
                className="un-input"
                value={editName}
                maxLength={50}
                placeholder="留空显示为账号 + 手机尾号"
                onChange={(event) => setEditName(event.target.value)}
              />
            </div>
          )}
          {editLocalError ? (
            <p className="un-field__error" role="alert">{editLocalError}</p>
          ) : null}
          {actionError ? (
            <p className="un-field__error" role="alert">{actionError}</p>
          ) : null}
        </form>
      </Modal>

      <ReauthDialog
        open={reauthKind !== null}
        onOpenChange={(open) => {
          if (!open) closeReauth()
        }}
        title={
          reauthKind === 'delete'
            ? '删除签到账号'
            : reauthKind === 'restore'
              ? '恢复签到账号'
              : '刷新设备'
        }
        description={
          reauthKind === 'delete'
            ? '停止签到并移出列表。需要输入本站登录密码。'
            : reauthKind === 'restore'
              ? '恢复后从下一次开始自动签到，不会补签今天。需要输入本站登录密码。'
              : '从易班重新读取设备信息，不修改账号。需要输入本站登录密码。'
        }
        confirmLabel={
          reauthKind === 'delete'
            ? '删除签到账号'
            : reauthKind === 'restore'
              ? '恢复签到账号'
              : '刷新设备'
        }
        pending={reauthMutation.isPending}
        error={reauthError}
        danger={reauthKind === 'delete'}
        returnFocusTo={triggerRef.current}
        onConfirm={(password) => {
          if (reauthKind === null) return
          setReauthError(null)
          reauthMutation.mutate({ kind: reauthKind, password })
        }}
      />

      <Modal
        open={verifyOpen}
        onOpenChange={setVerifyOpen}
        title="验证结果"
        className="un-dialog"
        returnFocusTo={triggerRef.current}
        footer={
          <button type="button" className="un-btn un-btn--secondary" onClick={() => setVerifyOpen(false)}>
            知道了
          </button>
        }
      >
        <p className="un-dialog__text">
          {verifyMutation.data ? verifyText(verifyMutation.data) : ''}
        </p>
      </Modal>

      <Modal
        open={personOpen}
        onOpenChange={setPersonOpen}
        title="平台姓名"
        description="只显示本次读取结果，不保存到账号。"
        className="un-dialog"
        returnFocusTo={triggerRef.current}
        footer={
          <button type="button" className="un-btn un-btn--secondary" onClick={() => setPersonOpen(false)}>
            关闭
          </button>
        }
      >
        <p className="un-dialog__person">
          {personName && personName.trim() !== '' ? personName : '平台没有返回姓名'}
        </p>
      </Modal>

      <Modal
        open={pauseConfirmOpen}
        onOpenChange={setPauseConfirmOpen}
        title={isPaused ? '恢复签到？' : '暂停签到？'}
        description={
          isPaused
            ? '恢复后从下一次签到开始执行；今天已完成的记录不会改变。'
            : '暂停期间不会自动签到（含尚未开始的窗口）；可以随时恢复。'
        }
        returnFocusTo={pauseReturnFocus.current}
        className="un-dialog vn-dialog"
        footer={
          <>
            <button
              type="button"
              className="vn-btn vn-btn--secondary"
              onClick={() => setPauseConfirmOpen(false)}
            >
              取消
            </button>
            <button
              type="button"
              className="vn-btn vn-btn--primary"
              disabled={pauseMutation.isPending}
              onClick={() => {
                setPauseError(null)
                pauseMutation.mutate(!isPaused)
              }}
            >
              {pauseMutation.isPending ? '处理中…' : isPaused ? '恢复签到' : '暂停签到'}
            </button>
          </>
        }
      >
        <p className="vn-dialog__copy">
          {isPaused
            ? '恢复后从下一次签到开始；资料、照片与记录都会保留。'
            : '资料、照片与记录都会保留。'}
        </p>
        {pauseError ? (
          <p className="vn-dialog__error" role="alert">{pauseError}</p>
        ) : null}
      </Modal>

      <Modal
        open={photoToDelete !== null}
        onOpenChange={(open) => {
          if (!open) setPhotoToDelete(null)
        }}
        title="删除现场照片"
        description="照片用于签到审核，删除后不可恢复。"
        className="un-dialog"
        returnFocusTo={triggerRef.current}
        footer={
          <>
            <button type="button" className="un-btn un-btn--ghost" onClick={() => setPhotoToDelete(null)}>
              取消
            </button>
            <button
              type="button"
              className="un-btn un-btn--danger"
              onClick={() => {
                const target = photoToDelete
                setPhotoToDelete(null)
                if (target) void onDeletePhoto(target)
              }}
            >
              删除照片
            </button>
          </>
        }
      >
        <p className="un-dialog__text">确定删除这张现场照片吗？</p>
      </Modal>
    </div>
  )
}
