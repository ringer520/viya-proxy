<script setup lang="ts">
import { onBeforeUnmount, onMounted, ref } from "vue";
import { ChevronRight, Copy, KeyRound, Plus, Trash2, X } from "@lucide/vue";
import { apiFetch } from "../api";
import { copyText } from "../clipboard";
import { t, tr } from "../i18n";
import { confirmDeletion, showToast } from "../composables/useState";

interface ApiTokenItem {
  id: number;
  name: string;
  token_prefix: string;
  scopes: string[];
  created_by: string;
  expires_at: number;
  last_used_at: number;
  created_at: number;
}

const props = defineProps<{ csrf: string; admin: boolean; blocked: boolean }>();
const tokens = ref<ApiTokenItem[]>([]);
const busy = ref(false);
const error = ref("");
const note = ref("");
const createdToken = ref("");
const form = ref({
  name: "",
  scopes: ["read:metrics"] as string[],
  expires_in_days: 90,
});

const scopeOptions = [
  { id: "read:metrics", label: "读取指标 (/api/v1/metrics)" },
  { id: "read:config", label: "只读配置与状态" },
  { id: "write:static_files", label: "上传/管理静态站文件" },
  { id: "write:ddns", label: "触发 DDNS 更新" },
  { id: "write:bans", label: "管理 IP 封禁" },
];

const reads = new AbortController();
let mounted = true;

function scopeLabel(id: string) {
  return scopeOptions.find((x) => x.id === id)?.label || id;
}

function toggleScope(id: string) {
  const idx = form.value.scopes.indexOf(id);
  if (idx >= 0) form.value.scopes.splice(idx, 1);
  else form.value.scopes.push(id);
}

async function load() {
  if (!props.admin) return;
  error.value = "";
  try {
    const r = await apiFetch("/api/v1/api-tokens", { signal: reads.signal });
    const data = await r.json().catch(() => ({}));
    if (!r.ok) throw Error(t(data.error) || t("读取 API 令牌失败"));
    if (mounted) tokens.value = Array.isArray(data) ? data : [];
  } catch (e) {
    if (mounted && (e as Error).name !== "AbortError") {
      error.value = e instanceof Error ? t(e.message) : t("读取 API 令牌失败");
    }
  }
}

async function createToken() {
  if (!props.admin || busy.value || props.blocked) return;
  if (!form.value.scopes.length) {
    error.value = t("请至少选择一个权限范围");
    return;
  }
  busy.value = true;
  error.value = "";
  note.value = "";
  createdToken.value = "";
  try {
    const r = await apiFetch("/api/v1/api-tokens", {
      method: "POST",
      headers: { "Content-Type": "application/json", "X-CSRF-Token": props.csrf },
      body: JSON.stringify(form.value),
    });
    const data = await r.json().catch(() => ({}));
    if (!r.ok) throw Error(t(data.error) || t("创建失败"));
    createdToken.value = String(data.token || "");
    form.value = { name: "", scopes: ["read:metrics"], expires_in_days: 90 };
    note.value = t("令牌已创建，请立即复制保存，关闭后不再显示。");
    await load();
  } catch (e) {
    error.value = e instanceof Error ? t(e.message) : t("创建失败");
  } finally {
    busy.value = false;
  }
}

async function revoke(item: ApiTokenItem) {
  if (!props.admin || busy.value || props.blocked) return;
  if (!(await confirmDeletion(tr`确定吊销 API 令牌“${item.name}”吗？`))) return;
  busy.value = true;
  error.value = "";
  note.value = "";
  try {
    const r = await apiFetch(`/api/v1/api-tokens/${item.id}`, {
      method: "DELETE",
      headers: { "X-CSRF-Token": props.csrf },
    });
    if (!r.ok) {
      const data = await r.json().catch(() => ({}));
      throw Error(t(data.error) || t("吊销失败"));
    }
    note.value = t("API 令牌已吊销");
    createdToken.value = "";
    await load();
  } catch (e) {
    error.value = e instanceof Error ? t(e.message) : t("吊销失败");
  } finally {
    busy.value = false;
  }
}

async function copyCreated() {
  if (!createdToken.value) return;
  await copyText(createdToken.value);
  showToast(t("已复制令牌"));
}

onMounted(() => void load());
onBeforeUnmount(() => {
  mounted = false;
  reads.abort();
});
</script>

<template>
  <div v-if="admin" class="settings-group api-tokens-group">
    <h4>{{ t("受限 API 令牌") }}</h4>
    <p class="drawer-field-help">{{ t("用于 Prometheus 抓取、CI 静态站发布或自动化脚本；仅保存 SHA-256 哈希，不随配置导出。") }}</p>
    <p v-if="error" class="settings-alert" role="alert">{{ error }}</p>
    <p v-if="note" class="settings-notice success" role="status">{{ note }}</p>

    <div v-if="createdToken" class="token-reveal-box">
      <div class="settings-address">
        <code>{{ createdToken }}</code>
        <button type="button" class="icon-btn" :aria-label="t('复制令牌')" @click="copyCreated"><Copy :size="15" /></button>
        <button type="button" class="icon-btn" :aria-label="t('关闭提示')" @click="createdToken = ''"><X :size="15" /></button>
      </div>
      <small>{{ t("使用方式：") }}<code>Authorization: Bearer {{ createdToken }}</code></small>
    </div>

    <ul v-if="tokens.length" class="settings-user-list">
      <li v-for="item in tokens" :key="item.id" class="token-row">
        <div class="token-meta">
          <strong><KeyRound :size="13" /> {{ item.name }} <code>{{ item.token_prefix }}</code></strong>
          <small>{{ item.scopes.map((s) => t(scopeLabel(s))).join(" · ") }}</small>
          <small>
            {{ item.expires_at ? t("到期 ") + new Date(item.expires_at * 1000).toLocaleDateString() : t("永不过期") }}
            · {{ item.last_used_at ? t("最近使用 ") + new Date(item.last_used_at * 1000).toLocaleString() : t("尚未使用") }}
          </small>
        </div>
        <button type="button" class="icon-btn danger" :disabled="busy || blocked" :aria-label="t('吊销令牌') + ' ' + item.name" @click="revoke(item)">
          <Trash2 :size="15" />
        </button>
      </li>
    </ul>

    <details class="settings-disclosure">
      <summary>{{ t("签发新令牌") }}<ChevronRight :size="15" /></summary>
      <form autocomplete="off" @submit.prevent="createToken">
        <label class="drawer-input-label">{{ t("令牌名称") }}
          <input v-model="form.name" maxlength="80" required :placeholder="t('例如：Prometheus 监控')" :disabled="busy || blocked" />
        </label>
        <div class="drawer-input-label">
          <span>{{ t("权限范围") }}</span>
          <div class="token-scope-grid">
            <label v-for="opt in scopeOptions" :key="opt.id" class="token-scope-check">
              <input type="checkbox" :checked="form.scopes.includes(opt.id)" :disabled="busy || blocked" @change="toggleScope(opt.id)" />
              <span>{{ t(opt.label) }}</span>
            </label>
          </div>
        </div>
        <label class="drawer-input-label">{{ t("有效期") }}
          <select v-model.number="form.expires_in_days" :disabled="busy || blocked">
            <option :value="30">{{ t("30 天") }}</option>
            <option :value="90">{{ t("90 天") }}</option>
            <option :value="365">{{ t("365 天") }}</option>
            <option :value="0">{{ t("永不过期") }}</option>
          </select>
        </label>
        <button class="primary" :disabled="busy || blocked"><Plus :size="14" />{{ busy ? t("正在创建…") : t("创建令牌") }}</button>
      </form>
    </details>
  </div>
</template>

<style scoped>
.token-reveal-box {
  display: flex; flex-direction: column; gap: 6px; padding: 10px 12px;
  border-radius: 10px; border: 1px solid color-mix(in srgb, var(--accent) 45%, var(--line));
  background: color-mix(in srgb, var(--accent) 8%, transparent);
  margin: 8px 0;
}
.token-reveal-box code { word-break: break-all; }
.token-row { align-items: flex-start; gap: 10px; }
.token-meta { display: flex; flex-direction: column; gap: 2px; min-width: 0; }
.token-meta strong { display: inline-flex; align-items: center; gap: 6px; flex-wrap: wrap; }
.token-meta small { color: var(--muted); font-size: 11px; }
.token-scope-grid { display: flex; flex-direction: column; gap: 8px; margin-top: 6px; }
.token-scope-check { display: inline-flex; align-items: center; justify-content: flex-start; gap: 8px; font-size: 12.5px; color: var(--text); cursor: pointer; line-height: 1.4; }
.token-scope-check input[type="checkbox"] { width: 16px; height: 16px; margin: 0; padding: 0; flex: none; accent-color: var(--accent); cursor: pointer; }
</style>
