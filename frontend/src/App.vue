<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { Grid } from 'ant-design-vue'
import antdZhCN from 'ant-design-vue/es/locale/zh_CN'
import antdEnUS from 'ant-design-vue/es/locale/en_US'
import dayjs from 'dayjs'
import 'dayjs/locale/zh-cn'
import { useI18n } from 'vue-i18n'
import { api } from './api'
import { store } from './store'
import { currentLocale, setLocale } from './i18n'
import Login from './components/Login.vue'
import Copyright from './components/Copyright.vue'

const route = useRoute()
const router = useRouter()
const { t } = useI18n()

const isAdmin = computed(() => store.me?.role === 'admin')
const selectedKeys = computed(() => [route.path.startsWith('/dashboard') ? '/dashboard' : route.path])
const openKeys = ref(['admin'])
const adminItems = computed(() => [
  { key: '/admin/users', label: t('nav.users') },
  { key: '/admin/groups', label: t('nav.groups') },
  { key: '/admin/audit', label: t('nav.audit') },
  { key: '/admin/jobs', label: t('nav.jobs') },
  { key: '/admin/settings', label: t('nav.settings') }
])
const menuItems = computed(() => [
  { key: '/dashboard', label: t('nav.dashboard') },
  { key: '/devices', label: t('nav.devices') },
  { key: '/sessions', label: t('nav.sessions') },
  { key: '/traffic', label: t('nav.traffic') },
  ...(isAdmin.value ? [{ key: 'admin', label: t('nav.admin'), children: adminItems.value }] : [])
])

const brand = computed(() => store.meta?.title || t('app.brand'))
const hasLogo = computed(() => !!store.meta?.has_logo)

// 上传了站点 LOGO 后 favicon 同步指向它；index.html 内联 SVG 作为默认
watch(
  hasLogo,
  (v) => {
    if (v) {
      const link = document.querySelector<HTMLLinkElement>('link[rel="icon"]')
      if (link) link.href = '/api/branding/logo'
    }
  },
  { immediate: true }
)

// antd 组件与 dayjs 语言跟随 i18n；md(>=768px) 以下走抽屉导航
const screens = Grid.useBreakpoint()
const isMobile = computed(() => screens.value.md === false)
const drawerOpen = ref(false)
const antdLocale = computed(() => (currentLocale() === 'en-US' ? antdEnUS : antdZhCN))
const locale = ref(currentLocale())
function switchLocale(loc: 'zh-CN' | 'en-US') {
  setLocale(loc)
  locale.value = loc
  dayjs.locale(loc === 'en-US' ? 'en' : 'zh-cn')
}
dayjs.locale(currentLocale() === 'en-US' ? 'en' : 'zh-cn')

async function boot() {
  store.loaded = false
  const meP = api
    .me()
    .then((m) => {
      store.me = m
    })
    .catch(() => {
      store.me = null
    })
  const metaP = api
    .meta()
    .then((m) => {
      store.meta = m
    })
    .catch(() => {
      store.meta = null
    })
  await Promise.all([meP, metaP])
  // Casdoor 首页应用卡片跳转带 ?silentSignin=1（其静默登录约定：应用收到后自行发起认证）。
  // 无门户会话且启用了 OIDC 时自动跳 /api/auth/login：有 Casdoor 会话即无感回跳登录，
  // 没有则落到 Casdoor 登录页，登录后回跳。已登录或仅本地口令时不动。
  if (
    !store.me &&
    (store.meta?.login_methods ?? []).includes('oidc') &&
    new URLSearchParams(window.location.search).has('silentSignin')
  ) {
    window.location.assign('/api/auth/login')
    return
  }
  if (route.meta.admin && !isAdmin.value) await router.replace('/devices')
  store.loaded = true
}
// 供路由角色分流等待（只等身份，不等 meta）
onMounted(() => {
  store.ready = boot()
})

function onMenu(info: { key: string | number }) {
  const key = String(info.key)
  // 看板入口按角色分流（管理员总看板、用户个人看板）
  router.push(key === '/dashboard' ? (isAdmin.value ? '/dashboard/site' : '/dashboard/mine') : key)
  drawerOpen.value = false
}

const userMenuOpen = ref(false)
async function onUserMenu(info: { key: string | number }) {
  if (info.key === 'logout') {
    userMenuOpen.value = false
    try {
      await api.logout()
    } catch {
      // 会话可能已失效，忽略
    }
    store.me = null
    return
  }
  if (info.key === 'account') {
    userMenuOpen.value = false
    await router.push('/account')
    return
  }
  if (info.key === 'zh-CN' || info.key === 'en-US') {
    switchLocale(info.key)
  }
}
</script>

<template>
  <a-config-provider :locale="antdLocale">
    <div v-if="!store.loaded" class="boot">
      <a-spin :tip="t('app.loading')" />
    </div>

    <Login v-else-if="!store.me" />

    <a-layout v-else class="shell">
      <a-layout-header class="hd">
        <a-button v-if="isMobile" type="text" class="burger" @click="drawerOpen = true">☰</a-button>
        <img v-if="hasLogo" :src="'/api/branding/logo'" alt="" class="brand-logo" />
        <div class="brand">{{ brand }}</div>
        <span class="spacer" />
        <a-dropdown v-model:open="userMenuOpen" :trigger="['click']">
          <span class="user">{{ store.me?.name }} ▾</span>
          <template #overlay>
            <a-menu @click="onUserMenu">
              <a-menu-item key="name" disabled>{{ t('app.userInfo', { name: store.me?.name }) }}</a-menu-item>
              <a-menu-item key="group" disabled>
                {{ t('app.userGroup', { group: store.me?.group?.name ?? '-' }) }}
              </a-menu-item>
              <a-menu-item key="account">{{ t('nav.account') }}</a-menu-item>
              <a-menu-divider />
              <a-sub-menu key="lang" :title="t('app.langLabel')">
                <a-menu-item key="zh-CN">简体中文</a-menu-item>
                <a-menu-item key="en-US">English</a-menu-item>
              </a-sub-menu>
              <a-menu-divider />
              <a-menu-item key="logout">{{ t('app.logout') }}</a-menu-item>
            </a-menu>
          </template>
        </a-dropdown>
      </a-layout-header>
      <a-layout class="body">
        <a-layout-sider v-if="!isMobile" :width="200" theme="light" class="side">
          <a-menu
            mode="inline"
            :items="menuItems"
            :selected-keys="selectedKeys"
            v-model:open-keys="openKeys"
            @click="onMenu"
          />
        </a-layout-sider>
        <a-drawer
          v-else
          placement="left"
          :width="240"
          :open="drawerOpen"
          :title="brand"
          :body-style="{ padding: 0 }"
          @close="drawerOpen = false"
        >
          <a-menu
            mode="inline"
            :items="menuItems"
            :selected-keys="selectedKeys"
            v-model:open-keys="openKeys"
            @click="onMenu"
          />
        </a-drawer>
        <a-layout-content class="ct">
          <router-view />
          <Copyright />
        </a-layout-content>
      </a-layout>
    </a-layout>
  </a-config-provider>
</template>

<style scoped>
.boot {
  display: flex;
  justify-content: center;
  padding-top: 20vh;
}
.shell {
  min-height: 100vh;
}
.hd {
  display: flex;
  align-items: center;
  gap: 12px;
  padding-inline: 16px;
}
.brand {
  color: #fff;
  font-size: 18px;
  font-weight: 600;
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}
.brand-logo {
  height: 28px;
  max-width: 120px;
  object-fit: contain;
}
.burger {
  color: #fff;
  font-size: 18px;
}
.spacer {
  flex: 1;
}
.user {
  color: #fff;
  cursor: pointer;
  white-space: nowrap;
}
.body {
  align-items: stretch;
}
.side {
  border-inline-end: 1px solid #f0f0f0;
}
.side :deep(.ant-layout-sider-children) {
  padding-top: 8px;
}
.ct {
  padding: 16px 24px;
  min-width: 0;
}
@media (max-width: 767px) {
  .hd {
    height: 52px;
    line-height: normal;
    padding-inline: 8px;
  }
  .ct {
    padding: 12px;
  }
}
</style>

<style>
@media (max-width: 767px) {
  .ct .toolbar {
    flex-wrap: wrap;
  }
  .ct .ant-table-wrapper {
    max-width: 100%;
    overflow-x: auto;
  }
  .ct .ant-table-wrapper table {
    min-width: max-content;
  }
}
</style>
