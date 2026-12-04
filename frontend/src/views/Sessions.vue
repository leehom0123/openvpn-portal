<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { Grid } from 'ant-design-vue'
import type { TableColumnsType } from 'ant-design-vue'
import { useI18n } from 'vue-i18n'
import { api } from '../api'
import type { Device } from '../types'
import { fmtBytes, fmtDurationSince, fmtTime } from '../format'

const { t } = useI18n()

const items = ref<Device[]>([])
const loading = ref(false)
const q = ref('')
const stale = ref(false)
const statusUpdated = ref('')
const ownerFilter = ref<'all' | 'mine' | 'others'>('all')
const filterOptions = computed(() => [
  { value: 'all', label: t('filter.all') },
  { value: 'mine', label: t('filter.mine') },
  { value: 'others', label: t('filter.others') }
])
const shown = computed(() =>
  ownerFilter.value === 'all' ? items.value : items.value.filter((d) => (ownerFilter.value === 'mine') === d.mine)
)

const screens = Grid.useBreakpoint()
const isMobile = computed(() => screens.value.md === false)

const noWrap = () => ({ style: { whiteSpace: 'nowrap' as const } })
const columns = computed<TableColumnsType<Device>>(() => [
  { title: t('sessions.colName'), dataIndex: 'name', key: 'name', ellipsis: true },
  { title: t('sessions.colDomain'), dataIndex: 'domain', key: 'domain', ellipsis: true },
  { title: t('sessions.colIp'), dataIndex: 'vpn_ip', key: 'vpn_ip', width: 116, customCell: noWrap },
  { title: t('sessions.colOwner'), key: 'owner', width: 96 },
  { title: t('sessions.colSince'), key: 'since', width: 130, customCell: noWrap },
  { title: t('sessions.colTraffic'), key: 'traffic', width: 160, customCell: noWrap },
  { title: t('sessions.colAddr'), key: 'real_addr', width: 180, customCell: noWrap }
])

function traffic(d: Device) {
  return `↓${fmtBytes(d.online?.bytes_down)} / ↑${fmtBytes(d.online?.bytes_up)}`
}

async function refreshMeta() {
  try {
    const m = await api.meta()
    stale.value = m.status_stale
    statusUpdated.value = m.status_updated
  } catch {
    /* 忽略：meta 拉取失败不影响列表 */
  }
}

async function load(silent = false) {
  if (!silent) loading.value = true
  try {
    items.value = await api.sessions(q.value.trim(), silent)
  } finally {
    if (!silent) loading.value = false
  }
  refreshMeta()
}

let timer: number | undefined
onMounted(() => {
  load()
  timer = window.setInterval(() => load(true), 15000)
})
onBeforeUnmount(() => {
  if (timer !== undefined) clearInterval(timer)
})
</script>

<template>
  <div>
    <a-alert
      v-if="stale"
      type="warning"
      show-icon
      class="stale"
      :message="t('sessions.staleMsg')"
      :description="t('sessions.staleDesc', { time: fmtTime(statusUpdated) })"
    />
    <div class="toolbar">
      <a-input-search
        v-model:value="q"
        :placeholder="t('sessions.searchPh')"
        class="search"
        allow-clear
        @search="load()"
      />
      <a-radio-group v-model:value="ownerFilter" :options="filterOptions" option-type="button" size="small" button-style="solid" />
      <span class="hint">{{ t('sessions.autoHint') }}</span>
      <span class="act-group">
        <a-button @click="load()">{{ t('common.refresh') }}</a-button>
      </span>
    </div>

    <div v-if="isMobile" class="mobile-sessions"><a-spin :spinning="loading">
      <a-empty v-if="!shown.length && !loading" :description="t('sessions.empty')" />
      <a-card v-for="d in shown" :key="d.id" size="small" class="session-card">
        <div class="session-title">
          <strong>{{ d.name }}</strong>
          <a-tag v-if="d.mine" color="blue">{{ t('common.mine') }}</a-tag>
          <span v-else class="owner">{{ d.owner?.name ?? '-' }}</span>
        </div>
        <div class="session-domain">{{ d.domain }}</div>
        <div class="session-details">
          <span>{{ d.vpn_ip }}</span>
          <span><span class="dot" />{{ fmtDurationSince(d.online?.since) }}</span>
          <span>{{ traffic(d) }}</span>
          <span v-if="d.online?.real_addr">{{ d.online.real_addr }}</span>
        </div>
      </a-card>
    </a-spin></div>

    <a-table
      v-else
      class="desktop-sessions"
      :columns="columns"
      :data-source="shown"
      :loading="loading"
      row-key="id"
      size="middle"
      :pagination="{ pageSize: 20, hideOnSinglePage: true }"
    >
      <template #bodyCell="{ column, record }">
        <template v-if="column.key === 'owner'">
          <a-tag v-if="(record as Device).mine" color="blue">{{ t('common.mine') }}</a-tag>
          <span v-else>{{ (record as Device).owner?.name ?? '-' }}</span>
        </template>
        <template v-else-if="column.key === 'since'">
          <a-tooltip :title="fmtTime((record as Device).online?.since)">
            <span><span class="dot" />{{ fmtDurationSince((record as Device).online?.since) }}</span>
          </a-tooltip>
        </template>
        <template v-else-if="column.key === 'traffic'">
          {{ traffic(record as Device) }}
        </template>
        <template v-else-if="column.key === 'real_addr'">
          {{ (record as Device).online?.real_addr ?? '-' }}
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
  flex-wrap: wrap;
}
.search {
  max-width: 320px;
  flex: 1 1 200px;
}
.act-group {
  display: inline-flex;
  align-items: center;
  gap: 8px;
  margin-inline-start: auto;
  flex-shrink: 0;
}
.stale {
  margin-bottom: 12px;
}
.hint {
  color: rgba(0, 0, 0, 0.45);
  font-size: 12px;
}
.dot {
  display: inline-block;
  width: 8px;
  height: 8px;
  border-radius: 50%;
  margin-right: 6px;
  background: #52c41a;
}
.session-card + .session-card {
  margin-top: 10px;
}
.session-title {
  display: flex;
  align-items: center;
  gap: 8px;
}
.session-title .owner {
  color: #595959;
  font-size: 13px;
}
.session-domain {
  margin-top: 5px;
  color: #595959;
  overflow-wrap: anywhere;
}
.session-details {
  display: flex;
  flex-wrap: wrap;
  gap: 6px 12px;
  margin-top: 5px;
  color: #595959;
}
@media (max-width: 767px) {
  .search {
    max-width: none;
    flex-basis: 100%;
  }
  .hint {
    margin-inline-end: auto;
  }
}
</style>
