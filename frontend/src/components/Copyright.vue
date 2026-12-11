<script setup lang="ts">
// 页脚版权与开源仓库出口（登录页、主界面共用）
import { useI18n } from 'vue-i18n'
import { REPO_URL } from '../store'
const { t } = useI18n()
</script>

<template>
  <div class="copyright">
    {{ t('app.copyright') }} ·
    <a :href="REPO_URL" target="_blank" rel="noopener noreferrer">{{ t('app.sourceLink') }}</a>
  </div>
</template>

<style scoped>
.copyright {
  margin-top: 24px;
  text-align: center;
  color: rgba(0, 0, 0, 0.35);
  font-size: 12px;
}
.copyright a {
  color: inherit;
  text-decoration: none;
}
.copyright a:hover {
  color: #1677ff;
}
</style>
