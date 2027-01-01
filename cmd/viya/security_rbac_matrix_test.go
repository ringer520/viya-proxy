package main

import (
	"crypto/rand"
	"database/sql"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func newRBACTestApp(t *testing.T) (*App, *http.ServeMux) {
	t.Helper()
	dataDir := t.TempDir()
	dbPath := filepath.ToSlash(filepath.Join(dataDir, "viya.db"))
	db, err := sql.Open("sqlite", "file:"+dbPath+"?_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(2)
	t.Cleanup(func() { _ = db.Close() })
	if err := migrateSchema(db); err != nil {
		t.Fatal(err)
	}
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	_, trusted, _ := net.ParseCIDR("127.0.0.1/32")
	app := &App{
		db:             db,
		dataDir:        dataDir,
		masterKey:      key,
		trustedProxies: []*net.IPNet{trusted},
		failCounts:     make(map[string][]time.Time),
		certProgress:   make(map[string]certificateProgress),
		applyKick:      make(chan struct{}, 1),
	}
	mux := http.NewServeMux()
	app.registerRoutes(mux)
	return app, mux
}

func TestSecurityRBACAndCSRFMatrix(t *testing.T) {
	app, mux := newRBACTestApp(t)
	adminCookie := insertTestSession(t, app, 1, "admin", roleAdmin, "rbac-admin-sec", "rbac-admin-csrf")
	viewerCookie := insertTestSession(t, app, 2, "reader", roleViewer, "rbac-viewer-sec", "rbac-viewer-csrf")

	writeRoutes := []struct {
		method string
		path   string
		body   string
	}{
		{"POST", "/api/v1/proxy-hosts", `{}`},
		{"PUT", "/api/v1/proxy-hosts/1", `{}`},
		{"PATCH", "/api/v1/proxy-hosts/1/enabled", `{}`},
		{"PATCH", "/api/v1/proxy-hosts/1/metadata", `{}`},
		{"DELETE", "/api/v1/proxy-hosts/1", ""},
		{"POST", "/api/v1/proxy-hosts/test-upstream", `{}`},
		{"PUT", "/api/v1/proxy-hosts/1/files/text", `{}`},
		{"POST", "/api/v1/proxy-hosts/1/files/upload", ""},
		{"POST", "/api/v1/proxy-hosts/1/files/mkdir", `{}`},
		{"DELETE", "/api/v1/proxy-hosts/1/files", ""},
		{"POST", "/api/v1/layer4-rules", `{}`},
		{"POST", "/api/v1/layer4-rules/check", `{}`},
		{"PUT", "/api/v1/layer4-rules/1", `{}`},
		{"PATCH", "/api/v1/layer4-rules/1/enabled", `{}`},
		{"DELETE", "/api/v1/layer4-rules/1", ""},
		{"POST", "/api/v1/ddns-records", `{}`},
		{"PUT", "/api/v1/ddns-records/1", `{}`},
		{"PATCH", "/api/v1/ddns-records/1/enabled", `{}`},
		{"DELETE", "/api/v1/ddns-records/1", ""},
		{"POST", "/api/v1/ddns-records/1/run", ""},
		{"POST", "/api/v1/dns-providers", `{}`},
		{"PUT", "/api/v1/dns-providers/1", `{}`},
		{"PATCH", "/api/v1/dns-providers/1/name", `{}`},
		{"DELETE", "/api/v1/dns-providers/1", ""},
		{"POST", "/api/v1/dns-providers/1/check", ""},
		{"POST", "/api/v1/custom-certificates", `{}`},
		{"DELETE", "/api/v1/custom-certificates/1", ""},
		{"POST", "/api/v1/managed-certificates", `{}`},
		{"PUT", "/api/v1/managed-certificates/1", `{}`},
		{"DELETE", "/api/v1/managed-certificates/1", ""},
		{"DELETE", "/api/v1/certificate-inventory/example.com", ""},
		{"POST", "/api/v1/ip-bans", `{}`},
		{"PUT", "/api/v1/ip-bans/1", `{}`},
		{"DELETE", "/api/v1/ip-bans/1", ""},
		{"POST", "/api/v1/ip-bans/preview", `{}`},
		{"POST", "/api/v1/ip-bans/guard/confirm", `{}`},
		{"POST", "/api/v1/ip-bans/guard/cancel", `{}`},
		{"PUT", "/api/v1/ban-policy", `{}`},
		{"PUT", "/api/v1/alert-settings", `{}`},
		{"POST", "/api/v1/alert-settings/test", `{}`},
		{"PUT", "/api/v1/logs/settings", `{}`},
		{"POST", "/api/v1/users", `{}`},
		{"PUT", "/api/v1/users/2", `{}`},
		{"DELETE", "/api/v1/users/2", ""},
		{"PUT", "/api/v1/panel/access", `{}`},
		{"PUT", "/api/v1/panel/settings/port", `{}`},
		{"POST", "/api/v1/panel/settings/confirm", `{}`},
		{"POST", "/api/v1/auth/username", `{}`},
		{"POST", "/api/v1/auth/sessions/revoke-others", ""},
		{"PUT", "/api/v1/web-listeners", `[]`},
		{"PUT", "/api/v1/security-defaults/global", `{}`},
		{"PUT", "/api/v1/security-defaults/domain/example.com", `{}`},
		{"DELETE", "/api/v1/security-defaults/domain/example.com", ""},
		{"POST", "/api/v1/security-defaults/apply", `{}`},
		{"POST", "/api/v1/security-defaults/preview", `{}`},
		{"PUT", "/api/v1/storage/retention", `{}`},
		{"POST", "/api/v1/storage/cleanup", `{}`},
		{"POST", "/api/v1/traffic/reset", `{}`},
		{"POST", "/api/v1/config/apply", ""},
		{"POST", "/api/v1/config/export", `{}`},
		{"POST", "/api/v1/config/import/inspect", `{}`},
		{"POST", "/api/v1/config/import", `{}`},
		{"POST", "/api/v1/config/rollback", `{}`},
		{"POST", "/api/v1/version/update", ""},
		{"POST", "/api/v1/version/update/upload", ""},
		{"POST", "/api/v1/caddy/engine/update", `{}`},
		{"POST", "/api/v1/caddy/engine/upload", ""},
		{"POST", "/api/v1/api-tokens", `{}`},
		{"DELETE", "/api/v1/api-tokens/1", ""},
		{"POST", "/api/v1/proxy-hosts/health", ""},
	}

	doReq := func(method, path, body string, cookie *http.Cookie, origin, csrf string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		if csrf != "" {
			req.Header.Set("X-CSRF-Token", csrf)
		}
		if cookie != nil {
			req.AddCookie(cookie)
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	for _, rt := range writeRoutes {
		if rec := doReq(rt.method, rt.path, rt.body, nil, "http://example.com", ""); rec.Code != http.StatusUnauthorized {
			t.Errorf("unauth %s %s = %d, want 401", rt.method, rt.path, rec.Code)
		}
		if rec := doReq(rt.method, rt.path, rt.body, viewerCookie, "http://example.com", "rbac-viewer-csrf"); rec.Code != http.StatusForbidden {
			t.Errorf("viewer %s %s = %d, want 403", rt.method, rt.path, rec.Code)
		}
		if rec := doReq(rt.method, rt.path, rt.body, adminCookie, "https://evil.example", "rbac-admin-csrf"); rec.Code != http.StatusForbidden {
			t.Errorf("bad origin %s %s = %d, want 403", rt.method, rt.path, rec.Code)
		}
		if rec := doReq(rt.method, rt.path, rt.body, adminCookie, "http://example.com", "wrong-csrf"); rec.Code != http.StatusForbidden {
			t.Errorf("bad csrf %s %s = %d, want 403", rt.method, rt.path, rec.Code)
		}
	}

	// Self-lockout guard rejects rules that block caller's own request.
	req := httptest.NewRequest(http.MethodPut, "/api/v1/panel/access", strings.NewReader(`{"hosts":["allowed.only.test"],"ips":["203.0.113.1/32"]}`))
	req.RemoteAddr = "198.51.100.55:12345"
	req.Host = "198.51.100.10:8181"
	req.Header.Set("Origin", "http://198.51.100.10:8181")
	req.Header.Set("X-CSRF-Token", "rbac-admin-csrf")
	req.AddCookie(adminCookie)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict {
		t.Fatalf("self-lockout rule status = %d, want 409: %s", rec.Code, rec.Body.String())
	}

	// Untrusted peer spoofing X-Forwarded-For cannot bypass panelAccessGuard.
	app.panelAccessCache.Store(panelAccessRules{BlockPublicIPHost: true})
	spoofReq := httptest.NewRequest(http.MethodGet, "/api/v1/auth/status", nil)
	spoofReq.RemoteAddr = "198.51.100.99:5555"
	spoofReq.Host = "203.0.113.10:8181"
	spoofReq.Header.Set("X-Forwarded-For", "127.0.0.1")
	spoofRec := httptest.NewRecorder()
	app.panelAccessGuard(mux).ServeHTTP(spoofRec, spoofReq)
	if spoofRec.Code != http.StatusForbidden {
		t.Fatalf("spoofed XFF from untrusted peer = %d, want 403", spoofRec.Code)
	}

	// Revoke-others immediately invalidates a second admin session.
	otherCookie := insertTestSession(t, app, 3, "admin2", roleAdmin, "rbac-other-sec", "rbac-other-csrf")
	// Re-point session 3 to user 1 so it belongs to the same admin account.
	_, _ = app.db.Exec(`UPDATE sessions SET user_id=1 WHERE csrf_token='rbac-other-csrf'`)
	app.panelAccessCache.Store(panelAccessRules{})
	if r := doReq(http.MethodPost, "/api/v1/auth/sessions/revoke-others", "", adminCookie, "http://example.com", "rbac-admin-csrf"); r.Code != http.StatusOK {
		t.Fatalf("revoke-others = %d: %s", r.Code, r.Body.String())
	}
	if r := doReq(http.MethodGet, "/api/v1/proxy-hosts", "", otherCookie, "", ""); r.Code != http.StatusUnauthorized {
		t.Fatalf("revoked session still accepted: %d, want 401", r.Code)
	}
}
