<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import type { Claim } from '../types'

const props = defineProps<{ claim: Claim }>()
const { t } = useI18n()

const now = ref(Date.now())
let timer: number | undefined
onMounted(() => {
  timer = window.setInterval(() => {
    now.value = Date.now()
  }, 1000)
})
onBeforeUnmount(() => {
  if (timer !== undefined) clearInterval(timer)
})

const expired = computed(() => new Date(props.claim.expires_at).getTime() <= now.value)
const countdown = computed(() => {
  const s = Math.max(0, Math.floor((new Date(props.claim.expires_at).getTime() - now.value) / 1000))
  const d = Math.floor(s / 86400)
  const h = Math.floor((s % 86400) / 3600)
  const m = Math.floor((s % 3600) / 60)
  const sec = s % 60
  if (d > 0) return `${d}d ${h}h`
  if (h > 0) return `${h}h ${m}m`
  return `${m}m ${sec}s`
})
</script>

<template>
  <a-result status="success" :title="t('claim.title')" :sub-title="t('claim.subTitle')">
    <template #extra>
      <div class="box">
        <a-button type="primary" :disabled="expired" :href="claim.url" target="_blank">
          {{ expired ? t('claim.expiredBtn') : t('claim.download') }}
        </a-button>
        <p v-if="!expired" class="cd">{{ t('claim.remaining', { time: countdown }) }}</p>
        <p v-else class="cd">{{ t('claim.expiredLine') }}</p>
        <a-alert type="warning" show-icon :message="t('claim.keepSecret')" />
      </div>
    </template>
  </a-result>
</template>

<style scoped>
.box {
  text-align: center;
}
.cd {
  margin: 12px 0;
  color: rgba(0, 0, 0, 0.45);
}
</style>
