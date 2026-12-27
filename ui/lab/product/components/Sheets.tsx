import { CHANGELOG } from '../changelog'
import { useState } from 'react'
import type { FormEvent } from 'react'
import { FAILURES, STATUS_LABEL, maskPhone } from '../data'
import type { Account, Day, FailureKind } from '../types'
import { Icon } from './Icon'

export function ReceiptSheet({ date, preferred, onClose }: { date: string; preferred: string; onClose: () => void }) {
  return (
    <>
      <h2 id="d-sheet-title">今日签到回执</h2>
      <p className="d-sheet__sub">{date} · 自动签到</p>

      {/* 第一层：结论 */}
      <div className="d-receipt__verdict">
        <span className="d-receipt__badge">
          <Icon name="checkCircle" size={16} />
          已签到
        </span>
        <b className="d-receipt__time tnum">07:02</b>
        <span className="d-receipt__zone">北京时间</span>
      </div>
      <p className="d-receipt__line">1 次自动签到完成，较设定时间 {preferred} 晚 17 分钟。</p>
      <dl className="d-dl">
        <div>
          <dt>设定时间</dt>
          <dd className="tnum">{preferred}</dd>
        </div>
        <div>
          <dt>可签到窗口</dt>
          <dd className="tnum">06:30–07:50</dd>
        </div>
        <div>
          <dt>方式</dt>
          <dd>自动签到</dd>
        </div>
      </dl>

      {/* 第二层：时间线 */}
      <h3 className="d-sheet__h">执行时间线</h3>
      <ol className="d-timeline">
        <li className="d-timeline__item d-timeline__item--muted">
          <span className="d-timeline__dot" aria-hidden="true" />
          <span className="d-timeline__time tnum">06:30</span>
          <span className="d-timeline__text">
            <b>可签到窗口开启</b>
            <span>助手进入待执行状态</span>
          </span>
        </li>
        <li className="d-timeline__item d-timeline__item--muted">
          <span className="d-timeline__dot" aria-hidden="true" />
          <span className="d-timeline__time tnum">{preferred}</span>
          <span className="d-timeline__text">
            <b>到达设定时间</b>
            <span>排入当次队列</span>
          </span>
        </li>
        <li className="d-timeline__item d-timeline__item--success">
          <span className="d-timeline__dot" aria-hidden="true" />
          <span className="d-timeline__time tnum">07:02</span>
          <span className="d-timeline__text">
            <b>自动签到完成</b>
            <span>首次尝试成功，生成回执</span>
          </span>
        </li>
      </ol>

      {/* 第三层：原始执行摘要，默认折叠 */}
      <details className="d-raw">
        <summary>脱敏执行摘要</summary>
        <dl className="d-dl d-dl--mono">
          <div>
            <dt>任务号</dt>
            <dd>T-20261205-0702-8f3a</dd>
          </div>
          <div>
            <dt>耗时</dt>
            <dd>1.4 秒</dd>
          </div>
          <div>
            <dt>平台状态码</dt>
            <dd>200</dd>
          </div>
          <div>
            <dt>重试</dt>
            <dd>0 次</dd>
          </div>
          <div>
            <dt>出口</dt>
            <dd>本机，未经过第三方</dd>
          </div>
        </dl>
        <p className="d-raw__note">摘要只含任务标识与耗时，不含手机号、口令、验证码或平台原文。</p>
      </details>

      <div className="d-sheet__acts">
        <button type="button" className="d-btn d-btn--subtle" onClick={onClose}>
          关闭
        </button>
      </div>
    </>
  )
}

export function AttemptsSheet({ fail, onClose }: { fail: FailureKind; onClose: () => void }) {
  const f = FAILURES[fail]
  return (
    <>
      <h2 id="d-sheet-title">今日尝试记录</h2>
      <p className="d-sheet__sub">{f.title} · 今日</p>
      <ol className="d-timeline">
        {f.attempts.map((a) => (
          <li key={a.time + a.text} className={'d-timeline__item d-timeline__item--' + a.tone}>
            <span className="d-timeline__dot" aria-hidden="true" />
            <span className="d-timeline__time tnum">{a.time}</span>
            <span className="d-timeline__text">
              <b>{a.text}</b>
              <span>{a.result}</span>
            </span>
          </li>
        ))}
      </ol>
      <p className="d-sheet__note">{f.next}。回执仅记录签到结果，不保存平台原文、验证码或口令。</p>
      <div className="d-sheet__acts">
        <button type="button" className="d-btn d-btn--subtle" onClick={onClose}>
          关闭
        </button>
      </div>
    </>
  )
}

export function VerifySheet({ onClose, onDone }: { onClose: () => void; onDone: () => void }) {
  return (
    <>
      <h2 id="d-sheet-title">人工验证</h2>
      <p className="d-sheet__sub">平台触发验证码 · 剩余 18 分钟截止</p>
      <ol className="d-steps">
        <li>
          <span className="tnum">1</span>
          <p>打开学校易班登录页，按提示输入验证码。</p>
        </li>
        <li>
          <span className="tnum">2</span>
          <p>验证通过后返回本页，无需重新设置。</p>
        </li>
        <li>
          <span className="tnum">3</span>
          <p>确认后立即触发自动重试，结果将写入回执。</p>
        </li>
      </ol>
      <p className="d-sheet__note">验证码需本人手动完成。助手不识别、不代填、不绕过风控验证。</p>
      <div className="d-sheet__acts">
        <button type="button" className="d-btn d-btn--subtle" onClick={onClose}>
          稍后处理
        </button>
        <button
          type="button"
          className="d-btn d-btn--primary"
          onClick={() => {
            onClose()
            onDone()
          }}
        >
          已完成验证
        </button>
      </div>
    </>
  )
}

export function DaySheet({ day, onClose }: { day: Day; onClose: () => void }) {
  const detail =
    day.status === 'signed'
      ? '自动签到成功，平台已返回确认。当日无需额外操作。'
      : day.status === 'missed'
        ? '可签到窗口截止前未能完成签到，当日记为漏签。次日按设定时间继续。'
        : day.status === 'skipped'
          ? '周日无签到任务，系统未发起请求。'
          : day.status === 'pending'
            ? '当前正在可签到窗口内自动重试。完成后结果将写入回执。'
            : '尚未到达设定时间。到点后将在可签到窗口内自动执行。'
  return (
    <>
      <h2 id="d-sheet-title">
        {day.month}月{day.date}日 · {day.weekday}
      </h2>
      <p className="d-sheet__sub">当日签到回执</p>
      <dl className="d-dl">
        <div>
          <dt>状态</dt>
          <dd className={'d-tone-text--' + day.status}>{STATUS_LABEL[day.status]}</dd>
        </div>
        <div>
          <dt>完成时间</dt>
          <dd className="tnum">{day.time ?? '—'}</dd>
        </div>
        <div className="d-dl__block">
          <dt>说明</dt>
          <dd>{detail}</dd>
        </div>
        {day.status === 'missed' ? (
          <div>
            <dt>失败原因</dt>
            <dd>{day.reason ?? '平台繁忙'}</dd>
          </div>
        ) : null}
      </dl>
      <p className="d-sheet__note">回执仅保留签到结果与完成时间，不保存平台原文、验证码或口令。</p>
      <div className="d-sheet__acts">
        <button type="button" className="d-btn d-btn--subtle" onClick={onClose}>
          关闭
        </button>
      </div>
    </>
  )
}

export function TimeSheet({
  account,
  onClose,
  onSave,
}: {
  account: Account
  onClose: () => void
  onSave: (time: string) => void
}) {
  const options = Array.from(new Set(['06:30', '06:45', '07:00', '07:15', account.preferred])).sort()
  const [selected, setSelected] = useState(account.preferred)
  const changed = selected !== account.preferred
  return (
    <>
      <h2 id="d-sheet-title">修改设定时间</h2>
      <p className="d-sheet__sub">
        {account.name} · 当前设定时间 {account.preferred}
      </p>
      <p className="d-sheet__body">每日按设定时间进入队列，在可签到窗口内自动执行。新设定明天起生效。</p>
      <div className="d-choice" role="group" aria-label="选择设定时间">
        {options.map((t) => (
          <button
            key={t}
            type="button"
            className={'d-choice__btn' + (t === selected ? ' is-active' : '')}
            aria-pressed={t === selected}
            onClick={() => setSelected(t)}
          >
            <span className="tnum">{t}</span>
            <small>{t === account.preferred ? '当前设定' : t < account.preferred ? '更早' : '更晚'}</small>
          </button>
        ))}
      </div>
      <p className="d-sheet__note">
        {changed
          ? `保存后明天起按 ${selected} 自动签到。可签到窗口为 ${account.window}，今日仍按原设定时间执行。`
          : `当前设定时间为 ${account.preferred}，选择其他时间后可保存。可签到窗口为 ${account.window}，设得过晚会减少自动重试次数。`}
      </p>
      <div className="d-sheet__acts">
        <button type="button" className="d-btn d-btn--subtle" onClick={onClose}>
          取消
        </button>
        <button
          type="button"
          className="d-btn d-btn--primary"
          disabled={!changed}
          onClick={() => onSave(selected)}
        >
          保存设定
        </button>
      </div>
    </>
  )
}

export function ReloginSheet({
  account,
  onClose,
  onDone,
}: {
  account: Account
  onClose: () => void
  onDone: () => void
}) {
  const [pwd, setPwd] = useState('')
  const [touched, setTouched] = useState(false)
  const trimmed = pwd.trim()
  const pwdError = !trimmed
    ? '请输入易班口令后再提交。'
    : trimmed.length < 4
      ? `易班口令至少 4 位（当前 ${trimmed.length} 位）。`
      : ''
  const showError = touched && !!pwdError
  const submit = (e: FormEvent) => {
    e.preventDefault()
    setTouched(true)
    if (pwdError) return
    onDone()
  }
  return (
    <>
      <h2 id="d-sheet-title">重新登录易班账号</h2>
      <p className="d-sheet__sub">
        {account.school} · {maskPhone(account.phone)}
      </p>
      <form onSubmit={submit} noValidate>
        <label className="d-field">
          <span>易班口令</span>
          <input
            type="password"
            value={pwd}
            onChange={(e) => {
              setPwd(e.target.value)
              if (!touched) setTouched(true)
            }}
            onBlur={() => setTouched(true)}
            placeholder="请输入易班口令（至少 4 位）"
            autoComplete="off"
            aria-invalid={showError}
            aria-describedby={showError ? 'd-relogin-err' : undefined}
          />
          {showError ? (
            <span id="d-relogin-err" className="d-field__err" role="alert">
              {pwdError}
            </span>
          ) : null}
        </label>
        <p className="d-sheet__note">校验通过后立即自动重试。口令加密保存，不回显且不写入日志。</p>
        <div className="d-sheet__acts">
          <button type="button" className="d-btn d-btn--subtle" onClick={onClose}>
            稍后处理
          </button>
          <button type="submit" className="d-btn d-btn--primary" disabled={!!pwdError}>
            保存并恢复
          </button>
        </div>
      </form>
    </>
  )
}

export function PauseSheet({
  account,
  onClose,
  onConfirm,
}: {
  account: Account
  onClose: () => void
  onConfirm: () => void
}) {
  return (
    <>
      <h2 id="d-sheet-title">暂停自动签到</h2>
      <p className="d-sheet__sub">
        {account.name} · {account.school}
      </p>
      <p className="d-sheet__body">暂停后明天起停止自动签到。历史回执完整保留，随时可恢复运行。</p>
      <div className="d-sheet__acts">
        <button type="button" className="d-btn d-btn--subtle" onClick={onClose}>
          保持运行
        </button>
        <button type="button" className="d-btn d-btn--primary" onClick={onConfirm}>
          确认暂停
        </button>
      </div>
    </>
  )
}

export function RemoveSheet({
  account,
  onClose,
  onConfirm,
}: {
  account: Account
  onClose: () => void
  onConfirm: () => void
}) {
  const [checked, setChecked] = useState(false)
  return (
    <>
      <h2 id="d-sheet-title">移除校园账号</h2>
      <p className="d-sheet__sub">
        {account.name} · {maskPhone(account.phone)}
      </p>
      <p className="d-sheet__body">移除后立即停止自动签到，历史回执将停止展示。如需恢复请联系管理员。</p>
      <label className="d-check">
        <input type="checkbox" checked={checked} onChange={(e) => setChecked(e.target.checked)} />
        <span>已知晓移除后将停止每日自动签到</span>
      </label>
      <div className="d-sheet__acts">
        <button type="button" className="d-btn d-btn--subtle" onClick={onClose}>
          取消
        </button>
        <button type="button" className="d-btn d-btn--danger-solid" onClick={onConfirm} disabled={!checked}>
          确认移除
        </button>
      </div>
    </>
  )
}

export function AddSheet({
  onClose,
  onDone,
}: {
  onClose: () => void
  onDone: (input: { school: string; phone: string }) => void
}) {
  const [step, setStep] = useState(1)
  const [school, setSchool] = useState('示例大学')
  const [phone, setPhone] = useState('13800138003')
  const [pwd, setPwd] = useState('')
  const [phoneTouched, setPhoneTouched] = useState(false)
  const [pwdTouched, setPwdTouched] = useState(false)
  const phoneError = !phone
    ? '请输入 11 位手机号。'
    : !/^1\d{10}$/.test(phone)
      ? `手机号需为 1 开头的 11 位数字（当前 ${phone.length} 位）。`
      : ''
  const trimmedPwd = pwd.trim()
  const pwdError = !trimmedPwd
    ? '请输入易班口令。'
    : trimmedPwd.length < 4
      ? `易班口令至少 4 位（当前 ${trimmedPwd.length} 位）。`
      : ''
  const showPhoneErr = (phoneTouched || phone.length > 0) && !!phoneError
  const showPwdErr = pwdTouched && !!pwdError

  const next = (e: FormEvent) => {
    e.preventDefault()
    setPhoneTouched(true)
    setPwdTouched(true)
    if (phoneError || pwdError) return
    setStep(2)
  }
  return (
    <>
      {step === 1 ? (
        <>
          <h2 id="d-sheet-title">绑定校园账号</h2>
          <p className="d-sheet__sub">第 1 / 2 步 · 填写登录信息</p>
          <form onSubmit={next} noValidate>
            <label className="d-field">
              <span>学校</span>
              <span className="d-select-wrap">
                <select value={school} onChange={(e) => setSchool(e.target.value)}>
                  <option>示例大学</option>
                  <option>东区学院</option>
                  <option>实验楼校区</option>
                </select>
                <Icon name="chevronDown" size={16} />
              </span>
            </label>
            <label className="d-field">
              <span>手机号</span>
              <input
                value={phone}
                onChange={(e) => {
                  setPhone(e.target.value.replace(/\D/g, ''))
                  if (!phoneTouched) setPhoneTouched(true)
                }}
                onBlur={() => setPhoneTouched(true)}
                inputMode="numeric"
                maxLength={11}
                placeholder="11 位易班绑定手机号"
                aria-invalid={showPhoneErr}
                aria-describedby={showPhoneErr ? 'd-add-phone-err' : undefined}
              />
              {showPhoneErr ? (
                <span id="d-add-phone-err" className="d-field__err" role="alert">
                  {phoneError}
                </span>
              ) : null}
            </label>
            <label className="d-field">
              <span>易班口令</span>
              <input
                type="password"
                value={pwd}
                onChange={(e) => {
                  setPwd(e.target.value)
                  if (!pwdTouched) setPwdTouched(true)
                }}
                onBlur={() => setPwdTouched(true)}
                placeholder="请输入易班口令（至少 4 位）"
                autoComplete="off"
                aria-invalid={showPwdErr}
                aria-describedby={showPwdErr ? 'd-add-pwd-err' : undefined}
              />
              {showPwdErr ? (
                <span id="d-add-pwd-err" className="d-field__err" role="alert">
                  {pwdError}
                </span>
              ) : null}
            </label>
            <p className="d-sheet__note">口令仅用于登录校验，全程加密保存且不写入运行日志。</p>
            <div className="d-sheet__acts">
              <button type="button" className="d-btn d-btn--subtle" onClick={onClose}>
                取消
              </button>
              <button type="submit" className="d-btn d-btn--primary" disabled={!!phoneError || !!pwdError}>
                下一步
              </button>
            </div>
          </form>
        </>
      ) : (
        <>
          <h2 id="d-sheet-title">核对账号信息</h2>
          <p className="d-sheet__sub">第 2 / 2 步 · 提交前确认</p>
          <dl className="d-dl">
            <div>
              <dt>学校</dt>
              <dd>{school}</dd>
            </div>
            <div>
              <dt>手机号</dt>
              <dd className="tnum">{maskPhone(phone)}</dd>
            </div>
            <div>
              <dt>默认设定时间</dt>
              <dd className="tnum">06:45（可签到窗口 06:30–07:50）</dd>
            </div>
            <div>
              <dt>提交后状态</dt>
              <dd>待管理员审核</dd>
            </div>
          </dl>
          <p className="d-sheet__note">提交后进入审核队列。审核通过前不会执行自动签到或生成回执。</p>
          <div className="d-sheet__acts">
            <button type="button" className="d-btn d-btn--subtle" onClick={() => setStep(1)}>
              上一步
            </button>
            <button type="button" className="d-btn d-btn--primary" onClick={() => onDone({ school, phone })}>
              提交绑定
            </button>
          </div>
        </>
      )}
    </>
  )
}

export function LimitSheet({ onClose, onPreview }: { onClose: () => void; onPreview: () => void }) {
  return (
    <>
      <h2 id="d-sheet-title">当前版本限绑 1 个账号</h2>
      <p className="d-sheet__body">如需更换校园账号，请先在账号详情中移除当前账号。如需恢复旧账号请联系管理员。</p>
      <p className="d-sheet__note">多账号功能正在规划中，当前正式版本为一人一号。</p>
      <div className="d-sheet__acts">
        <button type="button" className="d-btn d-btn--subtle" onClick={onClose}>
          关闭
        </button>
        <button type="button" className="d-btn d-btn--primary" onClick={onPreview}>
          预览多账号形态
        </button>
      </div>
    </>
  )
}

export function PrivacySheet({ onClose }: { onClose: () => void }) {
  return (
    <>
      <h2 id="d-sheet-title">隐私与数据</h2>
      <p className="d-sheet__sub">仅保留自动签到所需的最少信息</p>
      <dl className="d-dl">
        <div className="d-dl__block">
          <dt>账号信息</dt>
          <dd>仅保存学校、脱敏手机号与每日签到回执。</dd>
        </div>
        <div className="d-dl__block">
          <dt>易班口令</dt>
          <dd>全程加密保存，不回显，不写入运行日志。</dd>
        </div>
        <div className="d-dl__block">
          <dt>签到回执</dt>
          <dd>保留最近 30 天回执。移除账号后停止展示。</dd>
        </div>
        <div className="d-dl__block">
          <dt>导出文件</dt>
          <dd>仅含日期、状态、时间与原因说明，不含手机号、口令或设备标识。</dd>
        </div>
        <div className="d-dl__block">
          <dt>设备信息</dt>
          <dd>仅保留登录所需最少字段，且已脱敏存储。</dd>
        </div>
      </dl>
      <div className="d-sheet__acts">
        <button type="button" className="d-btn d-btn--subtle" onClick={onClose}>
          关闭
        </button>
      </div>
    </>
  )
}

export function HelpSheet({ onClose }: { onClose: () => void }) {
  return (
    <>
      <h2 id="d-sheet-title">使用帮助</h2>
      <p className="d-sheet__sub">点击展开常见问题说明</p>
      <div className="d-faq-list">
        <details className="d-faq" open>
          <summary>自动签到如何执行</summary>
          <p>每日在 06:30–07:50 可签到窗口内按设定时间自动签到。完成后生成回执；若失败，今日页会展示原因与下一步操作。</p>
        </details>
        <details className="d-faq">
          <summary>登录过期如何处理</summary>
          <p>点击「重新登录」并输入易班口令。校验通过后，今日签到将立即触发自动重试。</p>
        </details>
        <details className="d-faq">
          <summary>验证码会由系统自动填写吗</summary>
          <p>不会。验证码需本人手动完成，助手不识别、不代填、不绕过平台风控验证。</p>
        </details>
        <details className="d-faq">
          <summary>签到成功是否发送通知</summary>
          <p>目前仅在未签到时发送失败邮件提醒，签到成功不发送通知。</p>
        </details>
        <details className="d-faq">
          <summary>修改设定时间何时生效</summary>
          <p>保存后自明天起生效，今日仍按原设定时间执行。</p>
        </details>
        <details className="d-faq">
          <summary>如何更换绑定的校园账号</summary>
          <p>当前版本限绑 1 个账号。先在账号详情中移除旧账号后再重新绑定；恢复旧账号请联系管理员。</p>
        </details>
      </div>
      <p className="d-sheet__note">回执仅记录签到结果与完成时间，不保存平台原文、验证码或口令。</p>
      <div className="d-sheet__acts">
        <button type="button" className="d-btn d-btn--subtle" onClick={onClose}>
          关闭
        </button>
      </div>
    </>
  )
}

export function ChangelogSheet({ onClose }: { onClose: () => void }) {
  return (
    <>
      <h2 id="d-sheet-title">更新日志</h2>
      <p className="d-sheet__sub">每次更新的改动都记在这里</p>
      <ol className="d-cl">
        {CHANGELOG.map((entry) => (
          <li key={entry.version} className="d-cl__item">
            <div className="d-cl__head">
              <b className="tnum">{entry.version}</b>
              <span className="d-cl__date tnum">{entry.date}</span>
              {entry.tag ? <span className="d-chip d-chip--success">{entry.tag}</span> : null}
            </div>
            <ul className="d-cl__list">
              {entry.items.map((item) => (
                <li key={item}>{item}</li>
              ))}
            </ul>
          </li>
        ))}
      </ol>
      <div className="d-sheet__acts">
        <button type="button" className="d-btn d-btn--subtle" onClick={onClose}>
          关闭
        </button>
      </div>
    </>
  )
}
