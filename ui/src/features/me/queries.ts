/**
 * **功能**
 * 用户端本人数据的查询键与取数钩子。
 *
 * **归属**
 * `features/me` 域容器：只组合 `lib/api` 的请求，不含展示。
 *
 * **口径**
 * 列表含已删除行，首页据此区分「无账号」与「已删除可恢复」。
 * 今日状态与诊断 30 秒轮询；手动签到后由调用方传 `fast` 提到 3 秒。
 * 日历按 from/to 分键，避免跨月串数据。
 * 公告失败静默；其余查询由各区块自己呈现错误与重试。
 */

import { useEffect, useState } from 'react'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { listAccounts } from '@/lib/api/account'
import { getAnnouncement } from '@/lib/api/announcement'
import {
  getDiagnostics,
  getMailNotify,
  getPhotoRetention,
  getSignCalendar,
  getSignCalendarDay,
  getSignStatus,
} from '@/lib/api/me'
import { getTimePref } from '@/lib/api/schedule'
import { todayKey } from './display'
import { listAccountPhotos } from '@/lib/api/photo'
import { listAllSchools } from '@/lib/api/school'

export const ME_KEYS = {
  accounts: ['me', 'accounts'] as const,
  schools: ['schools'] as const,
  signStatus: ['me', 'sign-status'] as const,
  diagnostics: ['me', 'diagnostics'] as const,
  timePref: ['me', 'time-pref'] as const,
  calendars: ['me', 'sign-calendar'] as const,
  calendar: (from: string, to: string) => ['me', 'sign-calendar', from, to] as const,
  calendarDay: (day: string) => ['me', 'sign-calendar-day', day] as const,
  announcement: ['announcement'] as const,
  /** 照片列表的**前缀**键：invalidate 用它，能命中所有 limit 变体。 */
  photosBase: (accountId: string) => ['account', accountId, 'photos'] as const,
  /**
   * 照片列表键必须带 limit。
   * 首页只要 1 张、账号页要 20 张，共用同一个键时后到者会把另一边的数据覆盖成
   * 「只有 1 张」或「多了 19 张」，两边都按自己的 limit 解读，列表就错位。
   */
  photos: (accountId: string, limit: number) =>
    ['account', accountId, 'photos', limit] as const,
  mailNotify: ['me', 'mail-notify'] as const,
  photoRetention: ['me', 'photo-retention'] as const,
}

export function useMyAccounts() {
  return useQuery({
    queryKey: ME_KEYS.accounts,
    queryFn: () => listAccounts({ include_deleted: true }),
    staleTime: 0,
  })
}

/** 身份卡展示和手动选校共用缓存；自动识别已返回学校，无需拉取全量列表。 */
export function useSchools(enabled = true) {
  return useQuery({
    enabled,
    queryKey: ME_KEYS.schools,
    queryFn: listAllSchools,
    staleTime: 300_000,
  })
}

// 上海零点立即切换业务日。后台定时器可能暂停，回到前台时再核对一次。
export function useBusinessNow() {
  const client = useQueryClient()
  const [now, setNow] = useState(() => new Date())
  useEffect(() => {
    let day = todayKey(new Date())
    let timer: number
    function tick() {
      window.clearTimeout(timer)
      const current = new Date()
      const key = todayKey(current)
      setNow(current)
      if (day !== key) {
        day = key
        for (const queryKey of [ME_KEYS.signStatus, ME_KEYS.diagnostics, ME_KEYS.timePref, ME_KEYS.calendars]) {
          void client.invalidateQueries({ queryKey })
        }
      }
      // 对齐整分钟，签到窗口截止和上海零点都在边界刷新。
      const untilMinute = 60_000 - current.getTime() % 60_000
      timer = window.setTimeout(tick, Math.min(30_000, untilMinute))
    }
    function resume() {
      if (!document.hidden) tick()
    }
    tick()
    document.addEventListener('visibilitychange', resume)
    return () => {
      window.clearTimeout(timer)
      document.removeEventListener('visibilitychange', resume)
    }
  }, [client])
  return now
}

export function useSignStatus(fast = false) {
  return useQuery({
    queryKey: ME_KEYS.signStatus,
    queryFn: getSignStatus,
    refetchInterval: fast ? 3_000 : 30_000,
    staleTime: 0,
  })
}

export function useDiagnostics(fast = false) {
  return useQuery({
    queryKey: ME_KEYS.diagnostics,
    queryFn: getDiagnostics,
    refetchInterval: fast ? 3_000 : 30_000,
    staleTime: 0,
  })
}

export function useTimePref() {
  return useQuery({
    queryKey: ME_KEYS.timePref,
    queryFn: getTimePref,
    staleTime: 0,
  })
}

export function useSignCalendar(from: string, to: string, enabled = true) {
  return useQuery({
    queryKey: ME_KEYS.calendar(from, to),
    queryFn: () => getSignCalendar(from, to),
    enabled,
    // 当天可能刚收到重试回执。回到当月时重读，历史月份仍复用缓存。
    staleTime: to >= todayKey(new Date()) ? 0 : 30_000,
  })
}

export function useSignCalendarDay(day: string | undefined) {
  return useQuery({
    queryKey: ME_KEYS.calendarDay(day ?? ''),
    queryFn: () => getSignCalendarDay(day!),
    enabled: day !== undefined,
    staleTime: day === todayKey(new Date()) ? 0 : 30_000,
    retry: false,
  })
}

export function useAnnouncement() {
  return useQuery({
    queryKey: ME_KEYS.announcement,
    queryFn: getAnnouncement,
    staleTime: 60_000,
    retry: false,
  })
}

export function useLatestPhoto(accountId: string | null) {
  return useQuery({
    queryKey: ME_KEYS.photos(accountId ?? 'none', 1),
    queryFn: () => listAccountPhotos(accountId!, { limit: 1 }),
    enabled: accountId !== null,
    staleTime: 30_000,
    retry: false,
  })
}

export function useMailNotify() {
  return useQuery({
    queryKey: ME_KEYS.mailNotify,
    queryFn: getMailNotify,
    staleTime: 0,
  })
}

export function usePhotoRetention() {
  return useQuery({
    queryKey: ME_KEYS.photoRetention,
    queryFn: getPhotoRetention,
    staleTime: 0,
  })
}
