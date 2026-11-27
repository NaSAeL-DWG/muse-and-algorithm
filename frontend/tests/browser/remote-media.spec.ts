import { expect, test, type Page } from '@playwright/test'
import { readFile } from 'node:fs/promises'
import { createServer, type Server } from 'node:http'
import type { AddressInfo } from 'node:net'
import { fileURLToPath } from 'node:url'

const activity = {
  id: 'remote-activity', name: '校园数字艺术沙龙', description: '收藏你的想象',
  status: 'OPEN', publicVisible: true, stateVersion: 1, mediaMode: 'remote',
}
const artwork = {
  id: 'remote-artwork', activityId: activity.id, title: '银杏与图书馆',
  nickname: '校园同学', prompt: '窗外的银杏叶映着温暖灯光。',
  status: 'APPROVED', source: 'AI', stateVersion: 1, mediaMode: 'remote',
  imageUrl: '/api/artworks/remote-artwork/image',
  thumbnailUrl: '/api/artworks/remote-artwork/image?variant=thumbnail',
  originalUrl: '/api/artworks/remote-artwork/image?variant=original&download=1',
}
let objectOrigin = ''
let objectServer: Server

test.beforeAll(async () => {
  const image = await readFile(new URL('../../../fixtures/fallback/salon-1.png', import.meta.url))
  objectServer = createServer((_request, response) => {
    // 独立端口真实返回图片，省略 CORS 头以验证浏览器边界。
    response.writeHead(200, { 'Content-Type': 'image/png' })
    response.end(image)
  })
  await new Promise<void>((resolve) => objectServer.listen(0, '127.0.0.1', resolve))
  objectOrigin = `http://127.0.0.1:${(objectServer.address() as AddressInfo).port}`
})
test.afterAll(async () => {
  objectServer.closeAllConnections()
  await new Promise<void>((resolve, reject) => objectServer.close((error) => error ? reject(error) : resolve()))
})

async function remoteHome(page: Page) {
  const state = { started: false, posts: 0, polls: 0, ready: false, withdrawn: false, fail: false }
  const objectFetches: string[] = []
  page.on('request', (request) => {
    if (request.url().startsWith(objectOrigin) && request.resourceType() === 'fetch') objectFetches.push(request.url())
  })
  await page.addInitScript(() => {
    HTMLCanvasElement.prototype.getContext = (() => { throw new Error('远程流程应由国内节点制作海报') }) as typeof HTMLCanvasElement.prototype.getContext
  })
  await page.route((url) => url.pathname.startsWith('/api/'), async (route) => {
    const request = route.request()
    const path = new URL(request.url()).pathname
    let body: unknown
    if (path.startsWith('/api/activities/')) body = activity
    else if (path === '/api/session') body = { csrfToken: 'remote-csrf' }
    else if (path === '/api/styles') body = { items: [] }
    else if (path === '/api/generations') body = { items: [] }
    else if (path === '/api/artworks') body = { items: state.withdrawn ? [] : [artwork] }
    else if (path === '/api/artworks/remote-artwork' && !state.withdrawn) body = artwork
    else if (path.endsWith('/image')) {
      await route.fulfill({ status: state.withdrawn ? 404 : 302, headers: { Location: `${objectOrigin}/image.png?signature=display` } })
      return
    } else if (path.endsWith('/links')) {
      body = { expiresAt: new Date(Date.now() + 300000).toISOString(), urls: {
        original: `${objectOrigin}/original.png?signature=original`, display: `${objectOrigin}/image.png?signature=display`, thumbnail: `${objectOrigin}/image.png?signature=thumbnail`,
      } }
    } else if (path.endsWith('/poster') && !state.withdrawn) {
      if (request.method() === 'POST') {
        expect(request.headers()['x-csrf-token']).toBe('remote-csrf')
        expect(request.postDataJSON()).toEqual({})
        state.posts++
        state.started = true
      } else if (state.started) state.polls++
      if (state.fail && state.started) {
        await route.abort('internetdisconnected')
        return
      }
      body = state.ready ? { status: 'READY', url: `${objectOrigin}/poster.png?signature=poster`, expiresAt: new Date(Date.now() + 300000).toISOString() } : { status: 'PENDING' }
    } else {
      await route.fulfill({ status: 404, json: { code: 'NOT_FOUND', message: '作品当前不可访问', requestId: 'remote-test' } })
      return
    }
    await route.fulfill({ json: body })
  })
  await page.goto('/')
  await expect(page.locator('.artwork-card img')).toBeVisible()
  await expect.poll(() => page.locator('.artwork-card img').evaluate((node) => (node as HTMLImageElement).naturalWidth)).toBeGreaterThan(0)
  await page.locator('.artwork-card').click()
  await expect(page.getByTestId('generate-poster')).toBeEnabled()
  return { state, objectFetches }
}

for (const width of [1440, 390]) {
  test(`无CORS私有桶 ${width}px 支持作品展示和国内海报下载`, async ({ page }, testInfo) => {
    await page.setViewportSize({ width, height: 900 })
    const { state, objectFetches } = await remoteHome(page)
    await expect(page.locator('.poster-preview')).not.toHaveAttribute('crossorigin')
    await expect(page.locator('.poster-preview')).toHaveAttribute('referrerpolicy', 'no-referrer')
    const original = page.getByTestId('download-original')
    await expect(original).toHaveAttribute('href', `${objectOrigin}/original.png?signature=original`)
    await expect(original).not.toHaveAttribute('download')
    await page.getByTestId('generate-poster').click()
    await expect(page.getByTestId('generate-poster')).toBeDisabled()
    expect(state.posts).toBe(1)
    state.ready = true
    await expect(page.getByTestId('poster-ready-link')).toBeVisible()
    await expect(page.getByTestId('poster-ready-link')).toHaveAttribute('href', `${objectOrigin}/poster.png?signature=poster`)
    await expect(page.getByTestId('poster-ready-link')).not.toHaveAttribute('download')
    const popup = page.waitForEvent('popup')
    await page.getByTestId('poster-ready-link').click()
    const opened = await popup
    await expect(opened).toHaveURL(`${objectOrigin}/poster.png?signature=poster`)
    await opened.close()
    await expect(page.getByTestId('poster-status')).toContainText('已打开海报链接')
    expect(state.posts).toBe(1)
    expect(objectFetches).toEqual([])
    expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true)
    await page.locator('.poster-dialog').screenshot({ path: testInfo.outputPath(`remote-poster-${width}.png`) })
  })
}

test('关闭远程海报会停止轮询，撤展后迟到的结果保持不可见', async ({ page }) => {
  const { state } = await remoteHome(page)
  await page.getByTestId('generate-poster').click()
  await page.getByRole('button', { name: '关闭作品', exact: true }).click()
  await expect(page.getByRole('dialog')).toHaveCount(0)
  const before = state.polls
  await page.waitForTimeout(1800)
  expect(state.polls).toBe(before)
  await page.locator('.artwork-card').click()
  await expect(page.getByTestId('generate-poster')).toBeEnabled()
  await page.getByTestId('generate-poster').click()
  state.withdrawn = true
  state.ready = true
  await expect(page.getByRole('dialog')).toHaveCount(0)
  await expect(page.getByTestId('poster-ready-link')).toHaveCount(0)
})

test('远程查询中断只暂停本次海报，手动重试仍复用作品', async ({ page }) => {
  const { state, objectFetches } = await remoteHome(page)
  state.fail = true
  await page.getByTestId('generate-poster').click()
  await expect(page.getByRole('alert')).toContainText('海报查询已暂停')
  const before = state.polls
  await page.waitForTimeout(1800)
  expect(state.polls).toBe(before)
  state.fail = false
  state.ready = true
  await page.getByTestId('generate-poster').click()
  await expect(page.getByTestId('poster-ready-link')).toBeVisible()
  expect(state.posts).toBe(2)
  expect(objectFetches).toEqual([])
})

test('远程大屏预加载普通固定图片，失联后沿用已解码内容', async ({ page }) => {
  let offline = false
  const objectFetches: string[] = []
  page.on('request', (request) => {
    if (request.url().startsWith(objectOrigin) && request.resourceType() === 'fetch') objectFetches.push(request.url())
  })
  await page.addInitScript(() => localStorage.setItem('salon-screen-offline-seconds', '5'))
  await page.clock.install()
  await page.routeWebSocket(/\/ws(\?|$)/, () => {})
  await page.route((url) => url.pathname.startsWith('/api/'), async (route) => {
    if (offline) { await route.abort('internetdisconnected'); return }
    const path = new URL(route.request().url()).pathname
    let body: unknown = { ok: true }
    if (path.startsWith('/api/activities/')) body = activity
    else if (path === '/api/session') body = { csrfToken: 'screen-remote' }
    else if (path === '/api/screen/sync') body = { items: [{ ...artwork, displayMode: 'WALL' }], events: [], cursor: '0' }
    else if (path === '/api/screen/fallback') body = { items: [{ id: 'fixed', mediaMode: 'remote', imageUrl: `${objectOrigin}/fixed.png` }] }
    else if (path.endsWith('/image')) {
      await route.fulfill({ status: 302, headers: { Location: `${objectOrigin}/image.png` } })
      return
    }
    await route.fulfill({ json: body })
  })
  await page.goto('/screen')
  const fixed = page.locator('img[alt="预先检查的固定展览作品"]')
  await expect.poll(() => fixed.evaluate((node) => (node as HTMLImageElement).naturalWidth)).toBeGreaterThan(0)
  await expect(fixed).not.toBeVisible()
  offline = true
  await page.clock.fastForward(10000)
  await expect(fixed).toBeVisible()
  expect(await fixed.evaluate((node) => (node as HTMLImageElement).naturalWidth)).toBeGreaterThan(0)
  await expect(fixed).not.toHaveAttribute('crossorigin')
  expect(objectFetches).toEqual([])
})

test('后台显示节点诊断并通过已检查素材上传活动二维码', async ({ page }) => {
  let uploaded = false
  let saved: Record<string, unknown> | undefined
  await page.route((url) => url.pathname.startsWith('/api/'), async (route) => {
    const request = route.request()
    const path = new URL(request.url()).pathname
    let body: unknown = { items: [] }
    if (path === '/api/admin/session') body = { authenticated: true, csrfToken: 'remote-admin' }
    else if (path === '/api/admin/activities') body = { items: [activity] }
    else if (path.endsWith('/quota')) body = { activityId: activity.id, apiImageQuota: null, remaining: null, reserved: 0, available: null, quotaVersion: 1 }
    else if (path === '/api/admin/media/status') body = { mode: 'remote', reachable: true, posterSupported: true }
    else if (path === '/api/admin/pool' && request.method() === 'POST') {
      expect(request.headers()['x-csrf-token']).toBe('remote-admin')
      expect(request.headers()['content-type']).toContain('multipart/form-data')
      expect(request.postDataBuffer()?.toString()).toContain('name="checked"')
      uploaded = true
      body = { id: 'qr-asset', imageUrl: `${objectOrigin}/qr.png`, mediaMode: 'remote' }
    } else if (path === `/api/admin/activities/${activity.id}` && request.method() === 'PATCH') {
      saved = request.postDataJSON()
      body = activity
    }
    await route.fulfill({ json: body })
  })
  await page.goto('/admin')
  await page.getByText('存储与节点', { exact: true }).click()
  await expect(page.getByText('国内节点与私有对象存储', { exact: true })).toBeVisible()
  await expect(page.getByText('连接就绪', { exact: true })).toBeVisible()
  await expect(page.getByText('海报能力就绪', { exact: true })).toBeVisible()
  await page.getByText('活动', { exact: true }).click()
  await page.getByRole('button', { name: '编辑资料', exact: true }).click()
  await page.getByLabel('上传招新二维码', { exact: true }).setInputFiles(fileURLToPath(new URL('../../../fixtures/fallback/salon-1.png', import.meta.url)))
  await page.getByText('我已检查二维码内容及扫码目标，确认适合校园公共活动。', { exact: true }).click()
  await page.getByRole('button', { name: '上传二维码素材', exact: true }).click()
  await expect.poll(() => uploaded).toBe(true)
  await expect(page.getByText('已选二维码素材 qr-asset，保存活动资料后用于海报。')).toBeVisible()
  await page.getByRole('button', { name: '保存资料', exact: true }).click()
  await expect.poll(() => saved?.qrAssetId).toBe('qr-asset')
  expect(saved?.qrUrl).toBe('')
})

test('远程活动保留CDN二维码链接并用普通图片直接预览', async ({ page }) => {
  const cdnURL = `${objectOrigin}/existing-cdn-qr.png`
  const current = { ...activity, qrUrl: cdnURL, qrAssetId: '' }
  let saved: Record<string, unknown> | undefined
  let poolUploads = 0
  await page.route((url) => url.pathname.startsWith('/api/'), async (route) => {
    const request = route.request()
    const path = new URL(request.url()).pathname
    let body: unknown = { items: [] }
    if (path === '/api/admin/session') body = { authenticated: true, csrfToken: 'cdn-qr-admin' }
    else if (path === '/api/admin/activities') body = { items: [current] }
    else if (path.endsWith('/quota')) body = { activityId: activity.id, apiImageQuota: null, remaining: null, reserved: 0, available: null, quotaVersion: 1 }
    else if (path === '/api/admin/pool' && request.method() === 'POST') poolUploads++
    else if (path === `/api/admin/activities/${activity.id}` && request.method() === 'PATCH') { saved = request.postDataJSON(); body = current }
    await route.fulfill({ json: body })
  })
  await page.goto('/admin')
  const currentQR = page.getByAltText('当前活动招新二维码', { exact: true })
  await expect(currentQR).toHaveAttribute('src', cdnURL)
  await expect(currentQR).not.toHaveAttribute('crossorigin')
  await expect.poll(() => currentQR.evaluate((node) => (node as HTMLImageElement).naturalWidth)).toBeGreaterThan(0)
  await page.getByRole('button', { name: '编辑资料', exact: true }).click()
  await expect(page.getByLabel('招新二维码图片地址', { exact: true })).toHaveValue(cdnURL)
  await expect(page.getByAltText('招新二维码预览', { exact: true })).toHaveAttribute('src', cdnURL)
  await page.getByRole('button', { name: '保存资料', exact: true }).click()
  await expect.poll(() => saved?.qrUrl).toBe(cdnURL)
  expect(saved?.qrAssetId).toBe('')
  expect(poolUploads).toBe(0)
})
