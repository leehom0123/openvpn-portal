import { createRouter, createWebHashHistory } from 'vue-router'
import { watch } from 'vue'
import { store } from './store'
import { i18n } from './i18n'

export const router = createRouter({
  // hash 模式：Go 内嵌静态资源时在任意路径下都能回退，不需要服务端 rewrite
  history: createWebHashHistory(),
  routes: [
    // 登录后默认落地看板：在 beforeEach 等待身份后按角色分流
    { path: '/', component: () => import('./views/Dashboard.vue'), meta: { titleKey: 'nav.dashboard' } },
    {
      path: '/dashboard/site',
      component: () => import('./views/Dashboard.vue'),
      meta: { titleKey: 'nav.dashboardSite', admin: true, mode: 'site' }
    },
    {
      path: '/dashboard/mine',
      component: () => import('./views/Dashboard.vue'),
      meta: { titleKey: 'nav.dashboardMine', mode: 'mine' }
    },
    { path: '/devices', component: () => import('./views/Devices.vue'), meta: { titleKey: 'nav.devices' } },
    { path: '/account', component: () => import('./views/Account.vue'), meta: { titleKey: 'nav.account' } },
    { path: '/sessions', component: () => import('./views/Sessions.vue'), meta: { titleKey: 'nav.sessions' } },
    { path: '/traffic', component: () => import('./views/Traffic.vue'), meta: { titleKey: 'nav.traffic' } },
    { path: '/admin/users', component: () => import('./views/admin/Users.vue'), meta: { titleKey: 'nav.users', admin: true } },
    { path: '/admin/groups', component: () => import('./views/admin/Groups.vue'), meta: { titleKey: 'nav.groups', admin: true } },
    { path: '/admin/audit', component: () => import('./views/admin/Audit.vue'), meta: { titleKey: 'nav.audit', admin: true } },
    { path: '/admin/jobs', component: () => import('./views/admin/Jobs.vue'), meta: { titleKey: 'nav.jobs', admin: true } },
    { path: '/admin/settings', component: () => import('./views/admin/Settings.vue'), meta: { titleKey: 'nav.settings', admin: true } },
    { path: '/:pathMatch(.*)*', redirect: '/devices' }
  ]
})

function syncDocTitle() {
  const brand = store.meta?.title || i18n.global.t('app.brand')
  // 未登录整页渲染登录卡，标题不借用目标路由词条
  if (!store.me) {
    document.title = brand
    return
  }
  const key = router.currentRoute.value.meta.titleKey as string | undefined
  if (!key) return
  document.title = `${i18n.global.t(key)} - ${brand}`
}

router.beforeEach(async (to) => {
  if (to.path === '/' && to.matched[0]?.path === '/') {
    // 首帧落地：等身份加载后按角色分流
    if (store.ready) {
      try {
        await store.ready
      } catch {
        /* 未登录/加载失败按普通用户分流 */
      }
    }
    return store.me?.role === 'admin' ? '/dashboard/site' : '/dashboard/mine'
  }
  if (to.meta.admin) {
    if (!store.loaded && store.ready) {
      try {
        await store.ready
      } catch {
        /* 身份加载失败按未登录处理 */
      }
    }
    if (store.me?.role !== 'admin') return '/dashboard/mine'
  }
  return true
})

router.afterEach(() => syncDocTitle())

// 语言或站点标题变化后同步标签页标题
watch(() => [i18n.global.locale.value, store.meta?.title], syncDocTitle)
