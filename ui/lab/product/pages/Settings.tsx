import type { Account } from '../types'
import { PageHeader, Switch } from '../components/UI'
import { Icon } from '../components/Icon'

export function SettingsPage({
  account,
  mail,
  onMail,
  onTime,
  onBack,
}: {
  account?: Account
  mail: boolean
  onMail: () => void
  onTime: () => void
  onBack?: () => void
}) {
  return (
    <div className="d-container d-narrow-page">
      <PageHeader title="签到与提醒" sub="配置设定时间、自动重试与失败提醒" onBack={onBack} />
      <div className="d-narrow-body">
        <h2 className="d-section d-section--first">通知提醒</h2>
        <div className="d-group">
          <div className="d-row">
            <span className="d-row__icon">
              <Icon name="mail" size={18} />
            </span>
            <div className="d-row__text">
              <p className="d-row__label">失败邮件提醒</p>
              <p className="d-row__sub">今日未签到时发送邮件至绑定邮箱</p>
            </div>
            <Switch on={mail} onClick={onMail} label="失败邮件提醒" />
          </div>
        </div>

        <h2 className="d-section">签到策略</h2>
        <div className="d-group">
          <button type="button" className="d-row d-row--button" onClick={onTime}>
            <span className="d-row__icon">
              <Icon name="clock" size={18} />
            </span>
            <span className="d-row__label">设定时间</span>
            <span className="d-row__tail">
              <span className="d-row__value tnum">{account ? account.preferred : '未设置'}</span>
              <Icon name="chevron" size={16} />
            </span>
          </button>
          <div className="d-row">
            <span className="d-row__icon">
              <Icon name="globe" size={18} />
            </span>
            <span className="d-row__label">执行时区</span>
            <span className="d-row__value">
              北京（UTC<span className="tnum">+8</span>）
            </span>
          </div>
          <div className="d-row">
            <span className="d-row__icon">
              <Icon name="refresh" size={18} />
            </span>
            <span className="d-row__label">自动重试</span>
            <span className="d-row__value">可签到窗口内自动安排</span>
          </div>
        </div>

        <p className="d-page__note is-faint">修改设定时间自明天生效，今日仍按原设定时间执行。签到成功不发送邮件。</p>
      </div>
    </div>
  )
}
