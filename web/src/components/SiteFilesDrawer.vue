<script setup lang="ts">
import { apiFetch as fetch } from "../api";
import { computed, onBeforeUnmount, onMounted, ref, watch } from "vue";
import { t, tr } from "../i18n";
import { formatBytes } from "../format";
import { FolderUp, X, FolderPlus, FilePlus, Upload, ArrowUp, Download, Trash2, File, Folder, FolderOpen, AlertTriangle, Loader2, ExternalLink } from "@lucide/vue";
import FilePreviewPane from "./site-files/FilePreviewPane.vue";
import { fileApi, fileHeaders } from "./site-files/client";
import type { Entry } from "./site-files/types";
import { deepestFirst, filterEntries, pruneSelection, selectionState, toggleAll, toggleEntry } from "./site-files/selection";
import type { Host } from "../types";
import { siteUploadRequest, useFileUpload } from "../composables/useFileUpload";
import { siteURL as buildSiteURL } from "../composables/useHosts";
import { readOnly } from "../composables/useState";

// Static-site file drawer: browse, upload (files, folders or a zip that
// auto-expands, with progress and overwrite confirmation), mkdir and delete.
// Preview/editing lives in FilePreviewPane, the upload pipeline in useFileUpload.

const props = defineProps<{
  host: Host;
  csrf: string;
}>();
const emit = defineEmits<{ (e: "close"): void }>();

// Handle exposed by FilePreviewPane so this drawer keeps owning Escape,
// unmount and beforeunload behaviour.
type PreviewPaneHandle = {
  open: (entry: Entry) => Promise<void>;
  requestClose: () => boolean;
  isOpen: () => boolean;
  isDirty: () => boolean;
};

const entries = ref<Entry[]>([]);
const path = ref("");
const writable = ref(false);
const canWrite = computed(() => writable.value && !readOnly.value);
const truncated = ref(false);
const loading = ref(false);
const busy = ref(false);
const error = ref("");
const note = ref("");
const dragOver = ref(false);
const pendingDelete = ref<Entry | null>(null);
const mkdirOpen = ref(false);
const mkdirName = ref("");
const newFileOpen = ref(false);
const newFileName = ref("");
const fileInput = ref<HTMLInputElement | null>(null);
const dirInput = ref<HTMLInputElement | null>(null);
const drawer = ref<HTMLElement | null>(null);
const mkdirInput = ref<HTMLInputElement | null>(null);
const newFileInput = ref<HTMLInputElement | null>(null);
const previewPane = ref<PreviewPaneHandle | null>(null);
const previewLocked = ref(false);
const search = ref("");
const selectedPaths = ref<Set<string>>(new Set());
const pendingBatchDelete = ref(false);

const visibleEntries = computed(() => filterEntries(entries.value, search.value));
const selection = computed(() => selectionState(selectedPaths.value, visibleEntries.value));
// The drawer is kept alive while a different host is opened, so selections and
// the current directory must be reset when the host changes.
watch(search, () => {
  selectedPaths.value = pruneSelection(selectedPaths.value, visibleEntries.value);
});
watch(() => props.host.id, () => {
  abortUpload();
  selectedPaths.value = new Set();
  pendingBatchDelete.value = false;
  cancelConflict();
  cancelNewFile();
  path.value = "";
  void load();
});

const crumbs = computed(() => {
  const parts = path.value ? path.value.split("/").filter(Boolean) : [];
  return parts.map((name, index) => ({ name, path: parts.slice(0, index + 1).join("/") }));
});

const api = (query = "") => fileApi(props.host.id, query);
const headers = (json = false) => fileHeaders(props.csrf, json);
const siteURL = computed(() => buildSiteURL(props.host));

const upload = useFileUpload({
  api: (query) => api(query),
  getCsrf: () => props.csrf,
  getPath: () => path.value,
  getEntryPaths: () => entries.value.map((e) => e.path),
  reload: () => load(),
  setBusy: (value) => (busy.value = value),
  setError: (value) => (error.value = value),
  setNote: (value) => (note.value = value),
  resetInputs: () => {
    if (fileInput.value) fileInput.value.value = "";
    if (dirInput.value) dirInput.value.value = "";
  },
});
const { uploadProgress, conflictPrompt, handleFiles, abortUpload, cancelConflict, confirmConflict, dropTransfer } = upload;

async function load() {
  loading.value = true;
  error.value = "";
  try {
    const r = await fetch(
      api(`?path=${encodeURIComponent(path.value)}`),
      { credentials: "same-origin" },
    );
    const body = await r.json();
    if (!r.ok) throw Error(t(body.error) || t("读取目录失败"));
    entries.value = body.items || [];
    selectedPaths.value = new Set();
    writable.value = !!body.writable;
    truncated.value = !!body.truncated;
    path.value = body.path && body.path !== "." ? body.path : "";
  } catch (e) {
    error.value = e instanceof Error ? t(e.message) : t("读取目录失败");
  } finally {
    loading.value = false;
  }
}

function enter(entry: Entry) {
  if (!entry.is_dir) { void previewPane.value?.open(entry); return; }
  if (busy.value) return;
  path.value = entry.path;
  void load();
}
function goUp() {
  if (busy.value) return;
  const parts = path.value.split("/").filter(Boolean);
  parts.pop();
  path.value = parts.join("/");
  void load();
}
function goTo(crumb: { path: string }) {
  if (busy.value) return;
  path.value = crumb.path;
  void load();
}

function closeDrawer() {
  if (busy.value || previewLocked.value) return;
  if (previewPane.value?.requestClose() ?? true) emit("close");
}

async function onDrop(event: DragEvent) {
  dragOver.value = false;
  if (!canWrite.value || busy.value) return;
  await dropTransfer(event.dataTransfer);
}

// --- mkdir / delete / download ---------------------------------------------

function openMkdir() {
  if (previewPane.value?.isOpen() && !previewPane.value.requestClose()) return;
  cancelNewFile();
  mkdirName.value = "";
  mkdirOpen.value = true;
  requestAnimationFrame(() => mkdirInput.value?.focus());
}
function cancelMkdir() {
  mkdirOpen.value = false;
  mkdirName.value = "";
}
function openNewFile() {
  if (previewPane.value?.isOpen() && !previewPane.value.requestClose()) return;
  cancelMkdir();
  newFileName.value = "";
  newFileOpen.value = true;
  requestAnimationFrame(() => newFileInput.value?.focus());
}
function cancelNewFile() {
  newFileOpen.value = false;
  newFileName.value = "";
}
async function confirmNewFile() {
  const name = newFileName.value.trim();
  if (!name) return;
  if (name.includes("/") || name.includes("\\") || name === "." || name === "..") {
    error.value = t("文件名不能包含路径分隔符或 ..");
    return;
  }
  const target = path.value ? `${path.value}/${name}` : name;
  if (entries.value.some((entry) => entry.name === name)) {
    error.value = t("同名文件或目录已存在");
    return;
  }
  busy.value = true; error.value = ""; note.value = "";
  try {
    const file = new globalThis.File([""], name, { type: "text/plain" });
    const request = siteUploadRequest(path.value, [{ file, rel: name }], "create");
    const r = await fetch(api(request.url), { method: "POST", headers: headers(), body: request.body, credentials: "same-origin" });
    const body = await r.json();
    if (!r.ok) throw Error(t(body.error) || t("创建文件失败"));
    newFileOpen.value = false; newFileName.value = "";
    await load();
    const created = entries.value.find((entry) => entry.path === target || entry.name === name);
    if (created && !created.is_dir) void previewPane.value?.open(created);
  } catch (e) {
    error.value = e instanceof Error ? t(e.message) : t("创建文件失败");
  } finally { busy.value = false; }
}
async function confirmMkdir() {
  const name = mkdirName.value.trim();
  if (!name) return;
  busy.value = true; error.value = ""; note.value = "";
  try {
    const target = path.value ? `${path.value}/${name}` : name;
    const r = await fetch(api("/mkdir"), { method: "POST", headers: headers(true), body: JSON.stringify({ path: target }), credentials: "same-origin" });
    const body = await r.json();
    if (!r.ok) throw Error(t(body.error) || t("创建文件夹失败"));
    mkdirOpen.value = false; mkdirName.value = "";
    await load();
  } catch (e) {
    error.value = e instanceof Error ? t(e.message) : t("创建文件夹失败");
  } finally { busy.value = false; }
}

async function remove(entry: Entry) {
  busy.value = true; error.value = ""; note.value = "";
  try {
    const recursive = entry.is_dir ? "&recursive=1" : "";
    const r = await fetch(api(`?path=${encodeURIComponent(entry.path)}${recursive}`), { method: "DELETE", headers: headers(), credentials: "same-origin" });
    const body = await r.json();
    if (!r.ok) throw Error(t(body.error) || t("删除失败"));
    pendingDelete.value = null;
    await load();
  } catch (e) {
    error.value = e instanceof Error ? t(e.message) : t("删除失败");
  } finally { busy.value = false; }
}

function selectEntry(entry: Entry, checked: boolean) {
  selectedPaths.value = toggleEntry(selectedPaths.value, entry.path, checked);
}
function selectAll(checked: boolean) {
  selectedPaths.value = toggleAll(selectedPaths.value, visibleEntries.value, checked);
}
function clearSelection() {
  selectedPaths.value = new Set();
}

async function confirmBatchDelete() {
  const chosen = deepestFirst(entries.value.filter((entry) => selectedPaths.value.has(entry.path)));
  pendingBatchDelete.value = false;
  if (!chosen.length || busy.value || !canWrite.value) return;
  busy.value = true; error.value = ""; note.value = "";
  let deleted = 0;
  const failed: string[] = [];
  try {
    for (const entry of chosen) {
      try {
        const recursive = entry.is_dir ? "&recursive=1" : "";
        const r = await fetch(api(`?path=${encodeURIComponent(entry.path)}${recursive}`), {
          method: "DELETE", headers: headers(), credentials: "same-origin",
        });
        if (!r.ok) throw Error(String(r.status));
        deleted += 1;
      } catch {
        failed.push(entry.name);
      }
    }
    note.value = tr`已删除 ${deleted} 项`;
    if (failed.length) error.value = t("部分项目删除失败") + "：" + failed.join("、");
    clearSelection();
    await load();
  } catch (e) {
    error.value = e instanceof Error ? t(e.message) : t("删除失败");
  } finally {
    busy.value = false;
  }
}

function download(entry: Entry) {
  window.open(api(`/download?path=${encodeURIComponent(entry.path)}`));
}

function modifiedLabel(value: string) {
  if (!value) return "";
  const parsed = new Date(value);
  return Number.isNaN(parsed.getTime()) ? value.replace("T", " ").replace("Z", "") : parsed.toLocaleString();
}

function onKeydown(event: KeyboardEvent) {
  if (event.key !== "Escape") return;
  const pane = previewPane.value;
  if (pane?.isOpen()) { event.preventDefault(); event.stopImmediatePropagation(); pane.requestClose(); return; }
  if (conflictPrompt.value) { event.preventDefault(); event.stopPropagation(); cancelConflict(); return; }
  if (pendingBatchDelete.value) { event.preventDefault(); event.stopPropagation(); pendingBatchDelete.value = false; return; }
  if (pendingDelete.value) { event.preventDefault(); event.stopPropagation(); pendingDelete.value = null; return; }
  if (newFileOpen.value) { event.preventDefault(); event.stopPropagation(); cancelNewFile(); return; }
  if (mkdirOpen.value) { event.preventDefault(); event.stopPropagation(); cancelMkdir(); return; }
  if (busy.value || previewLocked.value) return;
  event.preventDefault();
  event.stopPropagation();
  closeDrawer();
}

function protectUnload(event: BeforeUnloadEvent) { if (previewPane.value?.isDirty()) { event.preventDefault(); event.returnValue = ""; } }
onMounted(() => {
  window.addEventListener("beforeunload", protectUnload);
  document.addEventListener("keydown", onKeydown, true);
  requestAnimationFrame(() => drawer.value?.focus());
  void load();
});
onBeforeUnmount(() => {
  abortUpload();
  document.removeEventListener("keydown", onKeydown, true);
  window.removeEventListener("beforeunload", protectUnload);
});
</script>

<template>
  <div class="sfd-backdrop">
    <section
      ref="drawer"
      class="sfd-drawer"
      role="dialog"
      aria-modal="true"
      aria-labelledby="sfd-title"
      tabindex="-1"
    >
      <header class="sfd-header">
        <span class="sfd-title-icon"><FolderUp :size="22" /></span>
        <div class="sfd-heading">
          <span class="eyebrow">{{ t("文件浏览器") }}</span>
          <h2 id="sfd-title" :title="host.domain">{{ host.domain }}</h2>
        </div>
        <a
          class="sfd-visit"
          :href="siteURL"
          target="_blank"
          rel="noopener noreferrer"
          :title="t('在新标签页打开站点')"
        >
          <ExternalLink :size="15" />{{ t("访问站点") }}
        </a>
        <button
          type="button"
          class="icon-btn"
          :disabled="busy || previewLocked"
          :aria-label="t('关闭')"
          @click="closeDrawer"
        >
          <X :size="20" />
        </button>
      </header>

      <p v-if="!canWrite" class="sfd-banner readonly">
        <AlertTriangle :size="16" />
        {{
          readOnly
            ? t("当前账号为只读，可以浏览和下载文件，但不能上传、新建或删除。")
            : t("该站点目录由面板外部管理，这里只读。上传请放到服务器上的对应目录。")
        }}
      </p>

      <div class="sfd-toolbar">
        <nav class="sfd-crumbs" :aria-label="t('当前目录')">
          <button
            type="button"
            class="sfd-crumb root"
            :class="{ current: !path }"
            @click="goTo({ path: '' })"
          >
            {{ t("根目录") }}
          </button>
          <template v-for="(crumb, i) in crumbs" :key="crumb.path">
            <span class="sfd-sep">/</span>
            <button
              type="button"
              class="sfd-crumb"
              :class="{ current: i === crumbs.length - 1 }"
              @click="goTo(crumb)"
            >
              {{ crumb.name }}
            </button>
          </template>
        </nav>
        <input v-model="search" class="sfd-search" :placeholder="t('搜索当前目录')" :aria-label="t('搜索当前目录')" />
        <div class="sfd-actions">
          <button
            type="button"
            class="secondary"
            :disabled="busy || !canWrite"
            @click="openNewFile"
          >
            <FilePlus :size="15" />{{ t("新建文件") }}
          </button>
          <button
            type="button"
            class="secondary"
            :disabled="busy || !canWrite"
            @click="openMkdir"
          >
            <FolderPlus :size="15" />{{ t("新建文件夹") }}
          </button>
          <button
            type="button"
            class="secondary"
            :disabled="busy || !canWrite"
            :title="t('上传整个文件夹，保留目录结构')"
            @click="dirInput?.click()"
          >
            <FolderOpen :size="15" />{{ t("上传文件夹") }}
          </button>
          <button
            type="button"
            class="primary"
            :disabled="busy || !canWrite"
            @click="fileInput?.click()"
          >
            <Loader2 v-if="busy" :size="15" class="spin" />
            <Upload v-else :size="15" />
            {{ busy ? t("正在处理…") : t("上传文件 / ZIP") }}
          </button>
          <input
            ref="fileInput"
            type="file"
            multiple
            hidden
            @change="handleFiles(($event.target as HTMLInputElement).files)"
          />
          <input
            ref="dirInput"
            type="file"
            multiple
            webkitdirectory
            hidden
            @change="handleFiles(($event.target as HTMLInputElement).files)"
          />
        </div>
      </div>

      <div v-if="mkdirOpen" class="sfd-mkdir">
        <input
          ref="mkdirInput"
          v-model="mkdirName"
          :placeholder="t('新文件夹名称')"
          autocomplete="off"
          @keyup.enter="confirmMkdir"
        />
        <button type="button" class="primary" :disabled="busy" @click="confirmMkdir">
          {{ t("创建") }}
        </button>
        <button type="button" class="secondary" @click="cancelMkdir">
          {{ t("取消") }}
        </button>
      </div>
      <div v-if="newFileOpen" class="sfd-mkdir">
        <input
          ref="newFileInput"
          v-model="newFileName"
          :placeholder="t('新文件名（例如 index.html）')"
          autocomplete="off"
          @keyup.enter="confirmNewFile"
        />
        <button type="button" class="primary" :disabled="busy" @click="confirmNewFile">
          {{ t("创建并编辑") }}
        </button>
        <button type="button" class="secondary" @click="cancelNewFile">
          {{ t("取消") }}
        </button>
      </div>

      <div v-if="uploadProgress !== null" class="sfd-progress" role="status">
        <div class="sfd-progress-bar">
          <div class="sfd-progress-fill" :style="{ width: Math.round((uploadProgress || 0) * 100) + '%' }"></div>
        </div>
        <span>{{ Math.round((uploadProgress || 0) * 100) }}%</span>
      </div>

      <div v-if="selection.count" class="sfd-batchbar">
        <span>{{ tr`已选择 ${selection.count} 项` }}</span>
        <button type="button" class="secondary" :disabled="busy" @click="clearSelection">
          {{ t("取消全选") }}
        </button>
        <button type="button" class="danger-button" :disabled="busy || !canWrite" @click="pendingBatchDelete = true">
          <Trash2 :size="14" />{{ t("批量删除") }}
        </button>
      </div>

      <div
        class="sfd-body"
        :class="{ dragging: dragOver }"
        @dragover.prevent="dragOver = true"
        @dragleave.prevent="dragOver = false"
        @drop.prevent="onDrop"
      >
        <table class="sfd-table">
          <thead>
            <tr>
              <th class="check">
                <input
                  type="checkbox"
                  :checked="selection.all"
                  :indeterminate="selection.some"
                  :disabled="busy || !visibleEntries.length"
                  :aria-label="t('全选当前目录')"
                  @change="selectAll(($event.target as HTMLInputElement).checked)"
                />
              </th>
              <th>{{ t("名称") }}</th>
              <th class="num">{{ t("大小") }}</th>
              <th class="mtime">{{ t("修改时间") }}</th>
              <th class="ops"></th>
            </tr>
          </thead>
          <tbody>
            <tr v-if="path">
              <td colspan="5">
                <button type="button" class="sfd-up" @click="goUp">
                  <ArrowUp :size="15" /> {{ t("返回上级") }}
                </button>
              </td>
            </tr>
            <tr v-if="loading">
              <td colspan="5" class="sfd-empty">
                <Loader2 :size="16" class="spin" /> {{ t("加载中…") }}
              </td>
            </tr>
            <template v-else>
              <tr v-for="entry in visibleEntries" :key="entry.path">
                <td class="check">
                  <input
                    type="checkbox"
                    :checked="selectedPaths.has(entry.path)"
                    :disabled="busy"
                    :aria-label="t('选择')"
                    @change="selectEntry(entry, ($event.target as HTMLInputElement).checked)"
                  />
                </td>
                <td>
                  <button
                    type="button"
                    class="sfd-name"
                    @click="enter(entry)"
                  >
                    <Folder v-if="entry.is_dir" :size="16" class="dir" />
                    <File v-else :size="16" />
                    <span>{{ entry.name }}</span>
                  </button>
                </td>
                <td class="num">{{ entry.is_dir ? "—" : formatBytes(entry.size) }}</td>
                <td class="mtime">{{ modifiedLabel(entry.modified) || "—" }}</td>
                <td class="ops">
                  <button
                    v-if="!entry.is_dir"
                    type="button"
                    class="sfd-op"
                    :aria-label="t('下载')"
                    :title="t('下载')"
                    @click="download(entry)"
                  >
                    <Download :size="16" />
                  </button>
                  <button
                    v-if="canWrite"
                    type="button"
                    class="sfd-op danger"
                    :aria-label="t('删除')"
                    :title="t('删除')"
                    @click="pendingDelete = entry"
                  >
                    <Trash2 :size="16" />
                  </button>
                </td>
              </tr>
              <tr v-if="!visibleEntries.length">
                <td colspan="5" class="sfd-empty">{{ t("目录为空") }}</td>
              </tr>
            </template>
          </tbody>
        </table>
        <p v-if="truncated" class="sfd-note-inline">
          {{ t("文件较多，仅显示前 2000 项。") }}
        </p>
        <div v-if="dragOver" class="sfd-drop-hint">
          <Upload :size="20" />
          {{ t("释放以拖拽上传文件或文件夹") }}
        </div>
      </div>

      <FilePreviewPane
        ref="previewPane"
        :host="host"
        :csrf="csrf"
        :reload="load"
        @note="note = $event"
        @busy="previewLocked = $event"
      />
      <footer class="sfd-footer">
        <p v-if="error" class="sfd-error" role="alert">
          <AlertTriangle :size="14" />{{ error }}
        </p>
        <p v-else-if="note" class="sfd-note" role="status">{{ note }}</p>
        <p v-else class="sfd-hint">
          {{ t("支持多选、整个文件夹与 ZIP（自动解压）；同名文件会先确认。") }}
        </p>
      </footer>

      <div
        v-if="pendingBatchDelete"
        class="sfd-confirm-backdrop"
        @click.self="pendingBatchDelete = false"
      >
        <div class="sfd-confirm" role="alertdialog" aria-modal="true">
          <span class="sfd-confirm-icon"><AlertTriangle :size="22" /></span>
          <p>
            {{ tr`确认删除选中的 ${selection.count} 项？` }}
            <small>{{ t("其中文件夹会被递归删除，此操作不可撤销。") }}</small>
          </p>
          <div class="sfd-confirm-actions">
            <button type="button" class="secondary" @click="pendingBatchDelete = false">
              {{ t("取消") }}
            </button>
            <button type="button" class="danger-button" :disabled="busy" @click="confirmBatchDelete">
              {{ t("批量删除") }}
            </button>
          </div>
        </div>
      </div>

      <div
        v-if="pendingDelete"
        class="sfd-confirm-backdrop"
        @click.self="pendingDelete = null"
      >
        <div class="sfd-confirm" role="alertdialog" aria-modal="true">
          <span class="sfd-confirm-icon"><AlertTriangle :size="22" /></span>
          <p>
            {{
              pendingDelete.is_dir
                ? t("确认删除该文件夹及其中全部内容？")
                : t("确认删除该文件？")
            }}
            <code>{{ pendingDelete.name }}</code>
          </p>
          <div class="sfd-confirm-actions">
            <button type="button" class="secondary" @click="pendingDelete = null">
              {{ t("取消") }}
            </button>
            <button
              type="button"
              class="danger-button"
              :disabled="busy"
              @click="remove(pendingDelete)"
            >
              {{ t("删除") }}
            </button>
          </div>
        </div>
      </div>

      <div
        v-if="conflictPrompt"
        class="sfd-confirm-backdrop"
        @click.self="cancelConflict"
      >
        <div class="sfd-confirm" role="alertdialog" aria-modal="true">
          <span class="sfd-confirm-icon"><AlertTriangle :size="22" /></span>
          <p>
            {{ tr`有 ${conflictPrompt.conflicts.length} 个文件已存在，如何处理？` }}
            <code>{{ conflictPrompt.conflicts.slice(0, 4).join("、") }}{{ conflictPrompt.conflicts.length > 4 ? " …" : "" }}</code>
          </p>
          <div class="sfd-confirm-actions">
            <button type="button" class="secondary" @click="cancelConflict">
              {{ t("取消") }}
            </button>
            <button
              type="button"
              class="secondary"
              @click="confirmConflict(false)"
            >
              {{ t("跳过已存在") }}
            </button>
            <button
              type="button"
              class="danger-button"
              @click="confirmConflict(true)"
            >
              {{ t("覆盖") }}
            </button>
          </div>
        </div>
      </div>
    </section>
  </div>
</template>

<style scoped>
.sfd-backdrop {
  position: fixed;
  inset: 0;
  z-index: 200;
  background: rgba(11, 20, 43, 0.42);
  backdrop-filter: blur(3px);
  display: flex;
  justify-content: flex-end;
}
.sfd-drawer {
  display: flex;
  flex-direction: column;
  width: min(760px, 100vw);
  max-width: 100vw;
  height: 100dvh;
  background: var(--surface);
  color: var(--text);
  box-shadow: -20px 0 70px rgba(0, 0, 0, 0.18);
  outline: none;
  animation: sfd-enter 0.22s ease-out;
}
.sfd-header {
  display: flex;
  align-items: center;
  gap: 14px;
  padding: 24px 28px 20px;
  border-bottom: 1px solid var(--line);
  flex-shrink: 0;
}
.sfd-title-icon {
  display: grid;
  place-items: center;
  width: 45px;
  height: 45px;
  border-radius: 14px;
  background: color-mix(in srgb, var(--accent) 12%, var(--surface));
  color: var(--accent);
  flex-shrink: 0;
}
.sfd-heading {
  flex: 1;
  min-width: 0;
}
.sfd-heading .eyebrow {
  display: block;
  font-size: 10px;
  letter-spacing: 0.12em;
  text-transform: uppercase;
  color: var(--muted);
}
.sfd-heading h2 {
  font-size: 20px;
  margin: 4px 0 0;
  line-height: 1.3;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.sfd-header > .icon-btn {
  margin-left: auto;
}
.sfd-visit {
  display: inline-flex;
  align-items: center;
  gap: 7px;
  flex-shrink: 0;
  padding: 8px 14px;
  border: 1px solid var(--line-strong);
  border-radius: 9px;
  background: var(--surface);
  color: var(--accent);
  font-weight: 500;
  font-size: 13px;
  text-decoration: none;
  white-space: nowrap;
}
.sfd-visit:hover {
  border-color: var(--accent);
  background: color-mix(in srgb, var(--accent) 8%, var(--surface));
}

.sfd-banner {
  display: flex;
  align-items: flex-start;
  gap: 9px;
  margin: 16px 28px 0;
  padding: 11px 14px;
  border-radius: 10px;
  font-size: 12px;
  line-height: 1.6;
}
.sfd-banner.readonly {
  background: color-mix(in srgb, var(--accent-2, #0891b2) 10%, var(--surface));
  color: var(--muted);
  border: 1px solid color-mix(in srgb, var(--accent-2, #0891b2) 30%, var(--line));
}
.sfd-banner svg {
  flex-shrink: 0;
  margin-top: 1px;
}

.sfd-toolbar {
  display: flex;
  flex-wrap: wrap;
  gap: 12px;
  align-items: center;
  justify-content: space-between;
  padding: 16px 28px 12px;
  flex-shrink: 0;
}
.sfd-crumbs {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 3px;
  min-width: 0;
  font-size: 13px;
  color: var(--muted);
}
.sfd-crumb {
  border: 0;
  background: none;
  color: var(--muted);
  font: inherit;
  cursor: pointer;
  padding: 3px 7px;
  border-radius: 7px;
  max-width: 200px;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.sfd-crumb:hover {
  background: var(--surface-2);
  color: var(--text);
}
.sfd-crumb.root {
  font-weight: 600;
}
.sfd-crumb.current {
  color: var(--text);
  font-weight: 600;
}
.sfd-sep {
  color: var(--muted);
  opacity: 0.6;
  user-select: none;
}
.sfd-actions {
  display: flex;
  gap: 8px;
  align-items: center;
  flex-shrink: 0;
  flex-wrap: wrap;
}
.sfd-actions .primary,
.sfd-actions .secondary {
  display: inline-flex;
  align-items: center;
  gap: 7px;
  white-space: nowrap;
}

.sfd-mkdir {
  display: flex;
  gap: 8px;
  align-items: center;
  padding: 0 28px 12px;
  flex-shrink: 0;
}
.sfd-mkdir input {
  flex: 1;
  min-width: 0;
  border: 1px solid var(--line-strong);
  border-radius: 9px;
  background: var(--surface-2);
  color: var(--text);
  padding: 9px 12px;
  font: 13px inherit;
  outline: none;
}
.sfd-mkdir input:focus {
  border-color: var(--accent);
  box-shadow: 0 0 0 3px var(--accent-soft);
}

.sfd-progress {
  display: flex;
  align-items: center;
  gap: 10px;
  padding: 0 28px 12px;
  flex-shrink: 0;
  font-size: 12px;
  color: var(--muted);
  font-variant-numeric: tabular-nums;
}
.sfd-progress-bar {
  flex: 1;
  height: 6px;
  border-radius: 3px;
  background: var(--surface-2);
  overflow: hidden;
}
.sfd-progress-fill {
  height: 100%;
  background: var(--accent);
  border-radius: 3px;
  transition: width 0.15s ease;
}

.sfd-body {
  flex: 1;
  min-height: 160px;
  overflow-y: auto;
  padding: 0 28px 20px;
  position: relative;
  overscroll-behavior: contain;
}
.sfd-body.dragging {
  background: color-mix(in srgb, var(--accent) 4%, var(--surface));
}
.sfd-table {
  width: 100%;
  border-collapse: collapse;
  font-size: 13px;
  border: 1px solid var(--line);
  border-radius: 12px;
  overflow: hidden;
}
.sfd-table th {
  text-align: left;
  font-weight: 600;
  color: var(--muted);
  padding: 10px 12px;
  background: var(--surface-2);
  border-bottom: 1px solid var(--line);
  font-size: 11px;
  letter-spacing: 0.02em;
}
.sfd-table td {
  padding: 7px 12px;
  border-bottom: 1px solid var(--line);
  vertical-align: middle;
}
.sfd-table tbody tr:last-child td {
  border-bottom: 0;
}
.sfd-table th.check,
.sfd-table td.check {
  width: 36px;
  text-align: center;
  padding-left: 12px;
  padding-right: 4px;
}
.sfd-table input[type="checkbox"] {
  accent-color: var(--accent, #6d8cff);
  width: 16px;
  height: 16px;
  cursor: pointer;
}
.sfd-batchbar {
  display: flex;
  align-items: center;
  gap: 10px;
  padding: 8px 18px;
  border-bottom: 1px solid var(--line);
  background: var(--subtle, rgba(255,255,255,0.04));
  font-size: 13px;
}
.sfd-batchbar > span { margin-right: auto; font-weight: 600; }

.sfd-table th.num,
.sfd-table td.num {
  text-align: right;
  width: 90px;
  font-variant-numeric: tabular-nums;
}
.sfd-table th.mtime,
.sfd-table td.mtime {
  color: var(--muted);
  white-space: nowrap;
  font-variant-numeric: tabular-nums;
  width: 150px;
}
.sfd-table th.ops,
.sfd-table td.ops {
  text-align: right;
  width: 76px;
  white-space: nowrap;
}
.sfd-name {
  display: inline-flex;
  align-items: center;
  gap: 8px;
  max-width: 100%;
  border: 0;
  background: none;
  color: var(--text);
  font: inherit;
  cursor: pointer;
  padding: 3px 6px;
  border-radius: 7px;
  text-align: left;
}
.sfd-name:hover {
  background: var(--surface-2);
}
.sfd-name svg {
  flex-shrink: 0;
  color: var(--muted);
}
.sfd-name svg.dir {
  color: var(--accent-2, #0891b2);
}
.sfd-name span {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.sfd-up {
  display: inline-flex;
  align-items: center;
  gap: 7px;
  border: 0;
  background: none;
  color: var(--muted);
  font: 12px inherit;
  cursor: pointer;
  padding: 4px 6px;
  border-radius: 7px;
}
.sfd-up:hover {
  color: var(--accent);
  background: var(--surface-2);
}
.sfd-op {
  display: inline-grid;
  place-items: center;
  width: 30px;
  height: 30px;
  border: 0;
  border-radius: 7px;
  background: transparent;
  color: var(--muted);
  cursor: pointer;
}
.sfd-op:hover {
  background: var(--surface-2);
  color: var(--accent);
}
.sfd-op.danger:hover {
  color: #dc2626;
  background: #dc262610;
}
.sfd-empty {
  text-align: center;
  color: var(--muted);
  padding: 30px 8px;
  font-size: 13px;
}
.sfd-empty svg {
  vertical-align: -3px;
}
.sfd-note-inline {
  margin: 10px 0 0;
  font-size: 11px;
  color: var(--muted);
}
.sfd-drop-hint {
  position: absolute;
  inset: 0;
  display: flex;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  gap: 8px;
  background: color-mix(in srgb, var(--accent) 8%, var(--surface));
  border: 2px dashed var(--accent);
  border-radius: 12px;
  color: var(--accent);
  font-size: 13px;
  pointer-events: none;
}

.sfd-footer {
  flex-shrink: 0;
  padding: 14px 28px 18px;
  border-top: 1px solid var(--line);
  min-height: 46px;
}
.sfd-footer p {
  margin: 0;
  font-size: 12px;
  line-height: 1.6;
}
.sfd-hint {
  color: var(--muted);
}
.sfd-note {
  color: var(--success);
  background: color-mix(in srgb, var(--success) 10%, transparent);
  border-radius: 8px;
  padding: 8px 12px;
}
.sfd-error {
  display: flex;
  align-items: flex-start;
  gap: 7px;
  color: var(--danger);
  background: color-mix(in srgb, var(--danger) 10%, transparent);
  border: 1px solid color-mix(in srgb, var(--danger) 28%, transparent);
  border-radius: 8px;
  padding: 8px 12px;
  overflow-wrap: anywhere;
}
.sfd-error svg {
  flex-shrink: 0;
  margin-top: 2px;
}

.sfd-confirm-backdrop {
  position: absolute;
  inset: 0;
  z-index: 10;
  background: rgba(11, 20, 43, 0.4);
  display: grid;
  place-items: center;
  padding: 24px;
}
.sfd-confirm {
  width: min(400px, 100%);
  background: var(--surface);
  border: 1px solid var(--line);
  border-radius: 16px;
  padding: 22px;
  box-shadow: 0 20px 60px rgba(0, 0, 0, 0.25);
  text-align: center;
}
.sfd-confirm-icon {
  display: inline-grid;
  place-items: center;
  width: 46px;
  height: 46px;
  border-radius: 50%;
  background: #dc262612;
  color: #dc2626;
  margin-bottom: 12px;
}
.sfd-confirm p {
  margin: 0 0 18px;
  font-size: 14px;
  line-height: 1.6;
  color: var(--text);
}
.sfd-confirm code {
  display: block;
  margin-top: 6px;
  font-family: var(--font-mono);
  font-size: 12px;
  color: var(--muted);
  background: var(--surface-2);
  padding: 4px 8px;
  border-radius: 6px;
  overflow-wrap: anywhere;
  max-height: 90px;
  overflow-y: auto;
}
.sfd-confirm-actions {
  display: flex;
  gap: 10px;
  justify-content: center;
  flex-wrap: wrap;
}

.spin {
  animation: sfd-spin 0.8s linear infinite;
}
@keyframes sfd-spin {
  to {
    transform: rotate(360deg);
  }
}
@keyframes sfd-enter {
  from {
    transform: translateX(25px);
    opacity: 0;
  }
  to {
    transform: translateX(0);
    opacity: 1;
  }
}

@media (max-width: 560px) {
  .sfd-header {
    padding: 20px;
  }
  .sfd-toolbar {
    padding: 14px 20px 10px;
    flex-direction: column;
    align-items: stretch;
  }
  .sfd-actions {
    justify-content: flex-end;
  }
  .sfd-actions .primary,
  .sfd-actions .secondary {
    flex: 1;
    justify-content: center;
  }
  .sfd-mkdir {
    padding: 0 20px 10px;
    flex-wrap: wrap;
  }
  .sfd-mkdir input {
    flex-basis: 100%;
  }
  .sfd-progress {
    padding: 0 20px 10px;
  }
  .sfd-body {
    padding: 0 20px 16px;
  }
  .sfd-table th.mtime,
  .sfd-table td.mtime {
    display: none;
  }
  .sfd-footer {
    padding: 12px 20px 16px;
  }
  .sfd-banner {
    margin: 12px 20px 0;
  }
  .sfd-header {
    padding: 16px 16px 14px;
    gap: 10px;
  }
  .sfd-heading h2 {
    font-size: 16px;
  }
  .sfd-visit {
    padding: 6px 10px;
    font-size: 12px;
  }
}
@media (prefers-reduced-motion: reduce) {
  .sfd-drawer {
    animation: none;
  }
  .spin {
    animation: none;
  }
}
.sfd-search {
  min-width: 140px;
  flex: 1;
  border: 1px solid var(--line-strong);
  border-radius: 9px;
  background: var(--surface-2);
  color: var(--text);
  padding: 8px 12px;
  font: inherit;
  font-size: 13px;
  outline: none;
}
.sfd-search:focus {
  border-color: var(--accent);
  box-shadow: 0 0 0 3px var(--accent-soft);
}
</style>
