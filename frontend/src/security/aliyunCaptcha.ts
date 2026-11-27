import type { CaptchaProof } from '../api/types'

interface AliyunResult {
  lot_number: string
  captcha_output: string
  pass_token: string
  gen_time: string
}

interface AliyunInstance {
  onNextReady(callback: () => void): AliyunInstance
  onSuccess(callback: () => void): AliyunInstance
  onClose(callback: () => void): AliyunInstance
  onError(callback: () => void): AliyunInstance
  showCaptcha(): void
  getValidate(): AliyunResult | false
  destroy(): void
}

type AliyunInitializer = (
  options: { captchaId: string; product: 'bind'; language: 'zho'; https: true },
  callback: (instance: AliyunInstance) => void,
) => void

declare global {
  interface Window {
    initAlicom4?: AliyunInitializer
  }
}

const scriptUrl = '/vendor/aliyun-captcha/ct4.js'

function abortError(): DOMException {
  return new DOMException('验证码验证已取消。', 'AbortError')
}

// 使用站点托管的官方 SDK；加载失败时释放脚本，允许用户重新发起挑战。
function loadCaptcha(signal: AbortSignal): Promise<AliyunInitializer> {
  if (signal.aborted) return Promise.reject(abortError())
  if (window.initAlicom4) return Promise.resolve(window.initAlicom4)
  return new Promise((resolve, reject) => {
    const script = document.createElement('script')
    script.src = scriptUrl
    script.async = true
    const cleanup = () => {
      window.clearTimeout(timeout)
      signal.removeEventListener('abort', onAbort)
      script.onload = null
      script.onerror = null
    }
    const fail = (error: Error) => {
      cleanup()
      script.remove()
      reject(error)
    }
    const onAbort = () => fail(abortError())
    const timeout = window.setTimeout(() => fail(new Error('安全验证加载超时，请再次提交重试。')), 12000)
    script.onload = () => {
      if (!window.initAlicom4) {
        fail(new Error('安全验证加载失败，请再次提交重试。'))
        return
      }
      cleanup()
      resolve(window.initAlicom4)
    }
    script.onerror = () => fail(new Error('安全验证加载失败，请检查网络后再次提交。'))
    signal.addEventListener('abort', onAbort, { once: true })
    document.head.appendChild(script)
  })
}

// 挑战结果只交给当前请求；成功、关闭、超时和页面离开均销毁 SDK 实例。
export async function requestAliyunCaptcha(appId: string, signal: AbortSignal): Promise<CaptchaProof | null> {
  const initialize = await loadCaptcha(signal)
  if (signal.aborted) throw abortError()
  return new Promise((resolve, reject) => {
    let instance: AliyunInstance | undefined
    let finished = false
    let shown = false
    const cleanup = () => {
      window.clearTimeout(timeout)
      signal.removeEventListener('abort', onAbort)
      instance?.destroy()
    }
    const finish = (proof: CaptchaProof | null, error?: Error) => {
      if (finished) return
      finished = true
      cleanup()
      if (error) reject(error)
      else resolve(proof)
    }
    const onAbort = () => finish(null, abortError())
    const timeout = window.setTimeout(() => finish(null, new Error('安全验证已超时，请再次提交重试。')), 120000)
    signal.addEventListener('abort', onAbort, { once: true })
    try {
      initialize({ captchaId: appId, product: 'bind', language: 'zho', https: true }, (value) => {
        if (finished) {
          value.destroy()
          return
        }
        instance = value
        value.onSuccess(() => {
          if (finished) return
          const result = value.getValidate()
          if (!result || ![result.lot_number, result.captcha_output, result.pass_token, result.gen_time].every((item) => typeof item === 'string' && item.trim())) {
            finish(null, new Error('安全验证暂时未完成，请再次提交重试。'))
            return
          }
          finish({ lotNumber: result.lot_number, captchaOutput: result.captcha_output, passToken: result.pass_token, genTime: result.gen_time })
        })
        value.onClose(() => finish(null))
        value.onError(() => finish(null, new Error('安全验证暂时未完成，请再次提交重试。')))
        value.onNextReady(() => {
          if (finished || shown) return
          shown = true
          try { value.showCaptcha() }
          catch { finish(null, new Error('安全验证启动失败，请再次提交重试。')) }
        })
      })
    } catch {
      finish(null, new Error('安全验证启动失败，请再次提交重试。'))
    }
  })
}
