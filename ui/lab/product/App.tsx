import { useEffect, useMemo, useRef, useState } from 'react'
import type { ReactNode } from 'react'
import { STATUS_LABEL, accountById, makeAccounts, makeDays, makeHistory } from './data'
import type { Account, DemoState, FailureKind, Page, SheetState, Theme } from './types'
import { Icon } from './components/Icon'
import { CapsuleNav } from './components/CapsuleNav'
import { SheetFrame } from './components/UI'
import {
  AddSheet,
  AttemptsSheet,
  DaySheet,
  HelpSheet,
  LimitSheet,
  PauseSheet,
  PrivacySheet,
  ReceiptSheet,
  ReloginSheet,
  RemoveSheet,
  TimeSheet,
  VerifySheet, ChangelogSheet} from './components/Sheets'
import { APP_VERSION, ICP_BEIAN } from './version'
import { TodayPage } from './pages/Today'
import { RecordsPage } from './pages/Records'
import { MePage } from './pages/Me'
import { AccountsPage } from './pages/Accounts'
import { AccountDetailPage } from './pages/AccountDetail'
import { SettingsPage } from './pages/Settings'

const PAGE_TITLE: Record<Page, string> = {
  today: '今天',
  records: '记录',
  accounts: '账号管理',
  account: '账号详情',
  settings: '签到与提醒',
  me: '我的',
}

function SiteHeader({
  theme,
  onTheme,
  onHelp,
  onRoot,
  dock,
}: {
  theme: Theme
  onTheme: (el: HTMLButtonElement) => void
  onHelp: () => void
  onRoot: (page: Page) => void
  dock?: ReactNode
}) {
  return (
    <header className="d-sitehead">
      <div className="d-sitehead__inner">
        <button type="button" className="d-sitebrand" onClick={() => onRoot('today')} aria-label="签到助手首页">
          <span className="d-logo" aria-hidden="true">
            <Icon name="brand" size={18} />
          </span>
          <span className="d-sitebrand__name">签到助手</span>
        </button>

        <div className="d-siteactions">
          {dock}
          <button
            type="button"
            className="d-siteicon"
            aria-label={theme === 'dark' ? '切换到浅色' : '切换到深色'}
            title={theme === 'dark' ? '切换到浅色' : '切换到深色'}
            onClick={(e) => onTheme(e.currentTarget)}
          >
            <Icon name={theme === 'dark' ? 'sun' : 'moon'} size={18} />
          </button>
          <button
            type="button"
            className="d-siteicon"
            aria-label="打开使用帮助"
            title="使用帮助"
            onClick={onHelp}
          >
            <Icon name="help" size={18} />
          </button>
        </div>
      </div>
    </header>
  )
}

export function App({
  state,
  fail,
  mode,
  theme,
  recoveredAt,
  onRecoveredAt,
  onState,
  onMode,
  onTheme,
  initialPage = 'today',
  onPageChange,
  dock,
}: {
  state: DemoState
  fail: FailureKind
  mode: 'single' | 'multi' | 'empty'
  theme: Theme
  recoveredAt: string | null
  onRecoveredAt: (v: string | null) => void
  onState: (s: DemoState) => void
  onMode: (m: 'single' | 'multi' | 'empty') => void
  onTheme: (el: HTMLButtonElement) => void
  initialPage?: Page
  onPageChange?: (page: Page) => void
  dock?: ReactNode
}) {
  const [accounts, setAccounts] = useState<Account[]>(() => makeAccounts(mode, state, fail))
  const [mail, setMail] = useState(true)
  const [stack, setStack] = useState<Page[]>(() => {
    if (initialPage === 'accounts') return ['accounts']
    if (initialPage === 'account') return ['accounts', 'account']
    if (initialPage === 'settings') return ['settings']
    return [initialPage]
  })
  const [accountId, setAccountId] = useState<string | null>(() =>
    initialPage === 'account' ? accounts[0]?.id ?? null : null,
  )
  const [sheet, setSheet] = useState<SheetState | null>(null)
  const [sheetSession, setSheetSession] = useState(0)
  const lastSheetRef = useRef<SheetState | null>(null)
  if (sheet) lastSheetRef.current = sheet
  const [viewDir, setViewDir] = useState<'root' | 'push' | 'pop'>('root')
  const [toast, setToast] = useState('')
  const lastToastRef = useRef('')
  if (toast) lastToastRef.current = toast
  const [undoAction, setUndoAction] = useState<null | (() => void)>(null)
  const toastElRef = useRef<HTMLDivElement>(null)
  const days = useMemo(() => makeDays(state, fail, !!recoveredAt), [state, fail, recoveredAt])
  const history = useMemo(() => makeHistory(state, fail, !!recoveredAt), [state, fail, recoveredAt])
  const toastTimer = useRef<ReturnType<typeof setTimeout> | null>(null)
  const skipReset = useRef(false)

  const openSheet = (next: SheetState) => {
    setSheetSession((n) => n + 1)
    setSheet(next)
  }

  const closeSheet = () => {
    setSheet(null)
  }

  useEffect(() => {
    const el = toastElRef.current
    if (!el) return
    if (!toast) el.setAttribute('inert', '')
    else el.removeAttribute('inert')
  }, [toast])

  useEffect(() => {
    if (skipReset.current) {
      skipReset.current = false
      return
    }
    setAccounts(makeAccounts(mode, state, fail))
    setSheet(null)
  }, [mode, state, fail])

  const prevMode = useRef(mode)
  useEffect(() => {
    if (prevMode.current === mode) return
    prevMode.current = mode
    if (mode === 'single' || mode === 'empty') {
      setStack((s) => (s.includes('account') ? ['accounts'] : s))
    }
  }, [mode])

  useEffect(
    () => () => {
      if (toastTimer.current) clearTimeout(toastTimer.current)
    },
    [],
  )

  const notify = (message: string, undo?: () => void) => {
    setToast(message)
    setUndoAction(undo ? () => undo : null)
    if (toastTimer.current) clearTimeout(toastTimer.current)
    toastTimer.current = setTimeout(() => {
      setToast('')
      setUndoAction(null)
    }, undo ? 8000 : 3200)
  }

  const runUndo = () => {
    if (!undoAction) return
    const fn = undoAction
    setToast('')
    setUndoAction(null)
    if (toastTimer.current) clearTimeout(toastTimer.current)
    fn()
    setToast('已撤销上次操作，状态已恢复')
    toastTimer.current = setTimeout(() => setToast(''), 2800)
  }

  const exportCsv = () => {
    const cell = (value: string | null | undefined) => `"${String(value ?? '').replace(/"/g, '""')}"`
    const rows = [
      ['日期', '星期', '状态', '时间', '说明'],
      ...history.map((d) => [d.key, d.weekday, STATUS_LABEL[d.status], d.time ?? '', d.reason ?? '']),
    ]
    const csv = '\ufeff' + rows.map((row) => row.map(cell).join(',')).join('\r\n')
    const blob = new Blob([csv], { type: 'text/csv;charset=utf-8' })
    const url = URL.createObjectURL(blob)
    const a = document.createElement('a')
    a.href = url
    a.download = 'yiban-sign-records.csv'
    document.body.appendChild(a)
    a.click()
    a.remove()
    setTimeout(() => URL.revokeObjectURL(url), 1000)
    notify(`已导出 ${history.length} 天签到记录（CSV）`)
  }

  const page = stack[stack.length - 1]
  const selected = accountById(accounts, accountId)
  const effectivePage: Page = page === 'account' && !selected ? 'accounts' : page

  useEffect(() => {
    document.title = `签到助手 · ${PAGE_TITLE[effectivePage]}`
    onPageChange?.(effectivePage)
  }, [effectivePage, onPageChange])

  const goRoot = (next: Page) => {
    setViewDir('root')
    setStack([next])
    setSheet(null)
    window.scrollTo({ top: 0, behavior: 'smooth' })
  }
  const push = (next: Page) => {
    setViewDir('push')
    setStack((s) => [...s, next])
    setSheet(null)
    window.scrollTo({ top: 0, behavior: 'instant' as ScrollBehavior })
  }
  const back = () => {
    setViewDir('pop')
    setStack((s) => (s.length > 1 ? s.slice(0, -1) : ['today']))
    setSheet(null)
  }
  const openAccount = (id: string) => {
    setAccountId(id)
    push('account')
  }

  const updateStatus = (id: string, status: Account['status'], message: string) => {
    const snapshot = accounts
    setAccounts((list) =>
      list.map((a) =>
        a.id === id
          ? {
              ...a,
              status,
              nextRun: status === 'active' ? `明天 ${a.preferred}` : status === 'paused_user' ? '已暂停' : a.nextRun,
              today:
                status === 'paused_user'
                  ? a.today.tone === 'success'
                    ? a.today
                    : state === 'waiting'
                      ? { label: '今日已排队，暂停明天生效', time: null, tone: 'pending' as const }
                      : { label: '已暂停，今日停止自动重试', time: null, tone: 'muted' as const }
                  : status === 'active'
                    ? a.today.tone === 'success'
                      ? a.today
                      : { label: '已恢复，等待下次自动签到', time: null, tone: 'pending' as const }
                    : a.today,
            }
          : a,
      ),
    )
    notify(message, () => setAccounts(snapshot))
  }

  const failAction = () => {
    if (state !== 'failed') return
    if (fail === 'auth') {
      const target = accounts.find((a) => a.status === 'credential_error') ?? accounts[0]
      if (target) openSheet({ kind: 'relogin', accountId: target.id })
    } else if (fail === 'captcha') {
      openSheet({ kind: 'verify' })
    } else if (fail === 'missed') {
      goRoot('records')
    } else {
      notify('已发起手动签到，结果将更新至回执')
    }
  }

  const addAccount = (input: { school: string; phone: string }) => {
    const account: Account = {
      id: 'a-new-' + accounts.length,
      name: '校园账号',
      school: input.school,
      phone: input.phone,
      status: 'pending',
      preferred: '06:45',
      todayPreferred: '06:45',
      window: '06:30–07:50',
      nextRun: '审核通过后开始',
      today: { label: '待审核，暂不签到', time: null, tone: 'muted' },
    }
    setAccounts((list) => [...list, account])
    if (mode === 'empty') {
      skipReset.current = true
      onMode('single')
    }
    setSheet(null)
    notify('已提交绑定，等待管理员审核')
    setViewDir('root')
    setStack(['accounts'])
  }

  const renderedSheet = sheet ?? lastSheetRef.current
  const sheetAccount =
    renderedSheet && 'accountId' in renderedSheet
      ? accounts.find((a) => a.id === renderedSheet.accountId)
      : undefined

  return (
    <div className="d-app">
      <SiteHeader
        theme={theme}
        onTheme={onTheme}
        onHelp={() => openSheet({ kind: 'help' })}
        onRoot={goRoot}
        dock={dock}
      />
      <main className={`d-view d-view--${viewDir}`} key={effectivePage}>
        {effectivePage === 'today' ? (
          <TodayPage
            state={state}
            fail={fail}
            days={days}
            account={accounts[0]}
            recoveredAt={recoveredAt}
            onReceipt={() => openSheet({ kind: 'receipt' })}
            onAction={failAction}
            onAttempts={() => openSheet({ kind: 'attempts' })}
            onBind={() => openSheet({ kind: 'add' })}
            onOpenAccount={() => accounts[0] && openAccount(accounts[0].id)}
            onEditTime={() => accounts[0] && openSheet({ kind: 'time', accountId: accounts[0].id })}
            onOpenSettings={() => goRoot('settings')}
            onRecords={() => goRoot('records')}
            onDay={(day) => openSheet({ kind: 'day', day })}
          />
        ) : effectivePage === 'records' ? (
          <RecordsPage
            days={history}
            account={accounts[0]}
            onDay={(day) => openSheet({ kind: 'day', day })}
            onBind={() => openSheet({ kind: 'add' })}
            onExport={exportCsv}
          />
        ) : effectivePage === 'me' ? (
          <MePage
            account={accounts[0]}
            accountCount={accounts.length}
            onAccounts={() => push('accounts')}
            onSettings={() => push('settings')}
            onHelp={() => openSheet({ kind: 'help' })}
            onPrivacy={() => openSheet({ kind: 'privacy' })}
            onChangelog={() => openSheet({ kind: 'changelog' })}
            onAccountDetail={() => (accounts[0] ? openAccount(accounts[0].id) : push('accounts'))}
          />
        ) : effectivePage === 'accounts' ? (
          <AccountsPage
            accounts={accounts}
            mode={mode}
            onBack={stack.length > 1 ? back : undefined}
            onAdd={() => openSheet({ kind: mode === 'empty' ? 'add' : 'limit' })}
            onLimit={() => openSheet({ kind: 'limit' })}
            onOpen={openAccount}
            onPause={(id) => openSheet({ kind: 'pause', accountId: id })}
            onResume={(id) => updateStatus(id, 'active', '已恢复自动签到，明天按设定时间执行')}
            onRelogin={(id) => openSheet({ kind: 'relogin', accountId: id })}
          />
        ) : effectivePage === 'account' && selected ? (
          <AccountDetailPage
            account={selected}
            onBack={back}
            onPause={() => openSheet({ kind: 'pause', accountId: selected.id })}
            onResume={() => updateStatus(selected.id, 'active', '已恢复自动签到，明天按设定时间执行')}
            onRelogin={() => openSheet({ kind: 'relogin', accountId: selected.id })}
            onRemove={() => openSheet({ kind: 'remove', accountId: selected.id })}
            onTime={() => openSheet({ kind: 'time', accountId: selected.id })}
          />
        ) : (
          <SettingsPage
            account={accounts[0]}
            mail={mail}
            onMail={() => {
              const prev = mail
              const next = !prev
              setMail(next)
              notify(next ? '已开启失败邮件提醒' : '已关闭失败邮件提醒', () => setMail(prev))
            }}
            onTime={() => {
              if (!accounts[0]) {
                notify('尚未绑定账号，请先绑定校园账号')
                return
              }
              openSheet({ kind: 'time', accountId: accounts[0].id })
            }}
            onBack={stack.length > 1 ? back : undefined}
          />
        )}
      </main>
      <footer className="d-pagefoot">
        <div className="d-pagefoot__top">
          <span className="d-pagefoot__primary">
            <Icon name="lock" size={14} />
            凭据仅留本机，数据不上传
          </span>
          <button
            type="button"
            className="d-pagefoot__version tnum"
            onClick={() => openSheet({ kind: 'changelog' })}
          >
            数据快照 {days[6].month}月{days[6].date}日 07:02 · {APP_VERSION}
            <Icon name="chevron" size={14} />
          </button>
        </div>
        <div className="d-pagefoot__legal">
          <span>© 2026 frostpolaris1</span>
          <span className="d-pagefoot__dot" aria-hidden="true">·</span>
          <a
            className="d-pagefoot__link"
            href="https://github.com/frostpolaris1/yiban-auto-sign/blob/main/LICENSE"
            target="_blank"
            rel="noreferrer noopener"
          >
            AGPL-3.0
          </a>
          <span className="d-pagefoot__dot" aria-hidden="true">·</span>
          <a
            className="d-pagefoot__link"
            href="https://github.com/frostpolaris1/yiban-auto-sign"
            target="_blank"
            rel="noreferrer noopener"
          >
            <Icon name="brand" size={14} />
            GitHub
          </a>
          {ICP_BEIAN ? (
            <>
              <span className="d-pagefoot__dot" aria-hidden="true">·</span>
              <span className="d-pagefoot__beian tnum">{ICP_BEIAN}</span>
            </>
          ) : null}
        </div>
      </footer>
      <SheetFrame open={!!sheet} onClose={closeSheet}>
        <div key={sheetSession}>
          {renderedSheet?.kind === 'changelog' ? <ChangelogSheet onClose={closeSheet} /> : null}
          {renderedSheet?.kind === 'receipt' ? (
            <ReceiptSheet
              date={days[6].fullDate}
              preferred={accounts[0]?.todayPreferred ?? accounts[0]?.preferred ?? '06:45'}
              onClose={closeSheet}
            />
          ) : null}
          {renderedSheet?.kind === 'attempts' ? <AttemptsSheet fail={fail} onClose={closeSheet} /> : null}
          {renderedSheet?.kind === 'verify' ? (
            <VerifySheet
              onClose={closeSheet}
              onDone={() => {
                onRecoveredAt('07:32')
                onState('waiting')
                notify('人工验证已确认，今日签到将自动重试')
              }}
            />
          ) : null}
          {renderedSheet?.kind === 'day' ? <DaySheet day={renderedSheet.day} onClose={closeSheet} /> : null}
          {renderedSheet?.kind === 'time' && sheetAccount ? (
            <TimeSheet
              account={sheetAccount}
              onClose={closeSheet}
              onSave={(time) => {
                const snapshot = accounts
                setAccounts((list) =>
                  list.map((a) => (a.id === sheetAccount.id ? { ...a, preferred: time, nextRun: `明天 ${time}` } : a)),
                )
                setSheet(null)
                notify(`设定时间已改为 ${time}，明天起生效`, () => setAccounts(snapshot))
              }}
            />
          ) : null}
          {renderedSheet?.kind === 'relogin' && sheetAccount ? (
            <ReloginSheet
              account={sheetAccount}
              onClose={closeSheet}
              onDone={() => {
                setAccounts((list) =>
                  list.map((a) =>
                    a.id === sheetAccount.id
                      ? {
                          ...a,
                          status: 'active',
                          nextRun: `明天 ${a.preferred}`,
                          today: { label: '已重新登录，正在自动重试', time: null, tone: 'pending' as const },
                        }
                      : a,
                  ),
                )
                setSheet(null)
                notify('已重新登录，今日签到将自动重试')
                if (state === 'failed' && fail === 'auth') {
                  skipReset.current = true
                  onRecoveredAt('07:32')
                  onState('waiting')
                }
              }}
            />
          ) : null}
          {renderedSheet?.kind === 'pause' && sheetAccount ? (
            <PauseSheet
              account={sheetAccount}
              onClose={closeSheet}
              onConfirm={() => {
                const id = sheetAccount.id
                setSheet(null)
                updateStatus(id, 'paused_user', '已暂停自动签到，明天起停止执行')
              }}
            />
          ) : null}
          {renderedSheet?.kind === 'remove' && sheetAccount ? (
            <RemoveSheet
              account={sheetAccount}
              onClose={closeSheet}
              onConfirm={() => {
                const id = sheetAccount.id
                const snapshot = accounts
                const prevStack = stack
                const prevId = accountId
                setAccounts((list) => list.filter((a) => a.id !== id))
                setSheet(null)
                setStack(['accounts'])
                notify('已移除校园账号，历史回执保留 7 天', () => {
                  setAccounts(snapshot)
                  setAccountId(prevId)
                  setStack(prevStack)
                })
              }}
            />
          ) : null}
          {renderedSheet?.kind === 'add' ? <AddSheet onClose={closeSheet} onDone={addAccount} /> : null}
          {renderedSheet?.kind === 'limit' ? (
            <LimitSheet
              onClose={closeSheet}
              onPreview={() => {
                setSheet(null)
                onMode('multi')
                setStack(['accounts'])
              }}
            />
          ) : null}
          {renderedSheet?.kind === 'privacy' ? <PrivacySheet onClose={closeSheet} /> : null}
          {renderedSheet?.kind === 'help' ? <HelpSheet onClose={closeSheet} /> : null}
        </div>
      </SheetFrame>
      <div
        ref={toastElRef}
        className="d-toast"
        role="status"
        aria-live="polite"
        data-open={toast ? 'true' : 'false'}
        aria-hidden={!toast}
      >
        <span className="d-toast__icon" aria-hidden="true">
          <Icon name="checkCircle" size={16} />
        </span>
        <span>{toast || lastToastRef.current}</span>
        {undoAction ? (
          <button type="button" className="d-toast__undo" onClick={runUndo}>
            撤销
          </button>
        ) : null}
      </div>
      <CapsuleNav page={effectivePage} onNavigate={goRoot} />
    </div>
  )
}
