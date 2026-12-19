import { ref } from "vue";
import { t } from "../i18n";

// Upload pipeline for the static-site file drawer: flatten drag-and-drop
// entries and folder picks into relative paths, detect name clashes, then
// stream the batch through XHR so progress reflects the whole request.
// The composable holds no component state: the shared busy/error/note flags and
// the current path/entries are injected, so the drawer stays the owner.

export type UploadItem = { file: File; rel: string };
type UploadMode = "ask" | "skip" | "overwrite" | "create";

export function siteUploadRequest(path: string, items: UploadItem[], mode: UploadMode) {
  const query = new URLSearchParams({
    path,
    overwrite: mode === "overwrite" ? "1" : mode === "ask" ? "ask" : "0",
  });
  if (mode === "create") query.set("create", "1");
  const body = new FormData();
  for (const item of items) {
    body.append("files", item.file, item.file.name);
    body.append("paths", item.rel);
  }
  return { url: `/upload?${query}`, body };
}

export type UploadResult = {
  ok: boolean;
  status: number;
  error?: string;
  stored?: number;
  extracted?: number;
  skipped?: number;
  conflicts?: string[];
};

export type FileUploadOptions = {
  api: (query?: string) => string;
  getCsrf: () => string;
  getPath: () => string;
  getEntryPaths: () => string[];
  reload: () => Promise<void>;
  setBusy: (value: boolean) => void;
  setError: (value: string) => void;
  setNote: (value: string) => void;
  resetInputs: () => void;
};

export function useFileUpload(options: FileUploadOptions) {
  const uploadProgress = ref<number | null>(null);
  const conflictPrompt = ref<{
    items: UploadItem[];
    conflicts: string[];
    destination: string;
  } | null>(null);
  let activeXhr: XMLHttpRequest | null = null;
  let uploadSeq = 0;

  const destination = () => options.api() + "?" + options.getPath();

  // A folder upload reports paths like "dist/assets/app.js"; drop the top-level
  // folder name so the contents land in the current directory, not a new one.
  function relPathFor(file: File): string {
    const rp = (file as File & { webkitRelativePath?: string })
      .webkitRelativePath;
    if (rp) {
      const parts = rp.split("/").filter(Boolean);
      if (parts.length > 1) return parts.slice(1).join("/");
    }
    return file.name;
  }

  function readAllEntries(
    reader: FileSystemDirectoryReader,
  ): Promise<FileSystemEntry[]> {
    return new Promise((resolve, reject) => {
      const out: FileSystemEntry[] = [];
      const next = () =>
        reader.readEntries((batch) => {
          if (!batch.length) return resolve(out);
          out.push(...batch);
          next();
        }, reject);
      next();
    });
  }

  async function walkEntry(
    entry: FileSystemEntry,
    base: string,
    out: UploadItem[],
    isTop: boolean,
  ): Promise<void> {
    if (entry.isFile) {
      const file = await new Promise<File>((resolve, reject) =>
        (entry as FileSystemFileEntry).file(resolve, reject),
      );
      out.push({ file, rel: base ? `${base}/${entry.name}` : entry.name });
      return;
    }
    if (entry.isDirectory) {
      const reader = (entry as FileSystemDirectoryEntry).createReader();
      const children = await readAllEntries(reader);
      const childBase = isTop
        ? base
        : base
          ? `${base}/${entry.name}`
          : entry.name;
      for (const child of children) await walkEntry(child, childBase, out, false);
    }
  }

  async function collectFromItems(
    items: DataTransferItemList,
  ): Promise<UploadItem[]> {
    // Capture every entry/file synchronously before the first await: once the
    // drop handler yields, browsers lock DataTransfer into protected mode and
    // subsequent webkitGetAsEntry()/getAsFile() calls return null.
    const captured: Array<FileSystemEntry | File> = [];
    for (const item of Array.from(items)) {
      const getEntry = (item as DataTransferItem & {
        webkitGetAsEntry?: () => FileSystemEntry | null;
      }).webkitGetAsEntry;
      const entry = getEntry?.call(item);
      if (entry) {
        captured.push(entry);
      } else {
        const file = item.getAsFile();
        if (file) captured.push(file);
      }
    }
    const out: UploadItem[] = [];
    for (const entry of captured) {
      if (entry instanceof File) {
        out.push({ file: entry, rel: entry.name });
      } else {
        await walkEntry(entry, "", out, true);
      }
    }
    return out;
  }

  function beginUpload(items: UploadItem[]) {
    if (!items.length) return;
    // A listing can be truncated. A local match can authorize a prompt for
    // one file only. Check a full batch (including ZIP contents) on the server.
    const path = options.getPath();
    const { rel } = items[0]!;
    if (items.length === 1 && !rel.includes("/") && !/\.zip$/i.test(rel) &&
        options.getEntryPaths().includes(path ? `${path}/${rel}` : rel)) {
      conflictPrompt.value = { items, conflicts: [rel], destination: destination() };
      return;
    }
    void doUpload(items, "ask");
  }

  function abortUpload() {
    uploadSeq++;
    if (activeXhr) {
      const xhr = activeXhr;
      activeXhr = null;
      xhr.abort();
    }
    uploadProgress.value = null;
    options.setBusy(false);
    options.resetInputs();
  }

  function cancelConflict() {
    conflictPrompt.value = null;
    options.resetInputs();
  }
  function confirmConflict(overwrite: boolean) {
    const prompt = conflictPrompt.value;
    conflictPrompt.value = null;
    if (prompt && prompt.destination === destination()) {
      void doUpload(prompt.items, overwrite ? "overwrite" : "skip");
    } else {
      options.resetInputs();
    }
  }

  async function doUpload(items: UploadItem[], mode: UploadMode) {
    const target = destination();
    const seq = ++uploadSeq;
    if (activeXhr) {
      const prev = activeXhr;
      activeXhr = null;
      prev.abort();
    }
    options.setBusy(true);
    options.setError("");
    options.setNote("");
    uploadProgress.value = 0;
    try {
      const body = await uploadWithXHR(
        items,
        mode,
        seq,
        (p) => {
          if (seq === uploadSeq && target === destination()) {
            uploadProgress.value = p;
          }
        },
      );
      if (seq !== uploadSeq || target !== destination()) return;
      if (body.status === 409 && body.conflicts?.length) {
        conflictPrompt.value = { items, conflicts: body.conflicts, destination: target };
        return;
      }
      if (!body.ok) throw Error(t(body.error) || t("上传失败"));
      const stored = body.stored || 0;
      const extracted = body.extracted || 0;
      const skipped = body.skipped || 0;
      const parts: string[] = [];
      if (stored) parts.push(t("已上传 ") + stored + t(" 个文件"));
      if (extracted) parts.push(t("解压 ") + extracted + t(" 个文件"));
      if (skipped) parts.push(t("跳过 ") + skipped + t(" 个已存在文件"));
      options.setNote(
        parts.length
          ? parts.join("，") + " · " + t("内容已由 Caddy 实时对外服务")
          : t("没有文件被上传"),
      );
      await options.reload();
    } catch (e) {
      if (seq === uploadSeq && target === destination()) {
        options.setError(e instanceof Error ? e.message : t("上传失败"));
      }
    } finally {
      if (seq === uploadSeq) {
        options.setBusy(false);
        uploadProgress.value = null;
        options.resetInputs();
      }
    }
  }

  function uploadWithXHR(
    items: UploadItem[],
    mode: UploadMode,
    seq: number,
    onProgress: (p: number) => void,
  ): Promise<UploadResult> {
    return new Promise((resolve, reject) => {
      const xhr = new XMLHttpRequest();
      activeXhr = xhr;
      const clearActive = () => {
        if (activeXhr === xhr) activeXhr = null;
      };
      const { url, body } = siteUploadRequest(options.getPath(), items, mode);
      xhr.open("POST", options.api(url));
      xhr.setRequestHeader("X-CSRF-Token", options.getCsrf());
      xhr.upload.onprogress = (e) => {
        if (e.lengthComputable && e.total > 0) onProgress(e.loaded / e.total);
      };
      xhr.onload = () => {
        clearActive();
        if (seq !== uploadSeq) {
          resolve({ ok: false, status: 0 });
          return;
        }
        if (xhr.status === 401) {
          window.dispatchEvent(new Event("viya:session-expired"));
        }
        try {
          resolve({
            ...JSON.parse(xhr.responseText),
            ok: xhr.status >= 200 && xhr.status < 300,
            status: xhr.status,
          });
        } catch {
          resolve({ ok: false, status: xhr.status, error: "invalid response" });
        }
      };
      xhr.onabort = () => {
        clearActive();
        resolve({ ok: false, status: 0 });
      };
      xhr.onerror = () => {
        clearActive();
        reject(new Error(t("网络错误，上传中断")));
      };
      xhr.send(body);
    });
  }

  function handleFiles(files: FileList | File[] | null) {
    if (!files || !files.length) return;
    const items = Array.from(files).map((f) => ({ file: f, rel: relPathFor(f) }));
    options.resetInputs();
    beginUpload(items);
  }

  // Drop payloads prefer the Entry API (folders and nested structure); bare
  // file lists are the fallback for browsers that only expose files.
  async function dropTransfer(dataTransfer: DataTransfer | null) {
    if (dataTransfer?.items?.length) {
      const target = destination();
      const items = await collectFromItems(dataTransfer.items);
      if (items.length && target === destination()) beginUpload(items);
      return;
    }
    handleFiles(dataTransfer?.files || null);
  }

  return {
    uploadProgress,
    conflictPrompt,
    beginUpload,
    abortUpload,
    cancelConflict,
    confirmConflict,
    handleFiles,
    dropTransfer,
  };
}
