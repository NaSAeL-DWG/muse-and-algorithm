import { expect, test, type Page } from '@playwright/test'
import { readFile } from 'node:fs/promises'

const artworkId = 'art_20261018214000.123456789_ABCDEFGHIJKLMNOPQRSTUVWXYZ'
const withdrawalReason = '画面含有活动之外的推广信息。\n请调整后重新创作。<b>这是纯文本说明</b>'
const activity = {
  id: 'layout-activity', name: '秋日灵感沙龙', description: '在校园里，收藏一片属于你的秋天。',
  status: 'OPEN', publicVisible: true, stateVersion: 1,
}
const artwork = {
  id: artworkId, activityId: activity.id, title: '秋天的图书馆与一束暖光',
  nickname: '银杏树下的同学', prompt: '午后的图书馆，银杏叶轻轻落在窗前。',
  status: 'APPROVED', source: 'AI', stateVersion: 1,
  imageUrl: '/fixture.png', thumbnailUrl: '/fixture.png',
}

// 网络边界使用固定内容，浏览器仍渲染真实首页、卡片和海报组件。
async function openHome(page: Page, galleryState = { count: 3 }) {
  let restored = false
  const image = await readFile(new URL('../../../fixtures/fallback/salon-1.png', import.meta.url))
  await page.route('**/fixture.png', (route) => route.fulfill({ contentType: 'image/png', body: image }))
  await page.route((url) => url.pathname.startsWith('/api/'), async (route) => {
    const pathname = new URL(route.request().url()).pathname
    let body: unknown
    if (pathname.startsWith('/api/activities/')) body = activity
    else if (pathname === '/api/captcha/config') body = { enabled: false }
    else if (pathname === '/api/session') body = { csrfToken: 'layout-test' }
    else if (pathname === '/api/styles') body = { items: [{ id: 'ink', name: '国风水墨', description: '墨色与留白，收藏东方诗意。', aspectRatio: '1:1', enabled: true }] }
    else if (pathname === '/api/generations') body = { items: [{
      id: 'my-job', activityId: activity.id, status: 'SUCCEEDED', stage: 'DONE',
      artworkStatus: restored ? 'APPROVED' : 'WITHDRAWN',
      withdrawalReason: restored ? undefined : withdrawalReason,
      artwork: restored ? artwork : undefined,
      nickname: artwork.nickname, prompt: artwork.prompt, createdAt: '2026-10-18T10:00:00Z',
    }] }
    else if (pathname === '/api/artworks') body = { items: [artwork, { ...artwork, id: `${artworkId}2`, title: '林间的小小音乐会' }, { ...artwork, id: `${artworkId}3`, title: '写给秋天的一封信' }].slice(0, galleryState.count) }
    else if (pathname.startsWith('/api/artworks/')) body = artwork
    else { await route.fulfill({ status: 404, json: { message: '未配置的测试接口' } }); return }
    await route.fulfill({ json: body })
  })
  await page.goto('/')
  await expect(page.locator('.artwork-card')).toHaveCount(3)
  await page.evaluate(() => document.fonts.ready)
  await page.locator('.artwork-card').last().scrollIntoViewIfNeeded()
  await page.evaluate(() => Promise.all(
    Array.from(document.querySelectorAll<HTMLImageElement>('.artwork-card img'), (image) => image.decode()),
  ))
  await page.evaluate(() => scrollTo(0, 0))
  return () => { restored = true }
}

test('完整馆藏编号在手机、平板和桌面卡片内换行', async ({ page }, testInfo) => {
  await openHome(page)
  for (const width of [320, 390, 768, 1024, 1440]) {
    await page.setViewportSize({ width, height: 900 })
    const measurements = await page.locator('.artwork-card').evaluateAll((cards) => cards.map((card) => {
      const bounds = card.getBoundingClientRect()
      const caption = card.querySelector('.artwork-caption')!
      const range = document.createRange()
      range.selectNodeContents(caption)
      return {
        fits: [...range.getClientRects()].every((rect) => rect.left >= bounds.left && rect.right <= bounds.right),
        scrollFits: card.scrollWidth <= card.clientWidth,
      }
    }))
    expect.soft(measurements.every((value) => value.fits && value.scrollFits), `${width}px 卡片文本应完整留在卡片内`).toBe(true)
    await expect(page.locator('.artwork-caption').first()).toContainText(artworkId)
    expect.soft(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), `${width}px 页面应无横向溢出`).toBe(true)
  }
  await page.screenshot({ path: testInfo.outputPath('home-desktop.png'), fullPage: true })
  await page.setViewportSize({ width: 390, height: 844 })
  await page.screenshot({ path: testInfo.outputPath('home-mobile.png'), fullPage: true })
})

test('作品图与海报操作在桌面和手机上同宽同高', async ({ page }, testInfo) => {
  await openHome(page)
  await page.locator('.artwork-card').first().click()
  // 等待打开过渡结束，再比较两个操作的最终布局尺寸。
  await expect(page.locator('.artwork-dialog-enter-active')).toHaveCount(0)
  for (const width of [320, 390, 768, 1440]) {
    await page.setViewportSize({ width, height: 900 })
    const save = await page.getByRole('link', { name: '保存作品图', exact: true }).boundingBox()
    const make = await page.getByRole('button', { name: '制作收藏海报', exact: true }).boundingBox()
    expect.soft(Math.abs(save!.width - make!.width), `${width}px 操作宽度`).toBeLessThanOrEqual(1)
    expect.soft(Math.abs(save!.height - make!.height), `${width}px 操作高度`).toBeLessThanOrEqual(1)
  }
  await page.locator('.poster-dialog').screenshot({ path: testInfo.outputPath('artwork-dialog.png') })
  await page.getByRole('button', { name: '制作收藏海报', exact: true }).click()
  await expect(page.getByRole('link', { name: '保存海报', exact: true })).toBeVisible()
  const save = await page.getByRole('link', { name: '保存作品图', exact: true }).boundingBox()
  const poster = await page.getByRole('link', { name: '保存海报', exact: true }).boundingBox()
  expect(Math.abs(save!.width - poster!.width)).toBeLessThanOrEqual(1)
  expect(Math.abs(save!.height - poster!.height)).toBeLessThanOrEqual(1)
  await page.keyboard.press('Escape')
  await expect(page.getByRole('dialog')).toHaveCount(0)
})

test('作者在最新结果和创作记录中看到纯文本撤展原因，恢复后自动清除', async ({ page }) => {
  const restore = await openHome(page)
  await page.getByRole('button', { name: /我的创作记录/ }).click()
  for (const selector of ['.latest-result', '.job-item']) {
    await expect(page.locator(selector)).toContainText(`撤展原因：${withdrawalReason}`)
    await expect(page.locator(`${selector} b`)).toHaveCount(0)
    await expect(page.locator(`${selector} img`)).toHaveCount(0)
  }
  restore()
  await expect(page.locator('.latest-result')).toContainText('作品已收录', { timeout: 6000 })
  for (const selector of ['.latest-result', '.job-item']) {
    await expect(page.locator(selector)).not.toContainText('撤展原因：')
  }
})

test('作品详情开关具有过渡，撤展卡片先隐藏内容再退场', async ({ page }) => {
  await page.emulateMedia({ reducedMotion: 'no-preference' })
  await page.clock.install()
  const galleryState = { count: 3 }
  await openHome(page, galleryState)
  await page.locator('.artwork-card').first().click()
  const backdrop = page.locator('.dialog-backdrop')
  await expect(backdrop).toHaveClass(/artwork-dialog-enter-active/)
  expect(await backdrop.evaluate((el) => getComputedStyle(el).transitionDuration)).toBe('0.24s')
  await page.getByRole('button', { name: '关闭作品', exact: true }).click()
  await expect(backdrop).toHaveClass(/artwork-dialog-leave-active/)
  await expect(backdrop).toHaveAttribute('inert', '')
  await expect(backdrop).toHaveCount(0)
  galleryState.count = 0
  await page.clock.fastForward(15000)
  const leaving = page.locator('.gallery-card-leave-active')
  await expect(leaving).toHaveCount(3)
  expect(await leaving.first().locator('img').evaluate((el) => getComputedStyle(el).visibility)).toBe('hidden')
  await expect(leaving.first()).toHaveAttribute('inert', '')
  await expect(page.locator('.artwork-card')).toHaveCount(0)
  await expect(page.locator('.empty-gallery')).toBeVisible()
  galleryState.count = 3
  await page.clock.fastForward(15000)
  await expect(page.locator('.gallery-card-enter-active')).toHaveCount(3)
  await expect(page.locator('.artwork-card').first()).not.toHaveAttribute('inert', '')
})

test('减少动效模式直接开关详情，页脚版权和官网入口在窄屏可用', async ({ page }, testInfo) => {
  await page.emulateMedia({ reducedMotion: 'reduce' })
  await page.setViewportSize({ width: 320, height: 900 })
  await openHome(page)
  await page.locator('.artwork-card').first().click()
  expect(await page.locator('.dialog-backdrop').evaluate((el) => getComputedStyle(el).transitionDuration)).toBe('0s')
  await page.keyboard.press('Escape')
  await expect(page.getByRole('dialog')).toHaveCount(0)
  const footer = page.locator('.salon-footer')
  await expect(footer).toContainText('© 2026 HUBU Internet Application Association | Powered by Dynamic Creative Center(Studio)')
  const website = footer.getByRole('link', { name: '湖北大学互联网应用协会官网（新窗口打开）' })
  await expect(website).toHaveAttribute('href', 'https://www.hubuiaa.tech')
  await expect(website).toHaveAttribute('target', '_blank')
  await expect(website).toHaveAttribute('rel', 'noopener noreferrer')
  await website.scrollIntoViewIfNeeded()
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true)
  await footer.screenshot({ path: testInfo.outputPath('footer-mobile.png') })
})
