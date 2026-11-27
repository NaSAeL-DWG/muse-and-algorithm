import { expect, test, type Page } from '@playwright/test'
import type { CaptchaConfig } from '../../src/api/types'

interface VerificationResult {
  ret: number
  ticket?: string | null
  randstr?: string | null
  errorCode?: number
}

interface CaptchaMock {
  appIds: string[]
  languages: string[]
  shown: number
  destroyed: number
  callbacks: ((result: VerificationResult) => void)[]
}

interface SubmissionRequest {
  body: Record<string, unknown>
  key: string | undefined
}

const scriptUrl = 'https://turing.captcha.qcloud.com/TJCaptcha.js'
const proof = { ticket: 'browser-verification-ticket', randstr: 'browser-random-string' }
const activity = { id: 'captcha-activity', name: '安全创作沙龙', status: 'OPEN', publicVisible: true, stateVersion: 1 }

function mockState(): CaptchaMock {
  return (window as unknown as { captchaMock?: CaptchaMock }).captchaMock ?? { appIds: [], languages: [], shown: 0, destroyed: 0, callbacks: [] }
}

async function callback(page: Page, result: VerificationResult, index = -1) {
  await page.evaluate(({ result, index }) => {
    const state = (window as unknown as { captchaMock: CaptchaMock }).captchaMock
    state.callbacks.at(index)!(result)
  }, { result, index })
}

async function installSdk(page: Page, failFirst = false) {
  let loads = 0
  await page.route(scriptUrl, async (route) => {
    loads++
    if (failFirst && loads === 1) {
      await route.abort('failed')
      return
    }
    await route.fulfill({ contentType: 'application/javascript', body: `
      window.captchaMock = { appIds: [], languages: [], shown: 0, destroyed: 0, callbacks: [] };
      window.TencentCaptcha = class {
        constructor(appId, callback, options) {
          window.captchaMock.appIds.push(appId);
          window.captchaMock.languages.push(options.userLanguage);
          window.captchaMock.callbacks.push(callback);
        }
        show() { window.captchaMock.shown++; }
        destroy() { window.captchaMock.destroyed++; }
      };
    ` })
  })
  return () => loads
}

interface AliyunMock {
  appIds: string[]
  options: { product: string; https: boolean; language: string }[]
  shown: number
  destroyed: number
  success: (() => void)[]
  close: (() => void)[]
  error: (() => void)[]
  value: false | { lot_number: string; captcha_output: string; pass_token: string; gen_time: string }
}

async function installAliyunSdk(page: Page) {
  await page.route('**/vendor/aliyun-captcha/ct4.js', (route) => route.fulfill({ contentType: 'application/javascript', body: `
    window.aliyunMock = { appIds: [], options: [], shown: 0, destroyed: 0, success: [], close: [], error: [], value: { lot_number: 'ali-lot', captcha_output: 'ali-output', pass_token: 'ali-pass', gen_time: '1730000000' } };
    window.initAlicom4 = (options, callback) => {
      const state = window.aliyunMock;
      state.appIds.push(options.captchaId); state.options.push(options);
      const instance = {
        onSuccess(fn) { state.success.push(fn); return this; },
        onClose(fn) { state.close.push(fn); return this; },
        onError(fn) { state.error.push(fn); return this; },
        onNextReady(fn) { setTimeout(fn, 0); return this; },
        showCaptcha() { state.shown++; },
        getValidate() { return state.value; },
        destroy() { state.destroyed++; }
      };
      callback(instance);
    };
  ` }))
}

function aliState(): AliyunMock {
  return (window as unknown as { aliyunMock?: AliyunMock }).aliyunMock ?? { appIds: [], options: [], shown: 0, destroyed: 0, success: [], close: [], error: [], value: false }
}

async function aliCallback(page: Page, kind: 'success' | 'close' | 'error', index = -1) {
  await page.evaluate(({ kind, index }) => (window as unknown as { aliyunMock: AliyunMock }).aliyunMock[kind].at(index)!(), { kind, index })
}

async function openHome(page: Page, config: CaptchaConfig = { enabled: true, provider: 'TENCENT', configVersion: 3, appId: 'public-browser-test-app' }, path = '/') {
  const state = {
    config,
    requests: [] as SubmissionRequest[],
    order: [] as string[],
    nextError: '',
    configUnavailable: false,
    networkError: false,
  }
  await page.route(/https:\/\/.*(?:cloudflareinsights\.com|cloudflare\.com\/cdn-cgi\/rum)/, (route) => route.abort())
  await page.route((url) => url.pathname.startsWith('/api/'), async (route) => {
    const pathname = new URL(route.request().url()).pathname
    if (pathname.startsWith('/api/activities/')) await route.fulfill({ json: activity })
    else if (pathname === '/api/session') {
      state.order.push('session')
      await route.fulfill({ json: { csrfToken: 'captcha-participant-session' } })
    } else if (pathname === '/api/captcha/config') {
      state.order.push('config')
      if (state.configUnavailable) await route.fulfill({ status: 503, json: { code: 'CAPTCHA_UNAVAILABLE', message: '安全验证暂时不可用', requestId: 'captcha-config' } })
      else await route.fulfill({ json: state.config })
    } else if (pathname === '/api/styles') await route.fulfill({ json: { items: [{ id: 'ink', name: '水墨', enabled: true, aspectRatio: '1:1' }] } })
    else if (pathname === '/api/generations' && route.request().method() === 'POST') {
      state.order.push('submit')
      expect(route.request().headers()['x-csrf-token']).toBe('captcha-participant-session')
      state.requests.push({ body: route.request().postDataJSON(), key: route.request().headers()['idempotency-key'] })
      if (state.networkError) {
        state.networkError = false
        await route.abort('failed')
      } else if (state.nextError) {
        const code = state.nextError
        state.nextError = ''
        const status = code === 'CAPTCHA_UNAVAILABLE' ? 503 : code === 'CAPTCHA_INVALID' ? 403 : 400
        await route.fulfill({ status, json: { code, message: '请重新完成安全验证', requestId: 'captcha-submit' } })
      } else await route.fulfill({ status: 202, json: { jobId: 'captcha-job' } })
    } else if (pathname === '/api/artworks' || pathname === '/api/generations') await route.fulfill({ json: { items: [] } })
    else await route.fulfill({ status: 404, json: { code: 'NOT_FOUND', message: '测试接口不存在' } })
  })
  await page.goto(path)
  await expect(page.getByRole('button', { name: /让想象成画/ })).toBeVisible()
  await page.getByLabel('你的署名').fill('同学')
  await page.getByLabel('想象中的画面').fill('校园中的秋日暖阳')
  return state
}

test('关闭验证码时保留原提交内容，表单与会话先于安全验证完成', async ({ page }) => {
  const loads = await installSdk(page)
  const state = await openHome(page, { enabled: false, provider: 'TENCENT', configVersion: 0 })
  await page.getByRole('button', { name: /让想象成画/ }).click()
  await expect.poll(() => state.requests.length).toBe(1)
  expect(state.requests[0]!.body).toEqual({ activityId: activity.id, nickname: '同学', prompt: '校园中的秋日暖阳', styleId: 'ink' })
  expect(state.order).toEqual(['session', 'config', 'submit'])
  expect(loads()).toBe(0)
})

test('成功验证后携带票据提交，重复点击只唤起一次且票据只留在内存', async ({ page }) => {
  await installSdk(page)
  const state = await openHome(page)
  await page.getByRole('button', { name: /让想象成画/ }).click()
  const submit = page.getByRole('button', { name: /请完成安全验证/ })
  await expect(submit).toBeDisabled()
  await page.locator('.creation-form').dispatchEvent('submit')
  await expect.poll(() => page.evaluate(mockState).then((value) => value.shown)).toBe(1)
  expect(state.requests).toHaveLength(0)
  const sdk = await page.evaluate(mockState)
  expect(sdk.appIds).toEqual(['public-browser-test-app'])
  expect(sdk.languages).toEqual(['zh-cn'])
  await callback(page, { ret: 0, ...proof })
  await expect.poll(() => state.requests.length).toBe(1)
  expect(state.requests[0]!.body.captcha).toEqual({ ...proof, provider: 'TENCENT', configVersion: 3 })
  expect(state.requests[0]!.key).toBeTruthy()
  await expect(page.getByLabel('想象中的画面')).toHaveValue('')
  const storage = await page.evaluate(() => JSON.stringify({ ...localStorage, ...sessionStorage }))
  expect(storage).not.toContain(proof.ticket)
  expect(storage).not.toContain(proof.randstr)
  expect(await page.evaluate(mockState).then((value) => value.destroyed)).toBe(1)
})

test('取消验证保留表单与业务幂等键，再次提交可以重新验证', async ({ page }) => {
  await installSdk(page)
  const state = await openHome(page)
  await page.getByRole('button', { name: /让想象成画/ }).click()
  await expect.poll(() => page.evaluate(mockState).then((value) => value.shown)).toBe(1)
  const original = await page.evaluate(() => sessionStorage.getItem('salon-submission'))
  await callback(page, { ret: 2, ticket: null })
  await expect(page.getByRole('button', { name: /让想象成画/ })).toBeEnabled()
  expect(state.requests).toHaveLength(0)
  await expect(page.getByLabel('想象中的画面')).toHaveValue('校园中的秋日暖阳')
  await page.getByRole('button', { name: /让想象成画/ }).click()
  await expect.poll(() => page.evaluate(mockState).then((value) => value.shown)).toBe(2)
  expect(await page.evaluate(() => sessionStorage.getItem('salon-submission'))).toBe(original)
  await callback(page, { ret: 0, ...proof })
  await expect.poll(() => state.requests.length).toBe(1)
})

test('脚本加载失败可重试，失败期间不提交生图请求', async ({ page }) => {
  const loads = await installSdk(page, true)
  const state = await openHome(page)
  await page.getByRole('button', { name: /让想象成画/ }).click()
  await expect(page.getByRole('alert')).toContainText('安全验证加载失败')
  expect(state.requests).toHaveLength(0)
  await page.getByRole('button', { name: /让想象成画/ }).click()
  await expect.poll(() => page.evaluate(mockState).then((value) => value.shown)).toBe(1)
  expect(loads()).toBe(2)
  await callback(page, { ret: 0, ...proof })
  await expect.poll(() => state.requests.length).toBe(1)
})

test('容灾票据、缺失票据和验证错误均阻止提交并可重新唤起', async ({ page }) => {
  await installSdk(page)
  const state = await openHome(page)
  const failures = [
    { ret: 0, ticket: 'trerror_1001_test', randstr: 'fallback' },
    { ret: 0, ticket: '', randstr: 'random' },
    { ret: 0, ticket: 'ticket', randstr: '' },
    { ret: 0, ...proof, errorCode: 1006 },
    { ret: 1 },
  ]
  for (const [index, result] of failures.entries()) {
    await page.getByRole('button', { name: /让想象成画/ }).click()
    await expect.poll(() => page.evaluate(mockState).then((value) => value.shown)).toBe(index + 1)
    await callback(page, result)
    await expect(page.getByRole('alert')).toContainText('安全验证暂时未完成')
    await expect(page.getByRole('button', { name: /让想象成画/ })).toBeEnabled()
    expect(state.requests).toHaveLength(0)
  }
})

test('认证失败或后续队列拒绝受理时更换票据并保持同一业务幂等键', async ({ page }) => {
  await installSdk(page)
  const state = await openHome(page)
  for (const [index, code] of ['CAPTCHA_REQUIRED', 'CAPTCHA_INVALID', 'CAPTCHA_UNAVAILABLE', 'QUEUE_FULL'].entries()) {
    state.nextError = code
    await page.getByRole('button', { name: /让想象成画/ }).click()
    await expect.poll(() => page.evaluate(mockState).then((value) => value.shown)).toBe(index + 1)
    await callback(page, { ret: 0, ticket: `${proof.ticket}-${index}`, randstr: proof.randstr })
    await expect.poll(() => state.requests.length).toBe(index + 1)
    await expect(page.getByRole('alert')).toContainText('请重新完成安全验证')
    await expect(page.getByRole('button', { name: /让想象成画/ })).toBeEnabled()
  }
  await page.getByRole('button', { name: /让想象成画/ }).click()
  await expect.poll(() => page.evaluate(mockState).then((value) => value.shown)).toBe(5)
  await callback(page, { ret: 0, ...proof })
  await expect.poll(() => state.requests.length).toBe(5)
  expect(new Set(state.requests.map((request) => request.key)).size).toBe(1)
  expect(new Set(state.requests.map((request) => (request.body.captcha as { ticket: string }).ticket)).size).toBe(5)
})

test('请求结果不确定时保留票据与业务幂等键，配置切换后仍可恢复已受理任务', async ({ page }) => {
  await installSdk(page)
  const state = await openHome(page)
  state.networkError = true
  await page.getByRole('button', { name: /让想象成画/ }).click()
  await expect.poll(() => page.evaluate(mockState).then((value) => value.shown)).toBe(1)
  await callback(page, { ret: 0, ...proof })
  await expect(page.getByRole('button', { name: /让想象成画/ })).toBeEnabled()
  state.config = { enabled: true, provider: 'ALIYUN_PNVS', configVersion: 4, appId: 'new-provider-app' }
  await page.getByRole('button', { name: /让想象成画/ }).click()
  await expect.poll(() => state.requests.length).toBe(2)
  expect(state.requests[0]).toEqual(state.requests[1])
  expect(await page.evaluate(mockState).then((value) => value.shown)).toBe(1)
})

test('配置读取失败或启用但缺少 appId 时阻止提交，恢复后可以重试', async ({ page }) => {
  const loads = await installSdk(page)
  const state = await openHome(page, { enabled: true, provider: 'TENCENT', configVersion: 0 })
  await page.getByRole('button', { name: /让想象成画/ }).click()
  await expect(page.getByRole('alert')).toContainText('安全验证暂时无法使用')
  state.configUnavailable = true
  await page.getByRole('button', { name: /让想象成画/ }).click()
  await expect(page.getByRole('alert')).toContainText('安全验证暂时不可用')
  expect(state.requests).toHaveLength(0)
  expect(loads()).toBe(0)
  state.configUnavailable = false
  state.config = { enabled: true, provider: 'TENCENT', configVersion: 0, appId: 'recovered-app' }
  await page.getByRole('button', { name: /让想象成画/ }).click()
  await expect.poll(() => page.evaluate(mockState).then((value) => value.shown)).toBe(1)
  await callback(page, { ret: 0, ...proof })
  await expect.poll(() => state.requests.length).toBe(1)
})

test('路由切换关闭验证并忽略旧回调，离开首页同样销毁实例', async ({ page }) => {
  await installSdk(page)
  const state = await openHome(page, { enabled: true, provider: 'TENCENT', configVersion: 0, appId: 'route-app' }, '/activities/captcha-activity')
  await page.getByRole('button', { name: /让想象成画/ }).click()
  await expect.poll(() => page.evaluate(mockState).then((value) => value.shown)).toBe(1)
  await page.getByRole('link', { name: 'MUSE & ALGORITHM' }).click()
  await expect(page).toHaveURL('/')
  await expect.poll(() => page.evaluate(mockState).then((value) => value.destroyed)).toBe(1)
  await callback(page, { ret: 0, ...proof }, 0)
  expect(state.requests).toHaveLength(0)
  await expect(page.getByRole('button', { name: /让想象成画/ })).toBeEnabled()
  await page.getByRole('button', { name: /让想象成画/ }).click()
  await expect.poll(() => page.evaluate(mockState).then((value) => value.shown)).toBe(2)
  // 将既有协议链接改为同页导航，验收组件卸载时的清理。
  await page.evaluate(() => {
    const link = document.querySelector<HTMLAnchorElement>('a[href="/privacy"]')!
    link.removeAttribute('target')
  })
  await page.getByRole('link', { name: '隐私协议' }).click()
  await expect(page).toHaveURL('/privacy')
  await callback(page, { ret: 0, ...proof }, 1)
  expect(state.requests).toHaveLength(0)
  expect(await page.evaluate(mockState).then((value) => value.destroyed)).toBe(2)
})

test('验证超时关闭实例并允许重试，超时后的回调不会提交', async ({ page }) => {
  await page.clock.install()
  await installSdk(page)
  const state = await openHome(page)
  await page.getByRole('button', { name: /让想象成画/ }).click()
  await expect.poll(() => page.evaluate(mockState).then((value) => value.shown)).toBe(1)
  await page.clock.fastForward(120001)
  await expect(page.getByRole('alert')).toContainText('安全验证已超时')
  await expect(page.getByRole('button', { name: /让想象成画/ })).toBeEnabled()
  await callback(page, { ret: 0, ...proof })
  expect(state.requests).toHaveLength(0)
  expect(await page.evaluate(mockState).then((value) => value.destroyed)).toBe(1)
})

test('阿里挑战使用同源SDK及HTTPS，成功结果绑定供应商和配置版本且票据只留在内存', async ({ page }) => {
  await installAliyunSdk(page)
  const state = await openHome(page, { enabled: true, provider: 'ALIYUN_PNVS', appId: 'ali-browser-app', configVersion: 7 })
  await page.getByRole('button', { name: /让想象成画/ }).click()
  await expect.poll(() => page.evaluate(aliState).then((value) => value.shown)).toBe(1)
  expect((await page.evaluate(aliState)).options[0]).toMatchObject({ product: 'bind', https: true, language: 'zho' })
  await aliCallback(page, 'success')
  await expect.poll(() => state.requests.length).toBe(1)
  expect(state.requests[0]!.body.captcha).toEqual({ provider: 'ALIYUN_PNVS', configVersion: 7, lotNumber: 'ali-lot', captchaOutput: 'ali-output', passToken: 'ali-pass', genTime: '1730000000' })
  expect(await page.evaluate(aliState).then((value) => value.destroyed)).toBe(1)
  const storage = await page.evaluate(() => JSON.stringify({ ...localStorage, ...sessionStorage }))
  expect(storage).not.toContain('ali-output')
  expect(storage).not.toContain('ali-pass')
})

test('阿里取消、SDK错误和缺失凭证保持表单，旧回调不会提交', async ({ page }) => {
  await installAliyunSdk(page)
  const state = await openHome(page, { enabled: true, provider: 'ALIYUN_PNVS', appId: 'ali-browser-app', configVersion: 7 })
  for (const [index, kind] of ['close', 'error', 'success'].entries()) {
    await page.getByRole('button', { name: /让想象成画/ }).click()
    await expect.poll(() => page.evaluate(aliState).then((value) => value.shown)).toBe(index + 1)
    if (kind === 'success') await page.evaluate(() => { (window as unknown as { aliyunMock: AliyunMock }).aliyunMock.value = false })
    await aliCallback(page, kind as 'close' | 'error' | 'success')
    await expect(page.getByRole('button', { name: /让想象成画/ })).toBeEnabled()
    await expect(page.getByLabel('想象中的画面')).toHaveValue('校园中的秋日暖阳')
    expect(state.requests).toHaveLength(0)
  }
  await aliCallback(page, 'success', 0)
  expect(state.requests).toHaveLength(0)
  expect(await page.evaluate(aliState).then((value) => value.destroyed)).toBe(3)
})

test('挑战期间切换供应商后提示重新验证，保留表单及幂等键并读取新配置', async ({ page }) => {
  await installSdk(page)
  await installAliyunSdk(page)
  const state = await openHome(page)
  state.nextError = 'CAPTCHA_CONFIG_CHANGED'
  await page.getByRole('button', { name: /让想象成画/ }).click()
  await expect.poll(() => page.evaluate(mockState).then((value) => value.shown)).toBe(1)
  state.config = { enabled: true, provider: 'ALIYUN_PNVS', appId: 'switched-ali-app', configVersion: 4 }
  await callback(page, { ret: 0, ...proof })
  await expect(page.getByRole('alert')).toContainText('配置已更新')
  await expect(page.getByLabel('想象中的画面')).toHaveValue('校园中的秋日暖阳')
  expect(state.order.filter((entry) => entry === 'config')).toHaveLength(2)
  await page.getByRole('button', { name: /让想象成画/ }).click()
  await expect.poll(() => page.evaluate(aliState).then((value) => value.shown)).toBe(1)
  await aliCallback(page, 'success')
  await expect.poll(() => state.requests.length).toBe(2)
  expect(state.requests[1]!.key).toBe(state.requests[0]!.key)
  expect(state.requests[1]!.body.captcha).toMatchObject({ provider: 'ALIYUN_PNVS', configVersion: 4 })
})

test('阿里超时与离开页面销毁实例并忽略随后回调', async ({ page }) => {
  await page.clock.install()
  await installAliyunSdk(page)
  const state = await openHome(page, { enabled: true, provider: 'ALIYUN_PNVS', appId: 'ali-browser-app', configVersion: 7 })
  await page.getByRole('button', { name: /让想象成画/ }).click()
  await page.clock.runFor(10)
  await expect.poll(() => page.evaluate(aliState).then((value) => value.shown)).toBe(1)
  await page.clock.fastForward(120001)
  await expect(page.getByRole('alert')).toContainText('安全验证已超时')
  await aliCallback(page, 'success')
  expect(state.requests).toHaveLength(0)
  expect(await page.evaluate(aliState).then((value) => value.destroyed)).toBe(1)
  await page.getByRole('button', { name: /让想象成画/ }).click()
  await page.clock.runFor(10)
  await expect.poll(() => page.evaluate(aliState).then((value) => value.shown)).toBe(2)
  await page.evaluate(() => document.querySelector<HTMLAnchorElement>('a[href="/privacy"]')!.removeAttribute('target'))
  await page.getByRole('link', { name: '隐私协议' }).click()
  await expect(page).toHaveURL('/privacy')
  await aliCallback(page, 'success')
  expect(state.requests).toHaveLength(0)
  expect(await page.evaluate(aliState).then((value) => value.destroyed)).toBe(2)
})
