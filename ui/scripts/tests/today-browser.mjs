// 仅由 TestTodayBrowser 调用。会话从匿名管道读取，不写磁盘或跟踪文件。
import { readFileSync } from 'node:fs'
import { chromium, expect } from '@playwright/test'

const [url, name] = process.argv.slice(2)
const value = readFileSync(0, 'utf8')
const browser = await chromium.launch()
// 只向 Go 返回阶段退出码，避免调试输出泄露临时会话。
let phase = 10
try {
  const context = await browser.newContext({ viewport: { width: 390, height: 844 } })
  await context.addCookies([{ name, value, url, httpOnly: true }])
  const page = await context.newPage()
  const status = page.locator('.d-status-pill')
  phase = 11 // 断网时展示读取失败
  const endpoint = '**/api/me/sign-status'
  await page.route(endpoint, (route) => route.abort())
  await page.goto(url + '/app')
  await expect(status).toHaveText('状态暂不可用', { timeout: 10000 })

  phase = 12 // 重新读取已结算任务
  await page.unroute(endpoint)
  const response = page.waitForResponse(url + '/api/me/sign-status', { timeout: 6000 })
  await page.getByRole('button', { name: '重新读取' }).click({ timeout: 5000 })
  const result = await response
  expect(result.status()).toBe(200)
  const { items } = await result.json()
  expect(items).toHaveLength(1)
  expect(items[0].state).toBe('success')
  phase = 13 // 浏览器显示成功回执
  await expect(status).toHaveText('今日已签到')
  await expect(page.getByRole('button', { name: '查看回执' })).toBeVisible()
  await expect(page.getByRole('button', { name: '再试一次' })).toHaveCount(0)
} catch {
  process.exitCode = phase
} finally {
  await browser.close()
}
