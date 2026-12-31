/**
 * **功能**
 * 用户端「记录」页：月历、月度统计、状态筛选、当天明细与 CSV 导出。
 *
 * **归属**
 * user-next/pages；查询复用 features/me/queries。
 *
 * **口径**
 * 月历与统计只请求当月；未来日不可点，也不计入统计。
 * CSV 只导出服务端已有的日聚合字段，不编造原因、尝试次数或账号明细。
 */

import { useEffect, useMemo, useRef, useState } from 'react'
import type { KeyboardEvent } from 'react'
import { Link } from '@tanstack/react-router'
import { Icon } from '@/components/ui/Icon'
import { formatClock, parseDay } from '@/lib/format'
import { displayName } from '@/lib/account-display'
import type { SignCalendarAccount, SignCalendarDay } from '@/lib/api/me'
import {
  useBusinessNow,
  useMyAccounts,
  useSignCalendar,
  useSignCalendarDay,
} from '@/features/me/queries'
import { todayKey } from '@/features/me/display'
import { cx } from '@/lib/cx'

const WEEKDAYS = ['一', '二', '三', '四', '五', '六', '日'] as const

type DayStatus = 'success' | 'failed' | 'skipped' | 'pending' | 'none'
type DayFilter = 'all' | Exclude<DayStatus, 'none'>

const STATUS_LABEL: Record<DayStatus, string> = {
  success: '已签',
  failed: '漏签',
  skipped: '未执行',
  pending: '待确认',
  none: '无记录',
}

const FILTERS: Array<{ id: DayFilter; label: string }> = [
  { id: 'all', label: '全部' },
  { id: 'success', label: '已签' },
  { id: 'failed', label: '漏签' },
  { id: 'skipped', label: '未执行' },
  { id: 'pending', label: '待确认' },
]

const monthFormatter = new Intl.DateTimeFormat('zh-CN', {
  timeZone: 'Asia/Shanghai',
  year: 'numeric',
  month: 'long',
})

const dayFormatter = new Intl.DateTimeFormat('zh-CN', {
  timeZone: 'Asia/Shanghai',
  month: 'long',
  day: 'numeric',
  weekday: 'long',
})

const shortWeekdayFormatter = new Intl.DateTimeFormat('zh-CN', {
  timeZone: 'Asia/Shanghai',
  weekday: 'short',
})

function iso(date: Date): string {
  return date.toISOString().slice(0, 10)
}

function monthOf(day: string): string {
  return day.slice(0, 7)
}

function monthRange(month: string): { from: string; to: string; label: string } {
  const [year, m] = month.split('-').map(Number)
  const first = new Date(Date.UTC(year, m - 1, 1))
  const last = new Date(Date.UTC(year, m, 0))
  return {
    from: iso(first),
    to: iso(last),
    label: monthFormatter.format(new Date(month + '-01T12:00:00+08:00')),
  }
}

function shiftMonth(month: string, delta: number): string {
  const [year, m] = month.split('-').map(Number)
  const date = new Date(Date.UTC(year, m - 1 + delta, 1))
  return iso(date).slice(0, 7)
}

function monthEnd(month: string): string {
  const [year, m] = month.split('-').map(Number)
  return iso(new Date(Date.UTC(year, m, 0)))
}

function buildCells(month: string): string[] {
  const [year, m] = month.split('-').map(Number)
  const first = new Date(Date.UTC(year, m - 1, 1))
  const offset = (first.getUTCDay() + 6) % 7
  const start = new Date(Date.UTC(year, m - 1, 1 - offset))
  return Array.from({ length: 42 }, (_, index) => {
    const date = new Date(
      Date.UTC(start.getUTCFullYear(), start.getUTCMonth(), start.getUTCDate() + index),
    )
    return iso(date)
  })
}

function dayLabel(day: string): string {
  const date = new Date(day + 'T12:00:00+08:00')
  if (Number.isNaN(date.getTime())) return day
  return dayFormatter.format(date).replace(/(日)(星期)/, '$1 $2')
}

function shortDay(day: string): string {
  return Number(day.slice(5, 7)) + '.' + day.slice(8, 10)
}

function shortWeekday(day: string): string {
  const date = new Date(day + 'T12:00:00+08:00')
  if (Number.isNaN(date.getTime())) return ''
  return shortWeekdayFormatter.format(date).replace('周', '')
}

function statusOf(info: SignCalendarDay | undefined): DayStatus {
  if (!info || info.total === 0) return 'none'
  if (info.failed > 0) return 'failed'
  if (info.success > 0) return 'success'
  if (info.unknown > 0) return 'pending'
  if (info.skipped > 0) return 'skipped'
  return 'none'
}

function toneOf(status: DayStatus): 'success' | 'danger' | 'warning' | 'pending' | 'none' {
  switch (status) {
    case 'success':
      return 'success'
    case 'failed':
      return 'danger'
    case 'skipped':
      return 'warning'
    case 'pending':
      return 'pending'
    default:
      return 'none'
  }
}

function cellAria(
  day: string,
  info: SignCalendarDay | undefined,
  future: boolean,
): string {
  if (future) return dayLabel(day) + '，未来'
  if (!info || info.total === 0) return dayLabel(day) + '，无记录'
  const parts: string[] = []
  if (info.failed > 0) parts.push(info.failed + ' 个失败')
  if (info.success > 0) parts.push(info.success + ' 个成功')
  if (info.skipped > 0) parts.push(info.skipped + ' 个未执行')
  if (info.unknown > 0) parts.push(info.unknown + ' 个待确认')
  return dayLabel(day) + '，' + parts.join('，')
}

function accountName(
  item: SignCalendarAccount,
  accounts: Array<{ id: string; name: string; phone_masked: string }>,
): string {
  const account = accounts.find((entry) => entry.id === item.account_id)
  return account ? displayName(account.name, account.phone_masked) : '账号'
}

function stateLabel(state: SignCalendarAccount['state']): string {
  switch (state) {
    case 'success':
      return '成功'
    case 'failed':
      return '失败'
    case 'skipped':
      return '未执行'
    default:
      return '待确认'
  }
}

function stateTone(
  state: SignCalendarAccount['state'],
): 'success' | 'danger' | 'warning' | 'pending' {
  switch (state) {
    case 'success':
      return 'success'
    case 'failed':
      return 'danger'
    case 'skipped':
      return 'warning'
    default:
      return 'pending'
  }
}

export function RecordsPage({
  day,
  onDayChange,
}: {
  day: string | undefined
  onDayChange: (day: string) => void
}) {
  const today = todayKey(useBusinessNow())
  const requested = day && parseDay(day) ? day : today
  const selected = requested > today ? today : requested
  const [month, setMonth] = useState(() => monthOf(selected))
  const [filter, setFilter] = useState<DayFilter>('all')
  const [monthExpanded, setMonthExpanded] = useState(false)
  const [exportNote, setExportNote] = useState('')
  const [pickTick, setPickTick] = useState(0)
  const lastSelected = useRef(selected)
  const exportTimer = useRef<number | undefined>(undefined)

  useEffect(() => {
    if (lastSelected.current !== selected) {
      lastSelected.current = selected
      if (monthOf(selected) !== month) setMonth(monthOf(selected))
    }
  }, [selected, month])

  useEffect(() => {
    return () => {
      if (exportTimer.current) window.clearTimeout(exportTimer.current)
    }
  }, [])

  useEffect(() => {
    setMonthExpanded(false)
  }, [filter, month])

  const range = useMemo(() => monthRange(month), [month])
  const cells = useMemo(() => buildCells(month), [month])
  const monthQuery = useSignCalendar(range.from, range.to)
  const dayQuery = useSignCalendarDay(selected)
  const accountsQuery = useMyAccounts()

  const dayMap = useMemo(() => {
    const map = new Map<string, SignCalendarDay>()
    for (const item of monthQuery.data?.days ?? []) map.set(item.day, item)
    return map
  }, [monthQuery.data])

  const accounts = accountsQuery.data?.items ?? []

  const stats = useMemo(() => {
    const counts: Record<DayStatus, number> = {
      success: 0,
      failed: 0,
      skipped: 0,
      pending: 0,
      none: 0,
    }
    for (const item of monthQuery.data?.days ?? []) {
      if (item.day > today || monthOf(item.day) !== month) continue
      counts[statusOf(item)] += 1
    }
    const recorded = counts.success + counts.failed + counts.skipped + counts.pending
    return {
      counts,
      recorded,
      rate: recorded === 0 ? 0 : Math.round((counts.success / recorded) * 100),
    }
  }, [monthQuery.data, month, today])

  const pastDays = useMemo(
    () =>
      cells
        .filter((cell) => monthOf(cell) === month && cell <= today)
        .map((cell) => ({
          day: cell,
          info: dayMap.get(cell),
          status: statusOf(dayMap.get(cell)),
        })),
    [cells, month, today, dayMap],
  )

  const filteredDays = useMemo(() => {
    const rows =
      filter === 'all' ? pastDays : pastDays.filter((row) => row.status === filter)
    return rows.slice().reverse()
  }, [pastDays, filter])

  const canGoNext = shiftMonth(month, 1) <= monthOf(today)

  const gridRef = useRef<HTMLDivElement>(null)
  const dayRef = useRef<HTMLElement>(null)
  const scrollOnPick = useRef(false)
  const initialScrollDone = useRef(false)
  const scrollTimer = useRef<number | undefined>(undefined)

  const scrollToDay = (delay: number) => {
    if (!window.matchMedia('(max-width: 959px)').matches) return
    const target = dayRef.current
    if (!target) return
    const reduce = window.matchMedia('(prefers-reduced-motion: reduce)').matches
    if (scrollTimer.current) window.clearTimeout(scrollTimer.current)
    scrollTimer.current = window.setTimeout(() => {
      scrollTimer.current = undefined
      target.scrollIntoView({ behavior: reduce ? 'auto' : 'smooth', block: 'start' })
    }, delay)
  }

  const pick = (next: string) => {
    if (next > today) return
    if (monthOf(next) !== month) setMonth(monthOf(next))
    scrollOnPick.current = true
    onDayChange(next)
    // 重点击同一天时 selected 不变；用 tick 确保滚动反馈仍然触发。
    setPickTick((value) => value + 1)
  }

  useEffect(() => {
    if (!scrollOnPick.current) return
    scrollOnPick.current = false
    scrollToDay(120)
  }, [selected, pickTick])

  // 从“查看当天记录”带 ?day= 进来时，首屏直接落到当天明细，
  // 而不是停在月历上让用户自己往下找。
  useEffect(() => {
    if (initialScrollDone.current) return
    if (!new URLSearchParams(window.location.search).get('day')) return
    if (!window.matchMedia('(max-width: 959px)').matches) return
    if (!dayRef.current) return
    initialScrollDone.current = true
    scrollToDay(160)
  }, [selected])

  useEffect(() => {
    return () => {
      if (scrollTimer.current) window.clearTimeout(scrollTimer.current)
    }
  }, [])

  const goMonth = (delta: number) => {
    const next = shiftMonth(month, delta)
    setMonth(next)
    if (monthOf(selected) !== next) {
      const target = next === monthOf(today) ? today : monthEnd(next)
      if (target <= today) onDayChange(target)
    }
  }

  const dayAccounts = dayQuery.data?.accounts ?? []
  const dayFailed = dayAccounts.some((item) => item.state === 'failed')
  const pastCells = cells.filter(
    (cell) => monthOf(cell) === month && cell <= today,
  )
  const tabStop = pastCells.includes(selected)
    ? selected
    : pastCells[pastCells.length - 1] ?? cells[0]

  const moveFocus = (event: KeyboardEvent<HTMLDivElement>, offset: number) => {
    const current = (event.target as HTMLElement).dataset.day
    if (!current) return
    const date = new Date(current + 'T00:00:00Z')
    date.setUTCDate(date.getUTCDate() + offset)
    const next = date.toISOString().slice(0, 10)
    const target = gridRef.current?.querySelector<HTMLButtonElement>(
      '[data-day="' + next + '"]',
    )
    if (!target || target.getAttribute('aria-disabled') === 'true') {
      event.preventDefault()
      return
    }
    event.preventDefault()
    target.focus()
  }

  const onGridKeyDown = (event: KeyboardEvent<HTMLDivElement>) => {
    const current = (event.target as HTMLElement).dataset.day
    if (!current) return
    const weekday = (new Date(current + 'T00:00:00Z').getUTCDay() + 6) % 7
    if (event.key === 'ArrowLeft') moveFocus(event, -1)
    else if (event.key === 'ArrowRight') moveFocus(event, 1)
    else if (event.key === 'ArrowUp') moveFocus(event, -7)
    else if (event.key === 'ArrowDown') moveFocus(event, 7)
    else if (event.key === 'Home') moveFocus(event, -weekday)
    else if (event.key === 'End') moveFocus(event, 6 - weekday)
  }

  const exportCsv = () => {
    const rows = ['日期,星期,状态,账号数,成功,失败,未执行,待确认']
    for (const row of pastDays) {
      const info = row.info
      rows.push(
        [
          row.day,
          '周' + shortWeekday(row.day),
          STATUS_LABEL[row.status],
          info?.total ?? 0,
          info?.success ?? 0,
          info?.failed ?? 0,
          info?.skipped ?? 0,
          info?.unknown ?? 0,
        ].join(','),
      )
    }
    const blob = new Blob(['\ufeff' + rows.join('\r\n')], {
      type: 'text/csv;charset=utf-8',
    })
    const url = URL.createObjectURL(blob)
    const link = document.createElement('a')
    link.href = url
    link.download = 'yiban-sign-' + month + '.csv'
    document.body.append(link)
    link.click()
    link.remove()
    URL.revokeObjectURL(url)
    setExportNote('已导出 ' + pastDays.length + ' 天记录')
    if (exportTimer.current) window.clearTimeout(exportTimer.current)
    exportTimer.current = window.setTimeout(() => setExportNote(''), 4000)
  }

  return (
    <div className="vn-records">
      <div className="vn-records__top">
      <header className="vn-records__head">
        <div className="vn-records__intro">
          <p className="vn-records__eyebrow">记录</p>
          <h1 className="vn-records__title">签到记录</h1>
          <p className="vn-records__note">
            按月回看每天的签到结果。
          </p>
        </div>
        <div className="vn-records__tools">
          <button
            type="button"
            className="vn-records__export"
            onClick={exportCsv}
            disabled={!monthQuery.isSuccess || pastDays.length === 0}
          >
            <Icon name="download" size={16} />
            导出 CSV
          </button>
          <span className="vn-records__export-note" role="status" aria-live="polite">
            {exportNote}
          </span>
        </div>
      </header>
      </div>

      <dl className="vn-records__stats" aria-label="本月统计">
        <div className={cx('vn-records__stat', 'is-success', stats.counts.success === 0 && 'is-zero')}>
          <dt>已签</dt>
          <dd>
            {!monthQuery.isSuccess ? '—' : stats.counts.success}
            <span>天</span>
          </dd>
        </div>
        <div className={cx('vn-records__stat', 'is-danger', stats.counts.failed === 0 && 'is-zero')}>
          <dt>漏签</dt>
          <dd>
            {!monthQuery.isSuccess ? '—' : stats.counts.failed}
            <span>天</span>
          </dd>
        </div>
        <div className={cx('vn-records__stat', 'is-warning', stats.counts.skipped === 0 && 'is-zero')}>
          <dt>未执行</dt>
          <dd>
            {!monthQuery.isSuccess ? '—' : stats.counts.skipped}
            <span>天</span>
          </dd>
        </div>
        <div className={cx('vn-records__stat', 'is-pending', stats.counts.pending === 0 && 'is-zero')}>
          <dt>待确认</dt>
          <dd>
            {!monthQuery.isSuccess ? '—' : stats.counts.pending}
            <span>天</span>
          </dd>
        </div>
      </dl>

      <div className="vn-records__layout">
        <section className="un-cal vn-cal" aria-label="签到日历">
          <div className="vn-cal__bar">
            <div className="vn-cal__monthnav">
              <button
                type="button"
                className="vn-cal__nav"
                aria-label="上个月"
                onClick={() => goMonth(-1)}
              >
                <Icon name="chevronLeft" size={18} />
              </button>
              <h2 className="vn-cal__month un-cal__month">{range.label}</h2>
              <button
                type="button"
                className="vn-cal__nav"
                aria-label="下个月"
                disabled={!canGoNext}
                onClick={() => goMonth(1)}
              >
                <Icon name="chevronRight" size={18} />
              </button>
            </div>
            <p className="vn-cal__summary">
              {monthQuery.isError
                ? '本月统计暂不可用'
                : monthQuery.isPending
                  ? '读取中…'
                  : stats.recorded + ' 天有记录 · 已签 ' + stats.rate + '%'}
            </p>
          </div>

          <div className="un-cal__weekdays vn-cal__weekdays" aria-hidden="true">
            {WEEKDAYS.map((label) => (
              <span key={label}>{label}</span>
            ))}
          </div>

          {monthQuery.isError ? (
            <div className="vn-cal__error" role="alert">
              <p>日历读取失败。</p>
              <button
                type="button"
                className="vn-btn vn-btn--ghost"
                onClick={() => void monthQuery.refetch()}
              >
                重试
              </button>
            </div>
          ) : (
            <div
              ref={gridRef}
              className="un-cal__grid vn-cal__grid"
              aria-busy={monthQuery.isPending}
              onKeyDown={onGridKeyDown}
            >
              {cells.map((cell) => {
                const inMonth = monthOf(cell) === month
                const info = dayMap.get(cell)
                const future = cell > today
                const isSelected = cell === selected
                const isToday = cell === today
                const status = statusOf(info)
                return (
                  <button
                    key={cell}
                    type="button"
                    className={cx(
                      'un-cal__cell',
                      'vn-cal__cell',
                      !inMonth && 'is-outside',
                      isSelected && 'is-selected',
                      isToday && 'is-today',
                    )}
                    aria-label={cellAria(cell, info, future)}
                    aria-pressed={isSelected}
                    aria-current={isToday ? 'date' : undefined}
                    aria-disabled={future || undefined}
                    data-day={cell}
                    tabIndex={!future && cell === tabStop ? 0 : -1}
                    onClick={() => pick(cell)}
                  >
                    <span className="vn-cal__num">
                      {Number(cell.slice(8))}
                    </span>
                    {inMonth && !future ? (
                      <span
                        className={cx('vn-cal__dot', 'un-cal__dot', 'is-' + toneOf(status))}
                        aria-hidden="true"
                      />
                    ) : null}
                  </button>
                )
              })}
            </div>
          )}

          <div className="vn-cal__legend un-cal__legend">
            <span><i className="vn-cal__dot un-cal__dot is-success" aria-hidden="true" />已签</span>
            <span><i className="vn-cal__dot un-cal__dot is-danger" aria-hidden="true" />漏签</span>
            <span><i className="vn-cal__dot un-cal__dot is-warning" aria-hidden="true" />未执行</span>
            <span><i className="vn-cal__dot un-cal__dot is-pending" aria-hidden="true" />待确认</span>
            <span><i className="vn-cal__dot un-cal__dot is-none" aria-hidden="true" />无记录</span>
          </div>
        </section>

        <aside className="vn-records__rail">
          <section ref={dayRef} className="vn-day un-day-card" aria-label="当天明细">
            <header className="vn-day__head">
              <div>
                <p className="vn-day__eyebrow">
                  {selected === today ? '今天' : '所选日期'}
                </p>
                <h2 className="vn-day__title">{dayLabel(selected)}</h2>
              </div>
              <span className="vn-day__big" aria-hidden="true">
                {Number(selected.slice(8))}
              </span>
            </header>

            <div className="vn-day__meta un-day-card__meta">
              {monthOf(selected) !== month ? (
                <span>所选日不在本月</span>
              ) : dayQuery.isPending ? (
                <span>读取中…</span>
              ) : dayQuery.isError ? (
                <span>读取失败</span>
              ) : dayQuery.data?.future ? (
                <span>这一天还没有到。</span>
              ) : dayAccounts.length === 0 ? (
                <span>当天没有任务。</span>
              ) : (
                <>
                  <span>{dayAccounts.length} 条记录</span>
                  {dayFailed ? (
                    <span className="un-chip un-chip--danger">有失败</span>
                  ) : null}
                </>
              )}
            </div>

            {dayQuery.isError ? (
              <div className="vn-day__error">
                <button
                  type="button"
                  className="vn-btn vn-btn--ghost"
                  onClick={() => void dayQuery.refetch()}
                >
                  重试
                </button>
              </div>
            ) : dayQuery.isPending ? (
              <div className="vn-day__skeleton" aria-busy="true" aria-label="加载中">
                <span className="un-skeleton" />
                <span className="un-skeleton" />
              </div>
            ) : dayAccounts.length === 0 ? (
              <p className="vn-day__empty">
                {dayQuery.data?.future
                  ? '到这一天，系统会按窗口自动执行。'
                  : '没有执行记录；如果当天在窗口内，系统会自动开始。'}
              </p>
            ) : (
              <ol className="un-day-list vn-day__list">
                {dayAccounts.map((item) => (
                  <li className="un-day-list__item" key={item.account_id}>
                    <span
                      className={cx('un-day-list__rail', 'is-' + stateTone(item.state))}
                      aria-hidden="true"
                    />
                    <div className="un-day-list__main">
                      <p className="un-day-list__name">{accountName(item, accounts)}</p>
                      <p className="un-day-list__time">
                        {item.run_at ? '执行 ' + formatClock(item.run_at) : '未记录执行时间'}
                        <span aria-hidden="true"> · </span>
                        尝试 {item.attempts} 次
                      </p>
                    </div>
                    <span className={cx('un-chip', 'un-chip--' + stateTone(item.state))}>
                      {stateLabel(item.state)}
                    </span>
                  </li>
                ))}
              </ol>
            )}

            {dayFailed && !dayQuery.isPending && dayAccounts.length > 0 ? (
              <p className="vn-day__note">
                {selected === today ? (
                  <>
                    记录只保留结果与尝试次数；当前处理建议与时间证据见{' '}
                    <Link to="/app" className="vn-day__link">今天页</Link>。
                  </>
                ) : (
                  '历史记录只保留结果与尝试次数，不保留当日诊断或平台原文。'
                )}
              </p>
            ) : null}

            {selected !== today ? (
              <button
                type="button"
                className="vn-day__today"
                onClick={() => pick(today)}
              >
                回到今天 <Icon name="arrowRight" size={15} />
              </button>
            ) : null}
          </section>

          {!monthQuery.isError && (
            <section className="vn-month" aria-label="本月记录">
              <header className="vn-month__head">
                <h2>本月记录</h2>
                <span>{monthQuery.isSuccess ? filteredDays.length + ' 天' : '—'}</span>
              </header>

              <div className="vn-month__filters" role="group" aria-label="按结果筛选">
                {FILTERS.map((item) => {
                  const count =
                    item.id === 'all' ? pastDays.length : stats.counts[item.id]
                  return (
                    <button
                      key={item.id}
                      type="button"
                      className={cx('vn-month__filter', filter === item.id && 'is-active')}
                      aria-pressed={filter === item.id}
                      onClick={() => setFilter(item.id)}
                    >
                      {item.label}
                      <span>{monthQuery.isPending ? '—' : count}</span>
                    </button>
                  )
                })}
              </div>

              {monthQuery.isPending ? (
                <div className="vn-month__skeleton" aria-busy="true" aria-label="加载中">
                  <span className="un-skeleton" />
                  <span className="un-skeleton" />
                  <span className="un-skeleton" />
                </div>
              ) : filteredDays.length === 0 ? (
                <p className="vn-month__empty">这个筛选下还没有记录。</p>
              ) : (
                <ol
                  className={cx('vn-month__list', monthExpanded && 'is-expanded')}
                >
                  {filteredDays.map((row) => {
                    const tone = toneOf(row.status)
                    const isSelected = row.day === selected
                    return (
                      <li key={row.day}>
                        <button
                          type="button"
                          className={cx('vn-month__row', isSelected && 'is-selected')}
                          aria-pressed={isSelected}
                          onClick={() => pick(row.day)}
                        >
                          <span className="vn-month__date">
                            {shortDay(row.day)}
                            <em>周{shortWeekday(row.day)}</em>
                          </span>
                          <span className={cx('vn-month__status', 'is-' + tone)}>
                            <i aria-hidden="true" />
                            {STATUS_LABEL[row.status]}
                          </span>
                          <span className="vn-month__accounts">
                            {row.info?.total ?? 0} 个账号
                          </span>
                          <span className="un-sr-only">，查看当天记录</span>
                        </button>
                      </li>
                    )
                  })}
                </ol>
              )}
              {filteredDays.length > 5 ? (
                <button
                  type="button"
                  className="vn-month__more"
                  aria-expanded={monthExpanded}
                  onClick={() => setMonthExpanded((value) => !value)}
                >
                  {monthExpanded
                    ? '收起'
                    : '查看全部 ' + filteredDays.length + ' 天'}
                </button>
              ) : null}
            </section>
          )}
        </aside>
      </div>
    </div>
  )
}
