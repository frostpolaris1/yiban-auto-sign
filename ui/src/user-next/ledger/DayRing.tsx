/* 由 ui/lab/product/ 同源复制：设计语言以演示稿为准，改样式请改演示稿再同步。
 * 只允许改数据接线与本文件顶部注释，不改标记与类名。 */

import { HERO, FAILURES } from './copy'
import type { DemoState, FailureKind } from './types'
import { Icon } from '@/components/ui/Icon'

const FALLBACK_START = '06:30'
const FALLBACK_END = '07:50'
const WINDOW_START_ANGLE = 240 // 8 o'clock (symmetrical bottom-left)
const WINDOW_ARC = 240 // sweeps clockwise over 12 o'clock to 4 o'clock (480 / 120 deg)
const CX = 120
const CY = 112
const R = 82

function minutes(time: string) {
  const [h, m] = time.split(':').map(Number)
  return h * 60 + m
}

function point(cx: number, cy: number, r: number, deg: number) {
  const rad = ((deg - 90) * Math.PI) / 180
  return { x: cx + r * Math.cos(rad), y: cy + r * Math.sin(rad) }
}

function arcPath(cx: number, cy: number, r: number, from: number, to: number) {
  const delta = to - from
  if (Math.abs(delta) < 0.01) return ''
  const a = point(cx, cy, r, from)
  const b = point(cx, cy, r, to)
  const large = delta > 180 ? 1 : 0
  return `M ${a.x.toFixed(2)} ${a.y.toFixed(2)} A ${r} ${r} 0 ${large} 1 ${b.x.toFixed(2)} ${b.y.toFixed(2)}`
}

function sectorPath(cx: number, cy: number, outer: number, inner: number, from: number, to: number) {
  const delta = to - from
  if (Math.abs(delta) < 0.5) return ''
  const a = point(cx, cy, outer, from)
  const b = point(cx, cy, outer, to)
  const c = point(cx, cy, inner, to)
  const d = point(cx, cy, inner, from)
  const large = delta > 180 ? 1 : 0
  return [
    `M ${a.x.toFixed(2)} ${a.y.toFixed(2)}`,
    `A ${outer} ${outer} 0 ${large} 1 ${b.x.toFixed(2)} ${b.y.toFixed(2)}`,
    `L ${c.x.toFixed(2)} ${c.y.toFixed(2)}`,
    `A ${inner} ${inner} 0 ${large} 0 ${d.x.toFixed(2)} ${d.y.toFixed(2)}`,
    'Z',
  ].join(' ')
}

function parseWindow(range: string) {
  const match = range.match(/(\d{1,2}:\d{2})\s*[–-]\s*(\d{1,2}:\d{2})/)
  if (!match) return { start: FALLBACK_START, end: FALLBACK_END }
  return { start: match[1], end: match[2] }
}

function formatTime(mins: number) {
  const h = Math.floor(mins / 60)
  const m = mins % 60
  return `${String(h).padStart(2, '0')}:${String(m).padStart(2, '0')}`
}

export function DayRing({
  state,
  fail,
  preferred,
  windowRange = `${FALLBACK_START}–${FALLBACK_END}`,
  recoveredAt,
  tone: toneProp,
  nowTime: nowTimeProp,
  expected: expectedProp,
}: {
  state: DemoState
  fail: FailureKind
  preferred: string
  windowRange?: string
  recoveredAt?: string | null
  tone?: 'success' | 'pending' | 'danger' | 'muted'
  nowTime?: string
  expected?: string
}) {
  const c = HERO[state]
  const f = FAILURES[fail]
  const recovered = state === 'waiting' && !!recoveredAt
  const nowTime = nowTimeProp ?? (state === 'failed' ? f.updated : recovered ? (recoveredAt ?? '07:32') : c.updated)
  const expectedTime = expectedProp ?? '07:02'
  const { start, end } = parseWindow(windowRange)
  const startMin = minutes(start)
  const endMin = minutes(end)
  const span = Math.max(1, endMin - startMin)
  const midLabel = formatTime(Math.round((startMin + endMin) / 2))

  const clampAngle = (time: string) => {
    const m = Math.max(startMin, Math.min(endMin, minutes(time)))
    return WINDOW_START_ANGLE + ((m - startMin) / span) * WINDOW_ARC
  }

  const endAngle = WINDOW_START_ANGLE + WINDOW_ARC
  const nowAngle = clampAngle(nowTime)
  const prefAngle = clampAngle(preferred)
  const expectedAngle = clampAngle(expectedTime)

  const leftMin = Math.max(0, endMin - minutes(nowTime))
  const waitMin = Math.max(0, minutes(expectedTime) - minutes(nowTime))

  const tone = toneProp ?? c.tone
  const isLive = state === 'waiting' || recovered
  /* 「非签到时段」是空档的注脚，不是今天的状态。已签完的盘心写着「窗口内已完成」，
     下面再挂一句「非签到时段」会被读成两句互相否定的话；窗口到点仍未签（漏签）时
     它才有意义，用来解释盘为什么停了。 */
  const nowMin = minutes(nowTime)
  const inWindow = nowMin >= startMin && nowMin < endMin
  const showIdleLabel = state !== 'signed' && (!inWindow || fail === 'missed')

  const ticks = Array.from({ length: 9 }, (_, i) => {
    const a = WINDOW_START_ANGLE + (i / 8) * WINDOW_ARC
    return { a, major: i % 2 === 0 }
  })

  const prefOuter = point(CX, CY, R + 9, prefAngle)
  const prefInner = point(CX, CY, R - 5, prefAngle)
  const nowPt = point(CX, CY, R, nowAngle)
  const needleTail = point(CX, CY, R - 18, nowAngle)
  const expectedPt = point(CX, CY, R, expectedAngle)

  const startPt = point(CX, CY, R + 16, WINDOW_START_ANGLE + 2)
  const endPt = point(CX, CY, R + 16, endAngle - 2)

  const centerMain =
    state === 'signed' ? (
      <span className="d-chrono__check">
        <Icon name="check" size={20} className="d-icon" />
      </span>
    ) : recovered ? (
      <strong className="d-chrono__metric tnum">
        {leftMin}
        <em>分</em>
      </strong>
    ) : state === 'waiting' ? (
      <strong className="d-chrono__metric tnum">
        {waitMin}
        <em>分</em>
      </strong>
    ) : fail === 'missed' ? (
      <strong className="d-chrono__ended">已截止</strong>
    ) : (
      <strong className="d-chrono__metric tnum">
        {leftMin}
        <em>分</em>
      </strong>
    )

  const centerSub =
    state === 'signed'
      ? '窗口内已完成'
      : recovered
        ? '内自动重试'
        : state === 'waiting'
          ? '后预计签到'
          : fail === 'missed'
            ? `明天 ${preferred}`
            : '可签到窗口剩余'

  const centerMeta =
    state === 'signed'
      ? `设定时间 ${preferred}，完成时间 ${nowTime}`
      : state === 'waiting' && !recovered
        ? `当前 ${nowTime}，设定时间 ${preferred}`
        : `当前 ${nowTime}，可签到窗口截止 ${end}`

  return (
    <div className={`d-chrono d-chrono--${tone}`} role="img" aria-label={`可签到窗口日晷 ${start} 到 ${end}，${centerMeta}`}>
      <div className="d-chrono__dial">
        <svg viewBox="0 0 240 210" role="img" aria-hidden="true">
          {/* Compressed non-window lower bridge */}
          <path className="d-chrono__idle" d={arcPath(CX, CY, R, 128, 232)} />

          {/* Full 240deg active window base track */}
          <path className="d-chrono__track" d={arcPath(CX, CY, R, WINDOW_START_ANGLE, endAngle)} />

          {/* Soft inner tinted sector behind elapsed progress */}
          {nowAngle > WINDOW_START_ANGLE + 1 ? (
            <path className="d-chrono__sector" d={sectorPath(CX, CY, R - 4, R - 18, WINDOW_START_ANGLE, nowAngle)} />
          ) : null}

          {/* Active elapsed sweep */}
          {nowAngle > WINDOW_START_ANGLE + 0.5 ? (
            <path
              className="d-chrono__progress"
              d={arcPath(CX, CY, R, WINDOW_START_ANGLE, nowAngle)}
              pathLength={100}
            />
          ) : null}

          {/* Remaining window indicator when waiting, recovering, or recoverable failed */}
          {state === 'waiting' && !recovered && expectedAngle > nowAngle + 1 ? (
            <path className="d-chrono__forecast" d={arcPath(CX, CY, R, nowAngle, expectedAngle)} />
          ) : null}
          {(recovered || (state === 'failed' && fail !== 'missed')) && endAngle > nowAngle + 1 ? (
            <path className="d-chrono__runway" d={arcPath(CX, CY, R, nowAngle, endAngle)} />
          ) : null}

          {/* Precision ticks inside the morning window */}
          {ticks.map(({ a, major }, i) => {
            const p1 = point(CX, CY, R - 7, a)
            const p2 = point(CX, CY, R - (major ? 14 : 11), a)
            return (
              <line
                key={i}
                className={major ? 'd-chrono__tick is-major' : 'd-chrono__tick'}
                x1={p1.x}
                y1={p1.y}
                x2={p2.x}
                y2={p2.y}
              />
            )
          })}

          {/* User's preferred time pin */}
          <line
            className="d-chrono__pref"
            x1={prefInner.x}
            y1={prefInner.y}
            x2={prefOuter.x}
            y2={prefOuter.y}
          />

          {/* Expected target ring when waiting */}
          {state === 'waiting' && !recovered ? (
            <circle className="d-chrono__target" cx={expectedPt.x} cy={expectedPt.y} r="4.2" />
          ) : null}

          {/* Precision radial needle to active/now position */}
          <line
            className="d-chrono__needle"
            x1={needleTail.x}
            y1={needleTail.y}
            x2={nowPt.x}
            y2={nowPt.y}
          />

          {/* Live pulse halo when waiting or recovering */}
          {isLive ? <circle className="d-chrono__pulse" cx={nowPt.x} cy={nowPt.y} r="9" /> : null}
          <circle className="d-chrono__dot" cx={nowPt.x} cy={nowPt.y} r="4.5" />

          {/* Crisp scale labels */}
          <text className="d-chrono__scale tnum" x={CX} y={16} textAnchor="middle">{midLabel}</text>
          <text className="d-chrono__scale tnum" x={startPt.x - 4} y={startPt.y + 8} textAnchor="middle">{start}</text>
          <text className="d-chrono__scale tnum" x={endPt.x + 4} y={endPt.y + 8} textAnchor="middle">{end}</text>
          {showIdleLabel ? (
            <text className="d-chrono__idle-label" x={CX} y={182} textAnchor="middle">
              非签到时段
            </text>
          ) : null}
        </svg>

        <div className="d-chrono__center">
          {centerMain}
          <span className="d-chrono__sub">{centerSub}</span>
        </div>
      </div>

      <div className="d-chrono__caption">
        <span className="d-chrono__legend-item">
          <span className="d-chrono__pin-swatch" aria-hidden="true" />
          设定 <strong className="tnum">{preferred}</strong>
        </span>
        <span className="d-chrono__sep" aria-hidden="true" />
        <span className="d-chrono__legend-item">
          <span className="d-chrono__dot-swatch" aria-hidden="true" />
          {state === 'signed' ? '完成' : '当前'} <strong className="tnum">{nowTime}</strong>
        </span>
      </div>
    </div>
  )
}