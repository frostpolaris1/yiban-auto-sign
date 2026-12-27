import { APP_VERSION } from '../version'
import { maskPhone } from '../data'
import type { Account } from '../types'
import { AccountStatusChip, Chip } from '../components/UI'
import { Icon } from '../components/Icon'

export function MePage({
  account,
  accountCount,
  onAccounts,
  onSettings,
  onHelp,
  onPrivacy,
  onChangelog,
  onAccountDetail,
}: {
  account?: Account
  accountCount: number
  onAccounts: () => void
  onSettings: () => void
  onHelp: () => void
  onPrivacy: () => void
  onChangelog: () => void
  onAccountDetail: () => void
}) {
  return (
    <div className="d-container d-narrow-page">
      <div className="d-page__head d-page__head--plain">
        <div>
          <h1>我的</h1>
          <p className="d-page__sub">管理校园账号、设定时间、提醒与隐私说明</p>
        </div>
      </div>

      <div className="d-narrow-body">
        {account ? (
          <button
            type="button"
            className="d-panel d-me-card"
            onClick={onAccountDetail}
          >
            <span className="d-me-card__avatar" aria-hidden="true">
              {account.name.slice(0, 1)}
            </span>
            <span className="d-me-card__text">
              <span className="d-me-card__name">{account.name}</span>
              <span className="d-me-card__sub">
                {account.school} · {maskPhone(account.phone)}
              </span>
            </span>
            <AccountStatusChip status={account.status} />
            <Icon name="chevron" size={16} />
            <span className="d-sr-only">，查看账号详情</span>
          </button>
        ) : (
          <button type="button" className="d-panel d-me-card" onClick={onAccounts}>
            <span className="d-me-card__avatar" aria-hidden="true">
              <Icon name="user" size={18} />
            </span>
            <span className="d-me-card__text">
              <span className="d-me-card__name">尚未绑定校园账号</span>
              <span className="d-me-card__sub">点击绑定，每日按设定时间签到</span>
            </span>
            <Icon name="chevron" size={16} />
          </button>
        )}

        <h2 className="d-section">账号与应用</h2>
        <div className="d-group">
          <button type="button" className="d-row d-row--button" onClick={onAccounts}>
            <span className="d-row__icon">
              <Icon name="user" size={18} />
            </span>
            <span className="d-row__label">账号管理</span>
            <span className="d-row__tail">
              <span className="d-row__value tnum">{accountCount} 个</span>
              <Icon name="chevron" size={16} />
            </span>
          </button>
          <button type="button" className="d-row d-row--button" onClick={onSettings}>
            <span className="d-row__icon">
              <Icon name="clock" size={18} />
            </span>
            <span className="d-row__label">签到与提醒</span>
            <span className="d-row__tail">
              <span className="d-row__value tnum">{account ? `设定 ${account.preferred}` : '未设置'}</span>
              <Icon name="chevron" size={16} />
            </span>
          </button>
          <button type="button" className="d-row d-row--button" onClick={onHelp}>
            <span className="d-row__icon">
              <Icon name="help" size={18} />
            </span>
            <span className="d-row__label">使用帮助</span>
            <Icon name="chevron" size={16} />
          </button>
        </div>

        <h2 className="d-section">关于与隐私</h2>
        <div className="d-group">
          <button type="button" className="d-row d-row--button" onClick={onPrivacy}>
            <span className="d-row__icon">
              <Icon name="shield" size={18} />
            </span>
            <span className="d-row__label">隐私与数据</span>
            <Icon name="chevron" size={16} />
          </button>
          <button type="button" className="d-row d-row--button" onClick={onChangelog}>
            <span className="d-row__icon">
              <Icon name="info" size={18} />
            </span>
            <span className="d-row__label">版本与更新日志</span>
            <span className="d-row__tail">
              <Chip tone="muted">{APP_VERSION}</Chip>
            </span>
          </button>
        </div>
      </div>
    </div>
  )
}
