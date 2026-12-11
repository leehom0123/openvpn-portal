<script setup lang="ts">
import { computed, reactive, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { api } from '../api'
import { store } from '../store'
import Copyright from './Copyright.vue'

const { t } = useI18n()
const title = computed(() => store.meta?.title || t('app.brand'))
const methods = computed(() => store.meta?.login_methods ?? ['oidc'])
const hasOidc = computed(() => methods.value.includes('oidc'))
const hasLocal = computed(() => methods.value.includes('local'))
const hasAny = computed(() => methods.value.length > 0)

const cred = reactive({ username: '', password: '' })
const signing = ref(false)

function goLogin() {
  // OIDC 全流程由后端处理，前端只跳转
  window.location.assign('/api/auth/login')
}

async function signIn() {
  signing.value = true
  try {
    await api.loginLocal(cred.username.trim(), cred.password)
    window.location.assign('/')
  } catch {
    /* api 层已弹错 */
  } finally {
    signing.value = false
  }
}
</script>

<template>
  <div class="wrap">
    <a-card class="card">
      <template #title>
        <div class="head">
          <img v-if="store.meta?.has_logo" :src="'/api/branding/logo'" alt="" class="logo" />
          <span>{{ title }}</span>
        </div>
      </template>
      <p class="desc">{{ t('login.hint') }}</p>

      <a-form v-if="hasLocal" :model="cred" layout="vertical" @finish="signIn">
        <a-form-item :label="t('login.username')">
          <a-input v-model:value="cred.username" autocomplete="username" />
        </a-form-item>
        <a-form-item :label="t('login.password')">
          <a-input-password v-model:value="cred.password" autocomplete="current-password" />
        </a-form-item>
        <a-button type="primary" html-type="submit" block size="large" :loading="signing">
          {{ t('login.signIn') }}
        </a-button>
      </a-form>

      <template v-if="hasOidc">
        <a-divider v-if="hasLocal" style="margin: 16px 0">{{ t('login.or') }}</a-divider>
        <a-button type="primary" ghost block size="large" @click="goLogin">
          {{ t('login.sso') }}
        </a-button>
      </template>

      <a-alert v-if="!hasAny" type="warning" show-icon :message="t('login.none')" />
    </a-card>
    <Copyright />
  </div>
</template>

<style scoped>
.wrap {
  display: flex;
  flex-direction: column;
  align-items: center;
  gap: 20px;
  padding-top: 12vh;
  padding-inline: 16px;
}
.card {
  width: 380px;
  max-width: 100%;
}
.head {
  display: flex;
  align-items: center;
  gap: 10px;
}
.logo {
  max-height: 40px;
  max-width: 140px;
  object-fit: contain;
}
.desc {
  margin-bottom: 20px;
  color: rgba(0, 0, 0, 0.65);
}
</style>
