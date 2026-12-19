package main

import (
	"bytes"
	"net/http"
	"sync"
	"time"
)

// Aggregated traffic is read by the panel every few seconds from several
// widgets at once. The underlying queries scan traffic_hours, so a short cache
// removes duplicate work without making the numbers visibly stale: the UI's
// own refresh interval is at least 5 seconds.
const (
	trafficCacheTTL   = 3 * time.Second
	trafficCacheLimit = 32
)

type trafficCacheKey struct {
	source string
	days   int // zero selects the rolling 24-hour window
	local  bool
	offset int
}

func trafficKey(r *http.Request, source string) trafficCacheKey {
	key := trafficCacheKey{source: source}
	window, hours := trafficWindow(r)
	if window != "24h" {
		key.days = hours / 24
		loc := trafficLocation(r)
		// Server-local calendars can have DST transitions, while explicit
		// client offsets are fixed. The hourly window ignores timezone.
		key.local = loc == time.Local
		if !key.local {
			_, key.offset = time.Now().In(loc).Zone()
		}
	}
	return key
}

type trafficCacheEntry struct {
	body   []byte
	header http.Header
	status int
	at     time.Time
}

type trafficResponseCache struct {
	mu         sync.Mutex
	entries    map[trafficCacheKey]trafficCacheEntry
	generation uint64
}

// captureResponse lets the existing handlers keep using writeJSON/fail while
// the wrapper buffers one response for reuse. Traffic handlers never stream.
type captureResponse struct {
	header http.Header
	body   bytes.Buffer
	status int
}

func (c *captureResponse) Header() http.Header { return c.header }
func (c *captureResponse) Write(p []byte) (int, error) {
	if c.status == 0 {
		c.status = http.StatusOK
	}
	return c.body.Write(p)
}
func (c *captureResponse) WriteHeader(status int) {
	if c.status == 0 {
		c.status = status
	}
}

func (c *trafficResponseCache) invalidate() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.generation++
	clear(c.entries)
}

func (c *trafficResponseCache) store(key trafficCacheKey, entry trafficCacheEntry, generation uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	// A query started before a reset must not repopulate the cleared cache.
	if generation != c.generation {
		return
	}
	if c.entries == nil {
		c.entries = make(map[trafficCacheKey]trafficCacheEntry)
	}
	entry.at = time.Now()
	var oldestKey trafficCacheKey
	var oldest time.Time
	for k, e := range c.entries {
		if entry.at.Sub(e.at) >= trafficCacheTTL {
			delete(c.entries, k)
		} else if oldest.IsZero() || e.at.Before(oldest) {
			oldestKey, oldest = k, e.at
		}
	}
	if _, exists := c.entries[key]; !exists && len(c.entries) >= trafficCacheLimit {
		delete(c.entries, oldestKey)
	}
	c.entries[key] = entry
}

func (c *trafficResponseCache) serve(w http.ResponseWriter, r *http.Request, source string, produce func(http.ResponseWriter)) {
	key := trafficKey(r, source)
	c.mu.Lock()
	entry, ok := c.entries[key]
	generation := c.generation
	c.mu.Unlock()
	if !ok || time.Since(entry.at) >= trafficCacheTTL {
		capture := &captureResponse{header: make(http.Header)}
		produce(capture)
		// The handler is finished. Both buffers are immutable from here on.
		entry = trafficCacheEntry{header: capture.header, body: capture.body.Bytes(), status: capture.status}
		if entry.status == http.StatusOK {
			c.store(key, entry, generation)
		}
	}
	for name, values := range entry.header {
		for _, value := range values {
			w.Header().Add(name, value)
		}
	}
	if entry.status != 0 {
		w.WriteHeader(entry.status)
	}
	_, _ = w.Write(entry.body)
}
