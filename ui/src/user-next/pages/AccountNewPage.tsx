/**
 * **功能**
 * 新建签到账号：识别人、确认学校、补照片、提交审核四拍。
 *
 * **归属**
 * user-next 页面层：只做编排与展示；平台协议在 lib/api。
 *
 * **口径**
 * 识别口令只存在内存；不写 URL、不写 storage。
 * 识别失败可手动选学校，绝不把失败伪装成「没有账号」。
 * 提交后只承诺「待审核」，不给通过时长。
 */

import { useLayoutEffect, useRef, useState } from 'react'
import { ReadProgress } from '../components/RecoveryNotice'
import { Icon } from '@/components/ui/Icon'
import { Modal } from '@/components/ui/Modal'
import { useOnline } from '@/components/ui/ConnectionNotice'
import { Link, useBlocker } from '@tanstack/react-router'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { notifySuccess } from '@/components/ui/toast'
import {
  createAccount,
  detectAccount,
  type AccountDetectResult,
} from '@/lib/api/account'
import { ApiError } from '@/lib/api/client'
import { photoBytesPath, uploadPhoto } from '@/lib/api/photo'
import type { Photo } from '@/lib/api/photo'
import { detectErrorText, photoUploadErrorText } from '@/features/me/display'
import { ME_KEYS, useMyAccounts, useSchools } from '@/features/me/queries'

type Step = 1 | 2 | 3 | 'pending'

function createErrorText(error: unknown): string {
  if (error instanceof ApiError) {
    if (error.status === 409) {
      return '同校同号已有账号。如果刚删除过，请先到账号页恢复。'
    }
    if (error.status === 429) return '请求过多或容量不足，请稍后再试。'
    if (error.status === 503) return '系统维护中，请稍后再试。'
    if (error.status === 403) return '当前状态不能创建账号。'
    if (error.status === 400) return '资料不完整，请回到上一步检查。'
    return '提交失败，请稍后再试。'
  }
  return '网络异常，请稍后重试。'
}

function detectedSchoolId(result: AccountDetectResult | null): string {
  return result?.school?.id ?? ''
}

const STEP_LABELS: Record<1 | 2 | 3, string> = {
  1: '连接易班',
  2: '确认资料',
  3: '现场照片',
}

export function AccountNewPage() {
  const queryClient = useQueryClient()
  const accountsQuery = useMyAccounts()
  const online = useOnline()
  const [receipt, setReceipt] = useState<'unknown' | 'empty' | null>(null)
  const unconfirmed = receipt === 'unknown'

  const [step, setStep] = useState<Step>(1)
  const [phone, setPhone] = useState('')
  const [password, setPassword] = useState('')
  const [showPassword, setShowPassword] = useState(false)
  const [detected, setDetected] = useState<AccountDetectResult | null>(null)
  const [schoolId, setSchoolId] = useState('')
  const [schoolQuery, setSchoolQuery] = useState('')
  const [manual, setManual] = useState(false)
  const schoolsQuery = useSchools(manual)
  const [name, setName] = useState('')
  const [phoneModel, setPhoneModel] = useState('')
  const [photo, setPhoto] = useState<Photo | null>(null)
  const [photoBusy, setPhotoBusy] = useState(false)
  const [dragOver, setDragOver] = useState(false)
  const [invalidField, setInvalidField] = useState<'phone' | 'password' | null>(null)
  const [error, setError] = useState<string | null>(null)
  const fileRef = useRef<HTMLInputElement | null>(null)

  const heading = useRef<HTMLHeadingElement>(null)
  const search = useRef<HTMLInputElement>(null)
  const errorRef = useRef<HTMLDivElement>(null)
  useLayoutEffect(() => {
    if (error) errorRef.current?.scrollIntoView({ block: 'nearest' })
  }, [error])

  const previousStep = useRef(step)
  useLayoutEffect(() => {
    if (step === previousStep.current) return
    previousStep.current = step
    window.scrollTo(0, 0)
    heading.current?.focus({ preventScroll: true })
  }, [step])

  const schools = schoolsQuery.data ?? []
  const filteredSchools = schools.filter((school) => {
    const term = schoolQuery.trim().toLowerCase()
    if (term === '') return true
    return (
      school.name.toLowerCase().includes(term) ||
      school.code.toLowerCase().includes(term)
    )
  })
  const selectedSchool = manual ? filteredSchools.find((school) => school.id === schoolId) : detected?.school
  const schoolTabStop = selectedSchool
    ? schoolId
    : (filteredSchools[0]?.id ?? '')
  const live =
    accountsQuery.data?.items.find((item) => item.deleted_at === null) ?? null

  const detectMutation = useMutation({
    networkMode: 'always',
    mutationFn: () => detectAccount({ phone: phone.trim(), password }),
    onSuccess: (result) => {
      setDetected(result)
      setSchoolId(detectedSchoolId(result))
      setPhoneModel(result.device_model)
      setManual(result.school === null)
      setSchoolQuery('')
      setShowPassword(false)
      setError(null)
      setStep(2)
    },
    onError: (err) => setError(err instanceof ApiError ? detectErrorText(err)
      : '连接中断，未能识别账号。可重新识别，或手动选择学校。'),
  })

  const createMutation = useMutation({
    networkMode: 'always',
    mutationFn: () => {
      if (schoolId === '') throw new Error('missing school')
      return createAccount({
        school_id: schoolId,
        phone: phone.trim(),
        password,
        ...(name.trim() !== '' ? { name: name.trim() } : {}),
        ...(phoneModel.trim() !== ''
          ? { phone_model: phoneModel.trim() }
          : {}),
        confirm_defaults:
          detected !== null &&
          !manual &&
          schoolId === detectedSchoolId(detected) &&
          phoneModel.trim() === (detected.device_model ?? '').trim(),
      })
    },
    onSuccess: () => {
      setError(null)
      setPassword('')
      setStep('pending')
      void queryClient.invalidateQueries({ queryKey: ME_KEYS.accounts })
    },
    onError: (err) => {
      if (!(err instanceof ApiError) || (err.status >= 500 && err.status !== 503)) setReceipt('unknown')
      else setError(createErrorText(err))
    },
  })

  // 口令只留在表单内存。导航取消时保留当前步骤，过期回登录不拦截。
  const dirty = step !== 'pending' && !live && !!(phone || password || name || photo || step !== 1)
  const blocker = useBlocker({
    shouldBlockFn: ({ current, next }) => dirty && current.pathname !== next.pathname && next.pathname !== '/login',
    withResolver: true,
    enableBeforeUnload: () => dirty,
  })
  const sending = photoBusy || createMutation.isPending
  const checking = unconfirmed && accountsQuery.isFetching
  const checkResult = async () => {
    if (checking || !online) return
    const result = await accountsQuery.refetch({ cancelRefetch: false })
    if (!result.isSuccess) return
    if (result.data.items.some(item => item.deleted_at === null)) setPassword('')
    else setReceipt('empty')
  }

  useLayoutEffect(() => {
    if (!dirty && blocker.status === 'blocked') blocker.reset()
  }, [dirty, blocker])

  useLayoutEffect(() => {
    if (!receipt) return
    window.scrollTo(0, 0)
    heading.current?.focus({ preventScroll: true })
  }, [receipt, live?.id])

  const onPickPhoto = async (file: File) => {
    if (sending || !online) return
    if (fileRef.current) fileRef.current.value = ''
    if (file.type !== 'image/png' && file.type !== 'image/jpeg') {
      setError('仅支持 PNG / JPEG 照片。')
      return
    }
    setError(null)
    setPhotoBusy(true)
    try {
      const uploaded = await uploadPhoto(file)
      setPhoto(uploaded)
      notifySuccess('照片已上传')
    } catch (err) {
      setError(photoUploadErrorText(err))
    } finally {
      setPhotoBusy(false)
    }
  }

  const validateCredentials = (): boolean => {
    if (phone.length !== 11) {
      setInvalidField('phone')
      setError('请输入 11 位易班手机号。')
      document.getElementById('uapp-new-phone')?.focus()
      return false
    }
    if (password === '') {
      setInvalidField('password')
      setError('请输入易班登录口令。')
      document.getElementById('uapp-new-password')?.focus()
      return false
    }
    setInvalidField(null)
    setError(null)
    return true
  }

  const alert = error && !invalidField ? (
    <div ref={errorRef} id="binding-error" className="un-alert un-alert--danger un-newacct__error" role="alert">
      {error}
    </div>
  ) : null

  if (accountsQuery.isPending && step !== 'pending') {
    return <ReadProgress label="正在核对已有账号" />
  }

  if (accountsQuery.isError && !dirty && !live && step !== 'pending') {
    return (
      <div className="un-newacct vn-newacct">
        <header className="un-newacct__head">
          <Link className="un-page-back" to="/app/me/account">
            <Icon name="chevronLeft" size={16} /> 返回账号
          </Link>
          <h1 className="un-newacct__title">添加签到账号</h1>
        </header>
        <div className="un-alert un-alert--danger" role="alert">
          暂时读不到账号信息。请检查网络，再试一次。
        </div>
        <button
          type="button"
          className="un-btn un-btn--secondary"
          style={{ marginTop: 16 }}
          onClick={() => void accountsQuery.refetch()}
          disabled={accountsQuery.isFetching || !online}
          aria-busy={accountsQuery.isFetching}
        >
          {accountsQuery.isFetching ? '读取中…' : '重试'}
        </button>
      </div>
    )
  }

  if (live !== null && step !== 'pending') {
    return (
      <div className="un-newacct vn-newacct">
        <header className="un-newacct__head">
          <Link className="un-page-back" to="/app/me/account">
            <Icon name="chevronLeft" size={16} /> 返回账号
          </Link>
          <h1 className="un-newacct__title" tabIndex={-1} ref={heading}>
            {unconfirmed ? '已查到签到账号' : '已经连接过一个账号'}
          </h1>
          <p className="un-newacct__lede">
            {unconfirmed ? '无需重复提交。请查看现有账号，核对资料和审核进度。'
              : '每人可以连接一个签到账号。要更换学校或手机号，请先查看现有账号。'}
          </p>
        </header>
        <div className="un-newacct__exists">
          <p className="un-newacct__exists-name">
            {live.name || live.phone_masked}
          </p>
          <p className="un-newacct__exists-meta">
            {live.phone_masked} · 创建于 {live.created_at.slice(0, 10)}
          </p>
          <div className="un-newacct__actions">
            <Link className="un-btn un-btn--primary" to="/app/me/account">
              查看现有账号
            </Link>
            <Link className="un-btn un-btn--ghost" to="/app/me">
              返回我的
            </Link>
          </div>
        </div>
      </div>
    )
  }

  return (
    <div className="un-newacct vn-newacct">
      <header className="un-newacct__head">
        <Link className="un-page-back" to="/app/me/account">
          <Icon name="chevronLeft" size={16} /> 返回账号
        </Link>
        <h1 ref={heading} tabIndex={-1} className="un-newacct__title">
          {unconfirmed ? '核对提交结果' : step === 'pending'
            ? '已提交审核'
            : step === 1
              ? '添加签到账号'
              : step === 2
                ? '确认账号资料'
                : '补充现场照片'}
        </h1>
        <p className="un-newacct__lede">
          {unconfirmed ? '本页会保留你填写的资料。' : step === 1
            ? '口令会加密保存，管理员无法查看。'
            : step === 2
              ? '请核对学校。备注名和机型可以留空。'
              : step === 3
                ? '照片选填，提交后也可以补充。'
                : '接下来可以在「我的」里查看审核进度。'}
        </p>
      </header>

      {step !== 'pending' && !unconfirmed ? (
        <ol className="un-steps" aria-label="新建账号步骤">
          {([1, 2, 3] as const).map((n) => {
            const state = n === step ? 'is-current' : n < step ? 'is-done' : ''
            return (
              <li
                key={n}
                className={'un-steps__item ' + state}
                aria-current={n === step ? 'step' : undefined}
              >
                <span className="un-steps__bar" aria-hidden="true" />
                <span className="un-steps__num">
                  {n < step ? <><Icon name="check" size={15} /><span className="un-sr-only">已完成</span></> : n}
                </span>
                <span className="un-steps__label">{STEP_LABELS[n]}</span>
              </li>
            )
          })}
        </ol>
      ) : null}

      {step === 1 ? (
        <div className="un-newacct__grid">
          <form
            className="un-newacct__form"
            noValidate
            onSubmit={(event) => {
              event.preventDefault()
              if (!online || detectMutation.isPending || !validateCredentials()) return
              detectMutation.mutate()
            }}
          >
            <div className="un-field">
              <label className="un-field__label" htmlFor="uapp-new-phone">
                易班手机号
              </label>
              <input
                id="uapp-new-phone"
                className="un-input"
                type="tel"
                inputMode="numeric"
                autoComplete="tel"
                value={phone}
                placeholder="请输入 11 位易班手机号"
                aria-invalid={invalidField === 'phone'}
                aria-describedby="binding-phone-hint"
                readOnly={detectMutation.isPending}
                onChange={(event) => {
                  setInvalidField(null)
                  setError(null)
                  setPhone(event.target.value.replace(/\D/g, '').slice(0, 11))
                }}
              />
              <p id="binding-phone-hint" className={invalidField === 'phone' ? 'un-field__error' : 'un-sr-only'}>
                {invalidField === 'phone' ? error : '填写你在易班登录时使用的手机号。'}
              </p>
            </div>
            <div className="un-field">
              <label className="un-field__label" htmlFor="uapp-new-password">
                易班登录口令
              </label>
              <div className="un-field__control">
                <input
                  id="uapp-new-password"
                  className="un-input"
                  type={showPassword ? 'text' : 'password'}
                  autoComplete="new-password"
                  value={password}
                  placeholder="请输入易班口令"
                  readOnly={detectMutation.isPending}
                  aria-invalid={invalidField === 'password'}
                  aria-describedby="binding-password-hint"
                  onChange={(event) => {
                    setInvalidField(null)
                    setError(null)
                    setPassword(event.target.value)
                  }}
                />
                <button
                  type="button"
                  className="un-field__reveal"
                  aria-label={showPassword ? '隐藏易班口令' : '显示易班口令'}
                  aria-pressed={showPassword}
                  onClick={() => setShowPassword((value) => !value)}
                >
                  <Icon key={String(showPassword)} name={showPassword ? 'eyeOff' : 'eye'} size={18} />
                </button>
              </div>
              <p id="binding-password-hint" className={invalidField === 'password' ? 'un-field__error' : 'un-field__hint'}>
                {invalidField === 'password' ? error : '请输入易班口令，注意与本站密码区分。'}
              </p>
            </div>
            {alert}
            <div className="un-newacct__actions">
              <button
                type="submit"
                className="un-btn un-btn--primary"
                disabled={!online || detectMutation.isPending}
                aria-busy={detectMutation.isPending}
              >
                {detectMutation.isPending ? '识别中…' : '识别我的账号'}
                <Icon name={detectMutation.isPending ? 'refresh' : 'arrowRight'} size={16} />
              </button>
              <button
                type="button"
                className="un-btn un-btn--ghost"
                disabled={detectMutation.isPending || phone.length !== 11 || password === ''}
                onClick={() => {
                  if (!validateCredentials()) return
                  setDetected(null)
                  setShowPassword(false)
                  setSchoolQuery('')
                  setPhoneModel('')
                  setManual(true)
                  setSchoolId('')
                  setStep(2)
                }}
              >
                手动选择学校
              </button>
            </div>
          </form>

          <aside className="un-newacct__aside">
            <h2><Icon name="shield" size={18} /> 连接前须知</h2>
            <p>核对学校和机型后，再提交审核。</p>
            <p>识别失败时，可手动选择学校。</p>
          </aside>
        </div>
      ) : null}

      {step === 2 ? (
        <div className="un-newacct__grid">
          <form
            className="un-newacct__form"
            noValidate
            onSubmit={(event) => {
              event.preventDefault()
              setError(null)
              if (!selectedSchool || !schoolId) {
                setError('请选择学校。')
                search.current?.focus()
                return
              }
              setStep(3)
            }}
          >
            {detected ? (
              <div className="un-detected">
                <span className="un-detected__mark" aria-hidden="true">
                  {detected.person_name?.trim().slice(0, 1) || '易'}
                </span>
                <div>
                  <p className="un-detected__name">
                    {detected.person_name?.trim() || '平台账号'}
                  </p>
                  <p className="un-detected__meta">
                    {detected.university_name} · 平台识别结果
                  </p>
                </div>
              </div>
            ) : null}

            <div className="un-field">
              <label
                className="un-field__label"
                htmlFor={!manual && detected?.school ? undefined : 'uapp-school-search'}
              >
                学校
              </label>
              {!manual && detected?.school ? (
                <div className="un-school-current">
                  <span>
                    <strong>{detected.school.name}</strong>
                    <small>平台识别</small>
                  </span>
                  <button
                    type="button"
                    className="un-linkbtn"
                    onClick={() => {
                      setManual(true)
                      setSchoolId('')
                      setSchoolQuery('')
                      requestAnimationFrame(() => search.current?.focus())
                    }}
                  >
                    换一所
                  </button>
                </div>
              ) : (
                <>
                  <input
                    ref={search}
                    id="uapp-school-search"
                    aria-invalid={!!error}
                    aria-describedby={error ? 'binding-error' : undefined}
                    className="un-input"
                    value={schoolQuery}
                    placeholder="搜索学校名或编码"
                    onChange={(event) => {
                      setSchoolQuery(event.target.value)
                      setSchoolId('')
                      setError(null)
                    }}
                  />
                  {alert}
                  {schoolsQuery.isPending ? (
                    <p className="un-field__hint">正在读取学校…</p>
                  ) : schoolsQuery.isError ? (
                    <p className="un-field__hint">
                      学校读取失败。
                      <button
                        type="button"
                        className="un-linkbtn"
                        disabled={!online || schoolsQuery.isFetching}
                        onClick={() => void schoolsQuery.refetch()}
                      >
                        {schoolsQuery.isFetching ? '读取中…' : '重试'}
                      </button>
                    </p>
                  ) : schools.length === 0 ? (
                    <p role="status" className="un-field__hint">暂时没有可选学校，请联系管理员确认是否已开放。</p>
                  ) : filteredSchools.length === 0 ? (
                    <div className="un-school-empty">
                      <span role="status">没有匹配的学校。试试全名或编码。</span>
                      <button type="button" className="un-linkbtn" onClick={() => {
                        setSchoolQuery('')
                        setError(null)
                        search.current?.focus()
                      }}>清空搜索</button>
                    </div>
                  ) : (
                    <div
                      className="un-school-list"
                      role="radiogroup"
                      aria-label="学校"
                      onKeyDown={(event) => {
                        if (!['ArrowDown', 'ArrowRight', 'ArrowUp', 'ArrowLeft'].includes(event.key)) return
                        event.preventDefault()
                        const list = Array.from(
                          event.currentTarget.querySelectorAll<HTMLButtonElement>('[role="radio"]'),
                        )
                        const current = list.indexOf(document.activeElement as HTMLButtonElement)
                        if (current < 0) return
                        const step = event.key === 'ArrowDown' || event.key === 'ArrowRight' ? 1 : -1
                        const next = (current + step + list.length) % list.length
                        list[next].focus()
                        setError(null)
                        setSchoolId(filteredSchools[next].id)
                      }}
                    >
                      {filteredSchools.map((school) => (
                        <button
                          key={school.id}
                          type="button"
                          role="radio"
                          aria-checked={schoolId === school.id}
                          tabIndex={schoolTabStop === school.id ? 0 : -1}
                          className={
                            schoolId === school.id
                              ? 'un-school-option is-selected'
                              : 'un-school-option'
                          }
                          onClick={() => {
                            setSchoolId(school.id)
                            setError(null)
                          }}
                        >
                          <span className="un-school-option__name">
                            {school.name}
                          </span>
                          <span className="un-school-option__code">
                            {school.code}
                          </span>
                          <span className="un-school-option__mark" aria-hidden="true">
                            {schoolId === school.id ? '已选' : ''}
                          </span>
                        </button>
                      ))}
                    </div>
                  )}
                </>
              )}
            </div>

            <div className="un-field">
              <label className="un-field__label" htmlFor="uapp-new-name">
                备注名（选填）
              </label>
              <input
                id="uapp-new-name"
                className="un-input"
                value={name}
                maxLength={50}
                placeholder="例如：宿舍账号"
                onChange={(event) => setName(event.target.value)}
              />
              <p className="un-field__hint">只影响你自己的界面显示。</p>
            </div>

            <div className="un-field">
              <label className="un-field__label" htmlFor="uapp-new-model">
                机型（选填）
              </label>
              <input
                id="uapp-new-model"
                className="un-input"
                value={phoneModel}
                maxLength={64}
                placeholder="平台未返回时填写"
                onChange={(event) => setPhoneModel(event.target.value)}
              />
              <p className="un-field__hint">
                填写手机型号，无需输入设备码。
              </p>
            </div>

            <div className="un-newacct__actions">
              <button
                type="button"
                className="un-btn un-btn--ghost"
                onClick={() => { setError(null); setStep(1) }}
              >
                上一步
              </button>
              <button type="submit" className="un-btn un-btn--primary">
                继续 <Icon name="arrowRight" size={16} />
              </button>
            </div>
          </form>

          <aside className="un-newacct__aside">
            <h2><Icon name="school" size={18} /> 核对学校</h2>
            <p>签到会按所选学校的安排执行。学校有误时，请重新选择。</p>
            <p>易班姓名仅用于本次核对，不会写入账号资料。</p>
          </aside>
        </div>
      ) : null}

      {step === 3 && unconfirmed ? (
        <section className="un-check-receipt" aria-labelledby="check-receipt-title">
          <span className="un-newacct__pending-mark"><Icon name="clock" size={24} /></span>
          <div>
            <h2 id="check-receipt-title" role="status">还没收到提交结果</h2>
            <p>资料可能已经送达。先查一下账号，避免重复提交。</p>
            <p className="un-check-receipt__account">{selectedSchool?.name} · {phone.slice(0, 3)}****{phone.slice(-4)}</p>
          </div>
          {accountsQuery.isError && !checking && <p role="alert">还没能核对结果。请检查网络后再试。</p>}
          <button type="button" className="un-btn un-btn--primary" disabled={!online || checking}
            onClick={() => void checkResult()} aria-busy={checking}>
            <Icon name="refresh" size={16} />{checking ? '核对中…' : '核对提交结果'}
          </button>
        </section>
      ) : step === 3 ? (
        <div className="un-newacct__grid un-newacct__grid--photo">
          <div className="un-newacct__form">
            <input
              ref={fileRef}
              type="file"
              accept="image/png,image/jpeg"
              hidden
              onChange={(event) => {
                const file = event.target.files?.[0]
                if (file) void onPickPhoto(file)
              }}
            />
            <button
              type="button"
              className={
                photo
                  ? 'un-photo-pick has-photo'
                  : dragOver
                    ? 'un-photo-pick is-over'
                    : 'un-photo-pick'
              }
              disabled={!online || sending}
              aria-busy={photoBusy}
              onClick={() => fileRef.current?.click()}
              onDragOver={(event) => {
                event.preventDefault()
                setDragOver(true)
              }}
              onDragLeave={() => setDragOver(false)}
              onDrop={(event) => {
                event.preventDefault()
                setDragOver(false)
                const file = event.dataTransfer.files?.[0]
                if (file) void onPickPhoto(file)
              }}
            >
              {photo ? (
                <>
                  <img
                    className="un-photo-pick__img"
                    src={photoBytesPath(photo.id)}
                    alt="已上传的现场照片"
                  />
                  <span className="un-photo-pick__label">{photoBusy ? '上传中…' : '再上传一张'}</span>
                </>
              ) : (
                <>
                  <Icon name={photoBusy ? 'refresh' : 'camera'} size={28} />
                  <span className="un-photo-pick__label">
                    {photoBusy
                      ? '上传中…'
                      : dragOver
                        ? '松开以上传'
                        : '选择照片或拖到这里'}
                  </span>
                  <span className="un-photo-pick__hint">
                    PNG / JPEG · 需要照片时，系统会选图用于签到
                  </span>
                </>
              )}
            </button>
            <p className="un-newacct__quiet">
              {photo ? '再次上传会保留之前的照片，可在「签到账号」里管理。' : '缺少照片时，需要照片的任务可能会跳过。保留期可在「我的」调整。'}
            </p>

            {receipt === 'empty' && <p role="status" className="un-newacct__quiet">还没查到已绑定的账号。资料已保留，可以再次提交。</p>}
            {alert}
            <div className="un-newacct__actions">
              <button
                type="button"
                className="un-btn un-btn--ghost"
                onClick={() => { setError(null); setReceipt(null); setStep(2) }}
                disabled={sending}
              >
                上一步
              </button>
              <button
                type="button"
                className="un-btn un-btn--primary"
                disabled={!online || sending}
                aria-busy={createMutation.isPending}
                onClick={() => {
                  if (!selectedSchool) {
                    setStep(2)
                    setManual(true)
                    setError('学校信息已变化，请重新选择学校。')
                    return
                  }
                  setError(null)
                  setReceipt(null)
                  createMutation.mutate()
                }}
              >
                {createMutation.isPending ? '提交中…' : photo ? '提交审核' : '跳过照片，直接提交'}
              </button>
            </div>
          </div>

          <aside className="un-newacct__aside">
            <h2><Icon name="school" size={18} /> 即将提交</h2>
            <p><strong>{selectedSchool?.name}</strong><br />{phone.slice(0, 3)}****{phone.slice(-4)}</p>
            <p>提交后不能撤回，请核对学校和手机号。</p>
          </aside>
        </div>
      ) : null}

      <Modal
        open={blocker.status === 'blocked' && dirty}
        onOpenChange={open => { if (!open) blocker.reset?.() }}
        className="un-dialog vn-dialog un-setting-dialog"
        title={sending ? '正在发送资料' : '离开账号绑定？'}
        description={sending ? '请求已经发出，请留在这里等候结果。'
          : unconfirmed ? '还未确认提交结果。离开后请先到「签到账号」核对，避免重复提交。'
            : '离开后将清空本页填写的资料和口令。'}
        footer={<>
          <button type="button" className="vn-btn vn-btn--primary" onClick={() => blocker.reset?.()}>
            {sending || unconfirmed ? '留在本页' : '继续填写'}
          </button>
          {!sending && <button type="button" className="vn-btn vn-btn--secondary" onClick={() => blocker.proceed?.()}>
            {unconfirmed ? '离开此页' : '放弃填写'}
          </button>}
        </>}
      >
        <p className="un-setting-target">
          <Icon name={sending ? 'clock' : 'school'} size={18} />
          {unconfirmed ? '核对提交结果' : step !== 'pending' && STEP_LABELS[step]} · {photo ? '已上传的照片会保留' : '第 ' + step + ' 步，共 3 步'}
        </p>
      </Modal>

      {step === 'pending' ? (
        <div className="un-newacct__pending">
          <span className="un-newacct__pending-mark">
            <Icon name="check" size={24} />
          </span>
          <div>
            <h2 className="un-newacct__pending-title">资料已经在审核队列里</h2>
            <p className="un-newacct__pending-text">
              审核通过后才会启用自动签到。你可以关闭页面，无需再次提交。
            </p>
            <div className="un-newacct__actions">
              <Link className="un-btn un-btn--primary" to="/app/me/account">
                查看账号 <Icon name="arrowRight" size={16} />
              </Link>
              <Link className="un-btn un-btn--ghost" to="/app">
                回到今天
              </Link>
            </div>
          </div>
        </div>
      ) : null}
    </div>
  )
}
