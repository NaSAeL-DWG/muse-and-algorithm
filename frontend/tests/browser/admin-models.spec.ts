import { expect, test, type Page } from '@playwright/test'

async function openConfig(page: Page, kind: 'generation' | 'moderation') {
  const config = {
    configVersion: 7, source: 'AI', provider: 'OPENAI', baseUrl: 'https://models.example/v1', model: 'original-model',
    timeoutMs: 10000, maxRetries: 1, authCooldownSeconds: 300, concurrency: 2, queueLimit: 50, allowedImageHosts: [],
    imageSizes: { '1:1': '1024x1024' }, keyConfigured: true, keyCount: 1,
    precheck: { keywordEnabled: true, aiEnabled: true }, postcheck: { aiEnabled: true },
    responseFormat: 'JSON_SCHEMA', retryDelaysMs: [1000], stageTimeoutMs: 50000,
    keywordVersion: 1, policyVersion: 'salon-v1', policy: '',
  }
  let active = structuredClone(config)
  let draft: typeof config | null = null
  const state = { requests: [] as Record<string, unknown>[], saves: [] as Record<string, unknown>[], activations: [] as Record<string, unknown>[], tests: 0, failActivation: false, fail: false, empty: false, delay: 0 }
  const failure = { code: 'MODELS_NOT_SUPPORTED', message: '服务暂不支持模型列表', requestId: 'models-test', details: { upstreamStatus: 404, upstreamCode: 'model_not_found', upstreamType: 'invalid_request_error', upstreamRequestId: 'provider-123', sourceMessage: 'Model qwen-test is unavailable for this endpoint. Credential: [REDACTED]' } }
  await page.route((url) => url.pathname.startsWith('/api/'), async (route) => {
    const path = new URL(route.request().url()).pathname
    if (path === '/api/admin/session') {
      await route.fulfill({ json: { authenticated: true, csrfToken: 'models-browser-test' } })
    } else if (path.endsWith('/config/models')) {
      expect(path).toBe(`/api/admin/${kind}/config/models`)
      expect(route.request().headers()['x-csrf-token']).toBe('models-browser-test')
      state.requests.push(route.request().postDataJSON())
      if (state.delay) await new Promise((resolve) => setTimeout(resolve, state.delay))
      await route.fulfill(state.fail
        ? { status: 422, json: failure }
        : { json: { items: state.empty ? [] : [{ id: 'available-model' }, { id: 'other-model' }] } })
    } else if (path.endsWith('/config/test')) {
      state.tests++
      await route.fulfill({ status: 422, json: { ...failure, code: 'INVALID_MODEL', message: '服务能力测试失败，请检查模型、连接和响应格式' } })
    } else if (path.endsWith('/config/activate')) {
      state.activations.push(route.request().postDataJSON())
      if (state.failActivation) {
        await route.fulfill({ status: 409, json: { code: 'VERSION_CONFLICT', message: '配置版本已变化', requestId: 'activation-test' } })
      } else {
        if (!draft) throw new Error('激活前应已保存草稿')
        active = draft
        draft = null
        await route.fulfill({ json: { active, configVersion: active.configVersion } })
      }
    } else if (path.endsWith('/config')) {
      if (route.request().method() === 'PUT') {
        const body = route.request().postDataJSON()
        state.saves.push(body)
        draft = { ...(draft ?? active), ...body, configVersion: (draft ?? active).configVersion + 1 }
        await route.fulfill({ json: { draftVersion: draft!.configVersion } })
      } else await route.fulfill({ json: { active, draft, tested: { text: false, image: false, generation: false }, emergency: false } })
    } else await route.fulfill({ json: { items: [] } })
  })
  await page.goto('/admin')
  await page.getByText(kind === 'generation' ? '绘图服务' : '审核设置', { exact: true }).click()
  await expect(page.getByRole('textbox', { name: '模型名', exact: true })).toHaveValue('original-model')
  return state
}

for (const kind of ['generation', 'moderation'] as const) {
  test(`${kind} 可读取模型并选择，获取列表不会保存配置`, async ({ page }) => {
    const state = await openConfig(page, kind)
    await page.getByRole('button', { name: '获取模型列表' }).click()
    await expect(page.getByRole('status')).toContainText('已获取 2 个模型')
    expect(state.requests).toEqual([{ baseUrl: 'https://models.example/v1', expectedVersion: 7 }])
    expect(state.saves).toHaveLength(0)
    await expect(page.getByRole('textbox', { name: '模型名', exact: true })).toHaveValue('original-model')
    await page.locator('.model-picker .n-select').click()
    await page.getByText('available-model', { exact: true }).click()
    await expect(page.getByRole('textbox', { name: '模型名', exact: true })).toHaveValue('available-model')
    await page.getByRole('button', { name: '保存草稿', exact: true }).click()
    await expect.poll(() => state.saves.length).toBe(1)
    expect(state.saves[0]?.model).toBe('available-model')
  })
  test(`${kind} 可以保存并生效且不会自动调用测试`, async ({ page }) => {
    const state = await openConfig(page, kind)
    await page.getByRole('textbox', { name: '模型名', exact: true }).fill('direct-model')
    await page.getByRole('button', { name: '保存并生效', exact: true }).click()
    await expect(page.getByRole('alert').filter({ hasText: '配置已保存并生效' })).toBeVisible()
    expect(state.saves[0]?.model).toBe('direct-model')
    expect(state.activations).toEqual([{ draftVersion: 8, expectedActiveVersion: 7 }])
    expect(state.tests).toBe(0)
    await expect(page.getByText('生效版本 8', { exact: true })).toBeVisible()
    await expect(page.getByText('草稿版本 8', { exact: true })).toHaveCount(0)
  })
  test(`${kind} 可保存零冷却与指定秒数，并在草稿和生效配置中读取`, async ({ page }) => {
    const state = await openConfig(page, kind)
    const cooldown = page.getByRole('textbox', { name: '401/403 凭据冷却时间（秒）', exact: true })
    await expect(cooldown).toHaveValue('300')
    await cooldown.fill('0')
    await page.getByRole('button', { name: '保存草稿', exact: true }).click()
    await expect(page.getByText('草稿版本 8', { exact: true })).toBeVisible()
    expect(state.saves[0]?.authCooldownSeconds).toBe(0)
    await expect(cooldown).toHaveValue('0')
    await page.getByRole('button', { name: '重新读取', exact: true }).click()
    await expect(cooldown).toHaveValue('0')
    await cooldown.fill('120')
    await page.getByRole('button', { name: '保存并生效', exact: true }).click()
    await expect(page.getByText('生效版本 9', { exact: true })).toBeVisible()
    expect(state.saves[1]?.authCooldownSeconds).toBe(120)
    await expect(cooldown).toHaveValue('120')
    expect(state.tests).toBe(0)
  })
}

test('修改地址或凭据清空模型缓存，失败及空列表可继续手填', async ({ page }) => {
  const state = await openConfig(page, 'generation')
  await page.getByRole('button', { name: '获取模型列表' }).click()
  await expect(page.getByRole('status')).toContainText('已获取 2 个模型')
  await page.getByRole('textbox', { name: '服务 API 根地址' }).fill('https://new.example/v1')
  await expect(page.locator('.model-picker .n-select')).toHaveCount(0)
  await page.getByRole('textbox', { name: '更新服务密钥', exact: true }).fill('test-new-key')
  state.fail = true
  await page.getByRole('button', { name: '获取模型列表' }).click()
  await expect(page.getByRole('status')).toContainText('服务暂不支持模型列表')
  await expect(page.getByRole('status')).toContainText('上游状态：HTTP 404')
  await expect(page.getByRole('status')).toContainText('上游错误码：model_not_found')
  await expect(page.getByRole('status')).toContainText('上游请求编号：provider-123')
  await expect(page.getByRole('status')).toContainText('Model qwen-test is unavailable')
  expect(state.requests[1]).toEqual({ baseUrl: 'https://new.example/v1', expectedVersion: 7, apiKey: 'test-new-key' })
  state.fail = false
  state.empty = true
  await page.getByRole('button', { name: '获取模型列表' }).click()
  await expect(page.getByRole('status')).toContainText('空模型列表')
  await page.getByRole('textbox', { name: '模型名', exact: true }).fill('manual-model')
  await page.getByRole('button', { name: '保存草稿', exact: true }).click()
  await expect.poll(() => state.saves.length).toBe(1)
  expect(state.saves[0]?.model).toBe('manual-model')
})

test('后台能力测试展示源错误及请求编号，并保持纯文本', async ({ page }) => {
  const state = await openConfig(page, 'generation')
  await page.getByRole('button', { name: '保存草稿', exact: true }).click()
  await page.getByRole('button', { name: '测试草稿能力（可选）', exact: true }).click()
  const error = page.getByRole('alert').filter({ hasText: '服务能力测试失败' })
  await expect(error).toContainText('接口状态：HTTP 422 · INVALID_MODEL')
  await expect(error).toContainText('上游错误类型：invalid_request_error')
  await expect(error).toContainText('源错误信息：Model qwen-test is unavailable')
  await expect(error).toContainText('服务编号 models-test')
  await expect(error).toContainText('上游请求编号：provider-123')
  await page.setViewportSize({ width: 390, height: 844 })
  await expect.poll(() => page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true)
  await page.getByRole('button', { name: '激活草稿', exact: true }).click()
  await expect(page.getByRole('alert').filter({ hasText: '配置已激活' })).toBeVisible()
  expect(state.activations).toHaveLength(1)
  expect(state.tests).toBe(1)
})

test('保存后激活冲突会保留草稿并明确提示尚未生效', async ({ page }) => {
  const state = await openConfig(page, 'moderation')
  state.failActivation = true
  await page.getByRole('button', { name: '保存并生效', exact: true }).click()
  await expect(page.getByRole('alert').filter({ hasText: '配置草稿已保存，但尚未生效' })).toBeVisible()
  await expect(page.getByText('生效版本 7', { exact: true })).toBeVisible()
  await expect(page.getByText('草稿版本 8', { exact: true })).toBeVisible()
  expect(state.tests).toBe(0)
})

test('获取模型期间切换地址会丢弃旧请求结果', async ({ page }) => {
  const state = await openConfig(page, 'moderation')
  state.delay = 600
  await page.getByRole('button', { name: '获取模型列表' }).click()
  await expect.poll(() => state.requests.length).toBe(1)
  await page.getByRole('textbox', { name: '服务 API 根地址' }).fill('https://new.example/v1')
  await page.waitForTimeout(800)
  await expect(page.locator('.model-picker .n-select')).toHaveCount(0)
  await expect(page.getByRole('status')).toHaveCount(0)
  await expect(page.getByRole('textbox', { name: '模型名', exact: true })).toHaveValue('original-model')
})

test('华为云适配可填入默认参数并随草稿保存', async ({ page }, testInfo) => {
  const state = await openConfig(page, 'generation')
  await page.getByText('OpenAI 兼容', { exact: true }).click()
  await page.getByText('华为云 MaaS', { exact: true }).click()
  await expect(page.getByText(/最终提示词（含画风模板）限 800 字符/)).toBeVisible()
  await page.getByRole('button', { name: '填入华为云默认参数' }).click()
  await expect(page.getByRole('textbox', { name: '服务 API 根地址' })).toHaveValue('https://api.modelarts-maas.com/v1')
  await expect(page.getByRole('textbox', { name: '模型名', exact: true })).toHaveValue('qwen-image')
  await page.getByRole('textbox', { name: '更新服务密钥', exact: true }).fill('test-huawei-key')
  await page.getByRole('button', { name: '保存草稿', exact: true }).click()
  await expect.poll(() => state.saves.length).toBe(1)
  expect(state.saves[0]).toMatchObject({ provider: 'HUAWEI_MAAS', model: 'qwen-image', baseUrl: 'https://api.modelarts-maas.com/v1', apiKey: 'test-huawei-key', timeoutMs: 60000, imageSizes: { '1:1': '1024x1024', '16:9': '1536x864' } })
  await page.screenshot({ path: testInfo.outputPath('admin-huawei-desktop.png'), fullPage: true })
  await page.setViewportSize({ width: 390, height: 844 })
  await expect.poll(() => page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true)
  await page.screenshot({ path: testInfo.outputPath('admin-huawei-mobile.png'), fullPage: true })
})
