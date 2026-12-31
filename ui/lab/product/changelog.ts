import { APP_VERSION } from './version'

export type ChangeEntry = {
  version: string
  date: string
  tag?: string
  items: string[]
}

/** 演示数据。正式版由此页读取 GET /api/changelog。 */
export const CHANGELOG: ChangeEntry[] = [
  {
    version: APP_VERSION,
    date: '2026-12-04',
    tag: '本次',
    items: [
      '页签导航改为底部悬浮胶囊，指示丸随页面滑动',
      '撤销窗口延长到 8 秒，覆盖暂停、改时间、移除账号与邮件提醒',
      '术语统一为签到、回执、可签到窗口、设定时间、自动重试、登录过期',
      '新增本周节奏折线，7 天签到时刻一眼看出波动',
      '短屏手机首屏改为 状态 → 下一步 → 表盘，主按钮不再被导航压住',
      '页脚补版权、许可证与仓库入口',
    ],
  },
]
