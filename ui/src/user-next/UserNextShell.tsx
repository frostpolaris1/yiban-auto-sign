/**
 * **功能**
 * user-next 应用壳：会话守卫、纸感顶栏、三签导航与移动底栏。
 *
 * **归属**
 * user-next 隔离层：只负责壳与导航，页面内容走 <Outlet>。
 *
 * **口径**
 * 三签是今天 / 记录 / 我的；账号与设置收进「我的」。
 * 旧路径由 router 重定向，壳内不保留第二套导航。
 * 顶栏与底栏都不使用玻璃、发光或胶囊堆叠；状态只靠字重、细线与雾蓝。
 */

import { useEffect, useState, type CSSProperties, type MouseEvent } from 'react'
import { Link, Navigate, Outlet, useNavigate, useRouterState } from '@tanstack/react-router'
import { Icon } from '@/components/ui/Icon'
import { useMe, useSessionExpired } from '@/lib/session'
import { originFromEvent, useTheme } from '@/lib/theme'

type NavItem = {
  to: '/app' | '/app/history' | '/app/me'
  label: string
  title: string
  icon: 'home' | 'calendar' | 'user'
}

const NAV: readonly NavItem[] = [
  { to: '/app', label: '今天', title: '今天', icon: 'home' },
  { to: '/app/history', label: '记录', title: '记录', icon: 'calendar' },
  { to: '/app/me', label: '我的', title: '我的', icon: 'user' },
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

function plainLeftClick(event: MouseEvent<HTMLElement>): boolean {
  return event.button === 0 && !event.metaKey && !event.ctrlKey && !event.shiftKey && !event.altKey
}

function navActive(item: NavItem, pathname: string): boolean {
  if (item.to === '/app') return pathname === '/app'
  if (item.to === '/app/history') return pathname === '/app/history'
  return pathname === '/app/me' || pathname.startsWith('/app/me/')
}

function ShellLoading() {
  return (
    <div
      className="un-root uapp un-shell-loading"
      role="status"
      aria-busy="true"
      aria-label="正在加载签到助手"
    >
      <div className="un-container un-shell-loading__inner">
        <span className="un-sr-only">正在加载签到助手。</span>
        <span className="un-skeleton un-shell-loading__bar" />
        <span className="un-skeleton un-shell-loading__title" />
        <span className="un-skeleton un-shell-loading__sheet" />
      </div>
    </div>
  )
}

export function UserNextShell() {
  const pathname = useRouterState({ select: (state) => state.location.pathname })
  const searchStr = useRouterState({ select: (state) => state.location.searchStr })
  const navigate = useNavigate()
  const meQuery = useMe()
  const expired = useSessionExpired()
  const { theme, toggleTheme } = useTheme()
  /* 点击即置位：指示丸从按下那一刻开始滑，不等路由渲染完再动。 */
  const [pendingTo, setPendingTo] = useState<string | null>(null)

  useEffect(() => {
    document.title = `${titleFor(pathname)} · 签到助手`
  }, [pathname])

  /* 路由落地后交还给真实地址，避免点空或跳转失败时指示丸停在错的位置。 */
  useEffect(() => {
    setPendingTo(null)
  }, [pathname])

  if (meQuery.isPending) return <ShellLoading />
  if (!meQuery.data) {
    if (pathname === '/login') return null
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
  const routeTo = NAV.find((item) => navActive(item, pathname))?.to ?? NAV[0].to
  const activeTo = pendingTo ?? routeTo
  const activeIndex = Math.max(0, NAV.findIndex((item) => item.to === activeTo))

  return (
    <div className="un-root uapp sl-scope">
      <a className="un-skip uapp-skip" href="#uapp-main">
        跳到正文
      </a>

      <header className="un-bar uapp-bar">
        <div className="un-container un-bar__inner">
          <div className="un-bar__brand-group">
            <Link to="/app" className="un-brand uapp-brand" aria-label="签到助手 · 今天">
              <Icon name="check" size={20} className="un-brand__glyph" />
              <span className="un-brand__text">签到助手</span>
            </Link>
          </div>

          {/* 桌面与横屏平板用顶栏页签；窄屏由 nav.css 收起，只留底部胶囊。 */}
          <nav className="un-nav uapp-top-nav" aria-label="主导航">
            {NAV.map((item) => (
              <Link
                key={item.to}
                to={item.to}
                className="un-nav__link"
                activeOptions={{ exact: item.to !== '/app/me' }}
                aria-current={item.to === activeTo ? 'page' : undefined}
              >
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
              <Icon name={theme === 'dark' ? 'sun' : 'moon'} size={18} />
            </button>

          </div>
        </div>
      </header>

      <main className="un-main uapp-main" id="uapp-main" tabIndex={-1}>
        <div className="un-container">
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
        style={{
          '--sl-nav-index': String(activeIndex),
          '--sl-nav-count': String(NAV.length),
          /* 白字层要反向退同样的格数：父 +1 格、子 -1 格，位移之和恒为 0 */
          '--sl-on-shift': (-activeIndex * 100) / NAV.length + '%',
        } as CSSProperties}
      >
        <span className="sl-capsule__pill" aria-hidden="true">
          {/* 同一排图标与标签在丸内再画一遍：丸内恒纯白、丸外恒次要色，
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
        {NAV.map((item, index) => {
          const active = item.to === activeTo
          return (
            <Link
              key={item.to}
              to={item.to}
              className="sl-capsule__item"
              activeOptions={{ exact: item.to !== '/app/me' }}
              aria-current={active ? 'page' : undefined}
              onClick={(event) => {
                if (active || !plainLeftClick(event)) return
                event.preventDefault()
                setPendingTo(item.to)
                /* 不走整页叠化：根快照会连底栏一起淡入淡出，
                   中途出现两个指示丸重影；指示丸自己滑过去就够了。 */
                void navigate({ to: item.to })
              }}
            >
              <Icon name={item.icon} size={20} />
              <span className="sl-capsule__label">{item.label}</span>
              <span className="un-sr-only">{index + 1} / {NAV.length}</span>
            </Link>
          )
        })}
      </nav>    </div>
  )
}