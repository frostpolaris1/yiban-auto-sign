import type { Page } from '../types'
import { Icon } from './Icon'

type Tab = { id: Page; label: string; icon: string }

const TABS: Tab[] = [
  { id: 'today', label: '今天', icon: 'clock' },
  { id: 'records', label: '记录', icon: 'list' },
  { id: 'accounts', label: '账号', icon: 'users' },
  { id: 'me', label: '我的', icon: 'user' },
]

/**
 * Bottom floating capsule navigation.
 * The only floating surface in the product: everything else is paper on paper.
 */
export function CapsuleNav({ page, onNavigate }: { page: Page; onNavigate: (page: Page) => void }) {
  const active: Page = page === 'account' ? 'accounts' : page === 'settings' ? 'me' : page
  const index = Math.max(0, TABS.findIndex((tab) => tab.id === active))

  return (
    <nav
      className="d-capsule"
      aria-label="主导航"
      style={{ ['--nav-index' as string]: index, ['--nav-count' as string]: TABS.length }}
    >
      <span className="d-capsule__pill" aria-hidden="true" />
      {TABS.map((tab) => (
        <button
          key={tab.id}
          type="button"
          className="d-capsule__item"
          aria-current={active === tab.id ? 'page' : undefined}
          onClick={() => onNavigate(tab.id)}
        >
          <Icon name={tab.icon} size={18} />
          <span className="d-capsule__label">{tab.label}</span>
        </button>
      ))}
    </nav>
  )
}
