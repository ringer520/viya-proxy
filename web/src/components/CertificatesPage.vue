<script setup lang="ts">
import { onActivated, onMounted, ref } from "vue";
import ResourceUsage from "./ResourceUsage.vue";
import { Copy, Download, Pencil, Plus, RefreshCw, ShieldCheck, Trash2 } from "@lucide/vue";
import { apiFetch } from "../api";
import { copyText } from "../clipboard";
import { t } from "../i18n";
import { deleteBusy, hasListFilter, readOnly, showToast } from "../composables/useState";
import { registerRefreshTask } from "../composables/useRefresh";

import { automaticCertificates, certError, certForm, openManagedCert, removeAutomaticCert, removeCert, removeManagedCert, showCert, visibleCerts, visibleManagedCerts } from "../composables/useCertificates";

interface InternalCAInfo {
  available: boolean;
  subject?: string;
  not_after?: string;
  sha256_fingerprint?: string;
  internal_domains: string[];
}
const internalCA = ref<InternalCAInfo | null>(null);
const caLoading = ref(false);
const linuxTrustCmd = "sudo cp viya-local-root-ca.crt /usr/local/share/ca-certificates/ && sudo update-ca-certificates";
async function loadInternalCA() {
  if (caLoading.value) return;
  caLoading.value = true;
  try {
    const r = await apiFetch("/api/v1/certificates/internal-ca");
    if (r.ok) {
      internalCA.value = (await r.json()) as InternalCAInfo;
      return true;
    }
    return false;
  } catch {
    return false;
  } finally {
    caLoading.value = false;
  }
}
async function copyFingerprint() {
  if (!internalCA.value?.sha256_fingerprint) return;
  await copyText(internalCA.value.sha256_fingerprint);
  showToast(t("已复制指纹"));
}
async function copyLinuxCmd() {
  await copyText(linuxTrustCmd);
  showToast(t("已复制命令"));
}
registerRefreshTask("internal-ca", loadInternalCA, "certs");
onMounted(() => void loadInternalCA());
onActivated(() => void loadInternalCA());
</script>

<template>
      <section

        class="panel managed-cert-panel"
      >
        <div class="panel-head">
          <div>
            <h2>{{ t("申请与自动续期") }}</h2>
            <p>
              {{
                t("申请记录独立管理；相同域名的站点选择“自动 HTTPS”即可使用。")
              }}
            </p>
          </div>
        </div>
        <div v-if="visibleManagedCerts.length" class="host-list">
          <div
            v-for="cert in visibleManagedCerts"
            :key="cert.id"
            class="host-row cert-host-row"
          >
            <div class="host-icon"><ShieldCheck :size="18" /></div>
            <div class="host-main">
              <strong>{{ cert.name }} · {{ cert.domain }}</strong
              ><span
                >{{
                  cert.method === "internal"
                    ? t("内部 CA")
                    : cert.method.toUpperCase()
                }}
                · {{ cert.issuer || t("等待验证和签发") }} ·
                {{
                  cert.not_after
                    ? t("到期 ") + new Date(cert.not_after).toLocaleString()
                    : t("签发完成后显示有效期")
                }}</span
              >
              <div
                v-if="cert.status !== 'issued' && cert.status !== 'expired'"
                class="cert-progress"
              >
                <div class="cert-progress-heading">
                  <span>{{
                    cert.progress_message || t("等待 Caddy 状态")
                  }}</span
                  ><strong>{{ cert.progress || 0 }}%</strong>
                </div>
                <div
                  class="cert-progress-track"
                  role="progressbar"
                  :aria-valuenow="cert.progress || 0"
                  aria-valuemin="0"
                  aria-valuemax="100"
                >
                  <i
                    :class="{ retrying: cert.status === 'retrying' }"
                    :style="{ width: Math.max(4, cert.progress || 0) + '%' }"
                  />
                </div>
                <small v-if="cert.last_error">{{ cert.last_error }}</small>
              </div>
              <ResourceUsage kind="certificate" :domain="cert.domain"/>
            </div>
            <span
              class="badge"
              :class="{ disabled: cert.status !== 'issued' }"
              >{{
                cert.status === "issued"
                  ? t("已签发 · 自动续期")
                  : cert.status === "expired"
                    ? t("已到期")
                    : cert.status === "validating"
                      ? t("域名验证中")
                      : cert.status === "obtaining"
                        ? t("正在申请")
                        : cert.status === "retrying"
                          ? t("自动重试中")
                          : cert.status === "config-error"
                            ? t("待重新应用")
                            : t("准备签发")
              }}</span
            ><button
              class="icon-btn"
              :disabled="readOnly"
              :title="t('编辑证书')"
              :aria-label="t('编辑证书')"
              @click="openManagedCert(cert)"
            >
              <Pencil :size="16" /></button
            ><button
              class="icon-btn"
              :disabled="readOnly"
              :title="t('克隆证书')"
              :aria-label="t('克隆证书')"
              @click="openManagedCert(cert, true)"
            >
              <Copy :size="16" /></button
            ><button
              class="icon-btn danger"
              :disabled="readOnly"
              :title="t('删除证书')"
              :aria-label="t('删除证书')"
              @click="removeManagedCert(cert)"
            >
              <Trash2 :size="16" />
            </button>
          </div>
        </div>
        <div v-else class="empty-state">
          {{
            hasListFilter
              ? t("未找到匹配的托管证书。")
              : t("尚未申请证书，可点击上方“申请证书”按钮添加。")
          }}
        </div>
        <p class="certificate-note">
          {{
            t(
              "申请期间实时显示 Caddy 的验证与签发进度；签发后自动读取有效期并显示续期状态。DNS 传播或验证失败时，Caddy 会在后台重试。",
            )
          }}
        </p>
      </section>
      <section

        class="panel automatic-certificates"
      >
        <div class="panel-head">
          <div>
            <h2>{{ t("站点自动证书") }}</h2>
            <p>
              {{
                t(
                  "未匹配泛域名证书的 HTTPS 站点由 Caddy 单独申请并续期，自动同步到此列表。",
                )
              }}
            </p>
          </div>
          <span class="badge"
            >{{ automaticCertificates.length }} {{ t("张") }}</span
          >
        </div>
        <div v-if="automaticCertificates.length" class="host-list">
          <div
            v-for="cert in automaticCertificates"
            :key="cert.domain"
            class="host-row"
          >
            <div class="host-icon"><ShieldCheck :size="18" /></div>
            <div class="host-main">
              <strong>{{ cert.domain }}</strong
              ><span
                >{{ t(cert.source.label) }} ·
                {{
                  cert.source.not_after
                    ? t("到期 ") +
                      new Date(cert.source.not_after).toLocaleString()
                    : cert.source.status === "disabled"
                      ? t("站点停用，启用后自动申请")
                      : t("等待引擎签发，查看申请进度或引擎日志")
                }}</span
              >
              <ResourceUsage kind="certificate" :domain="cert.domain"/>
            </div>
            <span class="certificate-origin individual">{{
              cert.source.kind === "internal"
                ? t("内部证书")
                : t("单独自动申请")
            }}</span
            ><span
              class="badge"
              :class="{ disabled: cert.source.status !== 'issued' }"
              >{{
                cert.source.status === "issued"
                  ? t("已签发")
                  : cert.source.status === "expired"
                    ? t("已过期")
                    : cert.source.status === "disabled"
                      ? t("站点已停用")
                      : cert.source.status === "pending"
                        ? t("等待签发")
                        : t("申请处理中")
              }}</span
            ><a class="secondary" href="#proxy-sites">{{
              t("管理关联站点")
            }}</a
            ><button
              class="icon-btn danger"
              :title="t('删除证书和申请')"
              :aria-label="t('删除证书和申请')"
              :disabled="readOnly || deleteBusy"
              @click="removeAutomaticCert(cert)"
            >
              <Trash2 :size="16" />
            </button>
          </div>
        </div>
        <div v-else class="empty-state">
          {{
            t(
              "暂无独立申请的站点证书；匹配到的泛域名证书可在 Web 站点查看复用标记。",
            )
          }}
        </div>
      </section>
      <section

        id="certificates"
        class="panel provider-panel"
      >
        <div class="panel-head">
          <div>
            <h2>{{ t("自定义 TLS 证书") }}</h2>
            <p>
              {{
                t("PEM 证书和匹配的私钥保存在受限权限目录，可绑定到代理站点。")
              }}
            </p>
          </div>
          <button
            class="secondary"
            :disabled="readOnly"
            @click="
              certError = '';
              certForm.name = '';
              showCert = true;
            "
          >
            <Plus :size="15" />{{ t("上传证书") }}
          </button>
        </div>
        <div v-if="visibleCerts.length" class="host-list">
          <div v-for="cert in visibleCerts" :key="cert.id" class="host-row">
            <div class="host-icon"><ShieldCheck :size="17" /></div>
            <div class="host-main">
              <strong>{{ cert.name }}</strong
              ><span
                >{{ cert.dns_names.join(", ") }} {{ t("· 到期") }}
                {{ new Date(cert.not_after).toLocaleDateString() }}</span
              >
              <ResourceUsage kind="certificate" :id="cert.id"/>
            </div>
            <button
              class="icon-btn danger"
              :disabled="readOnly"
              :title="t('删除证书')"
              @click="removeCert(cert)"
            >
              <Trash2 :size="16" />
            </button>
          </div>
        </div>
        <div v-else class="empty-state">
          {{
            hasListFilter
              ? t("未找到匹配项目，可清除筛选后重试。")
              : t("尚未上传自定义证书")
          }}
        </div>
      </section>

      <section class="panel internal-ca-panel">
        <div class="panel-head internal-ca-head">
          <div class="internal-ca-heading">
            <div class="internal-ca-title-row">
              <h2>{{ t("内网 CA 根证书") }}</h2>
              <span class="badge" :class="{ disabled: !internalCA?.available }">
                {{
                  internalCA?.available
                    ? t("已就绪")
                    : internalCA?.internal_domains?.length
                      ? t("等待生成")
                      : t("未启用")
                }}
              </span>
            </div>
            <p>{{ t("使用内部自签 HTTPS 的局域网站点需在客户端信任此根证书（仅含公钥，不含私钥）。") }}</p>
          </div>
          <div class="internal-ca-actions">
            <button
              type="button"
              class="icon-btn"
              :disabled="caLoading"
              :title="t('刷新状态')"
              :aria-label="t('刷新状态')"
              @click="loadInternalCA"
            >
              <RefreshCw :size="15" :class="{ spinning: caLoading }" />
            </button>
            <a
              v-if="internalCA?.available"
              class="primary internal-ca-download"
              href="/api/v1/certificates/internal-ca/root.crt"
              download="viya-local-root-ca.crt"
            >
              <Download :size="15" />{{ t("下载根证书") }}
            </a>
          </div>
        </div>

        <div v-if="internalCA?.available" class="internal-ca-body">
          <div class="internal-ca-grid">
            <div v-if="internalCA.subject" class="internal-ca-field">
              <span class="internal-ca-label">{{ t("签发主体") }}</span>
              <code class="internal-ca-value">{{ internalCA.subject }}</code>
            </div>
            <div v-if="internalCA.not_after" class="internal-ca-field">
              <span class="internal-ca-label">{{ t("有效期至") }}</span>
              <span class="internal-ca-value">{{ new Date(internalCA.not_after).toLocaleString() }}</span>
            </div>
          </div>

          <div v-if="internalCA.internal_domains.length" class="internal-ca-field">
            <span class="internal-ca-label">{{ t("关联内部域名") }}</span>
            <div class="internal-ca-chips">
              <span v-for="d in internalCA.internal_domains" :key="d" class="internal-ca-chip">{{ d }}</span>
            </div>
          </div>

          <div v-if="internalCA.sha256_fingerprint" class="internal-ca-fingerprint">
            <span class="internal-ca-label">{{ t("SHA-256 指纹") }}</span>
            <div class="internal-ca-fp-row">
              <code>{{ internalCA.sha256_fingerprint }}</code>
              <button
                type="button"
                class="icon-btn"
                :title="t('复制指纹')"
                :aria-label="t('复制指纹')"
                @click="copyFingerprint"
              >
                <Copy :size="14" />
              </button>
            </div>
          </div>

          <details class="internal-ca-guide">
            <summary>{{ t("各系统安装信任说明") }}</summary>
            <div class="internal-ca-guide-list">
              <div class="internal-ca-os-row">
                <span class="internal-ca-os-tag">Windows</span>
                <p>{{ t("双击 viya-local-root-ca.crt → 安装证书 → 本地计算机 → 受信任的根证书颁发机构。") }}</p>
              </div>
              <div class="internal-ca-os-row">
                <span class="internal-ca-os-tag">macOS</span>
                <p>{{ t("双击导入钥匙串 → 找到 Caddy Local Authority → 信任 → 始终信任。") }}</p>
              </div>
              <div class="internal-ca-os-row">
                <span class="internal-ca-os-tag">Linux</span>
                <div class="internal-ca-cmd-box">
                  <code>{{ linuxTrustCmd }}</code>
                  <button
                    type="button"
                    class="icon-btn"
                    :title="t('复制命令')"
                    :aria-label="t('复制命令')"
                    @click="copyLinuxCmd"
                  >
                    <Copy :size="14" />
                  </button>
                </div>
              </div>
              <div class="internal-ca-os-row">
                <span class="internal-ca-os-tag">iOS / iPadOS</span>
                <p>{{ t("安装描述文件后，在设置 → 通用 → 关于本机 → 证书信任设置中启用完全信任。") }}</p>
              </div>
            </div>
          </details>
        </div>

        <div v-else-if="internalCA?.internal_domains?.length" class="internal-ca-body">
          <div class="internal-ca-field">
            <span class="internal-ca-label">{{ t("关联内部域名") }}</span>
            <div class="internal-ca-chips">
              <span v-for="d in internalCA.internal_domains" :key="d" class="internal-ca-chip">{{ d }}</span>
            </div>
          </div>
          <p class="internal-ca-empty-note">
            {{ t("已配置内部 HTTPS 站点，但 Caddy 尚未生成根证书；请先应用配置并等待引擎就绪后点击刷新。") }}
          </p>
        </div>

        <div v-else class="empty-state">
          {{ t("为局域网 Web 站点选择“内部自签 HTTPS”并应用配置后，Caddy 将自动生成本地根证书并在此提供下载与信任说明。") }}
        </div>
      </section>
</template>

<style scoped>
.internal-ca-head {
  align-items: center;
  gap: 16px;
}
.internal-ca-heading {
  min-width: 0;
  flex: 1;
}
.internal-ca-title-row {
  display: flex;
  align-items: center;
  gap: 10px;
  flex-wrap: wrap;
  margin-bottom: 5px;
}
.internal-ca-title-row h2 {
  margin: 0;
}
.internal-ca-actions {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-shrink: 0;
}
.internal-ca-download {
  text-decoration: none;
  white-space: nowrap;
  flex-shrink: 0;
}
.internal-ca-body {
  padding: 18px 22px 20px;
  display: flex;
  flex-direction: column;
  gap: 14px;
}
.internal-ca-grid {
  display: grid;
  grid-template-columns: repeat(auto-fit, minmax(220px, 1fr));
  gap: 12px;
}
.internal-ca-field,
.internal-ca-fingerprint {
  display: flex;
  flex-direction: column;
  gap: 6px;
  padding: 12px 14px;
  border-radius: 10px;
  border: 1px solid var(--line);
  background: var(--surface-2);
  min-width: 0;
}
.internal-ca-label {
  font-size: 11.5px;
  font-weight: 600;
  color: var(--muted);
}
.internal-ca-value {
  font-size: 13px;
  color: var(--text);
  overflow-wrap: anywhere;
  line-height: 1.5;
}
.internal-ca-chips {
  display: flex;
  flex-wrap: wrap;
  gap: 6px;
}
.internal-ca-chip {
  display: inline-flex;
  align-items: center;
  padding: 3px 10px;
  border-radius: 999px;
  font-size: 12px;
  font-family: var(--font-mono, monospace);
  color: var(--accent);
  background: var(--accent-soft);
  border: 1px solid color-mix(in srgb, var(--accent) 26%, transparent);
}
.internal-ca-fp-row,
.internal-ca-cmd-box {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
}
.internal-ca-fp-row code {
  font-size: 12px;
  color: var(--text);
  word-break: break-all;
  line-height: 1.55;
  flex: 1;
  min-width: 0;
  user-select: all;
}
.internal-ca-cmd-box {
  padding: 8px 10px;
  border-radius: 8px;
  border: 1px solid var(--line);
  background: var(--surface);
}
.internal-ca-cmd-box code {
  font-size: 12px;
  color: var(--text);
  overflow-wrap: anywhere;
  flex: 1;
  min-width: 0;
  line-height: 1.5;
}
.internal-ca-guide {
  border: 1px solid var(--line);
  border-radius: 10px;
  background: var(--surface-2);
  padding: 12px 14px;
}
.internal-ca-guide > summary {
  cursor: pointer;
  font-size: 13px;
  font-weight: 600;
  color: var(--text);
  list-style-position: inside;
}
.internal-ca-guide-list {
  display: flex;
  flex-direction: column;
  gap: 10px;
  margin-top: 12px;
  padding-top: 12px;
  border-top: 1px solid var(--line);
}
.internal-ca-os-row {
  display: grid;
  grid-template-columns: 96px minmax(0, 1fr);
  gap: 12px;
  align-items: center;
}
.internal-ca-os-tag {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  padding: 3px 8px;
  border-radius: 6px;
  font-size: 11.5px;
  font-weight: 650;
  color: var(--text);
  background: var(--surface);
  border: 1px solid var(--line);
  white-space: nowrap;
}
.internal-ca-os-row p {
  margin: 0;
  font-size: 12.5px;
  color: var(--muted);
  line-height: 1.6;
}
.internal-ca-empty-note {
  margin: 0;
  font-size: 13px;
  color: var(--muted);
  line-height: 1.65;
}
@media (max-width: 720px) {
  .internal-ca-head {
    flex-direction: column;
    align-items: stretch;
  }
  .internal-ca-actions {
    justify-content: flex-end;
  }
  .internal-ca-body {
    padding: 14px 16px 16px;
  }
  .internal-ca-os-row {
    grid-template-columns: 1fr;
    gap: 6px;
  }
  .internal-ca-os-tag {
    justify-self: start;
  }
}
</style>
