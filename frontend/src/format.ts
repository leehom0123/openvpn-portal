import { i18n } from './i18n'

export function fmtTime(iso: string | null | undefined): string {
  if (!iso) return '-'
  const d = new Date(iso)
  if (Number.isNaN(d.getTime())) return '-'
  const p = (n: number) => String(n).padStart(2, '0')
  return `${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())} ${p(d.getHours())}:${p(d.getMinutes())}`
}

export function fmtBytes(n: number | null | undefined): string {
  if (n === null || n === undefined || Number.isNaN(n)) return '-'
  const units = ['B', 'KB', 'MB', 'GB', 'TB']
  let v = n
  let i = 0
  while (v >= 1024 && i < units.length - 1) {
    v /= 1024
    i++
  }
  return `${i === 0 ? String(Math.round(v)) : v.toFixed(1)} ${units[i]}`
}

/** 从某时刻到现在的时长，按当前语言输出 */
export function fmtDurationSince(iso: string | null | undefined): string {
  const t = i18n.global.t
  if (!iso) return '-'
  const ms = Date.now() - new Date(iso).getTime()
  if (Number.isNaN(ms) || ms < 0) return t('fmt.justNow')
  const s = Math.floor(ms / 1000)
  const d = Math.floor(s / 86400)
  const h = Math.floor((s % 86400) / 3600)
  const m = Math.floor((s % 3600) / 60)
  if (d > 0) return t('fmt.daysHours', { d, h })
  if (h > 0) return t('fmt.hoursMinutes', { h, m })
  if (m > 0) return t('fmt.minutes', { m })
  return t('fmt.lessMinute')
}

// 域名段（label/短域名）统一校验：小写字母数字、单连字符、不以连字符开头结尾、无连续连字符
export const SEG_RE = /^(?!.*--)[a-z0-9]([a-z0-9-]{0,24}[a-z0-9])?$/

/** 速率格式化，非数字（离线/无样本）返回 '-' */
export function fmtRate(n: number | undefined): string {
  if (n === undefined || n === null || Number.isNaN(n)) return '-'
  return `${fmtBytes(n)} /s`
}
