package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestTrafficCacheNormalizesKeysAndEvicts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var cache trafficResponseCache
		calls := 0
		get := func(source, query string) string {
			req := httptest.NewRequest("GET", "/?"+query, nil)
			rec := httptest.NewRecorder()
			cache.serve(rec, req, source, func(w http.ResponseWriter) {
				calls++
				fmt.Fprint(w, calls)
			})
			return rec.Body.String()
		}
		for _, tt := range []struct{ source, query, want string }{
			{"site", "range=24h&tz=0", "1"},
			{"site", "range=bogus&tz=7200&ignored=true", "1"},
			{"site", "range=days=1&tz=0", "2"},
			{"site", "range=7d&tz=3600", "3"},
			{"site", "range=days=07&tz=03600", "3"},
			{"site", "range=7d&tz=0", "4"},
			{"l4", "range=7d&tz=0", "5"},
		} {
			if got := get(tt.source, tt.query); got != tt.want {
				t.Fatalf("%s/%s produced %s, want %s", tt.source, tt.query, got, tt.want)
			}
		}
		cache.invalidate()
		for i := 0; i <= trafficCacheLimit; i++ {
			get("site", fmt.Sprintf("range=7d&tz=%d", i*900))
			time.Sleep(time.Millisecond)
		}
		old := trafficKey(httptest.NewRequest("GET", "/?range=7d&tz=0", nil), "site")
		if _, ok := cache.entries[old]; ok || len(cache.entries) != trafficCacheLimit {
			t.Fatalf("oldest retained=%v, cache size=%d", ok, len(cache.entries))
		}
		time.Sleep(trafficCacheTTL)
		get("l4", "range=30d")
		if len(cache.entries) != 1 {
			t.Fatalf("expired entries were retained, size=%d", len(cache.entries))
		}
	})
}

func TestTrafficResetInvalidatesCachedAndInFlightResponses(t *testing.T) {
	a := stabilityApp(t)
	req := httptest.NewRequest("GET", "/?range=24h", nil)
	a.siteTraffic(httptest.NewRecorder(), req)
	started, resume, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		a.trafficCache.serve(httptest.NewRecorder(), req, "l4", func(w http.ResponseWriter) {
			close(started)
			<-resume
			fmt.Fprint(w, "stale")
		})
	}()
	<-started
	rec := httptest.NewRecorder()
	a.resetTraffic(rec, httptest.NewRequest("POST", "/api/v1/traffic/reset", strings.NewReader(`{"confirmed":true}`)))
	close(resume)
	<-done
	if rec.Code != 200 || len(a.trafficCache.entries) != 0 {
		t.Fatalf("reset status=%d, retained entries=%d", rec.Code, len(a.trafficCache.entries))
	}
}

func TestPruneTrafficInvalidatesCache(t *testing.T) {
	a := stabilityApp(t)
	req := httptest.NewRequest("GET", "/?range=24h", nil)
	a.siteTraffic(httptest.NewRecorder(), req)
	if len(a.trafficCache.entries) != 1 {
		t.Fatalf("expected 1 cached entry, got %d", len(a.trafficCache.entries))
	}
	if err := a.pruneTraffic(a.ctx); err != nil {
		t.Fatal(err)
	}
	if len(a.trafficCache.entries) != 0 {
		t.Fatalf("pruneTraffic left %d stale cache entries", len(a.trafficCache.entries))
	}
}
