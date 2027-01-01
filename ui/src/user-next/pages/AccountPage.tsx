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
import { ReadProgress } from '../components/RecoveryNotice'
import { Icon } from '@/components/ui/Icon'
import { Link, useNavigate } from '@tanstack/react-router'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Modal } from '@/components/ui/Modal'
import { notifySuccess } from '@/components/ui/toast'
import { PasswordReveal } from '@/features/me/PasswordReveal'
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
} from '@/features/me/display'
import { todayFacts } from '../lib/today'
import {
  ME_KEYS,
  useBusinessNow,
  useDiagnostics,
  useMyAccounts,
  useSchools,
  useSignStatus,
  useTimePref,
} from '@/features/me/queries'

type EditKind = 'remark' | 'credentials'
type ReauthKind = 'delete' | 'restore' | 'refresh'

const PHONE_INVALID = '手机号应为 11 位数字。'
const CURRENT_REQUIRED = '请输入本站登录密码。'

function authErrorText(error: unknown): string {
  if (error instanceof Error) {
    if (error.message === 'nothing to update') return '没有需要保存的修改。'
    if (error.message === 'missing current password') return CURRENT_REQUIRED
  }
  if (error instanceof ApiError) {
    if (error.status === 400) return '填写内容不合法，或缺少本站登录密码。'
    if (error.status === 403) return '密码不正确，或当前状态不允许这个操作。'
    if (error.status === 409) return '记录已被他人修改，请刷新后重试。'
    if (error.status === 429) return '尝试过多，请稍后再试。'
    if (error.status === 502) return '平台暂时不可用，请稍后再试。'
    if (error.status === 503) return '服务暂时不可用，请稍后再试。'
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

  const [reviewRefreshAt, setReviewRefreshAt] = useState<number | null>(null)
  const refreshReview = async () => {
    setReviewRefreshAt(null)
    const result = await accountsQuery.refetch()
    if (result.isSuccess) setReviewRefreshAt(result.dataUpdatedAt)
  }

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
  const [deletingPhoto, setDeletingPhoto] = useState(false)
  const [deletePhotoError, setDeletePhotoError] = useState<string | null>(null)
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
  const [editMore, setEditMore] = useState(false)
  const [editLocalError, setEditLocalError] = useState<string | null>(null)
  const noEdit = () => {
    setEditLocalError('没有需要保存的修改。')
    requestAnimationFrame(() => document.getElementById('un-no-edit')?.focus())
  }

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
  const now = useBusinessNow()
  const facts = todayFacts(account, now, pref, statusQuery, diagnosticsQuery)
  const active = account?.status === 'active' && !isDeleted
  const todayTone = facts.state === 'success' ? 'success' : active && facts.state === 'failed' ? 'failed' : 'quiet'
  const todayLabel = account && !active && (isDeleted || facts.state !== 'success')
    ? userStatusLabel(account.status, isDeleted)
    : (facts.stale ? '上次结果 · ' : '') + (active && facts.state === 'success' ? '已签到' : facts.label) +
      (facts.state === 'success' && facts.runAt ? ' · ' + formatClock(facts.runAt) : '')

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
    setEditMore(account.status !== 'credential_error')
    setEditKind(kind)
  }

  const openedFromHash = useRef(false)
  useEffect(() => {
    if (openedFromHash.current || !account) return
    const hash = window.location.hash
    if (hash !== '#credentials' && hash !== '#restore') return
    openedFromHash.current = true
    window.history.replaceState(null, '', window.location.pathname + window.location.search)
    if (hash === '#credentials' && !isDeleted) {
      openEdit('credentials')
      triggerRef.current = document.getElementById('un-account-credentials')
    }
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
    networkMode: 'always',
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
      closeEdit()
      notifySuccess(updated.status === 'pending' ? '已保存，等待重新审核' : '已保存')
      invalidateAccount()
    },
    onError: (error) => {
      if (error instanceof ApiError && error.status === 409) {
        closeEdit()
        setActionError('记录已被他人修改，已刷新；请重新打开编辑。')
        invalidateAccount()
        return
      }
      setActionError(authErrorText(error))
      requestAnimationFrame(() => document.getElementById('un-edit-error')?.focus())
    },
  })

  const pauseMutation = useMutation({
    networkMode: 'always',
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
    networkMode: 'always',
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
    onError: (error, { kind }) => {
      if (kind === 'restore' && error instanceof ApiError) {
        if (error.status === 409) {
          setReauthError('可能已超过 7 天恢复期或账号状态已变化，请重新查看账号，必要时联系管理员。')
          return
        }
        if (error.status === 403) {
          setReauthError('请核对本站登录密码。管理员删除的账号需联系管理员恢复。')
          return
        }
      }
      setReauthError(authErrorText(error))
    },
  })

  const verifyMutation = useMutation({
    networkMode: 'always',
    mutationFn: () => verifyAccount(account!.id),
    onSuccess: () => {
      setControlError(null)
      setVerifyOpen(true)
    },
    onError: (error) => setControlError(authErrorText(error)),
  })

  const personMutation = useMutation({
    networkMode: 'always',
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
    if (deletingPhoto || isDeleted) return
    setDeletePhotoError(null)
    setDeletingPhoto(true)
    try {
      await deletePhoto(photo.id)
      setPhotoToDelete(null)
      refreshPhotos()
      notifySuccess('照片已删除')
      requestAnimationFrame(() => document.getElementById('un-account-photos')?.focus())
    } catch (error) {
      setDeletePhotoError(authErrorText(error))
    } finally {
      setDeletingPhoto(false)
    }
  }

  if (accountsQuery.isPending) {
    return <ReadProgress label="正在读取签到账号" />
  }

  if (accountsQuery.isError) {
    const wasPending = account?.status === 'pending' && !isDeleted
    return (
      <div className="un-account vn-account">
        <header className="un-account__head">
          <Link className="un-page-back" to="/app/me">
            <Icon name="chevronLeft" size={16} /> 返回我的
          </Link>
          <h1 className="un-account__title">签到账号</h1>
        </header>
        {wasPending ? (
          <p className="un-account-hero__side">
            {displayName(account.name, account.phone_masked)} · 上次状态为待审核
          </p>
        ) : null}
        <div className="un-alert un-alert--danger" role="alert">
          {wasPending ? '刷新失败，暂时无法确认最新审核结果。请检查网络后重试。' : '账号读取失败。请检查网络后重试。'}
        </div>
        <button
          type="button"
          className="un-btn un-btn--secondary"
          style={{ marginTop: 16 }}
          disabled={accountsQuery.isFetching}
          onClick={wasPending ? refreshReview : () => void accountsQuery.refetch()}
        >
          {accountsQuery.isFetching ? '读取中…' : wasPending ? '刷新进度' : '重试'}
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
          <span className="un-account-empty__mark" aria-hidden="true"><Icon name="school" size={22} /></span>
          <div>
            <h2 className="un-account-empty__title">还没有签到账号</h2>
            <p className="un-account-empty__text">
              用易班手机号和口令确认学校，审核通过后启用自动签到。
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
  const identity = account.name?.trim() ? account.name + ' · ' + account.phone_masked : account.phone_masked
  const canPause = !isDeleted && (account.status === 'active' || isPaused)

  return (
    <div className="un-account vn-account un-settings">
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
        <div role="status" className="un-review-result">
          {reviewRefreshAt === accountsQuery.dataUpdatedAt ? (
            <>
              <Icon name="check" size={16} />
              {isDeleted ? '已刷新，账号已删除。' : account.status === 'pending'
                ? '已刷新，仍在等待审核。'
                : account.status === 'active'
                  ? '审核已通过。'
                  : '已刷新，当前状态为' + userStatusLabel(account.status) + '。'}
            </>
          ) : null}
        </div>
        {isDeleted && (
          <button type="button" className="un-row un-restore-row" onClick={() => openReauth('restore')}>
            <span className="un-row__label">恢复签到账号</span>
            <span className="un-row__value">需验证</span>
            <span className="un-row__sub">仅本人删除后 7 天内可自助恢复</span>
            <Icon name="chevronRight" size={16} className="un-row__chevron" />
          </button>
        )}
        {account.status === 'pending' && !isDeleted ? (
          <div className="un-review">
            <div>
              <h3>等待审核结果</h3>
              <p>审核通过前不会自动签到。无需再次提交，可稍后回来查看。</p>
            </div>
            <button
              type="button"
              className="un-btn un-btn--secondary"
              onClick={refreshReview}
              disabled={accountsQuery.isFetching}
              aria-busy={accountsQuery.isFetching}
            >
              <Icon name="refresh" size={16} />
              {accountsQuery.isFetching ? '刷新中…' : '刷新进度'}
            </button>
          </div>
        ) : (
          <dl className="vn-account__facts">
            <div>
              <dt>{isDeleted ? '账号' : '今天'}</dt>
              <dd className={'is-' + todayTone}>{todayLabel}</dd>
            </div>
            <div>
              <dt>下次执行</dt>
              <dd>{active ? facts.next : nextRunSummary(account.status, isDeleted, pref)}</dd>
            </div>
            <div>
              <dt>可签到窗口</dt>
              <dd>{pref?.window ? pref.window.start + '–' + pref.window.end : '—'}</dd>
            </div>
          </dl>
        )}
        {!isDeleted && (canPause || pausedByAdmin) && (
          <div className="un-account-tools">
            <Link to="/app/me/time" className="un-setting-time"><Icon name="clock" size={16} />设置签到时间</Link>
            <button type="button" className="un-row un-state-toggle"
              disabled={!canPause || pauseMutation.isPending}
              onClick={event => {
                pauseReturnFocus.current = event.currentTarget
                setPauseError(null)
                setPauseConfirmOpen(true)
              }}>
              <Icon name={isPaused ? 'rotateCcw' : 'pause'} size={16} />
              {pausedByAdmin ? '请联系管理员' : isPaused ? '恢复签到' : '暂停签到'}
              <span className="un-sr-only">，{account.status === 'active' ? '运行中' : userStatusLabel(account.status)}</span>
            </button>
          </div>
        )}
        {account.reject_reason ? (
          <p className="un-account-hero__reject">
            <strong>驳回理由：</strong>
            {account.reject_reason}
          </p>
        ) : null}
      </section>

      {actionError && !editKind ? (
        <div className="un-alert un-alert--danger un-account__alert" role="alert">
          {actionError}
        </div>
      ) : null}

      <div className="un-account__grid">
        <div className="un-account__main">
          <section className="un-section">
            <div className="un-section__head">
              <h2 className="un-section__title"><Icon name="user" size={17} />资料</h2>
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
                <span className="un-row__sub">用于区分账号，不影响审核</span>
                <Icon name="chevronRight" size={16} className="un-row__chevron" />
              </button>
              <button
                type="button"
                className="un-row"
                disabled={isDeleted}
                id="un-account-credentials"
                onClick={() => openEdit('credentials')}
              >
                <span className="un-row__label">易班口令与资料</span>
                <span className="un-row__value">{account.phone_masked}</span>
                <span className="un-row__sub">修改手机号、口令或机型</span>
                <Icon name="chevronRight" size={16} className="un-row__chevron" />
              </button>
            </div>
          </section>

          <section className="un-section">
            <div className="un-section__head">
              <h2 className="un-section__title"><Icon name="refresh" size={17} />设备</h2>
              <span className="un-section__hint">来自易班</span>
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
              <span className="un-row__value">重新读取</span>
              <span className="un-row__sub">同步机型和设备码，需验证密码</span>
              <Icon name="chevronRight" size={16} className="un-row__chevron" />
            </button>
          </section>

        </div>

        <aside className="un-account__rail">
          <section className="un-section un-account__controls">
            <div className="un-section__head">
              <h2 className="un-section__title"><Icon name="sliders" size={17} />签到控制</h2>
              <span className="un-section__hint">验证与查询</span>
            </div>
            <div className="un-rows">
              <button
                type="button"
                className="un-row"
                disabled={isDeleted || verifyMutation.isPending || personMutation.isPending}
                aria-busy={verifyMutation.isPending}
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
                <span className="un-row__sub">检查易班口令是否有效</span>
                <Icon name="chevronRight" size={16} className="un-row__chevron" />
              </button>
              <button
                type="button"
                className="un-row"
                disabled={isDeleted || personMutation.isPending || verifyMutation.isPending}
                aria-busy={personMutation.isPending}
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
                  {locationQuery.isPending ? '读取中…' : locationQuery.isError
                    ? '读取失败'
                    : locationQuery.data?.mode === 'fixed'
                      ? '固定位置'
                      : '自动定位'}
                </span>
                <span className="un-row__sub">
                  {locationQuery.isPending ? '正在确认定位方式' : locationQuery.isError
                    ? '暂时无法确认定位方式'
                    : locationQuery.data?.mode === 'fixed'
                      ? '使用已设置的位置'
                      : '按任务的定位规则处理'}
                </span>
              </div>
            </div>
            {controlError ? (
              <p className="un-account__inline-error" role="alert">{controlError}</p>
            ) : null}
          </section>
          <section className="un-section un-account-photos">
            <div className="un-section__head">
              <h2 tabIndex={-1} id="un-account-photos" className="un-section__title"><Icon name="camera" size={17} />现场照片</h2>
              <span className="un-section__hint">
                {photosQuery.isPending ? '读取中…' : photosQuery.isError ? '暂不可用' : photos.length + ' 张 · 审核可见'}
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
            {photosQuery.isPending ? <p className="un-section__foot" role="status">正在读取照片…</p> : photosQuery.isError ? (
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
                aria-busy={photoBusy}
                disabled={photoBusy || isDeleted}
                onClick={() => uploadRef.current?.click()}
              >
                <Icon name={photoBusy ? 'refresh' : 'plus'} size={20} />
                <span>{photoBusy ? '上传中…' : '添加第一张现场照片'}</span>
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
                      aria-label={'删除照片，' + monthDay(photo.created_at) + '上传'}
                      disabled={isDeleted || photoBusy}
                      onClick={() => {
                        triggerRef.current = document.activeElement as HTMLElement | null
                        setDeletePhotoError(null)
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
                  aria-busy={photoBusy}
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
              需要照片时，系统会从照片库选图提交签到。保留期可在「我的」调整。
            </p>
          </section>
          {!isDeleted && (
            <section className="un-section un-account-remove" aria-label="移除签到账号">
              <button
                type="button"
                className="un-row un-row--danger"
                onClick={() => openReauth('delete')}
              >
                <span className="un-row__label"><Icon name="trash" size={16} />删除签到账号</span>
                <span className="un-row__value">需验证</span>
                <span className="un-row__sub">
                  停止自动签到，7 天内可申请恢复
                </span>
                <Icon name="chevronRight" size={16} className="un-row__chevron" />
              </button>
            </section>
          )}
        </aside>
      </div>

      <Modal
        open={editKind !== null}
        onOpenChange={(open) => {
          if (!open && !updateMutation.isPending) closeEdit()
        }}
        title={editKind === 'credentials' ? '更新易班口令与资料' : '修改备注名'}
        description={
          editKind === 'credentials'
            ? account.status === 'credential_error'
              ? '填写当前易班口令，再用本站登录密码确认身份。更换手机号后需要重新审核。'
              : '只填写要修改的内容。除备注名外，其他修改需要验证本站登录密码。'
            : '备注名只用于显示，不会触发重新审核。'
        }
        className="un-dialog un-setting-dialog"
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
          data-kind={editKind}
          onInput={() => { setEditLocalError(null); setActionError(null) }}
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
                setEditLocalError(PHONE_INVALID)
                document.getElementById('uapp-edit-phone')?.focus()
                return
              }
              const needsAuth =
                trimmedPhone !== '' ||
                editPassword !== '' ||
                nextModel !== (account.phone_model ?? '')
              if (!needsAuth && !nameChanged) {
                noEdit()
                return
              }
              if (needsAuth && editCurrent === '') {
                setEditLocalError(CURRENT_REQUIRED)
                requestAnimationFrame(() => document.getElementById('uapp-edit-current')?.focus())
                return
              }
            } else if (!nameChanged) {
              noEdit()
              return
            }
            setEditLocalError(null)
            updateMutation.mutate({ kind: editKind })
          }}
        >
          {actionError ? (
            <p id="un-edit-error" className="un-field__error" role="alert" tabIndex={-1}>{actionError}</p>
          ) : null}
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
                    placeholder={account.status === 'credential_error' ? '输入当前易班口令' : '留空表示不修改'}
                    onChange={(event) => setEditPassword(event.target.value)}
                  />
                  <PasswordReveal label="易班口令" visible={showEditPassword} toggle={() => setShowEditPassword(v => !v)} />
                </div>
              </div>
              {editMore && (
                <>
                  <div className="un-field">
                    <label className="un-field__label" htmlFor="uapp-edit-phone">新的易班手机号</label>
                    <input
                      id="uapp-edit-phone"
                      aria-invalid={editLocalError === PHONE_INVALID || undefined}
                      aria-describedby={editLocalError === PHONE_INVALID ? 'un-phone-error' : undefined}
                      className="un-input"
                      type="tel"
                      inputMode="numeric"
                      value={editPhone}
                      placeholder="留空表示不修改"
                      onChange={(event) => setEditPhone(event.target.value)}
                    />
                    {editLocalError === PHONE_INVALID && <p id="un-phone-error" className="un-field__error" role="alert">{editLocalError}</p>}
                    {editPhone.trim() !== '' && editLocalError !== PHONE_INVALID && <p className="un-field__hint">更换手机号后需要重新审核。</p>}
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
                    <p className="un-field__hint">设备码请在「设备」中刷新。</p>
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
              )}
              <div className="un-field un-verify-current">
                <label className="un-field__label" htmlFor="uapp-edit-current"><Icon name="shield" size={15} />本站登录密码</label>
                <div className="un-field__control">
                  <input
                    id="uapp-edit-current"
                    aria-invalid={editLocalError === CURRENT_REQUIRED || undefined}
                    aria-describedby={editLocalError === CURRENT_REQUIRED ? 'un-edit-current-error' : undefined}
                    className="un-input"
                    type={showEditCurrent ? 'text' : 'password'}
                    autoComplete="current-password"
                    value={editCurrent}
                    placeholder={account.status === 'credential_error' ? '确认是你本人在操作' : '只改备注名时无需填写'}
                    onChange={(event) => setEditCurrent(event.target.value)}
                  />
                  <PasswordReveal label="本站登录密码" visible={showEditCurrent} toggle={() => setShowEditCurrent(v => !v)} />
                </div>
              </div>
              {editLocalError === CURRENT_REQUIRED ? (
                <p id="un-edit-current-error" className="un-field__error" role="alert">{editLocalError}</p>
              ) : null}
              {!editMore && (
                <button type="button" className="un-edit-more" onClick={() => {
                  setEditMore(true)
                  requestAnimationFrame(() => document.getElementById('uapp-edit-phone')?.focus())
                }}>
                  同时修改手机号、机型或备注名 <Icon name="chevronDown" size={16} />
                </button>
              )}
            </>
          ) : (
            <div className="un-field">
              <label className="un-field__label" htmlFor="uapp-edit-name">备注名</label>
              <input
                id="uapp-edit-name"
                autoFocus
                className="un-input"
                value={editName}
                maxLength={50}
                placeholder="留空显示为账号 + 手机尾号"
                onChange={(event) => setEditName(event.target.value)}
              />
            </div>
          )}
          {editLocalError && editLocalError !== CURRENT_REQUIRED && editLocalError !== PHONE_INVALID ? (
            <p id="un-no-edit" tabIndex={-1} className="un-field__error" role="alert">{editLocalError}</p>
          ) : null}
        </form>
      </Modal>

      <ReauthDialog
        open={reauthKind !== null}
        onOpenChange={(open) => {
          if (!open) closeReauth()
        }}
        target={identity}
        title={
          reauthKind === 'delete'
            ? '删除签到账号'
            : reauthKind === 'restore'
              ? '恢复签到账号'
              : '刷新设备'
        }
        description={
          reauthKind === 'delete'
            ? '会停止自动签到，不会删除本站登录账号。本人删除后，7 天内可申请恢复。'
            : reauthKind === 'restore'
              ? '仅本人删除后 7 天内可自助恢复。恢复后从下一次开始，不补签今天。'
              : '从易班读取最新设备信息。机型或设备码有变化时，会写回签到账号。'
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
        className="un-dialog un-setting-dialog"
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
        onOpenChange={open => { setPersonOpen(open); if (!open) setPersonName('') }}
        title="平台姓名"
        description="只显示本次读取结果，不保存到账号。"
        className="un-dialog un-setting-dialog"
        returnFocusTo={triggerRef.current}
        footer={
          <button type="button" className="un-btn un-btn--secondary" onClick={() => { setPersonOpen(false); setPersonName('') }}>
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
        onOpenChange={open => { if (!pauseMutation.isPending) setPauseConfirmOpen(open) }}
        title={isPaused ? '恢复签到？' : '暂停签到？'}
        description={
          isPaused
            ? '从下一次签到开始执行，今天已完成的记录不会改变。'
            : '暂停后，尚未开始的签到也会暂停。你可以随时恢复。'
        }
        returnFocusTo={pauseReturnFocus.current}
        className="un-dialog vn-dialog un-setting-dialog"
        footer={
          <>
            <button
              type="button"
              className="vn-btn vn-btn--secondary"
              disabled={pauseMutation.isPending}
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
        <p className="un-setting-target"><Icon name={isPaused ? 'rotateCcw' : 'pause'} size={18} />{identity}</p>
        <p className="vn-dialog__copy">
          账号资料、照片和历史记录都会保留。
        </p>
        {pauseError ? (
          <p className="vn-dialog__error" role="alert">{pauseError}</p>
        ) : null}
      </Modal>

      <Modal
        open={photoToDelete !== null}
        onOpenChange={(open) => {
          if (!open && !deletingPhoto) setPhotoToDelete(null)
        }}
        title="删除现场照片"
        description="删除后无法恢复。照片库为空时，需要照片的签到任务会跳过。"
        className="un-dialog un-setting-dialog"
        returnFocusTo={triggerRef.current}
        footer={
          <>
            <button type="button" className="un-btn un-btn--ghost" disabled={deletingPhoto} onClick={() => setPhotoToDelete(null)}>
              取消
            </button>
            <button
              type="button"
              className="un-btn un-btn--danger"
              disabled={deletingPhoto || isDeleted}
              aria-busy={deletingPhoto}
              onClick={() => { if (photoToDelete) void onDeletePhoto(photoToDelete) }}
            >
              {deletingPhoto ? '删除中…' : '删除照片'}
            </button>
          </>
        }
      >
        {photoToDelete && (
          <div className="un-setting-target is-danger">
            <img src={photoBytesPath(photoToDelete.id)} alt="即将删除的现场照片" />
            <span>{monthDay(photoToDelete.created_at)} 上传 · {photoToDelete.width} × {photoToDelete.height}</span>
          </div>
        )}
        {deletePhotoError && <p className="un-field__error" role="alert">{deletePhotoError}</p>}
      </Modal>
    </div>
  )
}
