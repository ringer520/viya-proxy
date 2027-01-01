<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from "vue";
import { Download, Loader2, RefreshCw, ScrollText, ShieldAlert, ShieldCheck, X } from "@lucide/vue";
import { apiFetch } from "../api";
import { t } from "../i18n";
import { isRecoverableProxyDisconnect, shouldIgnoreProgressSnapshot } from "../utils/updateRecovery";
import {
  authenticated,
  caddyInstalled,
  caddyRunning,
  csrfToken,
  engineModalOpen,
  online,
  readOnly,
  showToast,
} from "../composables/useState";

interface EngineStatus {
  installed: boolean;
  running: boolean;
  admin_ready: boolean;
  ready: boolean;
  current_version?: string;
  current_tag?: string;
  required_tag: string;
  latest_tag?: string;
  update_available: boolean;
  release_url?: string;
  notes?: string;
  in_docker: boolean;
  can_manage: boolean;
  storage_mode: string;
  active_source?: string;
  checked_at?: string;
  error?: string;
}

interface EngineProgressPayload {
  run_id?: number;
  active?: boolean;
  done?: boolean;
  success?: boolean;
  stage?: string;
  percent?: number;
  warning?: string;
  error?: string;
}

const status = ref<EngineStatus | null>(null);
const checking = ref(false);
const busy = ref(false);
const progress = ref(0);
const stage = ref("");
const error = ref("");
const warning = ref("");
const message = ref("");
const offlineFile = ref<File | null>(null);
const offlineSha = ref("");
const offlineTag = ref("");
function onOfflineCaddyFile(e: Event) {
  const el = e.target as HTMLInputElement;
  offlineFile.value = el.files?.[0] || null;
}
async function runOfflineUpload() {
  if (!canAct.value || !offlineFile.value) return;
  busy.value = true;
  error.value = "";
  warning.value = "";
  message.value = "";
  progress.value = 10;
  stage.value = t("正在上传离线核心包");
  const prior = await fetchProgressSnapshot();
  const initialRunId = Number(prior?.run_id) || 0;
  pollTimer = setInterval(() => void pollProgress(initialRunId), 600);
  const fd = new FormData();
  fd.append("file", offlineFile.value);
  if (offlineSha.value.trim()) fd.append("sha256", offlineSha.value.trim());
  if (offlineTag.value.trim()) fd.append("tag", offlineTag.value.trim());
  try {
    let r: Response | undefined;
    try {
      r = await apiFetch("/api/v1/caddy/engine/upload", {
        method: "POST",
        headers: { "X-CSRF-Token": csrfToken.value },
        body: fd,
        signal: controller.signal,
      });
    } catch (e) {
      if (!(e instanceof TypeError) || !alive) throw e;
      if (pollTimer) { clearInterval(pollTimer); pollTimer = undefined; }
      await recoverAfterProxyRestart(initialRunId);
      return;
    }
    const data = await r.json().catch(() => null);
    if (!alive) return;
    if (!r.ok) {
      if (isRecoverableProxyDisconnect(r.status, data)) {
        if (pollTimer) { clearInterval(pollTimer); pollTimer = undefined; }
        await recoverAfterProxyRestart(initialRunId);
        return;
      }
      const errMsg = data && typeof data === "object" && "error" in data ? String((data as { error?: unknown }).error || "") : "";
      throw Error(t(errMsg) || t("操作失败"));
    }
    const payload = (data && typeof data === "object" ? data : {}) as { warning?: string };
    warning.value = payload.warning ? t(payload.warning) : "";
    progress.value = 100;
    stage.value = t("Caddy 核心已就绪");
    message.value = t("Caddy 核心已就绪");
    showToast(t("Caddy 核心已就绪"));
    caddyInstalled.value = true;
    offlineFile.value = null;
    await refreshHealthAndStatus();
  } catch (e) {
    if (alive) error.value = e instanceof Error ? t(e.message) : t("操作失败");
  } finally {
    if (pollTimer) { clearInterval(pollTimer); pollTimer = undefined; }
    if (alive) busy.value = false;
  }
}
let pollTimer: ReturnType<typeof setInterval> | undefined;
let pollBusy = false;
let alive = true;
const controller = new AbortController();

const effectiveInstalled = computed(() => caddyInstalled.value);
const effectiveOnline = computed(() => online.value);
const updateAvailable = computed(() => !!(effectiveInstalled.value && status.value?.update_available));

const storageLocationLabel = computed(() => {
  const source = status.value?.active_source;
  if (source === "image") return t("镜像内置（更新将存入数据目录）");
  if (source === "data_dir") return t("数据目录（持久化）");
  if (source === "system") return t("系统引擎目录");
  return status.value?.storage_mode === "data_dir" ? t("数据目录（持久化）") : t("系统引擎目录");
});

const statusLabel = computed(() => {
  if (!effectiveInstalled.value) return t("缺少核心");
  if (effectiveOnline.value) return t("引擎正常");
  return t("引擎未就绪");
});

const pillClass = computed(() => ({
  warn: !effectiveInstalled.value,
  bad: effectiveInstalled.value && !effectiveOnline.value,
  "has-update": updateAvailable.value,
}));

const dotClass = computed(() => ({
  ok: effectiveInstalled.value && effectiveOnline.value,
  warn: !effectiveInstalled.value,
  bad: effectiveInstalled.value && !effectiveOnline.value,
}));

const stateBadgeText = computed(() => {
  if (!effectiveInstalled.value) return t("未安装");
  if (effectiveOnline.value) return t("已就绪");
  return t("异常 / 未就绪");
});

const stateBadgeClass = computed(() => {
  if (!effectiveInstalled.value) return "warn";
  if (effectiveOnline.value) return "ok";
  return "bad";
});

const actionLabel = computed(() => {
  if (busy.value) return t("正在处理…");
  if (!effectiveInstalled.value) return t("下载并安装 Caddy 核心");
  if (updateAvailable.value) return t("更新 Caddy 核心");
  return t("重装 / 修复核心");
});

const actionType = computed<"install" | "update" | "reinstall">(() => {
  if (!effectiveInstalled.value) return "install";
  if (updateAvailable.value) return "update";
  return "reinstall";
});

const canAct = computed(() => !readOnly.value && !!status.value?.can_manage && !busy.value);

async function loadStatus(refresh = false, silent = false) {
  if (checking.value || busy.value || !authenticated.value) return;
  checking.value = true;
  if (!silent) {
    error.value = "";
    message.value = "";
  }
  try {
    const r = await apiFetch(`/api/v1/caddy/engine${refresh ? "?refresh=1" : ""}`, {
      signal: controller.signal,
    });
    const data = await r.json().catch(() => ({}));
    if (!alive) return;
    if (!r.ok) {
      if (!silent) error.value = t(data.error) || t("读取引擎状态失败");
      return;
    }
    const next = data as EngineStatus;
    status.value = next;
    caddyInstalled.value = next.installed;
    caddyRunning.value = next.running;
    online.value = !!(next.running && next.admin_ready && next.ready);
    if (!silent) {
      if (next.error) error.value = t(next.error);
      else if (refresh && next.installed) {
        message.value = next.update_available ? t("发现新版本") : t("当前已是最新版本");
      }
    }
  } catch (e) {
    if (!alive || silent) return;
    error.value = e instanceof Error ? t(e.message) : t("读取引擎状态失败");
  } finally {
    if (alive) checking.value = false;
  }
}

async function fetchProgressSnapshot(): Promise<EngineProgressPayload | null> {
  try {
    const r = await apiFetch("/api/v1/caddy/engine/update/status", { signal: controller.signal });
    if (!r.ok) return null;
    return (await r.json()) as EngineProgressPayload;
  } catch {
    return null;
  }
}

async function pollProgress(initialRunId: number) {
  if (pollBusy || !alive) return;
  pollBusy = true;
  try {
    const data = await fetchProgressSnapshot();
    if (!alive || !data) return;
    if (shouldIgnoreProgressSnapshot(data.run_id, initialRunId)) return;
    if (data.stage && data.stage !== "idle") stage.value = t(data.stage);
    if (Number.isFinite(Number(data.percent))) {
      progress.value = Math.max(progress.value, Math.min(100, Number(data.percent)));
    }
    if (data.warning) warning.value = t(data.warning);
  } finally {
    pollBusy = false;
  }
}

async function recoverAfterProxyRestart(initialRunId: number) {
  stage.value = t("正在等待 Caddy 核心恢复");
  progress.value = Math.max(progress.value, 94);
  const deadline = Date.now() + 60_000;
  while (alive && Date.now() < deadline) {
    await new Promise((resolve) => setTimeout(resolve, 1000));
    if (!alive) return;
    const data = await fetchProgressSnapshot();
    if (!data) continue;
    if (shouldIgnoreProgressSnapshot(data.run_id, initialRunId)) continue;
    if (data.stage && data.stage !== "idle") stage.value = t(data.stage);
    if (Number.isFinite(Number(data.percent))) {
      progress.value = Math.max(progress.value, Math.min(100, Number(data.percent)));
    }
    if (!data.active && (data.done || data.percent === 100 || data.error)) {
      if (data.error) throw Error(t(data.error));
      warning.value = data.warning ? t(data.warning) : "";
      progress.value = 100;
      stage.value = t("Caddy 核心已就绪");
      message.value = t("Caddy 核心已就绪");
      showToast(t("Caddy 核心已就绪"));
      caddyInstalled.value = true;
      await refreshHealthAndStatus();
      return;
    }
  }
  throw Error(t("Caddy 核心尚未恢复，请稍后刷新页面确认状态"));
}

async function runAction() {
  if (!canAct.value) return;
  busy.value = true;
  error.value = "";
  warning.value = "";
  message.value = "";
  progress.value = 2;
  stage.value = t("正在检查 Caddy 核心版本");
  const prior = await fetchProgressSnapshot();
  const initialRunId = Number(prior?.run_id) || 0;
  pollTimer = setInterval(() => void pollProgress(initialRunId), 600);
  try {
    let r: Response | undefined;
    try {
      r = await apiFetch("/api/v1/caddy/engine/update", {
        method: "POST",
        headers: {
          "Content-Type": "application/json",
          "X-CSRF-Token": csrfToken.value,
        },
        body: JSON.stringify({ action: actionType.value }),
        signal: controller.signal,
      });
    } catch (e) {
      if (!(e instanceof TypeError) || !alive) throw e;
      if (pollTimer) {
        clearInterval(pollTimer);
        pollTimer = undefined;
      }
      await recoverAfterProxyRestart(initialRunId);
      return;
    }
    const data = await r.json().catch(() => null);
    if (!alive) return;
    if (!r.ok) {
      if (isRecoverableProxyDisconnect(r.status, data)) {
        if (pollTimer) {
          clearInterval(pollTimer);
          pollTimer = undefined;
        }
        await recoverAfterProxyRestart(initialRunId);
        return;
      }
      const errMsg = data && typeof data === "object" && "error" in data ? String((data as { error?: unknown }).error || "") : "";
      throw Error(t(errMsg) || t("操作失败"));
    }
    const payload = (data && typeof data === "object" ? data : {}) as { warning?: string };
    warning.value = payload.warning ? t(payload.warning) : "";
    progress.value = 100;
    stage.value = t("Caddy 核心已就绪");
    message.value = t("Caddy 核心已就绪");
    showToast(t("Caddy 核心已就绪"));
    caddyInstalled.value = true;
    await refreshHealthAndStatus();
  } catch (e) {
    if (alive) error.value = e instanceof Error ? t(e.message) : t("操作失败");
  } finally {
    if (pollTimer) {
      clearInterval(pollTimer);
      pollTimer = undefined;
    }
    if (alive) busy.value = false;
  }
}

async function refreshHealthAndStatus() {
  try {
    const hr = await apiFetch("/api/v1/health", { signal: controller.signal });
    if (hr.ok) {
      const h = await hr.json();
      online.value = !!(h?.ok && h?.caddy_ready);
      caddyInstalled.value = h?.caddy_installed !== false;
      caddyRunning.value = !!h?.caddy_running;
    }
  } catch {
    // ignore
  }
  await loadStatus(false, true);
}

function closeModal() {
  if (busy.value) return;
  engineModalOpen.value = false;
}

function openLogs() {
  if (busy.value) return;
  engineModalOpen.value = false;
  window.location.hash = "#access-logs";
}

watch(engineModalOpen, (open) => {
  if (open) void loadStatus(false, false);
});

watch(authenticated, (isAuth) => {
  if (!isAuth) {
    status.value = null;
    error.value = "";
    warning.value = "";
    message.value = "";
    busy.value = false;
    progress.value = 0;
    stage.value = "";
    engineModalOpen.value = false;
  } else {
    void loadStatus(false, true);
  }
});

onMounted(() => {
  if (authenticated.value) void loadStatus(false, true);
});

onBeforeUnmount(() => {
  alive = false;
  controller.abort();
  if (pollTimer) clearInterval(pollTimer);
});
</script>

<template>
  <button
    type="button"
    class="engine-pill engine-pill-btn"
    :class="pillClass"
    :aria-label="statusLabel"
    :aria-expanded="engineModalOpen"
    aria-haspopup="dialog"
    :title="t('查看 Caddy 核心状态、安装或独立更新')"
    @click="engineModalOpen = true"
  >
    <i class="dot" :class="dotClass" aria-hidden="true" />
    <span>{{ statusLabel }}</span>
    <small v-if="updateAvailable" class="engine-pill-badge">{{ t("可更新") }}</small>
  </button>

  <Teleport to="body">
    <div v-if="engineModalOpen" class="overlay" v-dialog>
      <section class="modal engine-modal" role="dialog" aria-modal="true">
        <div class="modal-top">
          <div>
            <span class="eyebrow">Caddy Engine</span>
            <h2>
              <ShieldAlert v-if="!effectiveInstalled || !effectiveOnline" :size="20" />
              <ShieldCheck v-else :size="20" />
              {{ t("Caddy 核心") }}
            </h2>
          </div>
          <button
            type="button"
            class="icon-btn"
            data-close
            :disabled="busy"
            :aria-label="t('关闭引擎状态窗口')"
            @click="closeModal"
          >
            <X :size="18" />
          </button>
        </div>

        <div class="engine-state-grid">
          <div class="engine-state-cell">
            <small>{{ t("运行状态") }}</small>
            <span class="engine-state-badge" :class="stateBadgeClass">{{ stateBadgeText }}</span>
          </div>
          <div class="engine-state-cell">
            <small>{{ t("当前版本") }}</small>
            <strong>{{ status?.current_version || (effectiveInstalled ? t("未知（旧版内置）") : t("未检测到")) }}</strong>
          </div>
          <div class="engine-state-cell">
            <small>{{ t("当前标签") }}</small>
            <code>{{ status?.current_tag || (effectiveInstalled ? t("未知（旧版内置）") : "—") }}</code>
          </div>
          <div class="engine-state-cell">
            <small>{{ updateAvailable ? t("最新版本") : t("推荐标签") }}</small>
            <code>{{ status?.latest_tag || status?.required_tag || "—" }}</code>
          </div>
          <div class="engine-state-cell">
            <small>{{ t("存储位置") }}</small>
            <span>{{ storageLocationLabel }}</span>
          </div>
        </div>

        <p v-if="status?.in_docker" class="engine-note">
          {{ t("网页更新的 Caddy 核心会保存在 /var/lib/viya/bin/caddy，重建容器不丢失；若新镜像内置更新版本，将自动优先使用镜像核心。") }}
        </p>
        <p class="engine-note muted">
          {{ t("日常面板更新只替换 Viya 主程序，不会重复下载 Caddy 核心。") }}
        </p>

        <div v-if="busy" class="engine-progress" role="status">
          <div>
            <span>{{ stage }}</span>
            <b>{{ progress }}%</b>
          </div>
          <progress :value="progress" max="100">{{ progress }}%</progress>
        </div>

        <p v-if="error" class="error engine-feedback" role="alert">{{ error }}</p>
        <div v-if="warning" class="settings-notice update-warning engine-feedback" role="status">
          <span>{{ warning }}</span>
          <button type="button" class="icon-btn" :aria-label="t('关闭提示')" @click="warning = ''">×</button>
        </div>
        <p v-if="message" class="probe-ok engine-feedback" role="status">{{ message }}</p>

        <p v-if="status && !status.can_manage" class="engine-note">
          {{ t("当前运行环境不支持在网页中安装或更新 Caddy 核心（仅支持 Linux）。") }}
        </p>
        <p v-else-if="readOnly" class="engine-note">
          {{ t("只读账号不能安装或更新 Caddy 核心，请联系管理员。") }}
        </p>
        <p v-else class="engine-note muted">
          {{ t("安装或更新仅重启 Caddy 进程，面板保持在线；若新核心启动失败将自动回滚。") }}
        </p>

        <details v-if="status?.can_manage && !readOnly" class="settings-release-notes engine-notes">
          <summary>{{ t("离线上传 Caddy 核心") }}</summary>
          <div class="offline-upload-box">
            <input type="file" :disabled="busy" @change="onOfflineCaddyFile" />
            <input v-model="offlineTag" type="text" :placeholder="t('可选：版本标签（如 caddy-v2.11.7-r2）')" :disabled="busy" autocomplete="off" spellcheck="false" />
            <input v-model="offlineSha" type="text" :placeholder="t('可选：SHA-256 校验值')" :disabled="busy" autocomplete="off" spellcheck="false" />
            <button type="button" class="secondary" :disabled="!offlineFile || busy" @click="runOfflineUpload">
              <Download :size="14" />{{ t("上传并应用核心") }}
            </button>
          </div>
        </details>
        <details v-if="status?.notes" class="settings-release-notes engine-notes">
          <summary>{{ t("更新说明") }}</summary>
          <pre>{{ status.notes }}</pre>
        </details>

        <div class="engine-links">
          <a
            v-if="status?.release_url"
            :href="status.release_url"
            target="_blank"
            rel="noopener noreferrer"
            class="settings-release-link"
          >
            {{ t("查看更新日志") }} ↗
          </a>
          <button
            v-if="effectiveInstalled && !effectiveOnline"
            type="button"
            class="engine-log-link"
            :disabled="busy"
            @click="openLogs"
          >
            <ScrollText :size="14" />{{ t("查看程序日志") }}
          </button>
        </div>

        <div class="modal-actions engine-actions">
          <button
            type="button"
            class="secondary"
            :disabled="checking || busy"
            @click="loadStatus(true, false)"
          >
            <Loader2 v-if="checking" :size="14" class="spinning" />
            <RefreshCw v-else :size="14" />
            {{ checking ? t("正在检查…") : t("检查更新") }}
          </button>
          <button
            v-if="status?.can_manage && !readOnly"
            type="button"
            class="primary"
            :disabled="!canAct || checking"
            @click="runAction"
          >
            <Loader2 v-if="busy" :size="14" class="spinning" />
            <Download v-else :size="14" />
            {{ actionLabel }}
          </button>
          <button type="button" class="secondary" :disabled="busy" @click="closeModal">
            {{ t("关闭") }}
          </button>
        </div>
      </section>
    </div>
  </Teleport>
</template>

<style scoped>
.engine-pill-btn {
  cursor: pointer;
  font: inherit;
  transition: border-color 0.16s ease, box-shadow 0.16s ease, background-color 0.16s ease;
}
.engine-pill-btn:hover {
  border-color: var(--accent, #2563eb);
  box-shadow: 0 2px 8px color-mix(in srgb, var(--accent, #2563eb) 14%, transparent);
}
.engine-pill-btn:focus-visible {
  outline: 2px solid var(--accent, #2563eb);
  outline-offset: 2px;
}
.engine-pill-btn.warn {
  border-color: color-mix(in srgb, #d97706 45%, var(--line, #e5eaf2));
}
.engine-pill-btn.has-update {
  border-color: color-mix(in srgb, var(--accent, #2563eb) 45%, var(--line, #e5eaf2));
}
.engine-pill-btn .dot.warn {
  background: #f59e0b;
  color: #f59e0b;
}
.engine-pill-btn .dot.bad {
  background: #ef4444;
  color: #ef4444;
}
.engine-pill-badge {
  font-size: 10.5px;
  font-weight: 600;
  line-height: 1;
  padding: 3px 6px;
  border-radius: 999px;
  background: var(--accent-soft, rgba(37, 99, 235, 0.12));
  color: var(--accent, #2563eb);
}
.offline-upload-box {
  display: flex;
  flex-direction: column;
  gap: 8px;
  margin-top: 8px;
}
.offline-upload-box input[type="text"] {
  width: 100%;
}
.offline-upload-box button {
  align-self: flex-start;
}

.engine-modal {
  max-width: 560px;
  width: min(560px, calc(100vw - 28px));
}
.engine-modal .modal-top h2 {
  display: flex;
  align-items: center;
  gap: 8px;
}
.engine-state-grid {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 10px;
  margin: 14px 0;
}
.engine-state-cell {
  display: flex;
  flex-direction: column;
  gap: 4px;
  padding: 10px 12px;
  border-radius: 10px;
  border: 1px solid var(--line, #e5eaf2);
  background: var(--surface-2, #f8fafc);
  min-width: 0;
}
.engine-state-cell:last-child:nth-child(odd) {
  grid-column: 1 / -1;
}
.engine-state-cell small {
  color: var(--muted, #64748b);
  font-size: 11.5px;
}
.engine-state-cell strong,
.engine-state-cell code,
.engine-state-cell span {
  color: var(--text, #172033);
  font-size: 13px;
  overflow-wrap: anywhere;
}
.engine-state-cell code {
  font-family: ui-monospace, SFMono-Regular, Menlo, Consolas, monospace;
  font-size: 12.5px;
}
.engine-state-badge {
  display: inline-flex;
  align-items: center;
  align-self: flex-start;
  font-size: 12px;
  font-weight: 600;
  padding: 2px 8px;
  border-radius: 999px;
}
.engine-state-badge.ok {
  background: color-mix(in srgb, #10b981 15%, transparent);
  color: #059669;
}
.engine-state-badge.warn {
  background: color-mix(in srgb, #f59e0b 18%, transparent);
  color: #b45309;
}
.engine-state-badge.bad {
  background: color-mix(in srgb, #ef4444 16%, transparent);
  color: #dc2626;
}
:global(html[data-theme="dark"]) .engine-state-badge.ok {
  color: #34d399;
}
:global(html[data-theme="dark"]) .engine-state-badge.warn {
  color: #fbbf24;
}
:global(html[data-theme="dark"]) .engine-state-badge.bad {
  color: #f87171;
}
.engine-note {
  margin: 8px 0;
  font-size: 12.5px;
  line-height: 1.55;
  color: var(--text, #334155);
}
.engine-note.muted {
  color: var(--muted, #64748b);
}
.engine-progress {
  margin: 12px 0;
  padding: 10px 12px;
  border-radius: 10px;
  border: 1px solid var(--line, #e5eaf2);
  background: var(--surface-2, #f8fafc);
}
.engine-progress > div {
  display: flex;
  justify-content: space-between;
  font-size: 12.5px;
  margin-bottom: 6px;
}
.engine-progress progress {
  width: 100%;
  height: 8px;
  accent-color: var(--accent, #2563eb);
}
.engine-feedback {
  margin: 10px 0;
}
.engine-notes {
  margin: 10px 0;
}
.engine-links {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 12px;
  margin-top: 8px;
}
.engine-log-link {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  padding: 0;
  border: 0;
  background: transparent;
  color: var(--accent, #2563eb);
  font: inherit;
  font-size: 12.5px;
  cursor: pointer;
}
.engine-actions {
  flex-wrap: wrap;
  margin-top: 16px;
}
@media (max-width: 520px) {
  .engine-state-grid {
    grid-template-columns: minmax(0, 1fr);
  }
  .engine-pill-badge {
    font-size: 10px;
    padding: 2px 5px;
  }
}
</style>
