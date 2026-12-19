import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { nextTick } from "vue";

const { fetch } = vi.hoisted(() => ({ fetch: vi.fn<(url: string) => Promise<Response>>() }));
vi.mock("../src/api", () => ({ apiFetch: fetch }));
vi.mock("../src/i18n", () => ({ t: (text: string) => text }));

function sample(requests: number) {
  const counters = { requests, upload: 0, download: 0, errors: 0 };
  return Response.json({ 1: { recent: counters, total: counters, hourly: [] } });
}

async function serve(url: string) {
  if (!url.includes("/traffic?")) return Response.json([{ id: 1 }]);
  const range = new URL(url, "http://localhost").searchParams.get("range")!;
  return sample(parseInt(range) + (url.includes("layer4-rules") ? 100 : 0));
}

function trafficCalls() {
  return fetch.mock.calls.map(([url]) => url).filter(url => url.includes("/traffic?"));
}

async function fresh() {
  const state = await import("../src/composables/useState");
  state.authenticated.value = true;
  const refresh = await import("../src/composables/useRefresh");
  const traffic = await import("../src/composables/useTraffic");
  return { state, refresh, traffic };
}

beforeEach(() => {
  vi.resetModules();
  fetch.mockReset().mockImplementation(serve);
  vi.useFakeTimers({ toFake: ["Date"], now: new Date("2026-04-12T12:00:00Z") });
  vi.spyOn(Date.prototype, "getTimezoneOffset").mockReturnValue(-480);
});

afterEach(() => {
  vi.restoreAllMocks();
  vi.useRealTimers();
});

describe("traffic by source, range and time zone", () => {
  it.each(["24h", "7d", "30d", "90d"] as const)("fetches only visible data for %s", async range => {
    const { refresh, traffic } = await fresh();
    traffic.trafficRange.value = range;
    await refresh.loadSection("overview");
    expect(trafficCalls()).toEqual([
      `/api/v1/proxy-hosts/traffic?range=${range}&tz=28800`,
      `/api/v1/layer4-rules/traffic?range=${range}&tz=28800`,
    ]);
    expect(traffic.trafficLoadedRange.value).toBe(range);
    expect(traffic.trafficTotals.value.requests).toBe(100 + 2 * parseInt(range));

    for (const [page, source, total] of [
      ["proxy-sites", "proxy-hosts", 30],
      ["layer4", "layer4-rules", 130],
    ] as const) {
      const expected = [`/api/v1/${source}/traffic?range=30d&tz=28800`];
      fetch.mockClear();
      await refresh.loadSection(page);
      expect(trafficCalls()).toEqual(range === "30d" ? [] : expected);
      fetch.mockClear();
      await traffic.refreshTraffic();
      expect(trafficCalls()).toEqual(expected);
      const totals = page === "proxy-sites" ? traffic.webListTotals : traffic.forwardListTotals;
      const index = page === "proxy-sites" ? traffic.siteTrafficIndex : traffic.l4TrafficIndex;
      expect(totals.value.requests).toBe(total);
      expect(index.value[1].recent.requests).toBe(total);
    }
    fetch.mockClear();
    await refresh.loadSection("ddns");
    await traffic.refreshTraffic();
    await refresh.load();
    expect(trafficCalls()).toEqual([]);
  });

  it("shares pending reads and ignores old ranges on an out-of-order completion", async () => {
    const { refresh, traffic } = await fresh();
    const old = Promise.withResolvers<Response>();
    fetch.mockImplementation(url => url.includes("proxy-hosts/traffic?range=24h") ? old.promise : serve(url));
    const initial = refresh.loadSection("overview");
    const duplicate = traffic.refreshTraffic();
    expect(trafficCalls()).toHaveLength(2);
    traffic.trafficRange.value = "90d";
    await nextTick();
    expect(trafficCalls()).toHaveLength(4);
    await traffic.refreshTraffic("navigate");
    old.resolve(new Response(null, { status: 503 }));
    await Promise.all([initial, duplicate]);
    expect(traffic.trafficLoadedRange.value).toBe("90d");
    expect(traffic.trafficTotals.value.requests).toBe(280);
    expect(traffic.trafficError.value).toBe("");
    expect(trafficCalls()).toHaveLength(4);
  });

  it("shares 30d reads across pages without waiting for the other source", async () => {
    const { refresh, traffic } = await fresh();
    const pending = Promise.withResolvers<Response>();
    traffic.trafficRange.value = "30d";
    fetch.mockImplementation(url => url.includes("layer4-rules/traffic?") ? pending.promise : serve(url));
    const initial = refresh.loadSection("overview");
    await refresh.loadSection("proxy-sites");
    expect(traffic.webListTotals.value.requests).toBe(30);
    expect(traffic.trafficUpdatedAt.value).toBe(Date.now());
    pending.resolve(new Response(null, { status: 502 }));
    await initial;
    expect(trafficCalls()).toHaveLength(2);
    expect(traffic.trafficError.value).toBe("");
  });

  it("revalidates expired samples and preserves a failed poll's last update time", async () => {
    const { refresh, traffic } = await fresh();
    await refresh.loadSection("proxy-sites");
    const previous = traffic.trafficUpdatedAt.value;
    vi.setSystemTime(Date.now() + 5000);
    fetch.mockImplementation(url => url.includes("/traffic?") ? Promise.resolve(new Response(null, { status: 503 })) : serve(url));
    await refresh.loadSection("proxy-sites");
    expect(trafficCalls()).toHaveLength(2);
    expect(traffic.trafficError.value).toBeTruthy();
    expect(traffic.webListTotals.value.requests).toBe(30);
    expect(traffic.trafficUpdatedAt.value).toBe(previous);
    fetch.mockImplementation(serve);
    await traffic.refreshTraffic();
    expect(traffic.trafficError.value).toBe("");
    expect(traffic.trafficUpdatedAt.value).toBe(Date.now());
    vi.mocked(Date.prototype.getTimezoneOffset).mockReturnValue(60);
    await refresh.loadSection("proxy-sites");
    expect(trafficCalls().at(-1)).toBe("/api/v1/proxy-hosts/traffic?range=30d&tz=-3600");
  });

  it("prevents pre-reset and pre-logout reads from repopulating statistics", async () => {
    const { refresh, traffic } = await fresh();
    const old = Promise.withResolvers<Response>();
    fetch.mockImplementation(url => url.includes("/traffic?") ? old.promise : serve(url));
    const first = refresh.loadSection("layer4");
    fetch.mockImplementation(serve);
    await traffic.refreshTraffic("reset");
    old.resolve(sample(77));
    await first;
    expect(traffic.forwardListTotals.value.requests).toBe(130);
    const last = Promise.withResolvers<Response>();
    fetch.mockImplementation(() => last.promise);
    const poll = traffic.refreshTraffic();
    refresh.resetLoadedScopes();
    last.resolve(sample(88));
    await poll;
    expect(traffic.forwardListTotals.value.requests).toBe(0);
    expect(traffic.trafficUpdatedAt.value).toBe(0);
    expect(traffic.trafficError.value).toBe("");
  });

  it("keeps a dated sample on ordinary refresh failure but discards it on reset", async () => {
    const { refresh, traffic } = await fresh();
    await refresh.loadSection("proxy-sites");
    const previous = traffic.trafficUpdatedAt.value;
    fetch.mockImplementation(url => url.includes("/traffic?") ? Promise.resolve(new Response(null, { status: 503 })) : serve(url));
    await refresh.load();
    expect(traffic.trafficUpdatedAt.value).toBe(previous);
    expect(traffic.webListTotals.value.requests).toBe(30);
    expect(traffic.trafficError.value).toBeTruthy();
    await traffic.refreshTraffic("reset");
    expect(traffic.webListTotals.value.requests).toBe(0);
    expect(traffic.trafficUpdatedAt.value).toBe(0);
  });
});
