/* 由 ui/lab/product/ 同源复制：设计语言以演示稿为准，改样式请改演示稿再同步。
 * 只允许改数据接线与本文件顶部注释，不改标记与类名。 */

import { useState, type ReactNode } from 'react'
import { STATUS_LABEL, maskPhone } from './copy'
import type { Account, Day, LedgerState, FailureKind } from './types'
import { AccountStatusChip } from './UI'
import { Icon } from '@/components/ui/Icon'
import { DayRing } from './DayRing'
import { WeekRhythm } from './Cadence'

export type TodayCopy = {
  label: string
  time?: string | null
  timeSub?: string | null
  evidence?: string
  badge?: string
  badgeTone?: 'muted' | 'pending' | 'danger'
  nextSummary: string
  failTitle?: string
  failBody?: string
  failNote?: string
  failAction?: string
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
  onReceipt,
  onAction,
  actionBusy,
  onAttempts,
  recovery,
  onEditTime,
  copy,
  dial,
  stageTone,
  dialNow,
  dialExpected,
}: {
  state: LedgerState
  fail: FailureKind
  today: Day
  account: Account
  onReceipt: () => void
  onAction: () => void
  actionBusy?: boolean
  onAttempts: () => void
  recovery?: ReactNode
  onEditTime: () => void
  copy: TodayCopy
  dial: boolean
  stageTone?: 'success' | 'pending' | 'danger' | 'muted'
  dialNow: string
  dialExpected?: string
}) {
  const mutedMiss = state === 'failed' && fail === 'missed'
  const tone = stageTone ?? (state === 'signed' ? 'success' : state === 'waiting' ? 'pending' : mutedMiss ? 'muted' : 'danger')
  const { preferred } = account
  const { label, time, timeSub, evidence, failNote, nextSummary } = copy

  return (
    <section
      key={`stage-${state}-${fail}`}
      className={`d-stage d-tone--${tone}`}
      aria-labelledby="d-hero-state"
    >
      {!recovery && state !== 'failed' ? <h1 className="d-sr-only">{label}</h1> : null}
      <div className="d-stage__wash" aria-hidden="true" />
      <div className="d-stage__grid">
        <div className="d-hero">
          <div className="d-hero__meta">
            <time className="d-date" dateTime={today.key}>
              {today.month}月{today.date}日 · {today.weekday}
            </time>
            <span className={`d-status-pill d-status-pill--${tone}`} id="d-hero-state" role="status">
              {tone === 'danger' ? (
                <Icon name="alertCircle" size={14} className="d-icon" />
              ) : (
                <span className={`d-dot${tone === 'pending' ? ' is-live' : ''}`} aria-hidden="true" />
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

          {recovery ?? (state === 'failed' ? (
            <>
              <h1 className="d-hero__headline">{copy.failTitle}</h1>
              <p className="d-hero__body">{copy.failBody}</p>
              {failNote !== nextSummary ? (
                <p className={`d-hero__note${mutedMiss ? ' d-hero__note--muted' : ''}`}>{failNote}</p>
              ) : null}
              <div className="d-hero__acts">
                <button
                  type="button"
                  className={fail === 'missed' ? 'd-btn d-btn--subtle' : 'd-btn d-btn--danger-solid'}
                  onClick={onAction}
                  disabled={actionBusy}
                  aria-busy={actionBusy}
                >
                  {actionBusy ? '提交中…' : copy.failAction}
                  <Icon name="arrowRight" size={16} className="d-icon" />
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
                {state === 'signed' ? (
                  <button type="button" className="d-btn d-btn--subtle" onClick={onReceipt}>
                    查看回执
                    <Icon name="chevronRight" size={16} className="d-icon" />
                  </button>
                ) : null}
              </div>
            </>
          ))}
        </div>

        {!dial ? null : (
          <div className="d-stage__dial">
            <DayRing
              key={`ring-${state}-${fail}`}
              state={state}
              fail={fail}
              preferred={preferred}
              windowRange={account.window}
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
            <Icon name="chevronRight" size={14} className="d-icon" />
          </span>
        </button>
        <div className="d-spec">
          <span className="d-spec__label">可签到窗口</span>
          <span className="d-spec__val tnum">{account.window}</span>
        </div>
        <div className="d-spec">
          <span className="d-spec__label">{state === 'failed' ? '下一步' : '下次执行'}</span>
          <span className="d-spec__val">{nextSummary}</span>
        </div>
      </div>
    </section>
  )
}

function Week({ days, onDay, onAll }: { days: Day[]; onDay: (day: Day) => void; onAll: () => void }) {
  const [preview, setPreview] = useState<string | null>(null)
  const highlighted = days.find(day => day.key === preview)
  const ok = days.filter((d) => d.status === 'signed').length
  const mark = {
    signed: 'check', missed: 'close', pending: 'clock', skipped: 'pause', none: 'inbox', future: 'clock',
  } as const

  return (
    <section className="d-panel d-week" aria-labelledby="d-week-title">
      <div className="d-panel__head">
        <div>
          <h2 id="d-week-title" className="d-panel__title-row">
            <Icon name="calendar" size={16} className="d-icon" />
            最近 7 天
          </h2>
        </div>
        <button type="button" className="d-week__all" onClick={onAll}>
          全部记录
          <Icon name="arrowRight" size={14} className="d-icon" />
        </button>
      </div>
      <ol className="d-week__row">
        {days.map((d) => (
          <li key={d.key}>
            <button
              type="button"
              className={`d-day d-day--${d.status}${d.isToday ? ' is-today' : ''}`}
              aria-label={`${d.fullDate} ${d.isToday ? '今天' : d.weekday}，${STATUS_LABEL[d.status]}，查看当日回执`}
              onPointerEnter={event => { if (event.pointerType === 'mouse') setPreview(d.key) }}
              onPointerLeave={() => setPreview(null)}
              onFocus={() => setPreview(d.key)}
              onBlur={() => setPreview(null)}
              aria-current={d.isToday ? 'date' : undefined}
              onClick={() => onDay(d)}
            >
              <span className="d-day__wd">{d.isToday ? '今天' : d.weekday}</span>
              <span className="d-day__date tnum">{String(d.date).padStart(2, '0')}</span>
              <span className="d-day__seal" aria-hidden="true">
                <Icon name={mark[d.status]} size={14} />
              </span>
            </button>
          </li>
        ))}
      </ol>
      <div className="d-week__legend">
        <span className="d-week__ratio tnum"><b>{ok}</b> / 7 天已签到</span>
        {highlighted ? (
          <span className="d-week__peek">
            {highlighted.month}月{highlighted.date}日 · {STATUS_LABEL[highlighted.status]}
            {highlighted.status === 'signed' && highlighted.time ? ' ' + highlighted.time : ''}
          </span>
        ) : null}
        {days.some(day => day.status !== 'signed') ? (
          <span className="d-week__other">
            {Array.from(new Set(days.map(day => day.status))).filter(status => status !== 'signed').map(status => (
              <span className={'d-day--' + status} key={status}>
                <Icon name={mark[status]} size={14} /> {STATUS_LABEL[status]}
              </span>
            ))}
          </span>
        ) : <span className="d-week__perfect"><Icon name="checkCircle" size={16} /> 七天全勤</span>}
      </div>
    </section>
  )
}

function DayFlow({
  state,
  fail,
  rows,
  statusLabel,
  statusTone,
  nowTime,
}: {
  state: LedgerState
  fail: FailureKind
  statusLabel?: string
  statusTone?: TodayCopy['badgeTone']
  rows: FlowRow[]
  nowTime?: string
}) {
  const isMissed = state === 'failed' && fail === 'missed'
  /* 时线要读得出方向：已过的点位实心，未到的点位空心。拿不到当前时刻就不标，
     宁可不区分，也不按猜测去排先后。 */
  const nowMin = nowTime && /^\d{1,2}:\d{2}$/.test(nowTime) ? minutes(nowTime) : null
  const isFuture = (time: string) =>
    nowMin !== null && /^\d{1,2}:\d{2}$/.test(time) && minutes(time) > nowMin
  const [manual, setManual] = useState<boolean | null>(null)
  const expanded = manual ?? (state !== 'signed' || !window.matchMedia('(max-width: 720px)').matches)
  const badgeTone = state === 'signed' ? 'success' : isMissed ? 'muted' : state === 'failed' ? 'danger' : 'pending'
  const badgeText = state === 'signed' ? '已签到' : state === 'waiting' ? '待签到' : isMissed ? '已截止' : '需处理'

  return (
    <section className="d-panel d-flow-card" aria-labelledby="d-flow-title">
      <h2 id="d-flow-title">
        <button
          type="button"
          className="d-flow__toggle"
          aria-expanded={expanded}
          aria-controls="d-flow-steps"
          onClick={() => setManual(!expanded)}
        >
          <Icon name="activity" size={18} className="d-icon" />
          今日签到进度
          {state === 'signed' ? (
            <span className="d-flow__hint">{expanded ? '收起' : '展开'}</span>
          ) : <span className={`d-chip d-chip--${statusTone ?? badgeTone}`}>{statusLabel ?? badgeText}</span>}
          <Icon name="chevronDown" size={16} className="d-flow__arrow" />
        </button>
      </h2>
      <ol id="d-flow-steps" className="d-flow__list" hidden={!expanded}>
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
              {row.detail ? <span>{row.detail}</span> : null}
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
  onReceipt,
  onAction,
  actionBusy,
  onAttempts,
  recovery,
  onOpenAccount,
  onEditTime,
  onOpenSettings,
  onDay,
  onRecords,
  weekFallback,
  copy,
  flowRows,
  dial,
  stageTone,
  dialNow,
  dialExpected,
  flowNow,
}: {
  state: LedgerState
  fail: FailureKind
  days: Day[]
  account: Account
  onReceipt: () => void
  onAction: () => void
  actionBusy?: boolean
  onAttempts: () => void
  recovery?: ReactNode
  onOpenAccount: () => void
  onEditTime: () => void
  onOpenSettings: () => void
  onDay: (day: Day) => void
  onRecords: () => void
  weekFallback?: ReactNode
  copy: TodayCopy
  flowRows: FlowRow[]
  dial: boolean
  stageTone?: 'success' | 'pending' | 'danger' | 'muted'
  dialNow: string
  dialExpected?: string
  flowNow?: string
}) {
  const today = days[6]

  if (!today) return null

  return (
    <div className="d-container d-today-page">
      <div className="d-today-grid">
        <div className="d-today-main">
          <TodayStage
            state={state}
            fail={fail}
            today={today}
            account={account}
            onReceipt={onReceipt}
            onAction={onAction}
            actionBusy={actionBusy}
            onAttempts={onAttempts}
            recovery={recovery}
            onEditTime={onEditTime}
            copy={copy}
            dial={dial}
            stageTone={stageTone}
            dialNow={dialNow}
            dialExpected={dialExpected}
          />
          {weekFallback ?? <Week days={days} onDay={onDay} onAll={onRecords} />}
        </div>

        <aside className="d-today-rail" aria-label="执行动态与账号">
          <DayFlow
            state={state}
            fail={fail}
            rows={flowRows}
            statusLabel={copy.badge ?? (state === 'waiting' ? copy.label : undefined)}
            statusTone={copy.badgeTone}
            nowTime={flowNow}
          />

          <section className="d-panel d-account-panel" aria-label="绑定账号">
            <div className="d-panel__head">
              <h2 className="d-panel__title-row">
                <Icon name="user" size={16} className="d-icon" />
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
              <Icon name="chevronRight" size={16} className="d-icon" />
              <span className="d-sr-only">，查看账号详情</span>
            </button>
            <div className="d-account-panel__foot">
              <button type="button" className="d-inline-act" onClick={onEditTime}>
                <Icon name="clock" size={16} className="d-icon" />
                修改设定时间
              </button>
              <button type="button" className="d-inline-act" onClick={onOpenSettings}>
                <Icon name="mail" size={16} className="d-icon" />
                提醒设置
              </button>
            </div>
          </section>
          {weekFallback ? null : <WeekRhythm days={days} />}
        </aside>
      </div>
    </div>
  )
}