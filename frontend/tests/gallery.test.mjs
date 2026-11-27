import assert from 'node:assert/strict'
import { test } from 'node:test'
import { jobFinished, jobLabel } from '../src/api/types.ts'
import {
  createGallery,
  applyEvent,
  applySnapshot,
  MAX_WALL_ITEMS,
} from '../src/realtime/gallery.ts'

const artwork = (id, version = 1) => ({
  id,
  stateVersion: version,
  status: 'APPROVED',
})
const event = (id, type = 'artwork:published', version = 1) => ({
  eventId: `event-${id}-${type}-${version}`,
  artworkId: id,
  type,
  stateVersion: version,
  payload: artwork(id, version),
})

test('图片已生成且后审仍在执行时，匿名任务保持处理中并隐藏图片', () => {
  const job = { status: 'SUCCEEDED', stage: 'IMAGE_AI' }
  assert.equal(jobFinished(job), false)
  assert.equal(jobLabel(job), '画作内容检查中')
  assert.equal(jobFinished({ ...job, stage: 'DONE' }), true)
})

test('撤展的任务不含私有作品时仍能准确显示状态', () => {
  const job = { status: 'SUCCEEDED', stage: 'DONE', artworkStatus: 'WITHDRAWN' }
  assert.equal(jobFinished(job), true)
  assert.equal(jobLabel(job), '作品已撤展')
})

test('服务端已选择直接入墙的发布事件保持展示方式一致', () => {
  const state = createGallery()
  const publication = event('direct')
  publication.payload.displayMode = 'WALL'
  assert.equal(applyEvent(state, publication), 'WALL')
  assert.equal(state.queue.length, 0)
  assert.equal(state.items[0].id, 'direct')
})

test('撤展立即清理当前揭幕、排队和画墙，旧发布不能重新展示', () => {
  const state = createGallery()
  state.items = [artwork('a')]
  state.current = artwork('a')
  state.queue = [artwork('a'), artwork('b')]
  applyEvent(state, event('a', 'artwork:removed', 2))
  assert.equal(state.current, null)
  assert.deepEqual(
    state.queue.map((item) => item.id),
    ['b'],
  )
  assert.equal(state.items.length, 0)
  assert.equal(applyEvent(state, event('a')), undefined)
})

test('重复事件幂等，预计等待超过两分钟的作品直接入墙', () => {
  const state = createGallery()
  applyEvent(state, event('a'))
  applyEvent(state, event('a'))
  assert.equal(state.queue.length, 1)
  for (let index = 0; index < 21; index++) applyEvent(state, event(`b${index}`))
  assert.equal(state.queue.length, 21)
  assert.equal(state.items.length, 1)
})

test('快照只保留可发布作品并限制DOM数量', () => {
  const state = createGallery()
  state.current = artwork('gone')
  state.queue = [artwork('gone')]
  applySnapshot(state, [
    ...Array.from({ length: 100 }, (_, index) => artwork(String(index))),
    { id: 'private', status: 'DENIED' },
  ])
  assert.equal(state.items.length, MAX_WALL_ITEMS)
  assert.equal(state.current, null)
  assert.equal(state.queue.length, 0)
  assert.equal(
    state.items.some((item) => item.id === 'private'),
    false,
  )
})

test('重连快照恢复尚未揭幕的队列并将过量积压直接入墙', () => {
  const state = createGallery()
  const overflow = applySnapshot(
    state,
    Array.from({ length: 25 }, (_, index) => ({
      ...artwork(String(index)),
      displayMode: 'QUEUED',
    })),
  )
  assert.equal(state.queue.length, 21)
  assert.equal(overflow.length, 4)
  assert.equal(state.items.length, 4)
})
