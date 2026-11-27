import assert from 'node:assert/strict'
import { test } from 'node:test'
import { usePageFeedback } from '../src/composables/usePageFeedback.ts'

test('轮询网络错误在下一次同步成功后自动清除', async () => {
  const feedback = usePageFeedback()
  await feedback.poll(async () => {
    throw new Error('服务暂时无法响应')
  })
  assert.equal(feedback.message.value, '服务暂时无法响应')
  await feedback.poll(async () => ({ items: [] }))
  assert.equal(feedback.pollingError.value, '')
  assert.equal(feedback.message.value, '')
})

test('成功轮询保留提交业务错误，网络错误不会覆盖提交说明', async () => {
  const feedback = usePageFeedback()
  feedback.actionError.value = '当前排队人数较多，请稍后再试'
  await feedback.poll(async () => {
    throw new Error('连接中断')
  })
  assert.equal(feedback.message.value, '当前排队人数较多，请稍后再试')
  await feedback.poll(async () => ({ items: [] }))
  assert.equal(feedback.pollingError.value, '')
  assert.equal(feedback.message.value, '当前排队人数较多，请稍后再试')
})
