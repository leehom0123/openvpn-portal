<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { message } from 'ant-design-vue'
import type { TableColumnsType } from 'ant-design-vue'
import { useI18n } from 'vue-i18n'
import { api } from '../../api'
import type { SyncJob } from '../../types'
import { fmtTime } from '../../format'

const { t } = useI18n()

const items = ref<SyncJob[]>([])
const loading = ref(false)

const columns = computed<TableColumnsType<SyncJob>>(() => [
  { title: t('jobs.colId'), dataIndex: 'id', key: 'id', width: 70 },
  { title: t('jobs.colKind'), key: 'kind' },
  { title: t('jobs.colOp'), key: 'op' },
  { title: t('jobs.colCn'), dataIndex: 'cn', key: 'cn', ellipsis: true },
  { title: t('jobs.colState'), key: 'state' },
  { title: t('jobs.colAttempts'), dataIndex: 'attempts', key: 'attempts', width: 60 },
  { title: t('jobs.colError'), dataIndex: 'last_error', key: 'last_error', ellipsis: true },
  { title: t('jobs.colNext'), key: 'next' },
  { title: '', key: 'act', width: 90 }
])

async function load() {
  loading.value = true
  try {
    items.value = await api.adminSyncJobs()
  } finally {
    loading.value = false
  }
}

async function retry(j: SyncJob) {
  await api.adminRetrySyncJob(j.id)
  message.success(t('jobs.retried'))
  load()
}

onMounted(load)
</script>

<template>
  <div>
    <div class="toolbar">
      <a-button @click="load">{{ t('common.refresh') }}</a-button>
      <span class="hint">{{ t('jobs.hint') }}</span>
    </div>
    <a-empty v-if="!loading && items.length === 0" :description="t('jobs.empty')" />
    <a-table
      v-else
      :columns="columns"
      :data-source="items"
      :loading="loading"
      row-key="id"
      size="middle"
      :pagination="{ pageSize: 20, hideOnSinglePage: true }"
    >
      <template #bodyCell="{ column, record }">
        <template v-if="column.key === 'kind'">{{ (record as SyncJob).kind === 'ccd' ? t('jobs.kindCcd') : t('jobs.kindDns') }}</template>
        <template v-else-if="column.key === 'op'">{{ (record as SyncJob).op === 'add' ? t('jobs.opAdd') : t('jobs.opRemove') }}</template>
        <template v-else-if="column.key === 'state'">
          <a-tag :color="(record as SyncJob).state === 'error' ? 'red' : 'orange'">
            {{ (record as SyncJob).state === 'error' ? t('jobs.stateError') : t('jobs.statePending') }}
          </a-tag>
        </template>
        <template v-else-if="column.key === 'next'">{{ fmtTime((record as SyncJob).next_try) }}</template>
        <template v-else-if="column.key === 'act'">
          <a-button size="small" @click="retry(record as SyncJob)">{{ t('jobs.retry') }}</a-button>
        </template>
      </template>
    </a-table>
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
  color: rgba(0, 0, 0, 0.45);
  font-size: 12px;
}
</style>
