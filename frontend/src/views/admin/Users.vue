<script setup lang="ts">
import { computed, onMounted, reactive, ref } from 'vue'
import { Grid, message } from 'ant-design-vue'
import type { TableColumnsType } from 'ant-design-vue'
import { useI18n } from 'vue-i18n'
import { api, type UserPatch } from '../../api'
import type { Group, Role, UserRow } from '../../types'
import { fmtTime } from '../../format'

const { t } = useI18n()

const users = ref<UserRow[]>([])
const groups = ref<Group[]>([])
const loading = ref(false)
const q = ref('')
const groupFilter = ref<string | undefined>(undefined)

const groupName = computed(() => {
  const m: Record<string, string> = {}
  for (const g of groups.value) m[g.id] = g.name
  return m
})

const roleOptions = computed(() => [
  { value: 'user', label: t('users.roleUser') },
  { value: 'admin', label: t('users.roleAdmin') }
])
const groupOptions = computed(() =>
  groups.value.map((g) => ({ value: g.id, label: g.name }))
)

const screens = Grid.useBreakpoint()
const isMobile = computed(() => screens.value.md === false)

const columns = computed<TableColumnsType<UserRow>>(() => [
  { title: t('users.colName'), dataIndex: 'name', key: 'name', ellipsis: true },
  { title: t('users.colLogin'), dataIndex: 'sub', key: 'sub', ellipsis: true },
  { title: t('users.colSrc'), key: 'src', width: 80 },
  { title: t('users.colRole'), key: 'role', width: 96 },
  { title: t('users.colGroup'), key: 'group', width: 120, ellipsis: true },
  { title: t('users.colStatus'), key: 'status', width: 88 },
  {
    title: t('users.colDevices'),
    key: 'devices',
    width: 96,
    customHeaderCell: () => ({ title: t('users.colDevicesTip') })
  },
  { title: t('users.colLastLogin'), key: 'last_login', width: 168 },
  { title: t('users.colActions'), key: 'ops', width: 76 }
])

async function load() {
  loading.value = true
  try {
    users.value = await api.adminUsers(q.value.trim(), groupFilter.value)
  } finally {
    loading.value = false
  }
}
async function loadGroups() {
  try {
    groups.value = await api.adminGroups()
  } catch {
    /* 提示已统一弹出 */
  }
}
onMounted(() => {
  loadGroups()
  load()
})

// 编辑弹窗：集中承载角色、组、停用、短域名与口令重置；保存只提交改动项
const editOpen = ref(false)
const saving = ref(false)
const editTarget = ref<UserRow | null>(null)
const editForm = reactive({
  role: 'user' as Role,
  group_id: '',
  disabled: false,
  revokeOnDisable: false,
  password: '',
  shortname: ''
})
const snRe = /^[a-z0-9]([a-z0-9-]{0,24}[a-z0-9])?$/

function openEdit(u: UserRow) {
  editTarget.value = u
  Object.assign(editForm, {
    role: u.role,
    group_id: u.group_id,
    disabled: u.disabled,
    revokeOnDisable: false,
    password: '',
    shortname: u.shortname
  })
  editOpen.value = true
}

const pwdTouched = computed(() => editForm.password !== '')
const snTouched = computed(
  () => editForm.shortname !== '' && editForm.shortname !== (editTarget.value?.shortname ?? '')
)
const snValid = computed(() => !snTouched.value || (snRe.test(editForm.shortname) && !editForm.shortname.includes('--')))
const canSave = computed(
  // 后端 passwordLooksWeak / shortname check 同样规则，先行禁用减少一次往返
  () =>
    snValid.value && (!pwdTouched.value || editForm.password.length >= 8)
)

async function saveEdit() {
  const u = editTarget.value
  if (!u) return
  const patch: UserPatch = {}
  if (editForm.role !== u.role) patch.role = editForm.role
  if (editForm.group_id !== u.group_id) patch.group_id = editForm.group_id
  if (editForm.disabled !== u.disabled) {
    patch.disabled = editForm.disabled
    if (editForm.disabled && editForm.revokeOnDisable) {
      patch.revoke_certificates_on_disable = true
    }
  }
  if (pwdTouched.value) patch.password = editForm.password
  if (snTouched.value && snValid.value) patch.shortname = editForm.shortname
  saving.value = true
  try {
    if (Object.keys(patch).length > 0) {
      await api.adminPatchUser(u.id, patch)
      message.success(t('settings.saved'))
    }
    editOpen.value = false
  } catch {
    /* api 层已弹错，弹窗保持可修正 */
  } finally {
    saving.value = false
    load()
  }
}

// 新建本地账号
const createOpen = ref(false)
const creating = ref(false)
const createForm = reactive({
  sub: '',
  name: '',
  email: '',
  password: '',
  group_id: undefined as string | undefined,
  role: 'user' as Role
})
function openCreate() {
  Object.assign(createForm, { sub: '', name: '', email: '', password: '', group_id: undefined, role: 'user' })
  createOpen.value = true
}
async function createUser() {
  creating.value = true
  try {
    await api.adminCreateUser({
      sub: createForm.sub.trim(),
      name: createForm.name.trim(),
      email: createForm.email.trim() || undefined,
      password: createForm.password,
      group_id: createForm.group_id,
      role: createForm.role
    })
    message.success(t('users.created'))
    createOpen.value = false
    load()
  } catch {
    /* api 层已弹错 */
  } finally {
    creating.value = false
  }
}
</script>

<template>
  <div>
    <div class="toolbar">
      <a-input-search
        v-model:value="q"
        :placeholder="t('users.searchPh')"
        class="search"
        allow-clear
        @search="load"
      />
      <a-select
        v-model:value="groupFilter"
        :options="groupOptions"
        :placeholder="t('users.groupFilter')"
        allow-clear
        style="min-width: 160px"
        @change="load"
      />
      <a-button @click="load">{{ t('common.refresh') }}</a-button>
      <a-button type="primary" @click="openCreate">{{ t('users.create') }}</a-button>
    </div>

    <div v-if="isMobile" class="mobile-users"><a-spin :spinning="loading">
      <a-empty v-if="!users.length && !loading" />
      <a-card v-for="u in users" :key="u.id" size="small" class="user-card">
        <div class="user-line1">
          <strong>{{ u.name }}</strong>
          <a-tag v-if="u.has_password" color="blue">{{ t('users.local') }}</a-tag>
          <a-tag v-else>{{ t('users.ssoTag') }}</a-tag>
          <a-tag v-if="u.role === 'admin'" color="purple">{{ t('users.roleAdmin') }}</a-tag>
          <a-tag v-if="u.disabled" color="red">{{ t('users.statusOff') }}</a-tag>
          <a-tag v-else color="green">{{ t('users.statusOn') }}</a-tag>
          <a-button size="small" class="user-edit" @click="openEdit(u)">{{ t('users.edit') }}</a-button>
        </div>
        <div class="user-line2">{{ u.sub }}</div>
        <div class="user-line3">
          <span>{{ groupName[u.group_id] ?? u.group_id }}</span>
          <span class="dev-counts" :title="t('users.colDevicesTip')">
            <b class="n-active">{{ u.devices?.active ?? 0 }}</b>
            /
            <b class="n-expired">{{ u.devices?.expired ?? 0 }}</b>
            /
            <b class="n-revoked">{{ u.devices?.revoked ?? 0 }}</b>
          </span>
          <span>{{ t('users.colLastLogin') }} {{ fmtTime(u.last_login_at) }}</span>
        </div>
      </a-card>
    </a-spin></div>

    <a-table
      v-else
      :columns="columns"
      :data-source="users"
      :loading="loading"
      row-key="id"
      size="middle"
      :pagination="{ pageSize: 20, hideOnSinglePage: true }"
    >
      <template #bodyCell="{ column, record }">
        <template v-if="column.key === 'src'">
          <a-tag v-if="(record as UserRow).has_password" color="blue">{{ t('users.local') }}</a-tag>
          <a-tag v-else>{{ t('users.ssoTag') }}</a-tag>
        </template>

        <template v-else-if="column.key === 'role'">
          <a-tag v-if="(record as UserRow).role === 'admin'" color="purple">{{ t('users.roleAdmin') }}</a-tag>
          <span v-else>{{ t('users.roleUser') }}</span>
        </template>

        <template v-else-if="column.key === 'group'">
          {{ groupName[(record as UserRow).group_id] ?? (record as UserRow).group_id }}
        </template>

        <template v-else-if="column.key === 'status'">
          <a-tag v-if="(record as UserRow).disabled" color="red">{{ t('users.statusOff') }}</a-tag>
          <a-tag v-else color="green">{{ t('users.statusOn') }}</a-tag>
        </template>

        <template v-else-if="column.key === 'devices'">
          <span class="dev-counts" :title="t('users.colDevicesTip')">
            <b class="n-active">{{ (record as UserRow).devices?.active ?? 0 }}</b>
            /
            <b class="n-expired">{{ (record as UserRow).devices?.expired ?? 0 }}</b>
            /
            <b class="n-revoked">{{ (record as UserRow).devices?.revoked ?? 0 }}</b>
          </span>
        </template>

        <template v-else-if="column.key === 'last_login'">
          {{ fmtTime((record as UserRow).last_login_at) }}
        </template>

        <template v-else-if="column.key === 'ops'">
          <a-button size="small" @click="openEdit(record as UserRow)">{{ t('users.edit') }}</a-button>
        </template>
      </template>
    </a-table>

    <a-modal
      :open="editOpen"
      :title="t('users.editTitle', { name: editTarget?.name ?? '' })"
      :confirm-loading="saving"
      :ok-button-props="{ disabled: !canSave }"
      @ok="saveEdit"
      @cancel="editOpen = false"
    >
      <a-form layout="vertical">
        <a-form-item :label="t('users.displayName')">
          <div class="static-text">{{ editTarget?.name }}</div>
        </a-form-item>
        <a-form-item :label="t('users.username')">
          <div class="static-text">{{ editTarget?.sub }}</div>
        </a-form-item>
        <a-form-item :label="t('users.roleLabel')">
          <a-select v-model:value="editForm.role" :options="roleOptions" />
        </a-form-item>
        <a-form-item :label="t('users.group')">
          <a-select v-model:value="editForm.group_id" :options="groupOptions" />
        </a-form-item>
        <a-form-item>
          <div class="disable-row">
            <a-switch v-model:checked="editForm.disabled" size="small" />
            <span class="disable-label">{{ t('users.disableNow') }}</span>
          </div>
          <template v-if="editForm.disabled">
            <a-checkbox v-model:checked="editForm.revokeOnDisable" class="revoke-check">
              {{ t('users.revokeAllCerts') }}
            </a-checkbox>
          </template>
          <div class="field-tip">{{ t('users.disableHint') }}</div>
        </a-form-item>
        <a-form-item :label="t('users.shortname')" :extra="t('users.shortnameTip')">
          <a-input
            v-model:value="editForm.shortname"
            maxlength="26"
            :status="snTouched && !snValid ? 'error' : ''"
          />
        </a-form-item>
        <a-form-item :label="t('users.pwdNew')" :extra="t('users.resetTip')">
          <a-input-password
            v-model:value="editForm.password"
            :placeholder="t('users.pwdKeepPh')"
            autocomplete="new-password"
            :status="pwdTouched && editForm.password.length < 8 ? 'error' : ''"
          />
        </a-form-item>
      </a-form>
    </a-modal>

    <a-modal
      :open="createOpen"
      :title="t('users.createTitle')"
      :confirm-loading="creating"
      :ok-button-props="{ disabled: !createForm.sub || !createForm.name || createForm.password.length < 8 }"
      @ok="createUser"
      @cancel="createOpen = false"
    >
      <a-form layout="vertical">
        <a-form-item :label="t('users.username')" :extra="t('users.usernameTip')">
          <a-input v-model:value="createForm.sub" maxlength="64" />
        </a-form-item>
        <a-form-item :label="t('users.displayName')">
          <a-input v-model:value="createForm.name" maxlength="60" />
        </a-form-item>
        <a-form-item :label="t('users.email')">
          <a-input v-model:value="createForm.email" maxlength="120" />
        </a-form-item>
        <a-form-item :label="t('users.password')">
          <a-input-password v-model:value="createForm.password" autocomplete="new-password" />
        </a-form-item>
        <a-form-item :label="t('users.group')">
          <a-select v-model:value="createForm.group_id" :options="groupOptions" allow-clear />
        </a-form-item>
        <a-form-item :label="t('users.roleLabel')">
          <a-select v-model:value="createForm.role" :options="roleOptions" />
        </a-form-item>
      </a-form>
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
  max-width: 280px;
}
.dev-counts {
  font-variant-numeric: tabular-nums;
  color: rgba(0, 0, 0, 0.35);
}
.dev-counts b {
  font-weight: 600;
}
.n-active {
  color: #389e0d;
}
.n-expired {
  color: #d46b08;
}
.n-revoked {
  color: #cf1322;
}
.static-text {
  line-height: 22px;
}
.user-card + .user-card {
  margin-top: 8px;
}
.user-line1 {
  display: flex;
  align-items: center;
  gap: 6px;
  flex-wrap: wrap;
}
.user-edit {
  margin-inline-start: auto;
}
.user-line2 {
  margin-top: 4px;
  color: rgba(0, 0, 0, 0.45);
  font-size: 12px;
  overflow-wrap: anywhere;
}
.user-line3 {
  display: flex;
  align-items: center;
  gap: 12px;
  flex-wrap: wrap;
  margin-top: 4px;
  color: rgba(0, 0, 0, 0.45);
  font-size: 12px;
}
.disable-row {
  display: flex;
  align-items: center;
  gap: 8px;
}
.disable-label {
  font-weight: 500;
}
.revoke-check {
  display: block;
  margin: 8px 0 4px;
}
.field-tip {
  margin-top: 6px;
  color: rgba(0, 0, 0, 0.45);
  font-size: 12px;
  line-height: 1.6;
}
</style>
