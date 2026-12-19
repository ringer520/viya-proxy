import { beforeEach, describe, expect, it, vi } from "vitest";

const { calls, replies } = vi.hoisted(() => ({
  calls: [] as string[],
  replies: new Map<string, Promise<Response>>(),
}));

vi.mock("../src/api", () => ({
  apiFetch: (url: string) => {
    calls.push(url);
    return replies.get(url) ?? Promise.resolve(Response.json([]));
  },
}));

vi.mock("../src/i18n", () => ({
  t: (text: string) => text,
  tr: (parts: TemplateStringsArray, ...values: unknown[]) =>
    parts.reduce((out, part, i) => out + (i ? String(values[i - 1] ?? "") : "") + part, ""),
}));

beforeEach(() => {
  calls.length = 0;
  replies.clear();
  vi.resetModules();
});

// A fresh module instance per test resets the scope cache.
async function fresh() {
  return import("../src/composables/useRefresh");
}

describe("loadSection / per-page lazy loading", () => {
  it("loads only the scopes a page needs, including its dialog dependencies", async () => {
    const { loadSection } = await fresh();
    await loadSection("ddns");

    // core(2) + ddns(1) + dns(1): the DDNS form picks from DNS credentials.
    expect(calls.length).toBe(4);
    expect(calls).toContain("/api/v1/health");
    expect(calls).toContain("/api/v1/ddns-records");
    expect(calls).toContain("/api/v1/dns-providers");
    expect(calls).not.toContain("/api/v1/ip-bans");
    expect(calls).not.toContain("/api/v1/layer4-rules");
    expect(new Set(calls).size).toBe(calls.length);
  });

  it("does not refetch scopes already loaded by another page", async () => {
    const { loadSection } = await fresh();
    await loadSection("overview");
    expect(calls.length).toBe(9);

    calls.length = 0;
    await loadSection("ddns");
    expect(calls).toEqual([]);
  });

  it("does not drop a second page when two pages load concurrently", async () => {
    // Regression: one global loading flag made a quick A -> B switch skip
    // B's requests entirely and leave the page empty.
    const { loadSection } = await fresh();
    await Promise.all([loadSection("ddns"), loadSection("ip-bans")]);
    expect(calls).toContain("/api/v1/ddns-records");
    expect(calls).toContain("/api/v1/ip-bans");
  });

  it("shares a pending scope on A → B → A and only shows errors for the visible page", async () => {
    const { loadSection } = await fresh();
    const state = await import("../src/composables/useState");
    const rules = Promise.withResolvers<Response>();
    const records = Promise.withResolvers<Response>();
    replies.set("/api/v1/layer4-rules", rules.promise);
    replies.set("/api/v1/ddns-records", records.promise);
    const first = loadSection("layer4");
    const middle = loadSection("ddns");
    const back = loadSection("layer4");
    expect(new Set(calls).size).toBe(calls.length);
    expect(calls).toHaveLength(5);
    records.resolve(new Response(null, { status: 503 }));
    await middle;
    expect(state.refreshing.value).toBe(true);
    expect(state.error.value).toBe("");
    rules.resolve(Response.json([{ id: 1 }]));
    await Promise.all([first, back]);
    expect(state.l4Rules.value).toEqual([{ id: 1 }]);
    expect(state.refreshing.value).toBe(false);
    expect(state.error.value).toBe("");
    expect(Object.keys(state.refreshErrors.value)).toEqual(["/api/v1/ddns-records"]);

    calls.length = 0;
    replies.set("/api/v1/ddns-records", Promise.resolve(Response.json([{ id: 2 }])));
    await loadSection("ddns");
    expect(calls).toEqual(["/api/v1/ddns-records"]);
    expect(state.ddnsRecords.value).toEqual([{ id: 2 }]);
    expect(state.refreshErrors.value).toEqual({});
  });

  it("retains successful data when the previous page completes last", async () => {
    const { loadSection } = await fresh();
    const state = await import("../src/composables/useState");
    const bans = Promise.withResolvers<Response>();
    replies.set("/api/v1/ip-bans", bans.promise);
    replies.set("/api/v1/layer4-rules", Promise.resolve(Response.json([{ id: 9 }])));
    const background = loadSection("ip-bans");
    await loadSection("layer4");
    expect(state.refreshing.value).toBe(false);
    bans.resolve(Response.json([{ id: 4 }]));
    await background;
    expect(state.ipBans.value).toEqual([{ id: 4 }]);
    expect(state.l4Rules.value).toEqual([{ id: 9 }]);
    expect(state.error.value).toBe("");
    expect(state.refreshing.value).toBe(false);
  });

  it("prevents an old read from rolling back a full refresh after a write", async () => {
    const { loadSection, load } = await fresh();
    const state = await import("../src/composables/useState");
    const old = Promise.withResolvers<Response>();
    replies.set("/api/v1/layer4-rules", old.promise);
    const first = loadSection("layer4");
    replies.set("/api/v1/layer4-rules", Promise.resolve(Response.json([{ id: 2 }])));
    await Promise.all([load(), loadSection("layer4")]);
    old.resolve(Response.json([{ id: 1 }]));
    await first;
    expect(calls.filter(url => url.endsWith("/layer4-rules"))).toHaveLength(2);
    expect(state.l4Rules.value).toEqual([{ id: 2 }]);
    expect(state.error.value).toBe("");
    expect(state.refreshing.value).toBe(false);
  });

  it("invalidates both list and task responses on logout, including old 401s", async () => {
    const { loadSection, resetLoadedScopes } = await fresh();
    const state = await import("../src/composables/useState");
    const certs = await import("../src/composables/useCertificates");
    const old = Promise.withResolvers<Response>();
    const managed = Promise.withResolvers<Response>();
    replies.set("/api/v1/proxy-hosts", old.promise);
    replies.set("/api/v1/managed-certificates", managed.promise);
    const first = loadSection("certificates");
    resetLoadedScopes();
    expect(state.refreshing.value).toBe(false);
    expect(state.lastRefreshedAt.value).toBe(0);
    replies.clear();
    state.authenticated.value = true;
    replies.set("/api/v1/managed-certificates", Promise.resolve(Response.json([{ id: 2 }])));
    await loadSection("certificates");
    old.resolve(new Response(null, { status: 401 }));
    managed.resolve(Response.json([{ id: 1 }]));
    await first;
    expect(state.authenticated.value).toBe(true);
    expect(certs.managedCertificates.value).toEqual([{ id: 2 }]);
    expect(state.error.value).toBe("");
    expect(state.refreshErrors.value).toEqual({});
  });

  it("does not abort openSecurityDefaults when an unrelated load() invalidates refreshSignal", async () => {
    const { load } = await fresh();
    const state = await import("../src/composables/useState");
    const security = await import("../src/composables/useSecurity");
    const defaultsReply = Promise.withResolvers<Response>();
    replies.set("/api/v1/security-defaults", defaultsReply.promise);
    const opening = security.openSecurityDefaults();
    replies.set("/api/v1/security-defaults", Promise.resolve(Response.json({ global: {}, domains: {} })));
    const reload = load();
    defaultsReply.resolve(Response.json({ global: { mode: "none" }, domains: {} }));
    await Promise.all([opening, reload]);
    expect(security.securityDialog.value.open).toBe(true);
    expect(state.error.value).toBe("");
  });
});
