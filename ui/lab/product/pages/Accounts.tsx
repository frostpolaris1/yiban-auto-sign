import { useState } from 'react'
import { maskPhone, STATUS_META } from '../data'
import type { Account, AccountMode } from '../types'
import { AccountStatusChip, EmptyState, PageHeader } from '../components/UI'
import { Icon } from '../components/Icon'

function actionFor(account: Account): { label: string; kind: 'pause' | 'resume' | 'relogin' | 'detail' } {
  if (account.status === 'active') return { label: '暂停', kind: 'pause' }
  if (account.status === 'credential_error') return { label: '重新登录', kind: 'relogin' }
  if (account.status === 'paused_user') return { label: '恢复', kind: 'resume' }
  return { label: '详情', kind: 'detail' }
}

export function AccountsPage({
  accounts,
  mode,
  onBack,
  onAdd,
  onLimit,
  onOpen,
  onPause,
  onResume,
  onRelogin,
}: {
  accounts: Account[]
  mode: AccountMode
  onBack?: () => void
  onAdd: () => void
  onLimit: () => void
  onOpen: (id: string) => void
  onPause: (id: string) => void
  onResume: (id: string) => void
  onRelogin: (id: string) => void
}) {
  const [issueDismissed, setIssueDismissed] = useState(false)

  const issue = accounts.filter(
    (a) => a.status === 'credential_error' || a.status === 'rejected' || a.status === 'paused_admin',
  ).length

  const addAction = (
    <button type="button" className="d-btn d-btn--subtle d-btn--sm" onClick={onAdd}>
      <Icon name="plus" size={16} />
      添加账号
    </button>
  )

  return (
    <div className="d-container d-narrow-page">
      <PageHeader
        title="账号管理"
        sub={
          accounts.length
            ? `已绑定 ${accounts.length} 个账号${mode === 'multi' ? ' · 多账号规划视图' : ''}`
            : '绑定后每日按设定时间自动签到'
        }
        onBack={onBack}
        action={addAction}
      />

      <div className="d-narrow-body">
        {accounts.length === 0 ? (
          <EmptyState
            icon="users"
            title="尚未绑定校园账号"
            body="当前未绑定校园账号，自动签到未启用。点击下方按钮完成绑定。"
            actionLabel="绑定校园账号"
            onAction={onAdd}
          />
        ) : (
          <>
            {issue > 0 && !issueDismissed ? (
              <div className="d-alert d-alert--danger" role="status">
                <Icon name="alert" size={18} />
                <span>{issue} 个账号需处理，点击卡片查看原因与恢复步骤。</span>
                <button
                  type="button"
                  className="d-alert__x"
                  aria-label="关闭提示"
                  onClick={() => setIssueDismissed(true)}
                >
                  <Icon name="close" size={16} />
                </button>
              </div>
            ) : null}

            <div className="d-acc-list">
              {accounts.map((account) => {
                const action = actionFor(account)
                const meta = STATUS_META[account.status]
                return (
                  <article key={account.id} className={`d-acc-card${meta.tone === 'danger' ? ' is-issue' : ''}`}>
                    <button
                      type="button"
                      className="d-acc-card__main"
                      onClick={() => onOpen(account.id)}
                    >
                      <span className="d-acc-card__avatar" aria-hidden="true">
                        {account.name.slice(0, 1)}
                      </span>
                      <span className="d-acc-card__text">
                        <span className="d-acc-card__name">{account.name}</span>
                        <span className="d-acc-card__sub">
                          {account.school} · {maskPhone(account.phone)}
                        </span>
                      </span>
                      <AccountStatusChip status={account.status} />
                      <Icon name="chevron" size={16} />
                      <span className="d-sr-only">，{meta.label}，查看详情</span>
                    </button>
                    <div className="d-acc-card__bar">
                      <span className={`d-acc-card__today d-acc-card__today--${account.today.tone}`}>
                        <span className={`d-dot d-dot--${account.today.tone}`} aria-hidden="true" />
                        {account.today.label}
                      </span>
                      <button
                        type="button"
                        className={`d-acc-card__act${action.kind === 'relogin' ? ' is-primary' : ''}`}
                        onClick={() => {
                          if (action.kind === 'pause') onPause(account.id)
                          else if (action.kind === 'resume') onResume(account.id)
                          else if (action.kind === 'relogin') onRelogin(account.id)
                          else onOpen(account.id)
                        }}
                      >
                        {action.label}
                      </button>
                    </div>
                  </article>
                )
              })}
            </div>
          </>
        )}

        <div className="d-page__notes">
          <p className="d-page__note">
            {mode === 'single' ? (
              <>
                当前版本限绑 1 个账号。
                <button type="button" className="d-link" onClick={onLimit}>
                  查看多账号说明
                </button>
              </>
            ) : mode === 'multi' ? (
              <>多账号为后续规划视图，当前正式版本仍限 1 个账号。</>
            ) : (
              <>提交绑定后进入审核队列。审核通过前不执行自动签到。</>
            )}
          </p>
          <p className="d-page__note is-faint">手机号已脱敏，易班口令全程加密保存且不写入日志。</p>
        </div>
      </div>
    </div>
  )
}
