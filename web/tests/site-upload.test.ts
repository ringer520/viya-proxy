import { afterEach, describe, expect, it, vi } from "vitest";
import { siteUploadRequest, useFileUpload } from "../src/composables/useFileUpload";

vi.mock("../src/i18n", () => ({ t: (s: string) => s }));
afterEach(() => vi.unstubAllGlobals());

function setup() {
  const requests: string[] = [];
  let path = "docs";
  class Request {
    upload = {};
    status = 201;
    responseText = '{"stored":1}';
    onload = () => {};
    open(_method: string, url: string) {
      requests.push(url);
      if (url.includes("overwrite=ask")) {
        this.status = 409;
        this.responseText = '{"conflicts":["assets/app.js"]}';
      }
    }
    setRequestHeader() {}
    send() { this.onload(); }
  }
  vi.stubGlobal("XMLHttpRequest", Request);
  const reload = vi.fn(async () => {});
  const uploader = useFileUpload({
    api: (suffix = "") => "/files" + suffix,
    getPath: () => path,
    getCsrf: () => "",
    getEntryPaths: () => ["docs/index.html"],
    setBusy: vi.fn(), setNote: vi.fn(), setError: vi.fn(), resetInputs: vi.fn(),
    reload,
  });
  return { uploader, requests, reload, navigate: (dir: string) => { path = dir; } };
}

describe("static site uploads", () => {
  it("uses the selected directory and exclusive creation for a new file", () => {
    const file = new File([], "index.html");
    const req = siteUploadRequest("文档/a & b", [{ file, rel: file.name }], "create");
    const query = new URL(req.url, "https://site.test").searchParams;
    expect(query.get("path")).toBe("文档/a & b");
    expect(query.get("create")).toBe("1");
    expect(query.get("overwrite")).toBe("0");
    expect(req.body.getAll("paths")).toEqual(["index.html"]);
    expect(req.body.getAll("files")).toHaveLength(1);
  });

  it("matches root-relative listing entries before uploading in a subdirectory", () => {
    const { uploader, requests } = setup();
    uploader.handleFiles([new File(["new"], "index.html")]);
    expect(requests).toEqual([]);
    expect(uploader.conflictPrompt.value?.conflicts).toEqual(["index.html"]);
    uploader.confirmConflict(false);
    expect(requests).toEqual(["/files/upload?path=docs&overwrite=0"]);
  });

  it("checks the full batch even if the visible listing contains one match", async () => {
    const { uploader, requests } = setup();
    uploader.handleFiles([new File(["one"], "index.html"), new File(["two"], "second.html")]);
    expect(requests).toEqual(["/files/upload?path=docs&overwrite=ask"]);
    await Promise.resolve();
    uploader.cancelConflict();
    expect(requests).toHaveLength(1);
  });

  it("waits for explicit confirmation after the server reports ZIP conflicts", async () => {
    const { uploader, requests, reload } = setup();
    uploader.handleFiles([new File(["zip"], "bundle.zip")]);
    await Promise.resolve();
    expect(uploader.conflictPrompt.value?.conflicts).toEqual(["assets/app.js"]);
    expect(reload).not.toHaveBeenCalled();
    uploader.confirmConflict(true);
    await Promise.resolve();
    expect(requests).toEqual(["/files/upload?path=docs&overwrite=ask", "/files/upload?path=docs&overwrite=1"]);
    expect(reload).toHaveBeenCalledOnce();
  });

  it("does not apply an old overwrite decision to another folder", () => {
    const { uploader, requests, navigate } = setup();
    uploader.handleFiles([new File(["new"], "index.html")]);
    navigate("other");
    uploader.confirmConflict(true);
    expect(requests).toEqual([]);
  });

  it("captures all dropped entries synchronously before awaiting entry reads", async () => {
    const uploadedPaths: string[] = [];
    class Request {
      upload = {};
      status = 201;
      responseText = '{"stored":2}';
      onload = () => {};
      open() {}
      setRequestHeader() {}
      send(body: FormData) {
        uploadedPaths.push(...(body.getAll("paths") as string[]));
        this.onload();
      }
    }
    vi.stubGlobal("XMLHttpRequest", Request);
    const uploader = useFileUpload({
      api: (suffix = "") => "/files" + suffix,
      getPath: () => "docs",
      getCsrf: () => "",
      getEntryPaths: () => [],
      setBusy: vi.fn(), setNote: vi.fn(), setError: vi.fn(), resetInputs: vi.fn(),
      reload: vi.fn(async () => {}),
    });

    // Simulate the browser locking DataTransfer into protected mode once the
    // first async entry read yields.
    let locked = false;
    const makeEntry = (name: string) => ({
      isFile: true,
      isDirectory: false,
      name,
      file(cb: (f: File) => void) {
        locked = true;
        queueMicrotask(() => cb(new File([name], name)));
      },
    });
    const fakeItems = [
      { webkitGetAsEntry: () => (locked ? null : makeEntry("first.txt")), getAsFile: () => null },
      { webkitGetAsEntry: () => (locked ? null : makeEntry("second.txt")), getAsFile: () => null },
    ];
    await uploader.dropTransfer({ items: fakeItems } as unknown as DataTransfer);
    expect(uploadedPaths).toEqual(["first.txt", "second.txt"]);
  });

  it("resets file inputs on local conflict cancellation and aborts in-flight XHR", () => {
    const resetInputs = vi.fn();
    const setBusy = vi.fn();
    const setError = vi.fn();
    let aborted = false;
    let triggerLoad: (() => void) | null = null;
    class DeferredRequest {
      upload = {};
      status = 401;
      responseText = "";
      onload = () => {};
      onabort = () => {};
      open() {}
      setRequestHeader() {}
      send() { triggerLoad = () => this.onload(); }
      abort() { aborted = true; this.onabort(); }
    }
    vi.stubGlobal("XMLHttpRequest", DeferredRequest);
    const dispatchEvent = vi.fn();
    vi.stubGlobal("window", { dispatchEvent });
    const uploader = useFileUpload({
      api: (suffix = "") => "/files" + suffix,
      getPath: () => "docs",
      getCsrf: () => "",
      getEntryPaths: () => ["docs/index.html"],
      setBusy, setNote: vi.fn(), setError, resetInputs,
      reload: vi.fn(async () => {}),
    });
    uploader.handleFiles([new File(["new"], "index.html")]);
    uploader.cancelConflict();
    expect(resetInputs).toHaveBeenCalledTimes(2);

    uploader.handleFiles([new File(["ok"], "fresh.html")]);
    uploader.abortUpload();
    expect(aborted).toBe(true);
    triggerLoad?.();
    expect(dispatchEvent).not.toHaveBeenCalled();
    expect(setError).not.toHaveBeenCalledWith(expect.stringMatching(/.+/));
  });
});
