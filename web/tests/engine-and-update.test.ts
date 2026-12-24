import { describe, expect, it } from "vitest";
import {
  isRecoverableProxyDisconnect,
  shouldFinishVersionWait,
  shouldIgnoreProgressSnapshot,
} from "../src/utils/updateRecovery";

describe("shouldFinishVersionWait", () => {
  it("stays waiting when the panel itself is not ok yet", () => {
    expect(shouldFinishVersionWait(null, 20_000)).toBe(false);
    expect(shouldFinishVersionWait({ ok: false, caddy_ready: true }, 20_000)).toBe(false);
  });

  it("finishes immediately when Caddy is ready or not installed (degraded panel-only update)", () => {
    expect(shouldFinishVersionWait({ ok: true, caddy_ready: true }, 0)).toBe(true);
    expect(shouldFinishVersionWait({ ok: true, caddy_ready: false, caddy_installed: false }, 0)).toBe(true);
  });

  it("waits up to 10s when Caddy is installed but unready (e.g. port conflict), then completes", () => {
    expect(shouldFinishVersionWait({ ok: true, caddy_ready: false, caddy_installed: true }, 0)).toBe(false);
    expect(shouldFinishVersionWait({ ok: true, caddy_ready: false, caddy_installed: true }, 9_999)).toBe(false);
    expect(shouldFinishVersionWait({ ok: true, caddy_ready: false, caddy_installed: true }, 10_000)).toBe(true);
  });
});

describe("isRecoverableProxyDisconnect", () => {
  it("treats network errors and gateway errors without a Viya JSON error as recoverable", () => {
    expect(isRecoverableProxyDisconnect(null, null)).toBe(true);
    expect(isRecoverableProxyDisconnect(502, null)).toBe(true);
    expect(isRecoverableProxyDisconnect(503, "")).toBe(true);
    expect(isRecoverableProxyDisconnect(504, {})).toBe(true);
  });

  it("does not swallow explicit Viya backend JSON errors or non-gateway statuses", () => {
    expect(isRecoverableProxyDisconnect(502, { error: "新版本 Caddy 启动失败，已自动回滚" })).toBe(false);
    expect(isRecoverableProxyDisconnect(409, null)).toBe(false);
    expect(isRecoverableProxyDisconnect(403, { error: "当前账号为只读权限" })).toBe(false);
    expect(isRecoverableProxyDisconnect(400, {})).toBe(false);
  });
});

describe("shouldIgnoreProgressSnapshot", () => {
  it("ignores stale snapshots from the previous run while accepting newer runs", () => {
    expect(shouldIgnoreProgressSnapshot(1, 1)).toBe(true);
    expect(shouldIgnoreProgressSnapshot(1, 2)).toBe(true);
    expect(shouldIgnoreProgressSnapshot(2, 1)).toBe(false);
    expect(shouldIgnoreProgressSnapshot(3, 0)).toBe(false);
    expect(shouldIgnoreProgressSnapshot(undefined, 1)).toBe(false);
  });
});
