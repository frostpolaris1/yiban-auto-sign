import { test, expect } from '@playwright/test'
import { USER_ACCOUNT, USER_DIAGNOSTICS, USER_SIGN_STATUS, mockUserAppApi } from './support/fake-user-app-api'

/**
 * 用户端七页行为契约。
 *
 * - 未登录落登录页并带回跳；
 * - 全宽统一底部悬浮胶囊导航；指示丸随当前页滑动；
 * - user 只进用户端；admin/master 回管理台；
 * - 一人一号：成功、失败、待审核、无账号各有明确主文案；
 * - 今天 / 记录 / 我的 / 签到账号 / 添加账号 / 签到时间 / 修改密码
 *   七个路由都可直达，主要状态与保存动作有用户可见证据；
 * - 公告可关闭；390 无横向溢出，日历格与时间片保持可用触达。
 */

test.beforeEach(async ({ page }) => {
  // 夹具的“今天”固定为 2026-11-11；浏览器时钟必须同频，否则未来日与相对日期会错位。
  await page.clock.setFixedTime(new Date('2026-11-11T08:00:00+08:00'))
})

test('unauthenticated /app lands on login with redirect', async ({ page }) => {
  await mockUserAppApi(page, { role: null })
  await page.goto('/app')
  await expect(page).toHaveURL(/\/login\?redirect=%2Fapp$/)
})

test('portrait capsule nav reaches records', async ({ page }) => {
  await mockUserAppApi(page, { role: 'user' })
  await page.setViewportSize({ width: 390, height: 844 })
  await page.goto('/app')

  const capsule = page.locator('.sl-capsule')
  await expect(capsule).toBeVisible()
  await expect(capsule.locator('[aria-current="page"]')).toContainText('今天')
  // 胶囊固定在视口底部：底部 12px + 高度 64px
  const box = await capsule.boundingBox()
  expect(box).not.toBeNull()
  expect(Math.round((box as { y: number; height: number }).y + (box as { height: number }).height)).toBeLessThanOrEqual(844)

  await capsule.locator('a', { hasText: '记录' }).click()
  await expect(page).toHaveURL(/\/app\/history$/)
  await expect(capsule.locator('[aria-current="page"]')).toContainText('记录')
  await expect(page.getByRole('heading', { name: '签到记录' })).toBeVisible()
})

test('desktop moves the three tabs into the top bar and reaches records', async ({ page }) => {
  await mockUserAppApi(page, { role: 'user' })
  await page.setViewportSize({ width: 1440, height: 900 })
  await page.goto('/app/me')

  const topNav = page.locator('.uapp-top-nav')
  await expect(topNav).toBeVisible()
  await expect(topNav.locator('[aria-current="page"]')).toContainText('我的')
  // 同一时刻只给一套导航：宽屏顶栏页签，底部胶囊收起
  await expect(page.locator('.sl-capsule')).toBeHidden()
  await expect(page.getByRole('heading', { name: '我的' })).toBeVisible()

  await topNav.locator('a', { hasText: '记录' }).click()
  await expect(page).toHaveURL(/\/app\/history$/)
  await expect(topNav.locator('[aria-current="page"]')).toContainText('记录')
  await expect(page.getByRole('heading', { name: '签到记录' })).toBeVisible()
})

test('navigation hands over at 768: capsule below, top tabs above', async ({ page }) => {
  await mockUserAppApi(page, { role: 'user' })
  await page.setViewportSize({ width: 767, height: 900 })
  await page.goto('/app')

  await expect(page.locator('.sl-capsule')).toBeVisible()
  await expect(page.locator('.uapp-top-nav')).toBeHidden()

  await page.setViewportSize({ width: 768, height: 900 })
  await expect(page.locator('.uapp-top-nav')).toBeVisible()
  await expect(page.locator('.sl-capsule')).toBeHidden()
})

test('admin visiting /app is sent back to the console', async ({ page }) => {
  await mockUserAppApi(page, { role: 'admin' })
  await page.goto('/app')
  await expect(page).toHaveURL('/')
})

test('today success shows the calm result, chosen time and 7-day strip', async ({ page }) => {
  await mockUserAppApi(page, { role: 'user' })
  await page.setViewportSize({ width: 390, height: 844 })
  await page.goto('/app')

  await expect(page.locator('.d-status-pill')).toHaveText('今日已签到')
  await expect(page.locator('.d-hero__time')).toHaveText('07:02')
  await expect(page.locator('.d-account__name')).toHaveText('东区宿舍')
  await expect(page.locator('.d-account-panel .d-chip')).toContainText('运行中')
  // 身份区头像 42px 方形，与设计层其它头像同构。
  await expect(page.locator('.d-account__avatar')).toHaveCSS('width', '38px')
  await expect(page.locator('.d-week')).toContainText('最近 7 天')
  // 表盘仍是窗口事实：起点、终点与设定时间都可见。
  await expect(page.locator('.d-chrono__scale').nth(1)).toHaveText('06:30')
  await expect(page.locator('.d-chrono__scale').nth(2)).toHaveText('07:50')
  await expect(page.locator('.d-spec__val').first()).toContainText('06:45')
  await expect(page.locator('.d-day.is-today')).toBeVisible()
  // 成功态不给「再试一次」这类空操作；只留回执入口。
  await expect(page.locator('.d-hero__acts')).not.toContainText('再试一次')
  // 同一个钟点只说一次：设定时刻在底栏与表盘图例各有一份，摘要句不再重复。
  await expect(page.locator('.d-hero__ev')).not.toContainText('06:45')
  // 07:02 落在窗口内，已签完的盘面不挂「非签到时段」。
  await expect(page.locator('.d-chrono__idle-label')).toHaveCount(0)

  const overflow = await page.evaluate(() => ({
    scroll: document.documentElement.scrollWidth,
    inner: window.innerWidth,
  }))
  expect(overflow.scroll).toBe(overflow.inner)
})

test('today hero fits the first screen on mobile', async ({ page }) => {
  await mockUserAppApi(page, { role: 'user' })
  await page.setViewportSize({ width: 390, height: 844 })
  await page.goto('/app')
  await expect(page.locator('.d-stage')).toBeVisible()
  await expect(page.locator('.d-week__row')).toBeVisible()

  const metrics = await page.evaluate(() => {
    const rect = (selector: string) => {
      const el = document.querySelector(selector)
      if (!el) return null
      const r = el.getBoundingClientRect()
      return { top: r.top, bottom: r.bottom, height: r.height }
    }
    return {
      stage: rect('.d-stage'),
      weekRow: rect('.d-week__row'),
      capsule: rect('.sl-capsule'),
      overflow: document.documentElement.scrollWidth - window.innerWidth,
    }
  })
  expect(metrics.overflow).toBe(0)
  expect(metrics.stage).not.toBeNull()
  expect(metrics.stage?.height).toBeLessThanOrEqual(540)
  expect(metrics.weekRow).not.toBeNull()
  expect(metrics.capsule).not.toBeNull()
  expect((metrics.weekRow as { bottom: number }).bottom).toBeLessThanOrEqual(
    (metrics.capsule as { top: number }).top,
  )
  // 信息不丢：三格事实仍在，移动端成功态隐藏重复的表盘。
  await expect(page.locator('.d-spec')).toHaveCount(3)
  await expect(page.locator('.d-hero__time')).toHaveText('07:02')
  await expect(page.locator('.d-stage__dial')).toBeHidden()
})

test('today failure shows the retry action only when suggested', async ({ page }) => {
  await mockUserAppApi(page, {
    role: 'user',
    signStatus: [
      {
        account_id: USER_ACCOUNT.id,
        display_name: USER_ACCOUNT.display_name,
        phone_masked: USER_ACCOUNT.phone_masked,
        account_status: 'active',
        state: 'failed',
        run_at: '2026-11-11T07:12:00+08:00',
        stale: false,
      },
    ],
    diagnostics: [
      {
        account_id: USER_ACCOUNT.id,
        display_name: USER_ACCOUNT.display_name,
        phone_masked: USER_ACCOUNT.phone_masked,
        account_status: 'active',
        state: 'failed',
        run_at: '2026-11-11T07:12:00+08:00',
        attempts: 2,
        result: '',
        next_retry_at: '2026-11-11T07:20:00+08:00',
        suggestion: 'retry_now',
      },
    ],
  })
  await page.clock.setFixedTime(new Date('2026-11-11T07:30:00+08:00'))
  await page.setViewportSize({ width: 390, height: 844 })
  await page.goto('/app')

  await expect(page.locator('.d-status-pill')).toHaveText('今日未签到')
  await expect(page.locator('.d-hero__acts')).toContainText('再试一次')
  await expect(page.getByRole('button', { name: '再试一次' })).toBeInViewport()
  expect(
    await page.evaluate(() => document.documentElement.scrollWidth - window.innerWidth),
  ).toBe(0)
  await expect(page.locator('.d-chrono__metric')).toHaveText('20分')
  // 已过期的重试时间仅保留在时线。
  await expect(page.locator('.d-spec__val').last()).toContainText('排期待确认')
  await expect(page.locator('.d-flow-card')).toContainText('07:20')
  // 时线方向：07:20 已经发生（实心），07:50 还没到（空心）。
  await expect(page.locator('.d-flow__item.is-future')).toHaveCount(1)
  await expect(page.locator('.d-flow__item.is-future')).toContainText('07:50')
})

test('a closed window says so on the dial and leaves no future node', async ({ page }) => {
  await mockUserAppApi(page, {
    role: 'user',
    signStatus: [
      {
        account_id: USER_ACCOUNT.id,
        display_name: USER_ACCOUNT.display_name,
        phone_masked: USER_ACCOUNT.phone_masked,
        account_status: 'active',
        state: 'failed',
        run_at: '2026-11-11T07:49:00+08:00',
        stale: false,
      },
    ],
    diagnostics: [
      {
        account_id: USER_ACCOUNT.id,
        display_name: USER_ACCOUNT.display_name,
        phone_masked: USER_ACCOUNT.phone_masked,
        account_status: 'active',
        state: 'failed',
        run_at: '2026-11-11T07:49:00+08:00',
        attempts: 3,
        result: '',
        next_retry_at: null,
        suggestion: 'retry_now',
      },
    ],
  })
  await page.clock.setFixedTime(new Date('2026-11-11T08:10:00+08:00'))
  await page.goto('/app')

  await expect(page.locator('.d-status-pill')).toHaveText('今日未签到')
  // 窗口已过才轮到「非签到时段」解释盘为什么停住；窗口内的盘面不该出现这行字。
  await expect(page.locator('.d-chrono__idle-label')).toHaveText('非签到时段')
  // 时线方向：窗口都过去了，没有还没到的节点。
  await expect(page.locator('.d-flow__item.is-future')).toHaveCount(0)
})

test('today pending account shows review state and no retry', async ({ page }) => {
  await mockUserAppApi(page, {
    role: 'user',
    accounts: [{ ...USER_ACCOUNT, status: 'pending' }],
    signStatus: [],
    diagnostics: [],
  })
  await page.setViewportSize({ width: 390, height: 844 })
  await page.goto('/app')

  await expect(page.locator('.d-status-pill')).toHaveText('账号正在审核')
  await expect(page.locator('.d-hero__acts')).not.toContainText('再试一次')
  // 审核期间不假装「等待签到」：表盘不出现。
  await expect(page.locator('.d-chrono')).toHaveCount(0)
  await expect(page.getByRole('button', { name: '查看进度' })).toBeInViewport()
  expect(
    await page.evaluate(() => document.documentElement.scrollWidth - window.innerWidth),
  ).toBe(0)
})

test('today empty account shows create action', async ({ page }) => {
  await mockUserAppApi(page, { role: 'user', accounts: [], signStatus: [], diagnostics: [] })
  await page.goto('/app')

  await expect(page.locator('.d-empty h2')).toHaveText('尚未绑定校园账号')
  await expect(page.getByRole('button', { name: '绑定校园账号' })).toBeVisible()
})

test('announcement can be dismissed and its close target stays 44px', async ({ page }) => {
  await mockUserAppApi(page, { role: 'user', announcement: '合成公告：窗口调整' })
  await page.goto('/app')

  const close = page.getByRole('button', { name: '关闭公告' })
  const box = await close.boundingBox()
  expect(box?.width).toBeGreaterThanOrEqual(44)
  expect(box?.height).toBeGreaterThanOrEqual(44)
  await expect(page.locator('.uapp-announcement')).toContainText('合成公告：窗口调整')
  await close.click()
  await expect(page.locator('.uapp-announcement')).toHaveCount(0)
})

test('user login lands on /app', async ({ page }) => {
  await mockUserAppApi(page, { role: null, loginRole: 'user' })
  await page.goto('/login')
  await page.locator('#login-email').fill('operator@example.com')
  await page.locator('#login-password').fill('not-a-real-password')
  await page.getByRole('button', { name: '登录', exact: true }).click()
  await expect(page).toHaveURL('/app')
})

test('admin login keeps the console landing', async ({ page }) => {
  await mockUserAppApi(page, { role: null, loginRole: 'admin' })
  await page.goto('/login')
  await page.locator('#login-email').fill('operator@example.com')
  await page.locator('#login-password').fill('not-a-real-password')
  await page.getByRole('button', { name: '登录', exact: true }).click()
  await expect(page).toHaveURL('/')
})

test('register tab shows the complete form and switches back', async ({ page }) => {
  await mockUserAppApi(page, { role: null })
  await page.goto('/register')

  await expect(page.locator('.uapp-seg-item.active')).toHaveText('注册')
  await expect(page.getByRole('heading', { name: '创建账号' })).toBeVisible()
  await expect(page.locator('#register-email')).toBeVisible()
  await expect(page.locator('#register-password')).toBeVisible()
  await expect(page.locator('#register-confirm')).toBeVisible()
  await expect(page.locator('#register-agree')).toBeVisible()

  await page.getByRole('tab', { name: '登录' }).click()
  await expect(page).toHaveURL(/\/login$/)
  await expect(page.locator('#login-email')).toBeVisible()
})

test('register closed state explains the switch', async ({ page }) => {
  await mockUserAppApi(page, { role: null, registrationEnabled: false })
  await page.goto('/register')
  await expect(page.getByText('当前未开放自助注册')).toBeVisible()
})

test('signing account page shows identity, device and controls', async ({ page }) => {
  await mockUserAppApi(page, { role: 'user' })
  await page.goto('/app/me/account')

  await expect(page.getByRole('heading', { name: '签到账号', level: 1 })).toBeVisible()
  await expect(page.locator('.un-account-hero__name')).toHaveText('东区宿舍')
  await expect(page.getByRole('heading', { name: '资料' })).toBeVisible()
  await expect(page.getByRole('heading', { name: '设备' })).toBeVisible()
  await expect(page.getByRole('heading', { name: '现场照片' })).toBeVisible()
  await expect(page.getByRole('heading', { name: '控制' })).toBeVisible()
  await expect(page.locator('.un-row', { hasText: '暂停签到' })).toContainText('运行中')
  await expect(page.locator('.un-row', { hasText: '签到地点' })).toContainText('自动定位')
  const staticRow = page.locator('.un-row--static', { hasText: '签到地点' })
  await staticRow.hover()
  await expect(staticRow).toHaveCSS('background-color', 'rgba(0, 0, 0, 0)')
  const dangerRow = page.locator('.un-row--danger', { hasText: '删除签到账号' })
  await dangerRow.hover()
  // 悬停底色取危险软色令牌，不写死哪个色号：调色板归一不该让这条断言变红。
  const dangerSoft = await page.evaluate(() => {
    const probe = document.createElement('div')
    probe.style.backgroundColor = 'var(--un-danger-soft)'
    document.body.appendChild(probe)
    const value = getComputedStyle(probe).backgroundColor
    probe.remove()
    return value
  })
  await expect(dangerRow).toHaveCSS('background-color', dangerSoft)
  await expect(page.locator('.uapp-top-nav [aria-current="page"]')).toContainText('我的')
})

test('new account detect-first reaches confirm, photo and pending', async ({ page }) => {
  await mockUserAppApi(page, { role: 'user', accounts: [], signStatus: [], diagnostics: [] })
  await page.goto('/app/me/account/new')

  await expect(page.getByRole('heading', { name: '添加签到账号' })).toBeVisible()
  // 口令确实由后端加密持久化，页面不得再声称“不保存”。
  await expect(page.getByText('口令会加密保存', { exact: false })).toBeVisible()
  await page.locator('#uapp-new-phone').fill('13800138000')
  await page.locator('#uapp-new-password').fill('platform-pass')
  await page.getByRole('button', { name: '识别我的账号' }).click()

  await expect(page.getByRole('heading', { name: '确认账号资料' })).toBeVisible()
  await expect(page.getByText('合成大学', { exact: false })).toBeVisible()
  await expect(page.getByText('合成学校甲', { exact: false })).toBeVisible()

  await page.getByRole('button', { name: '继续' }).click()
  await expect(page.getByRole('heading', { name: '补充现场照片' })).toBeVisible()

  await page.getByRole('button', { name: '跳过照片，直接提交' }).click()
  await expect(page.getByRole('heading', { name: '已提交审核' })).toBeVisible()
  await expect(page.getByText('资料已经在审核队列里')).toBeVisible()
})

test('records deep link shows the month and day detail', async ({ page }) => {
  await mockUserAppApi(page, { role: 'user' })
  await page.goto('/app/history?day=2026-11-10')

  await expect(page.getByRole('heading', { name: '签到记录' })).toBeVisible()
  await expect(page.locator('.un-cal__month')).toContainText('2026年11月')
  await expect(page.locator('.un-cal__legend')).toContainText('待确认')
  await expect(page.locator('.un-day-card')).toContainText('11月10日 星期二')
  await expect(page.locator('.un-day-card')).toContainText('东区宿舍')
  await expect(page.locator('.un-day-card')).toContainText('成功')

  await page.getByRole('button', { name: /11月9日/ }).click()
  await expect(page).toHaveURL(/day=2026-11-09/)
})

test('records future deep link falls back to today and keeps one tab stop', async ({ page }) => {
  await mockUserAppApi(page, { role: 'user' })
  await page.goto('/app/history?day=2027-01-09')

  await expect(page.locator('.un-cal__month')).toContainText('2026年11月')
  const selected = page.locator('.un-cal__cell[aria-pressed="true"]')
  await expect(selected).toHaveAttribute('data-day', '2026-11-11')
  await expect(page.locator('.un-cal__cell[tabindex="0"]')).toHaveCount(1)

  // 回看旧月份时，roving tab stop 必须留在当前月，而不是落到相邻月的灰格。
  await page.getByRole('button', { name: '上个月' }).click()
  await expect(page.locator('.un-cal__month')).toContainText('2026年10月')
  await expect(page.locator('.un-cal__cell[tabindex="0"]')).toHaveAttribute(
    'data-day',
    '2026-10-31',
  )
})

test('records and me agree on pending, skipped and mixed days', async ({ page }) => {
  await mockUserAppApi(page, {
    role: 'user',
    calendarDays: {
      '2026-11-09': { unknown: 1 },
      '2026-11-08': { skipped: 1 },
      '2026-11-07': { success: 1, failed: 1 },
      '2026-11-06': { success: 1, unknown: 1 },
    },
  })
  await page.goto('/app/history?day=2026-11-09')

  const pendingCell = page.locator('.un-cal__cell[data-day="2026-11-09"]')
  await expect(pendingCell).toHaveAttribute('aria-label', /1 个待确认/)
  await expect(pendingCell.locator('.un-cal__dot.is-pending')).toBeVisible()
  await expect(page.locator('.un-day-card')).toContainText('待确认')
  await expect(page.locator('.un-day-card .un-chip--pending')).toContainText('待确认')
  await expect(page.locator('.un-day-list__rail.is-pending')).toBeVisible()

  const skippedCell = page.locator('.un-cal__cell[data-day="2026-11-08"]')
  await expect(skippedCell).toHaveAttribute('aria-label', /1 个未执行/)
  await expect(skippedCell.locator('.un-cal__dot.is-warning')).toBeVisible()
  await skippedCell.click()
  await expect(page).toHaveURL(/day=2026-11-08/)
  await expect(page.locator('.un-day-card .un-chip--warning')).toContainText('未执行')
  await expect(page.locator('.un-day-list__rail.is-warning')).toBeVisible()

  const mixedCell = page.locator('.un-cal__cell[data-day="2026-11-07"]')
  await expect(mixedCell).toHaveAttribute('aria-label', /1 个失败，1 个成功/)
  await expect(mixedCell.locator('.un-cal__dot.is-danger')).toBeVisible()
  await mixedCell.click()
  await expect(page).toHaveURL(/day=2026-11-07/)
  await expect(page.locator('.un-day-card__meta .un-chip--danger')).toContainText('有失败')

  const successMixedCell = page.locator('.un-cal__cell[data-day="2026-11-06"]')
  await expect(successMixedCell).toHaveAttribute('aria-label', /1 个成功，1 个待确认/)
  await expect(successMixedCell.locator('.un-cal__dot.is-success')).toBeVisible()

  // 30 天聚合已收进「记录」页，这里不再重复校验热力条。
})

test('records day pick brings the detail into view on narrow layouts', async ({ page }) => {
  await mockUserAppApi(page, { role: 'user' })

  await page.setViewportSize({ width: 390, height: 844 })
  await page.goto('/app/history')
  await expect(page.locator('.vn-day')).toContainText('11月11日')
  const expectDetailBelowCalendar = async () => {
    await expect.poll(() => page.evaluate(() => window.scrollY)).toBe(0)
    const calendar = await page.locator('.vn-cal').boundingBox()
    const detail = await page.locator('.vn-day').boundingBox()
    expect(detail!.y).toBeGreaterThanOrEqual(calendar!.y + calendar!.height)
  }
  await expectDetailBelowCalendar()

  await page.locator('.un-cal__cell[data-day="2026-11-03"]').click()
  await expect(page).toHaveURL(/day=2026-11-03/)
  await expect
    .poll(async () => {
      const box = await page.locator('.vn-day').boundingBox()
      return box !== null && box.y >= 60 && box.y <= 260
    })
    .toBe(true)

  // 同一天重点击也要把明细重新带回视口。
  await page.evaluate(() => window.scrollTo(0, 0))
  await expect.poll(() => page.evaluate(() => window.scrollY)).toBe(0)
  await page.locator('.un-cal__cell[data-day="2026-11-03"]').click()
  await expect
    .poll(async () => {
      const box = await page.locator('.vn-day').boundingBox()
      return box !== null && box.y >= 60 && box.y <= 260
    })
    .toBe(true)

  // 换月：点邻月格会切月并把当月明细带回视口。
  await page.locator('.un-cal__cell[data-day="2026-10-31"]').click()
  await expect(page).toHaveURL(/day=2026-10-31/)
  await expect(page.locator('.un-cal__month')).toContainText('2026年10月')
  await expect
    .poll(async () => {
      const box = await page.locator('.vn-day').boundingBox()
      return box !== null && box.y >= 60 && box.y <= 260
    })
    .toBe(true)

  // 900–959 同样是窄布局：单列 + 选日后滚动到明细。
  await page.setViewportSize({ width: 920, height: 844 })
  await page.goto('/app/history')
  await expect(page.locator('.vn-day')).toBeVisible()
  const columns = await page
    .locator('.vn-records__layout')
    .evaluate((el) => getComputedStyle(el).gridTemplateColumns)
  expect(columns.trim().split(/\s+/)).toHaveLength(1)
  await expectDetailBelowCalendar()
  await page.locator('.un-cal__cell[data-day="2026-11-04"]').click()
  await expect
    .poll(async () => {
      const box = await page.locator('.vn-day').boundingBox()
      return box !== null && box.y >= 60 && box.y <= 260
    })
    .toBe(true)

  // ≥960 桌面双栏不强制滚动。
  await page.setViewportSize({ width: 1440, height: 900 })
  await page.goto('/app/history')
  await page.locator('.un-cal__cell[data-day="2026-11-05"]').click()
  await expect(page).toHaveURL(/day=2026-11-05/)
  expect(await page.evaluate(() => window.scrollY)).toBe(0)
})

test('records deep link lands on the day detail and future days stay inert', async ({ page }) => {
  await mockUserAppApi(page, { role: 'user' })
  await page.setViewportSize({ width: 390, height: 844 })
  await page.goto('/app/history?day=2026-11-09')

  await expect(page.locator('.vn-day')).toContainText('11月9日')
  await expect
    .poll(async () => {
      const box = await page.locator('.vn-day').boundingBox()
      return box !== null && box.y >= 60 && box.y <= 260
    })
    .toBe(true)
  await expect.poll(() => page.evaluate(() => window.scrollY)).toBeGreaterThan(0)

  await page.evaluate(() => window.scrollTo(0, 0))
  await expect.poll(() => page.evaluate(() => window.scrollY)).toBe(0)
  const future = page.locator('.un-cal__cell[data-day="2026-11-12"]')
  await expect(future).toHaveAttribute('aria-disabled', 'true')
  await future.click({ force: true })
  await page.waitForTimeout(250)
  await expect(page).toHaveURL(/day=2026-11-09/)
  expect(await page.evaluate(() => window.scrollY)).toBe(0)
  await expect(page.locator('.vn-day')).toContainText('11月9日')
})

test('records calendar marks use distinct shapes and colors, legend matches', async ({ page }) => {
  await mockUserAppApi(page, {
    role: 'user',
    calendarDays: {
      '2026-11-06': {},
      '2026-11-07': { failed: 1 },
      '2026-11-08': { skipped: 1 },
      '2026-11-09': { unknown: 1 },
    },
  })
  const classes = ['is-success', 'is-danger', 'is-warning', 'is-pending', 'is-none']
  const cellDays: Record<string, string> = {
    'is-success': '2026-11-11',
    'is-danger': '2026-11-07',
    'is-warning': '2026-11-08',
    'is-pending': '2026-11-09',
    'is-none': '2026-11-06',
  }

  for (const viewport of [
    { width: 390, height: 844 },
    { width: 1440, height: 900 },
  ]) {
    await page.setViewportSize(viewport)
    await page.goto('/app/history')
    await expect(page.locator('.un-cal__cell[data-day="2026-11-06"]')).toBeVisible()

    const readStyles = () =>
      page.evaluate(
        ({ names, days }) => {
          const read = (el: Element | null) => {
            if (!el) return null
            const s = getComputedStyle(el)
            const color =
              s.backgroundColor === 'rgba(0, 0, 0, 0)' ? s.borderTopColor : s.backgroundColor
            return {
              shape: [s.width, s.height, s.borderRadius, s.borderTopWidth, s.clipPath].join('|'),
              color,
            }
          }
          const cells: Record<string, { shape: string; color: string } | null> = {}
          const legend: Record<string, { shape: string; color: string } | null> = {}
          for (const name of names) {
            cells[name] = read(
              document.querySelector(`.un-cal__cell[data-day="${days[name]}"] .vn-cal__dot`),
            )
            legend[name] = read(document.querySelector('.vn-cal__legend .vn-cal__dot.' + name))
          }
          return {
            cells,
            legend,
            overflow: document.documentElement.scrollWidth - window.innerWidth,
          }
        },
        { names: classes, days: cellDays },
      )

    // 数据到达后 class 会从 is-none 切到真实状态；等过渡帧落定再比较。
    await expect
      .poll(async () => {
        const styles = await readStyles()
        const shapes = classes.map((name) => styles.cells[name]?.shape ?? null)
        const colors = classes.map((name) => styles.cells[name]?.color ?? null)
        const legendShapes = classes.map((name) => styles.legend[name]?.shape ?? null)
        const legendColors = classes.map((name) => styles.legend[name]?.color ?? null)
        return {
          filled: shapes.every(Boolean) && colors.every(Boolean),
          shapes: new Set(shapes).size,
          colors: new Set(colors).size,
          legendShapes: new Set(legendShapes).size,
          legendColors: new Set(legendColors).size,
          legendSynced: classes.every(
            (name) =>
              styles.legend[name]?.shape === styles.cells[name]?.shape &&
              styles.legend[name]?.color === styles.cells[name]?.color,
          ),
        }
      })
      .toEqual({
        filled: true,
        shapes: 5,
        colors: 5,
        legendShapes: 5,
        legendColors: 5,
        legendSynced: true,
      })

    expect((await readStyles()).overflow).toBe(0)
  }
})

test('records is-none marker keeps 3:1 contrast in both themes', async ({ page }) => {
  await mockUserAppApi(page, {
    role: 'user',
    calendarDays: { '2026-11-06': {} },
  })
  await page.goto('/app/history')
  await expect(page.locator('.un-cal__cell[data-day="2026-11-06"]')).toBeVisible()

  const readContrast = () =>
    page.evaluate(() => {
      const toRgb = (value: string) => {
        const nums = value.match(/[\d.]+/g)?.map(Number) ?? [0, 0, 0]
        return nums.slice(0, 3)
      }
      const luminance = (value: string) => {
        const [r, g, b] = toRgb(value).map((channel) => {
          const c = channel / 255
          return c <= 0.03928 ? c / 12.92 : Math.pow((c + 0.055) / 1.055, 2.4)
        })
        return 0.2126 * r + 0.7152 * g + 0.0722 * b
      }
      const ratio = (a: string, b: string) => {
        const la = luminance(a)
        const lb = luminance(b)
        return (Math.max(la, lb) + 0.05) / (Math.min(la, lb) + 0.05)
      }
      const card = document.querySelector('.vn-cal')!
      const cellDot = document.querySelector(
        '.un-cal__cell[data-day="2026-11-06"] .vn-cal__dot.is-none',
      )!
      const legendDot = document.querySelector('.vn-cal__legend .vn-cal__dot.is-none')!
      const surface = getComputedStyle(card).backgroundColor
      const cellBorder = getComputedStyle(cellDot).borderTopColor
      const legendBorder = getComputedStyle(legendDot).borderTopColor
      return {
        cellBorder,
        legendBorder,
        surface,
        same: cellBorder === legendBorder,
        ratio: ratio(cellBorder, surface),
      }
    })

  for (const theme of ['light', 'dark']) {
    await page.evaluate((next) => document.documentElement.setAttribute('data-theme', next), theme)
    await expect
      .poll(async () => {
        const metrics = await readContrast()
        return metrics.same && metrics.ratio >= 3
      })
      .toBe(true)
    const metrics = await readContrast()
    expect(metrics.cellBorder).toBe(metrics.legendBorder)
    expect(metrics.ratio).toBeGreaterThanOrEqual(3)
  }
})

test('me shows account facts, preferences and toggles failure mail', async ({ page }) => {
  await mockUserAppApi(page, { role: 'user' })
  await page.goto('/app/me')

  await expect(page.getByRole('heading', { name: '我的' })).toBeVisible()
  await expect(page.locator('.un-profile__facts')).toContainText('06:30–07:50')
  await expect(page.locator('.un-profile__facts')).toContainText('06:45')

  const toggle = page.getByRole('switch', { name: '失败邮件' })
  await expect(toggle).toHaveAttribute('aria-checked', 'true')
  await toggle.click()
  await expect(toggle).toHaveAttribute('aria-checked', 'false')

  await page.getByLabel('照片保留期').selectOption('180')
  await expect(page.getByLabel('照片保留期')).toHaveValue('180')
})

test('today facts never turn preferences into a confirmed schedule', async ({ page }) => {
  // 早签后仍保留偏好，但没有明天的任务记录。
  await mockUserAppApi(page, {
    role: 'user',
    signStatus: [
      {
        account_id: USER_ACCOUNT.id,
        display_name: USER_ACCOUNT.display_name,
        phone_masked: USER_ACCOUNT.phone_masked,
        account_status: 'active',
        state: 'success',
        run_at: '2026-11-11T06:31:00+08:00',
        stale: false,
      },
    ],
  })
  await page.clock.setFixedTime(new Date('2026-11-11T06:35:00+08:00'))

  await page.goto('/app/me')
  await expect(page.locator('.un-profile__facts')).toContainText('排期待确认')
  await page.goto('/app/me/account')
  await expect(page.locator('.vn-account__facts')).toContainText('排期待确认')

  await page.goto('/app')
  await expect(page.locator('.d-spec__val').first()).toContainText('06:45')
  await expect(page.locator('.d-flow-card')).not.toContainText('排入当次队列')
  await expect(page.locator('.d-spec__val').last()).toContainText('排期待确认')
})

test('me keeps one account entry and the security actions', async ({ page }) => {
  await mockUserAppApi(page, { role: 'user' })
  await page.goto('/app/me')

  const security = page.locator('.vn-panel', { hasText: '账号与安全' })
  await expect(page.locator('.vn-me__account-link')).toHaveAttribute('href', '/app/me/account')
  await expect(page.locator('a[href="/app/me/account"]')).toHaveCount(1)
  await expect(security).not.toContainText('易班口令与资料')
  await expect(security).not.toContainText('连接易班账号')
  await expect(security.getByRole('link', { name: /登录密码/ })).toBeVisible()
  await expect(security.getByRole('button', { name: /退出登录/ })).toBeVisible()
  await expect(security.getByRole('button', { name: /删除登录账号/ })).toBeVisible()

  await page.locator('.vn-me__account-link').click()
  await expect(page).toHaveURL(/\/app\/me\/account$/)
  await expect(page.locator('.un-account__title')).toHaveText('签到账号')
})

test('me account entry covers deleted state and keeps the restore banner', async ({ page }) => {
  await mockUserAppApi(page, {
    role: 'user',
    accounts: [{ ...USER_ACCOUNT, deleted_at: '2026-11-10T00:00:00Z' }],
    signStatus: [],
    diagnostics: [],
  })
  await page.goto('/app/me')

  const security = page.locator('.vn-panel', { hasText: '账号与安全' })
  await expect(page.locator('.vn-me__account-link')).toHaveAttribute(
    'href',
    '/app/me/account#restore',
  )
  await expect(security).not.toContainText('恢复签到账号')
  await expect(page.locator('.vn-note-banner')).toContainText('签到账号已删除')
  await expect(page.locator('.vn-note-banner .vn-link')).toHaveAttribute(
    'href',
    '/app/me/account#restore',
  )
  await expect(security.getByRole('link', { name: /登录密码/ })).toBeVisible()
  await expect(security.getByRole('button', { name: /退出登录/ })).toBeVisible()
  await expect(security.getByRole('button', { name: /删除登录账号/ })).toBeVisible()
})

test('me empty account entry goes to the add-account page', async ({ page }) => {
  await mockUserAppApi(page, { role: 'user', accounts: [], signStatus: [], diagnostics: [] })
  await page.goto('/app/me')

  const security = page.locator('.vn-panel', { hasText: '账号与安全' })
  await expect(page.locator('.vn-me__account-link')).toHaveAttribute(
    'href',
    '/app/me/account/new',
  )
  await expect(security).not.toContainText('连接易班账号')
  await page.locator('.vn-me__account-link').click()
  await expect(page).toHaveURL(/\/app\/me\/account\/new$/)
  await expect(page.getByRole('heading', { name: '添加签到账号' })).toBeVisible()
})

test('me reaches time preference and password pages', async ({ page }) => {
  await mockUserAppApi(page, { role: 'user' })
  await page.goto('/app/me')

  await page.getByRole('link', { name: /调整/ }).click()
  await expect(page).toHaveURL(/\/app\/me\/time$/)
  await expect(page.getByRole('heading', { name: '签到时间' })).toBeVisible()

  await page.getByRole('link', { name: '返回我的' }).click()
  await page.getByRole('link', { name: /登录密码/ }).click()
  await expect(page).toHaveURL(/\/app\/me\/password$/)
  await expect(page.locator('#un-pw-current')).toBeVisible()
})

test('me deletes the login account with the site password', async ({ page }) => {
  await mockUserAppApi(page, { role: 'user' })
  await page.goto('/app/me')

  await page.locator('.vn-row--danger').click()
  await page.locator('#uapp-reauth-password').fill('not-a-real-password')
  const request = page.waitForRequest(
    (req) => req.url().endsWith('/api/me/delete') && req.method() === 'POST',
  )
  await page.getByRole('dialog').getByRole('button', { name: '删除登录账号' }).click()
  const body = (await request).postDataJSON() as { current_password?: string }
  expect(body.current_password).toBe('not-a-real-password')
  await expect(page).toHaveURL(/\/login$/)
})

test('mobile records keep all calendar rows above the navigation', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 })
  await mockUserAppApi(page, { role: 'user' })
  await page.goto('/app/history')
  await expect(page.locator('.vn-cal__cell').last()).toBeVisible()
  const grid = await page.locator('.vn-cal__grid').boundingBox()
  const nav = await page.locator('.sl-capsule').boundingBox()
  expect(grid!.y + grid!.height).toBeLessThanOrEqual(nav!.y)
})

test('time grid arrows move between rows without changing the saved slot', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 })
  await mockUserAppApi(page, { role: 'user' })
  await page.goto('/app/me/time')
  const current = page.getByRole('option', { name: '06:45' })
  const below = page.getByRole('option', { name: '07:05' })
  await current.press('ArrowDown')
  await expect(below).toBeFocused()
  await expect(current).toHaveAttribute('aria-selected', 'true')
  await below.press('ArrowUp')
  await expect(current).toBeFocused()
  await current.press('ArrowDown')
  await page.keyboard.press('Enter')
  const save = page.getByRole('button', { name: '保存时间偏好' })
  await expect(save).toBeEnabled()
  const box = await save.boundingBox()
  const nav = await page.locator('.sl-capsule').boundingBox()
  expect(box!.y + box!.height).toBeLessThanOrEqual(nav!.y)
})

test('time preference saves a slot and shows the absolute time', async ({ page }) => {
  await mockUserAppApi(page, { role: 'user' })
  await page.goto('/app/me/time')

  await expect(page.locator('.un-time__value')).toHaveText('06:45')
  await page.getByRole('option', { name: '06:50' }).click()
  await page.getByRole('button', { name: '保存时间偏好' }).click()
  await expect(page.locator('.un-time__value')).toHaveText('06:50')
  await expect(page).toHaveURL(/\/app\/me\/time$/)
})

test('time preference restores automatic allocation', async ({ page }) => {
  await mockUserAppApi(page, { role: 'user' })
  await page.goto('/app/me/time')

  await page.getByRole('button', { name: '恢复自动分配' }).click()
  const dialog = page.getByRole('dialog')
  await expect(dialog).toContainText('会清除已选时间')
  await dialog.getByRole('button', { name: '恢复自动分配' }).click()
  await expect(page.locator('.un-time__value')).toHaveText('自动分配')
})

test('time preference skips disabled leading slot for keyboard users', async ({ page }) => {
  await mockUserAppApi(page, {
    role: 'user',
    timePref: {
      offset_min: null,
      allowed: true,
      window: { start: '06:30', end: '07:50' },
      slots: [
        { offset_min: 0, label: '06:30', pct: 100, disabled: true, reason: '已满', edge_note: '' },
        { offset_min: 5, label: '06:35', pct: 20, disabled: false, edge_note: '' },
      ],
      estimated: null,
      estimate_note: '',
    },
  })
  await page.goto('/app/me/time')

  const options = page.locator('[role="option"]')
  await expect(options.nth(0)).toBeDisabled()
  await expect(options.nth(1)).toBeEnabled()
  await options.nth(1).focus()
  await expect(options.nth(1)).toBeFocused()
})

test('failure mail switch round-trips without sticking', async ({ page }) => {
  await mockUserAppApi(page, { role: 'user' })
  await page.goto('/app/me')

  const toggle = page.getByRole('switch', { name: '失败邮件' })
  await expect(toggle).toHaveAttribute('aria-checked', 'true')
  await toggle.click()
  await expect(toggle).toHaveAttribute('aria-checked', 'false')
  await toggle.click()
  await expect(toggle).toHaveAttribute('aria-checked', 'true')
  await toggle.click()
  await expect(toggle).toHaveAttribute('aria-checked', 'false')
  await expect(toggle).toBeEnabled()
})

test('password page enforces the server policy', async ({ page }) => {
  await mockUserAppApi(page, { role: 'user' })
  await page.goto('/app/me/password')

  await page.locator('#un-pw-current').fill('not-a-real-password')
  await page.locator('#un-pw-next').fill('short')
  await page.locator('#un-pw-confirm').fill('short')
  await page.getByRole('button', { name: '保存新密码' }).click()
  await expect(page.getByText('新密码不符合规则')).toBeVisible()
  await expect(page.getByRole('heading', { name: '修改密码' })).toBeVisible()
})

test('password page reveals fields without leaving the form', async ({ page }) => {
  await mockUserAppApi(page, { role: 'user' })
  await page.goto('/app/me/password')

  await page.getByRole('button', { name: '显示当前密码' }).click()
  await expect(page.locator('#un-pw-current')).toHaveAttribute('type', 'text')
  await expect(page.getByRole('button', { name: '隐藏当前密码' })).toHaveAttribute(
    'aria-pressed',
    'true',
  )
})

test('delete signing account and refresh device send the site password', async ({ page }) => {
  await mockUserAppApi(page, { role: 'user' })
  await page.goto('/app/me/account')

  await page.locator('.un-row--danger', { hasText: '删除签到账号' }).click()
  await page.locator('#uapp-reauth-password').fill('not-a-real-password')
  const deleteRequest = page.waitForRequest(
    (req) =>
      req.url().endsWith(`/api/me/accounts/${USER_ACCOUNT.id}/delete`) &&
      req.method() === 'POST',
  )
  await page.getByRole('dialog').getByRole('button', { name: '删除签到账号' }).click()
  const deleteBody = (await deleteRequest).postDataJSON() as {
    current_password?: string
  }
  expect(deleteBody.current_password).toBe('not-a-real-password')

  await page.goto('/app/me/account')
  await page.getByRole('button', { name: /^刷新设备/ }).click()
  await page.locator('#uapp-reauth-password').fill('not-a-real-password')
  const refreshRequest = page.waitForRequest(
    (req) =>
      req.url().endsWith(`/api/accounts/${USER_ACCOUNT.id}/device-refresh`) &&
      req.method() === 'POST',
  )
  await page.getByRole('dialog').getByRole('button', { name: '刷新设备' }).click()
  const refreshBody = (await refreshRequest).postDataJSON() as {
    current_password?: string
  }
  expect(refreshBody.current_password).toBe('not-a-real-password')
})

test('credential edit sends current_password and expected_updated_at', async ({ page }) => {
  await mockUserAppApi(page, { role: 'user' })
  await page.goto('/app/me/account')

  await page.locator('.un-row', { hasText: '易班口令与资料' }).click()
  await page.locator('#uapp-edit-password').fill('new-platform-pass')
  await page.locator('#uapp-edit-current').fill('not-a-real-password')

  const request = page.waitForRequest(
    (req) =>
      req.url().endsWith(`/api/accounts/${USER_ACCOUNT.id}`) &&
      req.method() === 'PATCH',
  )
  await page.getByRole('dialog').getByRole('button', { name: '保存' }).click()
  const body = (await request).postDataJSON() as {
    current_password?: string
    expected_updated_at?: string
    password?: string
  }
  expect(body.current_password).toBe('not-a-real-password')
  expect(body.password).toBe('new-platform-pass')
  expect(body.expected_updated_at).toBe(USER_ACCOUNT.updated_at)
})

test('remark-only edit in the credentials sheet does not ask for the site password', async ({
  page,
}) => {
  await mockUserAppApi(page, { role: 'user' })
  await page.goto('/app/me/account')

  await page.locator('.un-row', { hasText: '易班口令与资料' }).click()
  await page.locator('#uapp-edit-name').fill('新备注')

  const request = page.waitForRequest(
    (req) =>
      req.url().endsWith(`/api/accounts/${USER_ACCOUNT.id}`) &&
      req.method() === 'PATCH',
  )
  await page.getByRole('dialog').getByRole('button', { name: '保存' }).click()
  const body = (await request).postDataJSON() as Record<string, unknown>
  expect(body.name).toBe('新备注')
  expect(body.current_password).toBeUndefined()
  expect(body.password).toBeUndefined()
  expect(body.phone).toBeUndefined()
  expect(body.phone_model).toBeUndefined()
})

test('no-op save in the credentials sheet sends nothing', async ({ page }) => {
  await mockUserAppApi(page, { role: 'user' })
  await page.goto('/app/me/account')

  let patched = 0
  page.on('request', (req) => {
    if (req.url().endsWith(`/api/accounts/${USER_ACCOUNT.id}`) && req.method() === 'PATCH') {
      patched += 1
    }
  })

  await page.locator('.un-row', { hasText: '易班口令与资料' }).click()
  await page.getByRole('dialog').getByRole('button', { name: '保存' }).click()
  await expect(page.getByRole('dialog')).toContainText('没有需要保存的修改。')
  expect(patched).toBe(0)
})

test('restore deleted signing account sends the site password', async ({ page }) => {
  await mockUserAppApi(page, {
    role: 'user',
    accounts: [{ ...USER_ACCOUNT, deleted_at: '2026-11-10T00:00:00Z' }],
    signStatus: [],
    diagnostics: [],
  })
  await page.goto('/app/me/account')

  await expect(page.locator('.un-chip', { hasText: '已删除' })).toBeVisible()
  const restoreRow = page.locator('.un-row', { hasText: '恢复签到账号' })
  await expect(restoreRow).not.toHaveClass(/un-row--danger/)
  await restoreRow.click()
  await page.locator('#uapp-reauth-password').fill('not-a-real-password')
  const request = page.waitForRequest(
    (req) =>
      req.url().endsWith(`/api/me/accounts/${USER_ACCOUNT.id}/restore`) &&
      req.method() === 'POST',
  )
  await page.getByRole('dialog').getByRole('button', { name: '恢复签到账号' }).click()
  const body = (await request).postDataJSON() as { current_password?: string }
  expect(body.current_password).toBe('not-a-real-password')
})

test('login on a soft-deleted account auto-restores and retries', async ({ page }) => {
  await mockUserAppApi(page, { role: null, loginRole: 'user', loginFailFirst: true })
  await page.goto('/login')

  const seen: string[] = []
  page.on('request', (request) => {
    const path = new URL(request.url()).pathname
    if (path === '/api/auth/login' || path === '/api/me/restore') seen.push(path)
  })

  await page.locator('#login-email').fill('operator@example.com')
  await page.locator('#login-password').fill('not-a-real-password')
  await page.getByRole('button', { name: '登录', exact: true }).click()

  await expect(page).toHaveURL(/\/app$/)
  expect(seen).toEqual(['/api/auth/login', '/api/me/restore', '/api/auth/login'])
})

test('auto-restore failure keeps the generic credential error', async ({ page }) => {
  await mockUserAppApi(page, { role: null, loginFailFirst: true })
  await page.route('**/api/me/restore', (route) =>
    route.fulfill({
      status: 401,
      contentType: 'application/json',
      body: JSON.stringify({ code: 'unauthorized', message: 'invalid email or password' }),
    }),
  )
  await page.goto('/login')

  await page.locator('#login-email').fill('operator@example.com')
  await page.locator('#login-password').fill('wrong-password')
  await page.getByRole('button', { name: '登录', exact: true }).click()

  await expect(page.getByRole('alert')).toContainText('邮箱或密码错误')
  await expect(page).toHaveURL(/\/login$/)
})

test('user-app UX invariants: skip link, 44px targets, calendar cell, keyboard time slots', async ({
  page,
}) => {
  await mockUserAppApi(page, { role: 'user', announcement: '维护通知' })
  await page.setViewportSize({ width: 390, height: 844 })
  await page.goto('/app')

  await expect(async () => {
    await page.keyboard.press('Tab')
    await expect(page.locator('.uapp-skip')).toBeFocused({ timeout: 1_000 })
  }).toPass({ timeout: 10_000 })

  const closeBox = await page.locator('.uapp-announcement-close').boundingBox()
  expect(closeBox?.width).toBeGreaterThanOrEqual(44)
  expect(closeBox?.height).toBeGreaterThanOrEqual(44)

  await page.goto('/app/history?day=2026-11-10')
  await expect(page.locator('.un-cal__cell').first()).toBeVisible()
  const cellBox = await page.evaluate(() => {
    const cell = document.querySelector('.un-cal__cell')
    return cell ? cell.getBoundingClientRect() : null
  })
  expect(cellBox?.width).toBeGreaterThanOrEqual(44)
  expect(cellBox?.height).toBeGreaterThanOrEqual(44)
  await expect(page.locator('.un-cal__cell[aria-pressed="true"]')).toBeVisible()

  await page.goto('/app/me/time')
  await expect(page.locator('.un-time__slot').first()).toBeVisible()
  const tickBox = await page.evaluate(() => {
    const tick = document.querySelector('.un-time__slot')
    return tick ? tick.getBoundingClientRect() : null
  })
  expect(tickBox?.width).toBeGreaterThanOrEqual(44)
  const selected = page.locator('.un-time__slot[aria-selected="true"]')
  await selected.focus()
  await selected.press('ArrowRight')
  await expect(page.locator('.un-time__slot[aria-label="06:50"]')).toBeFocused()
})

test('password page clears must_change_password and handles session expiry', async ({ page }) => {
  await mockUserAppApi(page, { role: 'user', mustChangePassword: true })
  await page.goto('/app/me/password')
  await expect(page.getByText('当前账号需要先完成密码修改，才能继续使用。')).toBeVisible()

  await page.locator('#un-pw-current').fill('OldPass123!')
  await page.locator('#un-pw-next').fill('NewStrong1!')
  await page.locator('#un-pw-confirm').fill('NewStrong1!')
  await page.getByRole('button', { name: '保存新密码' }).click()

  await expect(page).toHaveURL(/\/app\/me$/)
  await expect(page.getByText('当前账号需要先完成密码修改，才能继续使用。')).toHaveCount(0)

  await page.goto('/app/me/password')
  await expect(page.locator('#un-pw-current')).toBeVisible()
  await page.unroute('**/api/auth/change-password')
  await page.route('**/api/auth/change-password', (route) =>
    route.fulfill({
      status: 401,
      contentType: 'application/json',
      body: JSON.stringify({ error: { code: 'UNAUTHORIZED', message: 'expired' } }),
    }),
  )
  await page.route('**/api/auth/me', (route) =>
    route.fulfill({
      status: 401,
      contentType: 'application/json',
      body: JSON.stringify({ error: { code: 'UNAUTHORIZED', message: 'expired' } }),
    }),
  )
  await page.locator('#un-pw-current').fill('OldPass123!')
  await page.locator('#un-pw-next').fill('NewStrong2!')
  await page.locator('#un-pw-confirm').fill('NewStrong2!')
  await page.getByRole('button', { name: '保存新密码' }).click()

  await expect(page).toHaveURL(/\/login$/)
  await expect(page.getByText('会话已过期，请重新登录')).toBeVisible()
})

test('new account manual school switch waits for phone and password', async ({ page }) => {
  await mockUserAppApi(page, { role: 'user', accounts: [], signStatus: [], diagnostics: [] })
  await page.goto('/app/me/account/new')

  const manual = page.getByRole('button', { name: '手动选择学校' })
  await expect(manual).toBeDisabled()
  await page.locator('#uapp-new-phone').fill('1380000000')
  await expect(manual).toBeDisabled()
  await page.locator('#uapp-new-phone').fill('13800000000')
  await page.locator('#uapp-new-password').fill('demo-passphrase')
  await expect(manual).toBeEnabled()
  await expect(page.getByRole('heading', { name: '添加签到账号' })).toBeVisible()
})

test('today facts never offer retry without matching diagnostics', async ({ page }) => {
  await page.clock.setFixedTime(new Date('2026-11-11T07:30:00+08:00'))
  await mockUserAppApi(page, {
    role: 'user',
    signStatus: [{ ...USER_SIGN_STATUS[0], state: 'failed' }],
    diagnostics: [],
  })
  await page.goto('/app')
  await expect(page.locator('.d-status-pill')).toHaveText('今日未签到')
  await expect(page.locator('.d-stage')).not.toContainText(/再试一次|自动重试|超时/)
  await expect(page.getByRole('button', { name: '查看今日记录' })).toBeVisible()
})

test('today facts distinguish query failure from no task and allow recovery', async ({ page }) => {
  await mockUserAppApi(page, { role: 'user', diagnostics: [] })
  const path = '**/api/me/sign-status'
  const fail = (route: import('@playwright/test').Route) => route.fulfill({ status: 503, json: {} })
  await page.route(path, fail)
  await page.goto('/app')
  await expect(page.locator('.d-status-pill')).toHaveText('状态暂不可用', { timeout: 10000 })
  await expect(page.locator('.d-stage')).not.toContainText('自动签到')
  await page.unroute(path, fail)
  await page.getByRole('button', { name: '重新读取' }).click()
  await expect(page.locator('.d-status-pill')).toHaveText('今日已签到')
  await expect(page.locator('.d-hero__ev')).not.toContainText('1 次')
  await expect(page.locator('.d-flow-card')).not.toContainText('首次尝试')
})

for (const [state, expected] of [
  ['pending', '待执行'],
  ['running', '签到中'],
  ['skipped', '今日未执行'],
  [null, '今日暂无任务'],
  ['unknown', '暂无法确认'],
] as const) {
  test('today facts show ' + expected, async ({ page }) => {
    await mockUserAppApi(page, {
      role: 'user',
      signStatus: [{ ...USER_SIGN_STATUS[0], state, run_at: null }],
    })
    await page.goto('/app')
    await expect(page.locator('.d-status-pill')).toHaveText(expected)
    await expect(page.locator('.d-stage')).not.toContainText(/到点自动签到|自动重试|再试一次/)
    await expect(page.locator('.d-flow-card')).not.toContainText(/待签到|预计自动签到/)
  })
}

test('today facts reject yesterday’s receipt even if the calendar says signed', async ({ page }) => {
  await mockUserAppApi(page, {
    role: 'user',
    signStatus: [{ ...USER_SIGN_STATUS[0], run_at: '2026-11-10T07:02:00+08:00' }],
  })
  await page.goto('/app')
  await expect(page.locator('.d-status-pill')).toHaveText('暂无法确认')
  await expect(page.locator('.d-day.is-today')).not.toHaveClass(/d-day--signed/)
})

test('today facts keep the receipt when automation is paused', async ({ page }) => {
  await mockUserAppApi(page, {
    role: 'user',
    accounts: [{ ...USER_ACCOUNT, status: 'paused_user' }],
    signStatus: [{ ...USER_SIGN_STATUS[0], account_status: 'paused_user' }],
  })
  await page.goto('/app')
  await expect(page.locator('.d-status-pill')).toHaveText('今日已签到 · 已暂停')
  await expect(page.locator('.d-hero__time')).toHaveText('07:02')
  await page.goto('/app/me/account')
  await expect(page.locator('.vn-account__facts')).toContainText('今日已签到')
  await expect(page.locator('.vn-account__facts')).toContainText('暂停')
})

test('today facts show a future retry consistently on all three pages', async ({ page }) => {
  await page.clock.setFixedTime(new Date('2026-11-11T07:12:00+08:00'))
  await mockUserAppApi(page, {
    role: 'user',
    signStatus: [{ ...USER_SIGN_STATUS[0], state: 'failed' }],
    diagnostics: [{ ...USER_DIAGNOSTICS[0], state: 'failed', result: '',
      next_retry_at: '2026-11-11T07:20:00+08:00', suggestion: 'wait' }],
  })
  for (const [path, selector] of [
    ['/app', '.d-spec__val:last-of-type'],
    ['/app/me', '.un-profile__facts'],
    ['/app/me/account', '.vn-account__facts'],
  ]) {
    await page.goto(path)
    await expect(page.locator(selector).last()).toContainText('07:20 计划重试')
    await expect(page.getByRole('button', { name: '再试一次' })).toHaveCount(0)
  }
})

test('today facts keep the previous result visible on refresh failure', async ({ page }) => {
  await mockUserAppApi(page, { role: 'user', signStatus: [{ ...USER_SIGN_STATUS[0], stale: true }] })
  await page.goto('/app')
  await expect(page.locator('.d-status-pill')).toHaveText('今日已签到')
  await page.route('**/api/me/sign-status', (route) => route.fulfill({ status: 503, json: {} }))
  await page.getByRole('button', { name: '刷新', exact: true }).click()
  await expect(page.getByText('刷新失败，当前显示上次结果。')).toBeVisible({ timeout: 10000 })
  await expect(page.locator('.d-hero__time')).toHaveText('07:02')
})

test('today facts suppress retry suggestions for paused accounts', async ({ page }) => {
  await page.clock.setFixedTime(new Date('2026-11-11T07:12:00+08:00'))
  await mockUserAppApi(page, {
    role: 'user',
    accounts: [{ ...USER_ACCOUNT, status: 'paused_user' }],
    signStatus: [{ ...USER_SIGN_STATUS[0], state: 'failed', account_status: 'paused_user' }],
    diagnostics: [{ ...USER_DIAGNOSTICS[0], account_status: 'paused_user', state: 'failed', result: '',
      next_retry_at: '2026-11-11T07:20:00+08:00', suggestion: 'retry_now' }],
  })
  await page.goto('/app')
  await expect(page.locator('.d-status-pill')).toHaveText('已暂停')
  await expect(page.locator('.d-flow-card')).not.toContainText(/手动再试|计划自动重试/)
  await expect(page.locator('.d-stage')).not.toContainText('明天')
})

test('today facts separate slow loading from an omitted account', async ({ page }) => {
  await mockUserAppApi(page, { role: 'user', signStatus: [] })
  let release!: () => void
  const hold = new Promise<void>((resolve) => { release = resolve })
  await page.route('**/api/me/sign-status', async (route) => {
    await hold
    await route.fallback()
  })
  await page.goto('/app')
  try {
    await expect(page.locator('.d-status-pill')).toHaveText('加载中')
    await expect(page.locator('.d-stage')).not.toContainText('已排队')
  } finally {
    release()
  }
  await expect(page.locator('.d-status-pill')).toHaveText('暂无法确认')
})

test('today facts reject retry advice from an earlier attempt', async ({ page }) => {
  await page.clock.setFixedTime(new Date('2026-11-11T07:30:00+08:00'))
  await mockUserAppApi(page, {
    role: 'user',
    signStatus: [{ ...USER_SIGN_STATUS[0], state: 'failed', run_at: '2026-11-11T07:12:00+08:00' }],
    diagnostics: [{ ...USER_DIAGNOSTICS[0], state: 'failed', result: '', suggestion: 'retry_now' }],
  })
  await page.goto('/app')
  await expect(page.locator('.d-status-pill')).toHaveText('今日未签到')
  await expect(page.locator('.d-hero__acts')).toContainText('查看今日记录')
  await expect(page.locator('.d-stage')).not.toContainText('再试一次')
})

for (const [path, selector] of [
  ['/app', '.d-status-pill'],
  ['/app/me/account', '.vn-account__facts'],
  ['/app/me', '.un-profile__facts'],
]) {
  test('Shanghai midnight replaces the previous task on ' + path, async ({ page }) => {
    await page.clock.install({ time: new Date('2026-11-11T23:59:50+08:00') })
    await mockUserAppApi(page, { role: 'user' })
    let tomorrow = false
    await page.route('**/api/me/sign-status', (route) => route.fulfill({ json: {
      updated_at: tomorrow ? '2026-11-12T00:00:00+08:00' : '2026-11-11T23:59:58+08:00',
      items: tomorrow ? [{ ...USER_SIGN_STATUS[0], state: 'pending', run_at: null }] : USER_SIGN_STATUS,
    } }))
    await page.goto(path)
    const facts = page.locator(selector)
    await expect(facts).toContainText(path === '/app/me' ? '排期待确认' : '已签到')
    tomorrow = true
    await page.clock.fastForward(11000)
    await expect(facts).toContainText(path === '/app' ? '待执行' : '已排队')
    await expect(facts).not.toContainText('已签到')
  })
}

for (const pinned of [false, true]) {
  test('Shanghai midnight respects the records selection pinned=' + pinned, async ({ page }) => {
    await page.clock.install({ time: new Date('2026-11-11T23:59:50+08:00') })
    await mockUserAppApi(page, { role: 'user' })
    await page.goto(pinned ? '/app/history?day=2026-11-10' : '/app/history')
    const selected = page.locator('.un-cal__cell[aria-pressed="true"]')
    await expect(selected).toHaveAttribute('data-day', pinned ? '2026-11-10' : '2026-11-11')
    await page.clock.fastForward(11000)
    await expect(page.locator('.un-cal__cell[aria-current="date"]')).toHaveAttribute('data-day', '2026-11-12')
    await expect(selected).toHaveAttribute('data-day', pinned ? '2026-11-10' : '2026-11-12')
  })
}

test('Shanghai midnight refreshes a resumed tab before its next timer', async ({ page }) => {
  await page.clock.install({ time: new Date('2026-11-11T12:00:00+08:00') })
  await mockUserAppApi(page, { role: 'user' })
  await page.goto('/app')
  await expect(page.locator('.d-status-pill')).toHaveText('今日已签到')
  await page.route('**/api/me/sign-status', (route) => route.fulfill({ json: {
    updated_at: '2026-11-12T00:00:00+08:00',
    items: [{ ...USER_SIGN_STATUS[0], state: null, run_at: null }],
  } }))
  await page.clock.setSystemTime(new Date('2026-11-12T00:00:00+08:00'))
  await page.evaluate(() => document.dispatchEvent(new Event('visibilitychange')))
  await expect(page.locator('.d-status-pill')).toHaveText('今日暂无任务')
})

test('records month failure keeps day detail without inventing zero counts', async ({ page }) => {
  await mockUserAppApi(page, { role: 'user' })
  let offline = true
  await page.route(/\/api\/me\/sign-calendar\?/, route =>
    offline ? route.abort() : route.fallback(),
  )
  await page.goto('/app/history?day=2026-11-10')
  const alert = page.getByRole('alert').filter({ hasText: '日历读取失败' })
  await expect(alert).toBeVisible()
  await expect(page.locator('.un-day-card')).toContainText('东区宿舍')
  await expect(page.locator('.vn-records__stats')).not.toContainText('0')
  await expect(page.getByText(/天有记录 · 签到率/)).toHaveCount(0)
  await expect(page.getByRole('region', { name: '本月记录' })).toHaveCount(0)
  await expect(page.getByRole('button', { name: '导出 CSV' })).toBeDisabled()
  offline = false
  await alert.getByRole('button', { name: '重试' }).click()
  await expect(page.locator('.vn-cal__summary')).toHaveText(/^\d+ 天有记录 · 签到率 \d+%$/)
  await expect(page.getByRole('region', { name: '本月记录' })).toBeVisible()
  await expect(page.getByRole('button', { name: /11月9日/ })).toBeVisible()
})
