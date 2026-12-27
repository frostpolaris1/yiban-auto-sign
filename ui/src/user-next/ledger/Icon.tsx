/* 由 ui/lab/product/ 同源复制：设计语言以演示稿为准，改样式请改演示稿再同步。
 * 只允许改数据接线与本文件顶部注释，不改标记与类名。 */

import type { ReactNode } from 'react'

export type IconSize = 14 | 16 | 18 | 20

export function Icon({
  name,
  size = 18,
  strokeWidth = 1.65,
  className,
}: {
  name: string
  size?: IconSize
  strokeWidth?: number
  className?: string
}) {
  const paths: Record<string, ReactNode> = {
    brand: (
      <>
        <path d="M5.2 14.8A7.2 7.2 0 1 1 14.8 14.8" />
        <path d="M7.2 10.4l2 2 4-4.4" />
      </>
    ),
    activity: <path d="M2.8 12.6l3.4-3.8 2.8 2.4 3.8-5.2 2.4 2.8h2" />,
    check: <path d="M4.5 10.5l3.5 3.5 7.5-8" />,
    checkCircle: (
      <>
        <circle cx="10" cy="10" r="7.4" />
        <path d="M6.8 10.2l2.1 2.1 4.4-4.6" />
      </>
    ),
    inbox: (
      <>
        <rect x="3" y="4.5" width="14" height="11" rx="2.2" />
        <path d="M3 11.2h4l1.2 1.8h3.6l1.2-1.8h4" />
      </>
    ),
    lock: (
      <>
        <rect x="4.6" y="9.2" width="10.8" height="7.6" rx="2" />
        <path d="M7.2 9.2V6.8a2.8 2.8 0 0 1 5.6 0v2.4" />
      </>
    ),
    chevron: <path d="M7.8 4.5L13.3 10l-5.5 5.5" />,
    chevronDown: <path d="M5.5 8l4.5 4.5L14.5 8" />,
    back: <path d="M12.2 4.5L6.7 10l5.5 5.5" />,
    close: <path d="M5.5 5.5l9 9M14.5 5.5l-9 9" />,
    plus: <path d="M10 4.2v11.6M4.2 10h11.6" />,
    sliders: (
      <>
        <path d="M3.5 6.5h13M3.5 13.5h13" />
        <circle cx="7.5" cy="6.5" r="2" fill="currentColor" stroke="none" />
        <circle cx="13" cy="13.5" r="2" fill="currentColor" stroke="none" />
      </>
    ),
    help: (
      <>
        <circle cx="10" cy="10" r="7.4" />
        <path d="M7.8 7.8a2.2 2.2 0 1 1 3.7 1.6c-.8.6-1.5 1-1.5 2.1" />
        <circle cx="10" cy="14.3" r=".85" fill="currentColor" stroke="none" />
      </>
    ),
    sun: (
      <>
        <circle cx="10" cy="10" r="3.3" />
        <path d="M10 2.5v1.7M10 15.8v1.7M2.5 10h1.7M15.8 10h1.7M4.7 4.7l1.2 1.2M14.1 14.1l1.2 1.2M15.3 4.7l-1.2 1.2M5.9 14.1l-1.2 1.2" />
      </>
    ),
    moon: <path d="M16.1 12.3A6.5 6.5 0 0 1 7.7 3.9a6.8 6.8 0 1 0 8.4 8.4Z" />,
    play: <path d="M6.8 4.4v11.2l8.6-5.6-8.6-5.6Z" />,
    pause: <path d="M7.2 4.6v10.8M12.8 4.6v10.8" />,
    list: <path d="M4 5.5h12M4 10h12M4 14.5h8" />,
    calendar: (
      <>
        <rect x="3" y="4.5" width="14" height="12.5" rx="2.2" />
        <path d="M3 8.5h14M6.8 2.8v3.2M13.2 2.8v3.2" />
      </>
    ),
    calendarCheck: (
      <>
        <rect x="3" y="4.5" width="14" height="12.5" rx="2.2" />
        <path d="M3 8.5h14M6.8 2.8v3.2M13.2 2.8v3.2M7 12.3l2 2 4-4.2" />
      </>
    ),
    globe: (
      <>
        <circle cx="10" cy="10" r="7.4" />
        <path d="M2.8 10h14.4M10 2.6c2.2 2.2 3.2 4.8 3.2 7.4s-1 5.2-3.2 7.4c-2.2-2.2-3.2-4.8-3.2-7.4S7.8 4.8 10 2.6Z" />
      </>
    ),
    refresh: (
      <>
        <path d="M16 8.2A6.3 6.3 0 1 0 15.8 12.6" />
        <path d="M16 4v4.2h-4.2" />
      </>
    ),
    download: <path d="M10 3.3v8.1M6.9 8.5l3.1 3.1 3.1-3.1M4.2 14.4v1.8h11.6v-1.8" />,
    user: (
      <>
        <circle cx="10" cy="6.8" r="3" />
        <path d="M3.8 16.8c.9-2.9 3.2-4.4 6.2-4.4s5.3 1.5 6.2 4.4" />
      </>
    ),
    users: (
      <>
        <circle cx="7.7" cy="7" r="2.8" />
        <path d="M2.9 16.5c.8-2.7 2.6-4.1 4.8-4.1s4 1.4 4.8 4.1" />
        <path d="M13.1 4.7a2.7 2.7 0 0 1 0 5.1" />
        <path d="M14.3 12.7c1.6.5 2.6 1.8 3 3.8" />
      </>
    ),
    key: (
      <>
        <circle cx="7" cy="13" r="3.1" />
        <path d="M9.3 10.7L15.8 4.2M13.4 6.6l2 2M14.9 5.1l2 2" />
      </>
    ),
    shield: (
      <>
        <path d="M10 2.8l5.5 2v4.1c0 3.4-2.2 6.1-5.5 7.4-3.3-1.3-5.5-4-5.5-7.4V4.8L10 2.8Z" />
        <path d="M7.6 9.8l1.7 1.7 3.3-3.5" />
      </>
    ),
    device: (
      <>
        <rect x="5.2" y="2.8" width="9.6" height="14.4" rx="2" />
        <path d="M9 14.8h2" />
      </>
    ),
    trash: (
      <path d="M4 5.8h12M8 5.8V3.9h4v1.9M5.6 5.8l.7 10h7.4l.7-10M8.5 8.8v4.2M11.5 8.8v4.2" />
    ),
    clock: (
      <>
        <circle cx="10" cy="10" r="7.4" />
        <path d="M10 5.8V10l2.8 1.8" />
      </>
    ),
    mail: (
      <>
        <rect x="2.8" y="4.8" width="14.4" height="10.4" rx="2" />
        <path d="M3.6 5.7L10 11l6.4-5.3" />
      </>
    ),
    bell: (
      <path d="M5.4 13.5V9a4.6 4.6 0 0 1 9.2 0v4.5M3.8 13.5h12.4M8.2 16.1a1.9 1.9 0 0 0 3.6 0" />
    ),
    alert: (
      <>
        <path d="M10 3.1l7 12.4H3L10 3.1Z" />
        <path d="M10 7.4v3.6" />
        <circle cx="10" cy="13.5" r=".75" fill="currentColor" stroke="none" />
      </>
    ),
    info: (
      <>
        <circle cx="10" cy="10" r="7.4" />
        <path d="M10 9v4.8" />
        <circle cx="10" cy="6.4" r=".8" fill="currentColor" stroke="none" />
      </>
    ),
    arrowRight: <path d="M4.5 10h11M11.2 5.8L15.5 10l-4.3 4.2" />,
  }
  return (
    <svg
      className={`d-icon${className ? ' ' + className : ''}`}
      width={size}
      height={size}
      viewBox="0 0 20 20"
      fill="none"
      stroke="currentColor"
      strokeWidth={strokeWidth}
      strokeLinecap="round"
      strokeLinejoin="round"
      aria-hidden="true"
      focusable="false"
    >
      {paths[name]}
    </svg>
  )
}
