package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

func locateRealCaddyBin(t *testing.T) string {
	t.Helper()
	if explicit := strings.TrimSpace(os.Getenv("VIYA_E2E_CADDY_BIN")); explicit != "" {
		if caddyBinaryAvailable(explicit) {
			return explicit
		}
		t.Fatalf("VIYA_E2E_CADDY_BIN=%q is not available", explicit)
	}
	candidates := []string{}
	if runtime.GOOS == "windows" {
		candidates = append(candidates, filepath.Join("..", "..", "bin", "caddy-preview.exe"))
	} else {
		candidates = append(candidates, filepath.Join("..", "..", "bin", "caddy"), "/opt/viya/bin/caddy")
	}
	for _, c := range candidates {
		if abs, err := filepath.Abs(c); err == nil && caddyBinaryAvailable(abs) {
			return abs
		}
	}
	t.Skip("no real Caddy binary available for data-plane E2E")
	return ""
}

func caddySupportsLayer4(caddyBin string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, caddyBin, "list-modules").Output()
	if err != nil {
		return false
	}
	return strings.Contains(string(out), "\nlayer4\n") || strings.HasPrefix(string(out), "layer4\n")
}

func freeLoopbackPort(t *testing.T, proto string) int {
	t.Helper()
	if proto == "udp" {
		addr, err := net.ResolveUDPAddr("udp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		conn, err := net.ListenUDP("udp", addr)
		if err != nil {
			t.Fatal(err)
		}
		port := conn.LocalAddr().(*net.UDPAddr).Port
		_ = conn.Close()
		return port
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port
}

func newRealE2EApp(t *testing.T) (app *App, mux *http.ServeMux, adminCookie *http.Cookie, csrf string, httpPort int, caddyBin string) {
	t.Helper()
	caddyBin = locateRealCaddyBin(t)
	dataDir := t.TempDir()
	dbPath := filepath.ToSlash(filepath.Join(dataDir, "viya.db"))
	dsn := "file:" + dbPath + "?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(4)
	t.Cleanup(func() { _ = db.Close() })
	if err := migrateSchema(db); err != nil {
		t.Fatal(err)
	}
	masterKey := make([]byte, 32)
	if _, err := rand.Read(masterKey); err != nil {
		t.Fatal(err)
	}
	adminPort := freeLoopbackPort(t, "tcp")
	httpPort = freeLoopbackPort(t, "tcp")
	httpsPort := freeLoopbackPort(t, "tcp")
	if httpsPort == httpPort {
		httpsPort = freeLoopbackPort(t, "tcp")
	}
	adminListen := "127.0.0.1:" + strconv.Itoa(adminPort)

	ctx, cancel := context.WithCancel(context.Background())
	app = &App{
		db:            db,
		adminURL:      "http://" + adminListen,
		adminListen:   adminListen,
		caddyBin:      caddyBin,
		caddyBaseBin:  caddyBin,
		caddyReloadCh: make(chan chan error, 1),
		caddyStopCh:   make(chan chan struct{}, 1),
		ctx:           ctx,
		masterKey:     masterKey,
		dataDir:       dataDir,
		failCounts:    make(map[string][]time.Time),
		certProgress:  make(map[string]certificateProgress),
		applyKick:     make(chan struct{}, 1),
	}
	if err := app.initListenerSites(); err != nil {
		t.Fatal(err)
	}
	if err := app.initTraffic(); err != nil {
		t.Fatal(err)
	}
	if err := app.initCertificateRequests(); err != nil {
		t.Fatal(err)
	}
	if err := ensureColumn(db, "ip_bans", "source", "TEXT NOT NULL DEFAULT 'auto'"); err != nil {
		t.Fatal(err)
	}
	if err := app.startCaddy(dataDir); err != nil {
		cancel()
		t.Fatalf("start real Caddy: %v", err)
	}
	t.Cleanup(func() {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = app.stopCaddySupervisor(stopCtx)
		stopCancel()
		cancel()
		programOutput.Lock()
		if programOutput.writer != nil {
			_ = programOutput.writer.Close()
			programOutput.writer = nil
		}
		programOutput.Unlock()
	})

	mux = http.NewServeMux()
	app.registerRoutes(mux)
	csrf = "e2e-csrf-token"
	adminCookie = insertTestSession(t, app, 1, "admin", roleAdmin, "e2e-admin-secret", csrf)

	listeners := []WebListener{
		{ID: "http-main", Protocol: "http", Port: httpPort},
		{ID: "https-main", Protocol: "https", Port: httpsPort},
	}
	body, _ := json.Marshal(listeners)
	req := httptest.NewRequest(http.MethodPut, "/api/v1/web-listeners", bytes.NewReader(body))
	req.Header.Set("Origin", "http://example.com")
	req.Header.Set("X-CSRF-Token", csrf)
	req.AddCookie(adminCookie)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("saveWebListeners failed (%d): %s", rec.Code, rec.Body.String())
	}
	return app, mux, adminCookie, csrf, httpPort, caddyBin
}

func TestE2ERealCaddyDataPlane(t *testing.T) {
	app, mux, adminCookie, csrf, httpPort, caddyBin := newRealE2EApp(t)
	_ = app

	apiCall := func(method, target string, payload any) *httptest.ResponseRecorder {
		t.Helper()
		var r io.Reader
		if payload != nil {
			b, err := json.Marshal(payload)
			if err != nil {
				t.Fatal(err)
			}
			r = bytes.NewReader(b)
		}
		req := httptest.NewRequest(method, target, r)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "http://example.com")
		req.Header.Set("X-CSRF-Token", csrf)
		req.AddCookie(adminCookie)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	proxyDo := func(host, path, method string, body io.Reader, hdrs map[string]string) (*http.Response, string) {
		t.Helper()
		client := &http.Client{Timeout: 5 * time.Second}
		req, err := http.NewRequest(method, fmt.Sprintf("http://127.0.0.1:%d%s", httpPort, path), body)
		if err != nil {
			t.Fatal(err)
		}
		req.Host = host
		for k, v := range hdrs {
			req.Header.Set(k, v)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("proxy %s %s (Host=%s): %v", method, path, host, err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp, string(b)
	}

	// Upstream HTTP server (echo path/header, SSE, body size).
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/sse":
			w.Header().Set("Content-Type", "text/event-stream")
			w.Header().Set("Cache-Control", "no-cache")
			f, _ := w.(http.Flusher)
			_, _ = w.Write([]byte("data: chunk1\n\n"))
			if f != nil {
				f.Flush()
			}
			_, _ = w.Write([]byte("data: chunk2\n\n"))
			if f != nil {
				f.Flush()
			}
		default:
			raw, _ := io.ReadAll(r.Body)
			_, _ = fmt.Fprintf(w, "path=%s host=%s custom=%s body=%d", r.URL.Path, r.Host, r.Header.Get("X-Viya-Custom"), len(raw))
		}
	}))
	defer upstream.Close()
	upstreamAddr := upstream.URL

	// Self-signed HTTPS upstream.
	tlsUpstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("tls-upstream-ok"))
	}))
	defer tlsUpstream.Close()

	// 1. Reverse proxy: Host forwarding, strip_prefix, custom_headers, security headers, max_body_bytes, SSE.
	t.Run("reverse_proxy_features", func(t *testing.T) {
		rec := apiCall(http.MethodPost, "/api/v1/proxy-hosts", map[string]any{
			"name":            "ProxyE2E",
			"domain":          "proxy.local",
			"listener_id":     "http-main",
			"type":            "proxy",
			"upstream":        upstreamAddr,
			"enabled":         true,
			"tls_mode":        "none",
			"path":            "/api",
			"strip_prefix":    true,
			"streaming":       true,
			"max_body_bytes":  64,
			"custom_headers":  map[string]string{"X-Viya-Custom": "yes"},
			"security_headers": map[string]any{"enabled": true, "nosniff": true, "frame_options": "DENY"},
		})
		if rec.Code != http.StatusCreated && rec.Code != http.StatusOK {
			t.Fatalf("create proxy host (%d): %s", rec.Code, rec.Body.String())
		}
		var created Host
		_ = json.Unmarshal(rec.Body.Bytes(), &created)
		if created.Version == 0 {
			created.Version = 1
		}

		resp, body := proxyDo("proxy.local", "/api/echo", http.MethodGet, nil, nil)
		if resp.StatusCode != 200 || !strings.Contains(body, "path=/echo") || !strings.Contains(body, "custom=yes") {
			t.Fatalf("strip_prefix/custom_header proxy = %d %q", resp.StatusCode, body)
		}
		if resp.Header.Get("X-Content-Type-Options") != "nosniff" || resp.Header.Get("X-Frame-Options") != "DENY" {
			t.Fatalf("missing expected security headers: %v", resp.Header)
		}

		// Oversize body -> 413.
		resp, _ = proxyDo("proxy.local", "/api/upload", http.MethodPost, strings.NewReader(strings.Repeat("x", 512)), nil)
		if resp.StatusCode != http.StatusRequestEntityTooLarge {
			t.Fatalf("oversize body status = %d, want 413", resp.StatusCode)
		}

		// SSE streaming.
		client := &http.Client{Timeout: 5 * time.Second}
		sseReq, _ := http.NewRequest(http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/api/sse", httpPort), nil)
		sseReq.Host = "proxy.local"
		sseResp, err := client.Do(sseReq)
		if err != nil {
			t.Fatal(err)
		}
		scanner := bufio.NewScanner(sseResp.Body)
		var chunks []string
		for scanner.Scan() {
			if strings.HasPrefix(scanner.Text(), "data: ") {
				chunks = append(chunks, scanner.Text())
			}
		}
		_ = sseResp.Body.Close()
		if len(chunks) != 2 || chunks[0] != "data: chunk1" || chunks[1] != "data: chunk2" {
			t.Fatalf("SSE chunks = %v", chunks)
		}

		// Basic auth + maintenance toggle.
		created.BasicAuthEnabled = true
		created.BasicAuthUser = "alice"
		created.BasicAuthPassword = "SecretPassword!"
		rec = apiCall(http.MethodPut, fmt.Sprintf("/api/v1/proxy-hosts/%d", created.ID), created)
		if rec.Code != 200 {
			t.Fatalf("update basic auth (%d): %s", rec.Code, rec.Body.String())
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &created)
		created.Version = 2
		resp, _ = proxyDo("proxy.local", "/api/echo", http.MethodGet, nil, nil)
		if resp.StatusCode != 401 {
			t.Fatalf("basic auth missing creds = %d, want 401", resp.StatusCode)
		}
		authReq, _ := http.NewRequest(http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/api/echo", httpPort), nil)
		authReq.Host = "proxy.local"
		authReq.SetBasicAuth("alice", "SecretPassword!")
		authResp, err := client.Do(authReq)
		if err != nil {
			t.Fatal(err)
		}
		_ = authResp.Body.Close()
		if authResp.StatusCode != 200 {
			t.Fatalf("basic auth valid creds = %d, want 200", authResp.StatusCode)
		}

		// Maintenance mode -> 503.
		created.BasicAuthEnabled = false
		created.Maintenance = true
		created.MaintenanceMessage = "upgrading"
		rec = apiCall(http.MethodPut, fmt.Sprintf("/api/v1/proxy-hosts/%d", created.ID), created)
		if rec.Code != 200 {
			t.Fatalf("enable maintenance (%d): %s", rec.Code, rec.Body.String())
		}
		resp, body = proxyDo("proxy.local", "/api/echo", http.MethodGet, nil, nil)
		if resp.StatusCode != 503 || !strings.Contains(body, "upgrading") {
			t.Fatalf("maintenance response = %d %q", resp.StatusCode, body)
		}

		// Self-signed HTTPS upstream with skip TLS verify.
		rec = apiCall(http.MethodPost, "/api/v1/proxy-hosts", map[string]any{
			"name":                     "TLSUpstreamE2E",
			"domain":                   "tls-up.local",
			"listener_id":              "http-main",
			"type":                     "proxy",
			"upstream":                 tlsUpstream.URL,
			"enabled":                  true,
			"tls_mode":                 "none",
			"upstream_skip_tls_verify": true,
		})
		if rec.Code != http.StatusCreated && rec.Code != http.StatusOK {
			t.Fatalf("create tls-up host (%d): %s", rec.Code, rec.Body.String())
		}
		resp, body = proxyDo("tls-up.local", "/", http.MethodGet, nil, nil)
		if resp.StatusCode != 200 || body != "tls-upstream-ok" {
			t.Fatalf("self-signed HTTPS upstream = %d %q", resp.StatusCode, body)
		}
	})

	// 2. Static site + file upload + SPA fallback + traversal guard + IP ban.
	t.Run("static_files_traversal_and_ip_ban", func(t *testing.T) {
		rec := apiCall(http.MethodPost, "/api/v1/proxy-hosts", map[string]any{
			"name":         "StaticE2E",
			"domain":       "static.local",
			"listener_id":  "http-main",
			"type":         "static",
			"enabled":      true,
			"tls_mode":     "none",
			"spa_fallback": true,
		})
		if rec.Code != http.StatusCreated && rec.Code != http.StatusOK {
			t.Fatalf("create static host (%d): %s", rec.Code, rec.Body.String())
		}
		var site Host
		_ = json.Unmarshal(rec.Body.Bytes(), &site)

		upload := func(filename, content string) int {
			var buf bytes.Buffer
			mw := multipart.NewWriter(&buf)
			fw, err := mw.CreateFormFile("files", filename)
			if err != nil {
				t.Fatal(err)
			}
			_, _ = fw.Write([]byte(content))
			_ = mw.WriteField("paths", filename)
			_ = mw.Close()
			req := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/v1/proxy-hosts/%d/files/upload?overwrite=replace", site.ID), &buf)
			req.Header.Set("Content-Type", mw.FormDataContentType())
			req.Header.Set("Origin", "http://example.com")
			req.Header.Set("X-CSRF-Token", csrf)
			req.AddCookie(adminCookie)
			r := httptest.NewRecorder()
			mux.ServeHTTP(r, req)
			return r.Code
		}
		if code := upload("index.html", "<html>spa-home</html>"); code != 200 && code != 201 {
			t.Fatalf("upload index.html status = %d", code)
		}
		if code := upload("hello.txt", "hello-viya"); code != 200 && code != 201 {
			t.Fatalf("upload hello.txt status = %d", code)
		}
		if code := upload("../evil.txt", "boom"); code == 200 || code == 201 {
			t.Fatal("path traversal upload must be rejected")
		}

		resp, body := proxyDo("static.local", "/hello.txt", http.MethodGet, nil, nil)
		if resp.StatusCode != 200 || body != "hello-viya" {
			t.Fatalf("static hello.txt = %d %q", resp.StatusCode, body)
		}
		resp, body = proxyDo("static.local", "/client/route", http.MethodGet, nil, nil)
		if resp.StatusCode != 200 || !strings.Contains(body, "spa-home") {
			t.Fatalf("SPA fallback = %d %q", resp.StatusCode, body)
		}

		// IP ban loopback without confirm_risk -> 409; with confirm_risk -> 201 and Caddy blocks 403.
		selfBanReq := httptest.NewRequest(http.MethodPost, "/api/v1/ip-bans", strings.NewReader(`{"domain":"static.local","ip":"127.0.0.1","reason":"e2e-block"}`))
		selfBanReq.RemoteAddr = "127.0.0.1:12345"
		selfBanReq.Header.Set("Content-Type", "application/json")
		selfBanReq.Header.Set("Origin", "http://example.com")
		selfBanReq.Header.Set("X-CSRF-Token", csrf)
		selfBanReq.AddCookie(adminCookie)
		rec = httptest.NewRecorder()
		mux.ServeHTTP(rec, selfBanReq)
		if rec.Code != http.StatusConflict {
			t.Fatalf("self-ban without confirm_risk = %d, want 409", rec.Code)
		}
		rec = apiCall(http.MethodPost, "/api/v1/ip-bans", map[string]any{
			"domain":       "static.local",
			"ip":           "127.0.0.1",
			"reason":       "e2e-block",
			"confirm_risk": true,
		})
		if rec.Code != http.StatusCreated && rec.Code != http.StatusOK {
			t.Fatalf("create IP ban (%d): %s", rec.Code, rec.Body.String())
		}
		var ban IPBan
		_ = json.Unmarshal(rec.Body.Bytes(), &ban)
		resp, _ = proxyDo("static.local", "/hello.txt", http.MethodGet, nil, nil)
		if resp.StatusCode != 403 {
			t.Fatalf("banned IP status = %d, want 403", resp.StatusCode)
		}
		rec = apiCall(http.MethodDelete, fmt.Sprintf("/api/v1/ip-bans/%d", ban.ID), nil)
		if rec.Code != 200 && rec.Code != 204 {
			t.Fatalf("delete IP ban (%d): %s", rec.Code, rec.Body.String())
		}
		resp, body = proxyDo("static.local", "/hello.txt", http.MethodGet, nil, nil)
		if resp.StatusCode != 200 || body != "hello-viya" {
			t.Fatalf("unbanned IP = %d %q", resp.StatusCode, body)
		}
	})

	// 3. Config checkpoint rollback restores previous serving state.
	// Note: runs before layer4_tcp_udp_forwarding because upstream
	// github.com/mholt/caddy-l4@v0.1.2/layer4/server.go:156 can nil-deref
	// panic on Windows during a subsequent UDP reload (Linux passes in any order).
	t.Run("config_checkpoint_rollback", func(t *testing.T) {
		rec := apiCall(http.MethodPost, "/api/v1/proxy-hosts", map[string]any{
			"name":            "RollbackSite",
			"domain":          "rb.local",
			"listener_id":     "http-main",
			"type":            "redirect",
			"redirect_target": "https://before.example.com",
			"redirect_status": 302,
			"enabled":         true,
			"tls_mode":        "none",
		})
		if rec.Code != http.StatusCreated && rec.Code != http.StatusOK {
			t.Fatalf("create rollback site (%d): %s", rec.Code, rec.Body.String())
		}
		var site Host
		_ = json.Unmarshal(rec.Body.Bytes(), &site)
		if site.Version != 1 {
			t.Fatalf("create rollback site version = %d, want 1", site.Version)
		}

		site.RedirectTarget = "https://after.example.com"
		rec = apiCall(http.MethodPut, fmt.Sprintf("/api/v1/proxy-hosts/%d", site.ID), site)
		if rec.Code != 200 {
			t.Fatalf("update rollback site (%d): %s (caddyReady=%v caddyPID=%d)", rec.Code, rec.Body.String(), app.isCaddyReady(), app.caddyPID.Load())
		}

		client := &http.Client{Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		checkLoc := func() string {
			req, _ := http.NewRequest(http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/", httpPort), nil)
			req.Host = "rb.local"
			resp, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			_ = resp.Body.Close()
			return resp.Header.Get("Location")
		}
		if loc := checkLoc(); !strings.Contains(loc, "after.example.com") {
			t.Fatalf("before rollback Location = %q", loc)
		}
		rec = apiCall(http.MethodPost, "/api/v1/config/rollback", map[string]any{"confirmed": true})
		if rec.Code != 200 {
			t.Fatalf("rollback failed (%d): %s", rec.Code, rec.Body.String())
		}
		if loc := checkLoc(); !strings.Contains(loc, "before.example.com") {
			t.Fatalf("after rollback Location = %q, want before.example.com", loc)
		}
	})

	// 4. Layer 4 TCP & UDP echo forwarding (when Caddy includes layer4).
	t.Run("layer4_tcp_udp_forwarding", func(t *testing.T) {
		if !caddySupportsLayer4(caddyBin) {
			t.Skip("Caddy binary does not include layer4 module")
		}
		tcpLN, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer tcpLN.Close()
		go func() {
			for {
				c, err := tcpLN.Accept()
				if err != nil {
					return
				}
				go func(conn net.Conn) {
					defer conn.Close()
					_, _ = io.Copy(conn, conn)
				}(c)
			}
		}()
		udpAddr, err := net.ResolveUDPAddr("udp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		udpConn, err := net.ListenUDP("udp", udpAddr)
		if err != nil {
			t.Fatal(err)
		}
		defer udpConn.Close()
		go func() {
			buf := make([]byte, 1024)
			for {
				n, peer, err := udpConn.ReadFromUDP(buf)
				if err != nil {
					return
				}
				_, _ = udpConn.WriteToUDP(buf[:n], peer)
			}
		}()

		l4Port := freeLoopbackPort(t, "tcp")
		rec := apiCall(http.MethodPost, "/api/v1/layer4-rules", map[string]any{
			"name":             "EchoTCP",
			"listen_address":   "127.0.0.1",
			"listen_port":      l4Port,
			"upstream_address": tcpLN.Addr().String(),
			"protocol":         "tcp",
			"enabled":          true,
		})
		if rec.Code != http.StatusCreated && rec.Code != http.StatusOK {
			t.Fatalf("create TCP L4 rule (%d): %s", rec.Code, rec.Body.String())
		}
		rec = apiCall(http.MethodPost, "/api/v1/layer4-rules", map[string]any{
			"name":             "EchoUDP",
			"listen_address":   "127.0.0.1",
			"listen_port":      l4Port,
			"upstream_address": udpConn.LocalAddr().String(),
			"protocol":         "udp",
			"enabled":          true,
		})
		if rec.Code != http.StatusCreated && rec.Code != http.StatusOK {
			t.Fatalf("create UDP L4 rule (%d): %s", rec.Code, rec.Body.String())
		}

		// TCP echo check.
		tc, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", l4Port), 3*time.Second)
		if err != nil {
			t.Fatalf("TCP dial L4: %v", err)
		}
		_, _ = tc.Write([]byte("ping-tcp"))
		_ = tc.SetReadDeadline(time.Now().Add(3 * time.Second))
		buf := make([]byte, 64)
		n, err := tc.Read(buf)
		_ = tc.Close()
		if err != nil || string(buf[:n]) != "ping-tcp" {
			t.Fatalf("TCP echo = %q err=%v", string(buf[:n]), err)
		}

		// UDP echo check.
		uc, err := net.DialTimeout("udp", fmt.Sprintf("127.0.0.1:%d", l4Port), 3*time.Second)
		if err != nil {
			t.Fatalf("UDP dial L4: %v", err)
		}
		_, _ = uc.Write([]byte("ping-udp"))
		_ = uc.SetReadDeadline(time.Now().Add(3 * time.Second))
		n, err = uc.Read(buf)
		_ = uc.Close()
		if err != nil || string(buf[:n]) != "ping-udp" {
			t.Fatalf("UDP echo = %q err=%v", string(buf[:n]), err)
		}
	})
}
