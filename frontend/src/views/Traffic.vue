<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { Grid } from 'ant-design-vue'
import type { TableColumnsType } from 'ant-design-vue'
import { useI18n } from 'vue-i18n'
import { api } from '../api'
import type { TrafficItem, TrafficPeriod } from '../types'
import { fmtBytes, fmtTime } from '../format'

const { t } = useI18n()

const items = ref<TrafficItem[]>([])
const tz = ref('')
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
const columns = computed<TableColumnsType<TrafficItem>>(() => [
  { title: t('traffic.colDevice'), key: 'device', ellipsis: true },
  { title: t('traffic.colDomain'), dataIndex: 'domain', key: 'domain', ellipsis: true },
  { title: t('traffic.colOwner'), key: 'owner', width: 96 },
  { title: t('traffic.colOnline'), key: 'online', width: 88 },
  { title: t('traffic.colRate'), key: 'rate', width: 170, customCell: noWrap },
  { title: t('traffic.today'), key: 'today', width: 132, customCell: noWrap },
  { title: t('traffic.week'), key: 'week', width: 132, customCell: noWrap },
  { title: t('traffic.month'), key: 'month', width: 132, customCell: noWrap }
])

function hasNumbers(r: TrafficItem): boolean {
  return r.today !== undefined
}
function fmtRate(n: number | undefined): string {
  if (n === undefined || n === null || Number.isNaN(n)) return '-'
  return `${fmtBytes(n)} /s`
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
    const v = await api.traffic(q.value.trim(), silent)
    items.value = v.items ?? []
    tz.value = v.tz ?? ''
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
        :placeholder="t('traffic.searchPh')"
        class="search"
        allow-clear
        @search="load()"
      />
      <a-radio-group v-model:value="ownerFilter" :options="filterOptions" option-type="button" size="small" button-style="solid" />
      <span class="hint">{{ tz ? t('traffic.tzNote', { tz }) : t('traffic.autoHint') }}</span>
      <span class="act-group">
        <a-button @click="load()">{{ t('common.refresh') }}</a-button>
      </span>
    </div>

    <!-- 周期数字：两行，下行蓝↑上行橙，等宽数字 -->
    <template v-if="isMobile">
      <a-spin :spinning="loading">
        <a-empty v-if="!shown.length && !loading" :description="t('traffic.empty')" />
        <a-card v-for="r in shown" :key="r.id" size="small" class="traffic-card">
          <div class="card-line1">
            <strong>{{ r.name }}</strong>
            <a-tag v-if="r.mine" color="blue">{{ t('common.mine') }}</a-tag>
            <span v-else class="owner">{{ r.owner?.name ?? '-' }}</span>
            <a-tag v-if="hasNumbers(r)" :color="r.online ? 'green' : 'default'" class="state-tag">
              {{ r.online ? t('traffic.online') : t('traffic.offline') }}
            </a-tag>
          </div>
          <div class="card-domain">{{ r.domain }}</div>
          <div v-if="!hasNumbers(r)" class="card-noaccess">{{ t('traffic.noAccess') }}</div>
          <template v-else>
            <div class="card-rate">
              <template v-if="r.rate">
                <span class="down">↓ {{ fmtRate(r.rate.rx) }}</span>
                <span class="up">↑ {{ fmtRate(r.rate.tx) }}</span>
              </template>
              <span v-else class="dim">{{ t('traffic.noRate') }}</span>
            </div>
            <div class="card-periods">
              <div v-for="p in (['today', 'week', 'month'] as const)" :key="p" class="period-block">
                <div class="period-label">{{ t(`traffic.${p}`) }}</div>
                <div class="period-line down">↓ {{ fmtBytes((r[p] as TrafficPeriod)?.rx) }}</div>
                <div class="period-line up">↑ {{ fmtBytes((r[p] as TrafficPeriod)?.tx) }}</div>
              </div>
            </div>
          </template>
        </a-card>
      </a-spin>
    </template>

    <a-table
      v-else
      :columns="columns"
      :data-source="shown"
      :loading="loading"
      row-key="id"
      size="middle"
      :pagination="{ pageSize: 20, hideOnSinglePage: true }"
    >
      <template #bodyCell="{ column, record }">
        <template v-if="column.key === 'device'">
          {{ (record as TrafficItem).name }}
        </template>
        <template v-else-if="column.key === 'owner'">
          <a-tag v-if="(record as TrafficItem).mine" color="blue">{{ t('common.mine') }}</a-tag>
          <span v-else>{{ (record as TrafficItem).owner?.name ?? '-' }}</span>
        </template>
        <template v-else-if="column.key === 'online'">
          <a-tag v-if="!hasNumbers(record as TrafficItem)" color="default">-</a-tag>
          <a-tag v-else :color="(record as TrafficItem).online ? 'green' : 'default'">
            {{ (record as TrafficItem).online ? t('traffic.online') : t('traffic.offline') }}
          </a-tag>
        </template>
        <template v-else-if="column.key === 'rate'">
          <template v-if="(record as TrafficItem).rate">
            <div class="rate-line down">↓ {{ fmtRate((record as TrafficItem).rate?.rx) }}</div>
            <div class="rate-line up">↑ {{ fmtRate((record as TrafficItem).rate?.tx) }}</div>
          </template>
          <span v-else class="dim">—</span>
        </template>
        <template v-else-if="column.key === 'today' || column.key === 'week' || column.key === 'month'">
          <template v-if="hasNumbers(record as TrafficItem) && (record as TrafficItem)[column.key as 'today']">
            <div class="period-line down">↓ {{ fmtBytes((record as TrafficItem)[column.key as 'today']?.rx) }}</div>
            <div class="period-line up">↑ {{ fmtBytes((record as TrafficItem)[column.key as 'today']?.tx) }}</div>
          </template>
          <span v-else class="dim">—</span>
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
/* 下行蓝、上行橙；等宽数字便于纵向对齐 */
.down {
  color: #1677ff;
}
.up {
  color: #fa8c16;
}
.period-line,
.rate-line {
  font-variant-numeric: tabular-nums;
  white-space: nowrap;
  line-height: 1.5;
}
.dim {
  color: rgba(0, 0, 0, 0.25);
}
.traffic-card + .traffic-card {
  margin-top: 10px;
}
.card-line1 {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
}
.card-line1 .owner {
  color: #595959;
  font-size: 13px;
}
.state-tag {
  margin-inline-start: auto;
}
.card-domain {
  margin-top: 5px;
  color: #595959;
  overflow-wrap: anywhere;
}
.card-noaccess {
  margin-top: 6px;
  color: rgba(0, 0, 0, 0.45);
  font-size: 13px;
}
.card-rate {
  display: flex;
  gap: 14px;
  margin-top: 6px;
}
.card-rate .down,
.card-rate .up {
  font-variant-numeric: tabular-nums;
}
.card-periods {
  display: grid;
  grid-template-columns: repeat(3, 1fr);
  gap: 8px;
  margin-top: 8px;
  padding-top: 8px;
  border-top: 1px solid rgba(0, 0, 0, 0.06);
}
.period-block {
  min-width: 0;
}
.period-label {
  color: rgba(0, 0, 0, 0.45);
  font-size: 12px;
  margin-bottom: 2px;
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
