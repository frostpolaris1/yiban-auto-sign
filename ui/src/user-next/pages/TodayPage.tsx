/**
 * **功能**
 * 用户端「今天」页：把 Sign Ledger 设计层接到真实接口上。
 *
 * **归属**
 * user-next 页面层。视觉一律来自 ../ledger（由 ui/lab/product 同源复制）；
 * 本文件只做数据映射与动作接线，不改标记与类名。
 *
 * **口径**
 * 生命周期优先于当天状态：待审核、已驳回、已暂停、凭据失效各自有明确文案，
 * 不冒充「等待签到」。时刻、窗口、尝试次数全部来自 sign-status 与 diagnostics。
 */

import { useEffect, useRef, useState, type MouseEvent as ReactMouseEvent } from 'react'
import { useNavigate } from '@tanstack/react-router'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { Modal } from '@/components/ui/Modal'
import { Icon } from '@/components/ui/Icon'
import { notifySuccess } from '@/components/ui/toast'
import { pauseAccount, signAccount } from '@/lib/api/account'
import { ApiError } from '@/lib/api/client'
import { displayName } from '@/lib/account-display'
import { formatClock } from '@/lib/format'
import { calendarDayTone, schoolLabel, todayKey, weekdayLabel } from '@/features/me/display'
import {
  ME_KEYS,
  useAnnouncement,
  useBusinessNow,
  useDiagnostics,
  useMyAccounts,
  useSchools,
  useSignCalendar,
  useSignStatus,
  useTimePref,
} from '@/features/me/queries'
import { pauseErrorText, signErrorText } from '../lib/errors'
import { todayFacts } from '../lib/today'
import { recoveryFor } from '../lib/recovery'
import { RecoveryNotice, ReadFailure, ReadProgress } from '../components/RecoveryNotice'
import { BindingGuide } from '../components/BindingGuide'
import { LedgerToday, type FlowRow, type TodayCopy } from '../ledger/Today'
import type { Account, Day, LedgerState, FailureKind, DayStatus } from '../ledger/types'

function shiftDay(key: string, delta: number): string {
  const [y, m, d] = key.split('-').map(Number)
  const date = new Date(Date.UTC(y, m - 1, d))
  date.setUTCDate(date.getUTCDate() + delta)
  return date.toISOString().slice(0, 10)
}

function clockOfTotal(total: number): string {
  return String(Math.floor(total / 60)).padStart(2, '0') + ':' + String(total % 60).padStart(2, '0')
}

export function TodayPage() {
  const queryClient = useQueryClient()
  const navigate = useNavigate()
  const accountsQuery = useMyAccounts()
  const schoolsQuery = useSchools()
  const timePrefQuery = useTimePref()
  const [retryVersion, setRetryVersion] = useState(0)
  const fast = retryVersion > 0
  const [refreshedAt, setRefreshedAt] = useState<number | null>(null)
  useEffect(() => {
    if (refreshedAt === null) return
    const timer = window.setTimeout(() => setRefreshedAt(null), 2000)
    return () => window.clearTimeout(timer)
  }, [refreshedAt])
  const signStatusQuery = useSignStatus(fast)
  const diagnosticsQuery = useDiagnostics(fast)
  const now = useBusinessNow()
  const today = todayKey(now)
  const calendarQuery = useSignCalendar(shiftDay(today, -29), today)
  const announcementQuery = useAnnouncement()
  const [announcementDismissed, setAnnouncementDismissed] = useState(false)
  const [helpOpen, setHelpOpen] = useState(false)
  const [evidenceOpen, setEvidenceOpen] = useState(false)
  const helpReturnFocus = useRef<HTMLElement | null>(null)
  const evidenceReturnFocus = useRef<HTMLElement | null>(null)

  const items = accountsQuery.data?.items ?? []
  const liveAccounts = items.filter((item) => item.deleted_at === null)
  const anomaly = liveAccounts.length > 1
  const account = liveAccounts[0] ?? null
  const deleted = items.find((item) => item.deleted_at !== null) ?? null
  const current = account ?? deleted
  const timePref = timePrefQuery.data
  const facts = todayFacts(current, now, timePref, signStatusQuery, diagnosticsQuery)
  const { state: todayState, diagnostic: diagnosticItem, closed } = facts
  // 轮询收到不同回执后同步刷新首页周历，避免明细成功、同日圆点仍显示漏签。
  const receipt = current && !facts.stale && (todayState === 'success' || todayState === 'failed')
    ? [current.id, today, todayState, facts.runAt].join('/') : null
  const lastReceipt = useRef(receipt)
  const refreshWeek = calendarQuery.refetch
  useEffect(() => {
    if (!receipt) return
    if (lastReceipt.current !== null && lastReceipt.current !== receipt) void refreshWeek()
    lastReceipt.current = receipt
  }, [receipt, refreshWeek])
  // 轮询可能先于账号列表看到口令失效或暂停。每次新报告最多补读一次列表。
  const refreshAccounts = accountsQuery.refetch
  useEffect(() => {
    if (account?.id && facts.reportedStatus && account.status !== facts.reportedStatus) {
      void refreshAccounts({ cancelRefetch: false })
    }
  }, [account?.status, account?.id, facts.reportedStatus, refreshAccounts, signStatusQuery.dataUpdatedAt])

  // 管理员暂停先于账号列表到达时，立即收起自助恢复入口。
  const adminPaused = current?.status === 'paused_admin' ||
    (current?.status === 'paused_user' && facts.reportedStatus === 'paused_admin' && !facts.stale)
  const attempts = diagnosticItem?.attempts ?? null
  const suggestion = !anomaly && current?.status === 'active' && current.deleted_at === null
    ? diagnosticItem?.suggestion ?? null : null

  const chosenText = (() => {
    if (!timePref?.window || timePref.offset_min === null || timePref.offset_min === undefined) return null
    const [hour, minute] = timePref.window.start.split(':').map(Number)
    return clockOfTotal(hour * 60 + minute + timePref.offset_min)
  })()
  const actualText = formatClock(facts.runAt)
  const nextRetryText = formatClock(facts.retryAt)
  const estimatedText = formatClock(timePref?.estimated ?? null)
  const hasRetryAt = !!facts.futureRetry
  const attemptKey = [current?.id, current?.status, today, todayState, facts.runAt].join('/')
  const windowText = timePref?.window ? timePref.window.start + '–' + timePref.window.end : ''

  const signMutation = useMutation({
    networkMode: 'always',
    mutationFn: ({ id }: { id: string; key: string }) => signAccount(id),
    onError: error => {
      if (error instanceof ApiError && error.status === 409) {
        void signStatusQuery.refetch()
        void diagnosticsQuery.refetch()
        if (error.code === 'conflict') void refreshAccounts()
      }
    },
    onSuccess: () => {
      setRetryVersion((version) => version + 1)
      void queryClient.invalidateQueries({ queryKey: ME_KEYS.signStatus })
      void queryClient.invalidateQueries({ queryKey: ME_KEYS.diagnostics })
    },
  })

  const resumeMutation = useMutation({
    networkMode: 'always',
    mutationFn: ({ id }: { id: string; key: string }) => pauseAccount(id, { paused: false }),
    onError: error => {
      if (error instanceof ApiError && (error.status === 409 || error.status === 403)) void refreshAccounts()
    },
    onSuccess: async () => {
      notifySuccess('已恢复签到')
      await queryClient.invalidateQueries({ queryKey: ME_KEYS.accounts })
      void queryClient.invalidateQueries({ queryKey: ME_KEYS.signStatus })
      void queryClient.invalidateQueries({ queryKey: ME_KEYS.diagnostics })
    },
  })

  // 每次手动重试成功后加快轮询一分钟；再次成功时重新计时，离页自动清理。
  useEffect(() => {
    if (!retryVersion) return
    const timer = window.setTimeout(() => setRetryVersion(0), 60_000)
    return () => window.clearTimeout(timer)
  }, [retryVersion])

  if (accountsQuery.isPending) {
    return <ReadProgress label="正在读取今天的签到信息" />
  }

  if (accountsQuery.isError) {
    return (
      <div className="d-container d-today-page sl-page">
        <ReadFailure title="账号读取失败" body="暂时无法确认今天的签到结果。请检查网络，稍后重新读取。"
          busy={accountsQuery.isFetching} retry={() => void accountsQuery.refetch()} />
      </div>
    )
  }

  const announcement = announcementQuery.data
  const showAnnouncement =
    !announcementDismissed && announcement !== undefined && announcement.text.trim() !== ''

  /* ---------- 账本视图的状态映射 ---------- */
  const fail: FailureKind = (() => {
    if (current?.status === 'credential_error') return 'auth'
    if (todayState !== 'failed') return 'auth'
    if (closed) return 'missed'
    if (suggestion === 'contact_admin') return 'captcha'
    return 'timeout'
  })()

  const lifecycle = !current
    ? 'empty'
    : current.deleted_at !== null
      ? 'deleted'
      : current.status === 'pending'
        ? 'pending'
        : current.status === 'rejected'
          ? 'rejected'
          : current.status === 'paused_user' || current.status === 'paused_admin'
            ? 'paused'
            : 'live'

  const ledgerState: LedgerState =
    todayState === 'success' && (lifecycle === 'live' || lifecycle === 'paused')
      ? 'signed' : todayState === 'failed' && lifecycle === 'live' ? 'failed' : 'waiting'
  const submitted = signMutation.isSuccess && signMutation.variables.key === attemptKey
  const signError = signMutation.isError && signMutation.variables.key === attemptKey ? signMutation.error : null
  const conflict = signError instanceof ApiError && signError.status === 409 ? signError.code
    : signError && (!(signError instanceof ApiError) || (signError.status >= 500 && signError.status !== 503))
      ? 'unconfirmed' : null
  const recovery = current && !anomaly && (lifecycle === 'live' || lifecycle === 'paused')
    ? recoveryFor(adminPaused ? 'paused_admin' : current.status, facts, suggestion, submitted, conflict)
    : null
  const actionError = signError && recovery?.action === 'retry'
    ? signErrorText(signError)
    : resumeMutation.isError && resumeMutation.variables.key === attemptKey && recovery?.action === 'resume'
      ? pauseErrorText(resumeMutation.error) : null
  const dialVisible = lifecycle === 'live' && ledgerState !== 'waiting' && actualText !== '—' &&
    !!windowText && !!chosenText && !facts.stale && !facts.needsCheck &&
    (!recovery || fail === 'missed' || (recovery.action === 'retry' && !hasRetryAt))
  const stageTone = recovery?.tone ?? (lifecycle === 'deleted' ? 'muted' : undefined)
  const advice = recovery?.body ?? ''

  const copy: TodayCopy = (() => {
    if (lifecycle === 'deleted') {
      return {
        label: '账号已删除',
        time: null,
        timeSub: null,
        evidence: '账号已移除，不会执行签到；自助恢复后从下一次开始。',
        nextSummary: '恢复后继续',
        failTitle: '账号已删除',
        failBody: '账号已移除，今天不会签到。恢复后从下一次签到开始，不补今天。',
        failNote: '仅本人删除后 7 天内可自助恢复',
        failAction: '去恢复账号',
      }
    }
    if (lifecycle === 'pending') {
      return {
        label: '账号正在审核',
        time: null,
        timeSub: null,
        evidence: '审核通过后自动开始签到，不需要重复提交。',
        nextSummary: '通过后自动开始',
      }
    }
    if (lifecycle === 'rejected') {
      return {
        label: '审核未通过',
        time: null,
        timeSub: null,
        evidence: '审核未通过时不执行签到；修改资料后可重新提交。',
        nextSummary: '修改资料后重新提交',
        failTitle: '账号资料未通过审核',
        failBody: '审核未通过，自动签到未启用。修改资料后重新提交即可。',
        failNote: '驳回理由在账号详情里',
        failAction: '去修改资料',
      }
    }
    if (recovery) {
      const signed = todayState === 'success'
      const paused = adminPaused ? '管理员已暂停' : '已暂停'
      return {
        label: lifecycle === 'paused' ? (signed ? '今日已签到 · ' : '') + paused
          : current?.status === 'credential_error' && !signed ? '口令失效'
          : conflict ? '正在核对' : submitted ? '等待回执'
          : todayState === 'pending' && facts.retryAt ? '上次未签上' : facts.label,
        time: signed && actualText !== '—' ? actualText : null,
        timeSub: signed ? '北京时间' : null,
        evidence: advice, nextSummary: recovery.next,
        badge: recovery.badge, badgeTone: recovery.tone,
      }
    }
    if (todayState === 'success') {
      return {
        label: facts.label,
        time: actualText !== '—' ? actualText : null,
        timeSub: '北京时间',
        evidence:
          attempts !== null && attempts > 1
            ? '第 ' + attempts + ' 次尝试成功，回执已保存。'
            : attempts === 1 ? '首次尝试成功，回执已保存。' : '签到成功，回执已保存。',
        nextSummary: facts.next,
      }
    }
    if (todayState === 'failed') {
      // 多账号异常由上方处理方式说明，不能代选一个账号执行写操作。
      return {
        label: facts.label, failTitle: facts.needsCheck ? facts.label : '本次签到未成功', failBody: '请先联系管理员核对签到账号。',
        failNote: '暂时无法重试', failAction: '查看今日记录', nextSummary: '待确认',
      }
    }
    const evidence = {
      pending: '任务已排队，尚未开始执行。',
      running: '任务正在执行，结果会在这里更新。',
      skipped: '今天的任务已跳过，详情请查看记录。',
      empty: '尚未收到今天的任务安排。',
      unknown: '暂时无法确认今天的任务状态。',
      loading: '正在读取今天的签到状态。',
      error: '未能读取今天的签到状态，请重试。',
    }[todayState]
    return {
      label: facts.label, time: null, timeSub: null, evidence,
      nextSummary: facts.next,
    }
  })()

  const flowClock = formatClock(now.toISOString())
  const dialNow = todayState === 'success' ? actualText : flowClock
  const dialExpected = estimatedText !== '—' ? estimatedText : chosenText ?? undefined

  const ledgerAccount: Account | undefined = current
    ? {
        name: displayName(current.display_name, current.phone_masked),
        school: schoolLabel(schoolsQuery.data, schoolsQuery.isError, current.school_id),
        phone: current.phone_masked,
        status: current.status,
        preferred: chosenText ?? '—',
        window: windowText || '—',
      }
    : undefined

  // 今天只认当天的实时结果。轮询和日历异步更新时，周卡与连续天数共用这一判断。
  const calendarByDay = new Map((calendarQuery.data?.days ?? []).map(day => [day.day, day]))
  const statusFor = (key: string): DayStatus => {
    if (key === today) {
      if (todayState === 'success') return 'signed'
      if (facts.needsCheck) return 'pending'
      if (todayState === 'skipped') return 'skipped'
      if (todayState === 'failed') return closed ? 'missed' : 'pending'
      return todayState === 'empty' ? 'none' : 'pending'
    }
    const row = calendarByDay.get(key)
    if (key > today || row?.future) return 'future'
    const tone = calendarDayTone(row)
    if (tone === 'danger') return 'missed'
    if (tone === 'success') return 'signed'
    if (tone === 'warning') return 'skipped'
    return tone
  }
  const weekDays: Day[] = Array.from({ length: 7 }, (_, index) => {
    const key = shiftDay(today, index - 6)
    const [, m, d] = key.split('-').map(Number)
    const status = statusFor(key)
    return {
      key,
      month: m,
      date: d,
      weekday: weekdayLabel(key),
      fullDate: m + ' 月 ' + d + ' 日',
      status,
      time: key === today && (todayState === 'running' || todayState === 'pending')
        ? facts.label : key === today && actualText !== '—' ? actualText : null,
      isToday: key === today,
    }
  })

  const flowRows: FlowRow[] = (() => {
    const rows: FlowRow[] = []
    const start = timePref?.window?.start
    const end = timePref?.window?.end
    if (start) {
      rows.push({ time: start, title: '签到窗口开启', detail: '', tone: 'muted' })
    }
    if (lifecycle !== 'live' && lifecycle !== 'paused') {
      if (end) rows.push({ time: end, title: '可签到窗口截止', detail: '今日不执行签到', tone: 'muted' })
      return rows
    }
    if (todayState === 'pending' && facts.retryAt) {
      rows.push({ time: nextRetryText, title: hasRetryAt ? '计划自动重试' : '原计划重试',
        detail: hasRetryAt ? '等待执行' : '等待新回执', tone: 'pending', current: true })
    } else if (facts.needsCheck) {
      rows.push({ time: actualText, title: '签到结果待核对', detail: '请到易班核对', tone: 'muted', current: true })
    } else if (todayState === 'failed') {
      rows.push({
        time: actualText,
        title: attempts !== null && attempts > 0 ? '第 ' + attempts + ' 次尝试失败' : '签到失败',
        detail: submitted ? '已再次提交，结果待确认' : '任务时间 · ' + (recovery?.badge ?? '请查看记录'),
        tone: 'danger',
        current: true,
      })
      /* 只有后端给了真实重试时刻才排这一行；没有就只写到窗口截止，不编时刻。 */
      if (facts.retryAt && !closed && !submitted && !conflict) {
        rows.push({ time: nextRetryText, title: hasRetryAt ? '计划自动重试' : '原计划重试',
          detail: hasRetryAt ? '窗口内继续尝试' : '计划时间已过，结果待确认', tone: 'pending' })
      }
    } else if (todayState === 'success') {
      rows.push({
        time: actualText,
        title: '签到完成',
        detail: attempts !== null ? '第 ' + attempts + ' 次尝试成功' : '已收到成功回执',
        tone: 'success',
        current: true,
      })
    } else {
      rows.push({ time: '—', title: copy.label, detail: recovery ? '' : copy.evidence ?? '', tone: 'muted' })
    }
    if (end) {
      rows.push({
        time: end,
        title: '签到窗口截止',
        detail: '',
        tone: 'muted',
      })
    }
    return rows
  })()

  const streakDays = (() => {
    // 今天尚未签成时从昨天开始，跳过尾部没有任务的日期。
    let streak = 0
    for (let offset = 0; offset < 30; offset += 1) {
      const status = statusFor(shiftDay(today, -offset))
      if (status === 'signed') streak += 1
      else if (offset > 0 && (streak > 0 || status !== 'none')) break
    }
    return streak
  })()

  const showRecords = () => void navigate({ to: '/app/history', search: { day: today } })
  const showAttempts = () => {
    evidenceReturnFocus.current = document.activeElement as HTMLElement | null
    setEvidenceOpen(true)
  }
  const refreshing = recovery?.action === 'refresh' && (signStatusQuery.isFetching || diagnosticsQuery.isFetching)
  const actionBusy = signMutation.isPending || resumeMutation.isPending || refreshing
  const onAction = () => {
    if (!current || actionBusy) return
    const target = { id: current.id, key: attemptKey }
    switch (recovery?.action) {
      case 'credentials':
        void navigate({ to: '/app/me/account', hash: 'credentials' })
        break
      case 'admin':
        helpReturnFocus.current = document.activeElement as HTMLElement | null
        setHelpOpen(true)
        break
      case 'retry':
        signMutation.mutate(target)
        break
      case 'resume':
        resumeMutation.mutate(target)
        break
      case 'refresh':
        setRefreshedAt(null)
        void Promise.all([signStatusQuery.refetch(), diagnosticsQuery.refetch()]).then(([status, diagnostics]) => {
          const refreshed = todayFacts(current, new Date(), timePref, status, diagnostics)
          if (status.isSuccess && !refreshed.stale && refreshed.state !== 'unknown') {
            if (conflict === 'unconfirmed' && refreshed.diagnostic) signMutation.reset()
            // 反馈留在刷新按钮内，不让全局提示跟到回执页、盖住移动顶栏。
            setRefreshedAt(status.dataUpdatedAt)
          }
        })
        break
      default:
        showRecords()
    }
  }

  const openHelp = (event: ReactMouseEvent<HTMLButtonElement>) => {
    helpReturnFocus.current = event.currentTarget
    setHelpOpen(true)
  }

  const binding = !anomaly && (lifecycle === 'empty' || lifecycle === 'pending' || lifecycle === 'rejected')
    ? lifecycle : null

  const tail = (current?.phone_masked ?? '').slice(-4)
  const tailLabel = tail ? '账号尾号 ' + tail : '账号信息'
  const helpCopy = anomaly
    ? {
        description: '先把「发现多个签到账号」和' + tailLabel + ' 发给部署方管理员；不要发送易班口令。',
        body: '多个账号同时存在时，系统不会猜测要签哪一个；处理前不会自动签到。',
      }
    : {
        description: '通过学校或班级提供的联系方式找到签到助手管理员。不要发送密码、口令或验证码。',
        body: adminPaused
          ? '请说明「我的签到账号被暂停了，' + tailLabel + '，能帮我确认原因和恢复时间吗？」'
          : '请说明「' + tailLabel + '，今天签到失败' + (actualText === '—' ? '' : '，任务时间 ' + actualText) + '，请帮我核查。」',
      }

  return (
    <>
      <div className="d-container d-today-page sl-page">
        {showAnnouncement ? (
          <div className="vn-announcement uapp-announcement" role="status">
            <span className="vn-announcement__dot" aria-hidden="true" />
            <p>{announcement.text}</p>
            <button
              type="button"
              className="vn-announcement__close uapp-announcement-close"
              aria-label="关闭公告"
              onClick={() => setAnnouncementDismissed(true)}
            >
              <Icon name="close" size={16} />
            </button>
          </div>
        ) : null}

        {anomaly ? (
          <div className="vn-callout vn-callout--warning" role="status">
            <Icon name="alertCircle" size={16} />
            <p>发现 {liveAccounts.length} 个签到账号。系统不会自动挑一个，请先联系管理员。</p>
            <button type="button" className="vn-textbtn" onClick={openHelp}>
              处理方式
            </button>
          </div>
        ) : null}

        {!binding && facts.stale ? (
          <div className="vn-callout vn-callout--warning" role="status">
            <Icon name="clock" size={16} />
            <p>{signStatusQuery.isError ? '刷新失败，当前显示上次结果。' : '任务状态可能延迟。'}</p>
            <button type="button" className="vn-textbtn" disabled={signStatusQuery.isFetching} onClick={() => void signStatusQuery.refetch()}>
              {signStatusQuery.isFetching ? '刷新中…' : '刷新'}
            </button>
          </div>
        ) : null}

        {binding || !ledgerAccount ? (
          <BindingGuide stage={binding ?? 'empty'} today={weekDays[6]} account={ledgerAccount} />
        ) : (
          <>
            <LedgerToday
              state={ledgerState}
              fail={fail}
              days={weekDays}
              account={ledgerAccount}
              copy={copy}
              flowRows={flowRows}
              dial={dialVisible}
              stageTone={stageTone}
              recovery={recovery ? (
                <RecoveryNotice notice={recovery} busy={actionBusy} error={actionError}
                  refreshed={refreshedAt === signStatusQuery.dataUpdatedAt}
                  receipt={todayState === 'success'} onAction={onAction}
                  onDetails={todayState === 'success' ? showRecords : todayState === 'failed' || facts.retryAt ? showAttempts : undefined} />
              ) : undefined}
              actionBusy={actionBusy}
              weekFallback={calendarQuery.isError || calendarQuery.isPending ? (
                <section className="d-panel un-week-notice" aria-label="最近 7 天">
                  {calendarQuery.isError ? (
                    <>
                      <p role="alert">最近 7 天的记录读取失败。</p>
                      <button type="button" className="un-btn un-btn--secondary" disabled={calendarQuery.isFetching}
                        onClick={() => void calendarQuery.refetch()}>
                        {calendarQuery.isFetching ? '读取中…' : '重试'}
                      </button>
                    </>
                  ) : <p role="status">正在读取最近 7 天的记录…</p>}
                </section>
              ) : undefined}
              dialNow={dialNow}
              dialExpected={dialExpected}
              flowNow={flowClock}
              onReceipt={showRecords}
              onAction={onAction}
              onAttempts={showAttempts}
              onOpenAccount={() => void navigate({ to: '/app/me/account' })}
              onEditTime={() => void navigate({ to: '/app/me/time' })}
              onOpenSettings={() => void navigate({ to: '/app/me', hash: 'vn-me-prefs' })}
              onDay={(day) => void navigate({ to: '/app/history', search: { day: day.key } })}
              onRecords={() => void navigate({ to: '/app/history' })}
            />

            <p className="d-today-page__foot">
              {calendarQuery.isSuccess ? (
                <span className="d-today-page__sent">
                  {streakDays > 0
                    ? '最近 30 天里连续 ' + streakDays + ' 天签到成功。'
                    : '最近 30 天还没有连续签到记录。'}
                </span>
              ) : null}
              <span className="d-today-page__sent">回执只保留结果，不保存平台原文。</span>
            </p>
          </>
        )}
      </div>

      <Modal
        open={helpOpen}
        onOpenChange={setHelpOpen}
        title="联系管理员"
        returnFocusTo={helpReturnFocus.current}
        className="un-dialog vn-dialog"
        description={helpCopy.description}
        footer={
          <button type="button" className="vn-btn vn-btn--secondary" onClick={() => setHelpOpen(false)}>
            知道了
          </button>
        }
      >
        <p className="vn-dialog__copy">{helpCopy.body}</p>
      </Modal>

      <Modal
        open={evidenceOpen}
        onOpenChange={setEvidenceOpen}
        title="今天的尝试记录"
        returnFocusTo={evidenceReturnFocus.current}
        className="un-dialog vn-dialog"
        description="时间均为北京时间，仅显示已收到的执行信息。"
        footer={
          <button type="button" className="vn-btn vn-btn--secondary" onClick={() => setEvidenceOpen(false)}>
            关闭
          </button>
        }
      >
        <dl className="vn-dialog__rows">
          <div>
            <dt>状态</dt>
            <dd>{copy.label}</dd>
          </div>
          <div>
            <dt>设定时间</dt>
            <dd className="tnum">{chosenText ?? '按窗口安排'}</dd>
          </div>
          <div>
            <dt>窗口</dt>
            <dd className="tnum">{windowText || '—'}</dd>
          </div>
          {todayState === 'pending' ? null : (
            <div>
              <dt>任务时间</dt>
              <dd className="tnum">{actualText}</dd>
            </div>
          )}
          <div>
            <dt>尝试次数</dt>
            <dd className="tnum">{attempts !== null ? attempts + ' 次' : '—'}</dd>
          </div>
          {hasRetryAt && !submitted && !conflict ? (
            <div>
              <dt>下次重试</dt>
              <dd className="tnum">{nextRetryText}</dd>
            </div>
          ) : null}
        </dl>
        <p className="vn-dialog__copy">{advice}</p>
      </Modal>
    </>
  )
}
