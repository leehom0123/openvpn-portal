<script setup lang="ts">
import { onMounted, reactive, ref } from 'vue'
import { message } from 'ant-design-vue'
import { useI18n } from 'vue-i18n'
import { api } from '../../api'
import { store } from '../../store'

const { t } = useI18n()

const loading = ref(true)
const saving = ref(false)
const testing = ref(false)
const hasSecret = ref(false)
const logoVer = ref(Date.now())
const hasLogo = ref(false)
// 注意：不能用 <label> 包 <a-button>——button 是交互内容，点它会吞掉
// label 唤起文件选择框的默认行为（Chromium 按规范如此），表现为点击无反应
const logoInput = ref<HTMLInputElement>()

const form = reactive({
  title: '',
  domainSuffix: '',
  trafficTz: '',
  oidcEnabled: false,
  issuer: '',
  clientId: '',
  clientSecret: '',
  adminSubjects: ''
})
const tzEffective = ref('')
// 常用 IANA 时区候选；允许输入任意合法 IANA 名（后端按 time.LoadLocation 校验）
const tzOptions = [
  'Asia/Shanghai', 'Asia/Urumqi', 'Asia/Tokyo', 'Asia/Singapore', 'Asia/Kolkata',
  'Asia/Dubai', 'Asia/Bangkok', 'Asia/Hong_Kong', 'Asia/Taipei', 'Asia/Seoul',
  'Europe/London', 'Europe/Berlin', 'Europe/Paris', 'Europe/Moscow', 'Europe/Istanbul',
  'America/New_York', 'America/Chicago', 'America/Denver', 'America/Los_Angeles',
  'America/Sao_Paulo', 'America/Mexico_City', 'Africa/Cairo', 'Africa/Lagos',
  'Australia/Sydney', 'Pacific/Auckland', 'UTC'
].map((v) => ({ value: v }))
const tzFilter = (input: string, option: { value: string }) =>
  option.value.toLowerCase().includes(input.toLowerCase())

function subjectsToText(list: string[]): string {
  return (list ?? []).join('\n')
}

async function load() {
  loading.value = true
  try {
    const s = await api.getSettings()
    form.title = s.title
    form.domainSuffix = s.domain_suffix
    form.trafficTz = s.traffic_tz ?? ''
    tzEffective.value = s.traffic_tz_effective ?? ''
    form.oidcEnabled = s.oidc.enabled
    form.issuer = s.oidc.issuer
    form.clientId = s.oidc.client_id
    form.clientSecret = ''
    form.adminSubjects = subjectsToText(s.admin_subjects)
    hasSecret.value = s.has_secret
    hasLogo.value = !!store.meta?.has_logo
  } finally {
    loading.value = false
  }
}
onMounted(load)

function body() {
  return {
    title: form.title,
    domain_suffix: form.domainSuffix.trim(),
    traffic_tz: form.trafficTz.trim(),
    oidc: {
      enabled: form.oidcEnabled,
      issuer: form.issuer.trim(),
      client_id: form.clientId.trim(),
      client_secret: form.clientSecret
    },
    admin_subjects: form.adminSubjects
      .split('\n')
      .map((v) => v.trim())
      .filter(Boolean)
  }
}

async function save() {
  saving.value = true
  try {
    const s = await api.saveSettings(body())
    hasSecret.value = s.has_secret
    form.clientSecret = ''
    form.trafficTz = s.traffic_tz ?? ''
    tzEffective.value = s.traffic_tz_effective ?? ''
    store.meta = await api.meta()
    message.success(t('settings.saved'))
  } catch {
    /* api 层已弹错 */
  } finally {
    saving.value = false
  }
}

async function testConn() {
  testing.value = true
  try {
    await api.testOidc({ issuer: form.issuer.trim(), client_id: form.clientId.trim(), client_secret: form.clientSecret })
    message.success(t('settings.testOk'))
  } catch (e) {
    message.error(t('settings.testFail', { msg: (e as Error).message }))
  } finally {
    testing.value = false
  }
}

async function onLogoPick(ev: Event) {
  const input = ev.target as HTMLInputElement
  const file = input.files?.[0]
  input.value = ''
  if (!file) return
  try {
    await api.uploadLogo(file)
    hasLogo.value = true
    logoVer.value = Date.now()
    store.meta = await api.meta()
    message.success(t('settings.saved'))
  } catch {
    /* api 层已弹错 */
  }
}

async function removeLogo() {
  await api.deleteLogo()
  hasLogo.value = false
  store.meta = await api.meta()
  message.success(t('settings.saved'))
}
</script>

<template>
  <a-spin :spinning="loading">
    <a-space direction="vertical" size="large" class="page">
      <a-card :title="t('settings.site')">
        <a-form layout="vertical" class="form">
          <a-form-item :label="t('settings.pageTitle')" :extra="t('settings.pageTitleTip')">
            <a-input v-model:value="form.title" :maxlength="60" />
          </a-form-item>
          <a-form-item :label="t('settings.domain')" :extra="t('settings.domainTip')">
            <a-input v-model:value="form.domainSuffix" :maxlength="253" placeholder="ov.example.com" />
          </a-form-item>
          <a-form-item :label="t('settings.trafficTz')" :extra="t('settings.trafficTzTip')">
            <a-auto-complete
              v-model:value="form.trafficTz"
              :options="tzOptions"
              :maxlength="64"
              :placeholder="tzEffective || 'Asia/Shanghai'"
              :filter-option="tzFilter"
            />
          </a-form-item>
          <a-form-item :label="t('settings.logo')" :extra="t('settings.logoTip')">
            <a-space align="center">
              <img v-if="hasLogo" :src="`/api/branding/logo?v=${logoVer}`" alt="" class="logo-preview" />
              <a-button @click="logoInput?.click()">{{ hasLogo ? t('settings.logoReplace') : t('settings.logoUpload') }}</a-button>
              <input ref="logoInput" type="file" accept=".png,.jpg,.jpeg,.gif,.svg,image/*" hidden @change="onLogoPick" />
              <a-popconfirm v-if="hasLogo" :title="t('settings.logoDelete') + '?'" @confirm="removeLogo">
                <a-button danger>{{ t('settings.logoDelete') }}</a-button>
              </a-popconfirm>
            </a-space>
          </a-form-item>
        </a-form>
      </a-card>

      <a-card :title="t('settings.oidc')">
        <a-form layout="vertical" class="form">
          <a-form-item>
            <a-switch v-model:checked="form.oidcEnabled" />
            <span class="inline-label">{{ t('settings.oidcEnabled') }}</span>
          </a-form-item>
          <a-form-item :label="t('settings.issuer')">
            <a-input v-model:value="form.issuer" :disabled="!form.oidcEnabled" placeholder="https://sso.example.com" />
          </a-form-item>
          <a-form-item :label="t('settings.clientId')">
            <a-input v-model:value="form.clientId" :disabled="!form.oidcEnabled" />
          </a-form-item>
          <a-form-item :label="t('settings.clientSecret')">
            <a-input-password
              v-model:value="form.clientSecret"
              :disabled="!form.oidcEnabled"
              :placeholder="hasSecret ? t('settings.secretSaved') : ''"
              autocomplete="new-password"
            />
          </a-form-item>
          <a-form-item :label="t('settings.subjects')" :extra="t('settings.subjectsTip')">
            <a-textarea v-model:value="form.adminSubjects" :rows="3" />
          </a-form-item>
        </a-form>
      </a-card>

      <a-space>
        <a-button type="primary" :loading="saving" @click="save">{{ t('settings.save') }}</a-button>
        <a-button :loading="testing" :disabled="!form.oidcEnabled" @click="testConn">
          {{ t('settings.testConn') }}
        </a-button>
        <span class="methods">{{ t('settings.methods', { methods: (store.meta?.login_methods ?? []).join(' / ') || '-' }) }}</span>
      </a-space>
    </a-space>
  </a-spin>
</template>

<style scoped>
.page {
  width: 100%;
  max-width: 720px;
}
.form {
  max-width: 520px;
}
.inline-label {
  margin-inline-start: 10px;
}
.logo-preview {
  max-height: 48px;
  max-width: 160px;
  object-fit: contain;
  border: 1px solid #f0f0f0;
  border-radius: 4px;
  padding: 2px 6px;
  background: #fff;
}
.methods {
  color: rgba(0, 0, 0, 0.45);
}
</style>
