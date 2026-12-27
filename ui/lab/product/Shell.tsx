import { useEffect, useRef, useState } from 'react'
import { flushSync } from 'react-dom'
import type { AccountMode, DemoState, FailureKind, Page, Theme } from './types'
import { App } from './App'
import { Icon } from './components/Icon'

const FAIL_ORDER: FailureKind[] = ['auth', 'timeout', 'captcha', 'missed']
const PAGE_SET: Page[] = ['today', 'records', 'me', 'accounts', 'account', 'settings']

const STATE_LABEL: Record<DemoState, string> = {
  signed: '已签到',
  waiting: '待签到',
  failed: '未签到',
}

const MODE_LABEL: Record<AccountMode, string> = {
  single: '单账号',
  multi: '多账号',
  empty: '空账号',
}

const FAIL_LABEL: Record<FailureKind, string> = {
  auth: '登录过期',
  timeout: '平台超时',
  captcha: '人工验证',
  missed: '窗口已过',
}

function readState(): DemoState {
  const v = new URLSearchParams(window.location.search).get('state')
  return v === 'waiting' || v === 'failed' ? v : 'signed'
}
function readFail(): FailureKind {
  const v = new URLSearchParams(window.location.search).get('fail')
  return FAIL_ORDER.includes(v as FailureKind) ? (v as FailureKind) : 'auth'
}
function readTheme(): Theme {
  const v = new URLSearchParams(window.location.search).get('theme')
  return v === 'dark' ? 'dark' : 'light'
}
function readMode(): AccountMode {
  const v = new URLSearchParams(window.location.search).get('mode')
  return v === 'multi' || v === 'empty' ? v : 'single'
}
function readPage(): Page {
  const v = new URLSearchParams(window.location.search).get('page')
  return PAGE_SET.includes(v as Page) ? (v as Page) : 'today'
}
function readRecovered(): boolean {
  const v = new URLSearchParams(window.location.search).get('recovered')
  return v === '1' || v === 'true'
}

type TransitionDocument = Document & {
  startViewTransition?: (callback: () => void) => { finished: Promise<void> }
}

function DemoDock({
  state,
  fail,
  mode,
  recovered,
  onState,
  onFail,
  onMode,
  onRecovered,
}: {
  state: DemoState
  fail: FailureKind
  mode: AccountMode
  recovered: boolean
  onState: (s: DemoState) => void
  onFail: (f: FailureKind) => void
  onMode: (m: AccountMode) => void
  onRecovered: () => void
}) {
  const [open, setOpen] = useState(false)
  const dockRef = useRef<HTMLDivElement>(null)
  const panelRef = useRef<HTMLDivElement>(null)

  useEffect(() => {
    const panel = panelRef.current
    if (!panel) return
    if (!open) panel.setAttribute('inert', '')
    else panel.removeAttribute('inert')
  }, [open])

  useEffect(() => {
    if (!open) return
    const onDown = (e: MouseEvent) => {
      if (dockRef.current && !dockRef.current.contains(e.target as Node)) setOpen(false)
    }
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') setOpen(false)
    }
    document.addEventListener('mousedown', onDown)
    document.addEventListener('keydown', onKey)
    return () => {
      document.removeEventListener('mousedown', onDown)
      document.removeEventListener('keydown', onKey)
    }
  }, [open])

  const summary = recovered
    ? '自动重试中'
    : state === 'failed'
      ? FAIL_LABEL[fail]
      : STATE_LABEL[state]
  const tone = recovered || state === 'signed' ? 'ok' : state === 'failed' ? 'danger' : 'warn'

  return (
    <aside className="d-dock" ref={dockRef} aria-label="交互预览控制">
      <div
        ref={panelRef}
        className="d-dock__panel"
        id="d-dock-panel"
        role="region"
        aria-label="切换预览状态"
        data-open={open ? 'true' : 'false'}
        aria-hidden={!open}
      >
        <div className="d-dock__head">
          <span>场景预览</span>
          <button type="button" className="d-dock__close" aria-label="收起预览面板" onClick={() => setOpen(false)}>
            <Icon name="close" size={14} />
          </button>
        </div>
        <div className="d-dock__row">
          <span className="d-dock__label">状态</span>
          <div className="d-dock__seg" role="group" aria-label="签到状态">
            {(['signed', 'waiting', 'failed'] as DemoState[]).map((s) => (
              <button
                key={s}
                type="button"
                aria-pressed={state === s && !recovered}
                onClick={() => onState(s)}
              >
                {STATE_LABEL[s]}
              </button>
            ))}
            <button
              type="button"
              aria-pressed={recovered}
              onClick={onRecovered}
            >
              自动重试
            </button>
          </div>
        </div>
        {state === 'failed' ? (
          <div className="d-dock__row">
            <span className="d-dock__label">原因</span>
            <div className="d-dock__seg" role="group" aria-label="失败原因">
              {FAIL_ORDER.map((f) => (
                <button key={f} type="button" aria-pressed={fail === f} onClick={() => onFail(f)}>
                  {FAIL_LABEL[f]}
                </button>
              ))}
            </div>
          </div>
        ) : null}
        <div className="d-dock__row">
          <span className="d-dock__label">账号</span>
          <div className="d-dock__seg" role="group" aria-label="账号形态">
            {(['single', 'multi', 'empty'] as AccountMode[]).map((m) => (
              <button key={m} type="button" aria-pressed={mode === m} onClick={() => onMode(m)}>
                {MODE_LABEL[m]}
              </button>
            ))}
          </div>
        </div>
        <p className="d-dock__note">切换演示场景将重置当前临时修改。</p>
      </div>
      <button
        type="button"
        className={`d-dock__trigger${open ? ' is-open' : ''}`}
        aria-expanded={open}
        aria-controls="d-dock-panel"
        aria-label={`演示场景：${summary}`}
        title={`演示场景：${summary}`}
        onClick={() => setOpen((v) => !v)}
      >
        <Icon name="sliders" size={16} />
        <span className="d-dock__pill-val">{summary}</span>
        <span className="d-dock__dot" data-tone={tone} aria-hidden="true" />
      </button>
    </aside>
  )
}

export function Shell() {
  const [state, setState] = useState<DemoState>(() => (readRecovered() ? 'waiting' : readState()))
  const [fail, setFail] = useState<FailureKind>(readFail)
  const [theme, setTheme] = useState<Theme>(readTheme)
  const [mode, setMode] = useState<AccountMode>(readMode)
  const [activePage, setActivePage] = useState<Page>(readPage)
  const [recoveredAt, setRecoveredAt] = useState<string | null>(() => (readRecovered() ? '07:32' : null))

  useEffect(() => {
    document.documentElement.dataset.theme = theme
    const meta = document.querySelector('meta[name="theme-color"]')
    if (meta) meta.setAttribute('content', theme === 'dark' ? '#000000' : '#f4f5f7')
    const url = new URL(window.location.href)
    url.searchParams.set('theme', theme)
    url.searchParams.set('state', state)
    url.searchParams.set('fail', fail)
    url.searchParams.set('mode', mode)
    url.searchParams.set('page', activePage)
    if (recoveredAt) url.searchParams.set('recovered', '1')
    else url.searchParams.delete('recovered')
    try {
      window.history.replaceState(null, '', url)
    } catch {
      /* file:// */
    }
  }, [theme, state, fail, mode, activePage, recoveredAt])

  const toggleTheme = (origin: HTMLButtonElement) => {
    const next: Theme = theme === 'dark' ? 'light' : 'dark'
    const reduce = window.matchMedia('(prefers-reduced-motion: reduce)').matches
    const doc = document as TransitionDocument
    const rect = origin.getBoundingClientRect()
    const x = rect.left + rect.width / 2
    const y = rect.top + rect.height / 2
    const radius = Math.hypot(Math.max(x, window.innerWidth - x), Math.max(y, window.innerHeight - y))
    if (!doc.startViewTransition || reduce) {
      // Fallback: a real expanding circle for browsers without View Transitions.
      if (reduce || !document.body.animate) {
        setTheme(next)
        return
      }
      const veil = document.createElement('div')
      veil.setAttribute('aria-hidden', 'true')
      veil.style.cssText = [
        'position:fixed',
        'inset:0',
        'z-index:9999',
        'pointer-events:none',
        `background:${next === 'dark' ? '#000000' : '#f4f5f7'}`,
        `clip-path:circle(0px at ${x}px ${y}px)`,
        'will-change:clip-path',
      ].join(';')
      document.body.appendChild(veil)
      const anim = veil.animate(
        [
          { clipPath: `circle(0px at ${x}px ${y}px)` },
          { clipPath: `circle(${radius}px at ${x}px ${y}px)` },
        ],
        { duration: 480, easing: 'cubic-bezier(0.32, 0.72, 0, 1)', fill: 'forwards' },
      )
      anim.finished
        .then(() => {
          flushSync(() => setTheme(next))
          document.documentElement.dataset.theme = next
          veil.remove()
        })
        .catch(() => veil.remove())
      return
    }
    const root = document.documentElement
    root.style.setProperty('--theme-x', `${x}px`)
    root.style.setProperty('--theme-y', `${y}px`)
    root.style.setProperty('--theme-r', `${radius}px`)
    const transition = doc.startViewTransition(() => {
      flushSync(() => setTheme(next))
      document.documentElement.dataset.theme = next
    })
    transition.finished.catch(() => {
      /* interrupted transition */
    })
  }

  return (
    <div className="product-shell" data-theme={theme}>
      <App
        state={state}
        fail={fail}
        mode={mode}
        theme={theme}
        recoveredAt={recoveredAt}
        onRecoveredAt={setRecoveredAt}
        onState={(s) => {
          if (s !== 'waiting') setRecoveredAt(null)
          setState(s)
        }}
        onMode={setMode}
        onTheme={toggleTheme}
        initialPage={readPage()}
        onPageChange={setActivePage}
        dock={
          <DemoDock
            state={state}
            fail={fail}
            mode={mode}
            recovered={state === 'waiting' && !!recoveredAt}
            onState={(s) => {
              setRecoveredAt(null)
              setState(s)
            }}
            onFail={(f) => {
              setRecoveredAt(null)
              setFail(f)
              setState('failed')
            }}
            onMode={setMode}
            onRecovered={() => {
              setRecoveredAt('07:32')
              setState('waiting')
            }}
          />
        }
      />
    </div>
  )
}
