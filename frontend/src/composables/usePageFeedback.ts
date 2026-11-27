import { computed, ref } from 'vue'
import { errorMessage } from '../api/client.ts'

export function usePageFeedback() {
  const actionError = ref('')
  const pollingError = ref('')
  const message = computed(() => actionError.value || pollingError.value)

  // 后台同步只维护网络提示；提交或输入错误由用户下一次操作清理。
  async function poll<T>(operation: () => Promise<T>): Promise<T | undefined> {
    try {
      const result = await operation()
      pollingError.value = ''
      return result
    } catch (error) {
      pollingError.value = errorMessage(error)
    }
  }

  function reset() {
    actionError.value = ''
    pollingError.value = ''
  }

  return { actionError, pollingError, message, poll, reset }
}
