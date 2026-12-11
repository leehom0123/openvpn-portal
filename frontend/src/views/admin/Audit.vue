<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { Grid } from 'ant-design-vue'
import type { TableColumnsType } from 'ant-design-vue'
import { useI18n } from 'vue-i18n'
import { api } from '../../api'
import { AUDIT_ACTIONS, type AuditEntry } from '../../types'
import { fmtTime } from '../../format'

const { t, te } = useI18n()

const PAGE_SIZE = 20

const items = ref<AuditEntry[]>([])
const loading = ref(false)
const offset = ref(0)
const lastCount = ref(0)

const action = ref<string | undefined>(undefined)
const actor = ref('')
// a-range-picker 的值用 any 承载，取时刻时再转 ISO
const range = ref<any>(null)

const screens = Grid.useBreakpoint()
const isMobile = computed(() => screens.value.md === false)

/** `user.login` → `audit.act.user_login`；未收录的动作直接显示原始码 */
function actionLabel(a: string) {
  const key = `audit.act.${a.replace(/[._]/g, '_')}`
  return te(key) ? t(key) : a
}
const actionOptions = computed(() => AUDIT_ACTIONS.map((a) => ({ value: a, label: `${actionLabel(a)} (${a})` })))

const page = computed(() => Math.floor(offset.value / PAGE_SIZE) + 1)
// 后端不返回总数：本页取满则认为还有下一页
const total = computed(() => offset.value + lastCount.value + (lastCount.value === PAGE_SIZE ? 1 : 0))

// 对象列只留可读短标签，uuid 收进展开行
function targetShort(r: AuditEntry) {
  if (!r.target_type) return '-'
  const name = r.target_name || (r.target_id ? r.target_id.slice(0, 8) : '')
  return name ? `${r.target_type}: ${name}` : r.target_type
}
function detailCompact(r: AuditEntry) {
  const d = r.detail as Record<string, unknown> | undefined
  if (!d || Object.keys(d).length === 0) return ''
  return Object.entries(d)
    .map(([k, v]) => `${k}=${typeof v === 'object' ? JSON.stringify(v) : String(v)}`)
    .join(' ')
}

const columns = computed<TableColumnsType<AuditEntry>>(() => [
  { title: t('audit.colTime'), key: 'ts', width: 156, customCell: () => ({ style: { whiteSpace: 'nowrap' } }) },
  { title: t('audit.colAction'), key: 'action', width: 170 },
  { title: t('audit.colActor'), key: 'actor', width: 130, ellipsis: true },
  { title: t('audit.colTarget'), key: 'target', ellipsis: true },
  { title: 'IP', dataIndex: 'ip', key: 'ip', width: 140, customCell: () => ({ style: { whiteSpace: 'nowrap' } }) }
])

async function load() {
  loading.value = true
  try {
    const [from, to] = range.value ?? []
    const rows = await api.adminAudit({
      action: action.value,
      actor: actor.value.trim() || undefined,
      from: from ? new Date(from).toISOString() : undefined,
      to: to ? new Date(to).toISOString() : undefined,
      limit: PAGE_SIZE,
      offset: offset.value
    })
    items.value = rows
    lastCount.value = rows.length
  } finally {
    loading.value = false
  }
}
onMounted(load)

function search() {
  offset.value = 0
  load()
}
function reset() {
  action.value = undefined
  actor.value = ''
  range.value = null
  search()
}
function onPage(p: number) {
  offset.value = (p - 1) * PAGE_SIZE
  load()
}
</script>

<template>
  <div>
    <div class="toolbar">
      <div class="filters">
        <a-select
          v-model:value="action"
          :options="actionOptions"
          :placeholder="t('audit.actionPh')"
          allow-clear
          class="f-action"
          @change="search"
        />
        <a-range-picker v-model:value="range" show-time class="f-range" @change="search" />
        <a-input-search
          v-model:value="actor"
          :placeholder="t('audit.actorPh')"
          class="f-actor"
          allow-clear
          @search="search"
        />
      </div>
      <span class="act-group">
        <a-button @click="reset">{{ t('audit.reset') }}</a-button>
        <a-button @click="load">{{ t('common.refresh') }}</a-button>
      </span>
    </div>

    <div v-if="isMobile" class="mobile-audit"><a-spin :spinning="loading">
      <a-empty v-if="!items.length && !loading" />
      <a-card v-for="r in items" :key="r.id" size="small" class="audit-card">
        <div class="audit-line1">
          <a-tag>{{ actionLabel(r.action) }}</a-tag>
          <span class="audit-target">{{ targetShort(r) }}</span>
        </div>
        <div class="audit-line2">
          <span>{{ fmtTime(r.ts) }}</span>
          <span>{{ r.actor_name ?? t('audit.system') }}</span>
          <span v-if="r.ip">{{ r.ip }}</span>
        </div>
        <div v-if="detailCompact(r)" class="audit-detail">{{ detailCompact(r) }}</div>
      </a-card>
    </a-spin></div>

    <a-table
      v-else
      :columns="columns"
      :data-source="items"
      :loading="loading"
      row-key="id"
      size="middle"
      :pagination="false"
    >
      <template #bodyCell="{ column, record }">
        <template v-if="column.key === 'ts'">
          {{ fmtTime((record as AuditEntry).ts) }}
        </template>
        <template v-else-if="column.key === 'action'">
          <a-tag>{{ actionLabel((record as AuditEntry).action) }}</a-tag>
          <span class="code">{{ (record as AuditEntry).action }}</span>
        </template>
        <template v-else-if="column.key === 'actor'">
          {{ (record as AuditEntry).actor_name ?? t('audit.system') }}
        </template>
        <template v-else-if="column.key === 'target'">
          {{ targetShort(record as AuditEntry) }}
        </template>
      </template>
      <template #expandedRowRender="{ record }">
        <div class="ex-line code">
          {{ (record as AuditEntry).target_type }} {{ (record as AuditEntry).target_id }}
        </div>
        <pre class="detail">{{ JSON.stringify((record as AuditEntry).detail, null, 2) }}</pre>
      </template>
    </a-table>

    <div class="pager">
      <a-pagination
        :current="page"
        :page-size="PAGE_SIZE"
        :total="total"
        size="small"
        @change="onPage"
      />
    </div>
  </div>
</template>

<style scoped>
.toolbar {
  display: flex;
  align-items: flex-start;
  gap: 12px;
  margin-bottom: 12px;
  flex-wrap: wrap;
}
.filters {
  display: flex;
  align-items: center;
  gap: 12px;
  flex-wrap: wrap;
  flex: 1 1 auto;
  min-width: 0;
}
.f-action {
  min-width: 0;
  max-width: 260px;
  flex: 1 1 200px;
}
.f-range {
  width: 380px;
  max-width: 100%;
  min-width: 0;
}
.f-actor {
  min-width: 0;
  max-width: 220px;
  flex: 1 1 160px;
}
.act-group {
  display: inline-flex;
  align-items: center;
  gap: 8px;
  flex-shrink: 0;
}
.code {
  color: rgba(0, 0, 0, 0.45);
  font-size: 12px;
}
.ex-line {
  margin-bottom: 4px;
}
.detail {
  margin: 0;
  font-size: 12px;
}
.pager {
  display: flex;
  justify-content: flex-end;
  margin-top: 12px;
}
.audit-card + .audit-card {
  margin-top: 8px;
}
.audit-line1 {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
}
.audit-target {
  color: #262626;
  overflow-wrap: anywhere;
}
.audit-line2 {
  display: flex;
  gap: 12px;
  flex-wrap: wrap;
  margin-top: 4px;
  color: rgba(0, 0, 0, 0.45);
  font-size: 12px;
}
.audit-detail {
  margin-top: 4px;
  color: rgba(0, 0, 0, 0.45);
  font-size: 12px;
  overflow-wrap: anywhere;
}
@media (max-width: 767px) {
  .f-action,
  .f-actor {
    flex: 1 1 45%;
    max-width: none;
  }
  .f-range {
    flex-basis: 100%;
  }
}
</style>
