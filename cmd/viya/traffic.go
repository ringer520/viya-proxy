package main

import (
	"bufio"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

type accessEntry struct {
	Logger   string  `json:"logger"`
	Time     float64 `json:"ts"`
	Status   int     `json:"status"`
	Upload   int64   `json:"bytes_read"`
	Download int64   `json:"size"`
	Duration float64 `json:"duration"`
	Request  struct {
		Host     string `json:"host"`
		Method   string `json:"method"`
		URI      string `json:"uri"`
		RemoteIP string `json:"remote_ip"`
		ClientIP string `json:"client_ip"`
	} `json:"request"`
}

// layer4ConnStat is the per-connection accounting Caddy's layer4 app writes at
// debug level once a connection closes. read maps to client→upstream bytes and
// written to upstream→client bytes; local is "host:port" and network is the
// lower-case protocol name ("tcp"/"udp").
type layer4ConnStat struct {
	Msg     string `json:"msg"`
	Network string `json:"network"`
	Local   string `json:"local"`
	Read    uint64 `json:"read"`
	Written uint64 `json:"written"`
}
type trafficCounters struct {
	Requests int64 `json:"requests"`
	Errors   int64 `json:"errors"`
	Upload   int64 `json:"upload"`
	Download int64 `json:"download"`
}
type trafficPoint struct {
	Hour int64 `json:"hour"`
	trafficCounters
}
type trafficSummary struct {
	Total  trafficCounters `json:"total"`
	Recent trafficCounters `json:"recent"`
	Hourly []trafficPoint  `json:"hourly"`
	// Daily is populated for the 7d and 30d ranges, where 720 hourly points
	// would be more resolution than the panel can draw.
	Daily []trafficDay `json:"daily,omitempty"`
}
type trafficDay struct {
	Day int64 `json:"day"`
	trafficCounters
}

// trafficDayKey groups hourly rows into one local calendar day per site/rule.
type trafficDayKey struct {
	id  int64
	day int64
}

// trafficLocation returns the client's timezone when ?tz=<offsetSeconds> is
// supplied (bounded to valid UTC offsets [-12h, +14h]), falling back to the
// server's local timezone.
func trafficLocation(r *http.Request) *time.Location {
	if r == nil {
		return time.Local
	}
	raw := strings.TrimSpace(r.URL.Query().Get("tz"))
	if raw == "" {
		return time.Local
	}
	offset, err := strconv.Atoi(raw)
	if err != nil || offset < -12*3600 || offset > 14*3600 {
		return time.Local
	}
	return time.FixedZone("client", offset)
}

// dayStartIn returns midnight in loc for an hour bucket.
func dayStartIn(hour int64, loc *time.Location) int64 {
	t := time.Unix(hour, 0).In(loc)
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, loc).Unix()
}

func trafficCutoff(window string, hours int, loc *time.Location) int64 {
	now := time.Now().Unix()
	if window == "24h" {
		return now/3600*3600 - int64(hours-1)*3600
	}
	days := max(1, hours/24)
	return dayStartIn(now, loc) - int64(days-1)*86400
}

func (a *App) initTraffic() error {
	_, err := a.db.Exec(`CREATE TABLE IF NOT EXISTS traffic_hours(site_id INTEGER NOT NULL REFERENCES proxy_hosts(id) ON DELETE CASCADE,hour INTEGER NOT NULL,requests INTEGER NOT NULL,errors INTEGER NOT NULL,upload INTEGER NOT NULL,download INTEGER NOT NULL,PRIMARY KEY(site_id,hour));
	CREATE INDEX IF NOT EXISTS idx_traffic_hours_hour ON traffic_hours(hour);
	CREATE TABLE IF NOT EXISTS traffic_cursors(generation TEXT PRIMARY KEY,offset INTEGER NOT NULL,complete INTEGER NOT NULL DEFAULT 0);
	CREATE TABLE IF NOT EXISTS traffic_files(path TEXT PRIMARY KEY,size INTEGER NOT NULL,mtime INTEGER NOT NULL,offset INTEGER NOT NULL DEFAULT 0,complete INTEGER NOT NULL DEFAULT 0,generation TEXT NOT NULL DEFAULT '');
	CREATE TABLE IF NOT EXISTS site_error_hours(site_id INTEGER NOT NULL REFERENCES proxy_hosts(id) ON DELETE CASCADE,hour INTEGER NOT NULL,status INTEGER NOT NULL,count INTEGER NOT NULL,PRIMARY KEY(site_id,hour,status));
	CREATE INDEX IF NOT EXISTS idx_site_error_hours_hour ON site_error_hours(hour);
	CREATE TABLE IF NOT EXISTS layer4_traffic_hours(rule_id INTEGER NOT NULL REFERENCES layer4_rules(id) ON DELETE CASCADE,hour INTEGER NOT NULL,connections INTEGER NOT NULL,upload INTEGER NOT NULL,download INTEGER NOT NULL,PRIMARY KEY(rule_id,hour));
	CREATE INDEX IF NOT EXISTS idx_layer4_traffic_hours_hour ON layer4_traffic_hours(hour);`)
	if err != nil {
		return err
	}
	// Traffic tables are created here rather than in the versioned migration
	// chain, so upgrade existing databases explicitly. Older traffic_files rows
	// have no generation; ingestion treats an empty value as "unknown identity".
	probe, probeErr := a.db.Query(`SELECT generation FROM traffic_files LIMIT 0`)
	if probeErr == nil {
		probe.Close()
	} else {
		if !strings.Contains(probeErr.Error(), "no such column") {
			return probeErr
		}
		if _, err = a.db.Exec(`ALTER TABLE traffic_files ADD COLUMN generation TEXT NOT NULL DEFAULT ''`); err != nil {
			return err
		}
	}
	return a.seedTrafficCursors()
}

// Recover the committed offset before Caddy can rotate an active file. Older
// builds seeded the cursor from file size, which could include a partial line
// or an unread backlog. Preserve any further progress made by a rotated copy.
func (a *App) seedTrafficCursors() error {
	activePaths := []string{
		filepath.Join(a.dataDir, "access.log"),
		filepath.Join(a.dataDir, "l4-access.log"),
	}
	_, err := a.db.Exec(`INSERT INTO traffic_cursors(generation,offset,complete)
		SELECT generation,MAX(offset),MAX(complete) FROM traffic_files
		WHERE generation IN (
			SELECT generation FROM traffic_files WHERE path IN (?,?) AND generation<>''
		) GROUP BY generation
		ON CONFLICT(generation) DO UPDATE SET offset=excluded.offset
		WHERE traffic_cursors.complete=0 AND traffic_cursors.offset<>excluded.offset`,
		activePaths[0], activePaths[1])
	if err != nil {
		return err
	}
	// Upgrades from pre-generation schemas leave generation='' on existing rows.
	// Seed their committed offset from the active file's first line so a rotation
	// on first startup cannot replay already-counted bytes.
	for _, path := range activePaths {
		var offset int64
		var complete int
		var gen string
		if err := a.db.QueryRow(`SELECT offset,complete,generation FROM traffic_files WHERE path=?`, path).Scan(&offset, &complete, &gen); err != nil || gen != "" || offset <= 0 {
			continue
		}
		f, err := os.Open(path)
		if err != nil {
			continue
		}
		first, readErr := bufio.NewReader(f).ReadBytes('\n')
		f.Close()
		if readErr != nil || len(first) == 0 {
			continue
		}
		gen = trafficGeneration(path, first)
		if _, err := a.db.Exec(`UPDATE traffic_files SET generation=? WHERE path=? AND generation=''`, gen, path); err != nil {
			return err
		}
		if _, err := a.db.Exec(`INSERT INTO traffic_cursors(generation,offset,complete) VALUES(?,?,?)
			ON CONFLICT(generation) DO UPDATE SET offset=MAX(traffic_cursors.offset,excluded.offset),complete=MAX(traffic_cursors.complete,excluded.complete)`,
			gen, offset, complete); err != nil {
			return err
		}
	}
	return nil
}

// trafficGeneration identifies the *content* of a log so the same stream can
// be followed through rename and gzip rotation. The log family is part of the
// identity: Caddy writes the same startup line to every custom log, which used
// to make access.log and a rotated l4-access file share one generation. That
// marked an active file complete and silently stopped ingestion forever.
func trafficGeneration(path string, first []byte) string {
	family := "http"
	if strings.HasPrefix(filepath.Base(path), "l4") {
		family = "l4"
	}
	h := sha256.New()
	_, _ = h.Write([]byte(family))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write(first)
	return fmt.Sprintf("%x", h.Sum(nil))
}

// legacyTrafficGeneration is the content identity used before v0.6.6, when the
// log family was not part of the hash.
func legacyTrafficGeneration(first []byte) string {
	return fmt.Sprintf("%x", sha256.Sum256(first))
}

// inheritedTrafficOffset returns how far a log has already been consumed. Old
// builds recorded cursors under the family-less identity, so an upgrade has to
// probe that too: otherwise every rotated file looks new and gets replayed,
// which double-counts the stored traffic.
func (a *App) inheritedTrafficOffset(generation string, first []byte) (int64, error) {
	for _, candidate := range []string{generation, legacyTrafficGeneration(first)} {
		var offset int64
		err := a.db.QueryRowContext(a.ctx, `SELECT offset FROM traffic_cursors WHERE generation=?`, candidate).Scan(&offset)
		if !errors.Is(err, sql.ErrNoRows) {
			return offset, err
		}
	}
	return 0, nil
}
func normalizedLogHost(host string) string {
	if name, _, err := net.SplitHostPort(host); err == nil {
		host = name
	}
	return strings.ToLower(strings.TrimSuffix(host, "."))
}
func matchLogSite(host string, sites map[string]int64) int64 {
	host = normalizedLogHost(host)
	if id := sites[host]; id != 0 {
		return id
	}
	// Caddy wildcard host matchers cover exactly one DNS label.
	if dot := strings.IndexByte(host, '.'); dot > 0 {
		return sites["*"+host[dot:]]
	}
	return 0
}

type logSitesByListener map[string]map[string]int64

// Both the hourly counters and the per-site preview must resolve a request
// against the same set of exact and wildcard routes. For a preview, check the
// requested ID in this snapshot as well.
func (a *App) logSites(ctx context.Context, requestedID int64) (logSitesByListener, error) {
	rows, err := a.db.QueryContext(ctx, `SELECT id,domain,listener_id FROM proxy_hosts`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	sites := logSitesByListener{}
	found := requestedID == 0
	for rows.Next() {
		var id int64
		var domain, listenerID string
		if err := rows.Scan(&id, &domain, &listenerID); err != nil {
			return nil, err
		}
		found = found || id == requestedID
		if sites[listenerID] == nil {
			sites[listenerID] = map[string]int64{}
		}
		sites[listenerID][normalizedLogHost(domain)] = id
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if !found {
		return nil, sql.ErrNoRows
	}
	return sites, nil
}

func (sites logSitesByListener) match(logger, host string) int64 {
	if strings.HasPrefix(logger, "http.log.error") {
		return 0
	}
	if listenerID, ok := strings.CutPrefix(logger, "http.log.access.viya_access_"); ok {
		return matchLogSite(host, sites[listenerID])
	}
	// Legacy logs omit the listener. Only attribute them if exactly one
	// listener matches, including cases where a wildcard is on another port.
	var id int64
	for _, domains := range sites {
		if candidate := matchLogSite(host, domains); candidate != 0 {
			if id != 0 {
				return 0
			}
			id = candidate
		}
	}
	return id
}

func (a *App) watchTraffic() {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	lastPrune := time.Now()
	for {
		if err := a.ingestTraffic(); err != nil && a.ctx.Err() == nil {
			slog.Warn("traffic log ingestion", "error", err)
		}
		if time.Since(lastPrune) > time.Hour {
			ctx, cancel := context.WithTimeout(a.ctx, 30*time.Second)
			if err := a.pruneTraffic(ctx); err != nil && a.ctx.Err() == nil {
				slog.Warn("traffic history cleanup", "error", err)
			}
			cancel()
			lastPrune = time.Now()
		}
		select {
		case <-a.ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// Hourly statistics use a configurable bounded retention window.

func (a *App) pruneTraffic(ctx context.Context) error {
	policy := a.retention(ctx)
	cutoff := time.Now().Add(-time.Duration(policy.TrafficDays) * 24 * time.Hour).Unix()
	if _, err := a.db.ExecContext(ctx, `DELETE FROM traffic_hours WHERE hour<?`, cutoff); err != nil {
		return err
	}
	if _, err := a.db.ExecContext(ctx, `DELETE FROM layer4_traffic_hours WHERE hour<?`, cutoff); err != nil {
		return err
	}
	// Error breakdown is statistics, not a log: it keeps only counts per
	// site/hour/status and is pruned with the same retention window.
	if _, err := a.db.ExecContext(ctx, `DELETE FROM site_error_hours WHERE hour<?`, cutoff); err != nil {
		return err
	}
	a.trafficCache.invalidate()
	return nil
}
func (a *App) ingestTraffic() error {
	a.trafficMu.Lock()
	defer a.trafficMu.Unlock()
	var paths []string
	for _, pattern := range []string{"access*.log*", "l4*.log*"} {
		found, err := filepath.Glob(filepath.Join(a.dataDir, pattern))
		if err != nil {
			return err
		}
		paths = append(paths, found...)
	}
	sort.Strings(paths)
	for _, path := range paths {
		if !strings.HasSuffix(path, ".log") && !strings.HasSuffix(path, ".log.gz") {
			continue
		}
		if err := a.ingestTrafficFile(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			slog.Warn("ingest traffic log skipped", "path", filepath.Base(path), "error", err)
			continue
		}
	}
	return nil
}
func (a *App) ingestTrafficFile(path string) error {
	active := filepath.Base(path) == "access.log" || filepath.Base(path) == "l4-access.log"
	var info os.FileInfo
	if !active {
		var err error
		info, err = os.Stat(path)
		if err != nil {
			return err
		}
		if a.isTrafficFileComplete(path, info) {
			return nil
		}
	}
	// Offset and completion belong to the path, not to the shared content
	// identity. traffic_cursors is consulted only when a log appears under a
	// new name after rotation, or when an existing path changes identity.
	var (
		offset         int64
		complete       int
		indexedSize    int64
		indexedMtime   int64
		fileGeneration string
		haveFileCursor bool
	)
	if err := a.db.QueryRowContext(a.ctx, `SELECT size,mtime,offset,complete,generation FROM traffic_files WHERE path=?`, path).
		Scan(&indexedSize, &indexedMtime, &offset, &complete, &fileGeneration); err == nil {
		haveFileCursor = true
		// Rotated logs never change once complete; skip them without paying for a
		// gzip header decompression every two seconds.
		if !active && complete != 0 && indexedSize == info.Size() && indexedMtime == info.ModTime().UnixNano() {
			a.markTrafficFileComplete(path, info)
			return nil
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	// Stat the open file descriptor so size/mtime match the bytes we read,
	// even if rotation or a late append happened after the fast-skip os.Stat.
	if info, err = f.Stat(); err != nil {
		return err
	}
	var source io.Reader = f
	if strings.HasSuffix(path, ".gz") {
		z, err := gzip.NewReader(f)
		if err != nil {
			return err
		}
		defer z.Close()
		source = z
	}
	reader := bufio.NewReader(source)
	first, err := reader.ReadBytes('\n')
	if errors.Is(err, io.EOF) {
		return nil
	}
	if err != nil {
		return err
	}
	generation := trafficGeneration(path, first)
	// A stable size and mtime alone do not imply EOF: a previous poll may
	// have stopped at the batch limit, or the file may have been replaced.
	if active && fileGeneration == generation && offset == info.Size() &&
		indexedSize == info.Size() && indexedMtime == info.ModTime().UnixNano() {
		return nil
	}
	// Each file may only contribute the log kind it is named for. Historical
	// files contain both kinds because Caddy used to duplicate every entry to
	// every custom log; ignoring cross-kind lines keeps a re-ingest accurate.
	l4Source := strings.HasPrefix(filepath.Base(path), "l4")
	// A changed first line on an existing path means the file was truncated or
	// recreated (rotation / config reload). A brand-new path is usually a log
	// that was renamed after rotation. In both cases resume from the content
	// cursor so already-consumed bytes are never counted twice.
	if !haveFileCursor || (fileGeneration != "" && fileGeneration != generation) {
		if offset, err = a.inheritedTrafficOffset(generation, first); err != nil {
			return err
		}
	}
	// Unchanged completed archives already returned above. Recheck EOF for
	// changed files, including a late append after a rename.
	complete = 0
	// For .gz files info.Size() is the compressed size while offset is a
	// position in the decompressed stream, so the two are not comparable.
	if !strings.HasSuffix(path, ".gz") && offset > info.Size() {
		// A cursor past EOF comes from a truncated file or from an old shared
		// generation cursor. Those bytes were already accounted for; replaying
		// them would double-count traffic, so resume at the current end and let
		// the next append be ingested normally.
		slog.Warn("traffic log cursor past EOF; skipping already ingested bytes", "path", filepath.Base(path), "offset", offset, "size", info.Size())
		offset = info.Size()
	}
	if offset > 0 {
		if offset < int64(len(first)) {
			return errors.New("流量游标无效")
		}
		if strings.HasSuffix(path, ".gz") {
			if _, err = io.CopyN(io.Discard, reader, offset-int64(len(first))); err != nil {
				if errors.Is(err, io.EOF) {
					_, _ = a.db.ExecContext(a.ctx, `INSERT INTO traffic_files(path,size,mtime,offset,complete,generation) VALUES(?,?,?,?,1,?) ON CONFLICT(path) DO UPDATE SET size=excluded.size,mtime=excluded.mtime,offset=excluded.offset,complete=1,generation=excluded.generation`, path, info.Size(), info.ModTime().UnixNano(), offset, generation)
					return nil
				}
				return err
			}
		} else {
			if _, err = f.Seek(offset, io.SeekStart); err != nil {
				return err
			}
			reader = bufio.NewReader(f)
		}
	} else {
		reader = bufio.NewReader(io.MultiReader(strings.NewReader(string(first)), reader))
	}
	var sites logSitesByListener
	if !l4Source {
		if sites, err = a.logSites(a.ctx, 0); err != nil {
			return err
		}
	}
	// Map Caddy's layer4 connection lines back to rules. The log carries the
	// protocol as "network" and the listen address as "local", which together
	// disambiguate rules that share a port across tcp and udp.
	var l4PortToRule map[string]int64
	if l4Source {
		l4PortToRule = map[string]int64{}
		l4Rows, err := a.db.QueryContext(a.ctx, `SELECT id,listen_port,protocol FROM layer4_rules`)
		if err != nil {
			return err
		}
		for l4Rows.Next() {
			var id int64
			var port int
			var protocol string
			if err = l4Rows.Scan(&id, &port, &protocol); err != nil {
				l4Rows.Close()
				return err
			}
			for _, p := range l4Protocols(protocol) {
				l4PortToRule[p+":"+strconv.Itoa(port)] = id
			}
		}
		err = l4Rows.Err()
		l4Rows.Close()
		if err != nil {
			return err
		}
	}
	var resetAt string
	_ = a.db.QueryRowContext(a.ctx, `SELECT value FROM panel_settings WHERE key='traffic_reset_at'`).Scan(&resetAt)
	resetTime, _ := strconv.ParseFloat(resetAt, 64)
	l4Agg := map[trafficDayKey]*trafficCounters{}
	siteAgg := map[trafficDayKey]*trafficCounters{}
	type errorHourKey struct {
		siteID int64
		hour   int64
		status int
	}
	errAgg := map[errorHourKey]int64{}
	start := offset
	for offset-start < 4<<20 {
		line, e := reader.ReadBytes('\n')
		if e == io.EOF {
			if !active {
				complete = 1
			}
			break
		}
		if e != nil {
			return e
		}
		offset += int64(len(line))
		var event accessEntry
		if json.Unmarshal(line, &event) != nil || event.Time <= 0 || event.Time < resetTime {
			continue
		}
		// Layer4 connection accounting is emitted under the "layer4" logger and
		// has no HTTP status; route it to the per-rule counters instead. Only the
		// "stopped" line carries byte counts — the "started" line is skipped.
		if event.Logger == "layer4" {
			if !l4Source {
				continue
			}
			var l4 layer4ConnStat
			if json.Unmarshal(line, &l4) != nil || l4.Local == "" || l4.Msg != "stopped handling connection; connection stats" {
				continue
			}
			ruleID := l4PortToRule[l4.Network+":"+strconv.Itoa(logEventPort(l4.Local))]
			if ruleID == 0 {
				continue
			}
			hour := int64(event.Time) / 3600 * 3600
			key := trafficDayKey{ruleID, hour}
			c := l4Agg[key]
			if c == nil {
				c = &trafficCounters{}
				l4Agg[key] = c
			}
			c.Requests++
			c.Upload += int64(l4.Read)
			c.Download += int64(l4.Written)
			continue
		}
		if l4Source {
			// A layer4 file also captured HTTP access lines under the old logging
			// config; they duplicate access.log and must not be counted twice.
			continue
		}
		if event.Status < 100 || event.Status > 599 {
			continue
		}
		id := sites.match(event.Logger, event.Request.Host)
		if id == 0 {
			continue
		}
		if event.Upload < 0 {
			event.Upload = 0
		}
		if event.Download < 0 {
			event.Download = 0
		}
		hour := int64(event.Time) / 3600 * 3600
		failures := int64(0)
		if event.Status >= 400 {
			failures = 1
			errAgg[errorHourKey{id, hour, event.Status}]++
		}
		key := trafficDayKey{id, hour}
		c := siteAgg[key]
		if c == nil {
			c = &trafficCounters{}
			siteAgg[key] = c
		}
		c.Requests++
		c.Errors += failures
		c.Upload += event.Upload
		c.Download += event.Download
	}
	// Hold a connection only while committing the aggregates and both cursors.
	tx, err := a.db.BeginTx(a.ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if len(l4Agg) > 0 {
		stmt, prepErr := tx.PrepareContext(a.ctx, `INSERT INTO layer4_traffic_hours(rule_id,hour,connections,upload,download) VALUES(?,?,?,?,?) ON CONFLICT(rule_id,hour) DO UPDATE SET connections=connections+excluded.connections,upload=upload+excluded.upload,download=download+excluded.download`)
		if prepErr != nil {
			return prepErr
		}
		for key, c := range l4Agg {
			if _, err = stmt.ExecContext(a.ctx, key.id, key.day, c.Requests, c.Upload, c.Download); err != nil {
				stmt.Close()
				return err
			}
		}
		stmt.Close()
	}
	if len(siteAgg) > 0 {
		stmt, prepErr := tx.PrepareContext(a.ctx, `INSERT INTO traffic_hours(site_id,hour,requests,errors,upload,download) VALUES(?,?,?,?,?,?) ON CONFLICT(site_id,hour) DO UPDATE SET requests=requests+excluded.requests,errors=errors+excluded.errors,upload=upload+excluded.upload,download=download+excluded.download`)
		if prepErr != nil {
			return prepErr
		}
		for key, c := range siteAgg {
			if _, err = stmt.ExecContext(a.ctx, key.id, key.day, c.Requests, c.Errors, c.Upload, c.Download); err != nil {
				stmt.Close()
				return err
			}
		}
		stmt.Close()
	}
	if len(errAgg) > 0 {
		stmt, prepErr := tx.PrepareContext(a.ctx, `INSERT INTO site_error_hours(site_id,hour,status,count) VALUES(?,?,?,?) ON CONFLICT(site_id,hour,status) DO UPDATE SET count=count+excluded.count`)
		if prepErr != nil {
			return prepErr
		}
		for key, count := range errAgg {
			if _, err = stmt.ExecContext(a.ctx, key.siteID, key.hour, key.status, count); err != nil {
				stmt.Close()
				return err
			}
		}
		stmt.Close()
	}
	// A shorter reader must never move the shared content cursor backwards.
	if _, err = tx.ExecContext(a.ctx, `INSERT INTO traffic_cursors(generation,offset,complete) VALUES(?,?,?) ON CONFLICT(generation) DO UPDATE SET offset=MAX(traffic_cursors.offset,excluded.offset),complete=MAX(traffic_cursors.complete,excluded.complete)`, generation, offset, complete); err != nil {
		return err
	}
	if _, err = tx.ExecContext(a.ctx, `INSERT INTO traffic_files(path,size,mtime,offset,complete,generation) VALUES(?,?,?,?,?,?) ON CONFLICT(path) DO UPDATE SET size=excluded.size,mtime=excluded.mtime,offset=excluded.offset,complete=excluded.complete,generation=excluded.generation`, path, info.Size(), info.ModTime().UnixNano(), offset, complete, generation); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	if complete != 0 {
		a.markTrafficFileComplete(path, info)
	}
	return nil
}

func (a *App) isTrafficFileComplete(path string, info os.FileInfo) bool {
	a.trafficStatMu.Lock()
	defer a.trafficStatMu.Unlock()
	if a.trafficFileStat == nil {
		return false
	}
	entry, ok := a.trafficFileStat[path]
	return ok && entry.complete && entry.size == info.Size() && entry.mtime == info.ModTime().UnixNano()
}

func (a *App) markTrafficFileComplete(path string, info os.FileInfo) {
	a.trafficStatMu.Lock()
	defer a.trafficStatMu.Unlock()
	if a.trafficFileStat == nil {
		a.trafficFileStat = make(map[string]trafficStatEntry)
	}
	a.trafficFileStat[path] = trafficStatEntry{size: info.Size(), mtime: info.ModTime().UnixNano(), complete: true}
}

// trafficWindow resolves ?range= into an hour count. Presets cover 24h/7d/30d
// plus days=N for 1-90 days; the hourly table retains 90 days, so that is the
// real ceiling. Anything unrecognised falls back to the 24-hour view.
func trafficWindow(r *http.Request) (string, int) {
	window := strings.TrimSpace(r.URL.Query().Get("range"))
	switch window {
	case "7d":
		return window, 24 * 7
	case "30d":
		return window, 24 * 30
	case "90d":
		return window, 24 * 90
	}
	if n, ok := parseDaysWindow(window); ok {
		return window, 24 * n
	}
	return "24h", 24
}

func parseDaysWindow(raw string) (int, bool) {
	if !strings.HasPrefix(raw, "days=") {
		return 0, false
	}
	n, err := strconv.Atoi(strings.TrimPrefix(raw, "days="))
	if err != nil || n < 1 || n > 90 {
		return 0, false
	}
	return n, true
}

func (a *App) siteTraffic(w http.ResponseWriter, r *http.Request) {
	a.trafficCache.serve(w, r, "site", func(target http.ResponseWriter) { a.siteTrafficUncached(target, r) })
}

func (a *App) siteTrafficUncached(w http.ResponseWriter, r *http.Request) {
	window, hours := trafficWindow(r)
	loc := trafficLocation(r)
	cutoff := trafficCutoff(window, hours, loc)
	out := map[int64]*trafficSummary{}
	summaryFor := func(id int64) *trafficSummary {
		s := out[id]
		if s == nil {
			s = &trafficSummary{Hourly: []trafficPoint{}}
			out[id] = s
		}
		return s
	}
	// Cumulative totals are aggregated in SQLite, so the per-hour table only
	// has to be scanned for the 24-hour window the panel actually draws.
	totals, err := a.db.QueryContext(r.Context(), `SELECT site_id,SUM(requests),SUM(errors),SUM(upload),SUM(download) FROM traffic_hours GROUP BY site_id`)
	if err != nil {
		fail(w, 500, errors.New("无法读取流量统计"))
		return
	}
	for totals.Next() {
		var id int64
		var counters trafficCounters
		if err = totals.Scan(&id, &counters.Requests, &counters.Errors, &counters.Upload, &counters.Download); err != nil {
			totals.Close()
			fail(w, 500, errors.New("无法读取流量统计"))
			return
		}
		summaryFor(id).Total = counters
	}
	err = totals.Err()
	totals.Close()
	if err != nil {
		fail(w, 500, errors.New("无法读取流量统计"))
		return
	}
	if window == "24h" {
		rows, err := a.db.QueryContext(r.Context(), `SELECT site_id,hour,requests,errors,upload,download FROM traffic_hours WHERE hour>=? ORDER BY hour`, cutoff)
		if err != nil {
			fail(w, 500, errors.New("无法读取流量统计"))
			return
		}
		defer rows.Close()
		for rows.Next() {
			var id int64
			var p trafficPoint
			if err = rows.Scan(&id, &p.Hour, &p.Requests, &p.Errors, &p.Upload, &p.Download); err != nil {
				fail(w, 500, err)
				return
			}
			s := summaryFor(id)
			addTraffic(&s.Recent, p.trafficCounters)
			s.Hourly = append(s.Hourly, p)
		}
		if err = rows.Err(); err != nil {
			fail(w, 500, err)
			return
		}
		writeJSON(w, 200, out)
		return
	}
	// Daily buckets follow the panel's local calendar (local midnight to
	// midnight). Grouping by hour-hour%86400 used UTC days, which in UTC+8 put
	// every request made before 08:00 on the previous day.
	rows, err := a.db.QueryContext(r.Context(), `SELECT site_id,hour,requests,errors,upload,download FROM traffic_hours WHERE hour>=? ORDER BY hour`, cutoff)
	if err != nil {
		fail(w, 500, errors.New("无法读取流量统计"))
		return
	}
	defer rows.Close()
	order := []trafficDayKey{}
	days := map[trafficDayKey]*trafficDay{}
	for rows.Next() {
		var id int64
		var p trafficPoint
		if err = rows.Scan(&id, &p.Hour, &p.Requests, &p.Errors, &p.Upload, &p.Download); err != nil {
			fail(w, 500, err)
			return
		}
		key := trafficDayKey{id, dayStartIn(p.Hour, loc)}
		d := days[key]
		if d == nil {
			d = &trafficDay{Day: key.day}
			days[key] = d
			order = append(order, key)
		}
		addTraffic(&d.trafficCounters, p.trafficCounters)
		addTraffic(&summaryFor(id).Recent, p.trafficCounters)
	}
	if err = rows.Err(); err != nil {
		fail(w, 500, err)
		return
	}
	for _, key := range order {
		s := summaryFor(key.id)
		s.Daily = append(s.Daily, *days[key])
	}
	writeJSON(w, 200, out)
}
func addTraffic(to *trafficCounters, from trafficCounters) {
	to.Requests += from.Requests
	to.Errors += from.Errors
	to.Upload += from.Upload
	to.Download += from.Download
}

// l4Traffic mirrors siteTraffic for layer4 rules. "requests" carries the
// connection count so the panel can reuse the same rendering for both.
func (a *App) l4Traffic(w http.ResponseWriter, r *http.Request) {
	a.trafficCache.serve(w, r, "l4", func(target http.ResponseWriter) { a.l4TrafficUncached(target, r) })
}

func (a *App) l4TrafficUncached(w http.ResponseWriter, r *http.Request) {
	window, hours := trafficWindow(r)
	loc := trafficLocation(r)
	cutoff := trafficCutoff(window, hours, loc)
	out := map[int64]*trafficSummary{}
	summaryFor := func(id int64) *trafficSummary {
		s := out[id]
		if s == nil {
			s = &trafficSummary{Hourly: []trafficPoint{}}
			out[id] = s
		}
		return s
	}
	totals, err := a.db.QueryContext(r.Context(), `SELECT rule_id,SUM(connections),SUM(upload),SUM(download) FROM layer4_traffic_hours GROUP BY rule_id`)
	if err != nil {
		fail(w, 500, errors.New("无法读取流量统计"))
		return
	}
	for totals.Next() {
		var id int64
		var c trafficCounters
		if err = totals.Scan(&id, &c.Requests, &c.Upload, &c.Download); err != nil {
			totals.Close()
			fail(w, 500, errors.New("无法读取流量统计"))
			return
		}
		summaryFor(id).Total = c
	}
	err = totals.Err()
	totals.Close()
	if err != nil {
		fail(w, 500, errors.New("无法读取流量统计"))
		return
	}
	if window == "24h" {
		rows, err := a.db.QueryContext(r.Context(), `SELECT rule_id,hour,connections,upload,download FROM layer4_traffic_hours WHERE hour>=? ORDER BY hour`, cutoff)
		if err != nil {
			fail(w, 500, errors.New("无法读取流量统计"))
			return
		}
		defer rows.Close()
		for rows.Next() {
			var id int64
			var p trafficPoint
			if err = rows.Scan(&id, &p.Hour, &p.Requests, &p.Upload, &p.Download); err != nil {
				fail(w, 500, err)
				return
			}
			s := summaryFor(id)
			addTraffic(&s.Recent, p.trafficCounters)
			s.Hourly = append(s.Hourly, p)
		}
		if err = rows.Err(); err != nil {
			fail(w, 500, err)
			return
		}
		writeJSON(w, 200, out)
		return
	}
	rows, err := a.db.QueryContext(r.Context(), `SELECT rule_id,hour,connections,upload,download FROM layer4_traffic_hours WHERE hour>=? ORDER BY hour`, cutoff)
	if err != nil {
		fail(w, 500, errors.New("无法读取流量统计"))
		return
	}
	defer rows.Close()
	order := []trafficDayKey{}
	days := map[trafficDayKey]*trafficDay{}
	for rows.Next() {
		var id int64
		var p trafficPoint
		if err = rows.Scan(&id, &p.Hour, &p.Requests, &p.Upload, &p.Download); err != nil {
			fail(w, 500, err)
			return
		}
		key := trafficDayKey{id, dayStartIn(p.Hour, loc)}
		d := days[key]
		if d == nil {
			d = &trafficDay{Day: key.day}
			days[key] = d
			order = append(order, key)
		}
		addTraffic(&d.trafficCounters, p.trafficCounters)
		addTraffic(&summaryFor(id).Recent, p.trafficCounters)
	}
	if err = rows.Err(); err != nil {
		fail(w, 500, err)
		return
	}
	for _, key := range order {
		s := summaryFor(key.id)
		s.Daily = append(s.Daily, *days[key])
	}
	writeJSON(w, 200, out)
}
func (a *App) siteAccessLogs(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 1 {
		fail(w, 400, errors.New("站点 ID 无效"))
		return
	}
	sites, err := a.logSites(r.Context(), id)
	if errors.Is(err, sql.ErrNoRows) {
		fail(w, 404, errors.New("站点不存在"))
		return
	}
	if err != nil {
		fail(w, 500, errors.New("无法读取站点访问日志"))
		return
	}
	// Read straight from Caddy's rotating log file. Nothing about a single
	// request is persisted, so this preview is bounded by whatever the engine
	// still keeps on disk.
	events, err := readRecentLogFileWhere(filepath.Join(a.dataDir, "access.log"), 50, func(event map[string]any) bool {
		if caddyLogKind(event) != "access" {
			return false
		}
		request, _ := event["request"].(map[string]any)
		value, _ := request["host"].(string)
		logger, _ := event["logger"].(string)
		return sites.match(logger, value) == id
	})
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			events = []map[string]any{}
		} else {
			fail(w, 500, errors.New("无法读取站点访问日志"))
			return
		}
	}
	writeJSON(w, 200, events)
}
