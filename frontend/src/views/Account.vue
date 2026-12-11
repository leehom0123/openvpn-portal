<script setup lang="ts">
import { computed, reactive, ref } from 'vue'
import { message } from 'ant-design-vue'
import { useI18n } from 'vue-i18n'
import { api } from '../api'
import { store } from '../store'
import { SEG_RE } from '../format'

const { t } = useI18n()

const suffix = computed(() => store.meta?.domain_suffix ?? '')
const shortname = ref(store.me?.shortname ?? '')
const savingSn = ref(false)
// 与后端 users.shortname 的 check 同规则
const snValid = computed(() => SEG_RE.test(shortname.value))

async function saveShortname() {
  savingSn.value = true
  try {
    const r = await api.accountShortname(shortname.value)
    shortname.value = r.shortname
    store.me = await api.me()
    message.success(t('account.shortnameSaved'))
  } catch {
    /* api 层已弹错 */
  } finally {
    savingSn.value = false
  }
}

const changing = ref(false)
const pwdForm = reactive({ old: '', new: '' })
async function submitChangePwd() {
  changing.value = true
  try {
    await api.changePassword(pwdForm.old, pwdForm.new)
    pwdForm.old = ''
    pwdForm.new = ''
    message.success(t('settings.saved'))
  } catch {
    /* api 层已弹错 */
  } finally {
    changing.value = false
  }
}
</script>

<template>
  <a-space direction="vertical" size="large" class="page">
    <a-card :title="t('account.shortnameCard')">
      <a-alert type="info" :show-icon="false" class="cur">
        <template #message>
          {{ t('account.shortnameCur', { name: store.me?.shortname ?? '' }) }}
          <span class="demo">{{ store.me?.shortname }}.{{ suffix }}</span>
        </template>
        <template #description>{{ t('account.shortnameTip', { suffix }) }}</template>
      </a-alert>
      <a-form layout="vertical" class="form" @submit.prevent="saveShortname">
        <a-form-item :label="t('account.shortnameLabel')">
          <a-input v-model:value="shortname" :maxlength="26" :status="shortname && !snValid ? 'error' : ''" />
        </a-form-item>
        <a-button
          type="primary"
          html-type="submit"
          :loading="savingSn"
          :disabled="!snValid || shortname === store.me?.shortname"
        >
          {{ t('account.shortnameSave') }}
        </a-button>
      </a-form>
    </a-card>

    <a-card :title="t('account.passwordCard')">
      <p v-if="!store.me?.has_password" class="muted">{{ t('account.noPassword') }}</p>
      <a-form v-else layout="vertical" class="form" @submit.prevent="submitChangePwd">
        <a-form-item :label="t('chpwd.old')">
          <a-input-password v-model:value="pwdForm.old" autocomplete="current-password" />
        </a-form-item>
        <a-form-item :label="t('chpwd.new')">
          <a-input-password v-model:value="pwdForm.new" autocomplete="new-password" />
        </a-form-item>
        <a-button type="primary" html-type="submit" :loading="changing" :disabled="pwdForm.new.length < 8">
          {{ t('chpwd.submit') }}
        </a-button>
      </a-form>
    </a-card>
  </a-space>
</template>

<style scoped>
.page {
  width: 100%;
  max-width: 720px;
}
.form {
  max-width: 420px;
}
.cur {
  margin-bottom: 16px;
}
.demo {
  margin-inline-start: 8px;
  color: rgba(0, 0, 0, 0.45);
}
.muted {
  color: rgba(0, 0, 0, 0.45);
}
</style>
