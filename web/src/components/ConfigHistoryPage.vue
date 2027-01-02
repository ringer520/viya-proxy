<script setup lang="ts">
import { onActivated, onMounted, ref } from "vue";
import { Copy, Eye, GitCompare, RefreshCw, X } from "@lucide/vue";
import { apiFetch } from "../api";
import { copyText } from "../clipboard";
import { readOnly, csrfToken, showToast } from "../composables/useState";
import { recoverConfig, recoveryBusy, recoveryError } from "../composables/useConfigStatus";
import { t } from "../i18n";
import ConfigTransfer from "./ConfigTransfer.vue";
import { configurationRestored } from "../composables/useConfig";

interface DiffChange { field: string; current: string; target: string }
interface DiffModified { key: string; label: string; changes: DiffChange[] }
interface DiffSection { table: string; label: string; added: string[]; modified: DiffModified[]; removed: string[] }
interface DiffReport {
  checkpoint: string;
  created: string;
  has_changes: boolean;
  summary: { added: number; modified: number; removed: number };
  sections: DiffSection[];
}

interface EffectivePreview {
  json: string;
  hash: string;
  summary: { listeners: number; sites: number; layer4_rules: number; tls_policies: number };
}

const recoveryBackups = ref<{ name: string; updated: string; size: number }[]>([]);
const recoveryListError = ref("");
const diffReport = ref<DiffReport | null>(null);
const diffLoading = ref(false);
const diffError = ref("");

const preview = ref<EffectivePreview | null>(null);
const previewLoading = ref(false);
const previewError = ref("");

async function loadBackups() {
  try {
    const r = await apiFetch("/api/v1/config/backups");
    if (!r.ok) throw Error(t("无法读取恢复点列表"));
    recoveryBackups.value = await r.json();
    recoveryListError.value = "";
  } catch (e) {
    recoveryListError.value = e instanceof Error ? e.message : t("读取失败");
  }
}

async function openDiff(name: string) {
  diffLoading.value = true;
  diffError.value = "";
  diffReport.value = null;
  try {
    const r = await apiFetch(`/api/v1/config/backups/${encodeURIComponent(name)}/diff`);
    const data = await r.json().catch(() => ({}));
    if (!r.ok) throw Error(t(data.error) || t("对比失败"));
    diffReport.value = data as DiffReport;
  } catch (e) {
    diffError.value = e instanceof Error ? t(e.message) : t("对比失败");
  } finally {
    diffLoading.value = false;
  }
}

async function restoreFromDiff() {
  if (!diffReport.value) return;
  const name = diffReport.value.checkpoint;
  diffReport.value = null;
  await recoverConfig(name);
}

async function loadEffectivePreview() {
  previewLoading.value = true;
  previewError.value = "";
  try {
    const r = await apiFetch("/api/v1/config/effective");
    const data = await r.json().catch(() => ({}));
    if (!r.ok) throw Error(t(data.error) || t("读取生效配置失败"));
    preview.value = data as EffectivePreview;
  } catch (e) {
    previewError.value = e instanceof Error ? t(e.message) : t("读取生效配置失败");
  } finally {
    previewLoading.value = false;
  }
}

async function copyEffectiveJSON() {
  if (!preview.value?.json) return;
  await copyText(preview.value.json);
  showToast(t("已复制脱敏配置 JSON"));
}

onMounted(loadBackups);
onActivated(loadBackups);
</script>

<template>
  <ConfigTransfer :csrf="csrfToken" @restored="configurationRestored" />

  <section class="panel recovery-backups">
    <div class="panel-head">
      <div>
        <h2>{{ t("自动恢复点") }}</h2>
        <p>{{ t("本机加密保存，保留最近 5 个日期的可用配置；账号不包含在内。") }}</p>
      </div>
    </div>
    <p v-if="recoveryListError" class="error panel-feedback">{{ recoveryListError }}</p>
    <p v-if="diffError" class="error panel-feedback">{{ diffError }}</p>
    <div v-for="backup in recoveryBackups" :key="backup.name" class="recovery-backup-row">
      <strong>{{ backup.name.replace("auto-", "") }}</strong>
      <time>{{ new Date(backup.updated).toLocaleString() }}</time>
      <div class="recovery-row-actions">
        <button class="secondary" :disabled="diffLoading || recoveryBusy" @click="openDiff(backup.name)">
          <GitCompare :size="14" />{{ t("对比差异") }}
        </button>
        <button class="secondary" :disabled="readOnly || recoveryBusy" @click="recoverConfig(backup.name)">
          {{ t("恢复到此配置") }}
        </button>
      </div>
    </div>
    <p v-if="!recoveryBackups.length" class="empty-state">{{ t("首次成功应用配置后生成恢复点") }}</p>
    <p v-if="recoveryError" class="error panel-feedback">{{ recoveryError }}</p>
  </section>

  <section class="panel effective-preview-panel">
    <div class="panel-head">
      <div>
        <h2>{{ t("生效配置预览（Caddy JSON）") }}</h2>
        <p>{{ t("查看当前编译下发给 Caddy 的完整 JSON，DNS 密钥、密码哈希与私钥路径已自动脱敏。") }}</p>
      </div>
      <div class="recovery-row-actions">
        <button class="secondary" :disabled="previewLoading" @click="loadEffectivePreview">
          <RefreshCw v-if="preview" :size="14" :class="{ spinning: previewLoading }" />
          <Eye v-else :size="14" />
          {{ preview ? t("刷新预览") : t("加载预览") }}
        </button>
        <button v-if="preview" class="secondary" @click="copyEffectiveJSON">
          <Copy :size="14" />{{ t("复制 JSON") }}
        </button>
      </div>
    </div>
    <p v-if="previewError" class="error panel-feedback">{{ previewError }}</p>
    <div v-if="preview" class="effective-preview-body">
      <div class="preview-summary-bar">
        <span class="badge">{{ t("监听端口") }}: {{ preview.summary.listeners }}</span>
        <span class="badge">{{ t("Web 站点") }}: {{ preview.summary.sites }}</span>
        <span class="badge">{{ t("端口转发") }}: {{ preview.summary.layer4_rules }}</span>
        <span class="badge">{{ t("TLS 策略") }}: {{ preview.summary.tls_policies }}</span>
        <code class="preview-hash">SHA-256: {{ preview.hash.slice(0, 16) }}…</code>
      </div>
      <pre class="effective-json-box">{{ preview.json }}</pre>
    </div>
    <div v-else-if="!previewError" class="empty-state">{{ t("点击右上角“加载预览”查看当前生效的脱敏 Caddy JSON 配置。") }}</div>
  </section>

  <Teleport to="body">
    <div v-if="diffReport" class="overlay" v-dialog @click.self="diffReport = null">
      <section class="modal diff-modal" role="dialog" aria-modal="true">
        <div class="modal-top">
          <div>
            <span class="eyebrow">{{ t("恢复点差异对比") }}</span>
            <h2>{{ diffReport.checkpoint.replace("auto-", "") }}</h2>
          </div>
          <button type="button" class="icon-btn" :aria-label="t('关闭')" @click="diffReport = null"><X :size="18" /></button>
        </div>
        <div class="preview-summary-bar">
          <span class="badge diff-add">+{{ diffReport.summary.added }} {{ t("恢复后新增") }}</span>
          <span class="badge diff-mod">~{{ diffReport.summary.modified }} {{ t("变更") }}</span>
          <span class="badge diff-rem">-{{ diffReport.summary.removed }} {{ t("恢复后移除") }}</span>
        </div>
        <p v-if="!diffReport.has_changes" class="empty-state">{{ t("此恢复点与当前配置完全一致，无差异。") }}</p>
        <div v-else class="diff-sections">
          <article v-for="sec in diffReport.sections" :key="sec.table" class="diff-section">
            <h3>{{ t(sec.label) }}</h3>
            <ul v-if="sec.added.length" class="diff-list added">
              <li v-for="item in sec.added" :key="'a-' + item">+ {{ item }}</li>
            </ul>
            <ul v-if="sec.removed.length" class="diff-list removed">
              <li v-for="item in sec.removed" :key="'r-' + item">- {{ item }}</li>
            </ul>
            <div v-for="mod in sec.modified" :key="'m-' + mod.key" class="diff-mod-item">
              <strong>~ {{ mod.label }}</strong>
              <div v-for="chg in mod.changes" :key="chg.field" class="diff-field-row">
                <code>{{ chg.field }}</code>
                <span class="diff-old">{{ chg.current || "∅" }}</span>
                <span>→</span>
                <span class="diff-new">{{ chg.target || "∅" }}</span>
              </div>
            </div>
          </article>
        </div>
        <div class="modal-actions">
          <button type="button" class="secondary" @click="diffReport = null">{{ t("关闭") }}</button>
          <button v-if="diffReport.has_changes" type="button" class="primary" :disabled="readOnly || recoveryBusy" @click="restoreFromDiff">
            {{ t("恢复到此配置") }}
          </button>
        </div>
      </section>
    </div>
  </Teleport>
</template>

<style scoped>
.recovery-row-actions { display: flex; gap: 8px; flex-wrap: wrap; }
.panel-feedback { margin: 12px 22px; }
.effective-preview-body { padding: 16px 22px 20px; display: flex; flex-direction: column; gap: 12px; }
.preview-summary-bar { display: flex; gap: 8px; align-items: center; flex-wrap: wrap; margin: 0; }
.preview-hash { font-size: 11px; color: var(--muted); }
.effective-json-box {
  max-height: 420px; overflow: auto; padding: 14px; border-radius: 10px;
  border: 1px solid var(--line); background: var(--surface-2); color: var(--text);
  font-size: 12px; line-height: 1.5; margin: 0;
}
.diff-modal { max-width: 720px; width: min(720px, 94vw); }
.diff-sections { max-height: 55vh; overflow: auto; display: flex; flex-direction: column; gap: 12px; margin: 12px 0; }
.diff-section { border: 1px solid var(--line); border-radius: 10px; padding: 10px 12px; }
.diff-section h3 { margin: 0 0 8px; font-size: 13px; }
.diff-list { list-style: none; padding: 0; margin: 0 0 6px; font-size: 12px; display: flex; flex-direction: column; gap: 3px; }
.diff-list.added { color: #16a34a; }
.diff-list.removed { color: #e11d48; }
.diff-mod-item { font-size: 12px; margin-top: 6px; }
.diff-field-row { display: flex; gap: 6px; align-items: baseline; flex-wrap: wrap; margin-left: 12px; margin-top: 3px; font-size: 11px; }
.diff-old { color: #e11d48; word-break: break-all; }
.diff-new { color: #16a34a; word-break: break-all; }
.diff-add { color: #16a34a; }
.diff-rem { color: #e11d48; }
</style>
