import type { components } from './schema'

export type MediaMode = 'local' | 'remote'
export type Activity = components['schemas']['Activity'] & {
  mediaMode?: MediaMode
  qrAssetId?: string
}
export type ActivityQuota = components['schemas']['ActivityQuota']
export type GenerationAccepted = components['schemas']['GenerationAccepted']
export type Style = components['schemas']['Style']
export type Artwork = components['schemas']['Artwork'] & {
  mediaMode?: MediaMode
  originalUrl?: string
}
export type Job = components['schemas']['Job']
export type PublicationEvent = components['schemas']['Event']
export type ScreenSync = components['schemas']['ScreenSync']
export type PoolImage = components['schemas']['PoolImage'] & { mediaMode?: MediaMode }
export type ModerationRecord = components['schemas']['ModerationRun']

export type { CaptchaConfig, CaptchaProof } from './captcha'

export type RuntimeLogEntry = components['schemas']['RuntimeLogEntry']
export type RuntimeLogPage = components['schemas']['RuntimeLogPage']
export type RuntimeLogConfig = components['schemas']['RuntimeLogConfig']

export interface ListResult<T> {
  items: T[]
  nextCursor?: string
}

export interface MediaLinks {
  expiresAt: string
  urls: { original: string; display: string; thumbnail: string }
}

export interface RemotePoster {
  status: 'PENDING' | 'READY' | 'ERROR'
  url?: string
  expiresAt?: string
  errorCode?: string
}

export interface MediaStatus {
  mode: MediaMode
  reachable: boolean
  code?: string
  posterSupported: boolean
}

export function publishedPayload(event: PublicationEvent): Artwork | undefined {
  const payload = event.payload
  if (
    'status' in payload &&
    payload.status === 'APPROVED' &&
    payload.id === event.artworkId
  )
    return payload as Artwork
}

export function jobFinished(job: Job): boolean {
  return (
    ['SUCCEEDED', 'DENIED', 'ERROR'].includes(job.status) &&
    !(
      job.status === 'SUCCEEDED' &&
      (job.artworkStatus === 'PENDING' ||
        job.artwork?.status === 'PENDING' ||
        job.stage === 'IMAGE_AI')
    )
  )
}

export function jobLabel(job: Job): string {
  if (
    job.artworkStatus === 'PENDING' ||
    job.artwork?.status === 'PENDING' ||
    job.stage === 'OUTPUT' ||
    job.stage === 'IMAGE_AI'
  )
    return '画作内容检查中'
  if (job.artworkStatus === 'WITHDRAWN' || job.artwork?.status === 'WITHDRAWN')
    return '作品已撤展'
  if (
    job.artworkStatus === 'DENIED' ||
    job.artwork?.status === 'DENIED' ||
    job.status === 'DENIED'
  )
    return '内容暂未通过'
  if (job.artworkStatus === 'ERROR' || job.artwork?.status === 'ERROR')
    return '画作检查调用失败'
  if (job.status === 'SUCCEEDED') return '作品已收录'
  if (job.status === 'CHECKING_INPUT') return '文字内容检查中'
  if (job.status === 'GENERATING') return '正在绘制你的想象'
  if (job.status === 'UNKNOWN') return '绘图结果正在确认'
  if (job.status === 'ERROR')
    return job.errorCode === 'MODERATION_ERROR'
      ? '内容检查调用失败'
      : '本次创作调用失败'
  return '等待画笔就绪'
}

export function displayLabel(mode?: string): string {
  if (mode === 'WALL') return '作品已直接加入现场画墙'
  if (mode === 'REVEAL') return '作品已在现场独立揭幕'
  return '作品已进入馆藏，等待现场展示'
}
