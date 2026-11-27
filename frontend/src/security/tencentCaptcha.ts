import type { CaptchaProof } from '../api/types'

interface CaptchaResult {
  ret: number
  ticket?: string | null
  randstr?: string | null
  errorCode?: number
}

interface CaptchaInstance {
  show(): void
  destroy(): void
}

type CaptchaConstructor = new (
  appId: string,
  callback: (result: CaptchaResult) => void,
  options: { userLanguage: 'zh-cn' },
) => CaptchaInstance

declare global {
  interface Window {
    TencentCaptcha?: CaptchaConstructor
  }
}

const scriptUrl = 'https://turing.captcha.qcloud.com/TJCaptcha.js'
const scriptTimeout = 12000
const challengeTimeout = 120000

function abortError(): DOMException {
  return new DOMException('验证码验证已取消。', 'AbortError')
}

// 仅在提交需要验证时加载官方脚本，失败或取消后释放本次加载以便重试。
function loadCaptcha(signal: AbortSignal): Promise<CaptchaConstructor> {
  if (signal.aborted) return Promise.reject(abortError())
  if (window.TencentCaptcha) return Promise.resolve(window.TencentCaptcha)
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
    const timeout = window.setTimeout(
      () => fail(new Error('安全验证加载超时，请再次提交重试。')),
      scriptTimeout,
    )
    script.onload = () => {
      if (!window.TencentCaptcha) {
        fail(new Error('安全验证加载失败，请再次提交重试。'))
        return
      }
      cleanup()
      resolve(window.TencentCaptcha)
    }
    script.onerror = () => fail(new Error('安全验证加载失败，请检查网络后再次提交。'))
    signal.addEventListener('abort', onAbort, { once: true })
    document.head.appendChild(script)
  })
}

// 票据仅返回给当前提交；取消、超时和离开页面均会关闭验证码实例。
export async function requestCaptcha(
  appId: string,
  signal: AbortSignal,
): Promise<CaptchaProof | null> {
  const TencentCaptcha = await loadCaptcha(signal)
  if (signal.aborted) throw abortError()
  return new Promise((resolve, reject) => {
    let instance: CaptchaInstance | undefined
    let finished = false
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
    const timeout = window.setTimeout(
      () => finish(null, new Error('安全验证已超时，请再次提交重试。')),
      challengeTimeout,
    )
    signal.addEventListener('abort', onAbort, { once: true })
    try {
      instance = new TencentCaptcha(appId, (result) => {
        if (result.ret === 2) {
          finish(null)
          return
        }
        const ticket = result.ticket?.trim()
        const randstr = result.randstr?.trim()
        // 容灾票据仍需阻止提交，防止第三方异常绕过服务端人机校验。
        if (
          result.ret !== 0 || !ticket || !randstr ||
          ticket.startsWith('trerror_') || (result.errorCode !== undefined && result.errorCode !== 0)
        ) {
          finish(null, new Error('安全验证暂时未完成，请再次提交重试。'))
          return
        }
        finish({ ticket, randstr })
      }, { userLanguage: 'zh-cn' })
      if (finished) instance.destroy()
      else instance.show()
    } catch {
      finish(null, new Error('安全验证启动失败，请再次提交重试。'))
    }
  })
}
