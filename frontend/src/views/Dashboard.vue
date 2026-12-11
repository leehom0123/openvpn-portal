<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { Grid } from 'ant-design-vue'
import { useI18n } from 'vue-i18n'
import { useRoute, useRouter } from 'vue-router'
import { api } from '../api'
import { store } from '../store'
import type { DashboardSite, TrafficItem, TrafficPeriod } from '../types'
import { fmtBytes, fmtTime } from '../format'

const { t } = useI18n()
const router = useRouter()
const route = useRoute()
const screens = Grid.useBreakpoint()
const isMobile = computed(() => screens.value.md === false)
const isAdmin = computed(() => store.me?.role === 'admin')

// 模式由路由 meta 决定：/dashboard/site 总看板（管理员），/dashboard/mine 个人看板
const mode = computed<'site' | 'mine'>(() => (route.meta.mode === 'mine' ? 'mine' : 'site'))
const segOptions = computed(() => [
  { value: 'site', label: t('dashboard.segSite') },
  { value: 'mine', label: t('dashboard.segMine') }
])
function switchMode(v: string | number) {
  const path = v === 'site' ? '/dashboard/site' : '/dashboard/mine'
  if (router.currentRoute.value.path !== path) void router.push(path)
}
// 模式变化（含前进/后退/直接改 hash）后统一重载，避免 push 与响应到达的时序空窗
watch(mode, () => load())

const loading = ref(false)
const site = ref<DashboardSite | null>(null)
const mineItems = ref<TrafficItem[]>([])
const stale = ref(false)
const statusUpdated = ref('')
const tz = ref('')

const mine = computed(() => mineItems.value.filter((r) => r.mine))
function sumPeriod(key: 'today' | 'week' | 'month'): TrafficPeriod {
  let rx = 0
  let tx = 0
  for (const r of mine.value) {
    rx += r[key]?.rx ?? 0
    tx += r[key]?.tx ?? 0
  }
  return { rx, tx }
}
const mineStats = computed(() => ({
  devices: mine.value.length,
  online: mine.value.filter((r) => r.online).length,
  today: sumPeriod('today'),
  week: sumPeriod('week'),
  month: sumPeriod('month'),
  rate: mine.value.reduce(
    (acc, r) => ({ rx: acc.rx + (r.rate?.rx ?? 0), tx: acc.tx + (r.rate?.tx ?? 0) }),
    { rx: 0, tx: 0 }
  )
}))

function fmtRate(n: number | undefined): string {
  if (n === undefined || n === null || Number.isNaN(n)) return '-'
  return `${fmtBytes(n)} /s`
}
const periodsOf = (src: DashboardSite | typeof mineStats.value) => [
  { key: 'today', label: t('dashboard.today'), p: src.today },
  { key: 'week', label: t('dashboard.week'), p: src.week },
  { key: 'month', label: t('dashboard.month'), p: src.month }
]

async function load(silent = false) {
  if (!silent) loading.value = true
  try {
    const tv = await api.traffic('', silent)
    mineItems.value = tv.items ?? []
    tz.value = tv.tz ?? ''
    site.value = mode.value === 'site' && isAdmin.value ? await api.dashboardSite(silent) : null
    if (mode.value !== 'site') {
      // 个人看板也要知道快照是否过期（在线/离线标记来自同一快照）
      try {
        const m = await api.meta()
        stale.value = m.status_stale
        statusUpdated.value = m.status_updated
      } catch {
        /* 忽略 */
      }
    } else {
      stale.value = site.value ? site.value.status_stale : false
      if (stale.value) {
        try {
          const m = await api.meta()
          statusUpdated.value = m.status_updated
        } catch {
          /* 忽略 */
        }
      }
    }
  } finally {
    if (!silent) loading.value = false
  }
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
  <a-spin :spinning="loading && !site && !mineItems.length">
    <div class="dash">
      <div class="head">
        <h2 class="title">{{ isAdmin ? t('nav.dashboard') : t('nav.dashboardMine') }}</h2>
        <a-segmented
          v-if="isAdmin"
          :value="mode"
          :options="segOptions"
          @change="switchMode"
        />
        <a-space v-else class="quick">
          <a-button size="small" @click="router.push('/devices')">{{ t('dashboard.quickDevices') }}</a-button>
          <a-button size="small" @click="router.push('/sessions')">{{ t('dashboard.quickSessions') }}</a-button>
        </a-space>
      </div>

      <a-alert
        v-if="stale"
        type="warning"
        show-icon
        class="stale"
        :message="t('sessions.staleMsg')"
        :description="t('sessions.staleDesc', { time: fmtTime(statusUpdated) })"
      />

      <!-- 总看板 -->
      <template v-if="mode === 'site' && site">
        <div class="stat-grid">
          <a-card size="small" class="stat">
            <a-statistic :title="t('dashboard.devicesTotal')" :value="site.devices_total" />
            <div class="stat-sub">{{ t('dashboard.devicesActive', { n: site.active }) }}</div>
          </a-card>
          <a-card size="small" class="stat">
            <a-statistic :title="t('dashboard.devicesOnline')" :value="site.online" />
          </a-card>
          <a-card size="small" class="stat">
            <div class="stat-title">{{ t('dashboard.liveRate') }}</div>
            <div class="rate-line down">↓ {{ fmtRate(site.rate.rx) }}</div>
            <div class="rate-line up">↑ {{ fmtRate(site.rate.tx) }}</div>
          </a-card>
        </div>
        <div class="period-grid">
          <a-card v-for="row in periodsOf(site)" :key="row.key" size="small" class="period-card">
            <div class="period-label">{{ row.label }}</div>
            <div class="period-line down">↓ {{ fmtBytes(row.p.rx) }}</div>
            <div class="period-line up">↑ {{ fmtBytes(row.p.tx) }}</div>
          </a-card>
        </div>
        <div class="quick">
          <a-button @click="router.push('/traffic')">{{ t('dashboard.quickTraffic') }}</a-button>
          <a-button @click="router.push('/devices')">{{ t('dashboard.quickDevices') }}</a-button>
          <a-button @click="router.push('/sessions')">{{ t('dashboard.quickSessions') }}</a-button>
        </div>
        <div class="tz-note">{{ t('dashboard.tzNote', { tz }) }}</div>
      </template>

      <!-- 我的看板（两种角色共用） -->
      <template v-else-if="mode === 'mine'">
        <div class="stat-grid">
          <a-card size="small" class="stat">
            <a-statistic :title="t('dashboard.myDevices')" :value="mineStats.devices" />
          </a-card>
          <a-card size="small" class="stat">
            <a-statistic :title="t('dashboard.devicesOnline')" :value="mineStats.online" />
          </a-card>
          <a-card size="small" class="stat">
            <div class="stat-title">{{ t('dashboard.liveRate') }}</div>
            <div class="rate-line down">↓ {{ fmtRate(mineStats.rate.rx) }}</div>
            <div class="rate-line up">↑ {{ fmtRate(mineStats.rate.tx) }}</div>
          </a-card>
        </div>
        <div class="period-grid">
          <a-card v-for="row in periodsOf(mineStats)" :key="row.key" size="small" class="period-card">
            <div class="period-label">{{ row.label }}</div>
            <div class="period-line down">↓ {{ fmtBytes(row.p.rx) }}</div>
            <div class="period-line up">↑ {{ fmtBytes(row.p.tx) }}</div>
          </a-card>
        </div>

        <a-empty v-if="!mine.length" class="empty" :description="t('dashboard.emptyMine')">
          <a-button type="primary" @click="router.push('/devices')">{{ t('dashboard.quickDevices') }}</a-button>
        </a-empty>
        <a-card v-else size="small" :title="t('dashboard.deviceList')" class="dev-list">
          <div v-for="r in mine" :key="r.id" class="dev-row">
            <div class="dev-name">
              <span class="nm">{{ r.name }}</span>
              <a-tag :color="r.online ? 'green' : 'default'">
                {{ r.online ? t('traffic.online') : t('traffic.offline') }}
              </a-tag>
            </div>
            <div class="dev-nums">
              <span class="down">↓ {{ fmtBytes(r.today?.rx) }}</span>
              <span class="up">↑ {{ fmtBytes(r.today?.tx) }}</span>
              <span v-if="r.rate" class="rate-mini">
                <span class="down">↓{{ fmtRate(r.rate.rx) }}</span>
                <span class="up">↑{{ fmtRate(r.rate.tx) }}</span>
              </span>
            </div>
          </div>
          <div class="quick list-foot">
            <a-button size="small" type="link" @click="router.push('/traffic')">{{ t('dashboard.quickTraffic') }}</a-button>
            <a-button size="small" type="link" @click="router.push('/sessions')">{{ t('dashboard.quickSessions') }}</a-button>
          </div>
        </a-card>
        <div class="tz-note">{{ t('dashboard.tzNote', { tz }) }}</div>
      </template>
    </div>
  </a-spin>
</template>

<style scoped>
.dash {
  display: flex;
  flex-direction: column;
  gap: 16px;
}
.head {
  display: flex;
  align-items: center;
  gap: 16px;
  flex-wrap: wrap;
}
.title {
  margin: 0;
  font-size: 18px;
}
.head .quick {
  margin-inline-start: auto;
}
.stale {
  margin: 0;
}
.stat-grid {
  display: grid;
  grid-template-columns: repeat(3, minmax(0, 1fr));
  gap: 12px;
}
.period-grid {
  display: grid;
  grid-template-columns: repeat(3, minmax(0, 1fr));
  gap: 12px;
}
.stat :deep(.ant-statistic-title) {
  color: rgba(0, 0, 0, 0.45);
}
.stat-title {
  color: rgba(0, 0, 0, 0.45);
  font-size: 14px;
  margin-bottom: 4px;
}
.stat-sub {
  margin-top: 4px;
  color: rgba(0, 0, 0, 0.45);
  font-size: 12px;
}
.period-label {
  color: rgba(0, 0, 0, 0.45);
  margin-bottom: 4px;
}
.period-line,
.rate-line {
  font-variant-numeric: tabular-nums;
  white-space: nowrap;
  line-height: 1.6;
  font-size: 15px;
}
.down {
  color: #1677ff;
}
.up {
  color: #fa8c16;
}
.quick {
  display: flex;
  gap: 8px;
  flex-wrap: wrap;
}
.tz-note {
  color: rgba(0, 0, 0, 0.45);
  font-size: 12px;
}
.dev-list .dev-row {
  display: flex;
  align-items: center;
  gap: 12px;
  flex-wrap: wrap;
  padding: 8px 0;
}
.dev-list .dev-row + .dev-row {
  border-top: 1px solid rgba(0, 0, 0, 0.06);
}
.dev-name {
  display: flex;
  align-items: center;
  gap: 8px;
  min-width: 0;
  flex: 1 1 160px;
}
.dev-name .nm {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.dev-nums {
  display: flex;
  align-items: center;
  gap: 12px;
  font-variant-numeric: tabular-nums;
  white-space: nowrap;
}
.rate-mini {
  display: inline-flex;
  gap: 8px;
  font-size: 12px;
}
.list-foot {
  justify-content: flex-end;
  margin-top: 4px;
}
.empty {
  padding: 24px 0;
}
@media (max-width: 767px) {
  .stat-grid,
  .period-grid {
    grid-template-columns: repeat(2, minmax(0, 1fr));
  }
  .head .quick {
    margin-inline-start: 0;
  }
}
</style>
