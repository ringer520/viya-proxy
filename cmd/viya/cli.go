package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

type cliAction int

const (
	cliStart cliAction = iota
	cliVersion
	cliHelp
	cliInstallCaddy
)

const cliUsage = `Viya - Caddy reverse proxy manager

Usage:
  viya                      Start the panel (no arguments)
  viya install-caddy        Download and install the matching Caddy engine
    [--force] [--tag TAG]
  viya version              Print build information and exit
  viya --version
  viya -v
  viya help                 Show this help

Configuration is provided through environment variables:
  VIYA_LISTEN               Panel bind address (default 127.0.0.1:8181)
  VIYA_DATA_DIR             Data directory (default ./data, resolved from the working directory)
  VIYA_CADDY_ADMIN          Caddy admin API (default http://127.0.0.1:2019)
  VIYA_CADDY_BIN            Caddy binary path
  VIYA_AUTO_DOWNLOAD_CADDY  Set to 1 to download Caddy automatically at startup if missing
  VIYA_MASTER_KEY_FILE      Master key path
  VIYA_TRUSTED_PROXIES      Comma-separated trusted proxy networks

When VIYA_LISTEN names a concrete non-loopback IP (for example a LAN address
written by the systemd installer), Viya also binds 127.0.0.1 on the same port
in this same process, plus ::1 when IPv6 is available. Local health checks and
self-proxy sites then reach the same panel as LAN clients; no other interface
is exposed. Wildcard (0.0.0.0) and loopback binds already cover loopback, so no
extra listener is created.

The data directory and all bound addresses are printed at startup. Two
processes using different data directories expose two unrelated panels, so
always check those lines before assuming a mismatched login is a cache or
session problem.
`

// parseCLIArgs is a pure function so the argument contract stays testable.
// Previously every argument was ignored: an operator running `viya version`
// silently launched a second full server (with its own data directory and
// bind address) instead of printing a version.
func parseCLIArgs(args []string) (cliAction, error) {
	if len(args) == 0 {
		return cliStart, nil
	}
	switch args[0] {
	case "version", "--version", "-v":
		if len(args) > 1 {
			return cliStart, fmt.Errorf("version takes no arguments, got %q", args[1])
		}
		return cliVersion, nil
	case "help", "--help", "-h":
		if len(args) > 1 {
			return cliStart, fmt.Errorf("help takes no arguments, got %q", args[1])
		}
		return cliHelp, nil
	case "install-caddy":
		if _, _, err := parseInstallCaddyFlags(args[1:]); err != nil {
			return cliStart, err
		}
		return cliInstallCaddy, nil
	default:
		return cliStart, fmt.Errorf("unknown argument %q", args[0])
	}
}

func parseInstallCaddyFlags(args []string) (tag string, force bool, err error) {
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "--force" || args[i] == "-f":
			force = true
		case args[i] == "--tag":
			if i+1 >= len(args) || strings.TrimSpace(args[i+1]) == "" {
				return "", false, fmt.Errorf("--tag requires a value")
			}
			i++
			tag = strings.TrimSpace(args[i])
		case strings.HasPrefix(args[i], "--tag="):
			tag = strings.TrimSpace(strings.TrimPrefix(args[i], "--tag="))
			if tag == "" {
				return "", false, fmt.Errorf("--tag requires a value")
			}
		default:
			return "", false, fmt.Errorf("unknown install-caddy flag %q", args[i])
		}
	}
	return tag, force, nil
}

func printVersion(w io.Writer) {
	fmt.Fprintf(w, "Viya %s\n", version)
	fmt.Fprintf(w, "  commit:         %s\n", buildCommit)
	fmt.Fprintf(w, "  built:          %s\n", buildTime)
	fmt.Fprintf(w, "  source:         %s\n", buildSource)
	fmt.Fprintf(w, "  schema version: %d\n", schemaVersion)
	fmt.Fprintf(w, "  caddy engine:   %s\n", requiredCaddyEngineTag)
	fmt.Fprintf(w, "  runtime:        %s %s/%s\n", runtime.Version(), runtime.GOOS, runtime.GOARCH)
}

func resolveCLICaddyPathWithDocker(inDocker bool) string {
	dataDir := env("VIYA_DATA_DIR", "/var/lib/viya")
	if explicit := strings.TrimSpace(os.Getenv("VIYA_CADDY_BIN")); explicit != "" {
		if !inDocker {
			return explicit
		}
		if absData, err := filepath.Abs(dataDir); err == nil {
			if absExp, err := filepath.Abs(explicit); err == nil {
				rel, relErr := filepath.Rel(absData, absExp)
				if relErr == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
					return explicit
				}
			}
		}
		return dataDirCaddyBin(dataDir)
	}
	if inDocker {
		return dataDirCaddyBin(dataDir)
	}
	if selfPath, err := os.Executable(); err == nil && selfPath != "" {
		return filepath.Join(filepath.Dir(selfPath), "caddy")
	}
	return filepath.Join("bin", "caddy")
}

func resolveCLICaddyPath() string {
	return resolveCLICaddyPathWithDocker(isDockerized())
}

// runCLI handles the non-server invocations. It returns true when main must
// exit without starting the panel.
func runCLI(args []string) bool {
	action, err := parseCLIArgs(args)
	if err == nil {
		switch action {
		case cliStart:
			return false
		case cliVersion:
			printVersion(os.Stdout)
			return true
		case cliHelp:
			fmt.Fprint(os.Stdout, cliUsage)
			return true
		case cliInstallCaddy:
			tag, force, _ := parseInstallCaddyFlags(args[1:])
			if tag == "" {
				if rel, fetchErr := fetchLatestCaddyEngineRelease(true, 8*time.Second); fetchErr == nil && rel != nil && rel.Tag != "" {
					tag = rel.Tag
				} else {
					tag = requiredCaddyEngineTag
				}
			}
			target := resolveCLICaddyPath()
			if !force && caddyBinaryAvailable(target) && compareCaddyEngineTag(installedCaddyEngineTag(target), tag) >= 0 {
				fmt.Fprintf(os.Stdout, "Caddy engine %s is already installed at %s\n", installedCaddyEngineTag(target), target)
				return true
			}
			fmt.Fprintf(os.Stdout, "==> Installing Caddy engine (%s) to %s\n", tag, target)
			var lastPct int64 = -1
			err = downloadAndInstallCaddyEngine(target, tag, "", func(downloaded, total int64) {
				if total <= 0 {
					return
				}
				pct := downloaded * 100 / total
				if pct/10 != lastPct/10 || pct == 100 {
					lastPct = pct
					fmt.Fprintf(os.Stdout, "    downloading... %d%%\n", pct)
				}
			})
			if err != nil {
				fmt.Fprintf(os.Stderr, "viya install-caddy: %v\n", err)
				os.Exit(1)
			}
			fmt.Fprintf(os.Stdout, "==> Caddy engine %s installed at %s\n", tag, target)
			fmt.Fprintln(os.Stdout, "    Restart a running Viya service (or update from the panel status button) to load the new engine.")
			return true
		}
	}
	fmt.Fprintf(os.Stderr, "viya: %v\nRun 'viya help' for usage.\n", err)
	os.Exit(2)
	return true
}
