import { expect, test } from '@playwright/test'

const activity = { id: 'loading-activity', name: '创作沙龙', status: 'OPEN', publicVisible: true, stateVersion: 1 }
const hint = '当前网络连接可能较慢，你可以继续等待或尝试刷新网页'

test('入口加载旋转，十秒显示提示，加载结束移除提示', async ({ page }) => {
  const clockStart = new Date('2026-10-31T00:00:00Z')
  await page.clock.install({ time: clockStart })
  // 入口加载前暂停时钟，避免开发资源编译耗时混入十秒提示的断言。
  await page.clock.pauseAt(new Date(clockStart.getTime() + 1000))
  let release!: () => void
  const waiting = new Promise<void>((resolve) => { release = resolve })
  await page.route((url) => url.pathname.startsWith('/api/'), async (route) => {
    if (new URL(route.request().url()).pathname.startsWith('/api/activities/')) {
      await waiting
      await route.fulfill({ json: activity })
    } else if (route.request().url().includes('/session')) {
      await route.fulfill({ json: { csrfToken: 'test' } })
    } else await route.fulfill({ json: { items: [] } })
  })
  await page.goto('/')
  const spinner = page.locator('.entry-loading-spinner')
  await expect(spinner).toBeVisible()
  await expect(spinner).toHaveCSS('animation-name', /entry-loading-spin/)
  await page.clock.fastForward(9000)
  await expect(page.getByText(hint)).toHaveCount(0)
  await page.clock.fastForward(1001)
  await expect(page.getByText(hint)).toBeVisible()
  release()
  await expect(page.getByRole('heading', { name: activity.name })).toBeVisible()
  await expect(spinner).toHaveCount(0)
  await expect(page.getByText(hint)).toHaveCount(0)
})

test('手机提交后定位状态区域，受理后显示进度', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 })
  await page.emulateMedia({ reducedMotion: 'reduce' })
  let accepted = false
  let release!: () => void
  const waiting = new Promise<void>((resolve) => { release = resolve })
  await page.route((url) => url.pathname.startsWith('/api/'), async (route) => {
    const path = new URL(route.request().url()).pathname
    if (path.startsWith('/api/activities/')) await route.fulfill({ json: activity })
    else if (path === '/api/session') await route.fulfill({ json: { csrfToken: 'test' } })
    else if (path === '/api/captcha/config') await route.fulfill({ json: { enabled: false } })
    else if (path === '/api/styles') await route.fulfill({ json: { items: [{ id: 'ink', name: '水墨', enabled: true, aspectRatio: '1:1' }] } })
    else if (path === '/api/generations' && route.request().method() === 'POST') {
      await waiting
      accepted = true
      await route.fulfill({ status: 202, json: { jobId: 'test-job' } })
    } else if (path === '/api/generations') {
      await route.fulfill({ json: { items: accepted ? [{ id: 'test-job', activityId: activity.id, status: 'QUEUED', active: true, createdAt: new Date().toISOString() }] : [] } })
    } else await route.fulfill({ json: { items: [] } })
  })
  await page.goto('/')
  await page.getByLabel('你的署名').fill('同学')
  await page.getByLabel('想象中的画面').fill('校园秋景')
  await page.getByRole('button', { name: /让想象成画/ }).click()
  const status = page.locator('.generation-status')
  await expect(status.getByRole('heading', { name: '正在递交灵感…' })).toBeInViewport()
  await expect.poll(async () => (await status.boundingBox())?.y).toBeLessThan(80)
  release()
  await expect(status.getByText('请稍候，画笔很快就会来到你面前。')).toBeInViewport()
})
