import type { Activity } from './types.ts'
import type { components } from './schema'
export type { Activity } from './types'
type ApiErrorBody = components['schemas']['ApiError']

export class ApiError extends Error {
  readonly status: number
  readonly body: ApiErrorBody
  constructor(status: number, body: ApiErrorBody) {
    super(body.message)
    this.status = status
    this.body = body
    this.name = 'ApiError'
  }
}

// 统一通过同域 API 访问，凭据由浏览器保管。
export async function getActivity(
  activityId: string | undefined,
  signal: AbortSignal,
): Promise<Activity> {
  const path = activityId ? encodeURIComponent(activityId) : 'current'
  return api<Activity>(`/activities/${path}`, { signal })
}

let participantToken = ''
let adminToken = ''
let sessionRequest: Promise<void> | undefined

// Cookie 只由浏览器管理，CSRF 令牌仅保存在当前页面内存中。
export async function ensureSession(signal?: AbortSignal): Promise<void> {
  if (participantToken) return
  sessionRequest ??= api<{ csrfToken: string }>('/session', { method: 'POST', signal })
    .then((value) => {
      participantToken = value.csrfToken
    })
    .finally(() => {
      sessionRequest = undefined
    })
  return sessionRequest
}

export function setAdminToken(value: string): void {
  adminToken = value
}

type RequestOptions = Omit<RequestInit, 'body'> & {
  body?: unknown
  admin?: boolean
  idempotencyKey?: string
}

export async function api<T>(
  path: string,
  options: RequestOptions = {},
): Promise<T> {
  const { body, admin, idempotencyKey, ...init } = options
  const headers = new Headers(init.headers)
  if (body !== undefined && !(body instanceof FormData))
    headers.set('Content-Type', 'application/json')
  if (init.method && !['GET', 'HEAD'].includes(init.method)) {
    const token = admin ? adminToken : participantToken
    if (token) headers.set('X-CSRF-Token', token)
  }
  if (idempotencyKey) headers.set('Idempotency-Key', idempotencyKey)
  const response = await fetch(`/api${path}`, {
    ...init,
    headers,
    credentials: 'same-origin',
    body:
      body === undefined
        ? undefined
        : body instanceof FormData
          ? body
          : JSON.stringify(body),
  })
  if (!response.ok) {
    if (admin && response.status === 401 && path !== '/admin/login') {
      setAdminToken('')
      window.dispatchEvent(new Event('salon:admin-expired'))
    }
    const fallback = {
      code: 'HTTP_ERROR',
      message: '服务暂时无法响应，请稍后重试。',
      requestId: response.headers.get('X-Request-ID') ?? '',
    }
    const error = (await response.json().catch(() => fallback)) as ApiErrorBody
    throw new ApiError(response.status, error)
  }
  if (response.status === 204) return undefined as T
  return response.json() as Promise<T>
}

export function errorMessage(error: unknown): string {
  if (error instanceof ApiError) {
    const conflict =
      error.body.code === 'VERSION_CONFLICT'
        ? '页面中的版本已更新，请刷新后重新操作。'
        : error.message
    return error.body.requestId
      ? `${conflict}（服务编号 ${error.body.requestId}）`
      : conflict
  }
  return error instanceof Error ? error.message : '连接暂时中断，请稍后重试。'
}

// 后台补充诊断字段；源错误由后端先脱敏，作为纯文本展示。
export function adminErrorMessage(error: unknown): string {
  const message = errorMessage(error)
  if (!(error instanceof ApiError)) return message
  const lines = [message, `接口状态：HTTP ${error.status} · ${error.body.code}`]
  const details = error.body.details
  if (details?.upstreamStatus) lines.push(`上游状态：HTTP ${details.upstreamStatus}`)
  if (details?.upstreamCode) lines.push(`上游错误码：${details.upstreamCode}`)
  if (details?.upstreamType) lines.push(`上游错误类型：${details.upstreamType}`)
  if (details?.upstreamRequestId) lines.push(`上游请求编号：${details.upstreamRequestId}`)
  if (details?.sourceMessage) lines.push(`源错误信息：${details.sourceMessage}`)
  return lines.join('\n')
}
