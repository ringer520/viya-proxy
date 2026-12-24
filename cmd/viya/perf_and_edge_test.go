package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeSyntheticAccessLog(tb testing.TB, path string, targetBytes int) int {
	tb.Helper()
	var buf bytes.Buffer
	buf.Grow(targetBytes + 4096)
	i := 0
	for buf.Len() < targetBytes {
		i++
		host := "other.local"
		status := 200
		if i%5 == 0 {
			host = "target.local"
			status = 403
		}
		fmt.Fprintf(&buf, `{"logger":"http.log.access.http-main","ts":%d,"status":%d,"request":{"host":"%s","method":"GET","uri":"/path/%d?token=secret","remote_ip":"192.0.2.%d"},"resp_headers":{"X-Viya-Access-Rule":["%d"]}}`+"\n",
			1700000000+i, status, host, i, (i%250)+1, i)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		tb.Fatal(err)
	}
	return i
}

func writeSyntheticProgramLog(tb testing.TB, path string, targetBytes int) int {
	tb.Helper()
	var buf bytes.Buffer
	buf.Grow(targetBytes + 4096)
	i := 0
	for buf.Len() < targetBytes {
		i++
		level := "INFO"
		if i%10 == 0 {
			level = "ERROR"
		}
		fmt.Fprintf(&buf, `{"time":"2026-12-23T17:00:%02dZ","level":"%s","msg":"synthetic event %d","source":"viya","seq":%d}`+"\n",
			i%60, level, i, i)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		tb.Fatal(err)
	}
	return i
}

func BenchmarkReadRecentLogFileWhere_2MB(b *testing.B) {
	path := filepath.Join(b.TempDir(), "access.log")
	writeSyntheticAccessLog(b, path, 2<<20)
	keep := func(event map[string]any) bool {
		return caddyLogKind(event) == "access"
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		events, err := readRecentLogFileWhere(path, 100, keep)
		if err != nil || len(events) != 100 {
			b.Fatalf("events=%d err=%v", len(events), err)
		}
	}
}

func BenchmarkRecentProgramLogs_2MB(b *testing.B) {
	a := &App{dataDir: b.TempDir()}
	writeSyntheticProgramLog(b, filepath.Join(a.dataDir, "program.log"), 2<<20)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/logs/program?limit=100", nil)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		rec := httptest.NewRecorder()
		a.recentProgramLogs(rec, req)
		if rec.Code != http.StatusOK {
			b.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
	}
}

func BenchmarkChinaAndPrivateRanges(b *testing.B) {
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		ranges := chinaAndPrivateRanges()
		if len(ranges) < 10 {
			b.Fatalf("unexpected ranges len=%d", len(ranges))
		}
	}
}

func TestReadRecentLogFileWhereBackwardsOrderAndLimits(t *testing.T) {
	path := filepath.Join(t.TempDir(), "access.log")
	total := writeSyntheticAccessLog(t, path, (2<<20)+128*1024)

	var expectedIDs []int64
	for i := total; i >= 1 && len(expectedIDs) < 10; i-- {
		if i%5 == 0 {
			expectedIDs = append(expectedIDs, int64(i))
		}
	}
	// Reverse to oldest-to-newest order.
	for i, j := 0, len(expectedIDs)-1; i < j; i, j = i+1, j-1 {
		expectedIDs[i], expectedIDs[j] = expectedIDs[j], expectedIDs[i]
	}

	got, err := readRecentLogFileWhere(path, 10, func(event map[string]any) bool {
		req, _ := event["request"].(map[string]any)
		host, _ := req["host"].(string)
		return caddyLogKind(event) == "access" && host == "target.local"
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 10 {
		t.Fatalf("got %d entries, want 10", len(got))
	}
	for i, wantID := range expectedIDs {
		gotID, _ := got[i]["access_rule_id"].(int64)
		if gotID != wantID {
			t.Fatalf("index %d: access_rule_id=%d, want %d", i, gotID, wantID)
		}
		if _, leaked := got[i]["resp_headers"]; leaked {
			t.Fatalf("index %d: resp_headers was not stripped", i)
		}
	}

	empty, err := readRecentLogFileWhere(path, 0, nil)
	if err != nil || len(empty) != 0 {
		t.Fatalf("limit=0 got %v err=%v", empty, err)
	}
}

func TestRecentProgramLogsBackwardsOrderAndLimits(t *testing.T) {
	a := stabilityApp(t)
	total := writeSyntheticProgramLog(t, filepath.Join(a.dataDir, "program.log"), (2<<20)+128*1024)

	rec := httptest.NewRecorder()
	a.recentProgramLogs(rec, httptest.NewRequest(http.MethodGet, "/api/v1/logs/program?level=ERROR&limit=5", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var out []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if len(out) != 5 {
		t.Fatalf("len=%d, want 5", len(out))
	}
	var wantSeqs []int
	for i := total; i >= 1 && len(wantSeqs) < 5; i-- {
		if i%10 == 0 {
			wantSeqs = append(wantSeqs, i)
		}
	}
	for i, want := range wantSeqs {
		if got := int(out[i]["seq"].(float64)); got != want {
			t.Fatalf("index %d: seq=%d, want %d (newest-first)", i, got, want)
		}
		if out[i]["level"] != "ERROR" {
			t.Fatalf("index %d: level=%v, want ERROR", i, out[i]["level"])
		}
	}
}

func TestSystemMetricsStaleWhileRevalidateNonBlocking(t *testing.T) {
	a := stabilityApp(t)
	staleAt := time.Now().Add(-10 * time.Second)
	staleSampled := staleAt.Unix()

	metricsCache.Lock()
	prevVal, prevAt, prevSampling := metricsCache.value, metricsCache.at, metricsCache.sampling
	metricsCache.value = map[string]any{"sampled_at": staleSampled, "marker": "stale"}
	metricsCache.at = staleAt
	metricsCache.sampling = nil
	metricsCache.Unlock()
	t.Cleanup(func() {
		// Wait briefly for background refresh goroutine if still running.
		for i := 0; i < 40; i++ {
			metricsCache.Lock()
			busy := metricsCache.sampling != nil
			metricsCache.Unlock()
			if !busy {
				break
			}
			time.Sleep(25 * time.Millisecond)
		}
		metricsCache.Lock()
		metricsCache.value, metricsCache.at, metricsCache.sampling = prevVal, prevAt, prevSampling
		metricsCache.Unlock()
	})

	start := time.Now()
	rec := httptest.NewRecorder()
	a.systemMetrics(rec, httptest.NewRequest(http.MethodGet, "/api/v1/system-metrics", nil))
	elapsed := time.Since(start)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if elapsed > 50*time.Millisecond {
		t.Fatalf("stale-while-revalidate blocked for %v (want < 50ms)", elapsed)
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body["marker"] != "stale" {
		t.Fatalf("expected immediate stale response, got %v", body)
	}

	// Wait for background revalidation to populate a fresh sample.
	deadline := time.Now().Add(5 * time.Second)
	updated := false
	for time.Now().Before(deadline) {
		metricsCache.Lock()
		val := metricsCache.value
		metricsCache.Unlock()
		if val != nil && val["marker"] != "stale" {
			updated = true
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !updated {
		t.Fatal("background metrics revalidation did not update cache")
	}
}

func attachMockCaddyAdmin(t *testing.T, a *App) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte(`{"apps":{}}`))
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)
	a.adminURL = srv.URL
	a.adminListen = strings.TrimPrefix(srv.URL, "http://")
	a.setCaddyReady(true)
	a.caddyAdminUp.Store(true)
	t.Cleanup(func() {
		programOutput.Lock()
		if programOutput.writer != nil {
			_ = programOutput.writer.Close()
			programOutput.writer = nil
		}
		programOutput.Unlock()
	})
}

func TestHostVersionOptimisticLockingAndReturnValues(t *testing.T) {
	a := newApplyTestApp(t)
	a.masterKey = bytes.Repeat([]byte{9}, 32)
	if err := a.initListenerSites(); err != nil {
		t.Fatal(err)
	}
	attachMockCaddyAdmin(t, a)
	mux := http.NewServeMux()
	a.registerRoutes(mux)

	// Setup admin to get session + CSRF token.
	setupReq := httptest.NewRequest(http.MethodPost, "/api/v1/auth/setup", strings.NewReader(`{"username":"admin","password":"AdminPassword2026!"}`))
	setupReq.Header.Set("Content-Type", "application/json")
	setupReq.Header.Set("Origin", "http://example.com")
	setupRec := httptest.NewRecorder()
	mux.ServeHTTP(setupRec, setupReq)
	if setupRec.Code != http.StatusOK && setupRec.Code != http.StatusCreated {
		t.Fatalf("setup (%d): %s", setupRec.Code, setupRec.Body.String())
	}
	var cookie *http.Cookie
	for _, c := range setupRec.Result().Cookies() {
		if c.Name == "viya_session" {
			cookie = c
		}
	}
	if cookie == nil {
		t.Fatal("missing viya_session cookie")
	}
	meReq := httptest.NewRequest(http.MethodGet, "/api/v1/auth/me", nil)
	meReq.AddCookie(cookie)
	meRec := httptest.NewRecorder()
	mux.ServeHTTP(meRec, meReq)
	var me struct {
		CSRFToken string `json:"csrf_token"`
	}
	if err := json.Unmarshal(meRec.Body.Bytes(), &me); err != nil {
		t.Fatal(err)
	}

	call := func(method, path string, body any) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(body)
		req := httptest.NewRequest(method, path, bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "http://example.com")
		req.Header.Set("X-CSRF-Token", me.CSRFToken)
		req.AddCookie(cookie)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	// Create returns version == 1.
	rec := call(http.MethodPost, "/api/v1/proxy-hosts", map[string]any{
		"name":        "LockSite",
		"domain":      "lock.local",
		"listener_id": "http-main",
		"type":        "proxy",
		"upstream":    "http://127.0.0.1:18080",
		"enabled":     true,
		"tls_mode":    "none",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("createHost (%d): %s", rec.Code, rec.Body.String())
	}
	var created Host
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if created.Version != 1 {
		t.Fatalf("createHost version = %d, want 1", created.Version)
	}

	// Update with version 1 returns ok=true and version=2.
	created.Name = "LockSiteUpdated"
	rec = call(http.MethodPut, fmt.Sprintf("/api/v1/proxy-hosts/%d", created.ID), created)
	if rec.Code != http.StatusOK {
		t.Fatalf("updateHost (%d): %s", rec.Code, rec.Body.String())
	}
	var upd struct {
		OK      bool  `json:"ok"`
		Version int64 `json:"version"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &upd); err != nil {
		t.Fatal(err)
	}
	if !upd.OK || upd.Version != 2 {
		t.Fatalf("updateHost response = %+v, want ok=true version=2", upd)
	}

	// Stale version 1 must return 409.
	rec = call(http.MethodPut, fmt.Sprintf("/api/v1/proxy-hosts/%d", created.ID), created)
	if rec.Code != http.StatusConflict {
		t.Fatalf("stale updateHost status = %d, want 409 (%s)", rec.Code, rec.Body.String())
	}

	// PATCH enabled with stale version returns 409; with version 2 returns 200.
	rec = call(http.MethodPatch, fmt.Sprintf("/api/v1/proxy-hosts/%d/enabled", created.ID), map[string]any{"enabled": false, "version": 1})
	if rec.Code != http.StatusConflict {
		t.Fatalf("stale patch enabled = %d, want 409", rec.Code)
	}
	rec = call(http.MethodPatch, fmt.Sprintf("/api/v1/proxy-hosts/%d/enabled", created.ID), map[string]any{"enabled": false, "version": 2})
	if rec.Code != http.StatusOK {
		t.Fatalf("patch enabled v2 = %d: %s", rec.Code, rec.Body.String())
	}
}

func TestEncryptedConfigExportImportEdgeCases(t *testing.T) {
	a := newApplyTestApp(t)
	a.masterKey = bytes.Repeat([]byte{5}, 32)
	if err := a.initListenerSites(); err != nil {
		t.Fatal(err)
	}
	attachMockCaddyAdmin(t, a)
	_, err := a.db.Exec(`INSERT INTO proxy_hosts(name,domain,listener_id,type,upstream,enabled,tls_mode) VALUES('ExpSite','exp.local','http-main','proxy','http://127.0.0.1:8080',1,'none')`)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	a.registerRoutes(mux)

	setupReq := httptest.NewRequest(http.MethodPost, "/api/v1/auth/setup", strings.NewReader(`{"username":"admin","password":"AdminPassword2026!"}`))
	setupReq.Header.Set("Content-Type", "application/json")
	setupReq.Header.Set("Origin", "http://example.com")
	setupRec := httptest.NewRecorder()
	mux.ServeHTTP(setupRec, setupReq)
	var cookie *http.Cookie
	for _, c := range setupRec.Result().Cookies() {
		if c.Name == "viya_session" {
			cookie = c
		}
	}
	meReq := httptest.NewRequest(http.MethodGet, "/api/v1/auth/me", nil)
	meReq.AddCookie(cookie)
	meRec := httptest.NewRecorder()
	mux.ServeHTTP(meRec, meReq)
	var me struct {
		CSRFToken string `json:"csrf_token"`
	}
	_ = json.Unmarshal(meRec.Body.Bytes(), &me)

	call := func(path string, body any) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(body)
		req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "http://example.com")
		req.Header.Set("X-CSRF-Token", me.CSRFToken)
		req.AddCookie(cookie)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	// Use unprivileged ephemeral ports so listenerPortAvailable passes on non-root Linux CI.
	httpPort := freeLoopbackPort(t, "tcp")
	httpsPort := freeLoopbackPort(t, "tcp")
	if httpsPort == httpPort {
		httpsPort = freeLoopbackPort(t, "tcp")
	}
	listenersRaw, _ := json.Marshal([]WebListener{
		{ID: "http-main", Protocol: "http", Port: httpPort},
		{ID: "https-main", Protocol: "https", Port: httpsPort},
	})
	wlReq := httptest.NewRequest(http.MethodPut, "/api/v1/web-listeners", bytes.NewReader(listenersRaw))
	wlReq.Header.Set("Content-Type", "application/json")
	wlReq.Header.Set("Origin", "http://example.com")
	wlReq.Header.Set("X-CSRF-Token", me.CSRFToken)
	wlReq.AddCookie(cookie)
	wlRec := httptest.NewRecorder()
	mux.ServeHTTP(wlRec, wlReq)
	if wlRec.Code != http.StatusOK {
		t.Fatalf("saveWebListeners (%d): %s", wlRec.Code, wlRec.Body.String())
	}

	// Export with valid password.
	expRec := call("/api/v1/config/export", map[string]any{"password": "ExportPassword123!"})
	if expRec.Code != http.StatusOK {
		t.Fatalf("export (%d): %s", expRec.Code, expRec.Body.String())
	}
	var env configEnvelope
	if err := json.Unmarshal(expRec.Body.Bytes(), &env); err != nil {
		t.Fatal(err)
	}
	if !env.Encrypted {
		t.Fatal("expected encrypted export envelope")
	}

	// Wrong passphrase rejected (400).
	rec := call("/api/v1/config/import/inspect", map[string]any{"archive": env, "password": "WrongPassword123!"})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("wrong passphrase status = %d, want 400", rec.Code)
	}

	// Corrupted ciphertext rejected (400).
	corrupt := env
	if len(corrupt.Ciphertext) > 4 {
		b := append([]byte(nil), corrupt.Ciphertext...)
		b[len(b)/2] ^= 1
		corrupt.Ciphertext = b
	}
	rec = call("/api/v1/config/import/inspect", map[string]any{"archive": corrupt, "password": "ExportPassword123!"})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("corrupted ciphertext status = %d, want 400", rec.Code)
	}

	// Right passphrase inspect + confirm import succeeds.
	rec = call("/api/v1/config/import/inspect", map[string]any{"archive": env, "password": "ExportPassword123!"})
	if rec.Code != http.StatusOK {
		t.Fatalf("inspect valid (%d): %s", rec.Code, rec.Body.String())
	}
	rec = call("/api/v1/config/import", map[string]any{"archive": env, "password": "ExportPassword123!", "confirmed": true})
	if rec.Code != http.StatusOK {
		t.Fatalf("import valid (%d): %s", rec.Code, rec.Body.String())
	}
}

func TestLoginBruteForceLockoutAndRecovery(t *testing.T) {
	a := stabilityApp(t)
	a.ctx = context.Background()
	mux := http.NewServeMux()
	a.registerRoutes(mux)

	setupReq := httptest.NewRequest(http.MethodPost, "/api/v1/auth/setup", strings.NewReader(`{"username":"admin","password":"CorrectPassword123!"}`))
	setupReq.RemoteAddr = "198.51.100.10:12345"
	setupReq.Header.Set("Content-Type", "application/json")
	setupReq.Header.Set("Origin", "http://example.com")
	setupRec := httptest.NewRecorder()
	mux.ServeHTTP(setupRec, setupReq)
	if setupRec.Code != http.StatusOK && setupRec.Code != http.StatusCreated {
		t.Fatalf("setup (%d): %s", setupRec.Code, setupRec.Body.String())
	}

	login := func(ip, password string) int {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader(fmt.Sprintf(`{"username":"admin","password":%q}`, password)))
		req.RemoteAddr = ip + ":22222"
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "http://example.com")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec.Code
	}

	// Exhaust loginMaxAttempts from attacker IP.
	attackerIP := "203.0.113.55"
	for i := 0; i < loginMaxAttempts; i++ {
		if code := login(attackerIP, "WrongPassword!"); code != http.StatusUnauthorized {
			t.Fatalf("attempt %d: status=%d, want 401", i+1, code)
		}
	}
	// Next attempt must be locked out with 429.
	if code := login(attackerIP, "WrongPassword!"); code != http.StatusTooManyRequests {
		t.Fatalf("locked attempt status=%d, want 429", code)
	}
	// Different client IP can still authenticate cleanly.
	if code := login("198.51.100.20", "CorrectPassword123!"); code != http.StatusOK {
		t.Fatalf("other IP login status=%d, want 200", code)
	}
}
