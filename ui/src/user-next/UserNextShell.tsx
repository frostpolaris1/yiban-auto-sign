/**
 * **功能**
 * user-next 应用壳：会话守卫、主题切换、三签导航与页面转场。
 *
 * **归属**
 * user-next 隔离层：只负责壳与导航，页面内容走 <Outlet>。
 *
 * **口径**
 * 三签是今天 / 记录 / 我的；账号与设置收进「我的」。
 * 旧路径由 router 重定向，壳内不保留第二套导航。
 * 导航只跟随已落地的路由，切换正文不重挂外壳。
 */

import { useEffect, useLayoutEffect, useRef, type CSSProperties, type MouseEvent } from 'react'
import { Link, Navigate, Outlet, useRouterState } from '@tanstack/react-router'
import { ConnectionNotice } from '@/components/ui/ConnectionNotice'
import { Icon } from '@/components/ui/Icon'
import { ApiError } from '@/lib/api/client'
import { ReadFailure, ReadProgress } from './components/RecoveryNotice'
import { useMe, useSessionExpired } from '@/lib/session'
import { originFromEvent, useTheme } from '@/lib/theme'

type NavItem = {
  to: '/app' | '/app/history' | '/app/me'
  label: string
  icon: 'home' | 'calendar' | 'user'
}

const NAV: readonly NavItem[] = [
  { to: '/app', label: '今天', icon: 'home' },
  { to: '/app/history', label: '记录', icon: 'calendar' },
  { to: '/app/me', label: '我的', icon: 'user' },
]

const TITLES: Record<string, string> = {
  '/app': '今天',
  '/app/history': '记录',
  '/app/me': '我的',
  '/app/me/account': '签到账号',
  '/app/me/account/new': '添加账号',
  '/app/me/time': '签到时间',
  '/app/me/password': '修改密码',
}

function titleFor(pathname: string): string {
  if (TITLES[pathname]) return TITLES[pathname]
  if (pathname.startsWith('/app/history')) return '记录'
  if (pathname.startsWith('/app/me')) return '账号'
  return '签到助手'
}

function returnToTop(event: MouseEvent<HTMLAnchorElement>) {
  if (event.defaultPrevented || event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return
  event.preventDefault()
  const reduce = window.matchMedia('(prefers-reduced-motion: reduce)').matches
  window.scrollTo({ top: 0, behavior: reduce ? 'instant' : 'smooth' })
  document.getElementById('uapp-main')?.focus({ preventScroll: true })
}

function navActive(item: NavItem, pathname: string): boolean {
  if (item.to === '/app') return pathname === '/app'
  if (item.to === '/app/history') return pathname === '/app/history'
  return pathname === '/app/me' || pathname.startsWith('/app/me/')
}

function sectionIndex(pathname: string) {
  return Math.max(0, NAV.findIndex(item => navActive(item, pathname)))
}

function ShellLoading() {
  return (
    <div className="un-root uapp un-shell-loading">
      <div className="un-container un-shell-loading__inner">
        <ReadProgress label="正在确认登录状态" />
      </div>
    </div>
  )
}

export function UserNextShell() {
  const pathname = useRouterState({ select: (state) => state.location.pathname })
  const searchStr = useRouterState({ select: (state) => state.location.searchStr })
  const meQuery = useMe()
  const expired = useSessionExpired()
  const { theme, toggleTheme } = useTheme()
  const current = useRouterState({ select: state => state.resolvedLocation?.pathname ?? state.location.pathname })
  const previous = useRef(current)
  const content = useRef<HTMLDivElement>(null)

  useEffect(() => {
    document.title = titleFor(current) + ' · 签到助手'
  }, [current])

  // 日期筛选、取消离开、主题切换均不重新播放。头像共享转场由原生快照独立处理。
  useLayoutEffect(() => {
    const from = previous.current
    previous.current = current
    const body = content.current
    if (!body || current === from || !current.startsWith('/app')) return
    if (document.activeElement === document.body || document.activeElement?.closest('.un-bar, .sl-capsule')) {
      body.parentElement?.focus({ preventScroll: true })
    }
    if (document.documentElement.dataset.unVt || window.matchMedia('(prefers-reduced-motion: reduce)').matches || !body.animate) return
    const delta = sectionIndex(current) - sectionIndex(from)
    const dx = Math.sign(delta || current.split('/').length - from.split('/').length)
    const style = getComputedStyle(body)
    // Vite 生产构建可把 220ms 压缩成 .22s，Web Animations 始终按毫秒计时。
    const time = style.getPropertyValue('--un-transition').trim()
    const duration = parseFloat(time) * (time.endsWith('ms') ? 1 : 1000)
    if (!Number.isFinite(duration) || duration <= 0) return
    const animation = body.animate([
      { opacity: .64, transform: 'translate(' + dx * 12 + 'px, 4px)' },
      { opacity: 1, transform: 'none' },
    ], {
      id: 'un-route',
      duration,
      easing: style.getPropertyValue('--un-ease').trim(),
    })
    return () => animation.cancel()
  }, [current])

  if (meQuery.isPending) return <ShellLoading />
  if (!meQuery.data) {
    // 退出后公开页可能仍在加载，避免旧页面的守卫抢先把重置流程送回登录页。
    if (pathname === '/login' || pathname === '/forgot-password') return null
    if (!expired && meQuery.isError && !(meQuery.error instanceof ApiError && meQuery.error.status === 401)) {
      return (
        <main className="un-root uapp sl-scope un-connection">
          <ReadFailure title="暂时无法确认登录状态" body="签到助手暂时连不上服务。请检查网络后重试，无需重新输入密码。"
            label="重新连接" busy={meQuery.isFetching} retry={() => void meQuery.refetch()} />
        </main>
      )
    }
    return (
      <Navigate
        to="/login"
        search={expired ? {} : { redirect: `${pathname}${searchStr}` }}
        replace
      />
    )
  }

  const me = meQuery.data
  if (me.role !== 'user') return <Navigate to="/" replace />

  const nextTheme = theme === 'dark' ? '浅色' : '深色'
  const activeIndex = sectionIndex(pathname)
  const navStyle = {
    '--sl-nav-index': String(activeIndex),
    '--sl-nav-count': String(NAV.length),
    '--sl-on-shift': (-activeIndex * 100) / NAV.length + '%',
  } as CSSProperties

  return (
    <div className="un-root uapp sl-scope">
      <a className="un-skip uapp-skip" href="#uapp-main">
        跳到正文
      </a>

      <header className="un-bar uapp-bar">
        <div className="un-container un-bar__inner">
          <div className="un-bar__brand-group">
            <Link to="/app" activeOptions={{ exact: true, includeSearch: false }} className="un-brand uapp-brand" aria-label="签到助手 · 今天">
              <Icon name="check" size={20} className="un-brand__glyph" />
              <span className="un-brand__text">签到助手</span>
            </Link>
          </div>

          {/* 桌面与横屏平板用顶栏页签；窄屏由 nav.css 收起，只留底部胶囊。 */}
          <nav className="un-nav uapp-top-nav" aria-label="主导航" style={navStyle}>
            {NAV.map((item) => (
              <Link
                key={item.to}
                to={item.to}
                className="un-nav__link"
                activeOptions={{ exact: item.to !== '/app/me', includeSearch: false }}
                onClick={current === item.to ? returnToTop : undefined}
              >
                <Icon name={item.icon} size={17} />
                {item.label}
              </Link>
            ))}
          </nav>

          <div className="un-bar__actions uapp-bar-actions">
            <button
              type="button"
              className="un-icon-btn uapp-icon-btn"
              aria-label={`切换到${nextTheme}主题`}
              title={`切换到${nextTheme}主题`}
              onClick={(event) => toggleTheme(originFromEvent(event))}
            >
              <Icon key={theme} name={theme === 'dark' ? 'sun' : 'moon'} size={18} />
            </button>

          </div>
        </div>
      </header>

      <main className="un-main uapp-main" id="uapp-main" tabIndex={-1}>
        <div ref={content} className="un-container">
          <ConnectionNotice />
          {me.must_change_password ? (
            <div className="un-notice" role="status">
              <span>本站登录密码需要重置。</span>
              <Link to="/app/me/password" className="un-link">
                去修改
              </Link>
            </div>
          ) : null}

          <Outlet />
        </div>
      </main>

      <nav
        className="sl-capsule"
        aria-label="主导航"
        style={navStyle}
      >
        <span className="sl-capsule__pill" aria-hidden="true">
          {/* 同一排图标与标签在丸内再画一遍：丸内跟随主题反色、丸外用次要色，
              父子用同一条弹簧反向走，逐帧必然重合。 */}
          <span className="sl-capsule__onrow">
            {NAV.map((item) => (
              <span key={item.to} className="sl-capsule__item sl-capsule__item--on">
                <Icon name={item.icon} size={20} />
                <span className="sl-capsule__label">{item.label}</span>
              </span>
            ))}
          </span>
        </span>
        {NAV.map((item, index) => (
          <Link
            key={item.to}
            to={item.to}
            className="sl-capsule__item"
            activeOptions={{ exact: item.to !== '/app/me', includeSearch: false }}
            onClick={current === item.to ? returnToTop : undefined}
          >
            <Icon name={item.icon} size={20} />
            <span className="sl-capsule__label">{item.label}</span>
            <span className="un-sr-only">{index + 1} / {NAV.length}</span>
          </Link>
        ))}
      </nav>
    </div>
  )
}