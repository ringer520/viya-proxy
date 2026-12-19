import { apiFetch as fetch } from "../api";
// Traffic aggregation for web sites and layer4 forwards. Both sources are
// merged on the overview; the helpers here precompute per-host/per-rule
// indices so the template never re-derives them on every render.
import { computed, ref, shallowReactive, watch } from "vue";
import { t } from "../i18n";
import type {
  Counters,
  Host,
  Layer4Rule,
  SiteTraffic,
  TrafficRankRow,
} from "../types";
import { authenticated, hosts, l4Rules } from "./useState";

type TrafficRange = "24h" | "7d" | "30d" | "90d";
type TrafficData = Record<string, SiteTraffic>;
type Sample = { data: TrafficData; updatedAt: number; error: string };
export const trafficRange = ref<TrafficRange>("24h");
const section = ref("");
const timezone = ref(-new Date().getTimezoneOffset() * 60);
const samples = shallowReactive(new Map<string, Sample>());
const pending = new Map<string, Promise<void>>();
let controller = new AbortController();
const emptyData: TrafficData = {};

function trafficURL(kind: "proxy-hosts" | "layer4-rules", range: TrafficRange) {
  return `/api/v1/${kind}/traffic?range=${range}&tz=${timezone.value}`;
}
const overviewURLs = computed(() => [
  trafficURL("proxy-hosts", trafficRange.value),
  trafficURL("layer4-rules", trafficRange.value),
]);
const visibleURLs = computed(() => {
  switch (section.value) {
    case "overview": return overviewURLs.value;
    case "proxy-sites": return [trafficURL("proxy-hosts", "30d")];
    case "layer4": return [trafficURL("layer4-rules", "30d")];
    default: return [];
  }
});
export const trafficError = computed(() =>
  visibleURLs.value.map(url => samples.get(url)?.error).find(Boolean) || "",
);
// When a source is still showing a previous sample, report its actual age.
export const trafficUpdatedAt = computed(() => visibleURLs.value.length
  ? Math.min(...visibleURLs.value.map(url => samples.get(url)?.updatedAt ?? 0))
  : 0,
);
export const trafficLoadedRange = computed(() =>
  overviewURLs.value.every(url => samples.get(url)?.updatedAt) ? trafficRange.value : null,
);
export const traffic = computed(() => samples.get(overviewURLs.value[0])?.data ?? emptyData);
export const l4Traffic = computed(() => samples.get(overviewURLs.value[1])?.data ?? emptyData);
// List statistics always describe 30 days, regardless of the overview's selected range.
const webListSample = computed(() => samples.get(trafficURL("proxy-hosts", "30d")));
const forwardListSample = computed(() => samples.get(trafficURL("layer4-rules", "30d")));
const siteTrafficMonth = computed(() => webListSample.value?.data ?? emptyData);
const forwardTrafficMonth = computed(() => forwardListSample.value?.data ?? emptyData);
export const webListUpdatedAt = computed(() => webListSample.value?.updatedAt ?? 0);
export const forwardListUpdatedAt = computed(() => forwardListSample.value?.updatedAt ?? 0);
export const webListError = computed(() => webListSample.value?.error ?? "");
export const forwardListError = computed(() => forwardListSample.value?.error ?? "");
export const webListTotals = computed(() => sumRecent(siteTrafficMonth.value));
export const forwardListTotals = computed(() => sumRecent(forwardTrafficMonth.value));
function sumRecent(data: Record<string, SiteTraffic>) {
 const sum=emptyCounters(); for(const item of Object.values(data)) addCounter(sum,item.recent); return sum;
}

const emptyCounters = (): Counters => ({
  requests: 0,
  errors: 0,
  upload: 0,
  download: 0,
});
// The overview metrics combine web sites and port forwards. For layer4 rules
// "requests" carries the connection count, so the sum reads naturally as
// "requests / connections" once both sources are merged.
export const trafficTotals = computed(() => {
  const sum = emptyCounters();
  addCounter(sum, trafficWebTotals.value);
  addCounter(sum, trafficForwardTotals.value);
  return sum;
});
// The error rate above only describes web requests, so the two halves are
// exposed separately instead of being summed into one ambiguous number.
export const trafficWebTotals = computed(() => sumRecent(traffic.value));
export const trafficForwardTotals = computed(() => sumRecent(l4Traffic.value));
// `total` is a full-table sum from SQLite: unlike the sliding `recent` window
// it does not shrink after a restart or when the selected range changes. The
// panel used to render only `recent`, which made persisted history look lost.
// History older than the configured retention (90 days by default) is pruned,
// so this is a "retained lifetime" total rather than a true all-time counter.
export const trafficLifetimeTotals = computed(() => {
  const sum = emptyCounters();
  for (const item of Object.values(traffic.value)) addCounter(sum, item.total || ZERO_COUNTERS);
  for (const item of Object.values(l4Traffic.value)) addCounter(sum, item.total || ZERO_COUNTERS);
  return sum;
});
function addCounter(sum: Counters, from: Counters) {
  sum.requests += from.requests;
  sum.errors += from.errors;
  sum.upload += from.upload;
  sum.download += from.download;
}
// Stable zero-value buckets: the template reads stats many times per render,
// so allocating a fresh object for sites without traffic wasted both memory and
// reference equality (each call looked like a new value to Vue).
const ZERO_COUNTERS = Object.freeze(emptyCounters()) as Counters;
const EMPTY_SITE_TRAFFIC: SiteTraffic = {
  total: ZERO_COUNTERS,
  recent: ZERO_COUNTERS,
  hourly: [],
};
export const siteTrafficIndex = computed(() => {
  const index: Record<number, SiteTraffic> = {};
  for (const host of hosts.value)
    index[host.id] = siteTrafficMonth.value[host.id] || EMPTY_SITE_TRAFFIC;
  return index;
});
export function siteStats(host: Host): SiteTraffic {
  return siteTrafficIndex.value[host.id] || EMPTY_SITE_TRAFFIC;
}
export const l4TrafficIndex = computed(() => {
  const index: Record<number, SiteTraffic> = {};
  for (const rule of l4Rules.value)
    index[rule.id] = forwardTrafficMonth.value[rule.id] || EMPTY_SITE_TRAFFIC;
  return index;
});
export function l4Stats(rule: Layer4Rule): SiteTraffic {
  return l4TrafficIndex.value[rule.id] || EMPTY_SITE_TRAFFIC;
}
// Precomputed once per traffic refresh: 24 aligned buckets plus the peak
// volume per site. The template previously recomputed both for every bar.
function hourIndexFor(summaries: Record<string, SiteTraffic>) {
  const current = Math.floor(Date.now() / 3600000) * 3600;
  const index: Record<
    number,
    { points: ({ hour: number } & Counters)[]; max: number }
  > = {};
  for (const [id, summary] of Object.entries(summaries)) {
    const byHour = new Map<number, { hour: number } & Counters>();
    for (const point of summary.hourly) byHour.set(point.hour, point);
    const points: ({ hour: number } & Counters)[] = [];
    let max = 0;
    for (let offset = 23; offset >= 0; offset--) {
      const hour = current - offset * 3600;
      const point = byHour.get(hour) || { hour, ...ZERO_COUNTERS };
      points.push(point);
      const volume = point.upload + point.download;
      if (volume > max) max = volume;
    }
    index[Number(id)] = { points, max };
  }
  return index;
}
export const trafficHourIndex = computed(() => hourIndexFor(traffic.value));
export const l4HourIndex = computed(() => hourIndexFor(l4Traffic.value));
// Longer windows reuse the same card but aggregate by day. traffic_hours keeps
// 90 days of hourly rows, so 90d is the widest honest window.
watch(trafficRange, () => {
  if (section.value === "overview") void refreshTraffic("navigate");
});
export const trafficDays = computed(() =>
  trafficRange.value === "90d"
    ? 90
    : trafficRange.value === "30d"
      ? 30
      : trafficRange.value === "7d"
        ? 7
        : 0,
);
// Local midnight, matching the backend's day buckets. Using epoch modulo
// 86400 here would put requests made before 08:00 in UTC+8 on the prior day.
function localMidnight(now: Date) {
  return new Date(now.getFullYear(), now.getMonth(), now.getDate()).getTime() / 1000;
}
export const trafficDayStart = ref(localMidnight(new Date()));
// Whole-network series for the overview trend card: web sites plus forwards.
export const trafficTrend = computed(() => {
  const days = trafficDays.value;
  if (!days) {
    const totals = Array.from({ length: 24 }, () => 0);
    for (const current of [
      ...Object.values(trafficHourIndex.value),
      ...Object.values(l4HourIndex.value),
    ])
      current.points.forEach((point, i) => {
        totals[i] = (totals[i] || 0) + point.upload + point.download;
      });
    const hourStart = Math.floor(Date.now() / 3600000) * 3600;
    return totals.map((bytes, i) => ({
      hour: hourStart - (23 - i) * 3600,
      bytes,
    }));
  }
  const totals = Array.from({ length: days }, () => 0);
  for (const summary of [
    ...Object.values(traffic.value),
    ...Object.values(l4Traffic.value),
  ])
    for (const point of summary.daily || []) {
      const index =
        days - 1 - Math.round((trafficDayStart.value - point.day) / 86400);
      if (index >= 0 && index < days)
        totals[index] += point.upload + point.download;
    }
  const points = totals.map((bytes, i) => ({
    hour: trafficDayStart.value - (days - 1 - i) * 86400,
    bytes,
  }));
  // A 90-day window on a young install is mostly empty slots; start the axis at
  // the first day with data so the trend stays readable instead of hugging the
  // baseline for most of the card.
  const first = points.findIndex((point) => point.bytes > 0);
  return first > 0 ? points.slice(first) : points;
});
// How much of the selected window actually contains data. The overview shows
// this so an identical 30d/90d total does not look like a broken range switch.
export const trafficTrendSpan = computed(() => ({
  window: trafficDays.value || 24,
  points: trafficTrend.value.filter((point) => point.bytes > 0).length,
}));
// Sites and forwards ranked by the volume inside the selected window. The
// kind field lets the range bar tag forwards so they read apart from domains.
export const trafficRanking = computed<TrafficRankRow[]>(() => {
  const rows: TrafficRankRow[] = [];
  for (const host of hosts.value) {
    const recent = traffic.value[host.id]?.recent;
    const bytes = recent ? recent.upload + recent.download : 0;
    if (bytes > 0)
      rows.push({
        key: `site-${host.id}`,
        kind: "site",
        label: host.domain,
        bytes,
        requests: recent ? recent.requests : 0,
      });
  }
  for (const rule of l4Rules.value) {
    const recent = l4Traffic.value[rule.id]?.recent;
    const bytes = recent ? recent.upload + recent.download : 0;
    if (bytes > 0)
      rows.push({
        key: `fwd-${rule.id}`,
        kind: "forward",
        label:
          rule.name || `${rule.protocol.toUpperCase()} ${rule.listen_port}`,
        bytes,
        requests: recent ? recent.requests : 0,
      });
  }
  rows.sort((a, b) => b.bytes - a.bytes);
  return rows.slice(0, 6);
});

// The URL identifies one source, range and time zone. A late response can
// populate its own sample without ever taking over the active page or range.
async function readSample(url: string, signal: AbortSignal) {
  try {
    const response = await fetch(url, { signal });
    if (!response.ok) throw Error(t("流量统计暂不可用"));
    const data = await response.json();
    if (!signal.aborted) samples.set(url, { data, updatedAt: Date.now(), error: "" });
  } catch (e) {
    if (signal.aborted) return;
    const previous = samples.get(url);
    samples.set(url, {
      data: previous?.data ?? emptyData,
      updatedAt: previous?.updatedAt ?? 0,
      error: e instanceof Error ? t(e.message) : t("统计读取失败"),
    });
  } finally {
    if (!signal.aborted) pending.delete(url);
  }
}

function requestSample(url: string, navigating: boolean) {
  const existing = pending.get(url);
  if (existing) return existing;
  // Reuse a just-loaded 30d overview sample on the corresponding list.
  // Match the server's 3s cache lifetime, without delaying explicit refreshes.
  const sample = samples.get(url);
  if (navigating && sample && !sample.error && Date.now() - sample.updatedAt < 3000) return;
  const request = readSample(url, controller.signal);
  pending.set(url, request);
  return request;
}

export function selectTrafficSection(next: string) {
  section.value = next;
  return refreshTraffic("navigate");
}

function invalidateTraffic(keepVisible = false) {
  controller.abort();
  controller = new AbortController();
  pending.clear();
  for (const url of samples.keys()) {
    if (!keepVisible || !visibleURLs.value.includes(url)) samples.delete(url);
  }
}

export async function refreshTraffic(mode: "poll" | "navigate" | "reload" | "reset" = "poll") {
  // Ordinary writes can keep the last visible sample while refreshing.
  // A statistics reset must discard every sample, even if the reload fails.
  if (mode === "reload" || mode === "reset") invalidateTraffic(mode === "reload");
  if (!authenticated.value) return;
  const now = new Date();
  const offset = -now.getTimezoneOffset() * 60;
  if (offset !== timezone.value) {
    invalidateTraffic();
    timezone.value = offset;
  }
  trafficDayStart.value = localMidnight(now);
  await Promise.all(visibleURLs.value.map(url => requestSample(url, mode === "navigate")));
}

export function resetTrafficState() {
  invalidateTraffic();
  section.value = "";
}
