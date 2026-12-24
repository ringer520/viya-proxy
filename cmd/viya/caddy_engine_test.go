package main

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func buildTestTarGz(t *testing.T, files map[string]string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "archive.tar.gz")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	for name, content := range files {
		hdr := &tar.Header{
			Name:     name,
			Mode:     0755,
			Size:     int64(len(content)),
			Typeflag: tar.TypeReg,
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestRequiredCaddyEngineTagMatchesFile(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "build", "caddy", "ENGINE_VERSION"))
	if err != nil {
		t.Fatalf("read build/caddy/ENGINE_VERSION: %v", err)
	}
	want := strings.TrimSpace(string(raw))
	if want == "" {
		t.Fatal("build/caddy/ENGINE_VERSION must not be empty")
	}
	if requiredCaddyEngineTag != want {
		t.Fatalf("requiredCaddyEngineTag = %q, want %q from build/caddy/ENGINE_VERSION", requiredCaddyEngineTag, want)
	}
}

func TestShouldDownloadCaddyEngine(t *testing.T) {
	dir := t.TempDir()
	caddyPath := filepath.Join(dir, "caddy")

	// Missing binary -> must download.
	if !shouldDownloadCaddyEngine(caddyPath, "caddy-v2.11.7-r1", "caddy-v2.11.7-r1") {
		t.Fatal("missing Caddy binary must trigger download")
	}

	// Create binary without marker (legacy <= v0.8.0 install).
	if err := os.WriteFile(caddyPath, []byte("caddy"), 0755); err != nil {
		t.Fatal(err)
	}
	if shouldDownloadCaddyEngine(caddyPath, "caddy-v2.11.7-r1", "caddy-v2.11.7-r1") {
		t.Fatal("routine update with same engine tag must reuse existing unmarked Caddy")
	}
	if !shouldDownloadCaddyEngine(caddyPath, "caddy-v2.12.0-r1", "caddy-v2.11.7-r1") {
		t.Fatal("engine tag bump must download Caddy even on legacy unmarked install")
	}

	// Write marker file and verify exact match vs mismatch.
	if err := writeCaddyEngineTag(caddyPath, "caddy-v2.11.7-r1"); err != nil {
		t.Fatal(err)
	}
	if got := installedCaddyEngineTag(caddyPath); got != "caddy-v2.11.7-r1" {
		t.Fatalf("installedCaddyEngineTag = %q, want caddy-v2.11.7-r1", got)
	}
	if shouldDownloadCaddyEngine(caddyPath, "caddy-v2.11.7-r1", "caddy-v2.11.7-r1") {
		t.Fatal("matching marker must skip download")
	}
	if !shouldDownloadCaddyEngine(caddyPath, "caddy-v2.11.7-r2", "caddy-v2.11.7-r1") {
		t.Fatal("mismatched marker must trigger download")
	}
}

func TestExtractArchiveBinariesDecoupledAndLegacy(t *testing.T) {
	// New decoupled archive: only viya-linux-amd64 + CADDY_ENGINE_TAG (no caddy binary).
	decoupled := buildTestTarGz(t, map[string]string{
		"viya-linux-amd64/bin/viya-linux-amd64": "viya-bin",
		"viya-linux-amd64/CADDY_ENGINE_TAG":     "caddy-v2.11.7-r1\n",
	})
	viyaStage, caddyStage, engineTag, err := extractArchiveBinaries(decoupled, t.TempDir())
	if err != nil {
		t.Fatalf("decoupled extract failed: %v", err)
	}
	if viyaStage == "" || caddyStage != "" || engineTag != "caddy-v2.11.7-r1" {
		t.Fatalf("decoupled extract = (%q, %q, %q)", viyaStage, caddyStage, engineTag)
	}

	// Legacy bundled archive: both viya and caddy binaries present.
	legacy := buildTestTarGz(t, map[string]string{
		"viya-linux-amd64/bin/viya-linux-amd64":  "viya-bin",
		"viya-linux-amd64/bin/caddy-linux-amd64": "caddy-bin",
	})
	viyaStage, caddyStage, engineTag, err = extractArchiveBinaries(legacy, t.TempDir())
	if err != nil {
		t.Fatalf("legacy extract failed: %v", err)
	}
	if viyaStage == "" || caddyStage == "" || engineTag != "" {
		t.Fatalf("legacy extract = (%q, %q, %q)", viyaStage, caddyStage, engineTag)
	}
}

func TestExtractCaddyArchiveBinary(t *testing.T) {
	archive := buildTestTarGz(t, map[string]string{
		"caddy-linux-amd64": "trimmed-caddy-binary",
		"ENGINE_VERSION":    "caddy-v2.11.7-r1\n",
	})
	staged, err := extractCaddyArchiveBinary(archive, t.TempDir())
	if err != nil {
		t.Fatalf("extractCaddyArchiveBinary: %v", err)
	}
	raw, err := os.ReadFile(staged)
	if err != nil || string(raw) != "trimmed-caddy-binary" {
		t.Fatalf("staged caddy = %q, %v", raw, err)
	}
}

func TestParseAndCompareCaddyEngineTag(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"caddy-v2.11.7-r1", "caddy-v2.11.7-r1", 0},
		{"caddy-v2.11.7-r1", "caddy-v2.11.7-r2", -1},
		{"caddy-v2.11.7-r10", "caddy-v2.11.7-r2", 1},
		{"caddy-v2.11.7-r9", "caddy-v2.12.0-r1", -1},
		{"caddy-v2.12.0-r1", "caddy-v2.11.7-r9", 1},
		{"", "caddy-v2.11.7-r1", -1},
		{"caddy-v2.11.7-r1", "", 1},
	}
	for _, tc := range cases {
		if got := compareCaddyEngineTag(tc.a, tc.b); got != tc.want {
			t.Errorf("compareCaddyEngineTag(%q, %q) = %d, want %d", tc.a, tc.b, got, tc.want)
		}
	}
	if !caddyEngineTagNewer("caddy-v2.11.7-r1", "caddy-v2.11.8-r1") {
		t.Fatal("expected caddy-v2.11.8-r1 to be newer than caddy-v2.11.7-r1")
	}
	if caddyEngineTagNewer("caddy-v2.11.8-r1", "caddy-v2.11.7-r1") {
		t.Fatal("expected caddy-v2.11.7-r1 not to be newer than caddy-v2.11.8-r1")
	}
}

func TestResolveCaddyBinaryDockerPrecedence(t *testing.T) {
	baseDir := t.TempDir()
	dataDir := t.TempDir()
	baseBin := filepath.Join(baseDir, "caddy")
	dataBin := dataDirCaddyBin(dataDir)

	// Neither exists: Docker picks dataDir target; non-Docker keeps baseBin.
	if path, tag := resolveCaddyBinaryWithDocker(baseBin, dataDir, true); path != dataBin || tag != "" {
		t.Fatalf("missing in docker = (%q, %q), want (%q, %q)", path, tag, dataBin, "")
	}
	if path, tag := resolveCaddyBinaryWithDocker(baseBin, dataDir, false); path != baseBin || tag != "" {
		t.Fatalf("missing non-docker = (%q, %q), want (%q, %q)", path, tag, baseBin, "")
	}

	// Only base exists.
	if err := os.WriteFile(baseBin, []byte("base"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := writeCaddyEngineTag(baseBin, "caddy-v2.11.7-r1"); err != nil {
		t.Fatal(err)
	}
	if path, tag := resolveCaddyBinaryWithDocker(baseBin, dataDir, true); path != baseBin || tag != "caddy-v2.11.7-r1" {
		t.Fatalf("base only = (%q, %q)", path, tag)
	}

	// Newer dataDir binary overrides older image binary.
	if err := os.MkdirAll(filepath.Dir(dataBin), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dataBin, []byte("data"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := writeCaddyEngineTag(dataBin, "caddy-v2.11.8-r1"); err != nil {
		t.Fatal(err)
	}
	if path, tag := resolveCaddyBinaryWithDocker(baseBin, dataDir, true); path != dataBin || tag != "caddy-v2.11.8-r1" {
		t.Fatalf("newer dataDir = (%q, %q), want %q", path, tag, dataBin)
	}

	// Equal tags prefer baseBin (image/system binary).
	if err := writeCaddyEngineTag(baseBin, "caddy-v2.11.8-r1"); err != nil {
		t.Fatal(err)
	}
	if path, tag := resolveCaddyBinaryWithDocker(baseBin, dataDir, true); path != baseBin || tag != "caddy-v2.11.8-r1" {
		t.Fatalf("equal tags = (%q, %q), want baseBin %q", path, tag, baseBin)
	}

	// Newer image binary supersedes older dataDir download.
	if err := writeCaddyEngineTag(baseBin, "caddy-v2.12.0-r1"); err != nil {
		t.Fatal(err)
	}
	if path, tag := resolveCaddyBinaryWithDocker(baseBin, dataDir, true); path != baseBin || tag != "caddy-v2.12.0-r1" {
		t.Fatalf("newer baseBin = (%q, %q), want baseBin %q", path, tag, baseBin)
	}

	// Docker install target always uses persistent data_dir.
	if target, mode := caddyInstallTargetWithDocker(baseBin, dataDir, true); target != dataBin || mode != "data_dir" {
		t.Fatalf("docker install target = (%q, %q), want (%q, data_dir)", target, mode, dataBin)
	}
	// Non-Docker writable baseBin uses system mode.
	if target, mode := caddyInstallTargetWithDocker(baseBin, dataDir, false); target != baseBin || mode != "system" {
		t.Fatalf("writable system install target = (%q, %q), want (%q, system)", target, mode, baseBin)
	}
}

func TestFetchLatestCaddyEngineTagFromHTML(t *testing.T) {
	html := []byte(`
		<a href="/ringer520/viya-proxy/releases/tag/v0.9.0">v0.9.0</a>
		<a href="/ringer520/viya-proxy/releases/tag/caddy-v2.11.7-r1">r1</a>
		<a href="/ringer520/viya-proxy/releases/tag/caddy-v2.11.7-r2">r2</a>
		<a href="/ringer520/viya-proxy/releases/tag/caddy-v2.12.0-r1">2.12</a>
	`)
	if got := extractHighestCaddyEngineTagFromHTML(html); got != "caddy-v2.12.0-r1" {
		t.Fatalf("extractHighestCaddyEngineTagFromHTML = %q, want caddy-v2.12.0-r1", got)
	}

	// End-to-end fallback test against local mock server (API fails -> HTML succeeds).
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		_, _ = w.Write(html)
	}))
	defer srv.Close()
	rel, err := fetchLatestCaddyEngineReleaseWithFallback(srv.URL+"/api", []string{srv.URL + "/releases"}, 3*time.Second)
	if err != nil {
		t.Fatalf("fallback failed: %v", err)
	}
	if rel.Tag != "caddy-v2.12.0-r1" {
		t.Fatalf("rel.Tag = %q, want caddy-v2.12.0-r1", rel.Tag)
	}
}

func TestCaddyEngineUpdateRollbackAndPermissions(t *testing.T) {
	// 1. Viewer cannot call POST /api/v1/caddy/engine/update (403).
	app := stabilityApp(t)
	mux := http.NewServeMux()
	app.registerRoutes(mux)

	insertSession := func(id int64, username, role, secret, csrf string) *http.Cookie {
		t.Helper()
		if _, err := app.db.Exec(`INSERT INTO users(id,username,password_hash,role) VALUES(?,?,?,?)`, id, username, "hash", role); err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256([]byte(secret))
		expires := time.Now().Add(time.Hour).Unix()
		if _, err := app.db.Exec(`INSERT INTO sessions(token_hash,user_id,csrf_token,expires_at) VALUES(?,?,?,?)`, sum[:], id, csrf, expires); err != nil {
			t.Fatal(err)
		}
		return &http.Cookie{Name: "viya_session", Value: secret}
	}

	viewerCookie := insertSession(1, "reader", roleViewer, "viewer-secret", "viewer-csrf")
	req := httptest.NewRequest(http.MethodPost, "/api/v1/caddy/engine/update", nil)
	req.Header.Set("Origin", "http://example.com")
	req.Header.Set("X-CSRF-Token", "viewer-csrf")
	req.AddCookie(viewerCookie)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("viewer update status = %d, want 403: %s", rec.Code, rec.Body.String())
	}

	// 2. Concurrent lock returns 409.
	adminCookie := insertSession(2, "admin", roleAdmin, "admin-secret", "admin-csrf")
	if !updateRunMu.TryLock() {
		t.Fatal("expected updateRunMu to be free")
	}
	req = httptest.NewRequest(http.MethodPost, "/api/v1/caddy/engine/update", nil)
	req.Header.Set("Origin", "http://example.com")
	req.Header.Set("X-CSRF-Token", "admin-csrf")
	req.AddCookie(adminCookie)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	updateRunMu.Unlock()
	if rec.Code != http.StatusConflict {
		t.Fatalf("concurrent update status = %d, want 409: %s", rec.Code, rec.Body.String())
	}

	// 3. Health endpoint reports caddy_installed and caddy_engine_tag.
	healthReq := httptest.NewRequest(http.MethodGet, "/api/v1/health", nil)
	healthRec := httptest.NewRecorder()
	mux.ServeHTTP(healthRec, healthReq)
	if healthRec.Code != http.StatusOK {
		t.Fatalf("health status = %d, want 200", healthRec.Code)
	}
	var health map[string]any
	if err := json.Unmarshal(healthRec.Body.Bytes(), &health); err != nil {
		t.Fatalf("decode health: %v", err)
	}
	if _, ok := health["caddy_installed"]; !ok {
		t.Fatal("health response missing caddy_installed")
	}
	if _, ok := health["caddy_engine_tag"]; !ok {
		t.Fatal("health response missing caddy_engine_tag")
	}

	// 4. Failed restart rolls back binary and version marker.
	dir := t.TempDir()
	binName := "caddy"
	if runtime.GOOS == "windows" {
		binName = "caddy.exe"
	}
	target := filepath.Join(dir, binName)
	staged := filepath.Join(dir, "caddy-bad")
	if err := os.WriteFile(target, []byte("old-caddy-binary"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := writeCaddyEngineTag(target, "caddy-v2.11.7-r1"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(staged, []byte("not-a-valid-executable"), 0755); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rbApp := &App{
		ctx:               ctx,
		dataDir:           dir,
		caddyBin:          target,
		caddyBaseBin:      target,
		caddyEngineTagStr: "caddy-v2.11.7-r1",
		caddyReloadCh:     make(chan chan error, 1),
		adminListen:       "127.0.0.1:2019",
		adminURL:          "http://127.0.0.1:2019",
	}
	if _, err := rbApp.swapAndRestartCaddyEngine(target, staged, "caddy-v2.12.0-r1"); err == nil {
		t.Fatal("expected swapAndRestartCaddyEngine to fail with invalid binary")
	}
	gotBin, err := os.ReadFile(target)
	if err != nil || string(gotBin) != "old-caddy-binary" {
		t.Fatalf("binary after rollback = %q, err=%v", gotBin, err)
	}
	if gotTag := installedCaddyEngineTag(target); gotTag != "caddy-v2.11.7-r1" {
		t.Fatalf("marker after rollback = %q, want caddy-v2.11.7-r1", gotTag)
	}
	if rbApp.getCaddyBin() != target || rbApp.getCaddyEngineTag() != "caddy-v2.11.7-r1" {
		t.Fatalf("app state after rollback = (%q, %q)", rbApp.getCaddyBin(), rbApp.getCaddyEngineTag())
	}
}
