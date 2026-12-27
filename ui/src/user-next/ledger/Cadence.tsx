/**
 * **功能**
 * 本周节奏：最近几天签到时刻的折线图。
 *
 * **归属**
 * user-next/ledger：纯展示可视化组件；状态与数据由调用方传入。
 *
 * **口径**
 * 折线、散点与平均线由真实签到时刻计算；几何登记在图标来源门的
 * 数据可视化豁免表里，不在图标注册表内。
 */

import { Icon } from '@/components/ui/Icon'
import type { Day } from './types'

function minutes(t: string) {
  const [h, m] = t.split(':').map(Number)
  return h * 60 + m
}

function fmtTime(m: number) {
  const h = Math.floor(m / 60)
  const mm = Math.round(m % 60)
  return `${String(h).padStart(2, '0')}:${String(mm).padStart(2, '0')}`
}

export function WeekRhythm({ days }: { days: Day[] }) {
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
            <Icon name="activity" size={16} className="d-icon" />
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
