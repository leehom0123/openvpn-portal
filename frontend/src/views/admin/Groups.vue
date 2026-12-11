<script setup lang="ts">
import { computed, onMounted, reactive, ref } from 'vue'
import { message } from 'ant-design-vue'
import type { FormInstance, TableColumnsType } from 'ant-design-vue'
import { useI18n } from 'vue-i18n'
import { api } from '../../api'
import type { Group, Visibility } from '../../types'
import { fmtTime } from '../../format'

const { t } = useI18n()

const groups = ref<Group[]>([])
const loading = ref(false)

const columns = computed<TableColumnsType<Group>>(() => [
  { title: t('groups.colName'), dataIndex: 'name', key: 'name' },
  { title: t('groups.colMembers'), dataIndex: 'member_count', key: 'member_count' },
  { title: t('groups.colQuota'), dataIndex: 'quota', key: 'quota' },
  { title: t('groups.colVis'), key: 'visibility' },
  { title: t('groups.colActive'), dataIndex: 'active_devices', key: 'active_devices' },
  { title: t('groups.colComment'), dataIndex: 'comment', key: 'comment', ellipsis: true },
  { title: t('groups.colActions'), key: 'actions', width: 140 }
])

async function load() {
  loading.value = true
  try {
    groups.value = await api.adminGroups()
  } finally {
    loading.value = false
  }
}
onMounted(load)

const visibilityOptions = computed(() =>
  (['user', 'group', 'everyone'] as Visibility[]).map((v) => ({
    value: v,
    label: `${t(`groups.vis.${v}`)} (${v})`
  }))
)
const visibilityColor: Record<Visibility, string> = {
  user: 'default',
  group: 'blue',
  everyone: 'purple'
}

const editOpen = ref(false)
const saving = ref(false)
const editing = ref<Group | null>(null)
const formRef = ref<FormInstance>()
const form = reactive({ name: '', quota: 3, visibility: 'user' as Visibility, comment: '' })
const rules = computed(() => ({
  name: [{ required: true, message: t('groups.nameRequired') }],
  quota: [{ required: true, type: 'number' as const, min: 0, message: t('groups.quotaRequired') }]
}))

function openCreate() {
  editing.value = null
  form.name = ''
  form.quota = 3
  form.visibility = 'user'
  form.comment = ''
  editOpen.value = true
}
function openEdit(g: Group) {
  editing.value = g
  form.name = g.name
  form.quota = g.quota
  form.visibility = g.visibility
  form.comment = g.comment ?? ''
  editOpen.value = true
}

async function save() {
  if (!formRef.value) return
  try {
    await formRef.value.validate()
  } catch {
    return
  }
  saving.value = true
  const body = {
    name: form.name.trim(),
    quota: form.quota,
    visibility: form.visibility,
    comment: form.comment.trim() || undefined
  }
  try {
    if (editing.value) {
      await api.adminPatchGroup(editing.value.id, body)
      message.success(t('groups.updated'))
    } else {
      await api.adminCreateGroup(body)
      message.success(t('groups.createdMsg'))
    }
    editOpen.value = false
    load()
  } catch {
    /* 提示已统一弹出 */
  } finally {
    saving.value = false
  }
}

async function remove(g: Group) {
  try {
    await api.adminDeleteGroup(g.id)
    message.success(t('groups.deletedMsg'))
    load()
  } catch {
    /* 提示已统一弹出 */
  }
}
</script>

<template>
  <div>
    <div class="toolbar">
      <a-button type="primary" @click="openCreate">{{ t('groups.create') }}</a-button>
      <a-button @click="load">{{ t('common.refresh') }}</a-button>
    </div>

    <a-table
      :columns="columns"
      :data-source="groups"
      :loading="loading"
      row-key="id"
      size="middle"
      :pagination="{ pageSize: 20, hideOnSinglePage: true }"
    >
      <template #bodyCell="{ column, record }">
        <template v-if="column.key === 'visibility'">
          <a-tag :color="visibilityColor[(record as Group).visibility]">
            {{ t(`groups.vis.${(record as Group).visibility}`) }}
          </a-tag>
        </template>
        <template v-else-if="column.key === 'actions'">
          <a-space :size="4">
            <a-button size="small" @click="openEdit(record as Group)">{{ t('groups.edit') }}</a-button>
            <a-popconfirm :title="t('groups.deleteTip')" @confirm="remove(record as Group)">
              <a-button size="small" danger>{{ t('groups.delete') }}</a-button>
            </a-popconfirm>
          </a-space>
        </template>
      </template>
      <template #expandedRowRender="{ record }">
        <span>{{ t('groups.createdAt', { created: fmtTime((record as Group).created_at), updated: fmtTime((record as Group).updated_at) }) }}</span>
      </template>
    </a-table>

    <a-modal
      v-model:open="editOpen"
      :title="editing ? t('groups.editTitle') : t('groups.createTitle')"
      :confirm-loading="saving"
      @ok="save"
    >
      <a-form ref="formRef" :model="form" :rules="rules" layout="vertical" style="margin-top: 8px">
        <a-form-item :label="t('groups.nameLabel')" name="name">
          <a-input v-model:value="form.name" maxlength="64" />
        </a-form-item>
        <a-form-item :label="t('groups.quotaLabel')" name="quota">
          <a-input-number v-model:value="form.quota" :min="0" :max="100" style="width: 100%" />
        </a-form-item>
        <a-form-item :label="t('groups.visLabel')" name="visibility">
          <a-select v-model:value="form.visibility" :options="visibilityOptions" />
          <div class="hint">{{ t('groups.visHint') }}</div>
        </a-form-item>
        <a-form-item :label="t('groups.commentLabel')" name="comment">
          <a-input v-model:value="form.comment" maxlength="200" />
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
}
.hint {
  margin-top: 4px;
  color: rgba(0, 0, 0, 0.45);
  font-size: 12px;
}
</style>
