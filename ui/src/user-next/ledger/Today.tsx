/* 由 ui/lab/product/ 同源复制：设计语言以演示稿为准，改样式请改演示稿再同步。
 * 只允许改数据接线与本文件顶部注释，不改标记与类名。 */

import { useEffect, useRef } from 'react'
import { FAILURES, HERO, STATUS_LABEL, maskPhone } from './copy'
import type { Account, Day, DemoState, FailureKind } from './types'
import { AccountStatusChip, EmptyState } from './UI'
import { Icon } from './Icon'
import { DayRing } from './DayRing'

export type TodayCopy = {
  label?: string
  time?: string | null
  timeSub?: string | null
  evidence?: string
  nextSummary?: string
  failTitle?: string
  failBody?: string
  failNote?: string
  failAction?: string
  window?: string
}

export type FlowRow = {
  time: string
  title: string
  detail: string
  tone: 'success' | 'pending' | 'danger' | 'muted'
  current?: boolean
}

function minutes(t: string) {
  const [h, m] = t.split(':').map(Number)
  return h * 60 + m
}

function TodayStage({
  state,
  fail,
  today,
  account,
  recoveredAt,
  onReceipt,
  onAction,
  onAttempts,
  onEditTime,
  copy,
  dial,
  stageTone,
  action,
  actionError,
  dialNow,
  dialExpected,
}: {
  state: DemoState
  fail: FailureKind
  today: Day
  account: Account
  recoveredAt?: string | null
  onReceipt: () => void
  onAction: () => void
  onAttempts: () => void
  onEditTime: () => void
  copy?: TodayCopy
  dial?: boolean
  stageTone?: 'success' | 'pending' | 'danger' | 'muted'
  action?: { label: string; onClick: () => void }
  actionError?: string | null
  dialNow?: string
  dialExpected?: string
}) {
  const c = HERO[state]
  const f = FAILURES[fail]
  /* 条款 4：漏签是既成事实，不该整屏报警。红色只留给还能救的失败。 */
  const mutedMiss = state === 'failed' && fail === 'missed'
  const tone = stageTone ?? (mutedMiss ? 'muted' : c.tone)
  const preferred = account.preferred
  const applied = account.todayPreferred ?? preferred
  const recovered = state === 'waiting' && !!recoveredAt
  const late = minutes('07:02') - minutes(applied)
  const label = copy?.label ?? (recovered ? '自动重试中' : c.label)
  const time = copy?.time !== undefined ? copy.time : recovered ? recoveredAt : c.time
  const timeSub = copy?.timeSub !== undefined ? copy.timeSub : recovered ? '恢复时间 · 北京时间' : c.timeSub
  /* 设定时刻在底栏与表盘图例各有一份，这句话只说结果与偏差，
     否则同一个钟点在一屏里要说四遍。 */
  const baseEvidence = recovered
    ? '账号状态已恢复，可签到窗口内将自动重试。'
    : state === 'signed'
      ? late > 0
        ? `1 次自动签到完成，比设定时间晚 ${late} 分钟。`
        : '1 次自动签到完成，与设定时间一致。'
      : c.evidence

  const evidence = copy?.evidence ?? baseEvidence

  const nextSummary = copy?.nextSummary ??
    state === 'signed'
      ? account.nextRun
      : recovered
        ? '可签到窗口内自动重试'
        : state === 'waiting'
          ? '07:02 自动签到'
          : f.next

  return (
    <section
      key={`stage-${state}-${fail}-${recoveredAt ?? ''}`}
      className={`d-stage d-tone--${tone}`}
      aria-labelledby="d-hero-state"
    >
      {state !== 'failed' ? <h1 className="d-sr-only">{label}</h1> : null}
      <div className="d-stage__wash" aria-hidden="true" />
      <div className="d-stage__grid">
        <div className="d-hero">
          <div className="d-hero__meta">
            <time className="d-date" dateTime={today.key}>
              {today.month}月{today.date}日 · {today.weekday}
            </time>
            <span className={`d-status-pill d-status-pill--${tone}`} id="d-hero-state" role="status">
              {tone === 'danger' ? (
                <Icon name="alert" size={14} />
              ) : (
                <span className={`d-dot${state === 'waiting' || recovered ? ' is-live' : ''}`} aria-hidden="true" />
              )}
              {label}
            </span>
          </div>

          {time ? (
            <div className="d-hero__clock">
              <p className="d-hero__time tnum">{time}</p>
              <span className="d-hero__timesub">{timeSub}</span>
            </div>
          ) : null}

          {state === 'failed' ? (
            <>
              <h1 className="d-hero__headline">{copy?.failTitle ?? f.title}</h1>
              <p className="d-hero__body">{copy?.failBody ?? f.body}</p>
              <p className={`d-hero__note${mutedMiss ? ' d-hero__note--muted' : ''}`}>{copy?.failNote ?? f.note}</p>
              <div className="d-hero__acts">
                <button
                  type="button"
                  className={fail === 'missed' ? 'd-btn d-btn--subtle' : 'd-btn d-btn--danger-solid'}
                  onClick={onAction}
                >
                  {copy?.failAction ?? f.action}
                  <Icon name="arrowRight" size={16} />
                </button>
                <button type="button" className="d-btn d-btn--subtle" onClick={onAttempts}>
                  查看尝试记录
                </button>
              </div>
            </>
          ) : (
            <>
              <p className="d-hero__ev">{evidence}</p>
              <div className="d-hero__acts">
                {action ? (
                  <button type="button" className="d-btn d-btn--primary" onClick={action.onClick}>
                    {action.label}
                    <Icon name="arrowRight" size={16} />
                  </button>
                ) : state === 'signed' ? (
                  <button type="button" className="d-btn d-btn--subtle" onClick={onReceipt}>
                    查看回执
                    <Icon name="chevron" size={16} />
                  </button>
                ) : (
                  <p className="d-hero__quiet">
                    {recovered ? '已重新排入队列。可离开页面，完成后结果写入回执。' : '可离开页面，到点自动签到并生成回执。'}
                  </p>
                )}
              </div>
            </>
          )}
        </div>

        {dial === false ? null : (
        <div className="d-stage__dial">
          <DayRing
            key={`ring-${state}-${fail}-${recoveredAt ?? ''}`}
            state={state}
            fail={fail}
            preferred={applied}
            windowRange={account.window}
            recoveredAt={recoveredAt}
            tone={tone}
            nowTime={dialNow}
            expected={dialExpected}
          />
        </div>
        )}
      </div>

      <div className="d-specs" aria-label="今日签到参数">
        <button type="button" className="d-spec d-spec--btn" onClick={onEditTime}>
          <span className="d-spec__label">设定时间</span>
          <span className="d-spec__val tnum">
            {preferred}
            <Icon name="chevron" size={14} />
          </span>
        </button>
        <div className="d-spec">
          <span className="d-spec__label">可签到窗口</span>
          <span className="d-spec__val tnum">{copy?.window ?? account.window}</span>
        </div>
        <div className="d-spec">
          <span className="d-spec__label">{state === 'failed' ? '下一步' : '下次执行'}</span>
          <span className="d-spec__val">{nextSummary}</span>
        </div>
      </div>
      {actionError ? (
        <p className="d-stage__err" role="alert">
          {actionError}
        </p>
      ) : null}
    </section>
  )
}

function Week({ days, onDay, onAll }: { days: Day[]; onDay: (day: Day) => void; onAll: () => void }) {
  const rowRef = useRef<HTMLOListElement | null>(null)
  useEffect(() => {
    const el = rowRef.current
    if (!el) return
    const align = () => { el.scrollLeft = el.scrollWidth - el.clientWidth }
    align()
    const ro = new ResizeObserver(align)
    ro.observe(el)
    return () => ro.disconnect()
  }, [days])
  const ok = days.filter((d) => d.status === 'signed').length
  const marks: Array<{ s: Day['status']; label: string }> = (
    ['signed', 'missed', 'skipped', 'pending', 'future', 'none'] as Day['status'][]
  )
    .filter((s) => days.some((d) => d.status === s))
    .map((s) => ({ s, label: STATUS_LABEL[s] }))

  return (
    <section className="d-panel d-week" aria-labelledby="d-week-title">
      <div className="d-panel__head">
        <div>
          <h2 id="d-week-title" className="d-panel__title-row">
            <Icon name="calendar" size={16} />
            最近 7 天
          </h2>
          <p className="d-panel__sub">点击日期查看当日回执</p>
        </div>
        <span className="d-week__ratio tnum">
          <b>{ok}</b> / 7 天已签到
        </span>
      </div>
      <ol className="d-week__row" ref={rowRef}>
        {days.map((d) => (
          <li key={d.key}>
            <button
              type="button"
              className={`d-day d-day--${d.status}${d.isToday ? ' is-today' : ''}`}
              onClick={() => onDay(d)}
            >
              <span className="d-day__wd">{d.isToday ? '今天' : d.weekday}</span>
              <span className="d-day__date tnum">{String(d.date).padStart(2, '0')}</span>
              <span className="d-mark" aria-hidden="true" />
              <span className="d-day__foot tnum">
                {d.time ?? (d.status === 'missed' ? '漏签' : d.status === 'pending' ? '重试中' : '—')}
              </span>
              <span className="d-sr-only">，{STATUS_LABEL[d.status]}，查看当日回执</span>
            </button>
          </li>
        ))}
      </ol>
      <div className="d-week__legend">
        {marks.map((m) => (
          <span key={m.s} className="d-legend">
            <span className={`d-mark d-mark--${m.s}`} aria-hidden="true" />
            {m.label}
          </span>
        ))}
        <button type="button" className="d-week__all" onClick={onAll}>
          查看 30 天记录
          <Icon name="arrowRight" size={14} />
        </button>
      </div>
    </section>
  )
}


function fmtTime(m: number) {
  const h = Math.floor(m / 60)
  const mm = Math.round(m % 60)
  return `${String(h).padStart(2, '0')}:${String(mm).padStart(2, '0')}`
}

function WeekRhythm({ days }: { days: Day[] }) {
  const pts = days.filter((d) => d.time).map((d) => ({ key: d.key, m: minutes(d.time as string) }))
  if (pts.length < 3) return null
  const sorted = [...pts].map((p) => p.m).sort((a, b) => a - b)
  const min = sorted[0]
  const max = sorted[sorted.length - 1]
  const avg = Math.round(sorted.reduce((a, b) => a + b, 0) / sorted.length)
  const W = 280
  const H = 56
  const padX = 8
  const padY = 8
  const domain = Math.max(4, Math.ceil(Math.max(max - avg, avg - min) / 2) * 2 + 2)
  const yOf = (m: number) => padY + ((m - (avg - domain)) / (domain * 2)) * (H - padY * 2)
  const avgY = yOf(avg)
  const coords = pts.map((p, i) => ({
    x: padX + (i / (pts.length - 1)) * (W - padX * 2),
    y: yOf(p.m),
    m: p.m,
    key: p.key,
  }))
  const line = coords.map((c, i) => `${i ? 'L' : 'M'}${c.x.toFixed(1)} ${c.y.toFixed(1)}`).join(' ')

  return (
    <section className="d-panel d-cadence" aria-labelledby="d-cadence-title">
      <div className="d-panel__head">
        <div>
          <h2 id="d-cadence-title" className="d-panel__title-row">
            <Icon name="activity" size={16} />
            本周节奏
          </h2>
          <p className="d-panel__sub">最近 {pts.length} 天的签到时刻</p>
        </div>
        <span className="d-chip d-chip--success tnum">{max - min} 分钟波动</span>
      </div>
      <svg
        className="d-cadence__spark"
        viewBox={`0 0 ${W} ${H}`}
        preserveAspectRatio="xMidYMid meet"
        role="img"
        aria-label={`近 ${pts.length} 天签到时刻集中在 ${fmtTime(min)} 到 ${fmtTime(max)} 之间，平均 ${fmtTime(avg)}`}
      >
        <line className="d-cadence__avg" x1={padX} y1={avgY.toFixed(1)} x2={W - padX} y2={avgY.toFixed(1)} />
        <path className="d-cadence__line" d={line} fill="none" pathLength={100} />
        {coords.map((c, i) => (
          <circle
            key={c.key}
            className={`d-cadence__pt${i === coords.length - 1 ? ' is-last' : ''}`}
            cx={c.x.toFixed(1)}
            cy={c.y.toFixed(1)}
            r={i === coords.length - 1 ? 3.5 : 2.5}
          />
        ))}
      </svg>
      <dl className="d-cadence__facts">
        <div>
          <dt>平均</dt>
          <dd className="tnum">{fmtTime(avg)}</dd>
        </div>
        <div>
          <dt>最早</dt>
          <dd className="tnum">{fmtTime(min)}</dd>
        </div>
        <div>
          <dt>最晚</dt>
          <dd className="tnum">{fmtTime(max)}</dd>
        </div>
      </dl>
    </section>
  )
}

function DayFlow({
  state,
  fail,
  preferred,
  windowRange,
  recoveredAt,
  rows: providedRows,
  nowTime,
}: {
  state: DemoState
  fail: FailureKind
  preferred: string
  windowRange: string
  recoveredAt?: string | null
  rows?: FlowRow[]
  nowTime?: string
}) {
  const f = FAILURES[fail]
  const recovered = state === 'waiting' && !!recoveredAt
  const end = windowRange.split(/[–-]/)[1]?.trim() ?? '07:50'
  const builtRows: FlowRow[] = []

  builtRows.push({ time: '06:30', title: '可签到窗口开启', detail: '进入每日可签到窗口', tone: 'muted' })
  if (state === 'failed') {
    f.attempts.forEach((a, i) => {
      builtRows.push({ time: a.time, title: a.text, detail: a.result, tone: a.tone, current: i === f.attempts.length - 1 })
    })
  } else if (recovered) {
    builtRows.push({
      time: '07:02',
      title: fail === 'captcha' ? '人工验证通过' : '重新登录完成',
      detail: f.short,
      tone: 'danger',
    })
    builtRows.push({
      time: recoveredAt ?? '07:32',
      title: '已触发自动重试',
      detail: '可签到窗口内继续尝试',
      tone: 'pending',
      current: true,
    })
  } else if (state === 'waiting') {
    builtRows.push({ time: preferred, title: '到达设定时间', detail: '已按设定时间排入队列', tone: 'muted' })
    builtRows.push({ time: '07:02', title: '预计自动签到', detail: '等待队列触发执行', tone: 'pending', current: true })
  } else {
    builtRows.push({ time: preferred, title: '到达设定时间', detail: '已按设定时间排入队列', tone: 'muted' })
    builtRows.push({ time: '07:02', title: '自动签到完成', detail: '1 次尝试成功，已生成回执', tone: 'success', current: true })
  }
  if (state !== 'failed' || fail !== 'missed') {
    builtRows.push({
      time: end,
      title: '可签到窗口截止',
      detail: state === 'signed' ? '今日回执已归档' : '截止后停止自动重试',
      tone: 'muted',
    })
  }

  const rows = providedRows ?? builtRows
  const isMissed = state === 'failed' && fail === 'missed'
  /* 时线要读得出方向：已过的点位实心，未到的点位空心。拿不到当前时刻就不标，
     宁可不区分，也不按猜测去排先后。 */
  const nowMin = nowTime && /^\d{1,2}:\d{2}$/.test(nowTime) ? minutes(nowTime) : null
  const isFuture = (time: string) =>
    nowMin !== null && /^\d{1,2}:\d{2}$/.test(time) && minutes(time) > nowMin
  const badgeTone = state === 'signed' ? 'success' : isMissed ? 'muted' : state === 'failed' ? 'danger' : 'pending'
  const badgeText = state === 'signed' ? '已签到' : recovered ? '自动重试' : state === 'waiting' ? '待签到' : isMissed ? '已截止' : '需处理'

  return (
    <section className="d-panel d-flow-card" aria-labelledby="d-flow-title">
      <div className="d-panel__head">
        <h2 id="d-flow-title" className="d-panel__title-row">
          <Icon name="list" size={16} />
          今日签到进度
        </h2>
        <span className={`d-chip d-chip--${badgeTone}`}>{badgeText}</span>
      </div>
      <ol className="d-flow__list">
        {rows.map((row) => (
          <li
            key={row.time + row.title}
            className={`d-flow__item d-flow__item--${row.tone}${row.current ? ' is-current' : ''}${
              isFuture(row.time) ? ' is-future' : ''
            }`}
          >
            <span className="d-flow__dot" aria-hidden="true" />
            <span className="d-flow__time tnum">{row.time}</span>
            <span className="d-flow__text">
              <b>{row.title}</b>
              <span>{row.detail}</span>
            </span>
          </li>
        ))}
      </ol>
    </section>
  )
}

export function LedgerToday({
  state,
  fail,
  days,
  account,
  recoveredAt,
  onReceipt,
  onAction,
  onAttempts,
  onBind,
  onOpenAccount,
  onEditTime,
  onOpenSettings,
  onDay,
  onRecords,
  copy,
  flowRows,
  dial,
  stageTone,
  action,
  actionError,
  dialNow,
  dialExpected,
  flowNow,
}: {
  state: DemoState
  fail: FailureKind
  days: Day[]
  account?: Account
  recoveredAt?: string | null
  onReceipt: () => void
  onAction: () => void
  onAttempts: () => void
  onBind: () => void
  onOpenAccount: () => void
  onEditTime: () => void
  onOpenSettings: () => void
  onDay: (day: Day) => void
  onRecords: () => void
  copy?: TodayCopy
  flowRows?: FlowRow[]
  dial?: boolean
  stageTone?: 'success' | 'pending' | 'danger' | 'muted'
  action?: { label: string; onClick: () => void }
  actionError?: string | null
  dialNow?: string
  dialExpected?: string
  flowNow?: string
}) {
  const today = days[6]

  if (!today) return null

  if (!account) {
    return (
      <div className="d-container d-today-page">
        <div className="d-empty-wrap">
          <p className="d-date">
            <time dateTime={today.key}>
              {today.month}月{today.date}日 · {today.weekday}
            </time>
          </p>
          <EmptyState
            icon="brand"
            title="尚未绑定校园账号"
            body="当前未绑定账号，自动签到未启用。绑定后每日将在可签到窗口内按设定时间自动签到。"
            actionLabel="绑定校园账号"
            onAction={onBind}
          />
        </div>
      </div>
    )
  }

  return (
    <div className="d-container d-today-page">
      <div className="d-today-grid">
        <div className="d-today-main">
          <TodayStage
            state={state}
            fail={fail}
            today={today}
            account={account}
            recoveredAt={recoveredAt}
            onReceipt={onReceipt}
            onAction={onAction}
            onAttempts={onAttempts}
            onEditTime={onEditTime}
            copy={copy}
            dial={dial}
            stageTone={stageTone}
            action={action}
            actionError={actionError}
            dialNow={dialNow}
            dialExpected={dialExpected}
          />
          <Week days={days} onDay={onDay} onAll={onRecords} />
        </div>

        <aside className="d-today-rail" aria-label="执行动态与账号">
          <DayFlow
            state={state}
            fail={fail}
            preferred={account.todayPreferred ?? account.preferred}
            windowRange={account.window}
            recoveredAt={recoveredAt}
            rows={flowRows}
            nowTime={flowNow}
          />

          <section className="d-panel d-account-panel" aria-label="绑定账号">
            <div className="d-panel__head">
              <h2 className="d-panel__title-row">
                <Icon name="user" size={16} />
                当前账号
              </h2>
              <AccountStatusChip status={account.status} />
            </div>
            <button type="button" className="d-account" onClick={onOpenAccount}>
              <span className="d-account__avatar" aria-hidden="true">
                {account.name.slice(0, 1)}
              </span>
              <span className="d-account__text">
                <span className="d-account__name">{account.name}</span>
                <span className="d-account__sub">
                  {account.school}·{maskPhone(account.phone)}
                </span>
              </span>
              <Icon name="chevron" size={16} />
              <span className="d-sr-only">，查看账号详情</span>
            </button>
            {account.status === 'paused_user' && state === 'waiting' ? (
              <p className="d-account-panel__note">今日已排入队列。暂停自动签到将于明天生效。</p>
            ) : null}
            <div className="d-account-panel__foot">
              <button type="button" className="d-inline-act" onClick={onEditTime}>
                <Icon name="clock" size={16} />
                修改设定时间
              </button>
              <button type="button" className="d-inline-act" onClick={onOpenSettings}>
                <Icon name="mail" size={16} />
                提醒设置
              </button>
            </div>
          </section>
          <WeekRhythm days={days} />
        </aside>
      </div>
    </div>
  )
}