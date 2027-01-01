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

import { useMemo, useRef, useState, type CSSProperties } from 'react'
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
    if (error.status === 403) return '此部署未开放时间偏好。'
    if (error.status === 429) return '操作太频繁，请稍后再试。'
    if (error.status === 503) return '系统维护中，请稍后再试。'
    return '保存失败，请稍后重试。'
  }
  return '网络异常，请稍后重试。'
}

function slotNote(slot: Slot): string {
  if (slot.pct >= 100) return '满员'
  if (slot.pct >= 80) return '紧张'
  return ''
}

export function TimePrefPage() {
  const queryClient = useQueryClient()
  const prefQuery = useTimePref()
  const pref = prefQuery.data
  const stored = pref?.offset_min ?? null
  const [draft, setDraft] = useState<number | null>(null)
  const [error, setError] = useState<string | null>(null)
  const [resetError, setResetError] = useState<string | null>(null)
  const [resetOpen, setResetOpen] = useState(false)
  const resetReturnFocus = useRef<HTMLElement | null>(null)
  const slotsRef = useRef<HTMLDivElement | null>(null)

  const slots = useMemo(() => pref?.slots ?? [], [pref])
  const allowed = pref?.allowed ?? true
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

  const saveMutation = useMutation({
    mutationFn: (offset: number | null) => setTimePref({ offset_min: offset }),
    onSuccess: (data, offset) => {
      queryClient.setQueryData(ME_KEYS.timePref, data)
      setDraft(null)
      setError(null)
      const saved = data.slots?.find((slot) => slot.offset_min === offset)?.label ?? ''
      notifySuccess(offset === null ? '已恢复自动分配，明天起生效' : '已保存 ' + saved + '，明天起生效')
      setResetOpen(false)
    },
    onError: (err) => setError(prefErrorText(err)),
  })

  const resetMutation = useMutation({
    mutationFn: () => setTimePref({ offset_min: null }),
    onSuccess: (data) => {
      queryClient.setQueryData(ME_KEYS.timePref, data)
      setDraft(null)
      setResetError(null)
      notifySuccess('已恢复自动分配，明天起生效')
      setResetOpen(false)
    },
    onError: (err) => setResetError(prefErrorText(err)),
  })

  const dirty = draft !== null && draft !== stored
  const saving = saveMutation.isPending || resetMutation.isPending
  const canSave = allowed && dirty && !!selectedSlot && !selectedSlot.disabled && !saving
  const canClear = allowed && stored !== null && !saving
  const blocker = useBlocker({
    shouldBlockFn: () => dirty,
    withResolver: true,
    enableBeforeUnload: () => dirty,
  })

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
    <div className="un-time">
      <header className="un-time__head">
        <Link to="/app/me" className="un-page-back">
          <Icon name="chevronLeft" size={16} /> 返回我的
        </Link>
        <h1 className="un-time__title">签到时间</h1>
        <p className="un-time__lede">
          保存后从明天起生效。实际签到时间会根据当日安排调整。
        </p>
      </header>

      {prefQuery.isPending ? (
        <div className="un-time__skeleton" aria-busy="true">
          <span className="un-skeleton" />
          <span className="un-skeleton" />
        </div>
      ) : prefQuery.isError ? (
        <section className="un-time__panel">
          <p className="un-time__error">暂时读不到当前偏好。为避免覆盖未知值，保存已关闭。</p>
          <button
            type="button"
            className="un-btn un-btn--secondary"
            onClick={() => void prefQuery.refetch()}
          >
            重试
          </button>
        </section>
      ) : (
        <div className="un-time__layout">
          <section className="un-time__main" aria-labelledby="un-time-current">
            <div className="un-time__readout">
              <div>
                <p className="un-time__readout-label">
                  <Icon name="clock" size={15} />
                  {dirty ? <span className="un-time__dirty">未保存</span> : '当前选择'}
                </p>
                <p id="un-time-current" className="un-time__value" aria-live="polite">
                  {selectedSlot?.label ?? '自动分配'}
                </p>
              </div>
              <dl className="un-time__facts">
                <div>
                  <dt>签到时段</dt>
                  <dd>{windowStart && windowEnd ? windowStart + '–' + windowEnd : '—'}</dd>
                </div>
                <div>
                  <dt>{dirty ? '当前生效' : '预计执行'}</dt>
                  <dd>{pref?.estimated ?? '—'}</dd>
                </div>
              </dl>
            </div>

            {!allowed ? (
              <p className="un-alert un-alert--warning">此部署未开放时间偏好；当前值只读。</p>
            ) : null}

            <div className="un-time__ruler-head">
              <h2 className="un-time__section-title">选择时间</h2>
              <span className="un-time__hint">
                <span className="un-time__hint-desktop">方向键移动，回车选择</span>
                <span className="un-time__hint-mobile">每 5 分钟一档</span>
                <span className="un-time__hint-unit">5 分钟一档</span>
              </span>
            </div>

            {slots.length === 0 ? (
              <p className="un-time__empty">
                还没有可用时间片；账号审核通过或今天有任务后再来设置。
              </p>
            ) : (
              <>
                {slots.some((slot) => slot.pct > 0) ? (
                  <p className="un-time__legend">色条越长，该时段越拥挤。</p>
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
                    const note = slotNote(slot)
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
                        aria-label={slot.label + (slot.disabled ? '，' + (slot.reason ?? '不可选') : note ? '，' + note : '')}
                        className={'un-time__slot' + (isSelected ? ' is-selected' : '') + tone}
                        disabled={slot.disabled || !allowed || saving}
                        tabIndex={isTabbable ? 0 : -1}
                        style={{ '--slot-pct': String(Math.min(100, slot.pct)) + '%' } as CSSProperties}
                        onClick={() => {
                          setDraft(slot.offset_min)
                          setError(null)
                        }}
                        onKeyDown={(event) => {
                          if (event.key === 'ArrowUp' || event.key === 'ArrowDown') {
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

            <div className={'un-time__actions' + (dirty ? ' is-dirty' : '')}>
              {error ? <p className="un-time__action-error" role="alert">{error}</p> : null}
              <button
                type="button"
                className="un-btn un-btn--primary"
                disabled={!canSave}
                onClick={() => {
                  if (draft === null) return
                  setError(null)
                  saveMutation.mutate(draft)
                }}
              >
                {saveMutation.isPending ? '保存中…' : '保存时间偏好'}
              </button>
              <button
                type="button"
                className="un-btn un-btn--ghost"
                disabled={!dirty || saving}
                onClick={() => {
                  setDraft(null)
                  setError(null)
                }}
              >
                放弃修改
              </button>
            </div>
            {selectedSlot?.edge_note ? (
              <p className="un-time__note">{selectedSlot.edge_note}</p>
            ) : null}
            <p className="un-time__reset-row">
              {stored === null ? (
                <span className="un-time__auto-note">当前已是自动分配</span>
              ) : (
                <button
                  type="button"
                  className="un-time__reset"
                  disabled={!canClear}
                  onClick={(event) => {
                    resetReturnFocus.current = event.currentTarget
                    setResetError(null)
                    setResetOpen(true)
                  }}
                >
                  恢复自动分配
                </button>
              )}
            </p>
          </section>

          <aside className="un-time__aside">
            <h2 className="un-time__aside-title">时间怎么生效</h2>
            <p>
              选择的是「开始尝试」的偏好时刻。系统会在签到时段内按容量调度，
              所以实际执行可能早于或晚于这个时刻。
            </p>
            <p>
              标记“紧张”或“满员”的档位仍可保存，但高峰时段可能顺延。
              审核中的账号会暂时没有可选项。
            </p>
            <p className="un-time__aside-quiet">
              时间以学校配置的时区为准；当前页面显示的是上海时间。
            </p>
          </aside>
        </div>
      )}

      <Modal
        open={resetOpen}
        onOpenChange={setResetOpen}
        title="恢复自动分配？"
        description="会清除已选时间；从明天起生效，今天的记录不会改变。"
        returnFocusTo={resetReturnFocus.current}
        className="un-dialog vn-dialog"
        footer={
          <>
            <button
              type="button"
              className="vn-btn vn-btn--secondary"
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
              disabled={resetMutation.isPending}
              onClick={() => {
                setResetError(null)
                resetMutation.mutate()
              }}
            >
              {resetMutation.isPending ? '处理中…' : '恢复自动分配'}
            </button>
          </>
        }
      >
        <p className="vn-dialog__copy">恢复后系统会按窗口和容量重新安排；想再固定时间，可以随时回来选。</p>
        {resetError ? <p className="vn-dialog__error" role="alert">{resetError}</p> : null}
      </Modal>

      <Modal
        open={blocker.status === 'blocked'}
        onOpenChange={(open) => {
          if (!open) blocker.reset?.()
        }}
        title="放弃未保存的修改？"
        description="离开后，尚未保存的时间选择会丢失。"
        className="un-dialog vn-dialog"
        footer={
          <>
            <button type="button" className="vn-btn vn-btn--primary" onClick={() => blocker.reset?.()}>
              继续编辑
            </button>
            <button type="button" className="vn-btn vn-btn--secondary" onClick={() => blocker.proceed?.()}>
              放弃修改
            </button>
          </>
        }
      >
        <p className="vn-dialog__copy">当前选择还没有保存；保存后从明天起生效。</p>
      </Modal>
    </div>
  )
}
