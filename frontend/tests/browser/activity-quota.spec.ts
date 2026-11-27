import { expect, test, type Page } from '@playwright/test'
import type { ActivityQuota } from '../../src/api/types'

const exhaustedNotice = '本场活动生图配额已耗尽且自动回退至本地图库，请联系管理员进行配额补给'
const reservedNotice = '本场活动生图配额已被处理中任务占用，已使用本地图库，请联系管理员或稍后重试'
const activity = { id: 'quota-one', name: '第一场沙龙', description: '校园里的灵感', status: 'OPEN', publicVisible: true, stateVersion: 3 }

test.beforeEach(async ({ page }) => {
  await page.route(/https:\/\/.*(?:cloudflareinsights\.com|cloudflare\.com\/cdn-cgi\/rum)/, (route) => route.abort())
})

function makeQuota(activityId = activity.id, limit: number | null = 100, remaining: number | null = 40): ActivityQuota {
  return { activityId, apiImageQuota: limit, remaining, reserved: 2, available: remaining === null ? null : Math.max(0, remaining - 2), quotaVersion: 4, exhausted: remaining === 0, notice: remaining === 0 ? exhaustedNotice : '' }
}

async function openAdmin(page: Page, initialReadError = false) {
  const activities = [structuredClone(activity), { ...activity, id: 'quota-two', name: '第二场沙龙', status: 'DRAFT' }]
  const state = {
    quotas: { 'quota-one': makeQuota(), 'quota-two': makeQuota('quota-two', 50, 12) } as Record<string, ActivityQuota>,
    reads: [] as string[], writes: [] as Record<string, unknown>[], creates: [] as Record<string, unknown>[], resets: [] as Record<string, unknown>[],
    readError: initialReadError, resetError: false, expired: false, nextReadDelay: 0, resetDelay: 0,
  }
  // 记录实际传入 fetch 的取消信号，验收切换与卸载时确实中止旧请求。
  await page.addInitScript(() => {
    const state = window as unknown as { quotaAborts: string[] }
    state.quotaAborts = []
    const original = window.fetch.bind(window)
    window.fetch = (...args) => {
      const path = String(args[0])
      if (path.includes('/quota')) args[1]?.signal?.addEventListener('abort', () => state.quotaAborts.push(path), { once: true })
      return original(...args)
    }
  })
  await page.route((url) => url.pathname.startsWith('/api/'), async (route) => {
    const url = new URL(route.request().url())
    const method = route.request().method()
    if (url.pathname === '/api/admin/session') {
      await route.fulfill({ json: { authenticated: true, csrfToken: 'quota-browser-test' } })
      return
    }
    const quotaPath = url.pathname.match(/^\/api\/admin\/activities\/([^/]+)\/quota(\/reset)?$/)
    if (quotaPath) {
      const current = state.quotas[quotaPath[1]!]!
      if (quotaPath[2]) {
        state.resets.push(route.request().postDataJSON())
        expect(route.request().headers()['x-csrf-token']).toBe('quota-browser-test')
        if (state.resetDelay) await new Promise((resolve) => setTimeout(resolve, state.resetDelay))
        if (state.resetError) {
          await route.fulfill({ status: 409, json: { code: 'VERSION_CONFLICT', message: '配额已更新', requestId: 'quota-reset' } })
          return
        }
        current.remaining = current.apiImageQuota
        current.available = current.remaining === null ? null : Math.max(0, current.remaining - current.reserved)
        current.quotaVersion++
        current.exhausted = current.remaining === 0
        current.notice = current.exhausted ? exhaustedNotice : ''
        await route.fulfill({ json: current })
      } else {
        state.reads.push(quotaPath[1]!)
        const snapshot = structuredClone(current)
        const delay = state.nextReadDelay
        state.nextReadDelay = 0
        if (delay) await new Promise((resolve) => setTimeout(resolve, delay))
        if (state.expired || state.readError) {
          await route.fulfill({ status: state.expired ? 401 : 503, json: { code: 'QUOTA_UNAVAILABLE', message: state.expired ? '管理会话已过期' : '配额暂时无法读取', requestId: 'quota-read' } })
        } else await route.fulfill({ json: snapshot })
      }
      return
    }
    if (url.pathname === '/api/admin/activities') {
      if (method === 'POST') {
        const body = route.request().postDataJSON()
        state.creates.push(body)
        const created = { ...activity, ...body, id: `created-${state.creates.length}`, status: 'DRAFT', stateVersion: 1 }
        activities.push(created)
        state.quotas[created.id] = makeQuota(created.id, body.apiImageQuota, body.apiImageQuota)
        await route.fulfill({ json: created })
      } else await route.fulfill({ json: { items: activities } })
      return
    }
    const patchPath = url.pathname.match(/^\/api\/admin\/activities\/([^/]+)$/)
    if (patchPath && method === 'PATCH') {
      const body = route.request().postDataJSON()
      state.writes.push(body)
      const current = state.quotas[patchPath[1]!]!
      if ('apiImageQuota' in body) {
        if (body.expectedQuotaVersion !== current.quotaVersion) {
          await route.fulfill({ status: 409, json: { code: 'VERSION_CONFLICT', message: '配额版本已更新', requestId: 'quota-save' } })
          return
        }
        current.apiImageQuota = body.apiImageQuota
        current.remaining = body.apiImageQuota
        current.available = body.apiImageQuota === null ? null : Math.max(0, body.apiImageQuota - current.reserved)
        current.quotaVersion++
      }
      const selected = activities.find((item) => item.id === patchPath[1])!
      Object.assign(selected, { name: body.name ?? selected.name, stateVersion: selected.stateVersion + 1 })
      await route.fulfill({ json: selected })
      return
    }
    await route.fulfill({ json: { items: [] } })
  })
  await page.goto('/admin')
  if (initialReadError) await expect(page.getByRole('alert').filter({ hasText: '配额暂时无法读取' })).toBeVisible()
  else await expect(page.getByRole('status')).toContainText('剩余配额 40 次')
  return state
}

test('新活动支持零配额与默认无限制，已保存配置可在有限和无限之间调整', async ({ page }) => {
  const state = await openAdmin(page)
  await page.getByLabel('活动名称', { exact: true }).fill('零额活动')
  await page.getByLabel('API 生图配额', { exact: true }).fill('0')
  await page.getByRole('button', { name: '创建活动草稿', exact: true }).click()
  await expect.poll(() => state.creates.length).toBe(1)
  expect(state.creates[0]).toMatchObject({ name: '零额活动', apiImageQuota: 0 })
  await expect(page.getByRole('status')).toContainText('配置总额 0 次')
  await page.getByLabel('活动名称', { exact: true }).fill('无限活动')
  await page.getByRole('button', { name: '创建活动草稿', exact: true }).click()
  await expect.poll(() => state.creates.length).toBe(2)
  expect(state.creates[1]?.apiImageQuota).toBeNull()
  await expect(page.getByRole('status')).toContainText('配置总额 不限制')
  await page.getByRole('button', { name: '编辑资料', exact: true }).click()
  await page.getByLabel('API 生图配额', { exact: true }).fill('120')
  await page.getByRole('button', { name: '保存资料', exact: true }).click()
  await expect(page.getByRole('status')).toContainText('配置总额 120 次')
  expect(state.writes[0]).toMatchObject({ apiImageQuota: 120, expectedQuotaVersion: 4 })
  await page.getByRole('button', { name: '编辑资料', exact: true }).click()
  await page.getByLabel('API 生图配额', { exact: true }).fill('')
  await page.getByRole('button', { name: '保存资料', exact: true }).click()
  await expect(page.getByRole('status')).toContainText('配置总额 不限制')
  expect(state.writes[1]).toMatchObject({ apiImageQuota: null, expectedQuotaVersion: 5 })
})

test('轮询更新余额并保留编辑输入，普通资料保存保留余额', async ({ page }, testInfo) => {
  await page.clock.install()
  const state = await openAdmin(page)
  await page.getByRole('button', { name: '编辑资料', exact: true }).click()
  await page.getByLabel('活动名称', { exact: true }).fill('新的活动名称')
  await page.getByLabel('API 生图配额', { exact: true }).fill('200')
  Object.assign(state.quotas[activity.id]!, { remaining: 37, available: 35, apiImageQuota: 150, quotaVersion: 5 })
  await page.clock.fastForward(5100)
  await expect(page.getByRole('status')).toContainText('剩余配额 37 次')
  await expect(page.getByRole('status')).toContainText('配置总额 150 次')
  await expect(page.getByLabel('API 生图配额', { exact: true })).toHaveValue('200')
  await expect(page.getByLabel('活动名称', { exact: true })).toHaveValue('新的活动名称')
  await page.getByLabel('API 生图配额', { exact: true }).fill('100')
  await page.getByRole('button', { name: '保存资料', exact: true }).click()
  await expect.poll(() => state.writes.length).toBe(1)
  expect(state.writes[0]).not.toHaveProperty('apiImageQuota')
  expect(state.writes[0]).not.toHaveProperty('expectedQuotaVersion')
  await expect(page.getByRole('status')).toContainText('剩余配额 37 次')
  await page.screenshot({ path: testInfo.outputPath('activity-quota-desktop.png'), fullPage: true })
  await page.setViewportSize({ width: 390, height: 844 })
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true)
  await page.screenshot({ path: testInfo.outputPath('activity-quota-mobile.png'), fullPage: true })
})

test('重置使用实时版本并保留未保存输入，冲突可恢复且操作期间锁定保存', async ({ page }) => {
  const state = await openAdmin(page)
  await page.getByRole('button', { name: '编辑资料', exact: true }).click()
  await page.getByLabel('API 生图配额', { exact: true }).fill('200')
  state.nextReadDelay = 800
  await page.getByRole('button', { name: '刷新配额', exact: true }).click()
  await expect.poll(() => state.reads.length).toBe(2)
  state.resetError = true
  await page.getByRole('button', { name: '重置生图配额', exact: true }).click()
  await page.getByRole('button', { name: '确认', exact: true }).click()
  await expect(page.getByRole('alert').filter({ hasText: '服务编号 quota-reset' })).toBeVisible()
  await expect(page.getByLabel('API 生图配额', { exact: true })).toHaveValue('200')
  state.resetError = false
  state.resetDelay = 400
  await page.getByRole('button', { name: '重置生图配额', exact: true }).click()
  await page.getByRole('button', { name: '确认', exact: true }).click()
  await expect(page.getByRole('button', { name: '保存资料', exact: true })).toBeDisabled()
  await expect(page.getByRole('status')).toContainText('剩余配额 100 次')
  await page.waitForTimeout(900)
  await expect(page.getByRole('status')).toContainText('剩余配额 100 次')
  expect(await page.evaluate(() => (window as unknown as { quotaAborts: string[] }).quotaAborts)).toContain('/api/admin/activities/quota-one/quota')
  expect(state.resets).toEqual([{ expectedVersion: 4 }, { expectedVersion: 4 }])
  await expect(page.getByLabel('API 生图配额', { exact: true })).toHaveValue('200')
  await page.getByRole('button', { name: '保存资料', exact: true }).click()
  await expect.poll(() => state.writes.length).toBe(1)
  expect(state.writes[0]).toMatchObject({ apiImageQuota: 200, expectedQuotaVersion: 5 })
})

test('首次配额读取失败仍可保存资料，恢复后配置版本冲突保留输入', async ({ page }) => {
  const state = await openAdmin(page, true)
  await page.getByRole('button', { name: '编辑资料', exact: true }).click()
  await expect(page.getByLabel('API 生图配额', { exact: true })).toBeDisabled()
  await page.getByLabel('活动名称', { exact: true }).fill('离线编辑的资料')
  await page.getByRole('button', { name: '保存资料', exact: true }).click()
  await expect.poll(() => state.writes.length).toBe(1)
  expect(state.writes[0]).not.toHaveProperty('apiImageQuota')
  await expect(page.getByText('离线编辑的资料', { exact: true }).first()).toBeVisible()
  await page.getByRole('button', { name: '编辑资料', exact: true }).click()
  await page.getByLabel('活动名称', { exact: true }).fill('恢复后继续编辑')
  state.readError = false
  await page.getByRole('button', { name: '刷新配额', exact: true }).click()
  await expect(page.getByLabel('API 生图配额', { exact: true })).toHaveValue('100')
  await expect(page.getByLabel('活动名称', { exact: true })).toHaveValue('恢复后继续编辑')
  await page.getByLabel('API 生图配额', { exact: true }).fill('200')
  Object.assign(state.quotas[activity.id]!, { apiImageQuota: 150, quotaVersion: 5 })
  await page.getByRole('button', { name: '刷新配额', exact: true }).click()
  await page.getByRole('button', { name: '保存资料', exact: true }).click()
  await expect(page.getByRole('alert').filter({ hasText: '服务编号 quota-save' })).toBeVisible()
  await expect(page.getByLabel('API 生图配额', { exact: true })).toHaveValue('200')
  expect(state.writes[1]).toMatchObject({ apiImageQuota: 200, expectedQuotaVersion: 4 })
})

test('读取错误保留已有状态并恢复，耗尽提示完整展示', async ({ page }) => {
  const state = await openAdmin(page)
  state.readError = true
  await page.getByRole('button', { name: '刷新配额', exact: true }).click()
  await expect(page.getByRole('alert').filter({ hasText: '配额暂时无法读取' })).toBeVisible()
  await expect(page.getByRole('status')).toContainText('剩余配额 40 次')
  state.readError = false
  state.quotas[activity.id] = { ...makeQuota(activity.id, 100, 0), reserved: 0 }
  await page.getByRole('button', { name: '刷新配额', exact: true }).click()
  await expect(page.getByRole('alert').filter({ hasText: exhaustedNotice })).toBeVisible()
  await expect(page.getByText('配额暂时无法读取', { exact: false })).toHaveCount(0)
  // 手动图库模式由服务端省略自动回退提示，前端保持服务端给出的生成来源语义。
  state.quotas[activity.id]!.notice = ''
  await page.getByRole('button', { name: '刷新配额', exact: true }).click()
  await expect(page.getByText(exhaustedNotice, { exact: true })).toHaveCount(0)
})

test('切活动与离开选项卡取消旧读取，隐藏页面和会话过期停止轮询', async ({ page }) => {
  await page.clock.install()
  const state = await openAdmin(page)
  state.nextReadDelay = 800
  await page.getByRole('button', { name: '刷新配额', exact: true }).click()
  await expect.poll(() => state.reads.length).toBe(2)
  await page.locator('#admin-activity').click()
  await page.getByText('第二场沙龙 · DRAFT', { exact: true }).click()
  await expect(page.getByRole('status')).toContainText('配置总额 50 次')
  await page.waitForTimeout(900)
  await expect(page.getByRole('status')).toContainText('剩余配额 12 次')
  expect(await page.evaluate(() => (window as unknown as { quotaAborts: string[] }).quotaAborts)).toContain('/api/admin/activities/quota-one/quota')
  state.nextReadDelay = 800
  await page.getByRole('button', { name: '刷新配额', exact: true }).click()
  await expect.poll(() => state.reads.length).toBe(4)
  await page.getByText('画风', { exact: true }).click()
  const count = state.reads.length
  await page.clock.fastForward(6000)
  expect(state.reads).toHaveLength(count)
  expect(await page.evaluate(() => (window as unknown as { quotaAborts: string[] }).quotaAborts)).toContain('/api/admin/activities/quota-two/quota')
  await page.getByText('活动', { exact: true }).click()
  await expect(page.getByRole('status')).toContainText('剩余配额 12 次')
  await page.evaluate(() => {
    Object.defineProperty(document, 'hidden', { configurable: true, get: () => true })
    document.dispatchEvent(new Event('visibilitychange'))
  })
  const hiddenCount = state.reads.length
  await page.clock.fastForward(6000)
  expect(state.reads).toHaveLength(hiddenCount)
  await page.evaluate(() => {
    Object.defineProperty(document, 'hidden', { configurable: true, get: () => false })
    document.dispatchEvent(new Event('visibilitychange'))
  })
  await expect.poll(() => state.reads.length).toBe(hiddenCount + 1)
  state.expired = true
  await page.getByRole('button', { name: '刷新配额', exact: true }).click()
  await expect(page.getByRole('button', { name: '登录管理后台', exact: true })).toBeVisible()
  const expiredCount = state.reads.length
  await page.clock.fastForward(6000)
  expect(state.reads).toHaveLength(expiredCount)
})

async function openHome(page: Page, options: { notice: string; fallback: 'EXHAUSTED' | 'RESERVED'; emptyPool?: boolean }) {
  const state = { submitted: 0, visibleJobs: false, listError: true, adminReads: 0, complete: false }
  const artwork = { id: 'quota-artwork', activityId: activity.id, title: '图库中的灵感', nickname: '同学', prompt: '秋日校园', status: 'APPROVED', source: 'FALLBACK', stateVersion: 1 }
  const job = () => ({ id: 'quota-job', activityId: activity.id, nickname: '同学', prompt: '秋日校园', styleId: 'ink', createdAt: '2026-10-23T10:00:00Z', status: options.emptyPool ? 'ERROR' : state.complete ? 'SUCCEEDED' : 'QUEUED', stage: options.emptyPool || state.complete ? 'DONE' : 'INPUT', quotaFallback: options.fallback, notice: options.notice, reason: options.emptyPool ? '本地图片池暂无可用素材，请联系管理员补充。' : undefined, artwork: state.complete ? artwork : undefined })
  await page.route((url) => url.pathname.startsWith('/api/'), async (route) => {
    const path = new URL(route.request().url()).pathname
    if (path.startsWith('/api/admin/')) state.adminReads++
    if (path.startsWith('/api/activities/')) await route.fulfill({ json: activity })
    else if (path === '/api/captcha/config') await route.fulfill({ json: { enabled: false } })
    else if (path === '/api/session') await route.fulfill({ json: { csrfToken: 'quota-participant' } })
    else if (path === '/api/styles') await route.fulfill({ json: { items: [{ id: 'ink', name: '水墨', enabled: true, aspectRatio: '1:1' }] } })
    else if (path === '/api/artworks') await route.fulfill({ json: { items: [] } })
    else if (path === '/api/generations' && route.request().method() === 'POST') {
      state.submitted++
      state.visibleJobs = true
      await route.fulfill({ json: { jobId: 'quota-job', quotaFallback: options.fallback, notice: options.notice } })
    } else if (path === '/api/generations') {
      if (state.visibleJobs && state.listError) await route.fulfill({ status: 503, json: { code: 'UNAVAILABLE', message: '任务暂时无法读取', requestId: 'quota-jobs' } })
      else await route.fulfill({ json: { items: state.visibleJobs ? [job()] : [] } })
    } else await route.fulfill({ json: {} })
  })
  await page.goto('/')
  await expect(page.getByRole('button', { name: /让想象成画/ })).toBeVisible()
  await page.getByLabel('你的署名').fill('同学')
  await page.getByLabel('想象中的画面').fill('秋日校园')
  await page.getByRole('button', { name: /让想象成画/ }).click()
  return state
}

test('H5 立即显示提交回退提示，任务恢复和历史保留说明且作品标记灵感盲盒', async ({ page }) => {
  await page.clock.install()
  const state = await openHome(page, { notice: exhaustedNotice, fallback: 'EXHAUSTED' })
  await expect(page.getByRole('status')).toHaveText(exhaustedNotice)
  state.listError = false
  await page.clock.fastForward(4100)
  await expect(page.locator('.progress-card')).toContainText(exhaustedNotice)
  state.complete = true
  await page.clock.fastForward(4100)
  await expect(page.locator('.latest-result')).toContainText(exhaustedNotice)
  await expect(page.locator('.latest-result')).toContainText('灵感盲盒')
  await page.reload()
  await expect(page.locator('.latest-result')).toContainText(exhaustedNotice)
  await page.getByRole('button', { name: /我的创作记录/ }).click()
  await expect(page.locator('.job-item')).toContainText(exhaustedNotice)
  await expect(page.locator('.job-item')).toContainText('灵感盲盒')
  for (const text of ['配置总额', '剩余配额', '处理中预占', '当前可用']) await expect(page.locator('body')).not.toContainText(text)
  expect(state.adminReads).toBe(0)
  expect(state.submitted).toBe(1)
})

test('H5 区分在途占满提示，本地图库不可用时保留错误且只提交一次', async ({ page }) => {
  await page.clock.install()
  const state = await openHome(page, { notice: reservedNotice, fallback: 'RESERVED', emptyPool: true })
  state.listError = false
  await page.clock.fastForward(4100)
  await expect(page.locator('.latest-result')).toContainText(reservedNotice)
  await expect(page.locator('.latest-result')).toContainText('本地图片池暂无可用素材，请联系管理员补充。')
  await expect(page.locator('.latest-result')).not.toContainText(exhaustedNotice)
  await page.clock.fastForward(12000)
  expect(state.submitted).toBe(1)
})
