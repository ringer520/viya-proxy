package main

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func newDDNSTestApp(t *testing.T) (*App, *sql.DB) {
	t.Helper()
	app, db := newTestApp(t)
	app.ctx = context.Background()
	app.masterKey = make([]byte, 32)
	_, err := db.Exec(`CREATE TABLE dns_providers(id INTEGER PRIMARY KEY, name TEXT NOT NULL, provider_type TEXT NOT NULL, credentials_ciphertext BLOB NOT NULL, credentials_nonce BLOB NOT NULL, key_version INTEGER NOT NULL DEFAULT 1, created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP, updated_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP);
CREATE TABLE ddns_records(id INTEGER PRIMARY KEY, name TEXT NOT NULL, comment TEXT NOT NULL DEFAULT 'viya', dns_provider_id INTEGER NOT NULL, zone TEXT NOT NULL, record_name TEXT NOT NULL, record_type TEXT NOT NULL, cname_target TEXT NOT NULL DEFAULT '', ttl_seconds INTEGER NOT NULL DEFAULT 300, interval_minutes INTEGER NOT NULL DEFAULT 5, enabled INTEGER NOT NULL DEFAULT 1, last_ip TEXT NOT NULL DEFAULT '', last_run_at INTEGER NOT NULL DEFAULT 0, next_run_at INTEGER NOT NULL DEFAULT 0, last_error TEXT NOT NULL DEFAULT '', created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP, updated_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP, ip_source TEXT NOT NULL DEFAULT 'http', interface_name TEXT NOT NULL DEFAULT '', interface_ip TEXT NOT NULL DEFAULT '', last_changed_at INTEGER NOT NULL DEFAULT 0, last_success_at INTEGER NOT NULL DEFAULT 0, last_status TEXT NOT NULL DEFAULT '', last_stage TEXT NOT NULL DEFAULT '');
CREATE TABLE ddns_runs(id INTEGER PRIMARY KEY, ddns_record_id INTEGER NOT NULL, observed_ip TEXT NOT NULL DEFAULT '', status TEXT NOT NULL, error_text TEXT NOT NULL DEFAULT '', created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP);
INSERT INTO dns_providers(id,name,provider_type,credentials_ciphertext,credentials_nonce,key_version) VALUES(1,'broken','cloudflare',X'00',X'00',1)`)
	if err != nil {
		t.Fatal(err)
	}
	return app, db
}

// A CNAME record with undecryptable provider credentials fails locally at the
// credentials stage, so these tests never touch the network. The point is only
// whether an attempt was started and persisted immediately after saving.
func saveDDNSRecord(t *testing.T, app *App, enabled string) *httptest.ResponseRecorder {
	t.Helper()
	body := `{"name":"test","dns_provider_id":1,"zone":"example.com","record_name":"home","record_type":"CNAME","cname_target":"target.example.com","ttl_seconds":300,"interval_minutes":5,"enabled":` + enabled + `}`
	req := httptest.NewRequest("POST", "/api/v1/ddns-records", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	app.createDDNSRecord(rec, req)
	return rec
}

func countDDNSRuns(db *sql.DB) int {
	var n int
	_ = db.QueryRow(`SELECT COUNT(*) FROM ddns_runs`).Scan(&n)
	return n
}

func TestSaveDDNSTriggersImmediateUpdate(t *testing.T) {
	app, db := newDDNSTestApp(t)
	defer db.Close()

	rec := saveDDNSRecord(t, app, "true")
	if rec.Code != 201 {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}

	// No ticker is running in this test, so a run within 3 seconds can only
	// have come from the save handler itself.
	deadline := time.Now().Add(3 * time.Second)
	for countDDNSRuns(db) == 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if countDDNSRuns(db) == 0 {
		t.Fatal("saving an enabled task did not start an immediate DDNS update")
	}

	var lastRun, nextRun int64
	if err := db.QueryRow(`SELECT last_run_at,next_run_at FROM ddns_records WHERE id=1`).Scan(&lastRun, &nextRun); err != nil {
		t.Fatal(err)
	}
	if lastRun == 0 {
		t.Fatal("last_run_at was not recorded")
	}
	if nextRun <= time.Now().Unix() {
		t.Fatal("next_run_at was not advanced, the minute ticker would run it twice")
	}
}

func TestDisabledDDNSDoesNotTriggerUpdate(t *testing.T) {
	app, db := newDDNSTestApp(t)
	defer db.Close()

	rec := saveDDNSRecord(t, app, "false")
	if rec.Code != 201 {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	time.Sleep(300 * time.Millisecond)
	if n := countDDNSRuns(db); n != 0 {
		t.Fatalf("a disabled task must not publish DNS immediately, got %d runs", n)
	}
}

func TestRunDDNSOnceSkipsInFlightRecord(t *testing.T) {
	app, db := newDDNSTestApp(t)
	defer db.Close()
	if _, err := db.Exec(`INSERT INTO ddns_records(id,name,dns_provider_id,zone,record_name,record_type,cname_target,enabled) VALUES(1,'test',1,'example.com','home','CNAME','target.example.com',1)`); err != nil {
		t.Fatal(err)
	}
	if _, ok := app.beginDDNSRun(app.ctx, 1); !ok {
		t.Fatal("failed to reserve first run")
	}
	defer app.endDDNSRun(1)
	if _, ok := app.beginDDNSRun(app.ctx, 1); ok {
		t.Fatal("an in-flight task was reserved twice")
	}
	if n := countDDNSRuns(db); n != 0 {
		t.Fatalf("an in-flight record was executed a second time, got %d runs", n)
	}
}

// Hold the old address lookup open even after cancellation. This emulates a
// provider that finishes late without contacting any external DNS service.
type heldDDNSLookup struct {
	started chan struct{}
	release chan struct{}
}

func (h heldDDNSLookup) RoundTrip(*http.Request) (*http.Response, error) {
	select {
	case h.started <- struct{}{}:
	default:
	}
	<-h.release
	return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("192.0.2.10"))}, nil
}

func TestDDNSEditsSupersedeActiveRun(t *testing.T) {
	for _, action := range []string{"edit", "disable", "delete"} {
		t.Run(action, func(t *testing.T) {
			app, db := newDDNSTestApp(t)
			defer db.Close()
			if _, err := db.Exec(`INSERT INTO ddns_records(id,name,dns_provider_id,zone,record_name,record_type,interval_minutes) VALUES(1,'old',1,'example.com','home','A',1440)`); err != nil {
				t.Fatal(err)
			}
			lookup := heldDDNSLookup{make(chan struct{}, 1), make(chan struct{})}
			previous := http.DefaultTransport
			http.DefaultTransport = lookup
			defer func() { http.DefaultTransport = previous }()
			release := func() {
				select {
				case <-lookup.release:
				default:
					close(lookup.release)
				}
			}
			done := make(chan struct{})
			defer func() { release(); <-done }()
			run := httptest.NewRequest("POST", "/ddns-records/1/run", nil)
			run.SetPathValue("id", "1")
			result := httptest.NewRecorder()
			go func() { defer close(done); app.runDDNSRecord(result, run) }()
			select {
			case <-lookup.started:
			case <-time.After(3 * time.Second):
				t.Fatal("old run never started")
			}
			mutate := func(method, body string, fn http.HandlerFunc) {
				req := httptest.NewRequest(method, "/ddns-records/1", strings.NewReader(body))
				req.SetPathValue("id", "1")
				rec := httptest.NewRecorder()
				fn(rec, req)
				if rec.Code/100 != 2 {
					t.Fatalf("mutation: %d %s", rec.Code, rec.Body.String())
				}
			}
			for _, name := range []string{"first", "latest"} {
				mutate("PUT", `{"name":"new","dns_provider_id":1,"zone":"example.com","record_name":"home","record_type":"CNAME","cname_target":"`+name+`.example.com","interval_minutes":5,"enabled":true}`, app.updateDDNSRecord)
			}
			switch action {
			case "disable":
				mutate("PATCH", `{"enabled":false}`, app.toggleDDNSEnabled)
			case "delete":
				mutate("DELETE", "", app.deleteDDNSRecord)
			}
			release()
			<-done
			if result.Code != 409 {
				t.Fatalf("superseded status = %d", result.Code)
			}
			deadline := time.Now().Add(3 * time.Second)
			for {
				app.ddnsMu.Lock()
				running := app.ddnsRunning[1] != nil
				app.ddnsMu.Unlock()
				if !running {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("DDNS execution did not finish")
				}
				time.Sleep(5 * time.Millisecond)
			}
			if action != "edit" {
				if n := countDDNSRuns(db); n != 0 {
					t.Fatalf("%s persisted %d obsolete runs", action, n)
				}
				return
			}
			var observed string
			var interval int64
			if err := db.QueryRow(`SELECT observed_ip,next_run_at-last_run_at FROM ddns_runs JOIN ddns_records ON ddns_records.id=ddns_runs.ddns_record_id`).Scan(&observed, &interval); err != nil {
				t.Fatal(err)
			}
			if n := countDDNSRuns(db); n != 1 || observed != "latest.example.com" || interval != 300 {
				t.Fatalf("runs=%d observed=%s interval=%d, want one latest attempt after 300 seconds", n, observed, interval)
			}
		})
	}
}

func TestExecuteDDNSRecordSupersededBeforeInitialQuery(t *testing.T) {
	app, db := newDDNSTestApp(t)
	defer db.Close()
	if _, err := db.Exec(`INSERT INTO ddns_records(id,name,dns_provider_id,zone,record_name,record_type,cname_target,enabled) VALUES(1,'test',1,'example.com','home','CNAME','target.example.com',1)`); err != nil {
		t.Fatal(err)
	}
	ctx, ok := app.beginDDNSRun(app.ctx, 1)
	if !ok {
		t.Fatal("failed to reserve run")
	}
	defer app.endDDNSRun(1)
	// Simulate an edit/delete cancelling the execution before the initial SELECT.
	app.ddnsMu.Lock()
	app.ddnsChangedLocked(1, false)
	app.ddnsMu.Unlock()
	_, err := app.executeDDNSRecord(ctx, 1, true)
	if !errors.Is(err, errDDNSChanged) {
		t.Fatalf("executeDDNSRecord err = %v, want errDDNSChanged", err)
	}
}
