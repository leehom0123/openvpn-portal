export type Visibility = 'user' | 'group' | 'everyone'
export type DeviceStatus = 'active' | 'revoked' | 'expired'
export type Role = 'user' | 'admin'

export interface GroupRef {
  id: string
  name: string
  quota: number
  visibility: Visibility
}

export interface Me {
  id: string
  sub: string
  name: string
  email: string
  role: Role
  disabled: boolean
  shortname: string
  group: GroupRef
  quota_used: number
  has_password?: boolean
  admin_subjects_hint: boolean
}

export interface Online {
  connected: boolean
  since?: string | null
  /** 客户端视角：down=服务端已发出（下载），up=服务端已收到（上传） */
  bytes_down?: number | null
  bytes_up?: number | null
  real_addr?: string | null
  /** 实时速率（字节/秒），与流量页同口径，无新鲜样本时缺省 */
  rate?: { rx: number; tx: number }
}

export interface Owner {
  id: string
  name: string
  sub_visible?: boolean
}

export interface Device {
  id: string
  name: string
  label: string
  domain: string
  vpn_ip: string
  status: DeviceStatus
  cert_serial?: string
  not_before?: string
  not_after: string
  issued_at?: string
  renewed_at?: string | null
  revoked_at?: string | null
  online: Online
  owner?: Owner
  note?: string
  /** 发证时选的传输协议：auto / tcp（换证沿用，改协议需重新发证） */
  transport?: string
  mine: boolean
  can_operate: boolean
}

export interface Claim {
  url: string
  token: string
  expires_at: string
}

export interface IssueResponse {
  device: Device
  claim: Claim
}

export interface DeviceCounts {
  active: number
  expired: number
  revoked: number
}

export interface UserRow {
  id: string
  sub: string
  name: string
  email: string
  role: Role
  disabled: boolean
  group_id: string
  shortname: string
  has_password: boolean
  last_login_at: string | null
  devices: DeviceCounts
}

export interface Group {
  id: string
  name: string
  comment: string | null
  quota: number
  visibility: Visibility
  member_count: number
  active_devices: number
  created_at: string
  updated_at: string
}

export interface AuditEntry {
  id: string
  ts: string
  actor_sub: string | null
  actor_name: string | null
  action: string
  target_type: string | null
  target_id: string | null
  target_name: string | null
  detail: Record<string, unknown> | null
  ip: string | null
}

export interface Meta {
  domain_suffix: string
  status_updated: string
  status_stale: boolean
  title?: string
  has_logo?: boolean
  login_methods?: string[]
}

export interface SettingsView {
  title: string
  domain_suffix: string
  traffic_tz: string
  traffic_tz_effective?: string
  oidc: { enabled: boolean; issuer: string; client_id: string; client_secret: string; scopes: string[] }
  has_secret: boolean
  admin_subjects: string[]
  login_methods: string[]
}

export interface TrafficPeriod {
  rx: number
  tx: number
}

/** /api/traffic 行：非属主/管理员可见者只有基础字段（数字沿用在线明细权限） */
export interface TrafficItem {
  id: string
  name: string
  label: string
  domain: string
  mine: boolean
  owner?: { id: string; name: string }
  today?: TrafficPeriod
  week?: TrafficPeriod
  month?: TrafficPeriod
  online?: boolean
  rate?: { rx: number; tx: number }
}

export interface TrafficView {
  items: TrafficItem[]
  tz: string
}

/** 总看板（/api/dashboard/site，仅管理员） */
export interface DashboardSite {
  devices_total: number
  active: number
  online: number
  today: TrafficPeriod
  week: TrafficPeriod
  month: TrafficPeriod
  rate: { rx: number; tx: number }
  status_stale: boolean
  tz: string
}

export const AUDIT_ACTIONS = [
  'user.login',
  'user.logout',
  'device.issue',
  'device.renew',
  'device.revoke',
  'device.rename',
  'device.delete',
  'device.download',
  'user.disable',
  'user.enable',
  'user.role',
  'user.group',
  'user.revoke_all',
  'group.create',
  'group.update',
  'group.delete',
  'user.create',
  'user.password',
  'settings.update',
  'branding.logo.update',
  'branding.logo.delete'
] as const



export interface SyncJob {
  id: number
  kind: 'ccd' | 'dns'
  op: 'add' | 'remove'
  cn: string
  label: string
  vpn_ip: string
  state: 'pending' | 'error'
  attempts: number
  last_error: string
  next_try: string
}
