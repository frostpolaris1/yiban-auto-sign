import { maskPhone } from '../data'
import type { Account } from '../types'
import { AccountStatusChip, PageHeader, Switch } from '../components/UI'
import { Icon } from '../components/Icon'

export function AccountDetailPage({
  account,
  onBack,
  onPause,
  onResume,
  onRelogin,
  onRemove,
  onTime,
}: {
  account: Account
  onBack: () => void
  onPause: () => void
  onResume: () => void
  onRelogin: () => void
  onRemove: () => void
  onTime: () => void
}) {
  const blocked =
    account.status === 'pending' ||
    account.status === 'rejected' ||
    account.status === 'paused_admin' ||
    account.status === 'credential_error'
  const autoOn = account.status === 'active'
  const autoSub =
    account.status === 'active'
      ? `每日 ${account.preferred} 按设定时间启动`
      : account.status === 'credential_error'
        ? '登录过期已暂停。重新登录后立即自动重试。'
        : account.status === 'paused_user'
          ? '已手动暂停。随时可在此恢复。'
          : account.status === 'pending'
            ? '资料审核中，通过后自动开启。'
            : account.status === 'rejected'
              ? '审核未通过，暂不签到。核对后可重新提交。'
              : '管理员已暂停此账号，请联系管理员恢复。'

  const toggleAuto = () => {
    if (account.status === 'credential_error') onRelogin()
    else if (account.status === 'active') onPause()
    else if (account.status === 'paused_user') onResume()
  }

  return (
    <div className="d-container d-narrow-page">
      <PageHeader title="账号详情" sub="账号状态、设定时间与安全配置" onBack={onBack} />

      <div className="d-narrow-body">
        <div className="d-panel d-detail-id">
          <span className="d-detail-id__avatar" aria-hidden="true">
            {account.name.slice(0, 1)}
          </span>
          <div className="d-detail-id__text">
            <p>{account.name}</p>
            <span>
              {account.school} · {maskPhone(account.phone)}
            </span>
          </div>
          <AccountStatusChip status={account.status} />
        </div>

        {account.status === 'credential_error' ? (
          <div className="d-callout d-callout--danger" role="status">
            <Icon name="alert" size={18} />
            <div className="d-callout__copy">
              <b>易班登录过期</b>
              <p>当前无法自动签到。重新登录后立即自动重试。</p>
            </div>
            <button type="button" className="d-btn d-btn--danger-solid d-btn--sm" onClick={onRelogin}>
              重新登录
            </button>
          </div>
        ) : account.status === 'paused_user' ? (
          <div className="d-callout d-callout--muted" role="status">
            <Icon name="pause" size={18} />
            <div className="d-callout__copy">
              <b>自动签到已暂停</b>
              <p>当前不执行每日签到。点击恢复后明天起按设定时间继续。</p>
            </div>
            <button type="button" className="d-btn d-btn--subtle d-btn--sm" onClick={onResume}>
              恢复
            </button>
          </div>
        ) : account.status === 'paused_admin' ? (
          <div className="d-callout d-callout--warning" role="status">
            <Icon name="alert" size={18} />
            <div className="d-callout__copy">
              <b>管理员已暂停账号</b>
              <p>自动签到已停止。如需恢复请联系管理员。</p>
            </div>
          </div>
        ) : account.status === 'pending' ? (
          <div className="d-callout d-callout--info" role="status">
            <Icon name="clock" size={18} />
            <div className="d-callout__copy">
              <b>账号资料审核中</b>
              <p>暂不执行签到。审核通过后按设定时间自动运行。</p>
            </div>
          </div>
        ) : account.status === 'rejected' ? (
          <div className="d-callout d-callout--danger" role="status">
            <Icon name="alert" size={18} />
            <div className="d-callout__copy">
              <b>账号资料未通过审核</b>
              <p>自动签到未启用。请联系管理员核对后重新提交。</p>
            </div>
          </div>
        ) : null}

        <div className="d-panel d-detail-today">
          <div className="d-detail-today__left">
            <span className="d-detail-today__label">今日状态</span>
            <span className={'d-detail-today__value d-detail-today__value--' + account.today.tone}>
              <span className={'d-dot d-dot--' + account.today.tone} aria-hidden="true" />
              {account.today.label}
            </span>
          </div>
          <span className="d-detail-today__next tnum">{account.nextRun}</span>
        </div>

        <h2 className="d-section">签到设置</h2>
        <div className="d-group">
          <div className="d-row">
            <div className="d-row__text">
              <p className="d-row__label">自动签到</p>
              <p className="d-row__sub">{autoSub}</p>
            </div>
            <Switch on={autoOn} onClick={toggleAuto} label="自动签到" disabled={blocked} />
          </div>
          <button type="button" className="d-row d-row--button" onClick={onTime}>
            <span className="d-row__label">设定时间</span>
            <span className="d-row__tail">
              <span className="d-row__value tnum">{account.preferred}</span>
              <Icon name="chevron" size={16} />
            </span>
          </button>
          <div className="d-row">
            <span className="d-row__label">可签到窗口</span>
            <span className="d-row__value tnum">{account.window}</span>
          </div>
        </div>

        <h2 className="d-section">账号安全</h2>
        <div className="d-group">
          <button type="button" className="d-row d-row--button" onClick={onRelogin}>
            <span className="d-row__icon">
              <Icon name="key" size={18} />
            </span>
            <span className="d-row__label">更新易班口令</span>
            <Icon name="chevron" size={16} />
          </button>
          <div className="d-row">
            <span className="d-row__icon">
              <Icon name="shield" size={18} />
            </span>
            <span className="d-row__label">登录凭据</span>
            <span className="d-row__value">加密保存</span>
          </div>
          <div className="d-row">
            <span className="d-row__icon">
              <Icon name="device" size={18} />
            </span>
            <span className="d-row__label">设备信息</span>
            <span className="d-row__value">已脱敏</span>
          </div>
        </div>

        <h2 className="d-section">危险操作</h2>
        <div className="d-group">
          <button type="button" className="d-row d-row--button d-row--danger" onClick={onRemove}>
            <span className="d-row__icon">
              <Icon name="trash" size={18} />
            </span>
            <span className="d-row__label">移除账号</span>
            <Icon name="chevron" size={16} />
          </button>
        </div>
        <p className="d-page__note is-faint">手机号与设备信息已脱敏，易班口令加密保存且不写入运行日志。</p>
      </div>
    </div>
  )
}
