import { message } from 'ant-design-vue'
import { i18n } from './i18n'
import { store } from './store'
import type {
  AuditEntry,
  DashboardSite,
  Device,
  Group,
  IssueResponse,
  Me,
  Meta,
  Role,
  SettingsView,
  TrafficView,
  UserRow,
  Visibility
, SyncJob} from './types'

export class ApiError extends Error {
  readonly status: number
  readonly code: string
  constructor(status: number, code: string, msg: string) {
    super(msg)
    this.status = status
    this.code = code
  }
}

type Method = 'GET' | 'POST' | 'PUT' | 'PATCH' | 'DELETE'

interface ReqOpts {
  /** 为 true 时不弹错误提示（用于后台轮询等场景），仍会抛出异常 */
  silent?: boolean
}

interface ApiErrorBody {
  error?: { code?: string; message?: string }
}

/** 展示消息：优先前端 errors.<code> 字典（随语言切换），其次服务端 message，最后 HTTP 状态 */
function displayMsg(code: string, serverMsg: string | undefined, status: number): string {
  const { t, te } = i18n.global
  if (te(`errors.${code}`)) return t(`errors.${code}`)
  return serverMsg || t('errors.http', { status })
}

async function request<T>(method: Method, path: string, body?: unknown, opts: ReqOpts = {}): Promise<T> {
  const headers: Record<string, string> = {}
  if (method !== 'GET') headers['X-CSRF'] = '1'
  if (body !== undefined) headers['Content-Type'] = 'application/json'

  let res: Response
  try {
    res = await fetch(path, {
      method,
      headers,
      body: body === undefined ? undefined : JSON.stringify(body),
      credentials: 'same-origin'
    })
  } catch {
    const err = new ApiError(0, 'network', displayMsg('network', undefined, 0))
    if (!opts.silent) message.error(err.message)
    throw err
  }

  let data: unknown = null
  if (res.status !== 204) {
    const text = await res.text()
    if (text) {
      try {
        data = JSON.parse(text)
      } catch {
        data = null
      }
    }
  }

  if (res.status === 401) {
    const body = (data as ApiErrorBody | null)?.error
    // 登录接口的 401（口令错误）带自己的 code；无 code 视为会话过期
    const code = body?.code === 'invalid_credentials' ? 'invalid_credentials' : 'unauthenticated'
    if (code === 'unauthenticated') store.me = null
    const err = new ApiError(401, code, displayMsg(code, body?.message, 401))
    if (!opts.silent) message.error(err.message)
    throw err
  }

  if (!res.ok) {
    const body = (data as ApiErrorBody | null)?.error
    const code = body?.code ?? 'error'
    const err = new ApiError(res.status, code, displayMsg(code, body?.message, res.status))
    if (!opts.silent) message.error(err.message)
    throw err
  }

  return data as T
}

/** 列表接口可能返回裸数组或 {items:[...]}，统一展开 */
async function list<T>(path: string, opts?: ReqOpts): Promise<T[]> {
  const data = await request<T[] | { items?: T[] }>('GET', path, undefined, opts)
  return Array.isArray(data) ? data : data.items ?? []
}

function query(params: Record<string, string | number | undefined>): string {
  const p = new URLSearchParams()
  for (const [k, v] of Object.entries(params)) {
    if (v !== undefined && v !== '') p.set(k, String(v))
  }
  const s = p.toString()
  return s ? `?${s}` : ''
}

export interface DeviceCreate {
  name: string
  label?: string
  note?: string
  /** 证书有效期天数，白名单 30/90/180/365/1095/1825/3650；缺省走服务器默认 */
  ttl_days?: number
  /** 传输协议：auto（缺省）或 tcp */
  transport?: string
}

export interface UserPatch {
  role?: Role
  group_id?: string
  disabled?: boolean
  revoke_certificates_on_disable?: boolean
  password?: string
  shortname?: string
}

export interface UserCreate {
  sub: string
  name: string
  email?: string
  password: string
  group_id?: string
  role?: Role
}

export interface GroupCreate {
  name: string
  comment?: string
  quota?: number
  visibility?: Visibility
}

export interface AuditQuery {
  action?: string
  actor?: string
  from?: string
  to?: string
  limit?: number
  offset?: number
}

export const api = {
  me: () => request<Me>('GET', '/api/me', undefined, { silent: true }),
  meta: () => request<Meta>('GET', '/api/meta', undefined, { silent: true }),
  logout: () => request<unknown>('POST', '/api/auth/logout', {}, { silent: true }),
  loginLocal: (username: string, password: string) =>
    request<{ ok: boolean }>('POST', '/api/auth/login-local', { username, password }),
  changePassword: (oldPassword: string, newPassword: string) =>
    request<{ ok: boolean }>('POST', '/api/account/password', {
      old_password: oldPassword,
      new_password: newPassword
    }),
  accountShortname: (shortname: string) =>
    request<{ ok: boolean; shortname: string }>('POST', '/api/account/shortname', { shortname }),

  devices: (q = '') => list<Device>(`/api/devices${query({ q })}`),
  device: (id: string) => request<Device>('GET', `/api/devices/${id}`),
  issueDevice: (body: DeviceCreate) => request<IssueResponse>('POST', '/api/devices', body),
  renameDevice: (id: string, patch: { name?: string; label?: string; note?: string }) =>
    request<Device>('PATCH', `/api/devices/${id}`, patch),
  renewDevice: (id: string, ttlDays: number, transport: string) =>
    request<IssueResponse>('POST', `/api/devices/${id}/renew`, { ttl_days: ttlDays, transport }),
  revokeDevice: (id: string) => request<unknown>('POST', `/api/devices/${id}/revoke`, {}),
  deleteDevice: (id: string) => request<unknown>('DELETE', `/api/devices/${id}`),

  sessions: (q = '', silent = false) => list<Device>(`/api/devices?online=1${q ? '&q=' + encodeURIComponent(q) : ''}`, { silent }),

  traffic: (q = '', silent = false) =>
    request<TrafficView>('GET', `/api/traffic${query({ q })}`, undefined, { silent }),

  dashboardSite: (silent = false) =>
    request<DashboardSite>('GET', '/api/dashboard/site', undefined, { silent }),

  adminUsers: (q = '', groupId?: string) =>
    list<UserRow>(`/api/admin/users${query({ q, group_id: groupId })}`),
  adminCreateUser: (body: UserCreate) => request<UserRow>('POST', '/api/admin/users', body),
  adminPatchUser: (id: string, patch: UserPatch) => request<UserRow>('PATCH', `/api/admin/users/${id}`, patch),

  adminGroups: () => list<Group>('/api/admin/groups'),
  adminCreateGroup: (body: GroupCreate) => request<Group>('POST', '/api/admin/groups', body),
  adminPatchGroup: (id: string, body: GroupCreate) => request<Group>('PATCH', `/api/admin/groups/${id}`, body),
  adminDeleteGroup: (id: string) => request<unknown>('DELETE', `/api/admin/groups/${id}`),

  adminAudit: (f: AuditQuery) => list<AuditEntry>(`/api/admin/audit${query({ ...f })}`),

  adminSyncJobs: () => list<SyncJob>('/api/admin/syncjobs'),
  adminRetrySyncJob: (id: number) => request<unknown>('POST', `/api/admin/syncjobs/${id}/retry`, {}),

  getSettings: () => request<SettingsView>('GET', '/api/admin/settings'),
  saveSettings: (body: unknown) => request<SettingsView>('PUT', '/api/admin/settings', body),
  testOidc: (body: { issuer: string; client_id: string; client_secret?: string }) =>
    request<{ ok: boolean }>('POST', '/api/admin/settings/oidc/test', body, { silent: true }),
  deleteLogo: () => request<unknown>('DELETE', '/api/admin/branding/logo', {}),
  uploadLogo: async (file: File | Blob) => {
    const res = await fetch('/api/admin/branding/logo', {
      method: 'PUT',
      headers: { 'X-CSRF': '1', 'Content-Type': 'application/octet-stream' },
      body: file,
      credentials: 'same-origin'
    })
    if (!res.ok) {
      let code = 'error'
      let msg = `HTTP ${res.status}`
      try {
        const j = await res.json()
        code = j?.error?.code ?? code
        msg = displayMsg(code, j?.error?.message, res.status)
      } catch {
        /* 保留状态码文本 */
      }
      message.error(msg)
      throw new ApiError(res.status, code, msg)
    }
  }
}

/** 设备配置下载（契约里只有发证/换证时的一次性链接，此处按属主可重复下载实现） */
export function deviceDownloadUrl(id: string): string {
  return `/api/devices/${id}/download`
}
