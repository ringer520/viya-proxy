package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func newApplyTestApp(t *testing.T) *App {
	t.Helper()
	a := stabilityApp(t)
	a.masterKey = bytes.Repeat([]byte{7}, 32)
	a.adminListen = "127.0.0.1:2019"
	if err := a.initListenerSites(); err != nil {
		t.Fatal(err)
	}
	if err := a.initCertificateRequests(); err != nil {
		t.Fatal(err)
	}
	return a
}

func TestApplySerializesStaticDeletion(t *testing.T) {
	a := newApplyTestApp(t)
	root := managedStaticSiteRoot(a, "live.test")
	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(root, "index.html")
	if err := os.WriteFile(file, []byte("home"), 0600); err != nil {
		t.Fatal(err)
	}
	_, err := a.db.Exec(`INSERT INTO proxy_hosts(id,domain,upstream,type,root_path,tls_mode,listener_id)
		VALUES(1,'live.test','','static',?,'none','http-main')`, root)
	if err != nil {
		t.Fatal(err)
	}
	live, err := a.compileConfig(a.ctx)
	if err != nil || !bytes.Contains(live, []byte("live.test")) {
		t.Fatalf("missing test site in compiled config: %v", err)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	resume := sync.OnceFunc(func() { close(release) })
	var loads atomic.Int32
	admin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			w.Write(live)
			return
		}
		body, _ := io.ReadAll(r.Body)
		switch loads.Add(1) {
		case 1:
			close(entered)
			<-release
		case 2:
			if _, err := os.Stat(file); err != nil {
				t.Error("first load removed a file before the deletion was accepted")
			}
			w.WriteHeader(http.StatusInternalServerError)
		case 3:
			if !bytes.Equal(body, live) {
				t.Error("failed delete did not restore the site")
			}
		case 4:
			if bytes.Contains(body, []byte("live.test")) {
				t.Error("retry still contained the deleted site")
			}
		}
	}))
	defer admin.Close()
	defer resume()
	a.adminURL = admin.URL
	a.setCaddyReady(true)
	first := make(chan error, 1)
	go func() { first <- a.apply(a.ctx) }()
	select {
	case <-entered:
	case err := <-first:
		t.Fatalf("apply finished before /load: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("apply did not reach /load")
	}
	req := httptest.NewRequest(http.MethodDelete, "/api/v1/proxy-hosts/1?delete_files=1", nil)
	req.SetPathValue("id", "1")
	rec := httptest.NewRecorder()
	deleted := make(chan struct{})
	go func() {
		a.deleteHost(rec, req)
		close(deleted)
	}()
	select {
	case <-deleted:
		t.Fatalf("delete overtook apply: HTTP %d", rec.Code)
	case <-time.After(100 * time.Millisecond):
	}
	var pending int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM pending_file_deletions").Scan(&pending); err != nil || pending != 0 {
		t.Fatalf("deletion published during previous load: %d, %v", pending, err)
	}
	resume()
	if err := <-first; err != nil {
		t.Fatal(err)
	}
	<-deleted
	if rec.Code != http.StatusBadGateway || loads.Load() != 3 {
		t.Fatalf("expected rejection and recovery, got HTTP %d after %d loads", rec.Code, loads.Load())
	}
	if data, err := os.ReadFile(file); err != nil || string(data) != "home" {
		t.Fatalf("live site lost its homepage: %v", err)
	}
	cp, err := a.readCheckpoint("current")
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(cp.Payload.Tables, func(table tableDump) bool { return table.Name == "proxy_hosts" })
	if i < 0 || len(cp.Payload.Tables[i].Rows) != 1 || cp.Hash != configurationHash(live) {
		t.Fatal("working checkpoint no longer matches the live site")
	}
	if err := a.apply(a.ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(root); !os.IsNotExist(err) || loads.Load() != 4 {
		t.Fatal("successful retry did not clean up the site")
	}
}

func TestAutoBanApplyRetainsTrailingChanges(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		a := &App{ctx: ctx, applyKick: make(chan struct{}, 1)}
		var mu sync.Mutex
		var applied []int
		var revision atomic.Int64
		revision.Store(1)
		go a.runAutoBanApplies(func(context.Context) error {
			mu.Lock()
			applied = append(applied, int(revision.Load()))
			mu.Unlock()
			return nil
		})
		snapshot := func() []int {
			mu.Lock()
			defer mu.Unlock()
			return slices.Clone(applied)
		}
		change := func() {
			a.scheduleAutoBanApply()
			synctest.Wait()
		}
		change()
		time.Sleep(2 * time.Second)
		synctest.Wait()
		revision.Add(1)
		change()
		time.Sleep(12 * time.Second)
		synctest.Wait()
		if got := snapshot(); !slices.Equal(got, []int{1}) {
			t.Fatalf("unthrottled updates: %v", got)
		}
		time.Sleep(2 * time.Second)
		synctest.Wait()
		if got := snapshot(); !slices.Equal(got, []int{1, 2}) {
			t.Fatalf("second update needed another trigger: %v", got)
		}
		for i := 0; i < 10; i++ {
			revision.Add(1)
			change()
			time.Sleep(time.Second)
		}
		time.Sleep(time.Minute)
		synctest.Wait()
		if got := snapshot(); !slices.Equal(got, []int{1, 2, 12}) {
			t.Fatalf("burst was not coalesced into its final version: %v", got)
		}
	})
}

func TestCompileDoesNotConsumeBanExpiry(t *testing.T) {
	a := newApplyTestApp(t)
	_, err := a.db.Exec(`INSERT INTO ip_bans(domain,ip,reason,expires_at) VALUES
		('live.test','192.0.2.1','expired',1),('live.test','192.0.2.2','permanent',0)`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.compileConfig(a.ctx); err != nil {
		t.Fatal(err)
	}
	var loads atomic.Int32
	admin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			io.WriteString(w, `{"apps":{}}`)
		} else {
			loads.Add(1)
		}
	}))
	defer admin.Close()
	a.adminURL = admin.URL
	a.setCaddyReady(true)
	firstPending := a.expireBans(false)
	secondPending := a.expireBans(firstPending)
	if firstPending || secondPending || loads.Load() != 1 {
		t.Fatalf("expected a single reload for the expired rule, got %d", loads.Load())
	}
	var permanent int
	if err := a.db.QueryRow("SELECT count(*) FROM ip_bans WHERE expires_at=0").Scan(&permanent); err != nil || permanent != 1 {
		t.Fatalf("permanent rule was not preserved: %v", err)
	}
}

func TestCaddyAdminProbeRequiresConfiguration(t *testing.T) {
	for _, tc := range []struct {
		status int
		body   string
		ok     bool
	}{
		{404, `{"apps":{}}`, false},
		{200, "not JSON", false},
		{200, `{"ok":true}`, false},
		{200, `{"apps":[]}`, false},
		{200, `{"apps":{}}`, true},
	} {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(tc.status)
			io.WriteString(w, tc.body)
		}))
		got := probeCaddyAdmin(t.Context(), s.Client(), s.URL)
		s.Close()
		if got != tc.ok {
			t.Errorf("HTTP %d %q: got %v, want %v", tc.status, tc.body, got, tc.ok)
		}
	}
}

func TestCaddyReadyOnlyAfterSuccessfulLoad(t *testing.T) {
	a := newApplyTestApp(t)
	mux := http.NewServeMux()
	a.registerRoutes(mux)
	checkHealth := func(running, adminUp, ready bool) {
		t.Helper()
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/health", nil))
		var data map[string]any
		if json.Unmarshal(w.Body.Bytes(), &data) != nil || data["ok"] != true ||
			data["caddy_running"] != running || data["caddy_admin_ready"] != adminUp || data["caddy_ready"] != ready {
			t.Errorf("unexpected health: %s", w.Body.String())
		}
	}
	a.caddyPID.Store(1234)
	checkHealth(true, false, false)
	var loads atomic.Int32
	admin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			io.WriteString(w, `{"apps":{}}`)
			return
		}
		checkHealth(true, true, false)
		if loads.Add(1) == 1 {
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	defer admin.Close()
	a.adminURL = admin.URL
	if err := a.reconcileCaddy(); err == nil || a.applyState.Stage != "failed" || loads.Load() != 2 {
		t.Fatal("first load rejection must leave a retryable failed state after bootstrap recovery")
	}
	checkHealth(true, true, false)
	rec := httptest.NewRecorder()
	a.reapplyConfig(rec, httptest.NewRequest(http.MethodPost, "/api/v1/config/apply", nil))
	if rec.Code != http.StatusNoContent || a.applyState.Stage != "applied" || loads.Load() != 3 {
		t.Fatalf("retry failed: %d %s", rec.Code, rec.Body.String())
	}
	checkHealth(true, true, true)
	a.caddyPID.Store(0)
	checkHealth(false, false, false)
}

func TestFailedEditAfterRecoveryKeepsCaddyReady(t *testing.T) {
	a := newApplyTestApp(t)
	mux := http.NewServeMux()
	a.registerRoutes(mux)
	a.caddyPID.Store(1234)
	a.setCaddyReady(true)

	var loads atomic.Int32
	failRecovery := false
	admin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			io.WriteString(w, `{"apps":{}}`)
			return
		}
		n := loads.Add(1)
		if n == 1 || (failRecovery && n == 4) || n == 3 {
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	defer admin.Close()
	a.adminURL = admin.URL

	// First failed edit recovers the previous live business config: caddy_ready stays true.
	if err := a.apply(a.ctx); err == nil {
		t.Fatal("expected load rejection")
	}
	if !a.isCaddyReady() || a.applyState.Stage != "failed" {
		t.Fatalf("after successful recovery: ready=%v stage=%q, want ready=true stage=failed", a.isCaddyReady(), a.applyState.Stage)
	}

	// If recovery itself fails, caddy_ready must drop to false.
	failRecovery = true
	if err := a.apply(a.ctx); err == nil {
		t.Fatal("expected recovery failure")
	}
	if a.isCaddyReady() {
		t.Fatal("caddy_ready must be false when live recovery fails")
	}
}
