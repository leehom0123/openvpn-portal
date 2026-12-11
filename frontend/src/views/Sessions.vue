<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { Grid } from 'ant-design-vue'
import type { TableColumnsType } from 'ant-design-vue'
import { useI18n } from 'vue-i18n'
import { api } from '../api'
import type { Device } from '../types'
import { fmtBytes, fmtDurationSince, fmtRate, fmtTime } from '../format'

const { t } = useI18n()

const items = ref<Device[]>([])
const loading = ref(false)
const q = ref('')
const stale = ref(false)
const statusUpdated = ref('')
const ownerFilter = ref<'all' | 'mine' | 'others'>('mine')
const filterOptions = computed(() => [
  { value: 'mine', label: t('filter.mine') },
  { value: 'others', label: t('filter.others') },
  { value: 'all', label: t('filter.all') }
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
  { title: t('sessions.colRate'), key: 'rate', width: 176, customCell: noWrap },
  { title: t('sessions.colTraffic'), key: 'traffic', width: 160, customCell: noWrap },
  { title: t('sessions.colAddr'), key: 'real_addr', width: 180, customCell: noWrap }
])

function traffic(d: Device) {
  return `↓${fmtBytes(d.online?.bytes_down)} / ↑${fmtBytes(d.online?.bytes_up)}`
}

function rate(d: Device) {
  return d.online?.rate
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
          <span class="session-since"><span class="dot" />{{ fmtDurationSince(d.online?.since) }}</span>
        </div>
        <div class="session-net">
          <span class="session-domain">{{ d.domain }}</span>
          <span class="session-ip">{{ d.vpn_ip }}</span>
        </div>
        <div v-if="d.online?.real_addr" class="session-details">
          <span>{{ d.online.real_addr }}</span>
        </div>
        <div class="flow-line">
          <span class="flow-tag">{{ t('sessions.rateTag') }}</span>
          <template v-if="rate(d)">
            <span class="rate-down">↓ {{ fmtRate(rate(d)!.rx) }}</span>
            <span class="rate-up">↑ {{ fmtRate(rate(d)!.tx) }}</span>
          </template>
          <span v-else class="dim">-</span>
        </div>
        <div class="flow-line">
          <span class="flow-tag">{{ t('sessions.totalTag') }}</span>
          <span class="total-txt">{{ traffic(d) }}</span>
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
        <template v-else-if="column.key === 'rate'">
          <template v-if="rate(record as Device)">
            <span class="rate-down">↓ {{ fmtRate(rate(record as Device)!.rx) }}</span>
            <span class="rate-up"> ↑ {{ fmtRate(rate(record as Device)!.tx) }}</span>
          </template>
          <span v-else class="dim">{{ t('traffic.noRate') }}</span>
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
.rate-down {
  color: #1677ff;
}
.rate-up {
  color: #fa8c16;
}
.dim {
  color: rgba(0, 0, 0, 0.25);
}
.flow-line {
  display: flex;
  align-items: baseline;
  gap: 10px;
  margin-top: 4px;
  font-variant-numeric: tabular-nums;
  white-space: nowrap;
}
.flow-tag {
  font-size: 11px;
  color: rgba(0, 0, 0, 0.45);
  min-width: 2.4em;
  flex-shrink: 0;
}
.total-txt {
  color: #595959;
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
.session-since {
  margin-inline-start: auto;
  color: #595959;
  white-space: nowrap;
  flex-shrink: 0;
}
.session-net {
  display: flex;
  align-items: baseline;
  gap: 4px 12px;
  flex-wrap: wrap;
  margin-top: 5px;
}
.session-domain {
  color: #595959;
  overflow-wrap: anywhere;
}
.session-ip {
  color: #595959;
  white-space: nowrap;
  font-variant-numeric: tabular-nums;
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
