import type { components } from './schema'

export type CaptchaProvider = components['schemas']['CaptchaProvider']
export type CaptchaConfig = components['schemas']['CaptchaConfig']
export type CaptchaProof = components['schemas']['CaptchaProof']
export type CaptchaSettings = components['schemas']['AdminCaptchaConfig']
export type CaptchaSettingsInput = components['schemas']['CaptchaConfigInput']
export type CaptchaRecord = components['schemas']['CaptchaRecord']
export type CaptchaStats = components['schemas']['CaptchaStats']

export function captchaProviderLabel(provider: string): string {
  return provider === 'ALIYUN_PNVS' ? '阿里云图形认证' : '腾讯云验证码'
}

export function captchaResultLabel(result: string): string {
  return ({ PASSED: '通过', REJECTED: '拒绝', ERROR: '服务异常', BLOCKED: '入口拦截' } as Record<string, string>)[result] ?? result
}
