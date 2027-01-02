package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	scopeReadMetrics      = "read:metrics"
	scopeReadConfig       = "read:config"
	scopeWriteStaticFiles = "write:static_files"
	scopeWriteDDNS        = "write:ddns"
	scopeWriteBans        = "write:bans"
)

var validAPIScopes = map[string]bool{
	scopeReadMetrics:      true,
	scopeReadConfig:       true,
	scopeWriteStaticFiles: true,
	scopeWriteDDNS:        true,
	scopeWriteBans:        true,
}

var (
	staticFilesPathRE = regexp.MustCompile(`^/api/v1/proxy-hosts/[0-9]+/files(/|$)`)
	ddnsRunPathRE     = regexp.MustCompile(`^/api/v1/ddns-records/[0-9]+/run$`)
	ipBanIDPathRE     = regexp.MustCompile(`^/api/v1/ip-bans/[0-9]+$`)
)

type apiTokenRecord struct {
	ID          int64    `json:"id"`
	Name        string   `json:"name"`
	TokenPrefix string   `json:"token_prefix"`
	Scopes      []string `json:"scopes"`
	CreatedBy   string   `json:"created_by"`
	ExpiresAt   int64    `json:"expires_at"`
	LastUsedAt  int64    `json:"last_used_at"`
	CreatedAt   int64    `json:"created_at"`
}

func tokenAllowsRequest(scopes []string, method, path string) (allowed bool, isWrite bool) {
	isWrite = isWriteRequest(method)
	has := func(s string) bool {
		for _, item := range scopes {
			if item == s {
				return true
			}
		}
		return false
	}
	if !isWrite {
		switch path {
		case "/api/v1/health", "/api/v1/metrics":
			return has(scopeReadMetrics) || has(scopeReadConfig), false
		case "/api/v1/system-metrics", "/api/v1/proxy-hosts/health", "/api/v1/proxy-hosts/traffic", "/api/v1/layer4-rules/traffic", "/api/v1/certificates/expiring":
			return has(scopeReadMetrics) || has(scopeReadConfig), false
		case "/api/v1/proxy-hosts", "/api/v1/layer4-rules", "/api/v1/ddns-records", "/api/v1/ip-bans", "/api/v1/config/effective", "/api/v1/managed-certificates", "/api/v1/certificate-inventory", "/api/v1/certificates/internal-ca", "/api/v1/certificates/internal-ca/root.crt":
			return has(scopeReadConfig), false
		}
		if staticFilesPathRE.MatchString(path) {
			return has(scopeWriteStaticFiles) || has(scopeReadConfig), false
		}
		return false, false
	}
	// Mutations: strictly scoped allowlist. Token can never manage users,
	// tokens, auth, panel settings, config export/import, or binary updates.
	if staticFilesPathRE.MatchString(path) {
		return has(scopeWriteStaticFiles), true
	}
	if method == http.MethodPost && ddnsRunPathRE.MatchString(path) {
		return has(scopeWriteDDNS), true
	}
	if path == "/api/v1/ip-bans" && method == http.MethodPost {
		return has(scopeWriteBans), true
	}
	if ipBanIDPathRE.MatchString(path) && (method == http.MethodPut || method == http.MethodDelete) {
		return has(scopeWriteBans), true
	}
	return false, true
}

func (a *App) authenticateAPIToken(ctx context.Context, raw string) (apiTokenRecord, error) {
	var rec apiTokenRecord
	if raw == "" || !strings.HasPrefix(raw, "viya_") || len(raw) > 200 {
		return rec, errors.New("API 令牌无效")
	}
	hash := sha256.Sum256([]byte(raw))
	var scopesJSON string
	if err := a.db.QueryRowContext(ctx, `SELECT id,name,token_prefix,scopes_json,created_by,expires_at,last_used_at,created_at FROM api_tokens WHERE token_hash=?`, hash[:]).
		Scan(&rec.ID, &rec.Name, &rec.TokenPrefix, &scopesJSON, &rec.CreatedBy, &rec.ExpiresAt, &rec.LastUsedAt, &rec.CreatedAt); err != nil {
		return rec, errors.New("API 令牌无效或已吊销")
	}
	now := time.Now().Unix()
	if rec.ExpiresAt > 0 && rec.ExpiresAt <= now {
		return rec, errors.New("API 令牌已过期")
	}
	if err := json.Unmarshal([]byte(scopesJSON), &rec.Scopes); err != nil {
		return rec, errors.New("API 令牌权限数据无效")
	}
	if now-rec.LastUsedAt >= 60 {
		_, _ = a.db.ExecContext(context.WithoutCancel(ctx), `UPDATE api_tokens SET last_used_at=? WHERE id=?`, now, rec.ID)
	}
	return rec, nil
}

func requireAdminSessionOnly(w http.ResponseWriter, r *http.Request) (sessionContext, bool) {
	session, ok := r.Context().Value(sessionContextKey{}).(sessionContext)
	if !ok || isViewerRole(session.role) {
		fail(w, http.StatusForbidden, errors.New("仅管理员可管理 API 令牌"))
		return session, false
	}
	if session.isToken {
		fail(w, http.StatusForbidden, errors.New("API 令牌不能管理 API 令牌"))
		return session, false
	}
	return session, true
}

func (a *App) listAPITokens(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireAdminSessionOnly(w, r); !ok {
		return
	}
	rows, err := a.db.QueryContext(r.Context(), `SELECT id,name,token_prefix,scopes_json,created_by,expires_at,last_used_at,created_at FROM api_tokens ORDER BY id DESC`)
	if err != nil {
		fail(w, http.StatusInternalServerError, errors.New("无法读取 API 令牌列表"))
		return
	}
	defer rows.Close()
	out := []apiTokenRecord{}
	for rows.Next() {
		var rec apiTokenRecord
		var scopesJSON string
		if err := rows.Scan(&rec.ID, &rec.Name, &rec.TokenPrefix, &scopesJSON, &rec.CreatedBy, &rec.ExpiresAt, &rec.LastUsedAt, &rec.CreatedAt); err != nil {
			continue
		}
		_ = json.Unmarshal([]byte(scopesJSON), &rec.Scopes)
		out = append(out, rec)
	}
	writeJSON(w, http.StatusOK, out)
}

func (a *App) createAPIToken(w http.ResponseWriter, r *http.Request) {
	session, ok := requireAdminSessionOnly(w, r)
	if !ok {
		return
	}
	var input struct {
		Name          string   `json:"name"`
		Scopes        []string `json:"scopes"`
		ExpiresInDays int      `json:"expires_in_days"`
	}
	if err := decodeJSONBody(w, r, &input); err != nil {
		fail(w, http.StatusBadRequest, err)
		return
	}
	input.Name = strings.TrimSpace(input.Name)
	if input.Name == "" || len(input.Name) > 80 {
		fail(w, http.StatusBadRequest, errors.New("令牌名称需为 1-80 个字符"))
		return
	}
	seen := map[string]bool{}
	cleanScopes := []string{}
	for _, s := range input.Scopes {
		s = strings.TrimSpace(s)
		if !validAPIScopes[s] {
			fail(w, http.StatusBadRequest, errors.New("包含不支持的令牌权限范围"))
			return
		}
		if !seen[s] {
			seen[s] = true
			cleanScopes = append(cleanScopes, s)
		}
	}
	if len(cleanScopes) == 0 {
		fail(w, http.StatusBadRequest, errors.New("请至少选择一个权限范围"))
		return
	}
	if input.ExpiresInDays < 0 || input.ExpiresInDays > 3650 {
		fail(w, http.StatusBadRequest, errors.New("有效期天数无效"))
		return
	}
	entropy := make([]byte, 24)
	if _, err := rand.Read(entropy); err != nil {
		fail(w, http.StatusInternalServerError, errors.New("生成 API 令牌失败"))
		return
	}
	plaintext := "viya_" + base64.RawURLEncoding.EncodeToString(entropy)
	prefix := plaintext[:12] + "…"
	hash := sha256.Sum256([]byte(plaintext))
	scopesJSON, _ := json.Marshal(cleanScopes)
	now := time.Now().Unix()
	var expiresAt int64
	if input.ExpiresInDays > 0 {
		expiresAt = now + int64(input.ExpiresInDays)*86400
	}
	res, err := a.db.ExecContext(r.Context(), `INSERT INTO api_tokens(name,token_prefix,token_hash,scopes_json,created_by,expires_at,last_used_at,created_at) VALUES(?,?,?,?,?,?,0,?)`,
		input.Name, prefix, hash[:], string(scopesJSON), session.username, expiresAt, now)
	if err != nil {
		fail(w, http.StatusInternalServerError, errors.New("保存 API 令牌失败"))
		return
	}
	id, _ := res.LastInsertId()
	writeJSON(w, http.StatusCreated, map[string]any{
		"token": plaintext,
		"record": apiTokenRecord{
			ID:          id,
			Name:        input.Name,
			TokenPrefix: prefix,
			Scopes:      cleanScopes,
			CreatedBy:   session.username,
			ExpiresAt:   expiresAt,
			CreatedAt:   now,
		},
	})
}

func (a *App) deleteAPIToken(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireAdminSessionOnly(w, r); !ok {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 1 {
		fail(w, http.StatusBadRequest, errors.New("API 令牌 ID 无效"))
		return
	}
	res, err := a.db.ExecContext(r.Context(), `DELETE FROM api_tokens WHERE id=?`, id)
	if err != nil {
		fail(w, http.StatusInternalServerError, errors.New("吊销 API 令牌失败"))
		return
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		fail(w, http.StatusNotFound, errors.New("API 令牌不存在"))
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func boolMetric(v bool) int {
	if v {
		return 1
	}
	return 0
}

func (a *App) prometheusMetrics(w http.ResponseWriter, r *http.Request) {
	var hostsTotal, hostsEnabled, l4Total, bansActive int
	_ = a.db.QueryRowContext(r.Context(), `SELECT COUNT(*) FROM proxy_hosts`).Scan(&hostsTotal)
	_ = a.db.QueryRowContext(r.Context(), `SELECT COUNT(*) FROM proxy_hosts WHERE enabled=1`).Scan(&hostsEnabled)
	_ = a.db.QueryRowContext(r.Context(), `SELECT COUNT(*) FROM layer4_rules`).Scan(&l4Total)
	_ = a.db.QueryRowContext(r.Context(), `SELECT COUNT(*) FROM ip_bans WHERE expires_at=0 OR expires_at>?`, time.Now().Unix()).Scan(&bansActive)

	unhealthy := 0
	a.healthMu.RLock()
	for _, h := range a.health {
		if !h.OK {
			unhealthy++
		}
	}
	a.healthMu.RUnlock()

	expiringSoon := 0
	if items, err := a.collectExpiringCerts(r.Context(), 30); err == nil {
		expiringSoon = len(items)
	}

	metricsMap, ok := readMetricsCache(60 * time.Second)
	if !ok {
		metricsMap = a.collectMetrics()
	}
	var cpuPct, memPct, diskPct float64
	if v, ok := metricsMap["cpu_percent"].(float64); ok {
		cpuPct = v
	}
	if m, ok := metricsMap["memory"].(map[string]any); ok {
		if v, ok := m["percent"].(float64); ok {
			memPct = v
		}
	}
	if d, ok := metricsMap["disk"].(map[string]any); ok {
		if v, ok := d["percent"].(float64); ok {
			diskPct = v
		}
	}
	var b strings.Builder
	b.WriteString("# HELP viya_up Whether the Viya control plane is up.\n# TYPE viya_up gauge\nviya_up 1\n")
	fmt.Fprintf(&b, "# HELP viya_caddy_ready Whether Caddy engine is ready.\n# TYPE viya_caddy_ready gauge\nviya_caddy_ready %d\n", boolMetric(a.caddyPID.Load() > 0 && a.caddyAdminUp.Load() && a.isCaddyReady()))
	fmt.Fprintf(&b, "# HELP viya_hosts_total Total configured Web sites.\n# TYPE viya_hosts_total gauge\nviya_hosts_total %d\n", hostsTotal)
	fmt.Fprintf(&b, "# HELP viya_hosts_enabled Enabled Web sites.\n# TYPE viya_hosts_enabled gauge\nviya_hosts_enabled %d\n", hostsEnabled)
	fmt.Fprintf(&b, "# HELP viya_layer4_rules_total Total Layer-4 forwarding rules.\n# TYPE viya_layer4_rules_total gauge\nviya_layer4_rules_total %d\n", l4Total)
	fmt.Fprintf(&b, "# HELP viya_ip_bans_active Active IP ban rules.\n# TYPE viya_ip_bans_active gauge\nviya_ip_bans_active %d\n", bansActive)
	fmt.Fprintf(&b, "# HELP viya_upstreams_unhealthy Unhealthy reverse-proxy upstreams.\n# TYPE viya_upstreams_unhealthy gauge\nviya_upstreams_unhealthy %d\n", unhealthy)
	fmt.Fprintf(&b, "# HELP viya_certificates_expiring_soon Certificates expired or expiring within 30 days.\n# TYPE viya_certificates_expiring_soon gauge\nviya_certificates_expiring_soon %d\n", expiringSoon)
	fmt.Fprintf(&b, "# HELP viya_cpu_percent Current host CPU usage percent.\n# TYPE viya_cpu_percent gauge\nviya_cpu_percent %.2f\n", cpuPct)
	fmt.Fprintf(&b, "# HELP viya_memory_percent Current host memory usage percent.\n# TYPE viya_memory_percent gauge\nviya_memory_percent %.2f\n", memPct)
	fmt.Fprintf(&b, "# HELP viya_disk_percent Current data directory disk usage percent.\n# TYPE viya_disk_percent gauge\nviya_disk_percent %.2f\n", diskPct)

	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(b.String()))
}
