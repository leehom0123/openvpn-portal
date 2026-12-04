import { createI18n } from 'vue-i18n'
import zhCN from './locales/zh-CN'
import enUS from './locales/en-US'

// 全站文案已入 locales（zh-CN / en-US）；后端错误按 code 走 errors.* 字典，
// 未收录的 code 回退服务端英文消息。新增语言时在此注册并在 antdLocale 映射。
const saved = localStorage.getItem('ovpn_locale')
const initial = saved || (navigator.language.toLowerCase().startsWith('zh') ? 'zh-CN' : 'en-US')

export const i18n = createI18n({
  legacy: false,
  locale: initial,
  fallbackLocale: 'zh-CN',
  messages: { 'zh-CN': zhCN, 'en-US': enUS }
})

export function setLocale(loc: 'zh-CN' | 'en-US') {
  i18n.global.locale.value = loc
  localStorage.setItem('ovpn_locale', loc)
  document.documentElement.lang = loc
}

document.documentElement.lang = i18n.global.locale.value

export function currentLocale(): 'zh-CN' | 'en-US' {
  return i18n.global.locale.value as 'zh-CN' | 'en-US'
}
