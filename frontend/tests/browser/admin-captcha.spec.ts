import { expect, test, type Page } from '@playwright/test'
import type { CaptchaRecord, CaptchaSettings, CaptchaSettingsInput } from '../../src/api/captcha'

const settings: CaptchaSettings = {
  enabled: true, provider: 'TENCENT', configVersion: 2, source: 'ENV', updatedAt: '', configured: true, code: '',
  tencent: { appId: 'tencent-app', appSecretKeyConfigured: true, secretIdConfigured: true, secretKeyConfigured: true },
  aliyun: { appId: 'aliyun-app', appKeyConfigured: true },
}
const record: CaptchaRecord = { id: 'record-1', createdAt: '2026-10-31T10:00:00Z', provider: 'ALIYUN_PNVS', purpose: 'SUBMIT', configVersion: 3, activityId: 'activity-1', result: 'PASSED', durationMs: 126, code: 'OK', requestId: 'request-locate', jobId: 'job-locate', accepted: true, upstreamCalled: true }

async function openAdmin(page: Page) {
  const state = { settings: structuredClone(settings), writes: [] as { path: string; body: Record<string, unknown> }[], statsQueries: [] as URLSearchParams[], historyQueries: [] as URLSearchParams[], conflict: false }
  await page.route(/https:\/\/.*(?:cloudflareinsights\.com|cloudflare\.com\/cdn-cgi\/rum)/, (route) => route.abort())
  await page.route((url) => url.pathname.startsWith('/api/'), async (route) => {
    const url = new URL(route.request().url())
    const path = url.pathname
    const method = route.request().method()
    if (path === '/api/admin/session') return route.fulfill({ json: { authenticated: true, csrfToken: 'admin-captcha-csrf' } })
    if (path === '/api/admin/activities') return route.fulfill({ json: { items: [{ id: 'activity-1', name: '认证活动', status: 'OPEN', stateVersion: 1 }] } })
    if (path === '/api/admin/captcha/config' && method === 'GET') return route.fulfill({ json: state.settings })
    if (path.startsWith('/api/admin/captcha/') && method !== 'GET') {
      expect(route.request().headers()['x-csrf-token']).toBe('admin-captcha-csrf')
      const body = route.request().postDataJSON() as Record<string, unknown>
      state.writes.push({ path, body })
      if (state.conflict) return route.fulfill({ status: 409, json: { code: 'CAPTCHA_CONFIG_CHANGED', message: '人机验证配置已更新，请重新验证', requestId: 'conflict-1' } })
      if (path.endsWith('/test')) return route.fulfill({ json: { ...record, purpose: 'ADMIN_TEST', accepted: false, jobId: '' } })
      if (path.endsWith('/config')) {
        const input = body as unknown as CaptchaSettingsInput
        state.settings = {
          ...state.settings,
          enabled: input.enabled,
          provider: input.provider,
          tencent: {
            appId: input.tencent.appId,
            appSecretKeyConfigured: input.tencent.clearAppSecretKey ? false : Boolean(input.tencent.appSecretKey) || state.settings.tencent.appSecretKeyConfigured,
            secretIdConfigured: input.tencent.clearSecretId ? false : Boolean(input.tencent.secretId) || state.settings.tencent.secretIdConfigured,
            secretKeyConfigured: input.tencent.clearSecretKey ? false : Boolean(input.tencent.secretKey) || state.settings.tencent.secretKeyConfigured,
          },
          aliyun: { appId: input.aliyun.appId, appKeyConfigured: input.aliyun.clearAppKey ? false : Boolean(input.aliyun.appKey) || state.settings.aliyun.appKeyConfigured },
          configVersion: state.settings.configVersion + 1,
          source: 'DATABASE',
          updatedAt: '2026-10-31T10:00:00Z',
        }
      }
      return route.fulfill({ json: state.settings })
    }
    if (path === '/api/admin/captcha/stats') {
      state.statsQueries.push(url.searchParams)
      return route.fulfill({ json: { start: url.searchParams.get('start'), end: url.searchParams.get('end'), interval: 'day', total: 10, passed: 6, rejected: 2, errors: 2, blocked: 3, passRate: 0.75, averageDurationMs: 112, p95DurationMs: 210, trend: [{ bucket: '2026-10-31T00:00:00Z', passed: 6, rejected: 2, errors: 2, blocked: 3 }] } })
    }
    if (path === '/api/admin/captcha/records') {
      state.historyQueries.push(url.searchParams)
      return route.fulfill({ json: { items: [{ ...record, details: { code: 'OK', message: '<script>safe text</script>', description: '已处理的供应商说明' } }], total: 21, page: Number(url.searchParams.get('page')), pageSize: 20 } })
    }
    return route.fulfill({ json: { items: [] } })
  })
  await page.goto('/admin')
  await page.getByText('人机认证', { exact: true }).click()
  await expect(page.getByRole('button', { name: '保存并生效', exact: true })).toBeEnabled()
  return state
}

async function select(page: Page, label: string, option: string) {
  await page.locator('.n-form-item').filter({ has: page.locator('.n-form-item-label', { hasText: label }) }).locator('.n-base-selection').click()
  await page.getByText(option, { exact: true }).click()
}

test('供应商切换保留另一家配置，保存无需体验且密钥保持/替换/清空表达明确', async ({ page }) => {
  const state = await openAdmin(page)
  await expect(page.getByText('进程环境配置', { exact: true })).toBeVisible()
  await page.getByLabel('腾讯 AppId', { exact: true }).fill('tencent-app-edited')
  await select(page, '认证供应商', '阿里云图形认证')
  await expect(page.getByLabel('阿里 AppId', { exact: true })).toHaveValue('aliyun-app')
  await select(page, 'AppKey · 已配置', '替换密钥')
  await page.getByLabel('新的 AppKey', { exact: true }).fill('browser-only-ali-secret')
  await select(page, '认证供应商', '腾讯云验证码')
  await expect(page.getByLabel('腾讯 AppId', { exact: true })).toHaveValue('tencent-app-edited')
  await page.getByRole('button', { name: '保存并生效', exact: true }).click()
  await expect(page.getByRole('alert').filter({ hasText: '已保存并生效' })).toBeVisible()
  expect(state.writes).toHaveLength(1)
  expect(state.writes[0]!.body).toEqual({ enabled: true, provider: 'TENCENT', configVersion: 2, tencent: { appId: 'tencent-app-edited' }, aliyun: { appId: 'aliyun-app', appKey: 'browser-only-ali-secret' } })
  await page.getByRole('switch', { name: '启用新创作人机验证' }).click()
  await select(page, 'AppSecretKey · 已配置', '明确清空')
  await page.getByRole('button', { name: '保存并生效', exact: true }).click()
  await expect.poll(() => state.writes.length).toBe(2)
  expect(state.writes[1]!.body.tencent).toEqual({ appId: 'tencent-app-edited', clearAppSecretKey: true })
  expect(state.writes.every((item) => !item.path.endsWith('/test'))).toBe(true)
  await page.getByRole('switch', { name: '启用新创作人机验证' }).click()
  await page.getByRole('button', { name: '保存并生效', exact: true }).click()
  await expect(page.getByRole('alert').filter({ hasText: '请补全所选供应商配置后启用' })).toBeVisible()
  expect(state.writes).toHaveLength(2)
  await select(page, '认证供应商', '阿里云图形认证')
  await page.getByRole('button', { name: '保存并生效', exact: true }).click()
  await expect.poll(() => state.writes.length).toBe(3)
  expect(state.writes[2]!.body).toMatchObject({ enabled: true, provider: 'ALIYUN_PNVS' })
})

test('配置版本冲突保留表单，环境恢复携带版本并展示当前来源', async ({ page }) => {
  const state = await openAdmin(page)
  state.conflict = true
  await page.getByLabel('腾讯 AppId', { exact: true }).fill('unsaved-app')
  await page.getByRole('button', { name: '保存并生效', exact: true }).click()
  await expect(page.getByRole('alert').filter({ hasText: '配置已更新' })).toBeVisible()
  await expect(page.getByLabel('腾讯 AppId', { exact: true })).toHaveValue('unsaved-app')
  state.conflict = false
  await page.getByRole('button', { name: '从环境配置恢复' }).click()
  await expect.poll(() => state.writes.length).toBe(2)
  expect(state.writes[1]!.body).toEqual({ configVersion: 2 })
})

test('体验验证使用当前未保存表单，单独记录且不发起生成或保存配置', async ({ page }) => {
  await page.route('https://turing.captcha.qcloud.com/TJCaptcha.js', (route) => route.fulfill({ contentType: 'application/javascript', body: `window.TencentCaptcha = class { constructor(appId, callback) { this.callback = callback; window.testedAppId = appId; } show() { this.callback({ ret: 0, ticket: 'admin-test-ticket', randstr: 'admin-random' }); } destroy() {} };` }))
  const state = await openAdmin(page)
  await page.getByLabel('腾讯 AppId', { exact: true }).fill('unsaved-test-app')
  await page.getByRole('button', { name: '体验验证', exact: true }).click()
  await expect(page.getByRole('alert').filter({ hasText: '当前表单体验结果' })).toContainText('通过')
  expect(state.writes).toHaveLength(1)
  expect(state.writes[0]!.path).toBe('/api/admin/captcha/test')
  expect(state.writes[0]!.body.config).toMatchObject({ tencent: { appId: 'unsaved-test-app' }, configVersion: 2 })
  expect(state.writes[0]!.body.captcha).toMatchObject({ provider: 'TENCENT', configVersion: 2, ticket: 'admin-test-ticket' })
})

test('服务端统计排除测试，展示正确通过率和趋势；历史支持定位分页及安全详情', async ({ page }) => {
  const state = await openAdmin(page)
  await page.getByText('数据概况', { exact: true }).click()
  await expect(page.getByText('75.0%', { exact: true })).toBeVisible()
  await expect(page.getByRole('img', { name: /堆叠柱状图/ })).toBeVisible()
  expect(state.statsQueries[0]!.get('includeTests')).toBe('false')
  await page.getByRole('switch', { name: '包含管理员体验' }).click()
  await page.getByRole('button', { name: '筛选 / 刷新' }).click()
  await expect.poll(() => state.statsQueries.length).toBe(2)
  expect(state.statsQueries[1]!.get('includeTests')).toBe('true')
  await page.getByText('认证历史', { exact: true }).click()
  await expect(page.getByText('job-locate', { exact: true })).toBeVisible()
  await page.getByLabel('请求编号', { exact: true }).fill('request-locate')
  await page.getByLabel('任务编号', { exact: true }).fill('job-locate')
  await page.getByRole('button', { name: '筛选 / 刷新' }).click()
  await expect.poll(() => state.historyQueries.length).toBe(2)
  expect(state.historyQueries[1]!.get('requestId')).toBe('request-locate')
  expect(state.historyQueries[1]!.get('jobId')).toBe('job-locate')
  await page.getByRole('button', { name: '详情', exact: true }).click()
  await expect(page.getByText('脱敏原因：<script>safe text</script>', { exact: true })).toBeVisible()
  expect(await page.locator('script').filter({ hasText: 'safe text' }).count()).toBe(0)
  await page.locator('.n-pagination-item').filter({ hasText: /^2$/ }).click()
  await expect.poll(() => state.historyQueries.length).toBe(3)
  expect(state.historyQueries[2]!.get('page')).toBe('2')
})
