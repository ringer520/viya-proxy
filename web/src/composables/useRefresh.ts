import { apiFetch as fetch } from "../api";
import { t } from "../i18n";
import { refreshTraffic, resetTrafficState, selectTrafficSection } from "./useTraffic";
import type {
  Certificate,
  DDNSRecord,
  ExpiringCertificate,
  Host,
  IPBan,
  Layer4Rule,
  Provider,
  UpstreamHealth,
} from "../types";
import { refreshErrors,applyRetryVisible,authenticated,csrfToken,error,deleteBusy,ddnsRefreshSequence,refreshing,hosts,providers,l4Rules,ddnsRecords,certificates,ipBans,certExpiring,upstreamHealth,online,caddyInstalled,caddyRunning,lastRefreshedAt } from "./useState";

// ---- request sequencing (cross-domain) ----
type Scope = "core" | "sites" | "layer4" | "ddns" | "certs" | "dns" | "bans" | "security";
const allScopes: Scope[] = ["core", "sites", "layer4", "ddns", "certs", "dns", "bans", "security"];
type Task = { scope: Scope; refresh: () => Promise<unknown> };
const domainRefreshers = new Map<string, Task>();
export function registerRefreshTask(name: string, refresh: () => Promise<unknown>, scope: Scope = "core") {
  domainRefreshers.set(name, { scope, refresh });
}

type Target = { url: string; scope: Scope; apply: (data: unknown) => void };
const targets: Target[] = [
  { url: "/api/v1/health", scope: "core", apply: data => { const d = data as { ok?: boolean; caddy_ready?: boolean; caddy_installed?: boolean; caddy_running?: boolean } | null; online.value = !!(d?.ok && d?.caddy_ready); caddyInstalled.value = d?.caddy_installed !== false; caddyRunning.value = !!d?.caddy_running } },
  { url: "/api/v1/proxy-hosts", scope: "core", apply: data => { hosts.value = data as Host[] } },
  { url: "/api/v1/proxy-hosts/health", scope: "sites", apply: data => { upstreamHealth.value = (data && typeof data === "object" ? data : {}) as Record<string, UpstreamHealth> } },
  { url: "/api/v1/layer4-rules", scope: "layer4", apply: data => { l4Rules.value = data as Layer4Rule[] } },
  { url: "/api/v1/ddns-records", scope: "ddns", apply: data => { ddnsRecords.value = data as DDNSRecord[] } },
  { url: "/api/v1/custom-certificates", scope: "certs", apply: data => { certificates.value = data as Certificate[] } },
  { url: "/api/v1/certificates/expiring?days=30", scope: "certs", apply: data => { const d = data as { certificates?: ExpiringCertificate[] } | null; certExpiring.value = Array.isArray(d?.certificates) ? d.certificates : [] } },
  { url: "/api/v1/dns-providers", scope: "dns", apply: data => { providers.value = data as Provider[] } },
  { url: "/api/v1/ip-bans", scope: "bans", apply: data => { ipBans.value = data as IPBan[] } },
];
const refreshLabels: Record<string, string> = { '/api/v1/proxy-hosts': 'Web 服务', '/api/v1/health': '引擎状态', '/api/v1/dns-providers': 'DNS 凭据', '/api/v1/layer4-rules': '端口转发', '/api/v1/ddns-records': '动态 DNS', '/api/v1/custom-certificates': 'SSL 证书', '/api/v1/ip-bans': 'IP 封禁', '/api/v1/certificates/expiring?days=30': '证书到期状态', '/api/v1/proxy-hosts/health': '上游状态', 'security-defaults': '安全默认策略', hosts: 'Web 服务', certificates: 'SSL 证书' };

// What each page actually reads. Loading only these keeps the first paint to
// one request per data group instead of the whole console's worth of lists.
// A page also needs the lists its dialogs offer. The site, DDNS and certificate
// forms all pick from the DNS credentials, and the site form additionally picks
// from the custom certificates, so those pages load them up front instead of
// opening a dialog with an empty dropdown that claims nothing is configured.
const sectionScopes: Record<string, Scope[]> = {
  overview: allScopes,
  "proxy-sites": ["core", "sites", "dns", "certs", "bans", "security"],
  layer4: ["core", "layer4"],
  ddns: ["core", "ddns", "dns"],
  certificates: ["core", "certs", "dns"],
  "dns-providers": ["core", "dns", "ddns", "certs"],
  "ip-bans": ["core", "bans", "security"],
  // The log table links each hit back to its ban rule.
  "access-logs": ["core", "bans"],
  "config-history": ["core"],
};

// A pending promise is shared by every page using its scope. Successful
// results stay cached until a write, manual reload or session change.
const pendingScopes = new Map<Scope, Promise<string[]>>();
const loadedScopes = new Set<Scope>();
let refreshController = new AbortController();
let currentView = 0;

export function refreshSignal() {
  return refreshController.signal;
}

async function loadTarget(target: Target, signal: AbortSignal) {
  const ddnsSequence = ddnsRefreshSequence.value;
  const response = await fetch(target.url, { signal });
  if (signal.aborted) return;
  if (response.status === 401) {
    authenticated.value = false;
    csrfToken.value = "";
    resetLoadedScopes();
    return;
  }
  if (!response.ok) throw Error(String(response.status));
  const data = await response.json();
  if (signal.aborted) return;
  if (target.scope === "ddns" && ddnsSequence !== ddnsRefreshSequence.value) return;
  target.apply(data);
}

async function runScope(scope: Scope, signal: AbortSignal) {
  const requests = new Map<string, Promise<unknown>>();
  for (const target of targets) {
    if (target.scope === scope) requests.set(target.url, loadTarget(target, signal));
  }
  for (const [name, task] of domainRefreshers) {
    if (task.scope === scope) requests.set(name, task.refresh());
  }
  const results = await Promise.allSettled(requests.values());
  if (signal.aborted) return [];
  const failures: string[] = [];
  const names = [...requests.keys()];
  results.forEach((result, index) => {
    const name = names[index]!;
    if (result.status === "rejected" || result.value === false) {
      failures.push(name);
      refreshErrors.value[name] = t("读取失败，请重试");
      if (name === "/api/v1/health") online.value = false;
    } else {
      delete refreshErrors.value[name];
    }
  });
  // Retry only the failed groups on the next visit.
  pendingScopes.delete(scope);
  if (!failures.length) loadedScopes.add(scope);
  return failures;
}

function requestScope(scope: Scope) {
  const existing = pendingScopes.get(scope);
  if (existing) return existing;
  const request = runScope(scope, refreshSignal());
  pendingScopes.set(scope, request);
  return request;
}

async function refreshView(scopes: Scope[]) {
  // Only the foreground page owns its spinner and error banner. Background
  // requests can still populate their own lists, including after A → B → A.
  const view = ++currentView;
  const missing = scopes.filter(scope => !loadedScopes.has(scope));
  refreshing.value = missing.length > 0;
  error.value = "";
  if (!missing.length) return;
  try {
    const failures = (await Promise.all(missing.map(requestScope))).flat();
    if (view !== currentView) return;
    if (failures.length) {
      error.value = t("部分数据刷新失败，已保留上次结果") + "：" +
        failures.map(name => t(refreshLabels[name] || name)).join("、");
    } else {
      lastRefreshedAt.value = Date.now();
    }
  } finally {
    if (view === currentView) refreshing.value = false;
  }
}

function invalidateScopes() {
  currentView++;
  refreshController.abort();
  refreshController = new AbortController();
  ddnsRefreshSequence.value++;
  pendingScopes.clear();
  loadedScopes.clear();
  refreshErrors.value = {};
}

/** Full refresh after a write or manual reload must not join pre-write reads. */
export async function load() {
  invalidateScopes();
  await Promise.all([refreshView(allScopes), refreshTraffic("reload")]);
}

export function resetLoadedScopes() {
  invalidateScopes();
  resetTrafficState();
  refreshing.value = false;
  error.value = "";
  lastRefreshedAt.value = 0;
}

/** Traffic has a shorter lifetime and a different key for each range. */
export async function loadSection(section: string) {
  await Promise.all([
    refreshView(sectionScopes[section] ?? ["core"]),
    selectTrafficSection(section),
  ]);
}

export async function performDelete(url: string) {
  if (deleteBusy.value) return;
  deleteBusy.value = true;
  let failure = "";
  ddnsRefreshSequence.value++;
  try {
    const r = await fetch(url, {
      method: "DELETE",
      headers: { "X-CSRF-Token": csrfToken.value },
    });
    if (!r.ok) {
      const body = await r.json();
      if (r.status === 502) applyRetryVisible.value = true;
      throw Error(t(body.error) || t("删除失败"));
    }
    applyRetryVisible.value = false;
  } catch (e) {
    failure = e instanceof Error ? t(e.message) : t("删除失败");
  } finally {
    ddnsRefreshSequence.value++;
    await load();
    if (failure) error.value = failure;
    deleteBusy.value = false;
  }
}
