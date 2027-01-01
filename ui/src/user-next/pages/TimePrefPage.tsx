/**
 * **功能**
 * 用户端「时间偏好」页：查看签到时段，选择 5 分钟档，保存或恢复自动。
 *
 * **归属**
 * user-next/pages；取数与保存走 features/me 查询与 schedule API。
 *
 * **口径**
 * 必须同时显示窗口与绝对时刻；读取失败禁用写入，避免覆盖未知值。
 * 时间片只负责偏好，不承诺平台执行时刻。
 */

import { useEffect, useMemo, useRef, useState, type CSSProperties } from 'react'
import { ReadProgress } from '../components/RecoveryNotice'
import { useOnline } from '@/components/ui/ConnectionNotice'
import { Icon } from '@/components/ui/Icon'
import { Modal } from '@/components/ui/Modal'
import { Link, useBlocker } from '@tanstack/react-router'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { notifySuccess } from '@/components/ui/toast'
import { ApiError } from '@/lib/api/client'
import { setTimePref } from '@/lib/api/schedule'
import type { TimePref } from '@/lib/api/schedule'
import { ME_KEYS, useTimePref } from '@/features/me/queries'

type Slot = NonNullable<TimePref['slots']>[number]

function prefErrorText(error: unknown): string {
  if (error instanceof ApiError) {
    if (error.status === 400) return '时间片不在签到时段内。'
    if (error.status === 403) return '暂时无法自行设置签到时间。'
    if (error.status === 429) return '操作太频繁，请稍后再试。'
    if (error.status === 503) return '服务暂时不可用，请稍后再试。'
    return '保存失败，请稍后重试。'
  }
  return '未收到保存结果。请联网后核对当前时间设置。'
}

function slotNote(slot: Slot): string {
  if (slot.disabled) return slot.reason && /[\u4e00-\u9fff]/.test(slot.reason) ? slot.reason : '不可选'
  if (slot.pct >= 100) return '满员'
  if (slot.pct >= 80) return '紧张'
  return ''
}

// 刻度的起止点来自学校窗口，不把偏好时刻当作实际执行时间。
function WindowArc({ start, end, offset }: { start: string; end: string; offset?: number }) {
  const minutes = (value: string) => {
    const [h, m] = value.split(':').map(Number)
    return h * 60 + m
  }
  const span = minutes(end) - minutes(start)
  if (!(span > 0)) return null
  const ratio = Math.min(1, Math.max(0, (offset ?? 0) / span))
  const rotation = -54 + ratio * 108
  return (
    <div className="un-window-arc" aria-hidden="true">
      <span className="un-window-arc__plot">
        <span className="un-window-arc__track" style={{ '--un-arc-sweep': ratio * 108 + 'deg' } as CSSProperties}>
          {Array.from({ length: 19 }, (_, i) => (
            <span key={i} className="un-window-arc__tick" style={{ transform: 'rotate(' + (i * 6 - 54) + 'deg)' }} />
          ))}
          {offset !== undefined && (
            <span className="un-window-arc__hand" style={{ transform: 'rotate(' + rotation + 'deg)' }} />
          )}
        </span>
      </span>
      <div><span>{start}</span><span>{end}</span></div>
    </div>
  )
}

export function TimePrefPage() {
  const queryClient = useQueryClient()
  const prefQuery = useTimePref()
  const online = useOnline()
  const pref = prefQuery.data
  const stored = pref?.offset_min ?? null
  const [draft, setDraft] = useState<number | null>(null)
  const [error, setError] = useState<string | null>(null)
  const [resetError, setResetError] = useState<string | null>(null)
  const [resetOpen, setResetOpen] = useState(false)
  const resetReturnFocus = useRef<HTMLElement | null>(null)
  const slotsRef = useRef<HTMLDivElement | null>(null)

  const slots = useMemo(() => pref?.slots ?? [], [pref])
  const allowed = !!pref?.allowed && !prefQuery.isError
  const storedLabel = stored === null ? '自动分配' : slots.find(slot => slot.offset_min === stored)?.label ?? '待确认'
  const selected = draft ?? stored
  const selectedSlot = slots.find((slot) => slot.offset_min === selected) ?? null
  const firstEnabled = slots.findIndex((slot) => !slot.disabled)
  const tabStopOffset =
    selectedSlot !== null && !selectedSlot.disabled
      ? selectedSlot.offset_min
      : firstEnabled >= 0
        ? slots[firstEnabled].offset_min
        : null
  const windowStart = pref?.window?.start ?? null
  const windowEnd = pref?.window?.end ?? null

  const focusSelection = () => {
    requestAnimationFrame(() => slotsRef.current?.querySelector<HTMLButtonElement>('[role="option"][tabindex="0"]')?.focus())
  }

  const saveMutation = useMutation({
    networkMode: 'always',
    mutationFn: (offset: number | null) => setTimePref({ offset_min: offset }),
    onSuccess: async (data, offset) => {
      // 重连时旧 GET 可能晚于保存完成，不让它把新回执覆盖回去。
      await queryClient.cancelQueries({ queryKey: ME_KEYS.timePref, exact: true })
      queryClient.setQueryData(ME_KEYS.timePref, data)
      setDraft(null)
      setError(null)
      setResetError(null)
      const saved = data.slots?.find(slot => slot.offset_min === offset)?.label
      notifySuccess(offset === null ? '已恢复自动分配，明天起生效' : '已保存' + (saved ? ' ' + saved : '') + '，明天起生效')
      setResetOpen(false)
      focusSelection()
    },
    onError: (err, offset) => (offset === null ? setResetError : setError)(prefErrorText(err)),
  })

  const dirty = draft !== null && draft !== stored
  const saving = saveMutation.isPending
  const canSave = online && allowed && dirty && !!selectedSlot && !selectedSlot.disabled && !saving
  const canClear = online && allowed && stored !== null && !saving
  const blocker = useBlocker({
    // 会话过期由全局守卫接管，不能被草稿确认框拦住。
    shouldBlockFn: ({ next }) => dirty && next.pathname !== '/login',
    withResolver: true,
    enableBeforeUnload: () => dirty,
  })

  // 已发出的保存请求无法撤回。离开时先等结果，避免承诺放弃已提交的修改。
  useEffect(() => {
    if (blocker.status === 'blocked' && !saving && !dirty) blocker.proceed()
  }, [blocker, saving, dirty])

  const moveFocus = (index: number, step: number) => {
    const buttons = slotsRef.current?.querySelectorAll<HTMLButtonElement>('[role="option"]')
    if (!buttons) return
    let next = index + step
    while (next >= 0 && next < buttons.length) {
      if (!buttons[next].disabled) {
        buttons[next].focus()
        return
      }
      next += step
    }
  }

  return (
    <div className="un-time un-settings">
      <header className="un-time__head">
        <Link to="/app/me" className="un-page-back">
          <Icon name="chevronLeft" size={16} /> 返回我的
        </Link>
        <h1 className="un-time__title">签到时间</h1>
        <p className="un-time__lede">
          {pref && !allowed ? '查看当前安排与签到时段。' : '选择希望开始签到的时间，保存后明天生效。'}
        </p>
      </header>

      {prefQuery.isPending ? (
        <ReadProgress label="正在读取签到时段" />
      ) : prefQuery.isError ? (
        <section className="un-time__panel">
          <p className="un-time__error" role="alert">暂时读不到当前偏好。为避免覆盖未知值，保存已关闭。</p>
          <button
            type="button"
            className="un-btn un-btn--secondary"
            disabled={prefQuery.isFetching}
            onClick={() => void prefQuery.refetch()}
          >
            {prefQuery.isFetching ? '读取中…' : '重试'}
          </button>
        </section>
      ) : (
        <div className="un-time__layout">
          <section className="un-time__main" aria-labelledby="un-time-current">
            <div className="un-time__readout">
              <div className="un-time__choice">
                <p className="un-time__readout-label">
                  <Icon name="clock" size={15} />
                  {dirty ? '新选择 · 未保存' : '当前偏好'}
                </p>
                <p id="un-time-current" className={'un-time__value' + (!selectedSlot ? ' is-text' : '')} aria-live="polite">
                  <span key={selected}>{selectedSlot?.label ?? (selected === null ? '自动分配' : '待确认')}</span>
                </p>
              </div>
              {windowStart && windowEnd && (
                <WindowArc start={windowStart} end={windowEnd} offset={selectedSlot?.offset_min} />
              )}
              <div className="un-time__summary">
                <span className="un-sr-only">签到时段 {windowStart}–{windowEnd}</span>
                {dirty ? <span>已保存 <b>{storedLabel}</b></span> : <span>北京时间</span>}
                <span>今日预计 <b>{pref?.estimated ?? '待生成'}</b></span>
              </div>
            </div>

            {!allowed ? (
              <p className="un-alert un-alert--warning">当前仅可查看，暂时无法自行设置时间。</p>
            ) : null}

            <div className="un-time__ruler-head">
              <h2 className="un-time__section-title">{allowed && slots.length ? '选择时间' : '签到时段'}</h2>
              <span className="un-time__hint">
                {allowed && slots.length > 0 && <span className="un-time__hint-desktop">方向键移动，回车选择</span>}
                <span className="un-time__hint-mobile">每 5 分钟一档</span>
                <span className="un-time__hint-unit">5 分钟一档</span>
              </span>
            </div>

            {slots.length === 0 ? (
              <p className="un-time__empty">
                暂时没有可选时间。账号审核通过或有签到任务后再来看看。
              </p>
            ) : (
              <>
                {slots.some((slot) => slot.pct > 0) ? (
                  <p className="un-time__legend">色条越长，选择这个时间的人越多。</p>
                ) : null}
                <div
                  ref={slotsRef}
                  className="un-time__slots"
                  role="listbox"
                  aria-label="签到时间片"
                >
                  {slots.map((slot, index) => {
                    const isSelected = slot.offset_min === selected
                    const isTabbable = slot.offset_min === tabStopOffset
                    const note = allowed ? slotNote(slot) : ''
                    const tone =
                      slot.disabled || !allowed
                        ? ' is-disabled'
                        : slot.pct >= 100
                          ? ' is-full'
                          : slot.pct >= 80
                            ? ' is-tight'
                            : ''
                    return (
                      <button
                        key={slot.offset_min}
                        type="button"
                        role="option"
                        aria-selected={isSelected}
                        data-unavailable={(allowed && slot.disabled) || undefined}
                        aria-label={slot.label + (note ? '，' + note : '')}
                        className={'un-time__slot' + (isSelected ? ' is-selected' : '') + tone}
                        disabled={slot.disabled || !allowed || saving}
                        tabIndex={isTabbable ? 0 : -1}
                        style={{ '--slot-pct': String(Math.max(0, Math.min(100, slot.pct))) + '%' } as CSSProperties}
                        onClick={() => {
                          setDraft(slot.offset_min === stored ? null : slot.offset_min)
                          setError(null)
                        }}
                        onKeyDown={(event) => {
                          if (event.key === 'Home' || event.key === 'End') {
                            event.preventDefault()
                            if (event.key === 'Home') moveFocus(-1, 1)
                            else moveFocus(slots.length, -1)
                          } else if (event.key === 'ArrowUp' || event.key === 'ArrowDown') {
                            event.preventDefault()
                            const grid = event.currentTarget.parentElement
                            if (!grid) return
                            const columns = getComputedStyle(grid).gridTemplateColumns.split(' ').length
                            moveFocus(index, event.key === 'ArrowUp' ? -columns : columns)
                          } else if (event.key === 'ArrowRight') {
                            event.preventDefault()
                            moveFocus(index, 1)
                          } else if (event.key === 'ArrowLeft') {
                            event.preventDefault()
                            moveFocus(index, -1)
                          }
                        }}
                      >
                        {dirty && stored === slot.offset_min && <span className="un-time__saved-dot" aria-hidden="true" />}
                        <span className="un-time__slot-label">{slot.label}</span>
                        {note ? <span className="un-time__slot-note">{note}</span> : null}
                        <span className="un-time__slot-meter" aria-hidden="true">
                          <span className="un-time__slot-meter-fill" />
                        </span>
                      </button>
                    )
                  })}
                </div>
              </>
            )}

            {selectedSlot?.edge_note && <p className="un-time__note">{selectedSlot.edge_note}</p>}
            {allowed && (dirty || !!slots.length || canClear) && (
              <div className={'un-time__actions' + (dirty ? ' is-dirty' : '')}>
                {!online && dirty && <p role="status" className="un-time__note">选择已保留，联网后请点保存。</p>}
                {error && <p className="un-time__action-error" role="alert">{error}</p>}
                {dirty ? (
                  <>
                    <button type="button" className="un-btn un-btn--secondary" disabled={saving}
                      onClick={() => { setDraft(null); setError(null); focusSelection() }}>
                      <Icon name="rotateCcw" size={16} />放弃修改
                    </button>
                    <button type="button" className="un-btn un-btn--primary" aria-busy={saving}
                      aria-label="保存时间偏好" disabled={!canSave}
                      onClick={() => {
                        if (!canSave || draft === null) return
                        setError(null)
                        saveMutation.mutate(draft)
                      }}>
                      <Icon name={saving ? 'refresh' : 'check'} size={16} />
                      {saving ? '保存中…' : '保存 ' + (selectedSlot?.label ?? '时间偏好')}
                    </button>
                  </>
                ) : (
                  <>
                    <span className="un-time__saved" role="status"><Icon name="checkCircle" size={16} />
                      {stored === null ? '系统自动分配' : '已保存 ' + storedLabel}
                    </span>
                    {stored !== null && (
                      <button type="button" className="un-time__reset" disabled={!canClear}
                        onClick={(event) => {
                          resetReturnFocus.current = event.currentTarget
                          setResetError(null)
                          setResetOpen(true)
                        }}>
                        恢复自动分配
                      </button>
                    )}
                  </>
                )}
              </div>
            )}
          </section>

          <aside className="un-time__aside">
            <h2 className="un-time__aside-title"><Icon name="info" size={17} />时间怎么生效</h2>
            {allowed && <p>今天的安排保持不变。明天起，系统会尽量在你选择的时间开始签到。</p>}
            <p>实际时间可能提前或延后。{allowed && '遇到高峰，可以选色条较短的时间。'}</p>
            <p className="un-time__aside-quiet">页面时间均为北京时间。</p>
          </aside>
        </div>
      )}

      <Modal
        open={resetOpen}
        onOpenChange={open => { if (!saving) setResetOpen(open) }}
        title="恢复自动分配？"
        description="会清除已选时间，今天的安排不变。"
        returnFocusTo={resetReturnFocus.current}
        className="un-dialog vn-dialog un-setting-dialog"
        footer={
          <>
            <button
              type="button"
              className="vn-btn vn-btn--secondary"
              disabled={saving}
              onClick={() => {
                setResetOpen(false)
                setResetError(null)
              }}
            >
              取消
            </button>
            <button
              type="button"
              className="vn-btn vn-btn--primary"
              disabled={!canClear} aria-busy={saving}
              onClick={() => {
                setResetError(null)
                saveMutation.mutate(null)
              }}
            >
              {saving ? '处理中…' : '恢复自动分配'}
            </button>
          </>
        }
      >
        <p className="un-setting-target"><Icon name="clock" size={18} />{storedLabel}<Icon name="arrowRight" size={16} />自动分配</p>
        <p className="vn-dialog__copy">明天起由系统安排时间，以后可以随时再选。</p>
        {resetError ? <p className="vn-dialog__error" role="alert">{resetError}</p> : null}
      </Modal>

      <Modal
        open={blocker.status === 'blocked'}
        onOpenChange={(open) => {
          if (!open) blocker.reset?.()
        }}
        title={saving ? '正在保存时间' : '放弃未保存的修改？'}
        description={saving ? '保存成功后将自动离开。' : '离开后，尚未保存的时间选择会丢失。'}
        className="un-dialog vn-dialog un-setting-dialog"
        footer={
          <>
            <button type="button" className="vn-btn vn-btn--primary" onClick={() => blocker.reset?.()}>
              {saving ? '留在本页' : '继续编辑'}
            </button>
            {!saving && (
              <button type="button" className="vn-btn vn-btn--secondary" onClick={() => blocker.proceed?.()}>
                放弃修改
              </button>
            )}
          </>
        }
      >
        {saving ? <p role="status" className="un-setting-target"><Icon name="clock" size={18} />正在保存 {selectedSlot?.label}…</p> : (
          <p className="vn-dialog__copy">{error && '保存未成功。'}放弃 {selectedSlot?.label} 后，仍保留原设置「{storedLabel}」。</p>
        )}
      </Modal>
    </div>
  )
}
