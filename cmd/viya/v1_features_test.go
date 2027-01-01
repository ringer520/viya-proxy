package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"io"
	"math/big"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAlertChannelsAllTypesAndLegacyMigration(t *testing.T) {
	a := stabilityApp(t)
	// Legacy single webhook migrates seamlessly on read.
	legacy, _ := json.Marshal(alertConfig{Enabled: true, WebhookURL: "https://example.com/hook", NotifyRecovery: true})
	if _, err := a.db.Exec(`INSERT INTO panel_settings(key,value) VALUES(?,?)`, alertSettingsKey, string(legacy)); err != nil {
		t.Fatal(err)
	}
	channels := a.loadAlertChannels()
	if len(channels) != 1 || channels[0].Type != "webhook" || channels[0].Config["url"] != "https://example.com/hook" {
		t.Fatalf("unexpected migrated channels: %+v", channels)
	}

	// Verify request builders for all 9 channel types.
	at := int64(1700000000)
	cases := []alertChannel{
		{Type: "webhook", Config: map[string]string{"url": "https://example.com/hook"}},
		{Type: "feishu", Config: map[string]string{"webhook_url": "https://open.feishu.cn/hook", "secret": "s1"}},
		{Type: "dingtalk", Config: map[string]string{"webhook_url": "https://oapi.dingtalk.com/robot/send?access_token=t1", "secret": "s2"}},
		{Type: "wecom", Config: map[string]string{"webhook_url": "https://qyapi.weixin.qq.com/hook"}},
		{Type: "telegram", Config: map[string]string{"bot_token": "123:abc", "chat_id": "-1001"}},
		{Type: "discord", Config: map[string]string{"webhook_url": "https://discord.com/api/webhooks/1/a"}},
		{Type: "bark", Config: map[string]string{"server_url": "https://api.day.app", "device_key": "dev1"}},
		{Type: "ntfy", Config: map[string]string{"url": "https://ntfy.sh/topic", "token": "tk1"}},
		{Type: "gotify", Config: map[string]string{"server_url": "https://gotify.example.com", "app_token": "gt1"}},
	}
	for _, ch := range cases {
		req, err := buildChannelRequest(context.Background(), ch, "upstream_down:a.com", "Alert", "Detail", at)
		if err != nil {
			t.Fatalf("buildChannelRequest(%s) error: %v", ch.Type, err)
		}
		if req.Method != http.MethodPost {
			t.Fatalf("%s expected POST, got %s", ch.Type, req.Method)
		}
		raw, _ := io.ReadAll(req.Body)
		if len(raw) == 0 {
			t.Fatalf("%s produced empty body", ch.Type)
		}
		if ch.Type == "dingtalk" && (!strings.Contains(req.URL.RawQuery, "timestamp=") || !strings.Contains(req.URL.RawQuery, "sign=")) {
			t.Fatalf("dingtalk missing signature query: %s", req.URL.RawQuery)
		}
		if ch.Type == "feishu" && !strings.Contains(string(raw), `"sign"`) {
			t.Fatalf("feishu missing sign field: %s", string(raw))
		}
		if ch.Type == "ntfy" && req.Header.Get("Authorization") != "Bearer tk1" {
			t.Fatalf("ntfy missing bearer header: %q", req.Header.Get("Authorization"))
		}
	}

	// Secret preservation & viewer redaction via HTTP handlers.
	var received bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received = true
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	saveBody := map[string]any{
		"channels": []map[string]any{
			{
				"id":              "ch-test-1",
				"name":            "Feishu Ops",
				"type":            "feishu",
				"enabled":         true,
				"notify_recovery": true,
				"events":          []string{"upstream"},
				"config":          map[string]string{"webhook_url": srv.URL, "secret": "top-secret"},
			},
		},
	}
	rawSave, _ := json.Marshal(saveBody)
	rec := httptest.NewRecorder()
	a.updateAlertSettings(rec, httptest.NewRequest("PUT", "/api/v1/alert-settings", bytes.NewReader(rawSave)))
	if rec.Code != 200 {
		t.Fatalf("updateAlertSettings returned %d: %s", rec.Code, rec.Body.String())
	}

	// Blank secret on update preserves existing secret.
	saveBody["channels"].([]map[string]any)[0]["config"].(map[string]string)["secret"] = ""
	rawSave2, _ := json.Marshal(saveBody)
	rec2 := httptest.NewRecorder()
	a.updateAlertSettings(rec2, httptest.NewRequest("PUT", "/api/v1/alert-settings", bytes.NewReader(rawSave2)))
	if rec2.Code != 200 {
		t.Fatalf("updateAlertSettings blank secret returned %d: %s", rec2.Code, rec2.Body.String())
	}
	stored := a.loadAlertChannels()
	if len(stored) != 1 || stored[0].Config["secret"] != "top-secret" {
		t.Fatalf("expected secret preserved, got: %+v", stored)
	}

	// Viewer GET redacts URL and omits secret.
	viewerCtx := context.WithValue(context.Background(), sessionContextKey{}, sessionContext{username: "viewer", role: roleViewer})
	recGet := httptest.NewRecorder()
	a.getAlertSettings(recGet, httptest.NewRequest("GET", "/api/v1/alert-settings", nil).WithContext(viewerCtx))
	if recGet.Code != 200 {
		t.Fatalf("getAlertSettings returned %d", recGet.Code)
	}
	if strings.Contains(recGet.Body.String(), "top-secret") {
		t.Fatalf("secret leaked in GET response: %s", recGet.Body.String())
	}

	// Test endpoint delivers message synchronously.
	recTest := httptest.NewRecorder()
	a.testAlertSettings(recTest, httptest.NewRequest("POST", "/api/v1/alert-settings/test", strings.NewReader(`{"channel_id":"ch-test-1"}`)))
	if recTest.Code != 200 || !received {
		t.Fatalf("testAlertSettings failed: code=%d received=%v body=%s", recTest.Code, received, recTest.Body.String())
	}
}

func TestLayer4ProxyProtocolValidationAndCompile(t *testing.T) {
	// Reject PROXY Protocol on UDP / both.
	r := Layer4Rule{ListenAddress: "0.0.0.0", ListenPort: 2222, Upstream: "127.0.0.1:22", Protocol: "udp", ProxyProtocol: "v2"}
	if err := validateLayer4Rule(&r); err == nil {
		t.Fatal("expected error for PROXY Protocol on UDP")
	}
	r.Protocol = "both"
	if err := validateLayer4Rule(&r); err == nil {
		t.Fatal("expected error for PROXY Protocol on both")
	}
	r.Protocol = "tcp"
	r.ProxyProtocol = "v3"
	if err := validateLayer4Rule(&r); err == nil {
		t.Fatal("expected error for invalid PROXY Protocol version")
	}
	r.ProxyProtocol = "V2"
	if err := validateLayer4Rule(&r); err != nil || r.ProxyProtocol != "v2" {
		t.Fatalf("expected valid normalized v2, got %q err=%v", r.ProxyProtocol, err)
	}

	a := stabilityApp(t)
	if err := a.initListenerSites(); err != nil {
		t.Fatal(err)
	}
	if err := a.initCertificateRequests(); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`INSERT INTO layer4_rules(name,listen_address,listen_port,upstream,protocol,proxy_protocol,enabled) VALUES('ssh','0.0.0.0',2222,'127.0.0.1:22','tcp','v2',1)`); err != nil {
		t.Fatal(err)
	}
	raw, err := a.compileConfig(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"proxy_protocol":"v2"`) {
		t.Fatalf("compiled config missing proxy_protocol v2: %s", string(raw))
	}
}

func TestNewDNSProvidersValidationAndInstantiation(t *testing.T) {
	a := stabilityApp(t)
	cases := []struct {
		typ   string
		creds map[string]string
	}{
		{"huaweicloud", map[string]string{"access_key_id": "hwak", "secret_access_key": "hwsk", "region_id": ""}},
		{"duckdns", map[string]string{"api_token": "duck-tok"}},
		{"porkbun", map[string]string{"api_key": "pk1", "api_secret_key": "sk1"}},
		{"hetzner", map[string]string{"api_token": "hz-tok"}},
	}
	for _, tc := range cases {
		in := dnsProviderInput{Name: "test-" + tc.typ, Provider: tc.typ, Credentials: tc.creds}
		if err := validateDNSProvider(&in); err != nil {
			t.Fatalf("validateDNSProvider(%s) failed: %v", tc.typ, err)
		}
		res, err := a.db.Exec(`INSERT INTO dns_providers(name,provider_type,credentials_ciphertext,credentials_nonce) VALUES(?,?,x'',x'')`, in.Name, in.Provider)
		if err != nil {
			t.Fatal(err)
		}
		id, _ := res.LastInsertId()
		loader := func(context.Context, int64) (string, map[string]string, error) {
			return tc.typ, tc.creds, nil
		}
		if _, err := providerFor(context.Background(), loader, id); err != nil {
			t.Fatalf("providerFor(%s) failed: %v", tc.typ, err)
		}
	}
}

func TestInternalCARootCertDownloadAndKeyRejection(t *testing.T) {
	a := stabilityApp(t)
	caDir := filepath.Join(a.dataDir, ".local", "share", "caddy", "pki", "authorities", "local")
	if err := os.MkdirAll(caDir, 0700); err != nil {
		t.Fatal(err)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(42),
		Subject:      pkix.Name{CommonName: "Viya Test Root CA"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		IsCA:         true,
		KeyUsage:     x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	rootPath := filepath.Join(caDir, "root.crt")
	if err := os.WriteFile(rootPath, certPEM, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_DATA_HOME", filepath.Join(a.dataDir, ".local", "share"))

	rec := httptest.NewRecorder()
	a.getInternalCAInfo(rec, httptest.NewRequest("GET", "/api/v1/certificates/internal-ca", nil))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"available":true`) || !strings.Contains(rec.Body.String(), "Viya Test Root CA") {
		t.Fatalf("unexpected internal CA info: %d %s", rec.Code, rec.Body.String())
	}
	dl := httptest.NewRecorder()
	a.downloadInternalCARootCert(dl, httptest.NewRequest("GET", "/api/v1/certificates/internal-ca/root.crt", nil))
	if dl.Code != 200 || !strings.Contains(dl.Body.String(), "BEGIN CERTIFICATE") {
		t.Fatalf("unexpected download: %d %s", dl.Code, dl.Body.String())
	}

	// Refuse any file containing a private key block.
	keyBytes, _ := x509.MarshalECPrivateKey(key)
	combined := append(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyBytes}), certPEM...)
	if err := os.WriteFile(rootPath, combined, 0600); err != nil {
		t.Fatal(err)
	}
	dlBad := httptest.NewRecorder()
	a.downloadInternalCARootCert(dlBad, httptest.NewRequest("GET", "/api/v1/certificates/internal-ca/root.crt", nil))
	if dlBad.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when file contains private key, got %d", dlBad.Code)
	}
}

func TestEffectiveConfigRedactionAndBackupDiff(t *testing.T) {
	a := stabilityApp(t)
	a.masterKey = make([]byte, 32)
	_, _ = rand.Read(a.masterKey)
	if err := a.initListenerSites(); err != nil {
		t.Fatal(err)
	}
	if err := a.initCertificateRequests(); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`INSERT INTO proxy_hosts(domain,upstream,enabled,basic_auth_user,basic_auth_hash,listener_id) VALUES('a.example.com','http://127.0.0.1:8080',1,'admin','$2a$10$supersecrethashvalue', 'https-main')`); err != nil {
		t.Fatal(err)
	}
	raw, err := a.compileConfig(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := a.saveCheckpoint(context.Background(), raw); err != nil {
		t.Fatal(err)
	}
	// Preview redacts Basic Auth password hash.
	rec := httptest.NewRecorder()
	a.effectiveConfigPreview(rec, httptest.NewRequest("GET", "/api/v1/config/effective", nil))
	if rec.Code != 200 {
		t.Fatalf("effectiveConfigPreview returned %d: %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "supersecrethashvalue") {
		t.Fatalf("basic auth hash leaked in effective config preview: %s", rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "[REDACTED]") {
		t.Fatalf("expected [REDACTED] placeholder in preview: %s", rec.Body.String())
	}

	// Mutate live config and diff against checkpoint.
	if _, err := a.db.Exec(`UPDATE proxy_hosts SET upstream='http://127.0.0.1:9090' WHERE domain='a.example.com'`); err != nil {
		t.Fatal(err)
	}
	reqDiff := httptest.NewRequest("GET", "/api/v1/config/backups/current/diff", nil)
	reqDiff.SetPathValue("name", "current")
	recDiff := httptest.NewRecorder()
	a.diffRecoveryBackup(recDiff, reqDiff)
	if recDiff.Code != 200 {
		t.Fatalf("diffRecoveryBackup returned %d: %s", recDiff.Code, recDiff.Body.String())
	}
	if !strings.Contains(recDiff.Body.String(), `"has_changes":true`) || !strings.Contains(recDiff.Body.String(), `"modified":1`) {
		t.Fatalf("unexpected diff response: %s", recDiff.Body.String())
	}
}

func TestScopedAPITokensAndPrometheusMetrics(t *testing.T) {
	app, mux := newRBACTestApp(t)
	adminCookie := insertTestSession(t, app, 1, "admin", roleAdmin, "tok-admin-sec", "tok-admin-csrf")

	// Create a read:metrics token as admin session.
	req := httptest.NewRequest("POST", "/api/v1/api-tokens", strings.NewReader(`{"name":"prom","scopes":["read:metrics"],"expires_in_days":30}`))
	req.AddCookie(adminCookie)
	req.Header.Set("X-CSRF-Token", "tok-admin-csrf")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != 201 {
		t.Fatalf("create token failed: %d %s", rec.Code, rec.Body.String())
	}
	var created struct {
		Token  string         `json:"token"`
		Record apiTokenRecord `json:"record"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(created.Token, "viya_") {
		t.Fatalf("unexpected token format: %q", created.Token)
	}

	// Token can read /api/v1/metrics without CSRF/Origin.
	mReq := httptest.NewRequest("GET", "/api/v1/metrics", nil)
	mReq.Header.Set("Authorization", "Bearer "+created.Token)
	mRec := httptest.NewRecorder()
	mux.ServeHTTP(mRec, mReq)
	if mRec.Code != 200 || !strings.Contains(mRec.Body.String(), "viya_up 1") {
		t.Fatalf("metrics failed: %d %s", mRec.Code, mRec.Body.String())
	}

	// Token CANNOT mutate bans or manage tokens or read proxy-hosts.
	for _, tc := range []struct{ method, path string }{
		{"POST", "/api/v1/ip-bans"},
		{"GET", "/api/v1/proxy-hosts"},
		{"GET", "/api/v1/api-tokens"},
	} {
		fReq := httptest.NewRequest(tc.method, tc.path, nil)
		fReq.Header.Set("Authorization", "Bearer "+created.Token)
		fRec := httptest.NewRecorder()
		mux.ServeHTTP(fRec, fReq)
		if fRec.Code != http.StatusForbidden {
			t.Fatalf("expected 403 for %s %s with read:metrics token, got %d", tc.method, tc.path, fRec.Code)
		}
	}

	// Revoke token -> subsequent request gets 401.
	dReq := httptest.NewRequest("DELETE", "/api/v1/api-tokens/"+strings.TrimSpace(string(rune('0'+created.Record.ID))), nil)
	dReq.AddCookie(adminCookie)
	dReq.Header.Set("X-CSRF-Token", "tok-admin-csrf")
	dRec := httptest.NewRecorder()
	mux.ServeHTTP(dRec, dReq)
	if dRec.Code != 204 {
		t.Fatalf("revoke failed: %d %s", dRec.Code, dRec.Body.String())
	}
	mReq2 := httptest.NewRequest("GET", "/api/v1/metrics", nil)
	mReq2.Header.Set("Authorization", "Bearer "+created.Token)
	mRec2 := httptest.NewRecorder()
	mux.ServeHTTP(mRec2, mReq2)
	if mRec2.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 after revocation, got %d", mRec2.Code)
	}
}

func TestOfflineUploadHelpersAndSHACheck(t *testing.T) {
	if _, err := validateOptionalSHA256("not-a-sha"); err == nil {
		t.Fatal("expected error for invalid sha256")
	}
	good := strings.Repeat("a", 64)
	if got, err := validateOptionalSHA256(strings.ToUpper(good)); err != nil || got != good {
		t.Fatalf("expected normalized sha256, got %q err=%v", got, err)
	}

	// Build a minimal tar.gz containing ENGINE_VERSION + fake caddy binary.
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, content := range map[string][]byte{
		"viya-caddy-linux-amd64/ENGINE_VERSION":    []byte("caddy-v2.11.7-r2\n"),
		"viya-caddy-linux-amd64/caddy-linux-amd64": []byte("fake-caddy-bytes"),
	} {
		_ = tw.WriteHeader(&tar.Header{Name: name, Mode: 0755, Size: int64(len(content)), Typeflag: tar.TypeReg})
		_, _ = tw.Write(content)
	}
	_ = tw.Close()
	_ = gz.Close()

	dir := t.TempDir()
	archivePath := filepath.Join(dir, "caddy.tar.gz")
	if err := os.WriteFile(archivePath, buf.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	binPath, tag, err := extractCaddyArchiveWithTag(archivePath, dir)
	if err != nil {
		t.Fatal(err)
	}
	if tag != "caddy-v2.11.7-r2" || filepath.Base(binPath) != "caddy-new" {
		t.Fatalf("unexpected extraction: bin=%s tag=%s", binPath, tag)
	}

	// Mismatched SHA-256 rejected by uploadCaddyEngineHandler.
	a := stabilityApp(t)
	oldManage := caddyEngineCanManageFn
	caddyEngineCanManageFn = func() bool { return true }
	defer func() { caddyEngineCanManageFn = oldManage }()

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, _ := mw.CreateFormFile("file", "caddy.tar.gz")
	_, _ = fw.Write(buf.Bytes())
	_ = mw.WriteField("sha256", strings.Repeat("0", 64))
	_ = mw.Close()

	req := httptest.NewRequest("POST", "/api/v1/caddy/engine/upload", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	rec := httptest.NewRecorder()
	a.uploadCaddyEngineHandler(rec, req)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "SHA-256") {
		t.Fatalf("expected SHA-256 mismatch error, got %d %s", rec.Code, rec.Body.String())
	}

	// Matching hash passes hash check and reports valid test result via non-ELF check.
	sum := sha256.Sum256(buf.Bytes())
	var body2 bytes.Buffer
	mw2 := multipart.NewWriter(&body2)
	fw2, _ := mw2.CreateFormFile("file", "caddy.tar.gz")
	_, _ = fw2.Write(buf.Bytes())
	_ = mw2.WriteField("sha256", hex.EncodeToString(sum[:]))
	_ = mw2.Close()

	req2 := httptest.NewRequest("POST", "/api/v1/caddy/engine/upload", &body2)
	req2.Header.Set("Content-Type", mw2.FormDataContentType())
	rec2 := httptest.NewRecorder()
	a.uploadCaddyEngineHandler(rec2, req2)
	if rec2.Code != http.StatusBadRequest || !strings.Contains(rec2.Body.String(), "Linux") {
		t.Fatalf("expected ELF validation error after matching SHA-256, got %d %s", rec2.Code, rec2.Body.String())
	}
}
