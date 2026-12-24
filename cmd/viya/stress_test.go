package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Round 1: Rapid consecutive Caddy swaps (including crash & reconcile rollbacks)
// while 8 concurrent goroutines hammer apply(), /api/v1/health, and /status.
func TestStressConcurrentSwapsAndApplies(t *testing.T) {
	binDir := t.TempDir()
	caddyV1 := buildFakeCaddy(t, binDir, "stress-v1", "v2.11.7", "ok")
	caddyV2 := buildFakeCaddy(t, binDir, "stress-v2", "v2.11.8", "ok")
	caddyCrash := buildFakeCaddy(t, binDir, "stress-crash", "v2.11.9", "crash")
	caddyReject := buildFakeCaddy(t, binDir, "stress-reject", "v2.11.9", "reject_load")

	copyBin := func(src, name string) string {
		ext := ""
		if runtime.GOOS == "windows" {
			ext = ".exe"
		}
		dst := filepath.Join(t.TempDir(), name+ext)
		raw, err := os.ReadFile(src)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dst, raw, 0755); err != nil {
			t.Fatal(err)
		}
		return dst
	}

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
	app.caddyStopCh = make(chan chan struct{}, 1)

	mux := http.NewServeMux()
	app.registerRoutes(mux)
	adminCookie := insertTestSession(t, app, 100, "admin", roleAdmin, "stress-admin-secret", "stress-csrf")

	// Start with healthy v1.
	if _, err := app.swapAndRestartCaddyEngine(targetBin, copyBin(caddyV1, "init-v1"), "caddy-v2.11.7-r1"); err != nil {
		t.Fatalf("initial v1 install failed: %v", err)
	}

	// Launch concurrent pressure workers: 4 apply(), 2 health, 2 status.
	stopWorkers := make(chan struct{})
	var wg sync.WaitGroup
	var applyCount atomic.Int64
	var healthCount atomic.Int64
	var statusCount atomic.Int64

	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stopWorkers:
					return
				default:
					aCtx, aCancel := context.WithTimeout(ctx, 5*time.Second)
					_ = app.apply(aCtx)
					aCancel()
					applyCount.Add(1)
					time.Sleep(15 * time.Millisecond)
				}
			}
		}()
	}
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stopWorkers:
					return
				default:
					req := httptest.NewRequest(http.MethodGet, "/api/v1/health", nil)
					rec := httptest.NewRecorder()
					mux.ServeHTTP(rec, req)
					if rec.Code != http.StatusOK {
						t.Errorf("health status = %d", rec.Code)
					}
					healthCount.Add(1)
					time.Sleep(10 * time.Millisecond)
				}
			}
		}()
	}
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stopWorkers:
					return
				default:
					req := httptest.NewRequest(http.MethodGet, "/api/v1/caddy/engine/update/status", nil)
					req.AddCookie(adminCookie)
					rec := httptest.NewRecorder()
					mux.ServeHTTP(rec, req)
					if rec.Code != http.StatusOK {
						t.Errorf("status endpoint = %d", rec.Code)
					}
					statusCount.Add(1)
					time.Sleep(10 * time.Millisecond)
				}
			}
		}()
	}

	// Execute 6 rapid swaps: v2 -> crash-rollback -> v1 -> reject-load-rollback -> v2 -> v2(ok).
	steps := []struct {
		name    string
		src     string
		tag     string
		wantErr bool
		wantTag string
	}{
		{"swap-to-v2", caddyV2, "caddy-v2.11.8-r1", false, "caddy-v2.11.8-r1"},
		{"crash-rollback", caddyCrash, "caddy-v2.11.9-r1", true, "caddy-v2.11.8-r1"},
		{"swap-to-v1", caddyV1, "caddy-v2.11.7-r1", false, "caddy-v2.11.7-r1"},
		{"reject-rollback", caddyReject, "caddy-v2.11.9-r2", true, "caddy-v2.11.7-r1"},
		{"swap-to-v2-again", caddyV2, "caddy-v2.11.8-r1", false, "caddy-v2.11.8-r1"},
		{"swap-to-v2-r2", caddyV2, "caddy-v2.11.8-r2", false, "caddy-v2.11.8-r2"},
	}
	for _, st := range steps {
		_, err := app.swapAndRestartCaddyEngine(targetBin, copyBin(st.src, st.name), st.tag)
		if (err != nil) != st.wantErr {
			close(stopWorkers)
			wg.Wait()
			t.Fatalf("step %s: err=%v, wantErr=%v", st.name, err, st.wantErr)
		}
		if got := app.getCaddyEngineTag(); got != st.wantTag {
			close(stopWorkers)
			wg.Wait()
			t.Fatalf("step %s: tag=%q, want %q", st.name, got, st.wantTag)
		}
		if !app.isCaddyReady() {
			close(stopWorkers)
			wg.Wait()
			t.Fatalf("step %s: expected Caddy to be ready after step/rollback (ver=%q tag=%q)", st.name, app.getCaddyVersion(), app.getCaddyEngineTag())
		}
	}

	close(stopWorkers)
	wg.Wait()

	if app.getCaddyVersion() != "v2.11.8" || !app.isCaddyReady() {
		t.Fatalf("final state unhealthy: ver=%q tag=%q ready=%v", app.getCaddyVersion(), app.getCaddyEngineTag(), app.isCaddyReady())
	}
	t.Logf("stress round 1 OK: applies=%d health=%d status=%d", applyCount.Load(), healthCount.Load(), statusCount.Load())
}

// Round 2: Singleflight coalescing under a 40-goroutine thundering herd.
func TestStressVersionCheckThunderingHerd(t *testing.T) {
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		time.Sleep(120 * time.Millisecond)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[{"tag_name":"caddy-v2.12.0-r1","html_url":"https://example.com/r1","draft":false,"prerelease":false}]`))
	}))
	defer srv.Close()

	origAPI := caddyEngineAPIURL
	origPages := caddyEnginePageCandidatesFn
	t.Cleanup(func() {
		caddyEngineAPIURL = origAPI
		caddyEnginePageCandidatesFn = origPages
		caddyEngineCacheMu.Lock()
		caddyEngineCacheRelease = nil
		caddyEngineCacheAt = time.Time{}
		caddyEngineInFlight = nil
		caddyEngineCacheMu.Unlock()
	})
	caddyEngineAPIURL = srv.URL + "/releases"
	caddyEnginePageCandidatesFn = func() []string { return nil }
	caddyEngineCacheMu.Lock()
	caddyEngineCacheRelease = nil
	caddyEngineCacheAt = time.Time{}
	caddyEngineInFlight = nil
	caddyEngineCacheMu.Unlock()

	const workers = 40
	start := time.Now()
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rel, err := fetchLatestCaddyEngineRelease(true, 5*time.Second)
			if err != nil {
				errs <- err
				return
			}
			if rel.Tag != "caddy-v2.12.0-r1" {
				errs <- fmt.Errorf("unexpected tag %q", rel.Tag)
			}
		}()
	}
	wg.Wait()
	close(errs)
	elapsed := time.Since(start)
	for err := range errs {
		t.Fatal(err)
	}
	if got := hits.Load(); got != 1 {
		t.Fatalf("expected singleflight to coalesce 40 requests into 1 outbound hit, got %d", got)
	}
	if elapsed >= 2*time.Second {
		t.Fatalf("thundering herd took too long: %v", elapsed)
	}
	t.Logf("stress round 2 OK: 40 concurrent checks -> %d upstream hit in %v", hits.Load(), elapsed)
}

// Round 3: 20 concurrent admin updates + 10 viewer updates + 20 status polls.
func TestStressConcurrentUpdateStorm(t *testing.T) {
	binDir := t.TempDir()
	caddyV1 := buildFakeCaddy(t, binDir, "storm-v1", "v2.11.7", "ok")
	servedTag := "caddy-v2.11.7-r1"
	servedTar, servedSum := buildEngineTarGz(t, caddyV1, servedTag)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/sha256sums.txt":
			_, _ = fmt.Fprintf(w, "%s  viya-caddy-linux-amd64.tar.gz\n", servedSum)
		case "/viya-caddy-linux-amd64.tar.gz":
			time.Sleep(150 * time.Millisecond)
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
		time.Sleep(150 * time.Millisecond)
		return &releaseInfo{Tag: servedTag, HTMLURL: srv.URL}, nil
	}
	caddyEngineAssetNameFn = func() (string, error) { return "viya-caddy-linux-amd64.tar.gz", nil }
	caddyEngineCanManageFn = func() bool { return true }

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
	app.caddyStopCh = make(chan chan struct{}, 1)

	mux := http.NewServeMux()
	app.registerRoutes(mux)
	adminCookie := insertTestSession(t, app, 200, "admin", roleAdmin, "storm-admin", "storm-admin-csrf")
	viewerCookie := insertTestSession(t, app, 201, "viewer", roleViewer, "storm-viewer", "storm-viewer-csrf")

	var admin200, admin409, viewer403, status200 atomic.Int64
	var wg sync.WaitGroup

	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req := httptest.NewRequest(http.MethodPost, "/api/v1/caddy/engine/update", strings.NewReader(`{"action":"install"}`))
			req.Header.Set("Origin", "http://example.com")
			req.Header.Set("X-CSRF-Token", "storm-admin-csrf")
			req.AddCookie(adminCookie)
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			switch rec.Code {
			case http.StatusOK:
				admin200.Add(1)
			case http.StatusConflict:
				admin409.Add(1)
			default:
				t.Errorf("unexpected admin update status %d: %s", rec.Code, rec.Body.String())
			}
		}()
	}
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req := httptest.NewRequest(http.MethodPost, "/api/v1/caddy/engine/update", nil)
			req.Header.Set("Origin", "http://example.com")
			req.Header.Set("X-CSRF-Token", "storm-viewer-csrf")
			req.AddCookie(viewerCookie)
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			if rec.Code == http.StatusForbidden {
				viewer403.Add(1)
			} else {
				t.Errorf("unexpected viewer status %d", rec.Code)
			}
		}()
	}
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req := httptest.NewRequest(http.MethodGet, "/api/v1/caddy/engine/update/status", nil)
			req.AddCookie(adminCookie)
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			if rec.Code == http.StatusOK {
				status200.Add(1)
			} else {
				t.Errorf("unexpected status poll code %d", rec.Code)
			}
		}()
	}
	wg.Wait()

	if admin200.Load() != 1 || admin409.Load() != 19 || viewer403.Load() != 10 || status200.Load() != 20 {
		t.Fatalf("unexpected storm counts: admin200=%d admin409=%d viewer403=%d status200=%d",
			admin200.Load(), admin409.Load(), viewer403.Load(), status200.Load())
	}
	t.Logf("stress round 3 OK: admin200=%d admin409=%d viewer403=%d status200=%d",
		admin200.Load(), admin409.Load(), viewer403.Load(), status200.Load())
}

// Round 4: 30 rounds of mirror probing + fallback lookup checking majority checksum and bounded goroutines.
func TestStressMirrorProbeNoGoroutineLeak(t *testing.T) {
	goodSum := strings.Repeat("a", 64)
	badSum := strings.Repeat("b", 64)

	fastGood1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintf(w, "%s  viya-caddy-linux-amd64.tar.gz\n", goodSum)
	}))
	defer fastGood1.Close()
	fastGood2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintf(w, "%s  viya-caddy-linux-amd64.tar.gz\n", goodSum)
	}))
	defer fastGood2.Close()
	wrongSum := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintf(w, "%s  viya-caddy-linux-amd64.tar.gz\n", badSum)
	}))
	defer wrongSum.Close()
	broken := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer broken.Close()
	htmlPage := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`<a href="/ringer520/viya-proxy/releases/tag/caddy-v2.11.8-r1">r1</a>`))
	}))
	defer htmlPage.Close()

	// Warm up shared transport pool once before capturing baseline.
	_, _, _, _ = probeReleaseMirrors([]string{fastGood1.URL, fastGood2.URL, wrongSum.URL, broken.URL}, "viya-caddy-linux-amd64.tar.gz", 2*time.Second)
	runtime.GC()
	time.Sleep(100 * time.Millisecond)
	before := runtime.NumGoroutine()

	for i := 0; i < 30; i++ {
		_, sum, _, err := probeReleaseMirrors([]string{fastGood1.URL, fastGood2.URL, wrongSum.URL, broken.URL}, "viya-caddy-linux-amd64.tar.gz", 2*time.Second)
		if err != nil {
			t.Fatalf("round %d probe failed: %v", i, err)
		}
		if sum != goodSum {
			t.Fatalf("round %d checksum = %q, want majority %q", i, sum, goodSum)
		}
		rel, err := fetchLatestCaddyEngineReleaseWithFallback(broken.URL+"/api", []string{htmlPage.URL}, 2*time.Second)
		if err != nil || rel.Tag != "caddy-v2.11.8-r1" {
			t.Fatalf("round %d fallback = (%v, %v)", i, rel, err)
		}
	}

	runtime.GC()
	time.Sleep(150 * time.Millisecond)
	after := runtime.NumGoroutine()
	if delta := after - before; delta > 12 {
		t.Fatalf("goroutine leak detected: before=%d after=%d delta=%d", before, after, delta)
	}
	t.Logf("stress round 4 OK: 30 rounds complete, goroutines before=%d after=%d (delta=%d)", before, after, after-before)
}

// Round 5: stopCaddySupervisor wakes backoff immediately + stale temp-file cleanup is surgical.
func TestStressSupervisorStopInBackoffAndTempCleanup(t *testing.T) {
	binDir := t.TempDir()
	crashBin := buildFakeCaddy(t, binDir, "backoff-crash", "v2.11.7", "crash")
	dataDir := t.TempDir()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	app := &App{
		ctx:           ctx,
		dataDir:       dataDir,
		caddyBin:      crashBin,
		adminListen:   freeLoopbackAddr(t),
		adminURL:      "http://127.0.0.1:1",
		caddyReloadCh: make(chan chan error, 1),
		caddyStopCh:   make(chan chan struct{}, 1),
	}
	if err := app.startCaddy(dataDir); err == nil {
		t.Fatal("expected crashing binary to fail initial start")
	}
	// Supervisor is now sleeping in backoff (1s+); stop must wake it immediately.
	stopStart := time.Now()
	stopCtx, stopCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer stopCancel()
	if err := app.stopCaddySupervisor(stopCtx); err != nil {
		t.Fatalf("stopCaddySupervisor in backoff failed: %v", err)
	}
	if elapsed := time.Since(stopStart); elapsed >= 2*time.Second {
		t.Fatalf("stopCaddySupervisor took too long in backoff: %v", elapsed)
	}

	// Verify cleanupStaleEngineTempFiles removes ONLY temp artifacts.
	staleFiles := []string{
		filepath.Join(dataDir, "viya-caddy-12345.tar.gz"),
		filepath.Join(binDir, ".caddy-backup-999"),
		filepath.Join(binDir, ".viya-update-999"),
		filepath.Join(binDir, ".caddy-engine-version-999"),
	}
	staleDir := filepath.Join(dataDir, "viya-caddy-extract-abc")
	if err := os.MkdirAll(staleDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(staleDir, "caddy-new"), []byte("tmp"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, f := range staleFiles {
		if err := os.WriteFile(f, []byte("stale"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	keepFiles := []string{
		filepath.Join(dataDir, "viya.db"),
		filepath.Join(binDir, "caddy"),
		filepath.Join(binDir, "viya"),
		filepath.Join(binDir, ".caddy-engine-version"),
	}
	for _, f := range keepFiles {
		if err := os.WriteFile(f, []byte("keep"), 0644); err != nil {
			t.Fatal(err)
		}
	}

	cleanupStaleEngineTempFiles(dataDir, binDir)

	for _, f := range staleFiles {
		if _, err := os.Stat(f); !os.IsNotExist(err) {
			t.Fatalf("expected stale file to be removed: %s", f)
		}
	}
	if _, err := os.Stat(staleDir); !os.IsNotExist(err) {
		t.Fatalf("expected stale dir to be removed: %s", staleDir)
	}
	for _, f := range keepFiles {
		if _, err := os.Stat(f); err != nil {
			t.Fatalf("expected real file to be preserved: %s (%v)", f, err)
		}
	}
	t.Log("stress round 5 OK: backoff wake & surgical temp cleanup verified")
}
