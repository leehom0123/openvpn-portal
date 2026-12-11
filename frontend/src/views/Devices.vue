<script setup lang="ts">
import { computed, onMounted, reactive, ref, watch } from 'vue'
import { Modal, message } from 'ant-design-vue'
import type { FormInstance, TableColumnsType } from 'ant-design-vue'
import { MoreOutlined, ReloadOutlined } from '@ant-design/icons-vue'
import { useI18n } from 'vue-i18n'
import { I18nT } from 'vue-i18n'
import { api, deviceDownloadUrl } from '../api'
import { store } from '../store'
import type { Claim, Device, DeviceStatus } from '../types'
import ClaimBox from '../components/ClaimBox.vue'
import { fmtBytes, fmtDurationSince, fmtTime, SEG_RE } from '../format'

const { t } = useI18n()
// LABEL_RE 直接复用 SEG_RE

const devices = ref<Device[]>([])
const loading = ref(false)
const q = ref('')
const ownerFilter = ref<'all' | 'mine' | 'others'>('mine')
const filterOptions = computed(() => [
  { value: 'mine', label: t('filter.mine') },
  { value: 'others', label: t('filter.others') },
  { value: 'all', label: t('filter.all') }
])
const shown = computed(() =>
  ownerFilter.value === 'all' ? devices.value : devices.value.filter((d) => (ownerFilter.value === 'mine') === d.mine)
)

const quotaUsed = computed(() => store.me?.quota_used)
const quotaTotal = computed(() => store.me?.group?.quota)
const overQuota = computed(() =>
  quotaUsed.value !== undefined && quotaTotal.value !== undefined && quotaUsed.value >= quotaTotal.value
)
const domainSuffix = computed(() => store.meta?.domain_suffix ?? 'ov.gzbit.cn')
// label 输入框尾巴：连同自己的短域名一起展示，输入时一眼看到最终域名
const domainTail = computed(() => `.${store.me?.shortname ?? '…'}.${domainSuffix.value}`)

const statusColor: Record<DeviceStatus, string> = {
  active: 'green',
  revoked: 'red',
  expired: 'orange'
}
function statusText(s: DeviceStatus) {
  return t(`devices.status.${s}`)
}
// 他人设备只有 id+name；本人显示"本人"标签
function ownerText(d: Device) {
  return d.mine ? t('common.mine') : d.owner?.name || '-'
}

const columns = computed<TableColumnsType<Device>>(() => [
  { title: t('devices.colName'), dataIndex: 'name', key: 'name', ellipsis: true },
  { title: t('devices.colDomain'), dataIndex: 'domain', key: 'domain', ellipsis: true },
  { title: t('devices.colIp'), dataIndex: 'vpn_ip', key: 'vpn_ip' },
  { title: t('devices.colStatus'), key: 'status' },
  { title: t('devices.colOnline'), key: 'online' },
  { title: t('devices.colOwner'), key: 'owner' },
  { title: t('devices.colExpire'), key: 'not_after', width: 160, customCell: () => ({ style: { whiteSpace: 'nowrap' } }) },
  { title: t('devices.colActions'), key: 'actions', width: 150 }
])

async function load() {
  loading.value = true
  try {
    const [items, me] = await Promise.all([api.devices(q.value.trim()), api.me()])
    devices.value = items
    store.me = me
  } finally {
    loading.value = false
  }
}
onMounted(load)

// ---- 发证 ----
const issueOpen = ref(false)
const issuing = ref(false)
const formRef = ref<FormInstance>()
const form = reactive<{ name: string; label: string; note: string; ttl: number; transport: string }>({
  name: '',
  label: '',
  note: '',
  ttl: 365,
  transport: 'auto'
})
const rules = computed(() => ({
  name: [{ required: true, message: t('devices.nameRequired') }],
  label: [{ pattern: SEG_RE, message: t('devices.labelPattern') }]
}))
// 证书有效期下拉：与后端 certTTLDays 白名单一致
const ttlOptions = computed(() =>
  [30, 90, 180, 365, 1095, 1825, 3650].map((v) => ({ value: v, label: t(`devices.ttlDays.${v}`) }))
)
const transportOptions = computed(() => [
  { value: 'auto', label: t('devices.transportAuto') },
  { value: 'tcp', label: t('devices.transportTcp') }
])

const claim = ref<Claim | null>(null)

// 域名标签默认取设备名 slug（用户段已在短域名里），用户手改后不再联动
const labelTouched = ref(false)
function slugLabel(s: string): string {
  return s
    .toLowerCase()
    .replace(/[^a-z0-9]+/g, '-')
    .replace(/-{2,}/g, '-')
    .replace(/^-|-$/g, '')
    .slice(0, 26)
    .replace(/-$/, '')
}
watch(
  () => form.name,
  (n) => {
    if (!labelTouched.value) form.label = n.trim() ? slugLabel(n) : ''
  }
)
function openIssue() {
  labelTouched.value = false
  form.label = form.name.trim() ? slugLabel(form.name) : ''
  issueOpen.value = true
}

async function submitIssue() {
  if (!formRef.value) return
  try {
    await formRef.value.validate()
  } catch {
    return
  }
  issuing.value = true
  try {
    const res = await api.issueDevice({
      name: form.name.trim(),
      label: form.label.trim() || undefined,
      note: form.note.trim() || undefined,
      ttl_days: form.ttl,
      transport: form.transport
    })
    claim.value = res.claim
    issueOpen.value = false
    form.name = ''
    form.label = ''
    form.note = ''
    load()
  } catch (e) {
    if (e && typeof e === 'object' && (e as { code?: string }).code === 'quota_exceeded') load()
  } finally {
    issuing.value = false
  }
}

// ---- 换证（弹窗里可选新有效期与协议；旧证书即时作废，须重新下载配置）----
const renewTarget = ref<Device | null>(null)
const renewTtl = ref(365)
const renewTransport = ref('auto')
const renewing = ref(false)
function openRenew(d: Device) {
  renewTarget.value = d
  renewTtl.value = 365
  renewTransport.value = d.transport ?? 'auto'
}
async function submitRenew() {
  if (!renewTarget.value) return
  renewing.value = true
  try {
    const res = await api.renewDevice(renewTarget.value.id, renewTtl.value, renewTransport.value)
    claim.value = res.claim
    renewTarget.value = null
    load()
  } catch {
    // 提示已统一弹出
  } finally {
    renewing.value = false
  }
}

// ---- 改名与域名标签 ----
const renameTarget = ref<Device | null>(null)
const renameValue = ref('')
const renameLabel = ref('')
const renameNote = ref('')
const renaming = ref(false)
const renameLabelValid = computed(() => SEG_RE.test(renameLabel.value))
function openRename(d: Device) {
  renameTarget.value = d
  renameValue.value = d.name
  renameLabel.value = d.label
  renameNote.value = d.note ?? ''
}
async function submitRename() {
  if (!renameTarget.value) return
  const d = renameTarget.value
  const patch: { name?: string; label?: string; note?: string } = {}
  const name = renameValue.value.trim()
  if (name && name !== d.name) patch.name = name
  if (renameLabel.value !== d.label) patch.label = renameLabel.value
  if (renameNote.value.trim() !== (d.note ?? '')) patch.note = renameNote.value.trim()
  if (Object.keys(patch).length === 0) {
    renameTarget.value = null
    return
  }
  renaming.value = true
  try {
    await api.renameDevice(d.id, patch)
    message.success(t('devices.renamed'))
    renameTarget.value = null
    load()
  } catch {
    /* 提示已统一弹出 */
  } finally {
    renaming.value = false
  }
}

// ---- 吊销 / 删除 / 下载 ----
async function revoke(d: Device) {
  try {
    await api.revokeDevice(d.id)
    message.success(t('devices.revokedMsg'))
    load()
  } catch {
    /* 提示已统一弹出 */
  }
}
async function remove(d: Device) {
  try {
    await api.deleteDevice(d.id)
    message.success(t('devices.deletedMsg'))
    load()
  } catch {
    /* 提示已统一弹出 */
  }
}
function download(d: Device) {
  window.location.assign(deviceDownloadUrl(d.id))
}

function confirmAction(key: string, d: Device) {
  if (key === 'rename') {
    openRename(d)
    return
  }
  if (key === 'renew') {
    openRenew(d)
    return
  }
  const map: Record<string, [string, () => void]> = {
    revoke: [t('devices.revokeTip'), () => revoke(d)],
    delete: [t('devices.deleteTip'), () => remove(d)]
  }
  const item = map[key]
  if (!item) return
  Modal.confirm({
    content: item[0],
    okText: t('common.ok'),
    cancelText: t('common.cancel'),
    okType: 'danger',
    onOk: item[1]
  })
}
</script>

<template>
  <div>
    <div class="toolbar">
      <a-input-search
        v-model:value="q"
        :placeholder="t('devices.searchPh')"
        class="search"
        allow-clear
        @search="load"
      />
      <a-radio-group v-model:value="ownerFilter" :options="filterOptions" option-type="button" size="small" button-style="solid" />
      <span v-if="quotaUsed !== undefined && quotaTotal !== undefined" class="quota">
        <I18nT keypath="devices.quota" tag="span">
          <template #used><b>{{ quotaUsed }}</b></template>
          <template #total>{{ quotaTotal }}</template>
        </I18nT>
      </span>
      <span class="act-group">
        <a-tooltip :title="overQuota ? t('devices.quotaFullTip') : ''">
          <span>
            <a-button type="primary" :disabled="overQuota" @click="openIssue">{{ t('devices.issueBtn') }}</a-button>
          </span>
        </a-tooltip>
        <a-tooltip :title="t('common.refresh')">
          <a-button @click="load"><ReloadOutlined /></a-button>
        </a-tooltip>
      </span>
    </div>

    <div class="mobile-devices"><a-spin :spinning="loading">
      <a-empty v-if="!shown.length && !loading" :description="t('devices.empty')" />
      <a-card v-for="device in shown" :key="device.id" size="small" class="device-card">
        <div class="device-title">
          <strong>{{ device.name }}</strong>
          <a-tag :color="statusColor[device.status]">{{ statusText(device.status) }}</a-tag>
        </div>
        <div class="device-address">{{ device.domain }}</div>
        <div class="device-details">
          <span>{{ device.vpn_ip }}</span>
          <span>{{ device.online?.connected ? t('devices.online') : t('devices.offline') }}</span>
          <span>{{ t('devices.expiresAt', { time: fmtTime(device.not_after) }) }}</span>
          <span v-if="!device.mine">{{ t('devices.colOwner') }}: {{ ownerText(device) }}</span>
        </div>
        <a-space v-if="device.can_operate" wrap class="device-actions">
          <a-button v-if="device.status === 'active'" type="primary" @click="download(device)">{{ t('devices.btnDownload') }}</a-button>
          <a-button @click="openRename(device)">{{ t('devices.btnRename') }}</a-button>
          <a-button v-if="device.status !== 'revoked'" @click="openRenew(device)">{{ t('devices.btnRenew') }}</a-button>
          <a-popconfirm v-if="device.status === 'active'" :title="t('devices.revokeCardTip')" @confirm="revoke(device)">
            <a-button danger>{{ t('devices.btnRevoke') }}</a-button>
          </a-popconfirm>
          <a-popconfirm v-else :title="t('devices.deleteCardTip')" @confirm="remove(device)">
            <a-button danger>{{ t('devices.btnDelete') }}</a-button>
          </a-popconfirm>
        </a-space>
      </a-card>
    </a-spin></div>

    <a-table
      class="desktop-devices"
      :columns="columns"
      :data-source="shown"
      :loading="loading"
      row-key="id"
      size="middle"
      :pagination="{ pageSize: 20, hideOnSinglePage: true }"
    >
      <template #bodyCell="{ column, record }">
        <template v-if="column.key === 'status'">
          <a-tag :color="statusColor[(record as Device).status]">
            {{ statusText((record as Device).status) }}
          </a-tag>
        </template>

        <template v-else-if="column.key === 'online'">
          <a-tooltip
            v-if="(record as Device).online?.connected"
            :title="t('devices.connectAt', { time: fmtTime((record as Device).online.since) }) + ((record as Device).online.real_addr ? ' · ' + (record as Device).online.real_addr : '')"
          >
            <span>
              <span class="dot online-dot" />{{ t('devices.online') }} {{ fmtDurationSince((record as Device).online.since) }}
              · ↓{{ fmtBytes((record as Device).online.bytes_down) }} ↑{{ fmtBytes((record as Device).online.bytes_up) }}
            </span>
          </a-tooltip>
          <span v-else><span class="dot offline-dot" />{{ t('devices.offline') }}</span>
        </template>

        <template v-else-if="column.key === 'owner'">
          <a-tag v-if="(record as Device).mine" color="blue">{{ t('common.mine') }}</a-tag>
          <span v-else>{{ ownerText(record as Device) }}</span>
        </template>

        <template v-else-if="column.key === 'not_after'">
          {{ fmtTime((record as Device).not_after) }}
        </template>

        <template v-else-if="column.key === 'actions'">
          <a-space v-if="(record as Device).can_operate" :size="4">
            <a-button v-if="(record as Device).status === 'active'" size="small" @click="download(record as Device)">{{ t('devices.btnDownload') }}</a-button>
            <a-dropdown :trigger="['click']">
              <a-button size="small"><MoreOutlined /></a-button>
              <template #overlay>
                <a-menu @click="(i: any) => confirmAction(String(i.key), record as Device)">
                  <a-menu-item key="rename">{{ t('devices.btnRename') }}</a-menu-item>
                  <a-menu-item v-if="(record as Device).status !== 'revoked'" key="renew">{{ t('devices.btnRenew') }}</a-menu-item>
                  <a-menu-item v-if="(record as Device).status === 'active'" key="revoke" danger>{{ t('devices.btnRevoke') }}</a-menu-item>
                  <a-menu-item v-else key="delete" danger>{{ t('devices.btnDelete') }}</a-menu-item>
                </a-menu>
              </template>
            </a-dropdown>
          </a-space>
        </template>
      </template>
    </a-table>

    <a-modal v-model:open="issueOpen" :title="t('devices.issueTitle')" :confirm-loading="issuing" @ok="submitIssue">
      <a-form ref="formRef" :model="form" :rules="rules" layout="vertical" class="form">
        <a-form-item :label="t('devices.nameLabel')" name="name">
          <a-input v-model:value="form.name" :placeholder="t('devices.namePh')" maxlength="64" />
        </a-form-item>
        <a-form-item :label="t('devices.labelLabel')" name="label">
          <a-input
            v-model:value="form.label"
            :addon-after="domainTail"
            :placeholder="t('devices.labelPh')"
            @input="labelTouched = true"
          />
        </a-form-item>
        <a-form-item :label="t('devices.noteLabel')" name="note">
          <a-input v-model:value="form.note" maxlength="200" />
        </a-form-item>
        <a-form-item :label="t('devices.ttlLabel')" name="ttl">
          <a-select v-model:value="form.ttl" :options="ttlOptions" />
        </a-form-item>
        <a-form-item :label="t('devices.transportLabel')" name="transport">
          <a-select v-model:value="form.transport" :options="transportOptions" />
        </a-form-item>
      </a-form>
    </a-modal>

    <a-modal
      :open="renewTarget !== null"
      :title="t('devices.renewTitle')"
      :confirm-loading="renewing"
      @ok="submitRenew"
      @cancel="renewTarget = null"
    >
      <a-form layout="vertical">
        <a-form-item :label="t('devices.ttlLabel')" :extra="t('devices.renewDlTip')">
          <a-select v-model:value="renewTtl" :options="ttlOptions" />
        </a-form-item>
        <a-form-item :label="t('devices.transportLabel')">
          <a-select v-model:value="renewTransport" :options="transportOptions" />
        </a-form-item>
      </a-form>
    </a-modal>

    <a-modal
      :open="renameTarget !== null"
      :title="t('devices.renameTitle')"
      :confirm-loading="renaming"
      :ok-button-props="{ disabled: !renameValue.trim() || !renameLabelValid }"
      @ok="submitRename"
      @cancel="renameTarget = null"
    >
      <a-form layout="vertical" @submit.prevent>
        <a-form-item :label="t('devices.renameLabel')">
          <a-input v-model:value="renameValue" maxlength="64" />
        </a-form-item>
        <a-form-item :label="t('devices.renameFieldLabel')" :extra="t('devices.renameLabelTip')">
          <a-input
            v-model:value="renameLabel"
            maxlength="26"
            :addon-after="domainTail"
            :status="renameLabelValid ? '' : 'error'"
          />
        </a-form-item>
        <a-form-item :label="t('devices.noteLabel')">
          <a-input v-model:value="renameNote" maxlength="200" />
        </a-form-item>
      </a-form>
    </a-modal>

    <a-modal :open="claim !== null" :footer="null" width="520" @cancel="claim = null">
      <ClaimBox v-if="claim" :claim="claim" />
    </a-modal>
  </div>
</template>

<style scoped>
.toolbar {
  display: flex;
  align-items: center;
  gap: 12px;
  margin-bottom: 12px;
  flex-wrap: wrap;
}

.search {
  max-width: 320px;
  flex: 1 1 200px;
}
.mobile-devices {
  display: none;
}
.quota {
  color: rgba(0, 0, 0, 0.65);
}
.act-group {
  display: inline-flex;
  align-items: center;
  gap: 8px;
  margin-inline-start: auto;
}
.form {
  margin-top: 8px;
}
.dot {
  display: inline-block;
  width: 8px;
  height: 8px;
  border-radius: 50%;
  margin-right: 6px;
}
.online-dot {
  background: #52c41a;
}
.offline-dot {
  background: #bfbfbf;
}
@media (max-width: 767px) {
  .search {
    max-width: none;
    flex-basis: 100%;
  }
  .quota {
    margin-inline-end: auto;
  }
  .act-group {
    flex-shrink: 0;
  }
  .desktop-devices {
    display: none;
  }
  .mobile-devices {
    display: block;
  }
  .device-card + .device-card {
    margin-top: 10px;
  }
  .device-title,
  .device-details {
    display: flex;
    flex-wrap: wrap;
    gap: 6px 10px;
  }
  .device-title,
  .device-address {
    overflow-wrap: anywhere;
  }
  .device-address,
  .device-details {
    margin-top: 5px;
    color: #595959;
  }
  .device-actions {
    margin-top: 10px;
  }
}
</style>
