import { test, expect } from '@playwright/test'
import { DEVICE_READ, SESSION_PASSWORD } from './support/fake-accounts-api'
import { createPhotoFixture, PHOTO_BYTES } from './support/fake-photos'
import { USER_ACCOUNT, USER_DIAGNOSTICS, USER_SIGN_STATUS, USER_TIME_PREF, mockUserAppApi } from './support/fake-user-app-api'

/**
 * 用户端七页行为契约。
 *
 * - 未登录落登录页并带回跳；
 * - 窄屏使用悬浮底栏，平板和桌面使用顶栏；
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
  const schoolRequests: string[] = []
  page.on('request', (request) => {
    if (new URL(request.url()).pathname === '/api/schools') schoolRequests.push(request.url())
  })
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

  expect(schoolRequests).toHaveLength(0)
  await page.getByRole('button', { name: '继续' }).click()
  await expect(page.getByRole('heading', { name: '补充现场照片' })).toBeVisible()

  await page.getByRole('button', { name: '跳过照片，直接提交' }).click()
  await expect(page.getByRole('heading', { name: '已提交审核' })).toBeVisible()
  await expect(page.getByText('资料已经在审核队列里')).toBeVisible()
})

test('new account appends photos and offers one submit action', async ({ page }) => {
  const photos = createPhotoFixture({ byOwner: {} })
  await mockUserAppApi(page, { role: 'user', accounts: [], photos })
  await page.goto('/app/me/account/new')
  await page.locator('#uapp-new-phone').fill('13800138000')
  await page.locator('#uapp-new-password').fill('platform-pass')
  await page.getByRole('button', { name: '识别我的账号' }).click()
  await page.getByRole('button', { name: '继续' }).click()
  for (const number of [1, 2]) {
    const picker = page.waitForEvent('filechooser')
    await page.getByRole('button', { name: number === 1 ? /选择照片/ : /再上传一张/ }).click()
    await (await picker).setFiles({ name: 'synthetic.png', mimeType: 'image/png', buffer: PHOTO_BYTES })
    await expect(page.getByAltText('已上传的现场照片')).toHaveAttribute('src', new RegExp('photo-upload-' + number))
    expect(photos.byOwner[photos.owner]).toHaveLength(number)
  }
  await expect(page.getByRole('button', { name: /跳过照片/ })).toHaveCount(0)
  await page.getByRole('button', { name: '提交审核' }).click()
  await expect(page.getByRole('heading', { name: '已提交审核' })).toBeVisible()
})

test('week opens the actual receipt date, including today', async ({ page }) => {
  await mockUserAppApi(page, { role: 'user' })
  await page.goto('/app')
  await page.locator('.d-day').nth(5).press('Enter')
  await expect(page).toHaveURL(/history\?day=2026-11-10$/)
  await expect(page.locator('.un-day-card')).toContainText('11月10日 星期二')
  await page.goBack()
  await page.getByRole('button', { name: '查看回执' }).click()
  await expect(page).toHaveURL(/history\?day=2026-11-11$/)
  await expect(page.locator('.un-day-card')).toContainText('11月11日 星期三')
})

test('binding moves focus, keeps actions above the dock and refreshes approval', async ({ page }) => {
  const api = await mockUserAppApi(page, { role: 'user', accounts: [], signStatus: [], diagnostics: [] })
  await page.setViewportSize({ width: 390, height: 844 })
  await page.goto('/app')
  await page.getByRole('button', { name: '绑定校园账号' }).click()
  await page.getByLabel('易班手机号').fill('13800138000')
  await page.locator('#uapp-new-password').fill('platform-pass')
  await page.getByRole('button', { name: '识别我的账号' }).press('Enter')
  await expect(page.getByRole('heading', { name: '确认账号资料' })).toBeFocused()
  const next = page.getByRole('button', { name: '继续' })
  const rect = await next.boundingBox()
  const dock = await page.locator('.sl-capsule').boundingBox()
  expect(rect!.y + rect!.height).toBeLessThan(dock!.y)
  await next.press('Enter')
  await expect(page.getByRole('heading', { name: '补充现场照片' })).toBeFocused()
  await expect(page.getByRole('button', { name: /提交/ })).toHaveCount(1)
  await page.getByRole('button', { name: '跳过照片，直接提交' }).press('Enter')
  await expect(page.getByRole('heading', { name: '已提交审核' })).toBeFocused()
  await page.getByRole('link', { name: '回到今天' }).click()
  await expect(page.locator('.d-status-pill')).toHaveText('账号正在审核')
  await page.getByRole('button', { name: '查看进度' }).click()
  await expect(page.getByRole('heading', { name: '等待审核结果' })).toBeVisible()
  api.setAccounts([USER_ACCOUNT])
  await page.getByRole('button', { name: '刷新进度' }).click()
  await expect(page.locator('.un-account-hero__side')).toContainText('运行中')
  await expect(page.getByRole('status')).toContainText('审核已通过')
  await expect(page.getByRole('heading', { name: '等待审核结果' })).toHaveCount(0)
  await page.getByRole('link', { name: '设置签到时间' }).click()
  await expect(page.getByRole('heading', { name: '签到时间' })).toBeVisible()
  expect(api.calls.filter((c) => c.path === '/api/accounts' && c.method === 'POST')).toHaveLength(1)
})

test('binding allows recovery after detection fails without silently selecting a school', async ({ page }) => {
  await mockUserAppApi(page, { role: 'user', accounts: [] })
  await page.route('**/api/accounts/detect', (route) => route.fulfill({ status: 502, json: {} }))
  await page.setViewportSize({ width: 320, height: 568 })
  await page.goto('/app/me/account/new')
  await page.locator('#uapp-new-phone').fill('13800138000')
  await page.locator('#uapp-new-password').fill('platform-pass')
  await page.getByRole('button', { name: '识别我的账号' }).click()
  await expect(page.getByRole('alert')).toContainText('手动选学校')
  await page.getByRole('button', { name: '手动选择学校' }).click()
  await page.getByRole('radio').first().press('Space')
  await page.locator('#uapp-school-search').fill('没有匹配的学校')
  await page.getByRole('button', { name: '继续' }).click()
  await expect(page.getByRole('alert')).toContainText('请选择学校')
  await expect(page.locator('#uapp-school-search')).toBeFocused()
  await page.locator('#uapp-school-search').clear()
  await page.getByRole('radio').first().press('Space')
  await page.getByRole('button', { name: '继续' }).click()
  await expect(page.getByRole('heading', { name: '补充现场照片' })).toBeVisible()
  expect(await page.evaluate(() => document.documentElement.scrollWidth - innerWidth)).toBe(0)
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
  await page.goto('/app')
  await expect(page.locator('.d-day').nth(3)).toHaveAccessibleName(/未执行/)
  await expect(page.locator('.d-day').nth(4)).toHaveClass(/d-day--pending/)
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

test('unreadable preferences do not impersonate defaults and can be retried separately', async ({ page }) => {
  await mockUserAppApi(page, { role: 'user' })
  for (const endpoint of ['mail-notify', 'photo-retention', 'time-pref']) {
    await page.route('**/api/me/' + endpoint, route => route.fulfill({ status: 503, json: {} }))
  }
  await page.setViewportSize({ width: 320, height: 568 })
  await page.goto('/app/me')
  const panel = page.getByRole('region', { name: '签到与提醒' })
  await expect(panel.getByText('未读到')).toBeVisible()
  await expect(panel.getByText('自动', { exact: true })).toHaveCount(0)
  await expect(panel.getByRole('button', { name: '重试读取失败邮件' })).toBeVisible()
  await expect(panel.getByRole('switch')).toHaveCount(0)
  await expect(panel.getByRole('combobox', { name: '照片保留期' })).toHaveCount(0)
  await expect(panel.getByText('90 天')).toHaveCount(0)
  await page.unroute('**/api/me/mail-notify')
  await page.unroute('**/api/me/photo-retention')
  await page.route('**/api/me/mail-notify', route => route.fulfill({ json: { enabled: true } }))
  await page.route('**/api/me/photo-retention', route => route.fulfill({ json: { days: 180 } }))
  await panel.getByRole('button', { name: '重试读取失败邮件' }).press('Enter')
  await expect(panel.getByRole('switch')).toBeChecked()
  await expect(panel.getByRole('switch')).toBeFocused()
  await panel.getByRole('button', { name: '重试读取照片保留期' }).click()
  await expect(panel.getByRole('combobox', { name: '照片保留期' })).toHaveValue('180')
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(320)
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
  await expect(page.locator('#un-pw-next')).toHaveAccessibleDescription(
    '至少 10 个字符，至少 2 类（大写、小写、数字或符号），最多 1024 字节。',
  )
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
  await expect(page.locator('.d-status-pill')).toHaveText('签到结果待核对')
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
      diagnostics: state === 'skipped' ? [{ ...USER_DIAGNOSTICS[0], state, run_at: null, result: 'window_closed' }] : [],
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
  await expect(page.locator('.d-day.is-today')).toHaveAccessibleName(/待确认/)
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
  await expect(page.locator('.d-status-pill')).toHaveText('签到结果待核对')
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

test('today keeps its receipt while the week fails and offers a separate retry', async ({ page }) => {
  await mockUserAppApi(page, { role: 'user' })
  let offline = true
  await page.route(/\/api\/me\/sign-calendar\?/, route => offline ? route.abort() : route.fallback())
  await page.goto('/app')
  await expect(page.locator('.d-hero__time')).toHaveText('07:02')
  await expect(page.getByRole('alert')).toContainText('最近 7 天的记录读取失败')
  await expect(page.locator('.d-week__ratio')).toHaveCount(0)
  await expect(page.locator('.d-today-page__foot')).not.toContainText('连续')
  offline = false
  await page.getByRole('button', { name: '重试' }).click()
  await expect(page.locator('.d-day')).toHaveCount(7)
})

test('binding validates the focused field without sending an incomplete request', async ({ page }) => {
  await mockUserAppApi(page, { role: 'user', accounts: [] })
  let attempts = 0
  page.on('request', request => { if (request.url().endsWith('/api/accounts/detect')) attempts++ })
  await page.setViewportSize({ width: 320, height: 568 })
  await page.goto('/app/me/account/new')
  const submit = page.getByRole('button', { name: '识别我的账号' })
  await submit.press('Enter')
  const phone = page.locator('#uapp-new-phone')
  await expect(phone).toBeFocused()
  await expect(phone).toHaveAccessibleDescription('请输入 11 位易班手机号。')
  await phone.fill('13800138000')
  await phone.press('Enter')
  await expect(page.locator('#uapp-new-password')).toBeFocused()
  await expect(page.locator('#uapp-new-password')).toHaveAccessibleDescription('请输入易班登录口令。')
  expect(attempts).toBe(0)
})

test('review refresh keeps the known status on a network failure then shows rejection', async ({ page }) => {
  const api = await mockUserAppApi(page, { role: 'user', accounts: [{ ...USER_ACCOUNT, status: 'pending' }] })
  await page.goto('/app/me/account')
  const refresh = page.getByRole('button', { name: '刷新进度' })
  await expect(refresh).toBeEnabled()
  await refresh.click()
  await expect(page.getByRole('status')).toContainText('已刷新，仍在等待审核')
  let offline = true
  await page.route(/\/api\/accounts\?/, route => offline ? route.abort() : route.fallback())
  await refresh.click()
  await expect(page.getByRole('alert')).toContainText('刷新失败')
  await expect(page.locator('.un-account-hero__side')).toContainText('上次状态为待审核')
  await expect(page.getByRole('button', { name: /删除签到账号|刷新设备/ })).toHaveCount(0)
  offline = false
  api.setAccounts([{ ...USER_ACCOUNT, status: 'rejected', reject_reason: '请核对学校' }])
  await refresh.click()
  await expect(page.locator('.un-account-hero__reject')).toContainText('请核对学校')
  await page.goto('/app')
  await expect(page.locator('.d-status-pill')).toHaveText('审核未通过')
  await page.getByRole('button', { name: '查看审核意见' }).click()
  await expect(page.locator('.un-account-hero__reject')).toContainText('请核对学校')
})

test('short screen shows a failed submission and preserves the form for retry', async ({ page }) => {
  await mockUserAppApi(page, { role: 'user', accounts: [] })
  await page.setViewportSize({ width: 320, height: 568 })
  await page.goto('/app/me/account/new')
  await page.locator('#uapp-new-phone').fill('13800138000')
  await page.locator('#uapp-new-password').fill('platform-pass')
  await page.getByRole('button', { name: '识别我的账号' }).click()
  await page.getByRole('button', { name: '继续' }).click()
  await page.route('**/api/accounts', route => route.fulfill({ status: 503, json: {} }), { times: 1 })
  const submit = page.getByRole('button', { name: '跳过照片，直接提交' })
  await submit.click()
  const failure = page.getByRole('alert')
  await expect(failure).toContainText('系统维护中')
  await expect(failure).toBeInViewport({ ratio: 1 })
  const rect = (await failure.boundingBox())!
  expect(rect.y + rect.height).toBeLessThan((await page.locator('.sl-capsule').boundingBox())!.y)
  await expect(page.locator('.un-newacct__aside')).toContainText('合成学校甲')
  await submit.click()
  await expect(page.getByRole('heading', { name: '已提交审核' })).toBeVisible()
})

test('daily receipt keeps the full week visible and lets me fold the timeline', async ({ page }) => {
  await mockUserAppApi(page, { role: 'user' })
  await page.setViewportSize({ width: 390, height: 844 })
  await page.goto('/app')
  const progress = page.getByRole('button', { name: /签到进度/ })
  await expect(progress).toHaveAttribute('aria-expanded', 'false')
  await expect(page.locator('.d-week__row')).not.toContainText('—')
  await expect(page.locator('.d-day').first()).toHaveAccessibleName(/11 月 5 日.*已签到/)
  await progress.press('Enter')
  await expect(page.locator('.d-flow__list')).toBeVisible()
  await progress.press('Space')
  await expect(page.locator('.d-flow__list')).toBeHidden()
  await expect(progress).toBeFocused()
  await page.getByRole('button', { name: '提醒设置' }).click()
  await expect(page).toHaveURL(/me#vn-me-prefs$/)
  await expect(page.getByRole('switch', { name: '失败邮件' })).toBeInViewport()
})

test('daily records move across month boundaries without losing the selected receipt', async ({ page }) => {
  await mockUserAppApi(page, { role: 'user' })
  await page.setViewportSize({ width: 390, height: 844 })
  await page.goto('/app/history?day=2026-11-01')
  await page.getByRole('button', { name: '前一天' }).click()
  await expect(page).toHaveURL(/day=2026-10-31$/)
  await expect(page.locator('.vn-day')).toContainText('10月31日')
  await page.getByRole('button', { name: '后一天' }).click()
  await expect(page.locator('.vn-day')).toContainText('11月1日')
  await page.getByRole('button', { name: '回到今天' }).click()
  await expect(page.getByRole('button', { name: '后一天' })).toBeDisabled()
  await page.getByRole('button', { name: '回到日历' }).press('Enter')
  await expect(page.locator('[data-day="2026-11-11"]')).toBeFocused()
  await expect(page.locator('.vn-cal__month')).toBeInViewport()
})

test('daily monthly totals open the corresponding list and can be reset', async ({ page }) => {
  await mockUserAppApi(page, { role: 'user', calendarDays: {
    '2026-11-06': {}, '2026-11-08': { failed: 1 }, '2026-11-09': { unknown: 1 },
  } })
  await page.setViewportSize({ width: 320, height: 568 })
  await page.goto('/app/history')
  const monthly = page.getByRole('region', { name: '本月记录' })
  await page.getByRole('button', { name: '筛选漏签，1 天' }).press('Enter')
  await expect(monthly.locator('.vn-month__row')).toHaveCount(1)
  await expect(monthly.locator('.vn-month__row')).toContainText('11.08')
  await monthly.locator('.vn-month__row').press('Enter')
  await expect(page.locator('.vn-day__title')).toBeFocused()
  await expect(page.locator('.vn-day__title')).toContainText('11月8日')
  await page.getByRole('button', { name: '筛选待确认，1 天' }).press('Enter')
  await expect(monthly.getByRole('heading')).toBeInViewport()
  await monthly.getByRole('combobox').selectOption('none')
  await expect(monthly.locator('.vn-month__row')).toContainText('11.06')
  await monthly.getByRole('combobox').selectOption('all')
  await expect(monthly.locator('.vn-month__row')).toHaveCount(5)
  await monthly.getByRole('button', { name: /查看全部/ }).click()
  await expect(monthly.locator('.vn-month__row')).toHaveCount(11)
  await monthly.getByRole('button', { name: '收起' }).click()
  await expect(monthly.getByRole('heading')).toBeInViewport()
})

test('daily preferences expose one time value per row and open the relevant help action', async ({ page }) => {
  await mockUserAppApi(page, { role: 'user' })
  await page.goto('/app/me')
  const row = page.locator('.vn-row[href="/app/me/time"]')
  await expect(row).toHaveText(/06:45/)
  expect((await row.innerText()).match(/06:45/g)).toHaveLength(1)
  await page.getByText('修改时间什么时候生效？').press('Enter')
  await page.getByRole('link', { name: '调整签到时间' }).click()
  await expect(page).toHaveURL(/me\/time$/)
})

test('daily week uses the live receipt and keeps a mixed legend stable on focus', async ({ page }) => {
  await mockUserAppApi(page, { role: 'user', calendarDays: {
    '2026-11-06': {}, '2026-11-07': { failed: 1 }, '2026-11-08': { skipped: 1 },
    '2026-11-09': { unknown: 1 }, '2026-11-11': {},
  } })
  await page.setViewportSize({ width: 320, height: 568 })
  await page.goto('/app')
  await expect(page.locator('.d-week__ratio')).toHaveText('3 / 7 天已签到')
  await expect(page.locator('.d-today-page__foot')).toContainText('连续 2 天签到成功')
  const week = page.locator('.d-week')
  const height = await week.evaluate(node => node.getBoundingClientRect().height)
  await page.locator('.d-day').nth(4).focus()
  await expect(week.locator('.d-week__peek')).toContainText('待确认')
  expect(await week.evaluate(node => node.getBoundingClientRect().height)).toBe(height)
  await page.locator('.d-flow__toggle').click()
  await expect(page.locator('.d-flow__list')).toBeVisible()
})

test('daily calendar never labels unloaded or adjacent dates as empty', async ({ page }) => {
  await mockUserAppApi(page, { role: 'user' })
  let release!: () => void
  const wait = new Promise<void>(resolve => { release = resolve })
  await page.route('**/api/me/sign-calendar?*', async route => {
    await wait
    await route.fallback()
  })
  await page.goto('/app/history')
  const cell = page.locator('[data-day="2026-11-10"]')
  try {
    await expect(cell).toHaveAccessibleName(/读取中/)
    await expect(page.locator('.vn-cal__grid .vn-cal__dot, .vn-month__more')).toHaveCount(0)
  } finally {
    release()
  }
  await expect(cell).toHaveAccessibleName(/成功/)
  await expect(page.locator('[data-day="2026-10-31"]')).toHaveAccessibleName(/查看当日/)
})

test.describe('recovery', () => {
  test.beforeEach(async ({ page }) => {
    await page.setViewportSize({ width: 390, height: 844 })
    await page.clock.setFixedTime(new Date('2026-11-11T07:12:00+08:00'))
  })

  const failed = { ...USER_SIGN_STATUS[0], state: 'failed' as const }
  const detail = { ...USER_DIAGNOSTICS[0], state: 'failed' as const, result: '' }

  test('session expiry uses the site password and clears after login', async ({ page }) => {
    const expireOn = ['/api/accounts']
    await mockUserAppApi(page, { role: 'user', loginRole: 'user', expireOn })
    await page.goto('/app')
    await expect(page.getByText('会话已过期，请重新登录')).toBeVisible()
    await expect(page.getByText(/请使用本站邮箱和登录密码/)).toBeVisible()
    expireOn.length = 0
    await page.locator('#login-email').fill('operator@example.com')
    await page.locator('#login-password').fill('not-a-real-password')
    await page.locator('.auth-submit').first().click()
    await expect(page.locator('.d-status-pill')).toHaveText('今日已签到')
  })

  test('a session probe outage stays on the current route and can recover', async ({ page }) => {
    await mockUserAppApi(page)
    await page.route('**/api/auth/me', route => route.fulfill({ status: 503, json: {} }), { times: 1 })
    await page.goto('/app/history')
    await expect(page.getByRole('heading', { name: '暂时无法确认登录状态' })).toBeVisible()
    await expect(page.locator('.auth-form, .vn-cal')).toHaveCount(0)
    await page.getByRole('button', { name: '重新连接' }).press('Enter')
    await expect(page.locator('.vn-cal')).toBeVisible()
  })

  test('expired Yiban credentials open the correct form even without a task', async ({ page }) => {
    const api = await mockUserAppApi(page, { role: 'user', accounts: [{ ...USER_ACCOUNT, status: 'credential_error' }], signStatus: [] })
    await page.goto('/app')
    await page.getByRole('button', { name: '去更新口令' }).click()
    const dialog = page.getByRole('dialog')
    await expect(page.locator('#uapp-edit-password')).toBeFocused()
    await page.locator('#uapp-edit-password').fill('new-platform-pass')
    await dialog.getByRole('button', { name: '保存' }).click()
    await expect(dialog.getByRole('alert')).toContainText('本站登录密码')
    await expect(page.locator('#uapp-edit-current')).toBeFocused()
    await expect(dialog.getByRole('alert')).toBeInViewport()
    await page.locator('#uapp-edit-current').fill('not-a-real-password')
    await page.route('**/api/accounts/' + USER_ACCOUNT.id, route => {
      api.setAccounts([USER_ACCOUNT])
      return route.fulfill({ json: USER_ACCOUNT })
    }, { times: 1 })
    await dialog.getByRole('button', { name: '保存' }).click()
    await expect(dialog).toBeHidden()
    await expect(page.locator('.un-account-hero__side')).toContainText('运行中')
  })

  test('scheduled retry gives a time and waits for the real receipt', async ({ page }) => {
    const retryAt = '2026-11-11T07:20:00+08:00'
    const status: typeof USER_SIGN_STATUS = [{ ...USER_SIGN_STATUS[0], state: 'pending', run_at: retryAt }]
    await mockUserAppApi(page, { role: 'user', signStatus: status, diagnostics: [{
      ...detail, state: 'pending', run_at: retryAt, attempts: 1, suggestion: 'wait', next_retry_at: retryAt,
    }] })
    await page.goto('/app')
    const stage = page.locator('.d-stage')
    await expect(stage).toContainText('已安排自动重试')
    await expect(stage).toContainText('07:20')
    await expect(stage).not.toContainText(/需处理|再试一次/)
    await page.getByRole('button', { name: '查看尝试记录' }).click()
    await expect(page.getByRole('dialog')).toContainText('07:20')
    await expect(page.getByRole('dialog')).not.toContainText('最后尝试')
    await expect(page.locator('.d-flow-card')).toContainText('计划自动重试')
    await page.keyboard.press('Escape')
    await expect(page.getByRole('button', { name: '查看尝试记录' })).toBeFocused()
    status[0] = { ...USER_SIGN_STATUS[0], run_at: '2026-11-11T07:20:00+08:00' }
    await page.clock.setFixedTime(new Date('2026-11-11T07:21:00+08:00'))
    await page.getByRole('button', { name: '刷新结果' }).click()
    await expect(page.locator('.d-status-pill')).toHaveText('今日已签到')
    await expect(stage).not.toContainText('已安排自动重试')
  })

  test('elapsed retry still waits for a receipt after next_retry_at clears', async ({ page }) => {
    await mockUserAppApi(page, { role: 'user', signStatus: [{ ...failed, state: 'pending' }],
      diagnostics: [{ ...detail, state: 'pending', attempts: 1, next_retry_at: null, suggestion: 'wait' }],
    })
    await page.goto('/app')
    await expect(page.locator('.d-stage')).toContainText('正在等待重试结果')
    await expect(page.locator('.d-stage')).not.toContainText('计划重试')
  })

  test('a failure needing help leads to the task time without requesting a password', async ({ page }) => {
    await mockUserAppApi(page, { role: 'user', signStatus: [failed], diagnostics: [{ ...detail, suggestion: 'contact_admin' }] })
    await page.goto('/app')
    await page.getByRole('button', { name: '如何联系管理员' }).click()
    await expect(page.getByRole('dialog')).toContainText('任务时间 07:02')
    await expect(page.getByRole('dialog')).toContainText('不要发送')
    await page.getByRole('button', { name: '知道了' }).click()
    await expect(page.locator('.d-stage')).not.toContainText(/去更新口令|再试一次/)
  })

  test('first scheduled run is not a retry', async ({ page }) => {
    const run = '2026-11-11T07:20:00+08:00'
    await mockUserAppApi(page, { role: 'user',
      signStatus: [{ ...failed, state: 'pending', run_at: run }],
      diagnostics: [{ ...detail, state: 'pending', run_at: run, attempts: 0, next_retry_at: run, suggestion: 'wait' }],
    })
    await page.goto('/app')
    await expect(page.locator('.d-status-pill')).toHaveText('待执行')
    await expect(page.locator('.d-stage')).not.toContainText('重试')
  })

  for (const code of ['already_signed', 'sign_running', 'window_closed']) {
    test('conflict switches from retry to result check ' + code, async ({ page }) => {
      const status: typeof USER_SIGN_STATUS = [failed]
      await mockUserAppApi(page, { role: 'user', signStatus: status,
        signError: { status: 409, code, message: 'conflict' },
        diagnostics: [{ ...detail, suggestion: 'retry_now' }],
      })
      await page.goto('/app')
      await page.getByRole('button', { name: '再试一次' }).click()
      await expect(page.getByRole('button', { name: '刷新结果' })).toBeVisible()
      await expect(page.locator('.d-stage')).not.toContainText(/再试一次|还在签到时间内/)
      status[0] = USER_SIGN_STATUS[0]
      await page.getByRole('button', { name: '刷新结果' }).click()
      await expect(page.locator('.d-status-pill')).toHaveText('今日已签到')
    })
  }

  test('a poll picks up credential expiry while today stays open', async ({ page }) => {
    await page.clock.install({ time: new Date('2026-11-11T07:12:00+08:00') })
    const status: typeof USER_SIGN_STATUS = [{ ...failed, state: 'pending' }]
    const api = await mockUserAppApi(page, { role: 'user', signStatus: status })
    await page.goto('/app')
    await expect(page.locator('.d-status-pill')).toHaveText('待执行')
    api.setAccounts([{ ...USER_ACCOUNT, status: 'credential_error' }])
    status[0] = { ...failed, account_status: 'credential_error' }
    await page.clock.fastForward(31_000)
    await expect(page.getByRole('button', { name: '去更新口令' })).toBeVisible()
  })

  test('manual retry handles rejection and acceptance without duplicate submissions', async ({ page }) => {
    const status: typeof USER_SIGN_STATUS = [failed]
    await page.clock.install({ time: new Date('2026-11-11T07:12:00+08:00') })
    const api = await mockUserAppApi(page, { role: 'user', signStatus: status, diagnostics: [{ ...detail, suggestion: 'retry_now' }] })
    await page.setViewportSize({ width: 320, height: 568 })
    await page.route('**/api/accounts/*/sign', route => route.fulfill({ status: 503, json: {} }), { times: 1 })
    await page.goto('/app')
    const retry = page.getByRole('button', { name: '再试一次' })
    await retry.click()
    await expect(page.locator('.d-stage [role=alert]')).toBeInViewport({ ratio: 1 })
    await retry.press('Enter')
    await expect(page.locator('.d-stage')).toContainText('已提交，等待结果')
    await page.clock.fastForward(61_000)
    await expect(retry).toHaveCount(0)
    await expect(page.locator('.d-stage [role=alert]')).toHaveCount(0)
    status[0] = USER_SIGN_STATUS[0]
    await page.getByRole('button', { name: '刷新结果' }).click()
    await expect(page.locator('.d-status-pill')).toHaveText('今日已签到')
    expect(api.calls.filter(call => call.path.endsWith('/sign'))).toHaveLength(1)
  })

  test('an interrupted submission requires reading the result before retry', async ({ page }) => {
    await mockUserAppApi(page, { role: 'user', signStatus: [failed], diagnostics: [{ ...detail, suggestion: 'retry_now' }] })
    await page.route('**/api/accounts/*/sign', route => route.abort(), { times: 1 })
    await page.goto('/app')
    const retry = page.getByRole('button', { name: '再试一次' })
    await retry.click()
    await expect(page.locator('.d-stage')).toContainText('暂时无法确认是否已提交')
    await expect(retry).toHaveCount(0)
    await page.getByRole('button', { name: '刷新结果' }).click()
    await expect(retry).toBeVisible()
  })

  test('waiting for rescheduling cannot be mistaken for an expired password', async ({ page }) => {
    await mockUserAppApi(page, { role: 'user', signStatus: [failed], diagnostics: [{ ...detail, suggestion: 're_arm' }] })
    await page.goto('/app')
    await expect(page.locator('.d-stage')).toContainText('等待系统重新安排')
    await expect(page.locator('.d-stage')).not.toContainText(/口令|再试一次/)
    await page.getByRole('button', { name: '查看今日记录' }).click()
    await expect(page).toHaveURL(/history\?day=2026-11-11$/)
  })

  test('at the closing minute manual retry disappears', async ({ page }) => {
    await mockUserAppApi(page, { role: 'user', signStatus: [failed], diagnostics: [{ ...detail, suggestion: 'retry_now' }] })
    await page.clock.install({ time: new Date('2026-11-11T07:49:51+08:00') })
    await page.goto('/app')
    await expect(page.getByRole('button', { name: '再试一次' })).toBeVisible()
    await page.clock.fastForward(10_000)
    await expect(page.locator('.d-stage')).toContainText('今日签到已截止')
    await expect(page.getByRole('button', { name: '再试一次' })).toHaveCount(0)
  })

  test('admin pause gives a private handoff and never offers self-resume', async ({ page }) => {
    await mockUserAppApi(page, { role: 'user', accounts: [{ ...USER_ACCOUNT, status: 'paused_admin' }], signStatus: [failed] })
    await page.goto('/app')
    const help = page.getByRole('button', { name: '如何联系管理员' })
    await help.click()
    const dialog = page.getByRole('dialog')
    await expect(dialog).toContainText('账号尾号 8000')
    await expect(dialog).toContainText('不要发送')
    await page.keyboard.press('Escape')
    await expect(help).toBeFocused()
    await expect(page.getByRole('button', { name: /恢复自动签到|再试一次/ })).toHaveCount(0)
  })

  test('a new admin hold immediately withdraws self-resume while accounts lag', async ({ page }) => {
    await mockUserAppApi(page, { role: 'user', accounts: [{ ...USER_ACCOUNT, status: 'paused_user' }],
      signStatus: [{ ...failed, account_status: 'paused_admin' }],
    })
    await page.goto('/app')
    await expect(page.getByRole('button', { name: '如何联系管理员' })).toBeVisible()
    await expect(page.getByRole('button', { name: '恢复自动签到' })).toHaveCount(0)
  })

  test('account and day failures can be retried in context', async ({ page }) => {
    await mockUserAppApi(page, { role: 'user' })
    const fail = (route: import('@playwright/test').Route) => route.fulfill({ status: 503, json: {} })
    const accounts = /\/api\/accounts\?/
    await page.route(accounts, fail)
    await page.goto('/app/me')
    const reload = page.getByRole('button', { name: '重新加载' })
    await expect(reload).toBeVisible()
    await page.unroute(accounts, fail)
    await reload.click()
    await expect(page.locator('.un-profile__facts')).toBeVisible()
    const detailUrl = '**/api/me/sign-calendar/*'
    await page.route(detailUrl, fail)
    await page.goto('/app/history?day=2026-11-10')
    const day = page.locator('.vn-day')
    await expect(day).toContainText('当天明细读取失败')
    await page.unroute(detailUrl, fail)
    await day.getByRole('button', { name: '重试' }).click()
    await expect(day.locator('.vn-day__list')).toBeVisible()
    await expect(page).toHaveURL(/history\?day=2026-11-10$/)
  })

  test('self-resume keeps the receipt through failure and successful retry', async ({ page }) => {
    await mockUserAppApi(page, { role: 'user', accounts: [{ ...USER_ACCOUNT, status: 'paused_user' }] })
    await page.route('**/api/accounts/*/pause', route => route.fulfill({ status: 503, json: {} }), { times: 1 })
    await page.goto('/app')
    const resume = page.getByRole('button', { name: '恢复自动签到' })
    await resume.click()
    await expect(page.locator('.d-stage [role=alert]')).toBeVisible()
    await expect(page.locator('.d-hero__time')).toHaveText('07:02')
    await resume.click()
    await expect(page.locator('.d-status-pill')).toHaveText('今日已签到')
    await expect(page.locator('.d-stage [role=alert]')).toHaveCount(0)
    await page.reload()
    await expect(page.locator('.d-status-pill')).toHaveText('今日已签到')
  })
})

test.describe('settings flows', () => {
  test.beforeEach(async ({ page }) => {
    await page.setViewportSize({ width: 390, height: 844 })
  })

  test('time separates the saved choice from the estimate and persists after retry', async ({ page }) => {
    await mockUserAppApi(page, { role: 'user', timePref: { ...USER_TIME_PREF, estimated: '06:53' } })
    await page.goto('/app/me/time')
    await page.getByRole('option', { name: '07:10' }).click()
    await expect(page.locator('.un-time__readout')).toContainText('06:45')
    await expect(page.locator('.un-time__readout')).not.toContainText('当前生效')
    const save = page.getByRole('button', { name: '保存时间偏好' })
    await page.route('**/api/me/time-pref', route => route.fulfill({ status: 503, json: {} }), { times: 1 })
    await save.click()
    await expect(page.locator('.un-time__actions [role=alert]')).toBeVisible()
    await expect(page.locator('.un-time__value')).toHaveText('07:10')
    await save.click()
    await expect(page.locator('.un-time__saved')).toContainText('07:10')
    await page.reload()
    await expect(page.locator('.un-time__value')).toHaveText('07:10')
    await page.getByRole('button', { name: '恢复自动分配' }).click()
    await expect(page.getByRole('dialog')).toContainText('07:10')
    await page.getByRole('dialog').getByRole('button', { name: '恢复自动分配' }).click()
    await expect(page.locator('.un-time__value')).toHaveText('自动分配')
    await page.reload()
    await expect(page.locator('.un-time__value')).toHaveText('自动分配')
  })

  test('time keyboard boundaries, undo and exit protect the draft', async ({ page }) => {
    await mockUserAppApi(page)
    await page.goto('/app/me/time')
    const selected = page.getByRole('option', { name: '06:45' })
    await selected.press('End')
    await expect(page.getByRole('option').last()).toBeFocused()
    await page.keyboard.press('Home')
    await expect(page.getByRole('option').first()).toBeFocused()
    await page.keyboard.press('Enter')
    await page.getByRole('link', { name: '返回我的' }).click()
    const modal = page.getByRole('dialog')
    await expect(modal).toContainText('06:30')
    await modal.getByRole('button', { name: '继续编辑' }).click()
    await page.getByRole('button', { name: '放弃修改' }).click()
    await expect(selected).toHaveAttribute('aria-selected', 'true')
    await selected.press('ArrowRight')
    await page.keyboard.press('Enter')
    await page.getByRole('link', { name: '返回我的' }).click()
    await modal.getByRole('button', { name: '放弃修改' }).click()
    await expect(page).toHaveURL(/\/app\/me$/)
  })

  test('a disabled slot explains why and the keyboard skips it', async ({ page }) => {
    await mockUserAppApi(page, { role: 'user', timePref: { ...USER_TIME_PREF, slots: USER_TIME_PREF.slots!.map(slot =>
      slot.offset_min === 20 ? { ...slot, disabled: true, reason: '已满', pct: 100 } : slot) } })
    await page.goto('/app/me/time')
    await expect(page.getByRole('option', { name: /06:50/ })).toContainText('已满')
    await page.getByRole('option', { name: '06:45' }).press('ArrowRight')
    await expect(page.getByRole('option', { name: '06:55' })).toBeFocused()
  })

  test('time actions stay reachable on a short phone and a read-only view has no writes', async ({ page }) => {
    await page.setViewportSize({ width: 320, height: 568 })
    await mockUserAppApi(page)
    await page.goto('/app/me/time')
    await page.getByRole('option', { name: '07:10' }).click()
    const save = page.getByRole('button', { name: '保存时间偏好' })
    await expect(save).toBeInViewport({ ratio: 1 })
    const box = await save.boundingBox()
    const dock = await page.locator('.sl-capsule').boundingBox()
    expect(box!.y + box!.height).toBeLessThanOrEqual(dock!.y)
    await page.getByRole('button', { name: '放弃修改' }).click()
    await expect(page.getByRole('option', { name: '06:45' })).toBeFocused()
    await page.route('**/api/me/time-pref', route => route.fulfill({ json: { ...USER_TIME_PREF, allowed: false,
      slots: USER_TIME_PREF.slots!.map(slot => ({ ...slot, disabled: true, reason: 'time preference is disabled' })),
    } }))
    await page.reload()
    await expect(page.getByRole('option').first()).toBeDisabled()
    await expect(page.getByRole('button', { name: '恢复自动分配' })).toHaveCount(0)
    await expect(page.locator('.un-time')).not.toContainText(/time preference is disabled|回车选择|选择时间/)
  })

  test('leaving during a time update waits for acceptance instead of offering discard', async ({ page }) => {
    await mockUserAppApi(page)
    await page.goto('/app/me/time')
    await page.getByRole('option', { name: '07:10' }).click()
    let release!: () => void
    const wait = new Promise<void>(resolve => { release = resolve })
    await page.route('**/api/me/time-pref', async route => { await wait; await route.fallback() }, { times: 1 })
    await page.getByRole('button', { name: '保存时间偏好' }).click()
    await page.getByRole('link', { name: '返回我的' }).click()
    try {
      await expect(page.getByRole('dialog')).toContainText('正在保存')
      await expect(page.getByRole('dialog')).not.toContainText('放弃修改')
    } finally {
      release()
    }
    await expect(page).toHaveURL(/\/app\/me$/)
    await page.goto('/app/me/time')
    await expect(page.locator('.un-time__value')).toHaveText('07:10')
  })

  test('account checks, remark and pause round trip retain context', async ({ page }) => {
    const api = await mockUserAppApi(page, { role: 'user' })
    await page.goto('/app/me/account')
    const dialog = page.getByRole('dialog')
    await page.locator('.un-row', { hasText: '备注名' }).click()
    await page.locator('#uapp-edit-name').fill('新备注')
    await dialog.getByRole('button', { name: '保存' }).click()
    await expect(page.locator('.un-account-hero__name')).toHaveText('新备注')
    await page.reload()
    await expect(page.locator('.un-account-hero__name')).toHaveText('新备注')
    await page.getByRole('button', { name: /^验证凭据/ }).click()
    await expect(dialog).toContainText('凭据有效')
    await page.keyboard.press('Escape')
    await page.route('**/api/accounts/*/person-name', route => route.fulfill({ json: { person_name: '合成同学' } }))
    await page.getByRole('button', { name: /^查看平台姓名/ }).click()
    await expect(dialog).toContainText('合成同学')
    await page.keyboard.press('Escape')
    await expect(page.getByText('合成同学')).toHaveCount(0)
    // 通用账号夹具按管理员处理暂停，这里模拟用户自己的暂停状态。
    await page.route('**/api/accounts/*/pause', route => {
      const paused = route.request().postDataJSON().paused
      const row = { ...USER_ACCOUNT, name: '新备注', status: paused ? 'paused_user' as const : 'active' as const }
      api.setAccounts([row])
      return route.fulfill({ json: row })
    })
    for (const label of ['暂停签到', '恢复签到']) {
      await page.locator('.un-state-toggle').click()
      await expect(dialog).toContainText('新备注')
      await dialog.getByRole('button', { name: label }).click()
      await expect(dialog).toBeHidden()
      await page.reload()
      await expect(page.locator('.un-state-toggle')).toContainText(label === '暂停签到' ? '恢复签到' : '暂停签到')
    }
  })

  test('invalid phone and missing current password focus their own fields in the sheet', async ({ page }) => {
    await page.setViewportSize({ width: 320, height: 568 })
    await mockUserAppApi(page)
    await page.goto('/app/me/account')
    await page.locator('#un-account-credentials').click()
    const sheet = page.getByRole('dialog')
    const phone = page.locator('#uapp-edit-phone')
    await phone.fill('123')
    await sheet.getByRole('button', { name: '保存' }).click()
    await expect(phone).toBeFocused()
    await expect(phone).toHaveAccessibleDescription('手机号应为 11 位数字。')
    await phone.clear()
    await page.locator('#uapp-edit-password').fill('new-platform-pass')
    await sheet.getByRole('button', { name: '保存' }).click()
    await expect(page.locator('#uapp-edit-current')).toBeFocused()
    await expect(sheet.getByRole('alert')).toBeInViewport()
    await expect(sheet.getByRole('button', { name: '保存' })).toBeInViewport()
  })

  test('password input keeps the confirmation still and accepts an unfinished prefix', async ({ page }) => {
    await mockUserAppApi(page)
    await page.goto('/app/me/password')
    const confirm = page.locator('#un-pw-confirm')
    const start = await confirm.boundingBox()
    await page.locator('#un-pw-next').fill('NewStrong1!')
    expect((await confirm.boundingBox())!.y).toBeCloseTo(start!.y, 0)
    await confirm.fill('New')
    await expect(confirm).not.toHaveAttribute('aria-invalid', 'true')
    await confirm.blur()
    await expect(confirm).toHaveAttribute('aria-invalid', 'true')
    await confirm.fill('NewStrong1!')
    await expect(page.getByText('两次输入一致')).toBeVisible()
  })

  test('wrong site password returns focus to the field and allows correction', async ({ page }) => {
    await mockUserAppApi(page)
    await page.goto('/app/me/password')
    await page.route('**/api/auth/change-password', route => route.fulfill({ status: 401, json: {} }), { times: 1 })
    const current = page.locator('#un-pw-current')
    await current.fill('not-a-real-password')
    await page.locator('#un-pw-next').fill('NewStrong1!')
    await page.locator('#un-pw-confirm').fill('NewStrong1!')
    const save = page.getByRole('button', { name: '保存新密码' })
    await save.click()
    await expect(current).toBeFocused()
    await expect(current).toHaveAccessibleDescription('当前密码不正确')
    await current.fill('OldPass123!')
    await save.click()
    await expect(page).toHaveURL(/\/app\/me$/)
  })

  test('reset by email stays in the confirmation on logout failure', async ({ page }) => {
    await mockUserAppApi(page)
    await page.goto('/app/me/password')
    await page.route('**/api/auth/logout', route => route.fulfill({ status: 503, json: {} }), { times: 1 })
    const forgot = page.getByRole('button', { name: /忘记当前密码/ })
    await forgot.click()
    const dialog = page.getByRole('dialog')
    await dialog.getByRole('button', { name: '退出并去重置' }).click()
    await expect(dialog.getByRole('alert')).toBeVisible()
    await page.keyboard.press('Escape')
    await expect(forgot).toBeFocused()
    await forgot.click()
    await expect(dialog.getByRole('alert')).toHaveCount(0)
    await dialog.getByRole('button', { name: '退出并去重置' }).click()
    await expect(page).toHaveURL(/\/forgot-password$/)
    await expect(page.locator('#forgot-email')).toBeVisible()
  })

  test('delete names the signing account and clears sensitive input after dismissal', async ({ page }) => {
    await mockUserAppApi(page)
    await page.goto('/app/me/account')
    const remove = page.locator('.un-row--danger')
    await remove.click()
    const dialog = page.getByRole('dialog')
    await expect(dialog).toContainText('东区宿舍')
    await expect(dialog).toContainText('8000')
    await expect(dialog).toContainText('本站登录账号')
    await expect(dialog).toContainText('7 天')
    const field = page.locator('#uapp-reauth-password')
    await field.fill('not-a-real-password')
    await page.route('**/api/me/accounts/*/delete', route => route.fulfill({ status: 403, json: {} }), { times: 1 })
    await dialog.getByRole('button', { name: '删除签到账号' }).click()
    await expect(dialog.getByRole('alert')).toBeVisible()
    await expect(field).toBeFocused()
    await field.fill('OldPass123!')
    await expect(dialog.getByRole('alert')).toHaveCount(0)
    await page.keyboard.press('Escape')
    await expect(remove).toBeFocused()
    await remove.click()
    await expect(field).toHaveValue('')
    await expect(field).toHaveAttribute('type', 'password')
  })

  test('device refresh shows the masked code and explains the write before confirmation', async ({ page }) => {
    await mockUserAppApi(page)
    await page.goto('/app/me/account')
    await page.getByRole('button', { name: /^刷新设备/ }).click()
    const dialog = page.getByRole('dialog')
    await expect(dialog).toContainText('会写回签到账号')
    await page.locator('#uapp-reauth-password').fill(SESSION_PASSWORD)
    await dialog.getByRole('button', { name: '刷新设备' }).click()
    await expect(dialog).toBeHidden()
    await expect(page.getByText(DEVICE_READ.device_code_masked, { exact: true })).toBeVisible()
  })

  test('deleted account can be reread, handles restore conflict and reopens with a clean field', async ({ page }) => {
    const api = await mockUserAppApi(page, { role: 'user' })
    await page.route('**/api/me/accounts/*/delete', route => {
      api.setAccounts([{ ...USER_ACCOUNT, deleted_at: '2026-11-10T00:00:00Z' }])
      return route.fulfill({ status: 204 })
    })
    await page.goto('/app/me/account')
    await page.locator('.un-row--danger').click()
    const dialog = page.getByRole('dialog')
    const password = page.locator('#uapp-reauth-password')
    await password.fill(SESSION_PASSWORD)
    await dialog.getByRole('button', { name: '删除签到账号' }).click()
    await expect(page).toHaveURL(/\/app$/)
    await page.goto('/app/me/account')
    const restore = page.locator('.un-restore-row')
    await restore.click()
    await expect(dialog).toContainText('7 天')
    await page.route('**/api/me/accounts/*/restore', route => route.fulfill({ status: 409, json: {} }), { times: 1 })
    await password.fill(SESSION_PASSWORD)
    await dialog.getByRole('button', { name: '恢复签到账号' }).click()
    await expect(dialog.getByRole('alert')).toContainText('恢复期')
    await page.keyboard.press('Escape')
    await page.reload()
    await restore.click()
    await expect(password).toHaveValue('')
    await page.route('**/api/me/accounts/*/restore', route => {
      api.setAccounts([USER_ACCOUNT])
      return route.fulfill({ json: USER_ACCOUNT })
    })
    await password.fill(SESSION_PASSWORD)
    await dialog.getByRole('button', { name: '恢复签到账号' }).click()
    await expect(page.locator('.un-state-toggle')).toBeVisible()
    await page.reload()
    await expect(page.locator('.un-state-toggle')).toContainText('暂停签到')
    await expect(restore).toHaveCount(0)
  })

  test('photo removal shows its target, keeps failed confirmation and rereads the list', async ({ page }) => {
    await mockUserAppApi(page, { role: 'user', photos: createPhotoFixture() })
    await page.goto('/app/me/account')
    const tiles = page.locator('.un-photos__tile')
    await tiles.first().getByRole('button').click()
    const dialog = page.getByRole('dialog')
    await expect(dialog.locator('img')).toHaveAttribute('src', /photo-alpha/)
    await page.route('**/api/me/photos/photo-alpha', route => route.fulfill({ status: 503, json: {} }), { times: 1 })
    const remove = dialog.getByRole('button', { name: '删除照片' })
    await remove.click()
    await expect(dialog.getByRole('alert')).toBeVisible()
    await remove.click()
    await expect(dialog).toBeHidden()
    await expect(tiles).toHaveCount(1)
    await page.reload()
    await expect(tiles).toHaveCount(1)
  })
})

test.describe('user shell continuity', () => {
  test('cancelling a tab switch keeps the correct section and draft on both navs', async ({ page }) => {
    await page.setViewportSize({ width: 390, height: 844 })
    await mockUserAppApi(page)
    await page.goto('/app/me/time')
    const slot = page.getByRole('option', { name: '07:10' })
    await slot.click()
    const dock = page.locator('.sl-capsule')
    await dock.locator('a', { hasText: '记录' }).click()
    await page.getByRole('dialog').getByRole('button', { name: '继续编辑' }).click()
    await expect(slot).toHaveAttribute('aria-selected', 'true')
    await expect(dock.locator('a[aria-current="page"]')).toHaveText(/我的/)
    await expect(dock).toHaveCSS('--sl-nav-index', '2')
    await page.setViewportSize({ width: 820, height: 1024 })
    const nav = page.locator('.uapp-top-nav')
    await expect(nav.locator('[aria-current="page"]')).toHaveText('我的')
    await nav.getByText('记录').click()
    await page.getByRole('dialog').getByRole('button', { name: '放弃修改' }).click()
    await expect(nav.locator('[aria-current="page"]')).toHaveText('记录')
    await expect(page.locator('.uapp-brand')).not.toHaveAttribute('aria-current', 'page')
  })

  test('tablet security rows retain readable label widths across layout breakpoints', async ({ page }) => {
    await mockUserAppApi(page)
    await page.goto('/app/me')
    const label = page.locator('.vn-me__side .vn-row__label').first()
    await expect(label).toHaveText('登录密码')
    for (const width of [768, 820, 959, 960, 1000, 1024, 1025, 1440]) {
      await page.setViewportSize({ width, height: 820 })
      const panel = page.locator('.vn-me__side .vn-panel').first()
      expect((await panel.boundingBox())!.width, 'panel at ' + width).toBeGreaterThanOrEqual(300)
      expect((await label.boundingBox())!.height, 'label at ' + width).toBeLessThan(32)
    }
  })

  test('tablet places monthly history next to detail and keeps all time slots usable', async ({ page }) => {
    await page.setViewportSize({ width: 768, height: 1024 })
    await mockUserAppApi(page)
    await page.goto('/app/history')
    const detail = page.locator('.un-day-card')
    const list = page.locator('.vn-month')
    await expect(list).toBeVisible()
    expect((await list.boundingBox())!.y).toBeCloseTo((await detail.boundingBox())!.y, 0)
    await page.goto('/app/me/time')
    const slots = page.getByRole('option')
    await expect(slots).toHaveCount(16)
    expect((await slots.first().boundingBox())!.y).toBe((await slots.nth(7).boundingBox())!.y)
    await slots.first().press('ArrowDown')
    await expect(slots.nth(8)).toBeFocused()
  })

  test('page changes animate only the content, with no replay on reduced motion', async ({ page }) => {
    await mockUserAppApi(page)
    await page.emulateMedia({ reducedMotion: 'no-preference' })
    await page.setViewportSize({ width: 390, height: 844 })
    await page.goto('/app')
    await expect(page.locator('.d-hero__time')).toBeVisible()
    // 观察浏览器真正创建的动画，兼容生产构建中的秒数简写。
    await page.evaluate(() => {
      const shell = document.querySelector<HTMLElement>('.un-root')!
      const seen = new Set<Animation>()
      const track = () => {
        for (const animation of document.getAnimations()) {
          if (animation.id !== 'un-route' || seen.has(animation)) continue
          seen.add(animation)
          const effect = animation.effect as KeyframeEffect
          shell.dataset.transitions = String(seen.size)
          shell.dataset.duration = String(effect.getTiming().duration)
          shell.dataset.contentOnly = String(effect.target === document.querySelector('#uapp-main > .un-container'))
        }
        requestAnimationFrame(track)
      }
      track()
    })
    const shell = page.locator('.un-root')
    const dock = page.locator('.sl-capsule')
    await dock.locator('a', { hasText: '记录' }).press('Enter')
    await expect(shell).toHaveAttribute('data-duration', '220')
    await expect(shell).toHaveAttribute('data-content-only', 'true')
    await expect(page.locator('#uapp-main')).toBeFocused()
    await page.emulateMedia({ reducedMotion: 'reduce' })
    await dock.locator('a', { hasText: '我的' }).click()
    await expect(page.locator('.vn-me__account-name')).toBeVisible()
    await page.evaluate(() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve))))
    await expect(shell).toHaveAttribute('data-transitions', '1')
  })

  test('reselecting the current tab returns to the top without dropping the selected date', async ({ page }) => {
    await mockUserAppApi(page)
    await page.setViewportSize({ width: 390, height: 720 })
    await page.emulateMedia({ reducedMotion: 'reduce' })
    await page.goto('/app/history?day=2026-11-10')
    await expect(page.locator('.vn-day__title')).toContainText('11月10日')
    await expect.poll(() => page.evaluate(() => scrollY)).toBeGreaterThan(100)
    await page.locator('.sl-capsule a[aria-current="page"]').click()
    await expect.poll(() => page.evaluate(() => scrollY)).toBe(0)
    await expect(page).toHaveURL(/history\?day=2026-11-10$/)
    await expect(page.locator('.vn-day__title')).toContainText('11月10日')
  })
})

test.describe('mobile journey continuity', () => {
  test.beforeEach(async ({ page }) => {
    await page.setViewportSize({ width: 390, height: 844 })
  })

  test('registration to approval survives accidental navigation and a lost creation response', async ({ page }) => {
    const api = await mockUserAppApi(page, { role: null, accounts: [], signStatus: [], diagnostics: [] })
    await page.goto('/register')
    await page.locator('#register-email').fill('new@example.com')
    await page.locator('#register-password').fill('Correct-horse-9!')
    await page.locator('#register-confirm').fill('Correct-horse-9!')
    await page.locator('.app-register-agree .box').click()
    await page.getByRole('button', { name: '创建账号' }).click()
    await page.getByRole('button', { name: '绑定校园账号' }).click()
    await page.getByLabel('易班手机号').fill('13800138000')
    await page.locator('#uapp-new-password').fill('platform-pass')
    await page.getByRole('button', { name: '识别我的账号' }).click()
    await page.locator('#uapp-new-name').fill('东区宿舍')
    await page.locator('.sl-capsule a[href="/app/history"]').click()
    const dialog = page.getByRole('dialog', { name: '离开账号绑定？' })
    await expect(dialog).toBeVisible()
    await dialog.getByRole('button', { name: '继续填写' }).click()
    await expect(page.locator('#uapp-new-name')).toHaveValue('东区宿舍')
    await page.getByRole('button', { name: '继续', exact: true }).click()
    let creates = 0
    await page.route('**/api/accounts', route => {
      if (route.request().method() !== 'POST') return route.fallback()
      creates++
      api.setAccounts([{ ...USER_ACCOUNT, status: 'pending' }])
      return route.abort('connectionreset')
    })
    await page.getByRole('button', { name: '跳过照片，直接提交' }).click()
    await expect(page.getByRole('button', { name: /直接提交/ })).toHaveCount(0)
    await page.getByRole('button', { name: '核对提交结果' }).click()
    await page.getByRole('link', { name: '查看现有账号' }).click()
    await expect(page.getByRole('heading', { name: '等待审核结果' })).toBeVisible()
    expect(creates).toBe(1)
    api.setAccounts([USER_ACCOUNT])
    await page.getByRole('button', { name: '刷新进度' }).click()
    await expect(page.locator('.un-account-hero__side')).toContainText('运行中')
  })

  test('empty month never reports a zero rate or fake records and offers a binding shortcut', async ({ page }) => {
    const calendarDays = Object.fromEntries(Array.from({ length: 11 }, (_, i) => ['2026-11-' + String(i + 1).padStart(2, '0'), {}]))
    await mockUserAppApi(page, { role: 'user', accounts: [], calendarDays })
    await page.goto('/app/history')
    await expect(page.locator('.vn-cal__summary')).toContainText('本月暂无记录')
    await expect(page.locator('.vn-month__row')).toHaveCount(0)
    await page.getByRole('link', { name: '绑定校园账号' }).click()
    await expect(page.locator('#uapp-new-phone')).toBeVisible()
    await page.locator('.sl-capsule a[href="/app/history"]').click()
    await expect(page.locator('.vn-cal__summary')).toContainText('本月暂无记录')
  })

  test('offline preferences stay readable and reconnect does not send a delayed write', async ({ page, context }) => {
    await mockUserAppApi(page)
    const writes: string[] = []
    await page.route('**/api/me/mail-notify', route => {
      if (route.request().method() === 'PUT') writes.push('mail')
      return route.fallback()
    })
    await page.goto('/app/me')
    const toggle = page.getByRole('switch', { name: '失败邮件' })
    await expect(toggle).toBeChecked()
    await context.setOffline(true)
    await expect(page.getByText('网络已断开', { exact: true })).toBeVisible()
    await expect(toggle).toBeDisabled()
    await expect(page.getByLabel('照片保留期')).toBeDisabled()
    await context.setOffline(false)
    await expect(toggle).toBeEnabled()
    await expect(toggle).toBeChecked()
    expect(writes).toHaveLength(0)
    await toggle.click()
    await expect(toggle).not.toBeChecked()
    await page.reload()
    await expect(toggle).not.toBeChecked()
    expect(writes).toHaveLength(1)
  })

  test('slow first read shows useful progress without claiming a result or an empty account', async ({ page }) => {
    await mockUserAppApi(page)
    let release!: () => void
    const wait = new Promise<void>(resolve => { release = resolve })
    await page.route('**/api/accounts?**', async route => { await wait; await route.fallback() })
    await page.goto('/app')
    try {
      await expect(page.getByText('正在读取今天的签到信息')).toBeVisible()
      await expect(page.getByText(/比平时久/)).toBeVisible()
      await expect(page.getByRole('button', { name: '绑定校园账号' })).toHaveCount(0)
      await expect(page.locator('.d-status-pill')).toHaveCount(0)
    } finally {
      release()
    }
    await expect(page.locator('.d-hero__time')).toHaveText('07:02')
  })

  test('a new receipt replaces a recently viewed failure in history and its month', async ({ page }) => {
    await page.clock.setFixedTime(new Date('2026-11-11T07:12:00+08:00'))
    const signStatus: typeof USER_SIGN_STATUS = [{ ...USER_SIGN_STATUS[0], state: 'failed' }]
    const calendarDays = { '2026-11-11': { failed: 1, success: 0 } }
    await mockUserAppApi(page, {
      role: 'user', signStatus, calendarDays, diagnostics: [{ ...USER_DIAGNOSTICS[0], state: 'failed', result: '', suggestion: 'retry_now' }],
    })
    await page.goto('/app/history')
    await expect(page.locator('.un-day-list .un-chip')).toHaveText('失败')
    await page.locator('.sl-capsule a[href="/app"]').click()
    await page.getByRole('button', { name: '再试一次' }).click()
    await expect(page.locator('.d-stage')).toContainText('已提交，等待结果')
    signStatus[0] = USER_SIGN_STATUS[0]
    calendarDays['2026-11-11'] = { failed: 0, success: 1 }
    await page.getByRole('button', { name: '刷新结果' }).click()
    await page.getByRole('button', { name: '查看回执' }).click()
    await expect(page.locator('.un-day-list .un-chip')).toHaveText('成功')
    await expect(page.locator('.vn-month__row.is-selected')).toContainText('已签')
  })

  test('unknown submission checks again after failed read and only retries after confirmed absence', async ({ page }) => {
    await mockUserAppApi(page, { role: 'user', accounts: [] })
    await page.goto('/app/me/account/new')
    await page.getByLabel('易班手机号').fill('13800138000')
    await page.locator('#uapp-new-password').fill('platform-pass')
    await page.getByRole('button', { name: '识别我的账号' }).click()
    await page.getByRole('button', { name: '继续' }).click()
    let attempts = 0
    await page.route('**/api/accounts', route => {
      if (route.request().method() === 'POST' && ++attempts === 1) return route.abort()
      return route.fallback()
    })
    const submit = page.getByRole('button', { name: '跳过照片，直接提交' })
    await submit.click()
    await page.route('**/api/accounts?**', route => route.abort(), { times: 2 })
    const check = page.getByRole('button', { name: '核对提交结果' })
    await check.click()
    await expect(page.getByRole('alert')).toContainText('还没能核对结果')
    await expect(submit).toHaveCount(0)
    await check.click()
    await expect(page.getByRole('status')).toContainText('资料已保留')
    expect(attempts).toBe(1)
    await submit.click()
    await expect(page.getByRole('heading', { name: '已提交审核' })).toBeVisible()
    expect(attempts).toBe(2)
  })

  test('slow registration cannot switch tabs or resubmit and a lost response offers login', async ({ page }) => {
    await mockUserAppApi(page, { role: null })
    let release!: () => void
    const wait = new Promise<void>(resolve => { release = resolve })
    let attempts = 0
    await page.route('**/api/auth/register', async route => {
      attempts++
      await wait
      await route.abort('connectionreset')
    })
    await page.goto('/register')
    await page.locator('#register-email').fill('new@example.com')
    await page.locator('#register-password').fill('Correct-horse-9!')
    await page.locator('#register-confirm').fill('Correct-horse-9!')
    await page.locator('.app-register-agree .box').click()
    await page.getByRole('button', { name: '创建账号' }).click()
    try {
      await expect(page.getByRole('tab', { name: '登录' })).toBeDisabled()
      await expect(page.locator('#register-email')).not.toBeEditable()
      await expect(page.getByRole('button', { name: '创建中…' })).toBeDisabled()
    } finally {
      release()
    }
    await page.getByRole('button', { name: '去登录确认' }).click()
    await expect(page.locator('#login-password')).toHaveValue('')
    await expect(page.locator('#login-email')).toBeVisible()
    expect(attempts).toBe(1)
  })

  for (const target of ['time', 'binding']) {
    test('expired session takes precedence over an unsaved ' + target + ' draft', async ({ page }) => {
      await mockUserAppApi(page, { role: 'user', accounts: target === 'binding' ? [] : [USER_ACCOUNT] })
      if (target === 'time') {
        await page.goto('/app/me/time')
        await page.getByRole('option', { name: '07:10' }).click()
        await page.route('**/api/me/time-pref', route => route.fulfill({ status: 401, json: {} }))
        await page.getByRole('button', { name: '保存时间偏好' }).click()
      } else {
        await page.goto('/app/me/account/new')
        await page.locator('#uapp-new-phone').fill('13800138000')
        await page.locator('#uapp-new-password').fill('platform-pass')
        await page.getByRole('button', { name: '识别我的账号' }).click()
        await page.getByRole('button', { name: '继续' }).click()
        await page.route('**/api/accounts', route => route.fulfill({ status: 401, json: {} }))
        await page.getByRole('button', { name: '跳过照片，直接提交' }).click()
      }
      await expect(page.getByText('会话已过期，请重新登录')).toBeVisible()
      await expect(page.getByRole('dialog')).toHaveCount(0)
      await expect(page.locator('#uapp-new-password, .un-time__actions')).toHaveCount(0)
      await expect(page.locator('#login-password')).toHaveValue('')
    })
  }

  test('slow login locks both alternate links as well as tabs', async ({ page }) => {
    await mockUserAppApi(page, { role: null, loginRole: 'user' })
    let release!: () => void
    const wait = new Promise<void>(resolve => { release = resolve })
    await page.route('**/api/auth/login', async route => { await wait; await route.fallback() })
    await page.goto('/login')
    await page.locator('#login-email').fill('operator@example.com')
    await page.locator('#login-password').fill('not-a-real-password')
    await page.getByRole('button', { name: '登录', exact: true }).click()
    try {
      await expect(page.getByRole('tab', { name: '注册' })).toBeDisabled()
      await expect(page.locator('#auth-panel-login a[href]')).toHaveCount(0)
    } finally {
      release()
    }
    await expect(page).toHaveURL(/\/app$/)
  })

  test('a stale read after reconnect cannot roll back saved time or automatic preferences', async ({ page, context }) => {
    await mockUserAppApi(page)
    await page.goto('/app/me/time')
    await page.getByRole('option', { name: '07:10' }).click()
    for (const time of [true, false]) {
      if (!time) {
        await page.getByRole('link', { name: '返回我的' }).click()
        await expect(page.getByRole('switch')).toBeChecked()
        await expect(page.getByLabel('照片保留期')).toHaveValue('90')
      }
      const endpoints = time ? ['time-pref'] : ['mail-notify', 'photo-retention']
      const reads = new Set<string>()
      const finished = endpoints.map(key => page.waitForResponse(response =>
        response.url().endsWith('/api/me/' + key) && response.request().method() === 'GET',
      ))
      let release!: () => void
      const wait = new Promise<void>(resolve => { release = resolve })
      for (const key of endpoints) {
        await page.route('**/api/me/' + key, async route => {
          if (route.request().method() !== 'GET' || reads.has(key)) return route.fallback()
          reads.add(key)
          await wait
          const json = key === 'time-pref' ? USER_TIME_PREF : key === 'mail-notify' ? { enabled: true } : { days: 90 }
          await route.fulfill({ json })
        })
      }
      await context.setOffline(true)
      await expect(page.locator('.app-offline')).toBeVisible()
      await context.setOffline(false)
      try {
        await expect.poll(() => reads.size).toBe(endpoints.length)
        if (time) {
          await page.getByRole('button', { name: '保存时间偏好' }).click()
          await expect(page.locator('.un-time__saved')).toContainText('07:10')
        } else {
          await page.getByRole('switch').click()
          await page.getByLabel('照片保留期').selectOption('180')
          await expect(page.getByRole('switch')).not.toBeChecked()
          await expect(page.getByLabel('照片保留期')).toHaveValue('180')
        }
      } finally {
        release()
      }
      // 让被延迟的 GET 完成响应，再从页面读回，避免把 PUT 瞬间的乐观显示当作稳定结果。
      await Promise.all(finished)
      await page.evaluate(() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve))))
      if (time) {
        await expect(page.locator('.un-time__saved')).toContainText('07:10')
      } else {
        await expect(page.getByRole('switch')).not.toBeChecked()
        await expect(page.getByLabel('照片保留期')).toHaveValue('180')
      }
    }
  })
})


for (const [hour, state, stale] of [
  ['07', 'failed', false],
  ['20', 'failed', false],
  ['07', 'failed', true],
  ['20', 'skipped', true],
  ['07', 'skipped', false],
] as const) {
  test('unconfirmed submission stays uncertain at ' + hour + ' ' + state + ' stale=' + stale, async ({ page }) => {
    await page.clock.setFixedTime(new Date('2026-11-11T' + hour + ':30:00+08:00'))
    await mockUserAppApi(page, {
      role: 'user',
      signStatus: [{ ...USER_SIGN_STATUS[0], state, stale }],
      diagnostics: [{ ...USER_DIAGNOSTICS[0], state, result: 'submit_unconfirmed',
        next_retry_at: null, suggestion: state === 'skipped' ? 'wait' : hour === '07' ? 'retry_now' : 're_arm' }],
    })
    await page.goto('/app')
    await expect(page.locator('.d-status-pill')).toHaveText('签到结果待核对')
    await expect(page.locator('.d-stage')).toContainText('请先到易班核对')
    await expect(page.getByRole('button', { name: '刷新结果' })).toBeVisible()
    await expect(page.getByRole('button', { name: '再试一次' })).toHaveCount(0)
    await expect(page.locator('body')).not.toContainText('今日未签到')
  })
}
