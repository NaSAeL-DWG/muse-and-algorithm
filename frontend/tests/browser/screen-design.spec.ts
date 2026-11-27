import { expect, test, type WebSocketRoute } from '@playwright/test'
import { readFile } from 'node:fs/promises'

for (const viewport of [{ width: 1920, height: 1080 }, { width: 390, height: 844 }]) {
  test(`大屏 ${viewport.width}px 展厅与揭幕分区、撤展同步和关闭动效`, async ({ page }, testInfo) => {
    await page.setViewportSize(viewport)
    const activity = { id: 'screen-design', name: '缪斯与算法 · 秋日校园数字艺术沙龙', status: 'OPEN', publicVisible: true }
    const items = Array.from({ length: 18 }, (_, index) => ({
      id: `art-${index}`, activityId: activity.id, status: 'APPROVED', stateVersion: 1,
      title: ['暮色里的圆舞曲', '林间的风与几何', '写给秋天的邀请笺'][index % 3],
      nickname: '校园创作者', source: 'AI', displayMode: 'WALL',
      imageUrl: `/design-image-${index % 3 + 1}.png`, thumbnailUrl: `/design-image-${index % 3 + 1}.png`,
    }))
    const latest = { ...items[0], id: 'new-artwork', title: '银杏叶把午后写成一首诗', displayMode: 'QUEUED' }
    for (const index of [1, 2, 3]) {
      const image = await readFile(new URL(`../../../fixtures/fallback/salon-${index}.png`, import.meta.url))
      await page.route(`**/design-image-${index}.png`, (route) => route.fulfill({ contentType: 'image/png', body: image }))
    }
    let socket: WebSocketRoute | undefined
    await page.routeWebSocket(/\/ws(\?|$)/, (connection) => { socket = connection })
    await page.route((url) => url.pathname.startsWith('/api/'), async (route) => {
      const pathname = new URL(route.request().url()).pathname
      let body: unknown = { ok: true }
      if (pathname.startsWith('/api/activities/')) body = activity
      else if (pathname === '/api/session') body = { csrfToken: 'screen-design-test' }
      else if (pathname === '/api/screen/sync') body = { items, events: [], cursor: '0' }
      else if (pathname === '/api/screen/fallback') body = { items: [] }
      else if (pathname === '/api/artworks/new-artwork') body = latest
      await route.fulfill({ json: body })
    })
    await page.goto('/screen')
    await expect(page.locator('.screen-wall figure')).toHaveCount(18)
    await page.evaluate(() => document.fonts.ready)
    await page.evaluate(() => Promise.all(Array.from(document.querySelectorAll<HTMLImageElement>('.screen-wall img'), (image) => image.decode())))
    await expect.poll(() => Boolean(socket)).toBe(true)
    await page.getByRole('button', { name: '动效开启', exact: true }).click()
    await expect(page.locator('.screen-gallery')).toHaveClass(/motion-off/)
    expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true)
    await page.screenshot({ path: testInfo.outputPath('screen-wall.png'), fullPage: true })
    socket!.send(JSON.stringify({
      eventId: '1', type: 'artwork:published', activityId: activity.id,
      artworkId: latest.id, stateVersion: 1, payload: latest,
    }))
    await expect(page.locator('.reveal-stage')).toBeVisible()
    const header = await page.locator('.screen-header').boundingBox()
    const reveal = await page.locator('.reveal-stage').boundingBox()
    const footer = await page.locator('.screen-footer').boundingBox()
    expect(reveal!.y).toBeGreaterThanOrEqual(header!.y + header!.height)
    expect(reveal!.y + reveal!.height).toBeLessThanOrEqual(footer!.y + 1)
    expect(reveal!.width).toBeLessThanOrEqual(viewport.width)
    await expect(page.locator('.reveal-stage img')).toBeVisible()
    await page.screenshot({ path: testInfo.outputPath('screen-reveal.png'), fullPage: true })
    socket!.send(JSON.stringify({
      eventId: '2', type: 'artwork:removed', activityId: activity.id,
      artworkId: latest.id, stateVersion: 2, payload: {},
    }))
    await expect(page.locator('.reveal-stage')).toHaveCount(0)
    await expect(page.locator('.screen-wall figure')).toHaveCount(18)
  })
}
