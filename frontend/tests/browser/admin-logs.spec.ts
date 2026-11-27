import { expect, test, type Page } from '@playwright/test'

function logEntry(id: number, epoch = 'one') {
  return {
    id: `${epoch}-${id}`,
    time: '2026-10-22T10:00:00Z',
    level: id === 7 ? 'ERROR' : id % 5 === 0 ? 'WARN' : 'INFO',
    service: id === 7 ? 'AI' : 'Task',
    operation: id === 7 ? 'Generate' : 'Complete',
    message: `${epoch} 日志 ${id}`,
    attributes: { requestId: `request-${id}`, status: 200, durationMs: 12 },
    ...(id === 7 ? { details: 'HTTP 401\n上游错误码：invalid_api_key\nrequestID: provider-7\nCredential: [REDACTED]\n<script>alert(1)</script>' } : {}),
  }
}

async function openLogs(page: Page) {
  const state = {
    count: 60,
    requests: 0,
    epoch: 'one',
    unavailable: false,
    authenticated: true,
    expired: false,
    fileEnabled: false,
    fileStopped: false,
    fileFail: false,
    fileSaves: [] as { fileEnabled: boolean }[],
  }
  await page.route((url) => url.pathname.startsWith('/api/'), async (route) => {
    const url = new URL(route.request().url())
    if (url.pathname === '/api/admin/session') {
      await route.fulfill({ json: { authenticated: true, csrfToken: 'logs-browser-test' } })
      return
    }
    if (url.pathname === '/api/admin/logs/config') {
      if (route.request().method() === 'PUT') {
        expect(route.request().headers()['x-csrf-token']).toBe('logs-browser-test')
        state.fileSaves.push(route.request().postDataJSON())
        if (state.fileFail) {
          await route.fulfill({ status: 503, json: { code: 'LOG_CONFIG_SAVE_FAILED', message: '日志文件设置保存失败', requestId: 'logs-config-test' } })
          return
        }
        state.fileEnabled = state.fileSaves.at(-1)!.fileEnabled
      }
      await route.fulfill({ json: {
        fileEnabled: state.fileEnabled,
        fileWriting: state.fileEnabled && !state.fileStopped,
        ...(state.fileStopped ? { fileError: '日志文件累计达到 100 MiB，已停止写入。' } : {}),
        maxFileSizeMB: 20, maxFiles: 5,
      } })
      return
    }
    if (url.pathname !== '/api/admin/logs') {
      await route.fulfill({ json: { items: [] } })
      return
    }
    state.requests++
    if (!state.authenticated || state.unavailable) {
      await route.fulfill({
        status: state.authenticated ? 503 : 401,
        json: { code: 'UNAVAILABLE', message: state.authenticated ? '暂时无法读取日志' : '管理会话已过期', requestId: 'logs-test' },
      })
      return
    }
    const after = url.searchParams.get('after') ?? ''
    const restart = Boolean(after && !after.startsWith(`${state.epoch}:`))
    const reset = restart || state.expired
    const start = after && !reset ? Number(after.split(':')[1]) : 0
    const end = Math.min(state.count, start + 25)
    const items = Array.from({ length: end - start }, (_, index) => logEntry(start + index + 1, state.epoch))
    await route.fulfill({ json: {
      items,
      nextCursor: `${state.epoch}:${end}`,
      hasMore: end < state.count,
      reset,
      resetReason: restart ? 'restart' : state.expired ? 'expired' : '',
      capacity: 1000,
    } })
    state.expired = false
  })
  await page.goto('/admin')
  await page.getByText('实时日志', { exact: true }).click()
  await expect(page.locator('.log-entry')).toHaveCount(60)
  return state
}

test('日志增量追赶、自动刷新与自动滚动可独立控制', async ({ page }, testInfo) => {
  const state = await openLogs(page)
  const consoleView = page.getByRole('log', { name: '后端运行日志' })
  expect(state.requests).toBeGreaterThanOrEqual(3)
  await expect.poll(() => consoleView.evaluate((el) => el.scrollHeight - el.clientHeight - el.scrollTop)).toBeLessThan(2)
  await page.getByRole('switch', { name: '自动刷新', exact: true }).click()
  const pausedRequests = state.requests
  state.count++
  await page.waitForTimeout(2300)
  expect(state.requests).toBe(pausedRequests)
  await expect(page.locator('.log-entry')).toHaveCount(60)

  await page.getByRole('switch', { name: '自动滚动', exact: true }).click()
  await consoleView.evaluate((el) => { el.scrollTop = 0 })
  await page.getByRole('button', { name: '立即刷新', exact: true }).click()
  await expect(page.locator('.log-entry')).toHaveCount(61)
  expect(await consoleView.evaluate((el) => el.scrollTop)).toBe(0)
  await page.getByRole('switch', { name: '自动滚动', exact: true }).click()
  await expect.poll(() => consoleView.evaluate((el) => el.scrollHeight - el.clientHeight - el.scrollTop)).toBeLessThan(2)
  state.count++
  await page.getByRole('switch', { name: '自动刷新', exact: true }).click()
  await expect(page.locator('.log-entry')).toHaveCount(62)
  await page.screenshot({ path: testInfo.outputPath('admin-logs-desktop.png'), fullPage: true })
  await page.setViewportSize({ width: 390, height: 844 })
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true)
  await page.screenshot({ path: testInfo.outputPath('admin-logs-mobile.png'), fullPage: true })
})

test('日志断线保留已有内容，服务重启与缓冲过期可恢复，筛选和清空只作用于当前视图', async ({ page }) => {
  const state = await openLogs(page)
  await page.getByRole('switch', { name: '自动刷新', exact: true }).click()
  state.unavailable = true
  await page.getByRole('button', { name: '立即刷新', exact: true }).click()
  await expect(page.getByText(/暂时无法读取日志/)).toBeVisible()
  await expect(page.locator('.log-entry')).toHaveCount(60)
  state.unavailable = false
  state.epoch = 'two'
  state.count = 3
  await page.getByRole('button', { name: '立即刷新', exact: true }).click()
  await expect(page.locator('.log-entry')).toHaveCount(3)
  await expect(page.getByText('服务已重启，正在展示新进程的日志。')).toBeVisible()
  await expect(page.locator('.logs-console')).not.toContainText('one 日志')
  await expect(page.getByText(/暂时无法读取日志/)).toHaveCount(0)
  await page.getByRole('textbox', { name: '搜索日志' }).fill('request-2')
  await expect(page.locator('.log-entry')).toHaveCount(1)
  await page.getByRole('textbox', { name: '搜索日志' }).fill('')
  state.expired = true
  await page.getByRole('button', { name: '立即刷新', exact: true }).click()
  await expect(page.getByText('部分较早日志已超过保留范围，已从现有记录继续。')).toBeVisible()
  await page.getByRole('button', { name: '清空当前视图', exact: true }).click()
  await expect(page.locator('.log-entry')).toHaveCount(0)
  state.count++
  await page.getByRole('button', { name: '立即刷新', exact: true }).click()
  await expect(page.locator('.log-entry')).toHaveCount(1)
  await expect(page.locator('.log-entry')).toContainText('two 日志 4')
})

test('离开日志选项卡和会话过期后停止轮询', async ({ page }) => {
  const state = await openLogs(page)
  await page.getByText('活动', { exact: true }).click()
  const leftRequests = state.requests
  await page.waitForTimeout(2300)
  expect(state.requests).toBe(leftRequests)
  await page.getByText('实时日志', { exact: true }).click()
  await expect(page.locator('.log-entry')).toHaveCount(60)
  state.authenticated = false
  await page.getByRole('button', { name: '立即刷新', exact: true }).click()
  await expect(page.getByRole('button', { name: '登录管理后台', exact: true })).toBeVisible()
  await expect(page.getByRole('log')).toHaveCount(0)
  const expiredRequests = state.requests
  await page.waitForTimeout(2300)
  expect(state.requests).toBe(expiredRequests)
})

test('核心事件使用统一格式，错误详情可展开并按纯文本展示', async ({ page }) => {
  await openLogs(page)
  const entry = page.locator('.log-entry').filter({ hasText: 'one 日志 7' })
  await expect(entry.locator('.log-message')).toHaveText('ERROR: [AI](Generate): one 日志 7 requestId=request-7')
  await expect(entry.locator('strong')).toHaveText('ERROR:')
  await expect(entry.locator('pre')).not.toBeVisible()
  await entry.locator('summary').click()
  await expect(entry.locator('pre')).toContainText('HTTP 401')
  await expect(entry.locator('pre')).toContainText('invalid_api_key')
  await expect(entry.locator('pre')).toContainText('requestID: provider-7')
  await expect(entry.locator('pre')).toContainText('Credential: [REDACTED]')
  await expect(entry.locator('pre')).toContainText('<script>alert(1)</script>')
  await expect(entry.locator('script')).toHaveCount(0)
  await expect(page.locator('.logs-console')).not.toContainText('durationMs=')
  await page.getByRole('textbox', { name: '搜索日志' }).fill('provider-7')
  await expect(page.locator('.log-entry')).toHaveCount(1)
  await page.getByRole('textbox', { name: '搜索日志' }).fill('')
  await page.locator('.logs-filters .n-select').nth(1).click()
  await page.getByText('AI', { exact: true }).click()
  await expect(page.locator('.log-entry')).toHaveCount(1)
})

test('日志文件开关保存真实状态，停写与保存失败均明确提示', async ({ page }) => {
  const state = await openLogs(page)
  await page.getByRole('switch', { name: '自动刷新', exact: true }).click()
  const fileSwitch = page.getByRole('switch', { name: '保存日志文件', exact: true })
  await expect(fileSwitch).not.toBeChecked()
  await fileSwitch.click()
  await expect(page.getByText('文件保存已开启 · 正在写入', { exact: true })).toBeVisible()
  expect(state.fileSaves).toEqual([{ fileEnabled: true }])
  await expect(page.getByText('日志文件保存设置已保存：开启。', { exact: true })).toBeVisible()
  state.fileStopped = true
  await page.getByRole('button', { name: '立即刷新', exact: true }).click()
  await expect(page.getByText('文件保存已开启 · 已停止写入', { exact: true })).toBeVisible()
  await expect(page.getByText('日志文件累计达到 100 MiB，已停止写入。', { exact: true })).toBeVisible()
  state.fileFail = true
  await fileSwitch.click()
  await expect(page.getByRole('alert').filter({ hasText: '日志文件保存设置未保存' })).toContainText('日志文件设置保存失败')
  await expect(fileSwitch).toBeChecked()
  await expect(page.getByText('日志文件保存设置已保存：关闭。', { exact: true })).toHaveCount(0)
  state.fileFail = false
  await fileSwitch.click()
  await expect(page.getByText('文件保存已关闭', { exact: true })).toBeVisible()
  await expect(fileSwitch).not.toBeChecked()
  await expect(page.getByText('日志文件保存设置已保存：关闭。', { exact: true })).toBeVisible()
})
