<script setup lang="ts">
import {t} from '../i18n'
import { formatBytes } from '../format'
import {ipBans,readOnly} from '../composables/useState'
import {openBan,openBanForIP} from '../composables/useNetwork'
import type { AccessLogEvent } from '../types'
function inspectRule(id:number){const rule=ipBans.value.find(b=>b.id===id);if(rule)openBan(rule)}
function clientIPOf(event:AccessLogEvent){return (event.request?.client_ip || event.request?.remote_ip || '').trim()}
function quickBan(event:AccessLogEvent,fallbackDomain?:string){const ip=clientIPOf(event);if(!ip)return;openBanForIP(ip,event.request?.host||fallbackDomain||'',t('从访问日志封禁'))}

defineProps<{events:AccessLogEvent[];loading?:boolean;error?:string;limit?:number;showHost?:boolean;siteDomain?:string}>()
</script>
<template>
  <p v-if="loading && !events.length" class="site-log-empty">{{t('正在读取访问日志…')}}</p>
  <p v-else-if="error" class="site-log-empty">{{ error }}</p>
  <p v-else-if="!events.length" class="site-log-empty">{{t('暂无该站点的访问记录。收到请求后约 2 秒更新。')}}</p>
  <div v-else class="site-log-table-scroll"><table class="site-log-table"><thead><tr><th>{{t('时间 / 来源 IP')}}</th><th>{{t('请求')}}</th><th>{{t('状态')}}</th><th>{{t('上行 / 下行')}}</th><th>{{t('耗时')}}</th></tr></thead><tbody><tr v-for="(event,index) in events.slice(0,Math.min(200,Math.max(1,limit||50)))" :key="index"><td>{{ new Date(event.ts*1000).toLocaleString() }}<small class="log-ip-cell"><span>{{ clientIPOf(event) || '—' }}</span><button v-if="!readOnly && clientIPOf(event)" type="button" class="op-rule-link log-ban-btn" :title="t('封禁此来源 IP')" @click="quickBan(event,siteDomain)">{{t('封禁')}}</button></small></td><td><b>{{ event.request?.method||'—' }}</b><small v-if="showHost">{{event.request?.host||'—'}}</small><div class="log-path" :title="event.request?.uri">{{ event.request?.uri||'/' }}</div></td><td><em class="http-status" :class="{failed:event.status>=400}">{{ event.status }}</em><button v-if="event.access_rule_id" class="op-rule-link" type="button" :disabled="readOnly||!ipBans.some(b=>b.id===event.access_rule_id)" :title="t('查看命中的访问规则')" @click="inspectRule(event.access_rule_id)">{{t('规则')}} #{{event.access_rule_id}}</button></td><td>{{ formatBytes(event.bytes_read || 0) }}<small>{{ formatBytes(event.size || 0) }}</small></td><td>{{ ((event.duration||0)*1000).toFixed(1) }} ms</td></tr></tbody></table></div>
</template>
<style scoped>
.log-ip-cell{display:inline-flex;align-items:center;gap:6px;flex-wrap:wrap}
.log-ban-btn{padding:1px 6px;font-size:10px;line-height:1.4}
</style>
