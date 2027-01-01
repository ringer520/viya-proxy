package main

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"viya/internal/secretstore"
)

// SecurityHeaders is the response-header policy injected for a site.
//
// Inherit marks a site that keeps following its parent policy, so a
// "apply to existing sites" run knows which rows it may overwrite. When
// Enabled is false the site carries no policy at all.
type SecurityHeaders struct {
	Mode           string `json:"mode,omitempty"`
	Enabled        bool   `json:"enabled"`
	Inherit        bool   `json:"inherit"`
	FrameOptions   string `json:"frame_options,omitempty"`
	NoSniff        bool   `json:"nosniff"`
	HSTS           bool   `json:"hsts"`
	ReferrerPolicy string `json:"referrer_policy,omitempty"`
	CSP            string `json:"csp,omitempty"`
}

type Host struct {
	PolicySource        string             `json:"policy_source,omitempty"`
	ID                  int64              `json:"id"`
	Name                string             `json:"name"`
	Tags                []string           `json:"tags"`
	Domain              string             `json:"domain"`
	ListenerID          string             `json:"listener_id"`
	CertificateSource   *CertificateSource `json:"certificate_source,omitempty"`
	Upstream            string             `json:"upstream"`
	Enabled             bool               `json:"enabled"`
	TLSMode             string             `json:"tls_mode"`
	Path                string             `json:"path"`
	IconColor           string             `json:"icon_color"`
	DNSProviderID       *int64             `json:"dns_provider_id,omitempty"`
	CustomCertificateID *int64             `json:"custom_certificate_id,omitempty"`
	CustomHeaders       map[string]string  `json:"custom_headers"`
	BasicAuthEnabled    bool               `json:"basic_auth_enabled"`
	BasicAuthUser       string             `json:"basic_auth_user,omitempty"`
	BasicAuthPassword   string             `json:"basic_auth_password,omitempty"`
	PasswordHash        string             `json:"-"`
	IPAllowlist         []string           `json:"ip_allowlist"`
	IPDenylist          []string           `json:"ip_denylist"`
	RateLimitRequests   int                `json:"rate_limit_requests"`
	RateLimitWindow     string             `json:"rate_limit_window,omitempty"`
	Type                string             `json:"type"`
	RootPath            string             `json:"root_path,omitempty"`
	// Static sites: fall back to index.html for client-side routing, and let
	// visitors browse the directory listing. File-service sites use Browse as
	// their web directory listing switch.
	SpaFallback    bool            `json:"spa_fallback"`
	Browse         bool            `json:"browse"`
	RedirectTarget string          `json:"redirect_target,omitempty"`
	RedirectStatus   int             `json:"redirect_status,omitempty"`
	RedirectKeepPath bool            `json:"redirect_keep_path"`
	SecurityHeaders  SecurityHeaders `json:"security_headers"`
	MaxBodyBytes     int64           `json:"max_body_bytes"`
	AllowedMethods   []string        `json:"allowed_methods"`
	HideServer       bool            `json:"hide_server"`
	// Path rewriting: strip the matched Path prefix before forwarding, and/or
	// rewrite the request path to a fixed target. Both apply to every site type.
	StripPrefix bool   `json:"strip_prefix"`
	RewriteTo   string `json:"rewrite_to,omitempty"`
	// Upstream connection tuning (proxy sites only). Streaming disables response
	// buffering so SSE / token-by-token output reaches the browser immediately.
	Streaming             bool   `json:"streaming"`
	UpstreamHost          string `json:"upstream_host,omitempty"`
	UpstreamTLSServerName string `json:"upstream_tls_server_name,omitempty"`
	UpstreamSkipTLSVerify bool   `json:"upstream_skip_tls_verify"`
	DialTimeout           string `json:"dial_timeout,omitempty"`
	ResponseHeaderTimeout string `json:"response_header_timeout,omitempty"`
	// Maintenance short-circuits the final handler with a 503 page while keeping
	// the security middleware chain (headers, rate limit) active.
	Maintenance        bool   `json:"maintenance"`
	MaintenanceMessage string `json:"maintenance_message,omitempty"`
	Version            int64  `json:"version"`
}

type Layer4Rule struct {
	Runtime       *forwardRuntime `json:"runtime,omitempty"`
	ID            int64           `json:"id"`
	Name          string          `json:"name"`
	ListenAddress string          `json:"listen_address"`
	ListenPort    int             `json:"listen_port"`
	Upstream      string          `json:"upstream_address"`
	Protocol      string          `json:"protocol"`
	ProxyProtocol string          `json:"proxy_protocol,omitempty"`
	Enabled       bool            `json:"enabled"`
	Version       int64           `json:"version"`
}

type App struct {
	trafficMu      sync.Mutex
	trafficCache   trafficResponseCache
	caddyPID          atomic.Int64
	caddyMu           sync.Mutex
	caddyBaseBin      string
	caddyConfigPath   string
	caddySupervising  bool
	caddyReloadCh     chan chan error
	caddyStopCh       chan chan struct{}
	caddyReloading    atomic.Bool
	caddyVersionStr   string
	caddyEngineTagStr string
	applyStateMu      sync.RWMutex
	applyState     ApplyState
	configMu       sync.RWMutex
	listenerMu     sync.Mutex
	db             *sql.DB
	adminURL       string
	adminListen    string
	panelListen    string
	caddyBin       string
	mu             sync.Mutex
	secureCookies  bool
	trustedProxies []*net.IPNet
	ctx            context.Context
	caddyAdminUp   atomic.Bool
	caddyReady     atomic.Bool
	masterKey      []byte
	ddnsMu         sync.Mutex
	certProgressMu sync.RWMutex
	certProgress   map[string]certificateProgress
	dataDir        string
	failCounts     map[string][]time.Time
	applyKick      chan struct{}
	ddnsRunning    map[int64]*ddnsExecution
	ddnsFailures   map[int64]int
	alertMu        sync.Mutex
	alertLast      map[string]time.Time
	healthMu       sync.RWMutex
	health         map[int64]upstreamHealth
	banPolicyCache atomic.Value
	// panelAccessCache holds panelAccessRules; read on every panel request so
	// the guard never touches SQLite on the hot path.
	panelAccessCache atomic.Value
	// Local interface addresses, refreshed lazily, let the guard recognise a
	// request that originated on this host (SSH tunnel recovery path).
	localAddrsMu sync.Mutex
	localAddrs   map[netip.Addr]bool
	localAddrsAt time.Time
	// Hostnames currently reverse-proxying to the panel, discovered from the
	// site table so the one-switch mode needs no manual list.
	panelDomainsMu    sync.Mutex
	panelDomainsCache map[string]bool
	panelDomainsAt    time.Time
	nextBanExpiry     atomic.Int64
	trafficStatMu     sync.Mutex
	trafficFileStat   map[string]trafficStatEntry
	certLeafMu        sync.Mutex
	certLeafCache     map[string]certLeafEntry
}

type trafficStatEntry struct {
	size     int64
	mtime    int64
	complete bool
}

type certLeafEntry struct {
	size     int64
	mtime    int64
	dnsNames []string
	notAfter time.Time
}

var domainRE = regexp.MustCompile(`(?i)^(?:\*\.)?(?:[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.)*[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)
var headerNameRE = regexp.MustCompile(`^[A-Za-z0-9!#$%&'*+.^_` + "`" + `|~-]+$`)

func defaultCaddyBinPath() string {
	if explicit := strings.TrimSpace(os.Getenv("VIYA_CADDY_BIN")); explicit != "" {
		return explicit
	}
	cwdCandidate := filepath.Join("bin", "caddy")
	if caddyBinaryAvailable(cwdCandidate) {
		if abs, err := filepath.Abs(cwdCandidate); err == nil {
			return abs
		}
		return cwdCandidate
	}
	if selfPath, err := os.Executable(); err == nil && selfPath != "" {
		sibling := filepath.Join(filepath.Dir(selfPath), "caddy")
		if caddyBinaryAvailable(sibling) {
			return sibling
		}
	}
	if abs, err := filepath.Abs(cwdCandidate); err == nil {
		return abs
	}
	return cwdCandidate
}

func main() {
	// Never treat a stray argument as "start the server". `viya version` used
	// to launch a full second panel with its own data directory.
	if runCLI(os.Args[1:]) {
		return
	}
	runCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	dataDir := env("VIYA_DATA_DIR", "./data")
	// Static-site roots below the managed tree must be absolute; resolve the
	// data directory once so a relative VIYA_DATA_DIR (e.g. the default "./data")
	// never produces a relative root that prepareSiteStorage would reject.
	if abs, err := filepath.Abs(dataDir); err == nil {
		dataDir = abs
	}
	if err := os.MkdirAll(dataDir, 0700); err != nil {
		slog.Error("create data dir", "error", err)
		os.Exit(1)
	}
	releaseLock, lockErr := acquireInstanceLock(dataDir)
	if lockErr != nil {
		slog.Error("instance lock unavailable", "error", lockErr,
			"hint", "stop the other Viya process using this data directory, or point VIYA_DATA_DIR at the intended one")
		os.Exit(1)
	}
	defer releaseLock()
	if err := migrateLegacyDatabaseFilename(dataDir); err != nil {
		slog.Error("migrate legacy database filename", "error", err)
		os.Exit(1)
	}
	// PRAGMAs are per-connection: running them once after Open only configures
	// the first pooled connection, so any second connection would fail fast
	// with SQLITE_BUSY and run without foreign-key enforcement. They go in the
	// DSN instead so every connection the pool opens inherits them.
	dbPath := filepath.ToSlash(filepath.Join(dataDir, "viya.db"))
	dsn := "file:" + dbPath + "?_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		slog.Error("open database", "error", err)
		os.Exit(1)
	}
	// WAL (set in migrateSchema) allows concurrent readers next to one writer,
	// so the pool can serve several GETs while a write commits. busy_timeout
	// makes a writer wait for the lock instead of failing with "database is
	// locked". Keep writes short: the limit bounds concurrency, it does not
	// make long transactions safe.
	db.SetMaxOpenConns(4)
	db.SetMaxIdleConns(4)
	if err := migrateSchema(db); err != nil {
		slog.Error("database migration failed", "error", err)
		os.Exit(1)
	}
	masterKeyPath := env("VIYA_MASTER_KEY_FILE", filepath.Join(dataDir, "master.key"))
	if err := os.MkdirAll(filepath.Dir(masterKeyPath), 0700); err != nil {
		slog.Error("create master key directory", "error", err)
		os.Exit(1)
	}
	masterKey, err := secretstore.LoadOrCreateKey(masterKeyPath)
	if err != nil {
		slog.Error("load master key", "error", err)
		os.Exit(1)
	}
	if err := migrateDNSProviderAAD(db, masterKey); err != nil {
		slog.Error("migrate DNS provider encryption namespace", "error", err)
		os.Exit(1)
	}
	secureCookies := env("VIYA_COOKIE_SECURE", "true") != "false"
	trustedProxies, err := parseTrustedProxies(env("VIYA_TRUSTED_PROXIES", "127.0.0.1,::1"))
	if err != nil {
		slog.Error("invalid trusted proxy list", "error", err)
		os.Exit(1)
	}
	adminURL := env("VIYA_CADDY_ADMIN", "http://127.0.0.1:2019")
	adminListen, err := caddyAdminListen(adminURL)
	if err != nil {
		slog.Error("invalid Caddy Admin API address", "error", err)
		os.Exit(1)
	}
	baseBin := defaultCaddyBinPath()
	activeBin, activeTag := resolveCaddyBinary(baseBin, dataDir)
	cleanupStaleEngineTempFiles(dataDir, filepath.Dir(activeBin))
	app := &App{db: db, adminURL: adminURL, adminListen: adminListen, caddyBin: activeBin, caddyBaseBin: baseBin, caddyReloadCh: make(chan chan error, 1), caddyStopCh: make(chan chan struct{}, 1), caddyEngineTagStr: activeTag, secureCookies: secureCookies, trustedProxies: trustedProxies, ctx: runCtx, masterKey: masterKey, dataDir: dataDir, failCounts: make(map[string][]time.Time), certProgress: make(map[string]certificateProgress), applyKick: make(chan struct{}, 1)}
	app.refreshCaddyMetadata()
	app.configureProgramLogging()
	app.loadApplicationJournal()
	if err := app.initListenerSites(); err != nil {
		slog.Error("migrate listener sites", "error", err)
		os.Exit(1)
	}
	if err := app.initTraffic(); err != nil {
		slog.Error("initialize traffic statistics", "error", err)
		os.Exit(1)
	}
	if err := app.initCertificateRequests(); err != nil {
		slog.Error("initialize certificate requests", "error", err)
		os.Exit(1)
	}
	if err := ensureColumn(db, "ip_bans", "source", "TEXT NOT NULL DEFAULT 'auto'"); err != nil {
		slog.Error("initialize editable bans", "error", err)
		os.Exit(1)
	}
	if err := app.startCaddy(dataDir); err != nil {
		slog.Warn("Caddy is not ready; API will start in degraded mode", "error", err)
	}
	mux := http.NewServeMux()
	app.registerRoutes(mux)
	go app.ddnsWorker()
	go app.healthWorker()
	go app.watchAccessLogs()
	go app.watchBanExpiry()
	go app.watchTraffic()
	go app.applyWorker()
	addr := env("VIYA_LISTEN", defaultPanelListen)
	if _, err := app.restoreExpiredPanelPort(runCtx); err != nil {
		slog.Error("restore expired panel port", "error", err)
		os.Exit(1)
	}
	var configuredPort string
	if err := db.QueryRow(`SELECT value FROM panel_settings WHERE key='listen_port'`).Scan(&configuredPort); err == nil {
		host, _, splitErr := net.SplitHostPort(addr)
		if splitErr == nil {
			addr = net.JoinHostPort(host, configuredPort)
		}
	}
	// Bind before announcing readiness: a port clash must fail loudly with an
	// actionable message instead of logging "listening" and then dying. The
	// wildcard probe must run before our own loopback companions are bound.
	warnOnSharedPanelPort(addr)
	listeners, boundAddrs, err := openPanelListeners(addr)
	if err != nil {
		slog.Error("panel port unavailable",
			"address", addr,
			"error", err,
			"hint", "another process is already bound to this address; stop it or change VIYA_LISTEN / the panel port setting")
		os.Exit(1)
	}
	app.panelListen = addr
	go app.watchPanelConfirmation()
	go app.watchAccessRules()
	go app.watchRecoveryBackups()
	slog.Info("Viya API listening", "address", addr, "addresses", boundAddrs, "data_dir", dataDir,
		"version", version, "commit", buildCommit, "pid", os.Getpid())
	warnLoopbackSelfProxies(runCtx, db, boundAddrs)
	// WriteTimeout must stay above the slowest business operation (DDNS run 35s,
	// configuration import 90s); otherwise Go truncates a response after the
	// work already succeeded and operators retry the same import twice.
	server := &http.Server{Handler: securityHeaders(requestIDMiddleware(recoverPanic(app.panelAccessGuard(mux)))), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 120 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 1 << 20}
	// Every listener shares this server (and therefore one handler, one set of
	// sessions and one database). Shutdown closes all of them together.
	serveErr := make(chan error, len(listeners))
	for _, ln := range listeners {
		go func(l net.Listener) { serveErr <- server.Serve(l) }(ln)
	}
	consumed := 0
	select {
	case err := <-serveErr:
		consumed = 1
		if !errors.Is(err, http.ErrServerClosed) {
			slog.Error("http server", "error", err)
			os.Exit(1)
		}
	case <-runCtx.Done():
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	if err := server.Shutdown(shutdownCtx); err != nil {
		slog.Warn("HTTP server shutdown", "error", err)
	}
	for i := consumed; i < len(listeners); i++ {
		if err := <-serveErr; err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Warn("HTTP server serve", "error", err)
		}
	}
	// A non-zero planned restart also works under Restart=on-failure, while
	// Restart=always ignores the code. Shutdown above has already drained all
	// in-flight requests before we hand over to the service manager.
	if plannedRestart.Load() != 0 {
		os.Exit(plannedRestartExitCode)
	}
}

