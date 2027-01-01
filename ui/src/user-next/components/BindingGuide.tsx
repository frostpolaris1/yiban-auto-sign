import { Link, useNavigate } from '@tanstack/react-router'
import { Icon } from '@/components/ui/Icon'
import type { Day } from '../ledger/types'

type BindingStage = 'empty' | 'pending' | 'rejected'

/** 账号启用之前只说明绑定进度。任务和历史分别以今天与记录接口为准。 */
export function BindingGuide({ stage, today, account }: {
  stage: BindingStage
  today: Day
  account?: { name: string; school: string }
}) {
  const navigate = useNavigate()
  const empty = stage === 'empty'
  const rejected = stage === 'rejected'
  const steps = [
    { icon: 'school', title: '连接易班', detail: '用易班手机号和口令确认学校。' },
    { icon: 'clock', title: '等待审核', detail: '在「我的」查看审核进度。' },
    { icon: 'calendar', title: '查看回执', detail: '通过后，在「今天」查看结果。' },
  ] as const

  return (
    <section className="un-binding" aria-labelledby="binding-title">
      <h1 className="un-binding__date">
        <time dateTime={today.key}>{today.month}月{today.date}日 · {today.weekday}</time>
      </h1>
      <div className={'un-binding__card ' + (empty ? 'd-empty' : '')}>
        <div className="un-binding__head">
          <span className={rejected ? 'un-binding__symbol is-rejected' : 'un-binding__symbol'}>
            <Icon name={empty ? 'user' : rejected ? 'alertCircle' : 'clock'} size={26} />
          </span>
          <div>
            <h2 id="binding-title" className={empty ? undefined : 'd-status-pill'} aria-live="polite">
              {empty ? '尚未绑定校园账号' : rejected ? '审核未通过' : '账号正在审核'}
            </h2>
            <p>{account ? account.name + ' · ' + account.school : '连接易班，开启自动签到。'}</p>
          </div>
        </div>
        {empty ? (
          <ol className="un-binding__steps">
            {steps.map(({ icon, title, detail }) => (
              <li key={title}>
                <Icon name={icon} size={18} />
                <div><strong>{title}</strong><p>{detail}</p></div>
              </li>
            ))}
          </ol>
        ) : (
          <p className="un-binding__note">
            {rejected ? '自动签到尚未启用。请查看审核意见，修改资料后再提交。'
              : '审核通过前，自动签到尚未启用。你可以稍后回来查看进度，无需重复提交。'}
          </p>
        )}
        <div className="d-hero__acts">
          <button
            type="button"
            className="un-btn un-btn--primary"
            onClick={() => void navigate({ to: empty ? '/app/me/account/new' : '/app/me/account' })}
          >
            {empty ? '绑定校园账号' : rejected ? '查看审核意见' : '查看进度'}
            <Icon name="arrowRight" size={17} />
          </button>
          {!empty ? <Link className="un-btn un-btn--ghost" to="/app/history">查看历史记录</Link> : null}
        </div>
      </div>
    </section>
  )
}
