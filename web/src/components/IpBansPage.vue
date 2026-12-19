<script setup lang="ts">
import { computed, nextTick, onDeactivated, ref } from "vue";
import AccessRuleInspector from "./AccessRuleInspector.vue";
import { Ban, Pencil, Search, ShieldCheck, SlidersHorizontal, X } from "@lucide/vue";
import { apiFetch as fetch } from "../api";
import { t } from "../i18n";

import { openBan, removeBan, visibleBans } from "../composables/useNetwork";
import { clearListFilters, csrfToken, hasListFilter, listSearch, readOnly, showToast } from "../composables/useState";

const kind = ref("manual");
const searchOpen = ref(false);
const searchInput = ref<HTMLInputElement | null>(null);
async function toggleSearch() {
  searchOpen.value = !searchOpen.value;
  if (searchOpen.value) {
    await nextTick();
    searchInput.value?.focus();
  } else {
    listSearch.value = "";
  }
}

const counts = computed(() => ({
  manual: visibleBans.value.filter((b) => b.ip !== "foreign" && b.source === "manual").length,
  region: visibleBans.value.filter((b) => b.ip === "foreign").length,
  auto: visibleBans.value.filter((b) => b.ip !== "foreign" && b.source !== "manual").length,
}));
const displayBans = computed(() =>
  visibleBans.value.filter((b) =>
    kind.value === "region"
      ? b.ip === "foreign"
      : kind.value === "manual"
        ? b.ip !== "foreign" && b.source === "manual"
        : b.ip !== "foreign" && b.source !== "manual",
  ),
);

const policyOpen = ref(false);
const policyLoading = ref(false);
const policySaving = ref(false);
const policyError = ref("");
onDeactivated(() => {
  policyOpen.value = false;
});
const policyForm = ref({
  enabled: true,
  threshold: 20,
  window_min: 5,
  ban_min: 15,
  allowlistText: "",
});

async function openPolicy() {
  policyOpen.value = true;
  policyLoading.value = true;
  policyError.value = "";
  try {
    const r = await fetch("/api/v1/ban-policy");
    const data = await r.json();
    if (!r.ok) throw Error(t(data.error) || t("读取自动封禁策略失败"));
    policyForm.value = {
      enabled: !!data.enabled,
      threshold: Number(data.threshold) || 20,
      window_min: Number(data.window_min) || 5,
      ban_min: Number(data.ban_min) || 15,
      allowlistText: Array.isArray(data.allowlist) ? data.allowlist.join("\n") : "",
    };
  } catch (e) {
    policyError.value = e instanceof Error ? t(e.message) : t("读取自动封禁策略失败");
  } finally {
    policyLoading.value = false;
  }
}

async function savePolicy() {
  if (readOnly.value || policySaving.value) return;
  policySaving.value = true;
  policyError.value = "";
  try {
    const allowlist = policyForm.value.allowlistText
      .split(/\r?\n|,/)
      .map((item) => item.trim())
      .filter(Boolean);
    const r = await fetch("/api/v1/ban-policy", {
      method: "PUT",
      headers: {
        "Content-Type": "application/json",
        "X-CSRF-Token": csrfToken.value,
      },
      body: JSON.stringify({
        enabled: policyForm.value.enabled,
        threshold: Number(policyForm.value.threshold),
        window_min: Number(policyForm.value.window_min),
        ban_min: Number(policyForm.value.ban_min),
        allowlist,
      }),
    });
    const data = await r.json();
    if (!r.ok) throw Error(t(data.error) || t("保存封禁策略失败"));
    policyOpen.value = false;
    showToast(t("自动封禁策略已保存"));
  } catch (e) {
    policyError.value = e instanceof Error ? t(e.message) : t("保存封禁策略失败");
  } finally {
    policySaving.value = false;
  }
}
</script>

<template>
      <section class="panel provider-panel">
        <div class="panel-head">
          <div class="list-page-heading">
            <div class="list-page-title">
              <h2>{{ t("IP 封禁") }}</h2>
              <p>
                {{
                  t(
                    "手动封禁 IP 或 CIDR 网段，长期有效，需手动解除。自动防护仍会封禁重复触发 400/401/403 的来源。",
                  )
                }}
              </p>
            </div>
            <div class="inline-list-controls">
              <button class="icon-btn" type="button" :aria-expanded="searchOpen" :aria-label="t('搜索当前列表')" :title="t('搜索当前列表')" @click="toggleSearch"><Search :size="17" /></button>
              <input v-if="searchOpen" ref="searchInput" v-model="listSearch" type="search" :placeholder="t('搜索 IP、域名或原因')" @keydown.esc="toggleSearch" />
              <button v-if="hasListFilter" class="secondary" type="button" @click="clearListFilters">{{ t("清除筛选") }}</button>
              <button class="secondary" type="button" @click="openPolicy"><SlidersHorizontal :size="15" />{{ t("自动封禁策略") }}</button>
            </div>
          </div>
        </div>
        <nav class="op-tabs" role="tablist" :aria-label="t('访问规则分类')"><button v-for="item in [{id:'manual',name:'手动 IP 封禁'},{id:'region',name:'地区访问限制'},{id:'auto',name:'自动封禁'}]" :key="item.id" class="secondary" role="tab" :aria-selected="kind===item.id" @click="kind=item.id">{{t(item.name)}}<b>{{counts[item.id as keyof typeof counts]}}</b></button></nav>
<AccessRuleInspector/>
<div v-if="displayBans.length" class="host-list">
          <div
            v-for="ban in displayBans"
            :key="ban.id"
            role="group"
            :aria-label="ban.ip"
            class="host-row"
          >
            <div class="host-icon"><ShieldCheck :size="17" /></div>
            <div class="host-main">
              <strong
                >{{ ban.ip === "foreign" ? t("禁止境外 IP") : ban.ip }} ·
                {{ ban.domain }}</strong
              ><span
                >{{ ban.source === "manual" ? t("手动") : t("自动") }} ·
                {{ ban.reason || t("未填写原因") }}
                {{
                  ban.expires_at
                    ? t("· 到期 ") +
                      new Date(ban.expires_at * 1000).toLocaleString()
                    : t("· 永久封禁")
                }}</span
              >
            </div>
            <button class="secondary" :disabled="readOnly" @click="openBan(ban)">
              <Pencil :size="14" />{{ t("编辑") }}</button
            ><button class="secondary" :disabled="readOnly" @click="removeBan(ban.id)">
              {{ t("解除封禁") }}
            </button>
          </div>
        </div>
        <div v-else class="empty">
          <div class="empty-icon"><Ban :size="23" /></div>
          <strong>{{
            hasListFilter ? t("未找到匹配项目") : t("此分类没有规则")
          }}</strong
          ><span>{{ t("添加封禁规则，阻止恶意来源访问站点。") }}</span>
        </div>
      </section>
      <div v-if="policyOpen" class="overlay" v-dialog>
        <form class="modal" role="dialog" aria-modal="true" @submit.prevent="savePolicy">
          <div class="modal-top">
            <div>
              <span class="eyebrow">{{ t("自动防护") }}</span>
              <h2>{{ t("自动封禁策略") }}</h2>
            </div>
            <button type="button" class="icon-btn" :aria-label="t('关闭')" @click="policyOpen = false"><X :size="18" /></button>
          </div>
          <p v-if="policyLoading" class="auth-hint">{{ t("正在读取配置…") }}</p>
          <template v-else>
            <label class="enabled-label">
              <input v-model="policyForm.enabled" type="checkbox" :disabled="readOnly || policySaving" />
              {{ t("启用自动封禁（针对连续触发 400 / 401 / 403 的来源 IP）") }}
            </label>
            <label>
              {{ t("触发阈值（次）") }}
              <input v-model.number="policyForm.threshold" type="number" min="1" max="10000" required :disabled="readOnly || policySaving" />
            </label>
            <label>
              {{ t("统计窗口（分钟）") }}
              <input v-model.number="policyForm.window_min" type="number" min="1" max="1440" required :disabled="readOnly || policySaving" />
            </label>
            <label>
              {{ t("封禁时长（分钟）") }}
              <input v-model.number="policyForm.ban_min" type="number" min="1" max="43200" required :disabled="readOnly || policySaving" />
            </label>
            <label>
              {{ t("豁免 IP / 网段（每行一个，不会被自动封禁）") }}
              <textarea v-model="policyForm.allowlistText" rows="3" placeholder="192.168.1.0/24" autocapitalize="none" spellcheck="false" :disabled="readOnly || policySaving" />
            </label>
          </template>
          <p v-if="policyError" class="error" role="alert">{{ policyError }}</p>
          <div class="modal-actions">
            <button type="button" class="secondary" @click="policyOpen = false">{{ t("取消") }}</button>
            <button class="primary" :disabled="readOnly || policyLoading || policySaving">{{ policySaving ? t("保存中…") : t("保存策略") }}</button>
          </div>
        </form>
      </div>
</template>
