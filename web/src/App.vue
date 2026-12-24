<script setup lang="ts">
import { apiFetch as fetch } from "./api";
import { useMotionPreferences } from "./composables/useMotion";

useMotionPreferences();

import { t, tr } from "./i18n";
import { computed, defineAsyncComponent, onBeforeUnmount, onMounted, ref, watch } from "vue";
import type { Component } from "vue";
import PageLoading from "./components/PageLoading.vue";
const PanelSettingsDrawer = defineAsyncComponent(() => import("./components/PanelSettingsDrawer.vue"));
import AnimeBackdrop from "./components/AnimeBackdrop.vue";
import ThemeEmblem from "./components/ThemeEmblem.vue";
import { animeThemes } from "./animeThemes";
const SiteFilesDrawer = defineAsyncComponent(() => import("./components/SiteFilesDrawer.vue"));
import LanguagePicker from "./components/LanguagePicker.vue";
const ListenerEditorModal = defineAsyncComponent(() => import("./components/ListenerEditorModal.vue"));
const BanModal = defineAsyncComponent(() => import("./components/BanModal.vue"));
const ManagedCertModal = defineAsyncComponent(() => import("./components/ManagedCertModal.vue"));
const SiteLogModal = defineAsyncComponent(() => import("./components/SiteLogModal.vue"));
const SecurityDefaultsDialog = defineAsyncComponent(() => import("./components/SecurityDefaultsDialog.vue"));
import DeleteConfirmDialog from "./components/DeleteConfirmDialog.vue";
import ConfigApplyBar from "./components/ConfigApplyBar.vue";
import EngineStatusPill from "./components/EngineStatusPill.vue";
const SiteDetailsDrawer = defineAsyncComponent(() => import("./components/SiteDetailsDrawer.vue"));
const SiteFormModal = defineAsyncComponent(() => import("./components/SiteFormModal.vue"));
const ProviderModal = defineAsyncComponent(() => import("./components/ProviderModal.vue"));
const L4Modal = defineAsyncComponent(() => import("./components/L4Modal.vue"));
const DDNSModal = defineAsyncComponent(() => import("./components/DDNSModal.vue"));
const CertUploadModal = defineAsyncComponent(() => import("./components/CertUploadModal.vue"));
import { copyText } from "./clipboard";
// 页面级组件按需加载：首屏只下载当前页面，其余页面在切换时才加载对应 chunk。
// delay 让极快的加载不闪占位图；timeout 防止慢网络下一直空白。
const asyncPage = (loader: () => Promise<{ default: Component }>) =>
  defineAsyncComponent({ loader, loadingComponent: PageLoading, delay: 50, timeout: 20000 });
const OverviewDashboard = asyncPage(() => import("./components/OverviewDashboard.vue"));
const ProxySitesPage = asyncPage(() => import("./components/ProxySitesPage.vue"));
const DnsProvidersPage = asyncPage(() => import("./components/DnsProvidersPage.vue"));
const CertificatesPage = asyncPage(() => import("./components/CertificatesPage.vue"));
const Layer4Page = asyncPage(() => import("./components/Layer4Page.vue"));
const Ddnspage = asyncPage(() => import("./components/Ddnspage.vue"));
const ConfigHistoryPage = asyncPage(() => import("./components/ConfigHistoryPage.vue"));
const IpBansPage = asyncPage(() => import("./components/IpBansPage.vue"));
const LogWorkspace = asyncPage(() => import("./components/LogWorkspace.vue"));
import TrafficSummary from "./components/TrafficSummary.vue";
import {
  Plus,
  Globe2,
  ShieldCheck,
  RefreshCw,
  History,
  LayoutDashboard,
  KeyRound,
  ScrollText,
  Ban,
  Cable,
  Eye,
  EyeOff,
  LogOut,
  Settings,
} from "@lucide/vue";

import { authenticated, csrfToken, authChecked, setupRequired, panelUsername, panelRole, readOnly, error, saving, applyRetryVisible, online, caddyInstalled, caddyRunning, engineModalOpen, refreshing, resolveDelete, listSearch, statusFilter, hosts, providers, l4Rules, ddnsRecords, certificates, certExpiring, ipBans, upstreamHealth, networkInterfaces, toastMessage, toastTone, showToast } from "./composables/useState";
import { loadSection, resetLoadedScopes } from "./composables/useRefresh";
import { retryApply } from "./composables/useApply";
import { refreshTraffic } from "./composables/useTraffic";
import {
  managedCertificates,
  openManagedCert,
  refreshManagedCertificates,
  refreshCertificateInventory,
  resetCertificatesState,
} from "./composables/useCertificates";
import {
  viewingLogSite,
  siteFilesHost,
  loadSiteLogs,
  closeSiteFiles,
  openCreate,
  show as siteFormOpen,
  webSearchOpen,
  resetHostsState,
  resetListeners,
} from "./composables/useHosts";
import {
  openBan,
  openL4,
  openDDNS,
  refreshDDNS,
  openProvider,
  loadL4Logs,
  viewingLogL4,
  resetNetworkState,
} from "./composables/useNetwork";
import { closeSiteDetails } from "./composables/useSiteWorkspace";
import { resetSecurityState } from "./composables/useSecurity";
import {
  autoRefresh,
  compactMode,
  simpleDisplay,
  documentHidden,
  landingPage,
  pauseHidden,
  refreshInterval,
  themeChoice,
  themeMedia,
  trafficCharts,
  applyPanelSettings,
  panelAccessPort,
  panelAccessURL,
} from "./composables/usePreferences";

// ---- theme & preferences (state lives in usePreferences) ----
function resetPanelPreferences() {
  themeChoice.value = "system";
  compactMode.value = false;
  simpleDisplay.value = false;
  refreshInterval.value = 5;
  autoRefresh.value = true;
  pauseHidden.value = true;
  trafficCharts.value = true;
  landingPage.value = "overview";
  panelSettingsError.value = "";
  panelSettingsMessage.value = t("浏览器偏好已恢复默认。");
}
const activeAnimeTheme = computed(() => animeThemes.find(item => item.id === themeChoice.value));

// ---- panel settings (account, port, sessions) ----
const appVersion = ref("");
const showPanelSettings = ref(false);
const panelListenPort = ref(Number(panelAccessPort) || 8181);
const panelSettingsError = ref("");
const panelSettingsMessage = ref("");
const panelSettingsDrawer = ref<InstanceType<typeof PanelSettingsDrawer> | null>(null);
const panelSettingsBusy = ref(false);
const panelSettingsLoading = ref(false);
const panelSessions = ref<number | null>(null);
const storedPanelPort = ref(8181);
const passwordForm = ref({ current: "", next: "", confirm: "" });
let settingsReadSequence = 0;

async function openPanelSettings() {
  showPanelSettings.value = true;
  panelSettingsError.value = "";
  panelSettingsMessage.value = "";
  panelSettingsLoading.value = true;
  const sequence = ++settingsReadSequence;
  try {
    const r = await fetch("/api/v1/panel/settings");
    const data = await r.json();
    if (sequence !== settingsReadSequence || !showPanelSettings.value) return;
    if (!r.ok) throw Error(t(data.error) || t("读取设置失败"));
    storedPanelPort.value = Number(data.listen_port);
    panelListenPort.value = storedPanelPort.value;
    panelUsername.value = data.username || panelUsername.value;
    panelSessions.value = Number.isInteger(data.active_sessions)
      ? data.active_sessions
      : null;
  } catch (e) {
    if (sequence === settingsReadSequence)
      panelSettingsError.value =
        e instanceof Error ? t(e.message) : t("读取设置失败");
  } finally {
    if (sequence === settingsReadSequence) panelSettingsLoading.value = false;
  }
}
function settingsShortcut(event: KeyboardEvent) {
  if (
    (event.ctrlKey || event.metaKey) &&
    event.key === "," &&
    authenticated.value
  ) {
    event.preventDefault();
    if (showPanelSettings.value) {
      if (!document.querySelector(".overlay")) panelSettingsDrawer.value?.requestClose();
    } else if (!document.querySelector(".overlay")) void openPanelSettings();
    return;
  }
  if (event.key === "Escape" && !document.querySelector(".overlay")) {
    const openHelp = document.querySelector<HTMLDetailsElement>("details.workspace-help[open]");
    if (openHelp) {
      event.preventDefault();
      openHelp.open = false;
      openHelp.querySelector<HTMLElement>("summary")?.focus();
    }
  }
}
async function copyPanelAddress() {
  panelSettingsError.value = "";
  if (await copyText(panelAccessURL)) {
    panelSettingsMessage.value = t("面板地址已复制。");
    showToast(t("面板地址已复制。"));
  } else {
    panelSettingsError.value = t("浏览器未允许复制，可手动选择上方地址。");
  }
}
async function revokeOtherSessions() {
  if (panelSettingsBusy.value) return;
  panelSettingsBusy.value = true;
  panelSettingsError.value = "";
  panelSettingsMessage.value = "";
  try {
    const r = await fetch("/api/v1/auth/sessions/revoke-others", {
      method: "POST",
      headers: { "X-CSRF-Token": csrfToken.value },
    });
    const data = await r.json();
    if (!r.ok) throw Error(t(data.error) || t("会话退出失败"));
    panelSessions.value = 1;
    panelSettingsMessage.value = tr`已退出 ${data.revoked} 个其他会话，当前登录保留。`;
  } catch (e) {
    panelSettingsError.value =
      e instanceof Error ? t(e.message) : t("会话退出失败");
  } finally {
    panelSettingsBusy.value = false;
  }
}
async function savePanelPort() {
  if (panelSettingsBusy.value || panelSettingsLoading.value) return;
  panelSettingsError.value = "";
  panelSettingsMessage.value = "";
  if (
    !Number.isInteger(panelListenPort.value) ||
    panelListenPort.value < 1024 ||
    panelListenPort.value > 65535
  ) {
    panelSettingsError.value = t("端口范围为 1024–65535");
    return;
  }
  panelSettingsBusy.value = true;
  try {
    const r = await fetch("/api/v1/panel/settings/port", {
      method: "PUT",
      headers: {
        "Content-Type": "application/json",
        "X-CSRF-Token": csrfToken.value,
      },
      body: JSON.stringify({ port: panelListenPort.value }),
    });
    const data = await r.json();
    if (!r.ok) throw Error(t(data.error) || t("端口保存失败"));
    if (data.unchanged) {
      panelSettingsMessage.value = t("端口未变化。");
      return;
    }
    const directHTTP =
      window.location.protocol === "http:" &&
      Number(panelAccessPort) === storedPanelPort.value;
    storedPanelPort.value = Number(data.new_port);
    panelSettingsMessage.value = directHTTP
      ? tr`服务即将重启，稍后跳转至新端口 ${data.new_port}。`
      : tr`服务即将重启，新端口为 ${data.new_port}。请同步调整反代上游后重新连接当前域名。`;
    if (directHTTP)
      setTimeout(() => {
        const address = new URL(window.location.href);
        address.port = String(data.new_port);
        window.location.assign(address.href);
      }, 4500);
  } catch (e) {
    panelSettingsError.value =
      e instanceof Error ? t(e.message) : t("保存失败");
  } finally {
    panelSettingsBusy.value = false;
  }
}
async function changeAdminPassword() {
  if (panelSettingsBusy.value) return;
  panelSettingsError.value = "";
  panelSettingsMessage.value = "";
  if (passwordForm.value.next !== passwordForm.value.confirm) {
    panelSettingsError.value = t("两次输入的新密码不一致");
    return;
  }
  panelSettingsBusy.value = true;
  try {
    const r = await fetch("/api/v1/auth/password", {
      method: "POST",
      headers: {
        "Content-Type": "application/json",
        "X-CSRF-Token": csrfToken.value,
      },
      body: JSON.stringify({
        current_password: passwordForm.value.current,
        new_password: passwordForm.value.next,
        confirm_password: passwordForm.value.confirm,
      }),
    });
    const data = await r.json();
    if (!r.ok) throw Error(t(data.error) || t("密码修改失败"));
    passwordForm.value = { current: "", next: "", confirm: "" };
    panelSessions.value = 1;
    panelSettingsMessage.value = t("管理员密码已更新，其他登录会话已退出。");
  } catch (e) {
    panelSettingsError.value =
      e instanceof Error ? t(e.message) : t("密码修改失败");
  } finally {
    panelSettingsBusy.value = false;
  }
}
async function changeUsername(username: string, password: string) {
  if (panelSettingsBusy.value) return;
  panelSettingsBusy.value = true;
  panelSettingsError.value = "";
  panelSettingsMessage.value = "";
  try {
    const r = await fetch("/api/v1/auth/username", {
      method: "POST",
      headers: {
        "Content-Type": "application/json",
        "X-CSRF-Token": csrfToken.value,
      },
      body: JSON.stringify({ username, password }),
    });
    const body = await r.json();
    if (!r.ok) throw Error(t(body.error) || t("账号修改失败"));
    panelUsername.value = body.username;
    panelSessions.value = 1;
    authForm.value.username = body.username;
    panelSettingsMessage.value = t("账号已修改，其他登录会话已退出。");
  } catch (e) {
    panelSettingsError.value =
      e instanceof Error ? t(e.message) : t("账号修改失败");
  } finally {
    panelSettingsBusy.value = false;
  }
}

// ---- auth UI (login / setup / logout) ----
const authForm = ref({ username: "", password: "", confirm: "" });
const authNotice = ref(sessionStorage.getItem("viya-restored-message") || "");
sessionStorage.removeItem("viya-restored-message");
const authBusy = ref(false);
const authError = ref("");
const showAuthPassword = ref(false);
const showSetupConfirm = ref(false);
const capsLockOn = ref(false);
function checkCapsLock(event: KeyboardEvent) {
  capsLockOn.value = !!event.getModifierState?.("CapsLock");
}

async function initializeAuth() {
  try {
    // Start /auth/me at the same time as /auth/status: in the normal case the
    // session cookie is valid and we save one RTT before loading page data.
    // When setup is required the 401 response is simply never consumed.
    const meResponse = fetch("/api/v1/auth/me").catch(() => null);
    const r = await fetch("/api/v1/auth/status");
    const status = await r.json();
    setupRequired.value = status.setup_required;
    if (!setupRequired.value) await refreshSession(meResponse);
    if (!authenticated.value) {
      document.title = setupRequired.value
        ? `${t("初始化")} · Viya`
        : `${t("登录")} · Viya`;
    }
  } catch {
    authError.value = t("无法连接管理服务");
  } finally {
    authChecked.value = true;
  }
}
async function refreshSession(meResponse?: Promise<Response | null>) {
  const r = await (meResponse ?? fetch("/api/v1/auth/me").catch(() => null));
  if (!r || !r.ok) {
    authenticated.value = false;
    return;
  }
  const data = await r.json();
  panelUsername.value = data.username || authForm.value.username;
  panelRole.value = data.role === "viewer" ? "viewer" : "admin";
  csrfToken.value = data.csrf_token;
  authenticated.value = true;
  // The saved panel port is only a sidebar label; it must not hold up page data.
  void fetch("/api/v1/panel/settings")
    .then((settings) => (settings.ok ? settings.json() : Promise.resolve(null)))
    .then((data: { listen_port?: number } | null) => {
      panelListenPort.value = Number(data?.listen_port) || 8181;
    })
    .catch(() => {});
  // Fetch the build version once for the sidebar footer (skip remote GitHub lookup).
  fetch("/api/v1/version?local=1")
    .then((r) => (r.ok ? r.json() : Promise.resolve({})))
    .then((d: Record<string, unknown>) => {
      if (d && typeof d.current === "string") appVersion.value = d.current;
    })
    .catch(() => {});
  // syncActiveSection already starts loadSection for the active page; the
  // previous second call was swallowed by the de-duplication guard.
  syncActiveSection();
  if (sessionStorage.getItem("viya-reopen-settings") === "1") {
    sessionStorage.removeItem("viya-reopen-settings");
    void openPanelSettings();
  }
}
async function authenticate() {
  authBusy.value = true;
  authError.value = "";
  try {
    if (
      setupRequired.value &&
      authForm.value.password !== authForm.value.confirm
    )
      throw Error(t("两次输入的密码不一致"));
    const endpoint = setupRequired.value ? "setup" : "login";
    const r = await fetch(`/api/v1/auth/${endpoint}`, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({
        username: authForm.value.username,
        password: authForm.value.password,
      }),
    });
    const data = await r.json();
    if (!r.ok) throw Error(t(data.error) || t("认证失败"));
    setupRequired.value = false;
    await refreshSession();
  } catch (e) {
    authError.value = e instanceof Error ? t(e.message) : t("认证失败");
  } finally {
    authBusy.value = false;
  }
}
function clearSessionState() {
  authenticated.value = false;
  csrfToken.value = "";
  panelUsername.value = "";
  panelRole.value = "admin";
  appVersion.value = "";
  showPanelSettings.value = false;
  resolveDelete(false);
  closeSiteDetails();
  resetHostsState();
  resetListeners();
  resetNetworkState();
  resetCertificatesState();
  resetSecurityState();
  authForm.value.password = "";
  authForm.value.confirm = "";
  hosts.value = [];
  providers.value = [];
  l4Rules.value = [];
  ddnsRecords.value = [];
  certificates.value = [];
  certExpiring.value = [];
  ipBans.value = [];
  upstreamHealth.value = {};
  networkInterfaces.value = [];
  managedCertificates.value = [];
  online.value = false;
  caddyInstalled.value = true;
  caddyRunning.value = false;
  engineModalOpen.value = false;
  error.value = "";
  resetLoadedScopes();
  document.title = setupRequired.value
    ? `${t("初始化")} · Viya`
    : `${t("登录")} · Viya`;
}
const loggingOut = ref(false);
async function logout() {
  if (loggingOut.value) return;
  loggingOut.value = true;
  try {
    const r = await fetch("/api/v1/auth/logout", {
      method: "POST",
      headers: { "X-CSRF-Token": csrfToken.value },
    });
    await r.text().catch(() => {});
  } catch {
    // Even if the server is unreachable, clear the local session.
  } finally {
    loggingOut.value = false;
    clearSessionState();
  }
}
function onSessionExpired() {
  clearSessionState();
}

// ---- navigation ----
const activeSection = ref("overview");
// KeepAlive keeps each page's local state and avoids re-fetching on every tab
// switch (config backups, file shares, log rows, host metrics used to reload).
const workspacePages: Record<string, Component> = {
  overview: OverviewDashboard,
  "proxy-sites": ProxySitesPage,
  "dns-providers": DnsProvidersPage,
  certificates: CertificatesPage,
  layer4: Layer4Page,
  ddns: Ddnspage,
  "config-history": ConfigHistoryPage,
  "access-logs": LogWorkspace,
  "ip-bans": IpBansPage,
};
const workspaceComponent = computed<Component>(
  () => workspacePages[activeSection.value] ?? OverviewDashboard,
);
const workspaceProps = computed(() =>
  activeSection.value === "access-logs"
    ? {
        csrf: csrfToken.value,
        autoRefresh:
          autoRefresh.value && (!pauseHidden.value || !documentHidden.value),
      }
    : {},
);
const navigationGroups = [
  t("概览"),
  t("网络服务"),
  t("安全与证书"),
  t("运行维护"),
];
const navigationItems = [
  {
    id: "overview",
    group: t("概览"),
    label: t("运行概览"),
    description: t("查看引擎状态和各项服务的配置情况。"),
    icon: LayoutDashboard,
  },
  {
    id: "proxy-sites",
    group: t("网络服务"),
    label: t("Web 服务"),
    description: t("管理反向代理、静态站点与 URL 重定向，支持证书与访问控制。"),
    icon: Globe2,
    action: t("添加站点"),
    run: () => openCreate(),
  },
  {
    id: "layer4",
    group: t("网络服务"),
    label: t("端口转发"),
    description: t("管理独立监听的 TCP / UDP 转发规则。"),
    icon: Cable,
    action: t("添加转发"),
    run: () => openL4(),
  },
  {
    id: "ddns",
    group: t("网络服务"),
    label: t("动态 DNS"),
    description: t("定时检查公网地址并更新 DNS 记录。"),
    icon: RefreshCw,
    action: t("添加 DDNS"),
    run: () => openDDNS(),
  },
  {
    id: "certificates",
    group: t("安全与证书"),
    label: t("SSL 证书"),
    description: t("申请证书、查看签发状态和管理自定义证书。"),
    icon: ShieldCheck,
    action: t("申请证书"),
    run: openManagedCert,
  },
  {
    id: "dns-providers",
    group: t("安全与证书"),
    label: t("DNS 凭据"),
    description: t("管理 Cloudflare、阿里云、腾讯云、GoDaddy 等 DNS 服务商凭据，供证书申请与 DDNS 共用。"),
    icon: KeyRound,
    action: t("添加 DNS 凭据"),
    run: openProvider,
  },
  {
    id: "ip-bans",
    group: t("安全与证书"),
    label: t("IP 封禁"),
    description: t("新增、编辑或解除站点 IP / 网段封禁规则。"),
    icon: Ban,
    action: t("添加封禁"),
    run: () => openBan(),
  },
  {
    id: "access-logs",
    group: t("运行维护"),
    label: t("日志"),
    description: t("访问记录、程序日志、登录审计与轮转配置。"),
    icon: ScrollText,
  },
  {
    id: "config-history",
    group: t("运行维护"),
    label: t("备份与恢复"),
    description: t("导出导入业务配置，使用自动恢复点回退。"),
    icon: History,
  },
];
const visibleNavigationItems = computed(() => navigationItems);
const groupedNavigation = computed(() =>
  navigationGroups.map((group) => ({
    group,
    items: visibleNavigationItems.value.filter((item) => item.group === group),
  })),
);
const currentPage = computed(
  () =>
    visibleNavigationItems.value.find(
      (item) => item.id === activeSection.value,
    ) || visibleNavigationItems.value[0]!,
);

// ---- page instructions ----
const pageInstructions: Record<string, string[]> = {
  overview: [
    t("内网可先直接创建 HTTP 站点；需申请公网 HTTPS 或泛域名证书时，再先添加 DNS 凭据。"),
    t("点击功能卡片进入管理；配置失败时可从最近配置状态查看原因。"),
  ],
  "proxy-sites": [
    t("先选择 HTTP / HTTPS 监听，再添加域名；已有主域名可直接添加子域名；访问路径留空表示匹配整个域名。"),
    t("静态站点支持上传文件并立即生效（无需重启），也可开启 SPA 单页应用回退。"),
    t("点击日志图标查看访问记录；克隆可复用配置；删除前会再次确认。"),
  ],
  layer4: [
    t("填写当前主机监听地址、端口和上游 host:port；选择 TCP、UDP 或两者。"),
    t("监听端口需可用并放行防火墙，不能占用面板或 Web 服务端口。"),
  ],
  ddns: [
    t("先选择 DNS 凭据和 Zone，再选择记录类型与地址来源。"),
    t("多个 IPv6 时优先选稳定公网地址；临时地址可能定期变化。"),
    t("自动更新复选框控制服务器定时任务；关闭后仍可手动更新。"),
  ],
  certificates: [
    t("公网证书推荐 DNS-01；可申请 *.example.com 泛域名证书。"),
    t("HTTP-01 需要公网 80 端口可达；内部 CA 证书需客户端自行信任。"),
    t("已有 PEM 证书使用下方上传入口；站点需选择匹配的 TLS 配置。"),
  ],
  "dns-providers": [
    t("支持 Cloudflare、腾讯云 DNSPod、阿里云 DNS、GoDaddy、Namecheap、DigitalOcean、Vultr 等厂商。"),
    t("保存的 API 凭据供证书 DNS-01 验证和 DDNS 共用；列表不显示密钥。"),
    t("替换凭据会影响引用该凭据的证书与 DDNS 任务。"),
  ],
  "ip-bans": [
    t("可按站点永久封禁单个 IP 或 CIDR 网段，随时手动解除。"),
    t("手动与自动封禁分别标记；解除封禁需要确认。"),
  ],
  "access-logs": [
    t("查看代理请求的时间、域名、路径和响应状态；查询参数与凭据已隐藏。"),
    t("「登录审计」记录所有账号及异常登录尝试的成败、来源 IP 与客户端，便于事后追溯。"),
    t("自动刷新可在右上角「面板设置 → 自动刷新」中调整或暂停；手动刷新始终可用。"),
  ],
  "config-history": [
    t("导出配置文件会加密保存业务配置与浏览器偏好，不包含面板账号和密码。"),
    t("自动恢复点每天保留一份可用配置，最多 5 份，可用来回退业务配置。"),
  ],
};

function focusMain() {
  document.getElementById("main-content")?.focus();
}
function syncActiveSection() {
  listSearch.value = "";
  webSearchOpen.value = false;
  statusFilter.value = "all";
  let section = window.location.hash.slice(1);
  if (section === "dns-ddns") section = "dns-providers";
  activeSection.value = visibleNavigationItems.value.some((item) => item.id === section)
    ? section
    : visibleNavigationItems.value.some((item) => item.id === landingPage.value)
      ? landingPage.value
      : "overview";
  if (section !== activeSection.value)
    history.replaceState(null, "", `#${activeSection.value}`);
  document.title = `${currentPage.value.label} · Viya`;
  window.scrollTo({ top: 0, behavior: "instant" });
  // Visiting a page for the first time loads only the data groups it renders.
  if (authenticated.value) void loadSection(activeSection.value);
}

// ---- re-apply after a partial save ----
// (retryApply lives in useApply and is imported above)

// ---- timers + auto refresh ----
let trafficTimer: ReturnType<typeof setInterval> | undefined;
let certificateProgressTimer: ReturnType<typeof setInterval> | undefined;
function canAutoRefresh() {
  return (
    authenticated.value &&
    autoRefresh.value &&
    (!pauseHidden.value || !document.hidden)
  );
}
function restartTrafficTimer() {
  if (trafficTimer) clearInterval(trafficTimer);
  trafficTimer = setInterval(() => {
    if (!canAutoRefresh()) return;
    // The traffic store selects the visible page's sources, if any.
    void refreshTraffic();
    if (viewingLogSite.value) void loadSiteLogs(viewingLogSite.value, true);
    if (viewingLogL4.value) void loadL4Logs(viewingLogL4.value, true);
  }, refreshInterval.value * 1000);
}
function synchronizeAutoRefresh() {
  documentHidden.value = document.hidden;
  if (!canAutoRefresh()) return;
  void refreshTraffic();
  if (activeSection.value === "ddns") void refreshDDNS();
  if (activeSection.value === "certificates") void refreshManagedCertificates();
}
watch(
  [
    themeChoice,
    refreshInterval,
    compactMode,
    simpleDisplay,
    autoRefresh,
    pauseHidden,
    trafficCharts,
    landingPage,
  ],
  () => {
    applyPanelSettings();
    if (trafficTimer) restartTrafficTimer();
    synchronizeAutoRefresh();
  },
);
watch(showPanelSettings, (open) => {
  if (!open) {
    ++settingsReadSequence;
    panelSettingsLoading.value = false;
    passwordForm.value = { current: "", next: "", confirm: "" };
  }
});

const compactViewportMedia = window.matchMedia("(max-width: 760px)");
const compactViewport = ref(compactViewportMedia.matches || window.innerWidth <= 760);
function syncCompactViewport() {
  compactViewport.value = compactViewportMedia.matches || window.innerWidth <= 760;
}

onMounted(() => {
  if (!visibleNavigationItems.value.some((item) => item.id === landingPage.value))
    landingPage.value = "overview";
  applyPanelSettings();
  syncActiveSection();
  syncCompactViewport();
  window.addEventListener("hashchange", syncActiveSection);
  window.addEventListener("keydown", settingsShortcut);
  window.addEventListener("resize", syncCompactViewport);
  window.addEventListener("viya:session-expired", onSessionExpired);
  document.addEventListener("visibilitychange", synchronizeAutoRefresh);
  themeMedia.addEventListener("change", applyPanelSettings);
  compactViewportMedia.addEventListener("change", syncCompactViewport);
  initializeAuth();
  restartTrafficTimer();
  // Only genuinely live work uses the 2s tick: DDNS refreshes every 6s, the
  // certificate inventory every 30s, and managed certificates only while an
  // issuance is pending. Previously all three ran every 2 seconds.
  let progressTick = 0;
  certificateProgressTimer = setInterval(() => {
    if (!canAutoRefresh()) return;
    progressTick += 1;
    if (activeSection.value === "ddns" && progressTick % 3 === 1)
      void refreshDDNS();
    if (activeSection.value === "certificates") {
      const pending = managedCertificates.value.some(
        (cert) => !["issued", "expired"].includes(cert.status),
      );
      if (pending || progressTick % 15 === 1) void refreshCertificateInventory();
      if (pending) refreshManagedCertificates();
    }
  }, 2000);
});
onBeforeUnmount(() => {
  window.removeEventListener("hashchange", syncActiveSection);
  window.removeEventListener("keydown", settingsShortcut);
  window.removeEventListener("resize", syncCompactViewport);
  window.removeEventListener("viya:session-expired", onSessionExpired);
  document.removeEventListener("visibilitychange", synchronizeAutoRefresh);
  themeMedia.removeEventListener("change", applyPanelSettings);
  compactViewportMedia.removeEventListener("change", syncCompactViewport);
  if (trafficTimer) clearInterval(trafficTimer);
  if (certificateProgressTimer) clearInterval(certificateProgressTimer);
  resolveDelete(false);
});
</script>


<template>
  <AnimeBackdrop />
  <div v-if="authChecked && !authenticated" class="auth-screen">
    <form class="modal auth-modal" @submit.prevent="authenticate()">
      <img
        class="brand-logo auth-logo"
        src="/viya-fox-icon.png"
        alt="Viya"
      /><span class="eyebrow">{{ t("Viya 管理面板") }}</span>
      <div class="auth-title-row">
        <h1>{{ setupRequired ? t("创建管理员") : t("登录 Viya") }}</h1>
        <LanguagePicker />
      </div>
      <p class="auth-hint">
        {{
          setupRequired
            ? t("首次使用请创建初始管理员账号，密码至少 8 位。")
            : t("登录以查看或管理代理服务与 Caddy 配置。")
        }}
      </p>
      <label
        >{{ t("用户名")
        }}<input
          v-model="authForm.username"
          autocomplete="username"
          minlength="3"
          maxlength="64"
          required
      /></label>
      <div class="auth-field">
        <label for="auth-password">{{ t("密码") }}</label>
        <div class="credential-input-wrap">
          <input
            id="auth-password"
            v-model="authForm.password"
            :autocomplete="setupRequired ? 'new-password' : 'current-password'"
            :type="showAuthPassword ? 'text' : 'password'"
            minlength="8"
            required
            @keydown="checkCapsLock"
            @keyup="checkCapsLock"
            @blur="capsLockOn = false"
          />
          <button
            type="button"
            class="icon-btn credential-toggle"
            :aria-label="showAuthPassword ? t('隐藏密码') : t('显示密码')"
            :title="showAuthPassword ? t('隐藏密码') : t('显示密码')"
            @click="showAuthPassword = !showAuthPassword"
          >
            <EyeOff v-if="showAuthPassword" :size="15" />
            <Eye v-else :size="15" />
          </button>
        </div>
      </div>
      <div v-if="setupRequired" class="auth-field">
        <label for="auth-confirm">{{ t("确认密码") }}</label>
        <div class="credential-input-wrap">
          <input
            id="auth-confirm"
            v-model="authForm.confirm"
            :type="showSetupConfirm ? 'text' : 'password'"
            autocomplete="new-password"
            minlength="8"
            required
            @keydown="checkCapsLock"
            @keyup="checkCapsLock"
            @blur="capsLockOn = false"
          />
          <button
            type="button"
            class="icon-btn credential-toggle"
            :aria-label="showSetupConfirm ? t('隐藏密码') : t('显示密码')"
            :title="showSetupConfirm ? t('隐藏密码') : t('显示密码')"
            @click="showSetupConfirm = !showSetupConfirm"
          >
            <EyeOff v-if="showSetupConfirm" :size="15" />
            <Eye v-else :size="15" />
          </button>
        </div>
      </div>
      <p v-if="capsLockOn" class="auth-hint">{{ t("已开启大写锁定 (Caps Lock)") }}</p>
      <p v-if="setupRequired && authForm.confirm && authForm.password !== authForm.confirm" class="error">{{ t("两次输入的密码不一致") }}</p>
      <p v-if="authNotice" class="auth-notice" role="status">
        {{ authNotice }}
      </p>
      <p v-if="authError" class="error">{{ authError }}</p>
      <button
        class="primary auth-submit"
        :disabled="authBusy || (setupRequired && !!authForm.confirm && authForm.password !== authForm.confirm)"
      >
        {{
          authBusy
            ? t("请稍候…")
            : setupRequired
              ? t("创建并登录")
              : t("登录")
        }}
      </button>
    </form>
  </div>
  <div v-else-if="authenticated" class="shell">
    <a class="skip-link" href="#main-content" @click.prevent="focusMain">{{
      t("跳到主要内容")
    }}</a>
    <aside class="sidebar">
      <div class="brand">
        <img
          class="brand-logo"
          src="/viya-fox-icon.png"
          alt=""
          aria-hidden="true"
        />
        <div>
          <strong>Viya</strong><small>{{ t("反向代理控制台") }}</small>
          <span v-if="activeAnimeTheme" class="brand-theme"><ThemeEmblem/>{{t(activeAnimeTheme.label)}}</span>
        </div>
      </div>
      <ThemeEmblem v-if="activeAnimeTheme" class="sidebar-ornament"/>
      <nav class="nav-menu" :aria-label="t('主导航')">
        <div v-for="group in groupedNavigation" :key="group.group" class="nav-group">
          <div class="nav-label">{{ group.group }}</div>
          <a
            v-for="item in group.items"
            :key="item.id"
            :href="'#' + item.id"
            class="nav"
            :class="{ active: activeSection === item.id }"
            :aria-current="activeSection === item.id ? 'page' : undefined"
            ><component :is="item.icon" :size="18" /><span>{{
              item.label
            }}</span
            ><ThemeEmblem v-if="activeAnimeTheme && activeSection===item.id" class="nav-theme-emblem"/></a
          >
        </div>
      </nav>
      <div class="side-bottom">
        <div class="panel-settings-wrap">
          <button
            class="floating-settings settings-launcher"
            :aria-expanded="showPanelSettings"
            aria-haspopup="dialog"
            aria-controls="panel-settings-dialog"
            :aria-label="t('面板设置')"
            :title="t('面板设置（Ctrl / ⌘ + ,）')"
            @click="openPanelSettings"
          >
            <Settings :size="19" /><span>{{ t("面板设置") }}</span>
          </button>
        </div>
        <button
          class="icon-btn"
          :disabled="loggingOut"
          :title="t('退出登录')"
          :aria-label="t('退出登录')"
          @click="logout"
        >
          <LogOut :size="16" />
        </button>
        <span v-if="appVersion" class="sidebar-version">{{ appVersion }}</span>
      </div>
    </aside>
    <PanelSettingsDrawer
      v-if="showPanelSettings"
      ref="panelSettingsDrawer"
      id="panel-settings-dialog"
      v-model:theme="themeChoice"
      v-model:compact="compactMode"
      v-model:simple-display="simpleDisplay"
      v-model:interval="refreshInterval"
      v-model:auto-refresh="autoRefresh"
      v-model:pause-hidden="pauseHidden"
      v-model:charts="trafficCharts"
      v-model:landing="landingPage"
      v-model:port="panelListenPort"
      v-model:password="passwordForm"
      :saved-port="storedPanelPort"
      :busy="panelSettingsBusy"
      :loading="panelSettingsLoading"
      :error="panelSettingsError"
      :message="panelSettingsMessage"
      :access-address="panelAccessURL"
      :access-port="panelAccessPort"
      :username="panelUsername"
      :sessions="panelSessions"
      :csrf="csrfToken"
      :role="panelRole"
      :pages="
        visibleNavigationItems.map((item) => ({ id: item.id, label: item.label }))
      "
      @close="showPanelSettings = false"
      @save-port="savePanelPort"
      @change-password="changeAdminPassword"
      @change-username="changeUsername"
      @revoke-sessions="revokeOtherSessions"
      @copy-address="copyPanelAddress"
      @reset-preferences="resetPanelPreferences"
    />
    <SiteFilesDrawer
      v-if="siteFilesHost"
      :host="siteFilesHost"
      :csrf="csrfToken"
      @close="closeSiteFiles"
    />
    <main id="main-content" tabindex="-1" :aria-busy="refreshing" :class="{ 'overview-workspace': activeSection === 'overview', 'compact-viewport': compactViewport }">
      <div class="workspace-bar">
        <span
          >{{ t("Viya 控制台 /") }}
          <template v-if="currentPage.group && currentPage.group !== currentPage.label">{{ currentPage.group }} / </template>{{ currentPage.label }}</span
        >
        <div class="workspace-bar-actions">
          <EngineStatusPill />
          <a
            class="github-link"
            href="https://github.com/ringer520/viya-proxy"
            target="_blank"
            rel="noopener noreferrer"
            :title="t('在 GitHub 上查看 Viya 项目')"
            :aria-label="t('GitHub 仓库')"
          >
            <svg
              viewBox="0 0 24 24"
              width="16"
              height="16"
              fill="currentColor"
              aria-hidden="true"
            >
              <path
                d="M12 0C5.37 0 0 5.37 0 12c0 5.3 3.438 9.8 8.205 11.385.6.113.82-.258.82-.577 0-.285-.01-1.04-.015-2.04-3.338.724-4.042-1.61-4.042-1.61-.546-1.385-1.335-1.755-1.335-1.755-1.087-.744.084-.729.084-.729 1.205.084 1.838 1.236 1.838 1.236 1.07 1.835 2.809 1.305 3.495.998.108-.776.417-1.305.76-1.605-2.665-.3-5.466-1.332-5.466-5.93 0-1.31.465-2.38 1.235-3.22-.135-.303-.54-1.523.105-3.176 0 0 1.005-.322 3.3 1.23.96-.267 1.98-.399 3-.405 1.02.006 2.04.138 3 .405 2.28-1.552 3.285-1.23 3.285-1.23.645 1.653.24 2.873.12 3.176.765.84 1.23 1.91 1.23 3.22 0 4.61-2.805 5.625-5.475 5.92.42.36.81 1.096.81 2.22 0 1.606-.015 2.896-.015 3.286 0 .315.21.69.825.57C20.565 21.795 24 17.295 24 12c0-6.63-5.37-12-12-12z"
              />
            </svg>
          </a>
        </div>
      </div>
      <header class="page-header">
        <div class="page-header-title">
          <span class="eyebrow">{{ currentPage.group }}</span>
          <h1>{{ currentPage.label }}</h1>
          <p>{{ currentPage.description }}</p>
        </div>
        <div class="page-header-tools">
        <details :key="activeSection" class="workspace-help">
          <summary :aria-label="t('如何使用')" :title="t('如何使用')">
            ?
          </summary>
          <div>
            <strong>{{ currentPage.label }}</strong>
            <ol>
              <li v-for="step in pageInstructions[activeSection]" :key="step">
                {{ step }}
              </li>
            </ol>
          </div>
        </details>
        </div>
      </header>
      <div class="workspace-toolbar">
        <button
          v-if="currentPage.action"
          class="primary toolbar-add"
          type="button"
          :disabled="readOnly"
          @click="currentPage.run?.()"
        >
          <Plus :size="17" />{{ currentPage.action }}
        </button>
        <div class="page-actions">
          <TrafficSummary v-if="activeSection==='proxy-sites'||activeSection==='layer4'" :kind="activeSection==='layer4'?'forward':'web'"/>
        </div>
      </div>
      <p v-if="authNotice" class="probe-ok">
        {{ authNotice }}
        <button class="icon-btn" @click="authNotice = ''">×</button>
      </p>

      <ConfigApplyBar />
      <p v-if="readOnly" class="readonly-banner" role="status">
        {{ t("当前账号为只读，可以查看全部配置，但不能保存任何修改。") }}
      </p>
      <div v-if="error && !siteFormOpen" class="error global-error" role="alert">
        <span>{{ error }}</span
        ><button
          v-if="applyRetryVisible"
          class="secondary"
          type="button"
          :disabled="saving"
          @click="retryApply"
        >
          {{ saving ? t("正在应用…") : t("重新应用到 Caddy") }}
        </button>
      </div>
      <div class="workspace-view">
        <KeepAlive>
          <component :is="workspaceComponent" :key="activeSection" v-bind="workspaceProps" />
        </KeepAlive>
      </div>

      <footer>Viya <span>·</span> {{ t("本地部署的 Caddy 管理工具") }}</footer>
    </main>
    <ListenerEditorModal />
    <!-- Form overlays close only through their explicit close, cancel, or save controls. Keep this behavior for future edit/create forms. -->
    <ManagedCertModal />
    <SiteLogModal :auto-refresh="autoRefresh" :refresh-interval="refreshInterval" />
    <BanModal />
    <SecurityDefaultsDialog />
    <DeleteConfirmDialog />
    <SiteFormModal v-if="siteFormOpen" />
    <SiteDetailsDrawer />
    <ProviderModal />
    <L4Modal />
    <DDNSModal />
    <CertUploadModal />
  </div>
  <Transition name="toast">
    <div v-if="toastMessage" class="viya-toast" :class="toastTone" role="status" aria-live="polite">
      {{ toastMessage }}
    </div>
  </Transition>
</template>
