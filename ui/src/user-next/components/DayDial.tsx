/**
 * **功能**
 * 24 小时签到日晷：真实 24h 几何、晨间窗口弧、实际/预计时刻、窗口剩余。
 *
 * **归属**
 * user-next/components：纯展示，不取数；状态与文案由调用方传入。
 *
 * **口径**
 * 表盘 0 点在正上方，顺时针为一天。窗口弧是真 24h 上的真实角度，
 * 不压缩非窗口时段。文字时刻只放右侧三锚点，圆盘上不叠标签。
 * 全部颜色走 --un-* 令牌；无 SVG 渐变、无发光线。
 */

import { useEffect, useState } from 'react'
import { Icon } from '@/components/ui/Icon'
import { cx } from '@/lib/cx'

export type DialTone = 'success' | 'danger' | 'pending' | 'muted'

type WindowRange = { start: string; end: string }

const CX = 110
const CY = 110
const R = 86

function minutesOf(value: string): number | null {
  const match = /^(\d{1,2}):(\d{2})$/.exec(value.trim())
  if (!match) return null
  const hour = Number(match[1])
  const minute = Number(match[2])
  if (hour > 23 || minute > 59) return null
  return hour * 60 + minute
}

function clockOf(minutes: number): string {
  const normalized = ((minutes % 1440) + 1440) % 1440
  return String(Math.floor(normalized / 60)).padStart(2, '0') + ':' + String(normalized % 60).padStart(2, '0')
}

function point(radius: number, minute: number): { x: number; y: number } {
  const rad = ((minute / 1440) * 360 * Math.PI) / 180
  return { x: CX + radius * Math.sin(rad), y: CY - radius * Math.cos(rad) }
}

function arc(radius: number, from: number, to: number): string {
  const span = Math.max(0, Math.min(1440, to - from))
  if (span < 0.5) return ''
  const start = point(radius, from)
  const end = point(radius, to)
  const large = span > 720 ? 1 : 0
  return 'M ' + start.x.toFixed(2) + ' ' + start.y.toFixed(2) + ' A ' + radius + ' ' + radius + ' 0 ' + large + ' 1 ' + end.x.toFixed(2) + ' ' + end.y.toFixed(2)
}

function sector(from: number, to: number): string {
  const span = Math.max(0, Math.min(1440, to - from))
  if (span < 0.5) return ''
  const outerStart = point(R + 2, from)
  const outerEnd = point(R + 2, to)
  const innerEnd = point(R - 16, to)
  const innerStart = point(R - 16, from)
  const large = span > 720 ? 1 : 0
  return [
    'M ' + outerStart.x.toFixed(2) + ' ' + outerStart.y.toFixed(2),
    'A ' + (R + 2) + ' ' + (R + 2) + ' 0 ' + large + ' 1 ' + outerEnd.x.toFixed(2) + ' ' + outerEnd.y.toFixed(2),
    'L ' + innerEnd.x.toFixed(2) + ' ' + innerEnd.y.toFixed(2),
    'A ' + (R - 16) + ' ' + (R - 16) + ' 0 ' + large + ' 0 ' + innerStart.x.toFixed(2) + ' ' + innerStart.y.toFixed(2),
    'Z',
  ].join(' ')
}

function nowMinutes(date: Date): number {
  const parts = new Intl.DateTimeFormat('en-US', {
    timeZone: 'Asia/Shanghai',
    hour: '2-digit',
    minute: '2-digit',
    hour12: false,
  }).formatToParts(date)
  const pick = (type: string) => Number(parts.find((part) => part.type === type)?.value ?? '0')
  return (pick('hour') % 24) * 60 + pick('minute')
}

function spanText(minutes: number): string {
  if (minutes >= 60) {
    const hour = Math.floor(minutes / 60)
    const rest = minutes % 60
    return hour + ' 小时' + (rest > 0 ? ' ' + rest + ' 分' : '')
  }
  return minutes + ' 分'
}

export type DayDialProps = {
  /** success / failed / running / pending / credential / skipped / null */
  state: string | null
  runAt: string | null
  window: WindowRange | null
  chosen: string | null
  /** 失败建议：retry_now 时中心文案强调“可重试”。 */
  suggestion?: 'wait' | 'retry_now' | 're_arm' | 'contact_admin' | null
  /** 失败的下一轮重试时刻（HH:MM）。有值时中心显示重试而不是“已截止”。 */
  nextRetryAt?: string | null
  /** 由页面持有的当前时间；传入时与页面共用同一刻。 */
  now?: Date
  stale?: boolean
  className?: string
}

export function DayDial({
  state,
  runAt,
  window,
  chosen,
  suggestion,
  nextRetryAt,
  now: sharedNow,
  stale = false,
  className,
}: DayDialProps) {
  const [tick, setTick] = useState(() => new Date())
  useEffect(() => {
    if (sharedNow) return
    const timer = globalThis.setInterval(() => setTick(new Date()), 30_000)
    return () => globalThis.clearInterval(timer)
  }, [sharedNow])
  const now = sharedNow ?? tick
  const nowMin = nowMinutes(now)
  const startMin = window ? minutesOf(window.start) : null
  const endMin = window ? minutesOf(window.end) : null
  const actualMin = runAt ? minutesOf(runAt) : null
  const chosenMin = chosen ? minutesOf(chosen) : null
  const retryMin = nextRetryAt ? minutesOf(nextRetryAt) : null
  const reArm = state === 'failed' && suggestion === 're_arm'
  // re_arm 时指针指向真实尝试；重试时刻只在非改口令场景优先。
  const retryPending = state === 'failed' && retryMin !== null && !reArm
  const validWindow = startMin !== null && endMin !== null && endMin > startMin
  const tone: DialTone =
    state === 'success'
      ? 'success'
      : state === 'failed' || state === 'credential'
        ? 'danger'
        : state === 'running'
          ? 'pending'
          : 'muted'
  const mainMin =
    state === 'failed' && retryPending
      ? retryMin
      : state === 'success' && actualMin !== null
        ? actualMin
        : state === 'failed' && actualMin !== null
          ? actualMin
          : nowMin
  const windowEnded = validWindow ? nowMin > endMin : false
  const windowNotStarted = validWindow ? nowMin < startMin : false
  const leftToEnd = validWindow ? Math.max(0, endMin - nowMin) : 0
  const leftToStart = validWindow ? Math.max(0, startMin - nowMin) : 0

  const center = (() => {
    switch (state) {
      case 'success':
        return { main: '已签上', sub: '窗口内完成', icon: true }
      case 'running':
        return { main: '执行中', sub: '结果马上回来', icon: false }
      case 'failed':
        if (reArm) {
          return windowEnded
            ? { main: '需改口令', sub: '明天再试', icon: false }
            : { main: '需改口令', sub: '更新后继续', icon: false }
        }
        if (retryPending) return { main: clockOf(retryMin), sub: '下次重试', icon: false }
        return windowEnded
          ? { main: '已截止', sub: '明天继续尝试', icon: false }
          : {
              main: spanText(leftToEnd),
              sub: suggestion === 'retry_now' ? '可以现在重试' : '后窗口截止',
              icon: false,
            }
      case 'pending':
        return { main: '待审核', sub: '通过后自动开始', icon: false }
      case 'paused':
        return { main: '已暂停', sub: '恢复后继续', icon: false }
      case 'credential':
        return { main: '口令失效', sub: '更新后继续', icon: false }
      case 'skipped':
        return { main: '未执行', sub: '暂停或无需签到', icon: false }
      case 'rejected':
        return { main: '未通过', sub: '修改资料后重审', icon: false }
      case 'deleted':
        return { main: '已移除', sub: '不再自动签到', icon: false }
      case 'waiting':
        if (windowNotStarted) return { main: spanText(leftToStart), sub: '后窗口开始', icon: false }
        if (windowEnded) return { main: '已结束', sub: '明天继续', icon: false }
        return { main: spanText(leftToEnd), sub: '后窗口截止', icon: false }
      default:
        return { main: '—', sub: '暂无今日状态', icon: false }
    }
  })()

  const accountState =
    state === 'pending' ||
    state === 'paused' ||
    state === 'rejected' ||
    state === 'deleted' ||
    state === 'credential'
  const mainLabel = accountState
    ? '账号状态'
    : state === 'skipped'
      ? '今天状态'
      : state === 'success'
        ? '实际签到'
        : state === 'failed'
          ? '最后尝试'
          : state === 'running'
            ? '开始时间'
            : '预计签到'
  const mainValue = accountState
    ? state === 'pending'
      ? '待审核'
      : state === 'paused'
        ? '已暂停'
        : state === 'rejected'
          ? '未通过'
          : state === 'credential'
            ? '口令失效'
            : '已移除'
    : state === 'skipped'
      ? '未执行'
      : state === 'success' && actualMin !== null
        ? clockOf(actualMin)
        : state === 'failed'
          ? actualMin !== null
            ? clockOf(actualMin)
            : '—'
          : state === 'running' && actualMin !== null
            ? clockOf(actualMin)
            : (chosen ?? (validWindow ? clockOf(startMin + 15) : '—'))

  const ticks = Array.from({ length: 24 }, (_, hour) => {
    const major = hour % 6 === 0
    const outer = point(R, hour * 60)
    const inner = point(R - (major ? 9 : 4), hour * 60)
    return { hour, major, outer, inner }
  })
  const labels = [0, 6, 12, 18].map((hour) => {
    const at = point(R + 17, hour * 60)
    return { hour, x: at.x, y: at.y }
  })

  const windowPath = validWindow ? arc(R, startMin, endMin) : ''
  const windowSector = validWindow ? sector(startMin, endMin) : ''
  const showHand =
    state === 'success'
      ? actualMin !== null
      : state === 'failed'
        ? reArm
          ? actualMin !== null
          : actualMin !== null || retryPending
        : state === 'running' || state === 'waiting'
  const chosenPt = chosenMin !== null ? point(R + 2, chosenMin) : null
  const chosenInner = chosenMin !== null ? point(R - 8, chosenMin) : null
  const mainPt = point(R, mainMin)
  const handInner = point(R - 18, mainMin)

  return (
    <div
      className={cx('vn-dial', 'vn-dial--' + tone, stale && 'is-stale', className)}
      role="img"
      aria-label={
        '24 小时日晷。' +
        (accountState ? '账号状态：' + center.main + '，' + center.sub + '。' : '') +
        (validWindow ? '签到窗口 ' + window?.start + ' 到 ' + window?.end + '。' : '') +
        (state === 'success' && actualMin !== null ? '今天 ' + clockOf(actualMin) + ' 已签上。' : '') +
        (state === 'failed' ? '今天还没有签上。' : '') +
        (retryPending ? '下次重试 ' + clockOf(retryMin) + '。' : '')
      }
    >
      <div className="vn-dial__plot">
      <svg className="vn-dial__svg" viewBox="0 0 220 220" aria-hidden="true">
        <circle className="vn-dial__track" cx={CX} cy={CY} r={R} />
        {ticks.map((tick) => (
          <line
            key={tick.hour}
            className={cx('vn-dial__tick', tick.major && 'is-major')}
            x1={tick.outer.x}
            y1={tick.outer.y}
            x2={tick.inner.x}
            y2={tick.inner.y}
          />
        ))}
        {labels.map((label) => (
          <text key={label.hour} className="vn-dial__scale tnum" x={label.x} y={label.y} textAnchor="middle" dominantBaseline="central">
            {String(label.hour).padStart(2, '0')}
          </text>
        ))}
        {windowSector ? <path className="vn-dial__sector" d={windowSector} /> : null}
        {windowPath ? <path className="vn-dial__window" d={windowPath} pathLength={100} /> : null}
        {chosenPt &&
        chosenInner &&
        !accountState &&
        state !== 'success' &&
        state !== 'failed' &&
        state !== 'skipped' ? (
          <line
            className="vn-dial__chosen"
            x1={chosenInner.x}
            y1={chosenInner.y}
            x2={chosenPt.x}
            y2={chosenPt.y}
          />
        ) : null}
        {showHand ? (
          <>
            <line className="vn-dial__hand" x1={handInner.x} y1={handInner.y} x2={mainPt.x} y2={mainPt.y} />
            <circle className="vn-dial__dot" cx={mainPt.x} cy={mainPt.y} r="4" />
          </>
        ) : null}
      </svg>
      <div className="vn-dial__center">
        {center.icon ? (
          <span className="vn-dial__check" aria-hidden="true">
            <Icon name="check" size={18} />
          </span>
        ) : null}
        <strong className="vn-dial__main tnum">{center.main}</strong>
        <span className="vn-dial__sub">{center.sub}</span>
        {stale ? <span className="vn-dial__stale">数据更新延迟</span> : null}
      </div>
      </div>
      <dl className="vn-dial__anchors">
        <div>
          <dt>窗口开始</dt>
          <dd className="tnum">{window?.start ?? '—'}</dd>
        </div>
        <div className={cx('is-main', tone)}>
          <dt>{mainLabel}</dt>
          <dd className="tnum">{mainValue}</dd>
          {chosen &&
          !accountState &&
          state !== 'success' &&
          state !== 'skipped' &&
          mainValue !== chosen ? (
            <span className="vn-dial__hint">设定 {chosen}</span>
          ) : null}
        </div>
        <div>
          <dt>窗口截止</dt>
          <dd className="tnum">{window?.end ?? '—'}</dd>
        </div>
      </dl>
    </div>
  )
}