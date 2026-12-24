package main

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

const fakeCaddySrc = `package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
)

var (
	ver  = "v2.11.7"
	mode = "ok" // ok | crash | bad_version | reject_load
)

func main() {
	if len(os.Args) >= 2 && os.Args[1] == "version" {
		if mode == "bad_version" {
			os.Exit(2)
		}
		fmt.Printf("%s h1:FakeBuildHash123456=\n", ver)
		return
	}
	if len(os.Args) >= 2 && os.Args[1] == "validate" {
		return
	}
	if len(os.Args) >= 4 && os.Args[1] == "run" && os.Args[2] == "--config" {
		if mode == "crash" {
			os.Exit(1)
		}
		raw, err := os.ReadFile(os.Args[3])
		if err != nil {
			os.Exit(1)
		}
		var cfg struct {
			Admin struct {
				Listen string ` + "`json:\"listen\"`" + `
			} ` + "`json:\"admin\"`" + `
		}
		if err := json.Unmarshal(raw, &cfg); err != nil || cfg.Admin.Listen == "" {
			os.Exit(1)
		}
		mux := http.NewServeMux()
		mux.HandleFunc("/config/", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(` + "`{\"admin\":{\"listen\":\"` + cfg.Admin.Listen + `\"},\"apps\":{}}`" + `))
		})
		mux.HandleFunc("/load", func(w http.ResponseWriter, r *http.Request) {
			if mode == "reject_load" {
				http.Error(w, "bind: address already in use", http.StatusInternalServerError)
				return
			}
			w.WriteHeader(http.StatusOK)
		})
		if err := http.ListenAndServe(cfg.Admin.Listen, mux); err != nil {
			os.Exit(1)
		}
		return
	}
	fmt.Fprintln(os.Stderr, "unsupported fake caddy args:", strings.Join(os.Args[1:], " "))
	os.Exit(1)
}
`

func buildFakeCaddy(t *testing.T, dir, name, ver, mode string) string {
	t.Helper()
	srcDir := filepath.Join(dir, "src")
	if err := os.MkdirAll(srcDir, 0755); err != nil {
		t.Fatal(err)
	}
	srcFile := filepath.Join(srcDir, "main.go")
	if err := os.WriteFile(srcFile, []byte(fakeCaddySrc), 0644); err != nil {
		t.Fatal(err)
	}
	ext := ""
	if runtime.GOOS == "windows" {
		ext = ".exe"
	}
	out := filepath.Join(dir, name+ext)
	ldflags := fmt.Sprintf("-X main.ver=%s -X main.mode=%s", ver, mode)
	cmd := exec.Command("go", "build", "-ldflags", ldflags, "-o", out, srcFile)
	if outBytes, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build fake caddy (%s/%s): %v\n%s", ver, mode, err, outBytes)
	}
	return out
}

func freeLoopbackAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	return addr
}

func buildEngineTarGz(t *testing.T, binPath, tag string) (tarBytes []byte, sum string) {
	t.Helper()
	binBytes, err := os.ReadFile(binPath)
	if err != nil {
		t.Fatal(err)
	}
	archivePath := filepath.Join(t.TempDir(), "viya-caddy-linux-amd64.tar.gz")
	f, err := os.Create(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	files := []struct {
		name string
		data []byte
	}{
		{"caddy-linux-amd64", binBytes},
		{"ENGINE_VERSION", []byte(tag + "\n")},
	}
	for _, entry := range files {
		hdr := &tar.Header{
			Name:     entry.name,
			Mode:     0755,
			Size:     int64(len(entry.data)),
			Typeflag: tar.TypeReg,
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(entry.data); err != nil {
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
	tarBytes, err = os.ReadFile(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	h := sha256.Sum256(tarBytes)
	return tarBytes, hex.EncodeToString(h[:])
}

func insertTestSession(t *testing.T, app *App, id int64, username, role, secret, csrf string) *http.Cookie {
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

func TestScenarioFreshInstallAndCaddyOnlyUpdateAndRollbacks(t *testing.T) {
	binDir := t.TempDir()
	caddyV1 := buildFakeCaddy(t, binDir, "caddy-v1", "v2.11.7", "ok")
	caddyV2 := buildFakeCaddy(t, binDir, "caddy-v2", "v2.11.8", "ok")
	caddyCrash := buildFakeCaddy(t, binDir, "caddy-crash", "v2.11.9", "crash")
	caddyBadVer := buildFakeCaddy(t, binDir, "caddy-badver", "v2.11.9", "bad_version")
	caddyRejectLoad := buildFakeCaddy(t, binDir, "caddy-reject", "v2.11.8", "reject_load")

	dataDir := t.TempDir()
	installDir := t.TempDir()
	ext := ""
	if runtime.GOOS == "windows" {
		ext = ".exe"
	}
	targetBin := filepath.Join(installDir, "caddy"+ext)
	adminAddr := freeLoopbackAddr(t)

	app := stabilityApp(t)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	app.ctx = ctx
	app.dataDir = dataDir
	if err := app.initListenerSites(); err != nil {
		t.Fatal(err)
	}
	if err := app.initCertificateRequests(); err != nil {
		t.Fatal(err)
	}
	app.caddyBin = targetBin
	app.caddyBaseBin = targetBin
	app.adminListen = adminAddr
	app.adminURL = "http://" + adminAddr
	app.caddyReloadCh = make(chan chan error, 1)

	// Wire test archive server so POST /api/v1/caddy/engine/update runs end-to-end.
	var servedTar []byte
	var servedSum string
	var servedTag string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/sha256sums.txt":
			_, _ = fmt.Fprintf(w, "%s  viya-caddy-linux-amd64.tar.gz\n", servedSum)
		case "/viya-caddy-linux-amd64.tar.gz":
			_, _ = w.Write(servedTar)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	origBases := caddyEngineReleaseBasesFn
	origFetch := caddyEngineFetchLatestFn
	origAsset := caddyEngineAssetNameFn
	origManage := caddyEngineCanManageFn
	t.Cleanup(func() {
		caddyEngineReleaseBasesFn = origBases
		caddyEngineFetchLatestFn = origFetch
		caddyEngineAssetNameFn = origAsset
		caddyEngineCanManageFn = origManage
	})
	caddyEngineReleaseBasesFn = func(string) []string { return []string{srv.URL} }
	caddyEngineFetchLatestFn = func(bool, time.Duration) (*releaseInfo, error) {
		return &releaseInfo{Tag: servedTag, HTMLURL: srv.URL + "/releases/" + servedTag}, nil
	}
	caddyEngineAssetNameFn = func() (string, error) { return "viya-caddy-linux-amd64.tar.gz", nil }
	caddyEngineCanManageFn = func() bool { return true }

	mux := http.NewServeMux()
	app.registerRoutes(mux)
	adminCookie := insertTestSession(t, app, 10, "admin", roleAdmin, "sim-admin-secret", "sim-csrf")

	// 1. Fresh degraded start (no Caddy) -> Web UI install v2.11.7-r1.
	servedTag = "caddy-v2.11.7-r1"
	servedTar, servedSum = buildEngineTarGz(t, caddyV1, servedTag)
	if app.caddyInstalled() {
		t.Fatal("expected Caddy to be missing initially")
	}

	postUpdate := func(action string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/caddy/engine/update", strings.NewReader(fmt.Sprintf(`{"action":%q}`, action)))
		req.Header.Set("Origin", "http://example.com")
		req.Header.Set("X-CSRF-Token", "sim-csrf")
		req.AddCookie(adminCookie)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	rec := postUpdate("install")
	if rec.Code != http.StatusOK {
		t.Fatalf("fresh install failed (%d): %s", rec.Code, rec.Body.String())
	}
	var resp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp["current_version"] != "v2.11.7" {
		t.Fatalf("expected clean version v2.11.7 (without h1 hash), got %v", resp["current_version"])
	}
	if resp["current_tag"] != "caddy-v2.11.7-r1" {
		t.Fatalf("current_tag = %v, want caddy-v2.11.7-r1", resp["current_tag"])
	}
	if !app.isCaddyReady() {
		t.Fatal("expected Caddy to be ready after fresh install")
	}
	prog := currentCaddyEngineProgress()
	if !prog.Done || !prog.Success || prog.Active || prog.Percent != 100 {
		t.Fatalf("unexpected final progress state: %+v", prog)
	}

	// 2. Pre-flight rejection: corrupt/incompatible binary fails `version` BEFORE touching live engine.
	if _, err := app.swapAndRestartCaddyEngine(targetBin, caddyBadVer, "caddy-v2.11.9-r1"); err == nil {
		t.Fatal("expected pre-flight check to reject bad_version binary")
	}
	if app.getCaddyEngineTag() != "caddy-v2.11.7-r1" || !app.isCaddyReady() {
		t.Fatalf("pre-flight rejection must leave running engine untouched: tag=%q ready=%v", app.getCaddyEngineTag(), app.isCaddyReady())
	}

	// 3. Caddy-only hot-swap update: v2.11.7-r1 -> v2.11.8-r1.
	servedTag = "caddy-v2.11.8-r1"
	servedTar, servedSum = buildEngineTarGz(t, caddyV2, servedTag)
	rec = postUpdate("update")
	if rec.Code != http.StatusOK {
		t.Fatalf("update to v2.11.8 failed (%d): %s", rec.Code, rec.Body.String())
	}
	if app.getCaddyVersion() != "v2.11.8" || app.getCaddyEngineTag() != "caddy-v2.11.8-r1" || !app.isCaddyReady() {
		t.Fatalf("after update: ver=%q tag=%q ready=%v", app.getCaddyVersion(), app.getCaddyEngineTag(), app.isCaddyReady())
	}

	// 4. Crash rollback: new binary passes `version` but exits 1 on `run`.
	crashCopy := filepath.Join(t.TempDir(), "caddy-crash-copy"+ext)
	if data, err := os.ReadFile(caddyCrash); err != nil {
		t.Fatal(err)
	} else if err := os.WriteFile(crashCopy, data, 0755); err != nil {
		t.Fatal(err)
	}
	if _, err := app.swapAndRestartCaddyEngine(targetBin, crashCopy, "caddy-v2.11.9-r1"); err == nil {
		t.Fatal("expected crash binary swap to fail and roll back")
	}
	if app.getCaddyVersion() != "v2.11.8" || app.getCaddyEngineTag() != "caddy-v2.11.8-r1" || !app.isCaddyReady() {
		t.Fatalf("after crash rollback: ver=%q tag=%q ready=%v", app.getCaddyVersion(), app.getCaddyEngineTag(), app.isCaddyReady())
	}

	// 5. Reconcile failure when wasReady == true MUST roll back.
	rejectCopy := filepath.Join(t.TempDir(), "caddy-reject-copy"+ext)
	if data, err := os.ReadFile(caddyRejectLoad); err != nil {
		t.Fatal(err)
	} else if err := os.WriteFile(rejectCopy, data, 0755); err != nil {
		t.Fatal(err)
	}
	if _, err := app.swapAndRestartCaddyEngine(targetBin, rejectCopy, "caddy-v2.11.8-r2"); err == nil {
		t.Fatal("expected reconcile failure when wasReady==true to roll back")
	}
	if app.getCaddyEngineTag() != "caddy-v2.11.8-r1" || !app.isCaddyReady() {
		t.Fatalf("after reconcile rollback: tag=%q ready=%v", app.getCaddyEngineTag(), app.isCaddyReady())
	}

	// 6. Reconcile failure when wasReady == false MUST keep new engine and return warning.
	app.setCaddyReady(false)
	app.caddyAdminUp.Store(false)
	rejectCopy2 := filepath.Join(t.TempDir(), "caddy-reject-copy2"+ext)
	if data, err := os.ReadFile(caddyRejectLoad); err != nil {
		t.Fatal(err)
	} else if err := os.WriteFile(rejectCopy2, data, 0755); err != nil {
		t.Fatal(err)
	}
	warning, err := app.swapAndRestartCaddyEngine(targetBin, rejectCopy2, "caddy-v2.11.8-r2")
	if err != nil {
		t.Fatalf("expected reconcile failure with wasReady==false to succeed with warning, got err: %v", err)
	}
	if warning != caddyReconcileWarning {
		t.Fatalf("warning = %q, want %q", warning, caddyReconcileWarning)
	}
	if app.getCaddyEngineTag() != "caddy-v2.11.8-r2" {
		t.Fatalf("expected new tag caddy-v2.11.8-r2 to be kept, got %q", app.getCaddyEngineTag())
	}

	cancel()
}

func TestScenarioDockerLifecycleAndCLITarget(t *testing.T) {
	imageDir := t.TempDir()
	dataDir := t.TempDir()
	imageBin := filepath.Join(imageDir, "caddy")
	dataBin := dataDirCaddyBin(dataDir)

	writeFakeExec := func(path, tag string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("bin-"+tag), 0755); err != nil {
			t.Fatal(err)
		}
		if err := writeCaddyEngineTag(path, tag); err != nil {
			t.Fatal(err)
		}
	}

	// Step 1: Fresh container with image r1.
	writeFakeExec(imageBin, "caddy-v2.11.7-r1")
	active, tag := resolveCaddyBinaryWithDocker(imageBin, dataDir, true)
	if active != imageBin || tag != "caddy-v2.11.7-r1" {
		t.Fatalf("fresh container = (%q, %q)", active, tag)
	}
	if src := activeCaddySourceWithDocker(active, imageBin, dataDir, true); src != "image" {
		t.Fatalf("fresh container active_source = %q, want image", src)
	}

	// Step 2: Web update installs r2 into persistent data_dir.
	writeFakeExec(dataBin, "caddy-v2.11.7-r2")
	active, tag = resolveCaddyBinaryWithDocker(imageBin, dataDir, true)
	if active != dataBin || tag != "caddy-v2.11.7-r2" {
		t.Fatalf("after web update = (%q, %q)", active, tag)
	}
	if src := activeCaddySourceWithDocker(active, imageBin, dataDir, true); src != "data_dir" {
		t.Fatalf("after web update active_source = %q, want data_dir", src)
	}

	// Step 3: Container recreated with same image r1 -> persistent r2 wins.
	writeFakeExec(imageBin, "caddy-v2.11.7-r1")
	active, tag = resolveCaddyBinaryWithDocker(imageBin, dataDir, true)
	if active != dataBin || tag != "caddy-v2.11.7-r2" {
		t.Fatalf("after recreate same image = (%q, %q)", active, tag)
	}

	// Step 4: Container recreated with newer image v2.12.0-r1 -> image wins.
	writeFakeExec(imageBin, "caddy-v2.12.0-r1")
	active, tag = resolveCaddyBinaryWithDocker(imageBin, dataDir, true)
	if active != imageBin || tag != "caddy-v2.12.0-r1" {
		t.Fatalf("after newer image = (%q, %q)", active, tag)
	}
	if src := activeCaddySourceWithDocker(active, imageBin, dataDir, true); src != "image" {
		t.Fatalf("after newer image active_source = %q, want image", src)
	}

	// CLI `viya install-caddy` in Docker targets dataDir even when VIYA_CADDY_BIN points at /opt/viya/bin/caddy.
	t.Setenv("VIYA_DATA_DIR", dataDir)
	t.Setenv("VIYA_CADDY_BIN", imageBin)
	if got := resolveCLICaddyPathWithDocker(true); filepath.Clean(got) != filepath.Clean(dataBin) {
		t.Fatalf("resolveCLICaddyPathWithDocker(true) = %q, want %q", got, dataBin)
	}
}

func TestScenarioExecutableModeAndDefaultBinSibling(t *testing.T) {
	if isExecutableModeForOS("linux", 0600) {
		t.Fatal("0600 must not be treated as executable on Linux")
	}
	if !isExecutableModeForOS("linux", 0755) {
		t.Fatal("0755 must be treated as executable on Linux")
	}
	if !isExecutableModeForOS("windows", 0600) {
		t.Fatal("Windows lacks Unix exec bits; 0600 must still be allowed")
	}

	explicit := filepath.Join(t.TempDir(), "custom-caddy")
	t.Setenv("VIYA_CADDY_BIN", explicit)
	if got := defaultCaddyBinPath(); got != explicit {
		t.Fatalf("defaultCaddyBinPath with explicit env = %q, want %q", got, explicit)
	}
}

func TestScenarioSupervisorStopsWhenBinaryMissing(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	dir := t.TempDir()
	missing := filepath.Join(dir, "gone-caddy")
	app := &App{
		ctx:              ctx,
		dataDir:          dir,
		caddyBin:         missing,
		caddySupervising: true,
		caddyReloadCh:    make(chan chan error, 1),
	}
	ready := make(chan error, 1)
	done := make(chan struct{})
	go func() {
		app.superviseCaddy(filepath.Join(dir, "bootstrap.json"), ready)
		close(done)
	}()
	select {
	case err := <-ready:
		if err == nil {
			t.Fatal("expected error for missing binary")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("supervisor did not report missing binary error")
	}
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("supervisor did not exit when binary is unavailable")
	}
	app.caddyMu.Lock()
	sup := app.caddySupervising
	app.caddyMu.Unlock()
	if sup {
		t.Fatal("expected caddySupervising to be reset to false")
	}
}
