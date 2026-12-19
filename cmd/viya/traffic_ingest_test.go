package main

import (
	"compress/gzip"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func trafficLogApp(t *testing.T) *App {
	t.Helper()
	a := stabilityApp(t)
	if err := a.initListenerSites(); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`INSERT INTO proxy_hosts(id,domain,listener_id,upstream)
		VALUES(1,'app.test','https443','http://127.0.0.1:9000')`); err != nil {
		t.Fatal(err)
	}
	return a
}

func pollTrafficLog(t *testing.T, a *App, path string, want int) {
	t.Helper()
	if err := a.ingestTrafficFile(path); err != nil {
		t.Fatal(err)
	}
	var got int
	if err := a.db.QueryRow(`SELECT COALESCE(SUM(requests),0) FROM traffic_hours`).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("after polling %s: got %d requests, want %d", filepath.Base(path), got, want)
	}
}

func TestTrafficRestartBeforeRotation(t *testing.T) {
	first := `{"ts":101,"status":200,"request":{"host":"app.test"}}` + "\n"
	second := `{"ts":102,"status":500,"request":{"host":"app.test"}}` + "\n"
	both := first + second
	partial := first + second[:len(second)/2]
	// A non-request record fills the first batch, leaving the final request
	// pending despite an unchanged size and mtime.
	backlog := first + strings.Repeat(" ", 4<<20) + "{}\n" + second
	for _, test := range []struct {
		name, initial, atRestart, atRotation string
		gzip                                 bool
		prepareCursor                        string
	}{
		{"rename", first, both, both, false, ""},
		{"compressed", first, both, both, true, ""},
		{"partial", partial, partial, both, true, ""},
		{"backlog", backlog, backlog, backlog, false, ""},
		{"new-generation", first, second, second, false, ""},
		{"missing-cursor", first, both, both, false, "DELETE FROM traffic_cursors"},
		{"uncommitted-seed", first, both, both, false, fmt.Sprintf("UPDATE traffic_cursors SET offset=%d", len(both))},
	} {
		t.Run(test.name, func(t *testing.T) {
			a := trafficLogApp(t)
			active := filepath.Join(a.dataDir, "access.log")
			write := func(content string) {
				t.Helper()
				if err := os.WriteFile(active, []byte(content), 0600); err != nil {
					t.Fatal(err)
				}
			}
			write(test.initial)
			pollTrafficLog(t, a, active, 1)
			if test.atRestart != test.initial {
				write(test.atRestart)
			}
			if test.prepareCursor != "" {
				if _, err := a.db.Exec(test.prepareCursor); err != nil {
					t.Fatal(err)
				}
			}
			a = &App{db: a.db, dataDir: a.dataDir, ctx: a.ctx}
			if err := a.initTraffic(); err != nil {
				t.Fatal(err)
			}
			if test.atRotation != test.atRestart {
				write(test.atRotation)
			}
			rotated := filepath.Join(a.dataDir, "access-rotated.log")
			if test.gzip {
				rotated += ".gz"
				archive, err := os.Create(rotated)
				if err != nil {
					t.Fatal(err)
				}
				z := gzip.NewWriter(archive)
				if _, err := z.Write([]byte(test.atRotation)); err != nil {
					t.Fatal(err)
				}
				if err := z.Close(); err != nil {
					t.Fatal(err)
				}
				if err := archive.Close(); err != nil {
					t.Fatal(err)
				}
				if err := os.Remove(active); err != nil {
					t.Fatal(err)
				}
			} else if err := os.Rename(active, rotated); err != nil {
				t.Fatal(err)
			}
			pollTrafficLog(t, a, rotated, 2)
			pollTrafficLog(t, a, rotated, 2)
		})
	}
}

func TestTrafficIdleFileSkipsWritesWithoutLosingNewData(t *testing.T) {
	a := trafficLogApp(t)
	path := filepath.Join(a.dataDir, "access.log")
	line := func(ts int) string {
		return fmt.Sprintf(`{"ts":%d,"status":200,"request":{"host":"app.test"}}`+"\n", ts)
	}
	stamp := time.Unix(1_700_000_000, 0)
	write := func(content string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, stamp, stamp); err != nil {
			t.Fatal(err)
		}
	}
	changes := func() int {
		t.Helper()
		var n int
		if err := a.db.QueryRow("SELECT total_changes()").Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	write(line(1))
	pollTrafficLog(t, a, path, 1)
	before := changes()
	for range 3 {
		pollTrafficLog(t, a, path, 1)
	}
	if delta := changes() - before; delta != 0 {
		t.Fatalf("idle polling changed %d SQLite rows, want 0", delta)
	}
	write(line(1) + line(2))
	pollTrafficLog(t, a, path, 2)
	write(line(3)) // Truncate and restart.
	pollTrafficLog(t, a, path, 3)
	write(line(4)) // Recreated with identical size and mtime.
	pollTrafficLog(t, a, path, 4)
	write(line(5) + strings.Repeat(" ", 4<<20) + "{}\n" + line(6))
	pollTrafficLog(t, a, path, 5)
	pollTrafficLog(t, a, path, 6)
}

func TestSiteAccessLogsAndTrafficAgreeAcrossListeners(t *testing.T) {
	a := trafficLogApp(t)
	if _, err := a.db.Exec(`INSERT INTO proxy_hosts(id,domain,listener_id,upstream) VALUES
		(2,'app.test','https8443','http://127.0.0.1:9001'),
		(3,'*.test','https443','http://127.0.0.1:9002'),
		(4,'exact.test','https443','http://127.0.0.1:9003'),
		(5,'another.test','https8443','http://127.0.0.1:9004')`); err != nil {
		t.Fatal(err)
	}
	// The last three lines are ambiguous or refer to a removed listener.
	content := `{"ts":1,"status":200,"logger":"http.log.access.viya_access_https443","request":{"host":"app.test"}}
{"ts":2,"status":500,"logger":"http.log.access.viya_access_https8443","request":{"host":"APP.test:8443"}}
{"ts":3,"status":201,"logger":"http.log.access.viya_access_https443","request":{"host":"wild.test"}}
{"ts":4,"status":202,"logger":"http.log.access","request":{"host":"exact.test"}}
{"ts":5,"status":203,"logger":"http.log.access","request":{"host":"app.test"}}
{"ts":6,"status":204,"logger":"http.log.access","request":{"host":"another.test"}}
{"ts":7,"status":205,"logger":"http.log.access.viya_access_deleted","request":{"host":"exact.test"}}
`
	path := filepath.Join(a.dataDir, "access.log")
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	pollTrafficLog(t, a, path, 4)
	for id, status := range map[string]int{"1": 200, "2": 500, "3": 201, "4": 202, "5": 0} {
		req := httptest.NewRequest("GET", "/api/v1/proxy-hosts/"+id+"/logs", nil)
		req.SetPathValue("id", id)
		rec := httptest.NewRecorder()
		a.siteAccessLogs(rec, req)
		var events []accessEntry
		if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &events) != nil {
			t.Fatalf("site %s: %d %s", id, rec.Code, rec.Body)
		}
		if status == 0 {
			if len(events) != 0 {
				t.Fatalf("ambiguous entry attributed to site %s: %+v", id, events)
			}
		} else if len(events) != 1 || events[0].Status != status {
			t.Fatalf("site %s: got %+v, want only %d", id, events, status)
		}
		var requests, failures int
		if err := a.db.QueryRow(`SELECT COALESCE(SUM(requests),0),COALESCE(SUM(errors),0) FROM traffic_hours WHERE site_id=?`, id).Scan(&requests, &failures); err != nil {
			t.Fatal(err)
		}
		if requests != len(events) || (failures == 1) != (status >= 400) {
			t.Fatalf("site %s has %d requests and %d failures, logs: %+v", id, requests, failures, events)
		}
	}
}

func TestSeedTrafficCursorsUpgradesLegacyEmptyGeneration(t *testing.T) {
	a := trafficLogApp(t)
	first := `{"ts":101,"status":200,"request":{"host":"app.test"}}` + "\n"
	second := `{"ts":102,"status":200,"request":{"host":"app.test"}}` + "\n"
	active := filepath.Join(a.dataDir, "access.log")
	if err := os.WriteFile(active, []byte(first+second), 0600); err != nil {
		t.Fatal(err)
	}
	// Simulate an existing pre-generation traffic_files row that already consumed `first`.
	if _, err := a.db.Exec(`INSERT INTO traffic_files(path,size,mtime,offset,complete,generation) VALUES(?,?,0,?,0,'')`, active, len(first), len(first)); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`INSERT INTO traffic_hours(site_id,hour,requests,errors,upload,download) VALUES(1,0,1,0,0,0)`); err != nil {
		t.Fatal(err)
	}
	if err := a.seedTrafficCursors(); err != nil {
		t.Fatal(err)
	}
	rotated := filepath.Join(a.dataDir, "access-rotated.log")
	if err := os.Rename(active, rotated); err != nil {
		t.Fatal(err)
	}
	// Rotating immediately on upgrade must inherit the committed offset (len(first))
	// and count only `second` (+1 -> total 2), never replaying `first`.
	pollTrafficLog(t, a, rotated, 2)
}
