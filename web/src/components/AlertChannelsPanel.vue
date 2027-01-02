<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from "vue";
import { Eye, EyeOff, Pencil, Plus, Send, Trash2 } from "@lucide/vue";
import { apiFetch } from "../api";
import { t, tr } from "../i18n";
import { confirmDeletion } from "../composables/useState";

type ChannelType =
  | "webhook"
  | "feishu"
  | "dingtalk"
  | "wecom"
  | "telegram"
  | "discord"
  | "bark"
  | "ntfy"
  | "gotify";

interface AlertChannel {
  id: string;
  name: string;
  type: ChannelType;
  enabled: boolean;
  notify_recovery: boolean;
  events: string[];
  config: Record<string, string>;
  secret_set?: Record<string, boolean>;
}

interface EventOption {
  id: string;
  label: string;
}

const props = defineProps<{ csrf: string; admin: boolean; blocked: boolean }>();
const emit = defineEmits<{ busy: [value: boolean]; dirty: [value: boolean] }>();

const channels = ref<AlertChannel[]>([]);
const eventsCatalog = ref<EventOption[]>([
  { id: "upstream", label: "上游故障与恢复" },
  { id: "caddy", label: "Caddy 引擎异常" },
  { id: "ddns", label: "DDNS 更新失败" },
  { id: "cert", label: "证书即将过期/失败" },
  { id: "disk", label: "磁盘空间告警" },
  { id: "auth", label: "异常登录限流" },
]);
const loading = ref(false);
const busy = ref(false);
const error = ref("");
const note = ref("");
const editorOpen = ref(false);
const revealed = ref<Record<string, boolean>>({});
const editing = ref<AlertChannel>({
  id: "",
  name: "",
  type: "feishu",
  enabled: true,
  notify_recovery: true,
  events: [],
  config: {},
  secret_set: {},
});

const typeOptions: { id: ChannelType; label: string }[] = [
  { id: "feishu", label: "飞书机器人" },
  { id: "dingtalk", label: "钉钉机器人" },
  { id: "wecom", label: "企业微信机器人" },
  { id: "telegram", label: "Telegram" },
  { id: "discord", label: "Discord" },
  { id: "bark", label: "Bark" },
  { id: "ntfy", label: "ntfy" },
  { id: "gotify", label: "Gotify" },
  { id: "webhook", label: "自定义 Webhook" },
];

type FieldDef = { key: string; label: string; required?: boolean; secret?: boolean; placeholder?: string };
const typeFields: Record<ChannelType, FieldDef[]> = {
  webhook: [{ key: "url", label: "Webhook 地址", required: true, placeholder: "https://example.com/hook" }],
  feishu: [
    { key: "webhook_url", label: "飞书 Webhook 地址", required: true, placeholder: "https://open.feishu.cn/open-apis/bot/v2/hook/..." },
    { key: "secret", label: "签名密钥（可选）", secret: true },
  ],
  dingtalk: [
    { key: "webhook_url", label: "钉钉 Webhook 地址", required: true, placeholder: "https://oapi.dingtalk.com/robot/send?access_token=..." },
    { key: "secret", label: "加签密钥（可选）", secret: true },
  ],
  wecom: [{ key: "webhook_url", label: "企业微信 Webhook 地址", required: true, placeholder: "https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=..." }],
  telegram: [
    { key: "bot_token", label: "Bot Token", required: true, secret: true },
    { key: "chat_id", label: "Chat ID", required: true, placeholder: "-1001234567890" },
    { key: "api_base", label: "API 地址（可选）", placeholder: "https://api.telegram.org" },
  ],
  discord: [{ key: "webhook_url", label: "Discord Webhook 地址", required: true, placeholder: "https://discord.com/api/webhooks/..." }],
  bark: [
    { key: "server_url", label: "Bark 推送地址", required: true, placeholder: "https://api.day.app/<key>" },
    { key: "device_key", label: "Device Key（可选）", secret: true },
  ],
  ntfy: [
    { key: "url", label: "ntfy 主题地址", required: true, placeholder: "https://ntfy.sh/my-viya-alerts" },
    { key: "token", label: "访问令牌（可选）", secret: true },
  ],
  gotify: [
    { key: "server_url", label: "Gotify 服务地址", required: true, placeholder: "https://gotify.example.com" },
    { key: "app_token", label: "App Token", required: true, secret: true },
  ],
};

const currentFields = computed(() => typeFields[editing.value.type] || []);
const locked = computed(() => busy.value || props.blocked);
const reads = new AbortController();
let mounted = true;

function typeLabel(tp: string) {
  return typeOptions.find((x) => x.id === tp)?.label || tp;
}

function setBusy(v: boolean) {
  busy.value = v;
  emit("busy", v);
}

function openCreate() {
  error.value = "";
  note.value = "";
  revealed.value = {};
  editing.value = {
    id: "",
    name: "",
    type: "feishu",
    enabled: true,
    notify_recovery: true,
    events: [],
    config: {},
    secret_set: {},
  };
  editorOpen.value = true;
  emit("dirty", true);
}

function openEdit(ch: AlertChannel) {
  error.value = "";
  note.value = "";
  revealed.value = {};
  editing.value = {
    id: ch.id,
    name: ch.name,
    type: ch.type,
    enabled: ch.enabled,
    notify_recovery: ch.notify_recovery,
    events: [...(ch.events || [])],
    config: { ...(ch.config || {}) },
    secret_set: { ...(ch.secret_set || {}) },
  };
  editorOpen.value = true;
  emit("dirty", true);
}

function cancelEdit() {
  editorOpen.value = false;
  emit("dirty", false);
}

function toggleEvent(evID: string) {
  const idx = editing.value.events.indexOf(evID);
  if (idx >= 0) editing.value.events.splice(idx, 1);
  else editing.value.events.push(evID);
}

function fieldRequired(def: FieldDef) {
  if (!def.required) return false;
  if (def.secret && editing.value.id && editing.value.secret_set?.[def.key]) return false;
  return true;
}

async function load() {
  if (!props.admin) return;
  loading.value = true;
  error.value = "";
  try {
    const r = await apiFetch("/api/v1/alert-settings", { signal: reads.signal });
    const data = await r.json().catch(() => ({}));
    if (!r.ok) throw Error(t(data.error) || t("读取通知设置失败"));
    if (!mounted) return;
    channels.value = Array.isArray(data.channels) ? data.channels : [];
    if (Array.isArray(data.events_catalog) && data.events_catalog.length) {
      eventsCatalog.value = data.events_catalog;
    }
  } catch (e) {
    if (mounted && (e as Error).name !== "AbortError") {
      error.value = e instanceof Error ? t(e.message) : t("读取通知设置失败");
    }
  } finally {
    if (mounted) loading.value = false;
  }
}

async function persist(nextList: AlertChannel[], successMsg: string) {
  setBusy(true);
  error.value = "";
  note.value = "";
  try {
    const payload = nextList.map((ch) => ({
      id: ch.id,
      name: ch.name,
      type: ch.type,
      enabled: ch.enabled,
      notify_recovery: ch.notify_recovery,
      events: ch.events || [],
      config: ch.config || {},
    }));
    const r = await apiFetch("/api/v1/alert-settings", {
      method: "PUT",
      headers: { "Content-Type": "application/json", "X-CSRF-Token": props.csrf },
      body: JSON.stringify({ channels: payload }),
    });
    const data = await r.json().catch(() => ({}));
    if (!r.ok) throw Error(t(data.error) || t("保存失败"));
    note.value = successMsg;
    editorOpen.value = false;
    emit("dirty", false);
    await load();
  } catch (e) {
    error.value = e instanceof Error ? t(e.message) : t("保存失败");
  } finally {
    setBusy(false);
  }
}

async function saveEditing() {
  if (locked.value) return;
  const draft = editing.value;
  const next = [...channels.value];
  const idx = draft.id ? next.findIndex((c) => c.id === draft.id) : -1;
  if (idx >= 0) next[idx] = draft;
  else next.push(draft);
  await persist(next, t("通知渠道已保存"));
}

async function toggleEnabled(ch: AlertChannel) {
  if (locked.value) return;
  const next = channels.value.map((item) => (item.id === ch.id ? { ...item, enabled: !item.enabled } : item));
  await persist(next, t("通知渠道状态已更新"));
}

async function removeChannel(ch: AlertChannel) {
  if (locked.value) return;
  if (!(await confirmDeletion(tr`确定删除通知渠道“${ch.name}”吗？`))) return;
  await persist(channels.value.filter((item) => item.id !== ch.id), t("通知渠道已删除"));
}

async function testChannel(ch: AlertChannel) {
  if (locked.value) return;
  setBusy(true);
  error.value = "";
  note.value = "";
  try {
    const r = await apiFetch("/api/v1/alert-settings/test", {
      method: "POST",
      headers: { "Content-Type": "application/json", "X-CSRF-Token": props.csrf },
      body: JSON.stringify({ channel_id: ch.id }),
    });
    const data = await r.json().catch(() => ({}));
    if (!r.ok) {
      const detail = data?.results?.[0]?.error;
      throw Error(detail ? `${t(data.error) || t("发送失败")}: ${detail}` : t(data.error) || t("发送失败"));
    }
    note.value = tr`已向“${ch.name}”发送测试通知，请检查接收端`;
  } catch (e) {
    error.value = e instanceof Error ? t(e.message) : t("发送失败");
  } finally {
    setBusy(false);
  }
}

onMounted(() => void load());
onBeforeUnmount(() => {
  mounted = false;
  reads.abort();
  emit("dirty", false);
});
</script>

<template>
  <div v-if="!admin" class="settings-notice">{{ t("仅管理员可配置通知渠道和发送测试通知。") }}</div>
  <div v-else class="alert-channels-wrap">
    <p v-if="error" class="settings-alert" role="alert">{{ error }}</p>
    <p v-if="note" class="settings-notice success" role="status">{{ note }}</p>

    <div class="alert-head-actions">
      <span class="drawer-field-help">{{ t("支持飞书、钉钉、企业微信、Telegram、Discord、Bark、ntfy、Gotify 与自定义 Webhook。密钥加密存储。") }}</span>
      <button type="button" class="primary" :disabled="locked || editorOpen" @click="openCreate">
        <Plus :size="15" />{{ t("添加渠道") }}
      </button>
    </div>

    <div v-if="channels.length" class="alert-channel-list">
      <article v-for="ch in channels" :key="ch.id" class="alert-channel-card" :class="{ disabled: !ch.enabled }">
        <div class="alert-channel-main">
          <div class="alert-channel-title">
            <strong>{{ ch.name }}</strong>
            <span class="badge">{{ t(typeLabel(ch.type)) }}</span>
          </div>
          <small>
            {{ ch.events?.length ? ch.events.map((id) => t(eventsCatalog.find((e) => e.id === id)?.label || id)).join(" · ") : t("订阅全部事件") }}
          </small>
        </div>
        <div class="alert-channel-actions">
          <input
            class="settings-switch"
            type="checkbox"
            role="switch"
            :checked="ch.enabled"
            :disabled="locked || editorOpen"
            :aria-label="t('启用渠道') + ' ' + ch.name"
            @change="toggleEnabled(ch)"
          />
          <button type="button" class="icon-btn" :disabled="locked || editorOpen" :title="t('发送测试')" :aria-label="t('发送测试')" @click="testChannel(ch)">
            <Send :size="14" />
          </button>
          <button type="button" class="icon-btn" :disabled="locked || editorOpen" :title="t('编辑')" :aria-label="t('编辑')" @click="openEdit(ch)">
            <Pencil :size="14" />
          </button>
          <button type="button" class="icon-btn danger" :disabled="locked || editorOpen" :title="t('删除')" :aria-label="t('删除')" @click="removeChannel(ch)">
            <Trash2 :size="14" />
          </button>
        </div>
      </article>
    </div>
    <p v-else-if="!loading && !editorOpen" class="settings-notice">{{ t("尚未添加通知渠道。") }}</p>

    <form v-if="editorOpen" class="settings-group alert-editor" autocomplete="off" @submit.prevent="saveEditing">
      <h4>{{ editing.id ? t("编辑通知渠道") : t("添加通知渠道") }}</h4>
      <label class="drawer-input-label">{{ t("渠道名称") }}
        <input v-model="editing.name" maxlength="80" required :placeholder="t('例如：运维飞书群')" :disabled="locked" />
      </label>
      <label class="drawer-input-label">{{ t("渠道类型") }}
        <select v-model="editing.type" :disabled="locked || !!editing.id" @change="editing.config = {}; revealed = {}">
          <option v-for="opt in typeOptions" :key="opt.id" :value="opt.id">{{ t(opt.label) }}</option>
        </select>
      </label>

      <label v-for="def in currentFields" :key="def.key" class="drawer-input-label">
        {{ t(def.label) }}
        <span v-if="def.secret && editing.id && editing.secret_set?.[def.key]" class="alert-secret-hint">（{{ t("留空保留原密钥") }}）</span>
        <div class="credential-input-wrap">
          <input
            v-model="editing.config[def.key]"
            :type="def.secret && !revealed[def.key] ? 'password' : 'text'"
            :placeholder="def.placeholder || ''"
            :required="fieldRequired(def)"
            autocomplete="off"
            autocapitalize="none"
            spellcheck="false"
            :disabled="locked"
          />
          <button
            v-if="def.secret"
            type="button"
            class="icon-btn credential-toggle"
            :aria-label="revealed[def.key] ? t('隐藏密钥') : t('显示密钥')"
            @click="revealed[def.key] = !revealed[def.key]"
          >
            <EyeOff v-if="revealed[def.key]" :size="15" />
            <Eye v-else :size="15" />
          </button>
        </div>
      </label>

      <div class="drawer-input-label">
        <span>{{ t("订阅事件（不勾选表示接收全部）") }}</span>
        <div class="alert-events-grid">
          <label v-for="ev in eventsCatalog" :key="ev.id" class="alert-event-check">
            <input type="checkbox" :checked="editing.events.includes(ev.id)" :disabled="locked" @change="toggleEvent(ev.id)" />
            <span>{{ t(ev.label) }}</span>
          </label>
        </div>
      </div>

      <label class="settings-row">
        <span><strong>{{ t("启用此渠道") }}</strong></span>
        <input v-model="editing.enabled" class="settings-switch" type="checkbox" role="switch" :disabled="locked" />
      </label>
      <label class="settings-row">
        <span><strong>{{ t("恢复时也通知") }}</strong><small>{{ t("上游故障恢复后发送恢复提醒") }}</small></span>
        <input v-model="editing.notify_recovery" class="settings-switch" type="checkbox" role="switch" :disabled="locked" />
      </label>

      <div class="settings-form-actions">
        <button type="button" class="secondary" :disabled="locked" @click="cancelEdit">{{ t("取消") }}</button>
        <button class="primary" :disabled="locked">{{ busy ? t("正在处理…") : t("保存渠道") }}</button>
      </div>
    </form>
  </div>
</template>

<style scoped>
.alert-channels-wrap { display: flex; flex-direction: column; gap: 12px; }
.alert-head-actions { display: flex; gap: 12px; align-items: center; justify-content: space-between; flex-wrap: wrap; }
.alert-head-actions .drawer-field-help { flex: 1; min-width: 180px; margin: 0; }
.alert-channel-list { display: flex; flex-direction: column; gap: 8px; }
.alert-channel-card {
  display: flex; align-items: center; justify-content: space-between; gap: 10px;
  padding: 10px 12px; border: 1px solid var(--line); border-radius: 10px; background: var(--surface-2);
}
.alert-channel-card.disabled { opacity: 0.65; }
.alert-channel-main { min-width: 0; flex: 1; display: flex; flex-direction: column; gap: 3px; }
.alert-channel-title { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
.alert-channel-main small { color: var(--muted); font-size: 11px; }
.alert-channel-actions { display: flex; align-items: center; gap: 6px; }
.alert-editor { display: flex; flex-direction: column; gap: 10px; }
.alert-events-grid { display: grid; grid-template-columns: repeat(auto-fill, minmax(170px, 1fr)); gap: 8px; margin-top: 6px; }
.alert-event-check { display: inline-flex; align-items: center; justify-content: flex-start; gap: 8px; font-size: 12.5px; color: var(--text); cursor: pointer; line-height: 1.4; }
.alert-event-check input[type="checkbox"] { width: 16px; height: 16px; margin: 0; padding: 0; flex: none; accent-color: var(--accent); cursor: pointer; }
.alert-secret-hint { color: var(--muted); font-size: 11px; }
.credential-input-wrap { display: flex; align-items: center; gap: 8px; margin-top: 6px; }
.credential-input-wrap input { margin-top: 0; flex: 1; min-width: 0; }
.credential-toggle { flex: none; width: 38px; height: 38px; }
</style>
