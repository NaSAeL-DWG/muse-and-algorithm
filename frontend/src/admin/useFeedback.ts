import { ref } from 'vue'
import { adminErrorMessage } from '../api/client'

export function useFeedback() {
  const busy = ref(false)
  const feedback = ref('')
  const failed = ref(false)
  async function run<T>(
    action: () => Promise<T>,
    success = '',
  ): Promise<T | undefined> {
    busy.value = true
    feedback.value = ''
    failed.value = false
    try {
      const result = await action()
      feedback.value = success
      return result
    } catch (error) {
      failed.value = true
      feedback.value = adminErrorMessage(error)
      return undefined
    } finally {
      busy.value = false
    }
  }
  return { busy, feedback, failed, run }
}
