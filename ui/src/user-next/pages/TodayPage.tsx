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
import { displayName } from '@/lib/account-display'
import { formatClock } from '@/lib/format'
import { schoolLabel, todayKey, weekdayLabel } from '@/features/me/display'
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
import { LedgerToday, type FlowRow, type TodayCopy } from '../ledger/Today'
import type { Account, Day, DemoState, FailureKind, DayStatus } from '../ledger/types'

function shiftDay(key: string, delta: number): string {
  const [y, m, d] = key.split('-').map(Number)
  const date = new Date(Date.UTC(y, m - 1, d))
  date.setUTCDate(date.getUTCDate() + delta)
  return date.toISOString().slice(0, 10)
}

function clockOfTotal(total: number): string {
  return String(Math.floor(total / 60)).padStart(2, '0') + ':' + String(total % 60).padStart(2, '0')
}

/** 当天结论一句话：只描述已发生的事实，不预测、不承诺。 */
function suggestionLine(suggestion: string | null, failed: boolean, closed: boolean): string {
  if (!failed) return ''
  if (closed) return '今日签到窗口已结束。'
  switch (suggestion) {
    case 'retry_now':
      return '可手动再试一次。'
    case 're_arm':
      return '请先更新易班口令。'
    case 'contact_admin':
      return '先把账号尾号与失败时间发给管理员。'
    default:
      return '请查看今日记录，确认最近一次尝试。'
  }
}

export function TodayPage() {
  const queryClient = useQueryClient()
  const navigate = useNavigate()
  const accountsQuery = useMyAccounts()
  const schoolsQuery = useSchools()
  const timePrefQuery = useTimePref()
  const [fast, setFast] = useState(false)
  const fastTimer = useRef<number | null>(null)
  const signStatusQuery = useSignStatus(fast)
  const diagnosticsQuery = useDiagnostics(fast)
  const now = useBusinessNow()
  const today = todayKey(now)
  const calendarQuery = useSignCalendar(shiftDay(today, -29), today)
  const announcementQuery = useAnnouncement()
  const [announcementDismissed, setAnnouncementDismissed] = useState(false)
  const [helpOpen, setHelpOpen] = useState(false)
  const [evidenceOpen, setEvidenceOpen] = useState(false)
  const [actionError, setActionError] = useState<string | null>(null)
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
  const canRetry = todayState === 'failed' && suggestion === 'retry_now' && !closed
  const windowText = timePref?.window ? timePref.window.start + '–' + timePref.window.end : ''

  const signMutation = useMutation({
    mutationFn: (id: string) => signAccount(id),
    onSuccess: () => {
      setActionError(null)
      armFast()
      notifySuccess('已提交，等待结果')
      void queryClient.invalidateQueries({ queryKey: ME_KEYS.signStatus })
      void queryClient.invalidateQueries({ queryKey: ME_KEYS.diagnostics })
    },
    onError: (error) => setActionError(signErrorText(error)),
  })

  const resumeMutation = useMutation({
    mutationFn: (id: string) => pauseAccount(id, { paused: false }),
    onSuccess: () => {
      setActionError(null)
      notifySuccess('已恢复签到')
      void queryClient.invalidateQueries({ queryKey: ME_KEYS.accounts })
      void queryClient.invalidateQueries({ queryKey: ME_KEYS.signStatus })
      void queryClient.invalidateQueries({ queryKey: ME_KEYS.diagnostics })
    },
    onError: (error) => setActionError(pauseErrorText(error)),
  })

  useEffect(() => {
    return () => {
      if (fastTimer.current !== null) window.clearTimeout(fastTimer.current)
    }
  }, [])

  useEffect(() => {
    if (fastTimer.current !== null) {
      window.clearTimeout(fastTimer.current)
      fastTimer.current = null
    }
    if (!fast) return
    fastTimer.current = window.setTimeout(() => {
      fastTimer.current = null
      setFast(false)
    }, 60_000)
    return () => {
      if (fastTimer.current !== null) {
        window.clearTimeout(fastTimer.current)
        fastTimer.current = null
      }
    }
  }, [fast])

  function armFast() {
    setFast(true)
    if (fastTimer.current !== null) window.clearTimeout(fastTimer.current)
    fastTimer.current = window.setTimeout(() => setFast(false), 60_000)
  }

  if (accountsQuery.isPending) {
    return (
      <div className="d-container d-today-page sl-page" aria-busy="true" aria-label="正在读取今天">
        <div className="d-panel d-today-skeleton" />
      </div>
    )
  }

  if (accountsQuery.isError) {
    return (
      <div className="d-container d-today-page sl-page">
        <section className="d-panel d-empty" aria-labelledby="d-load-fail">
          <h1 id="d-load-fail">账号读取失败</h1>
          <p>请检查网络后重试；这不代表今天不用签到。</p>
          <button type="button" className="d-btn d-btn--primary" onClick={() => void accountsQuery.refetch()}>
            重新读取
          </button>
        </section>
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
    if (suggestion === 're_arm') return 'auth'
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

  const ledgerState: DemoState =
    todayState === 'success' && (lifecycle === 'live' || lifecycle === 'paused')
      ? 'signed' : todayState === 'failed' && lifecycle === 'live' ? 'failed' : 'waiting'
  const dialVisible = lifecycle === 'live' && ledgerState !== 'waiting' && actualText !== '—' &&
    !!windowText && !!chosenText && !facts.stale
  const stageTone =
    lifecycle === 'pending'
      ? ('pending' as const)
      : lifecycle === 'rejected'
        ? ('danger' as const)
        : lifecycle === 'paused' || lifecycle === 'deleted'
          ? ('muted' as const)
          : undefined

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
        failNote: '恢复需要验证本站登录密码',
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
    if (lifecycle === 'paused') {
      return {
        label: (todayState === 'success' ? '今日已签到 · ' : '') +
          (current?.status === 'paused_admin' ? '管理员已暂停' : '已暂停'),
        time: todayState === 'success' && actualText !== '—' ? actualText : null,
        evidence:
          current?.status === 'paused_admin'
            ? '账号被管理员暂停，只有管理员能恢复。'
            : '自动签到已暂停，可在这里恢复。',
        nextSummary: current?.status === 'paused_admin' ? '等待管理员恢复' : '已暂停',
      }
    }
    if (todayState === 'success') {
      return {
        label: facts.label,
        time: actualText !== '—' ? actualText : null,
        timeSub: '北京时间',
        evidence:
          attempts !== null && attempts > 1
            ? '第 ' + attempts + ' 次自动签到成功，结果已写入回执。'
            : attempts === 1 ? '1 次自动签到完成，结果已写入回执。' : '签到成功，结果已写入回执。',
        nextSummary: facts.next,
      }
    }
    if (todayState === 'failed') {
      const failedClosed = closed || fail === 'missed'
      return {
        label: facts.label,
        failTitle: fail === 'auth' ? '易班登录过期' : fail === 'captcha' ? '请联系管理员'
          : failedClosed ? '今日窗口已过' : '本次签到未成功',
        failBody: suggestionLine(suggestion, true, failedClosed),
        failNote: failedClosed ? '窗口已截止' : hasRetryAt
          ? nextRetryText + ' 计划重试' : '暂无新的重试时间',
        failAction: fail === 'auth' ? '去更新口令' : canRetry ? '再试一次' : '查看今日记录',
        nextSummary: failedClosed ? '已截止' : facts.next,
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
        id: current.id,
        name: displayName(current.display_name, current.phone_masked),
        school: schoolLabel(schoolsQuery.data, schoolsQuery.isError, current.school_id),
        phone: current.phone_masked,
        status: current.status,
        preferred: chosenText ?? '—',
        todayPreferred: chosenText ?? '',
        window: windowText || '—',
        nextRun: copy.nextSummary ?? '—',
        today: { label: '', time: null, tone: 'pending' },
      }
    : undefined

  /* sign-status 比日历新：今天失败时日历可能还写着「已签到」，以状态为准。 */
  const calendarDays = (calendarQuery.data?.days ?? []).map((day) => {
    if (day.day !== today) return day
    if (todayState === 'failed')
      return { ...day, success: 0, failed: Math.max(1, attempts ?? 1), total: Math.max(1, day.total) }
    if (todayState === 'success') return { ...day, success: Math.max(1, day.success), failed: 0 }
    return day
  })
  const calendarByDay = new Map(calendarDays.map((day) => [day.day, day]))
  // 始终给满 7 天：日历还没回来时也不能让页面空掉或崩掉。
  const weekDays: Day[] = Array.from({ length: 7 }, (_, index) => {
    const key = shiftDay(today, index - 6)
    const [, m, d] = key.split('-').map(Number)
    const row = calendarByDay.get(key)
    /* 今天以 sign-status 为准：窗口内失败＝重试中，窗口过了才是漏签。 */
    const status: DayStatus = (() => {
      if (key === today) {
        if (todayState === 'success') return 'signed'
        if (todayState === 'skipped') return 'skipped'
        if (todayState === 'failed') return closed ? 'missed' : 'pending'
        return todayState === 'pending' || todayState === 'running' ? 'pending' : 'none'
      }
      if (!row) return key > today ? 'future' : 'none'
      if (row.future) return 'future'
      if (row.failed > 0) return 'missed'
      if (row.success > 0) return 'signed'
      if (row.total > 0) return 'pending'
      return 'none'
    })()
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
      rows.push({ time: start, title: '可签到窗口开启', detail: '进入每日可签到窗口', tone: 'muted' })
    }
    if (lifecycle !== 'live' && lifecycle !== 'paused') {
      if (end) rows.push({ time: end, title: '可签到窗口截止', detail: '今日不执行签到', tone: 'muted' })
      return rows
    }
    if (todayState === 'failed') {
      rows.push({
        time: actualText,
        title: attempts !== null ? '第 ' + attempts + ' 次尝试失败' : '签到失败',
        detail: lifecycle === 'paused' ? '自动签到已暂停' : suggestionLine(suggestion, true, closed).replace(/。$/, ''),
        tone: 'danger',
        current: true,
      })
      /* 只有后端给了真实重试时刻才排这一行；没有就只写到窗口截止，不编时刻。 */
      if (facts.retryAt && !closed) {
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
      rows.push({ time: '—', title: copy.label ?? facts.label, detail: copy.evidence ?? '', tone: 'muted' })
    }
    if (end) {
      rows.push({
        time: end,
        title: '可签到窗口截止',
        detail: todayState === 'success' ? '今日回执已归档' : '今日窗口结束',
        tone: 'muted',
      })
    }
    return rows
  })()

  const streakDays = (() => {
    const days = calendarDays
    let streak = 0
    let index = days.length - 1
    /* 今天还没判定成功时不打断连续记录，从昨天往前数；否则 6/7 与「0 天」自相矛盾。 */
    if (index >= 0 && days[index].day === today && todayState !== 'success') index -= 1
    while (index >= 0 && days[index].total === 0 && !days[index].future) index -= 1
    for (; index >= 0; index -= 1) {
      const day = days[index]
      if (day.total > 0 && day.success > 0 && day.failed === 0) streak += 1
      else break
    }
    return streak
  })()

  const primaryAction =
    lifecycle === 'paused' && current?.status === 'paused_user'
      ? { label: '恢复自动签到', onClick: () => resumeMutation.mutate(current.id) }
      : lifecycle === 'pending' || lifecycle === 'rejected'
        ? { label: '查看进度', onClick: () => void navigate({ to: '/app/me/account' }) }
        : lifecycle === 'live' && (todayState === 'error' || todayState === 'unknown')
          ? { label: '重新读取', onClick: () => void signStatusQuery.refetch() }
          : undefined

  const onAction = () => {
    if (!current) return
    if (canRetry) {
      if (signMutation.isPending) return
      signMutation.mutate(current.id)
      return
    }
    if (fail !== 'auth') {
      void navigate({ to: '/app/history' })
      return
    }
    void navigate({ to: '/app/me/account' })
  }

  const openHelp = (event: ReactMouseEvent<HTMLButtonElement>) => {
    helpReturnFocus.current = event.currentTarget
    setHelpOpen(true)
  }

  const tail = (current?.phone_masked ?? '').slice(-4)
  const tailLabel = tail ? '账号尾号 ' + tail : '账号信息'
  const helpCopy = anomaly
    ? {
        description: '先把「发现多个签到账号」和' + tailLabel + ' 发给部署方管理员；不要发送易班口令。',
        body: '多个账号同时存在时，系统不会猜测要签哪一个；处理前不会自动签到。',
      }
    : {
        description: '把' + tailLabel + ' 发给部署方管理员；不要发送易班口令。',
        body: '遇到持续失败，先看今天的时间证据，再把情况告诉管理员。',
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

        {facts.stale ? (
          <div className="vn-callout vn-callout--warning" role="status">
            <Icon name="clock" size={16} />
            <p>{signStatusQuery.isError ? '刷新失败，当前显示上次结果。' : '任务状态可能延迟。'}</p>
            <button type="button" className="vn-textbtn" onClick={() => void signStatusQuery.refetch()}>
              刷新
            </button>
          </div>
        ) : null}

        <LedgerToday
          state={ledgerState}
          fail={fail}
          days={weekDays}
          account={ledgerAccount}
          copy={copy}
          flowRows={flowRows}
          dial={dialVisible}
          stageTone={stageTone}
          action={primaryAction}
          actionError={actionError}
          dialNow={dialNow}
          dialExpected={dialExpected}
          flowNow={flowClock}
          onReceipt={() => void navigate({ to: '/app/history' })}
          onAction={onAction}
          onAttempts={() => setEvidenceOpen(true)}
          onBind={() => void navigate({ to: '/app/me/account/new' })}
          onOpenAccount={() => void navigate({ to: '/app/me/account' })}
          onEditTime={() => void navigate({ to: '/app/me/time' })}
          onOpenSettings={() => void navigate({ to: '/app/me' })}
          onDay={() => void navigate({ to: '/app/history' })}
          onRecords={() => void navigate({ to: '/app/history' })}
        />

        <p className={current ? 'd-today-page__foot' : 'd-today-page__foot d-today-page__foot--center'}>
          {!current ? null : (
            <span className="d-today-page__sent">
              {streakDays > 0
                ? '最近 30 天里连续 ' + streakDays + ' 天签到成功。'
                : '最近 30 天还没有连续签到记录。'}
            </span>
          )}
          <span className="d-today-page__sent">回执只保留结果，不保存平台原文。</span>
        </p>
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
        <p className="vn-dialog__copy">管理端看不到你的易班口令或完整手机号。{helpCopy.body}</p>
      </Modal>

      <Modal
        open={evidenceOpen}
        onOpenChange={setEvidenceOpen}
        title="今天的时间证据"
        returnFocusTo={evidenceReturnFocus.current}
        className="un-dialog vn-dialog"
        description="只展示脱敏后的执行结果，不包含平台原文、验证码或凭据。"
        footer={
          <button type="button" className="vn-btn vn-btn--secondary" onClick={() => setEvidenceOpen(false)}>
            关闭
          </button>
        }
      >
        <dl className="vn-dialog__rows">
          <div>
            <dt>状态</dt>
            <dd>{copy.label ?? '自动签到'}</dd>
          </div>
          <div>
            <dt>设定时间</dt>
            <dd className="tnum">{chosenText ?? '按窗口安排'}</dd>
          </div>
          <div>
            <dt>窗口</dt>
            <dd className="tnum">{windowText || '—'}</dd>
          </div>
          <div>
            <dt>实际 / 最后尝试</dt>
            <dd className="tnum">{actualText}</dd>
          </div>
          <div>
            <dt>尝试次数</dt>
            <dd className="tnum">{attempts !== null ? attempts + ' 次' : '—'}</dd>
          </div>
          {hasRetryAt ? (
            <div>
              <dt>下次重试</dt>
              <dd className="tnum">{nextRetryText}</dd>
            </div>
          ) : null}
        </dl>
        <p className="vn-dialog__copy">{suggestionLine(suggestion, todayState === 'failed', closed)}</p>
      </Modal>
    </>
  )
}
