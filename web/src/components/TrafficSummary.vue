<script setup lang="ts">
import { computed } from 'vue'
import { Activity, Cable, ArrowUp, ArrowDown } from '@lucide/vue'
import AnimatedMetric from '../AnimatedMetric.vue'
import { webListTotals, forwardListTotals, webListUpdatedAt, forwardListUpdatedAt, webListError, forwardListError } from '../composables/useTraffic'
import { t } from '../i18n'
const props=defineProps<{kind:'web'|'forward'}>()
const total=computed(()=>props.kind==='web'?webListTotals.value:forwardListTotals.value)
const updatedAt=computed(()=>props.kind==='web'?webListUpdatedAt.value:forwardListUpdatedAt.value)
const summaryError=computed(()=>props.kind==='web'?webListError.value:forwardListError.value)
</script>
<template>
  <div class="traffic-summary-strip" :aria-label="t(kind==='web'?'Web 服务近 30 天统计':'端口转发近 30 天统计')">
    <span class="traffic-summary-scope">
      <Activity v-if="kind==='web'" :size="16"/><Cable v-else :size="16"/>
      <span>
        {{t(kind==='web'?'Web 服务':'端口转发')}}
        <small>30d
          <time v-if="updatedAt" :title="t('上次更新')+' '+new Date(updatedAt).toLocaleString()">
            · {{new Date(updatedAt).toLocaleTimeString()}}
          </time>
        </small>
      </span>
    </span>
    <template v-if="updatedAt">
      <span><small>{{t(kind==='web'?'请求数':'连接 / 会话')}}</small><strong><AnimatedMetric :value="total.requests"/></strong></span>
      <span><small><ArrowUp :size="11"/>{{t('上行')}}</small><strong><AnimatedMetric :value="total.upload" format="bytes"/></strong></span>
      <span><small><ArrowDown :size="11"/>{{t('下行')}}</small><strong><AnimatedMetric :value="total.download" format="bytes"/></strong></span>
    </template>
    <small v-if="summaryError" role="alert" class="summary-error">{{summaryError}}</small>
    <small v-else-if="!updatedAt" role="status" class="summary-loading">{{t('正在加载统计')}}</small>
  </div>
</template>
<style scoped>
.summary-error { grid-column: 1 / -1; color: var(--danger); }
.summary-loading { grid-column: 2 / -1; }
</style>
