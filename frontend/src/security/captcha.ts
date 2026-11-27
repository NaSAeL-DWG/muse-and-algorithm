import type { CaptchaConfig, CaptchaProof } from '../api/types'
import { requestCaptcha as requestTencentCaptcha } from './tencentCaptcha'
import { requestAliyunCaptcha } from './aliyunCaptcha'

// 公开配置固定供应商与版本，客户端票据与服务端同一配置快照绑定。
export async function requestCaptcha(config: CaptchaConfig, signal: AbortSignal): Promise<CaptchaProof | null> {
  if (!config.appId?.trim() || !['TENCENT', 'ALIYUN_PNVS'].includes(config.provider ?? 'TENCENT')) {
    throw new Error('安全验证暂时无法使用，请稍后再试或联系现场工作人员。')
  }
  const provider = config.provider ?? 'TENCENT'
  const proof = provider === 'ALIYUN_PNVS'
    ? await requestAliyunCaptcha(config.appId, signal)
    : await requestTencentCaptcha(config.appId, signal)
  return proof ? { ...proof, provider, configVersion: config.configVersion ?? 0 } : null
}
