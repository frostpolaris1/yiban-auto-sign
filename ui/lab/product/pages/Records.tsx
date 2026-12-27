import { useState } from 'react'
import { STATUS_LABEL } from '../data'
import type { Account, Day, DayStatus } from '../types'
import { EmptyState } from '../components/UI'
import { Icon } from '../components/Icon'

type Filter = 'all' | 'signed' | 'missed' | 'skipped' | 'pending' | 'future'

export function RecordsPage({
  days,
  account,
  onDay,
  onBind,
  onExport,
}: {
  days: Day[]
  account?: Account
  onDay: (day: Day) => void
  onBind: () => void
  onExport: () => void
}) {
  const [filter, setFilter] = useState<Filter>('all')
  if (!account) {
    return (
      <div className="d-container d-page">
        <div className="d-page__head">
          <div>
            <h1>记录</h1>
            <p className="d-page__sub">绑定校园账号后，每日签到回执将记录于此</p>
          </div>
        </div>
        <div className="d-narrow-body">
          <EmptyState
            icon="calendar"
            title="暂无签到记录"
            body="当前未绑定校园账号，无历史回执可查。完成绑定后将自动保留近 30 天记录。"
            actionLabel="绑定校园账号"
            onAction={onBind}
          />
        </div>
      </div>
    )
  }

  const ordered = [...days].reverse()
  const counts: Record<DayStatus, number> = {
    signed: days.filter((d) => d.status === 'signed').length,
    missed: days.filter((d) => d.status === 'missed').length,
    skipped: days.filter((d) => d.status === 'skipped').length,
    pending: days.filter((d) => d.status === 'pending').length,
    future: days.filter((d) => d.status === 'future').length,
  }
  const filters: Array<{ id: Filter; label: string }> = [
    { id: 'all', label: `全部 ${days.length}` },
    { id: 'signed', label: `${STATUS_LABEL.signed} ${counts.signed}` },
    { id: 'missed', label: `${STATUS_LABEL.missed} ${counts.missed}` },
    { id: 'skipped', label: `${STATUS_LABEL.skipped} ${counts.skipped}` },
  ]
  if (counts.pending > 0) filters.push({ id: 'pending', label: `${STATUS_LABEL.pending} ${counts.pending}` })
  if (counts.future > 0) filters.push({ id: 'future', label: `${STATUS_LABEL.future} ${counts.future}` })
  const marks = (['signed', 'missed', 'skipped', 'pending', 'future'] as DayStatus[]).filter((s) => days.some((d) => d.status === s))
  const effectiveFilter = filters.some((f) => f.id === filter) ? filter : 'all'
  const visible = effectiveFilter === 'all' ? ordered : ordered.filter((d) => d.status === effectiveFilter)

  return (
    <div className="d-container d-page">
      <div className="d-page__head">
        <div>
          <h1>记录</h1>
          <p className="d-page__sub tnum">
            近 30 天 · {days[0].month}.{String(days[0].date).padStart(2, '0')}–{days[29].month}.
            {String(days[29].date).padStart(2, '0')}
          </p>
        </div>
        <button type="button" className="d-btn d-btn--subtle d-rec-export" onClick={onExport}>
          <Icon name="download" size={16} />
          导出 CSV
        </button>
      </div>

      <section className="d-panel d-rec-overview" aria-label="30 天签到概览">
        <div className="d-stats d-stats--4">
          <div className="d-stat">
            <b className={`tnum${counts.signed > 0 ? ' d-tone-text--signed' : ''}`}>{counts.signed}</b>
            <span>{STATUS_LABEL.signed}</span>
          </div>
          <div className="d-stat">
            <b className={`tnum${counts.missed > 0 ? ' d-tone-text--missed' : ''}`}>{counts.missed}</b>
            <span>{STATUS_LABEL.missed}</span>
          </div>
          <div className="d-stat">
            <b className="tnum">{counts.skipped}</b>
            <span>{STATUS_LABEL.skipped}</span>
          </div>
          <div className="d-stat">
            <b className={`tnum${counts.pending > 0 ? ' d-tone-text--pending' : ''}`}>
              {counts.pending > 0 ? counts.pending : counts.future}
            </b>
            <span>{counts.pending > 0 ? STATUS_LABEL.pending : STATUS_LABEL.future}</span>
          </div>
        </div>

        <div
          className="d-rhythm"
          role="img"
          aria-label={`最近 30 天签到节律：${counts.signed} 已签，${counts.missed} 漏签，${counts.skipped} 无需签${counts.pending ? `，${counts.pending} 进行中` : ''}`}
        >
          {days.map((d) => (
            <span
              key={d.key}
              className={`d-rhythm__cell d-rhythm__cell--${d.status}${d.isToday ? ' is-today' : ''}`}
              title={`${d.month}月${d.date}日 ${d.weekday} · ${STATUS_LABEL[d.status]}${d.time ? ' ' + d.time : ''}`}
              aria-hidden="true"
            />
          ))}
        </div>
        <div className="d-rhythm__axis tnum">
          <span>
            {days[0].month}.{String(days[0].date).padStart(2, '0')}
          </span>
          <span className="d-rhythm__legend">
            {marks.map((s) => (
              <span key={s}>
                <i className={`d-mark d-mark--${s}`} aria-hidden="true" />
                {STATUS_LABEL[s]}
              </span>
            ))}
          </span>
          <span>
            今天 {days[29].month}.{String(days[29].date).padStart(2, '0')}
          </span>
        </div>
      </section>

      <div className="d-filter" role="group" aria-label="筛选记录">
        {filters.map((f) => (
          <button
            key={f.id}
            type="button"
            className="d-filter__btn"
            aria-pressed={effectiveFilter === f.id}
            onClick={() => setFilter(f.id)}
          >
            {f.label}
          </button>
        ))}
      </div>

      <div className="d-panel d-log-panel">
        <div className="d-log">
          {visible.length ? (
            visible.map((d) => (
              <button
                key={d.key}
                type="button"
                className="d-log__row d-log__row--button"
                onClick={() => onDay(d)}
              >
                <div className="d-log__left">
                  <span className={`d-mark d-mark--${d.status}`} aria-hidden="true" />
                  <div>
                    <p className="d-log__date">
                      <span className="tnum">
                        {d.month}月{d.date}日
                      </span>
                      <span className="d-log__wd">{d.weekday}</span>
                      {d.isToday ? <span className="d-today">今天</span> : null}
                    </p>
                    {d.reason ? <p className="d-log__reason">{d.reason}</p> : null}
                  </div>
                </div>
                <div className="d-log__right">
                  <span className={`d-log__time tnum${d.status === 'signed' ? '' : ' is-muted'}`}>
                    {d.time ?? '—'}
                  </span>
                  <span className={`d-log__status d-tone-text--${d.status}`}>{STATUS_LABEL[d.status]}</span>
                  <Icon name="chevron" size={16} />
                </div>
                <span className="d-sr-only">，{STATUS_LABEL[d.status]}，查看当日回执</span>
              </button>
            ))
          ) : (
            <div className="d-log__empty">
              <span className="d-log__empty-icon" aria-hidden="true">
                <Icon name="inbox" size={20} />
              </span>
              <p>当前筛选下无签到记录。切换为「全部」可查看近 30 天回执。</p>
              <button type="button" className="d-btn d-btn--subtle d-btn--sm" onClick={() => setFilter('all')}>
                查看全部记录
              </button>
            </div>
          )}
        </div>
      </div>

      <p className="d-page__note">点击任意日期查看当日回执。仅记录签到结果与完成时间。</p>
    </div>
  )
}
