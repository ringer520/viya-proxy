# Viya

<p align="center"><img src="assets/logo.png" alt="Viya" width="112"></p>

<p align="center">
  <strong>A lightweight, self-hosted visual control panel for Caddy</strong><br>
  Reverse proxies, static sites, TLS certificates &amp; internal CA, dynamic DNS, TCP/UDP forwarding, and security auditing in one console.
</p>

<p align="center"><a href="README.md">简体中文</a> · English</p>

<p align="center">
  <a href="https://viya.861010.xyz/"><strong>Project website: viya.861010.xyz</strong></a> — feature tour, screenshots, and nine live themes
</p>

<p align="center">
  <a href="https://github.com/ringer520/viya-proxy/releases/latest"><img alt="GitHub Release" src="https://img.shields.io/github/v/release/ringer520/viya-proxy?color=2563eb"></a>
  <a href="https://hub.docker.com/r/ringer520/viya-proxy"><img alt="Docker Hub" src="https://img.shields.io/badge/docker-ringer520%2Fviya--proxy-2496ed?logo=docker&logoColor=white"></a>
  <img alt="Platforms" src="https://img.shields.io/badge/platforms-amd64%20%7C%20arm64%20%7C%20armv7-10b981">
  <a href="LICENSE"><img alt="License" src="https://img.shields.io/badge/license-MIT-green"></a>
</p>

<p align="center"><img src="docs/screenshots/02-overview.webp" alt="Viya overview: server resources, traffic trends, and service health"></p>

<p align="center">
  <a href="#why-viya">Why Viya</a> ·
  <a href="#features">Features</a> ·
  <a href="#screenshots">Screenshots</a> ·
  <a href="#quick-install">Quick Install</a> ·
  <a href="#upgrades--engine-management">Upgrades</a> ·
  <a href="#security-best-practices">Security</a> ·
  <a href="#automation--observability">Automation</a> ·
  <a href="#backups-and-restore">Backups</a> ·
  <a href="#build-from-source">Build</a>
</p>

---

## Why Viya

- **Single binary, zero runtime dependencies**: Go control plane + embedded Vue 3 UI + single SQLite file — no Node.js or external database required. Routine panel releases are ~**9–10 MB**, while the trimmed Caddy engine (~**17 MB**) ships independently on its own release cycle.
- **Unified L7 & L4 management**: Manage reverse proxies, static sites (with built-in file manager and SPA fallback), URL redirects, automated ACME TLS, downloadable internal CA root certificates, dynamic DNS (**11 providers**), and TCP/UDP forwarding with **PROXY Protocol (v1/v2)** from one UI.
- **Built-in guardrails and observability**: Lockout-replay validation prevents cutting yourself off; every successful apply records daily recovery checkpoints (keeps 5) with **pre-rollback structured diff** and **redacted effective Caddy JSON preview**; ships with **9 alert channels**, **scoped API tokens**, and **Prometheus `/api/v1/metrics`**.
- **Slow-link & offline friendly**: Installers and web updaters benchmark mirrors automatically, avoid aborting healthy slow links, resume dropped downloads in place, and support **browser-based offline package uploads** for both the Viya panel and Caddy core.
- **Cross-platform**: Prebuilt `amd64`, `arm64`, and `armv7` binaries for **systemd Linux**, **multi-arch Docker**, and **OpenWrt (`procd`)**.

## Features

| Area | Capabilities |
| --- | --- |
| **Web services & reverse proxy** | Per-listener (HTTP/HTTPS) reverse proxies, static sites (online file manager, batch delete, **SPA fallback**), and URL redirects; path matching/rewriting, **SSE streaming**, upstream tuning (including skipping TLS verification for self-signed upstreams), maintenance mode, cloning, and toggling |
| **TLS certificates & internal CA** | Automated ACME issuance & renewal (HTTP-01 / DNS-01) with live progress, wildcard reuse, custom PEM upload, and **internal self-signed CA root certificate download** (public `.crt` only) with Windows / macOS / Linux / iOS trust instructions |
| **DNS credentials & DDNS** | **11 built-in DNS providers** (Cloudflare, DNSPod, Alibaba Cloud, Huawei Cloud, GoDaddy, Namecheap, DigitalOcean, Vultr, DuckDNS, Porkbun, Hetzner) encrypted at rest with a separate AES-256-GCM master key; A / AAAA / CNAME dynamic updates following an interface or pinned address |
| **TCP / UDP forwarding** | Single- or dual-protocol Layer-4 rules with **TCP PROXY Protocol (v1 / v2)** to preserve real client IPs, independent 30-day connection/traffic metrics, and forwarding logs |
| **Access control & auditing** | IP / CIDR bans (**one-click ban from access logs** with 1h / 24h / 7d / 30d / permanent presets), region restriction, automatic banning (Fail2Ban-Lite), 3-tier security headers, lockout validation, login audit, config change audit, and **scoped API tokens** |
| **Alerts, metrics & operations** | **9 alert channels** (Feishu, DingTalk, WeCom, Telegram, Discord, Bark, ntfy, Gotify, custom Webhook) with per-event filters + certificate expiry & login-block checks, **Prometheus `/api/v1/metrics`**, live resource metrics, 90-day traffic trends, **checkpoint diff & redacted Caddy JSON preview**, encrypted export/import, and **online/offline upgrades with rollback** |
| **Accounts & UI** | Multi-admin and read-only roles, English / Simplified Chinese, 6 base themes + 3 anime themes, and compact/minimal display modes |

## Screenshots

The overview combines server metrics, selectable traffic trends, and actionable health alerts; clicking the web error rate breaks errors down by site and status code (aggregate counts only — raw request payloads are never stored in SQLite).

<details>
<summary>Expand to view all module screenshots</summary>

| Web services | TCP / UDP port forwarding |
| --- | --- |
| ![Web services](docs/screenshots/03-proxy-sites.webp) | ![Port forwarding](docs/screenshots/04-layer4.webp) |

| Dynamic DNS | SSL certificates & internal CA |
| --- | --- |
| ![Dynamic DNS](docs/screenshots/05-ddns.webp) | ![SSL certificates](docs/screenshots/06-certificates.webp) |

| DNS credentials (11 providers) | IP bans |
| --- | --- |
| ![DNS credentials](docs/screenshots/07-dns-providers.webp) | ![IP bans](docs/screenshots/08-ip-bans.webp) |

| Access logs & audits |
| --- |
| ![Access logs](docs/screenshots/09-logs.webp) |

</details>

## Quick Install

> [!IMPORTANT]
> Installer and Docker deployments bind the panel to `0.0.0.0:8181` by default, allowing the first administrator to be created from any reachable address. **On a public VPS, read [Security Best Practices](#security-best-practices) first** and bind to loopback during setup. Running an unconfigured bare binary binds only to `127.0.0.1:8181`.

### Linux (systemd)

**Standard install:**

```sh
curl -fsSL https://raw.githubusercontent.com/ringer520/viya-proxy/main/install.sh | sh
```

**Mainland China accelerated mirrors:**

```sh
curl -fsSL https://ghproxy.net/https://raw.githubusercontent.com/ringer520/viya-proxy/main/install.sh | GH_PROXY=https://ghproxy.net/ sh
# Backup mirror
curl -fsSL https://gh-proxy.com/https://raw.githubusercontent.com/ringer520/viya-proxy/main/install.sh | GH_PROXY=https://gh-proxy.com/ sh
```

Open `http://SERVER_IP:8181` afterwards to create the first administrator account. The installer verifies SHA-256 checksums, installs the trimmed Caddy engine, and configures the systemd service. Before large downloads it benchmarks routes with a `256 KiB` probe, keeps slow links alive (switching only after 45 seconds of `0 B/s` stall, resuming dropped transfers in place), and automatically escalates through `sudo` when run as a non-root user.

<details>
<summary>Advanced installer options, service commands, and single-instance notes</summary>

**Bind to loopback / pin a version / skip Caddy download** (keep env vars on the right side of the pipe):

```sh
# Loopback-only bind (recommended on public VPS)
curl -fsSL https://raw.githubusercontent.com/ringer520/viya-proxy/main/install.sh | VIYA_INSTALL_LISTEN=127.0.0.1:8181 sh

# Pin an exact version
curl -fsSL https://raw.githubusercontent.com/ringer520/viya-proxy/main/install.sh | VERSION=v1.0.1 sh

# Reuse an existing /opt/viya/bin/caddy binary
curl -fsSL https://raw.githubusercontent.com/ringer520/viya-proxy/main/install.sh | SKIP_CADDY_DOWNLOAD=1 sh
```

**Common systemd commands:**

```sh
sudo systemctl status viya.service
sudo journalctl -u viya.service -f
sudo systemctl restart viya.service
/opt/viya/bin/viya version                  # print build info and exit
sudo /opt/viya/bin/viya install-caddy       # install, update, or repair Caddy core
```

**Firewall & single-instance behavior:**
- Allow your panel port from your LAN and open web listener ports (typically `80` / `443`) on the host firewall.
- When bound to a specific LAN IP, the same Viya process also binds `127.0.0.1:<port>` (and `[::1]`) so local health checks and self-proxy routes work seamlessly.
- Viya acquires a data-directory instance lock to prevent accidental duplicate instances; automatic process restarts occur only under systemd or OpenWrt `procd`.

</details>

### Docker Compose

All persistent state (SQLite database, certificates, hosted site files, logs, master key, and browser-updated Caddy binaries) lives in `/var/lib/viya`, so you only need one volume mount. The repository ships the matching [`docker-compose.yml`](docker-compose.yml):

```sh
sudo mkdir -p /opt/viya/data && cd /opt/viya
curl -fsSLO https://raw.githubusercontent.com/ringer520/viya-proxy/main/docker-compose.yml
docker compose up -d
```

```yaml
services:
  viya:
    image: ringer520/viya-proxy:latest
    container_name: viya
    restart: unless-stopped
    environment:
      VIYA_LISTEN: 0.0.0.0:8181
    ports:
      - "8181:8181"       # panel
      - "80:80"           # HTTP sites and HTTP-01 validation
      - "443:443"         # HTTPS sites
      - "443:443/udp"     # HTTP/3 (optional)
    volumes:
      - /opt/viya/data:/var/lib/viya
```

<details>
<summary>Docker port mapping, certificate validation, and upgrade notes</summary>

- If port `8181` conflicts on the host, change only the host side (e.g. `18181:8181`). Public HTTP-01 certificates require host port `80` reachable from the internet; otherwise use DNS-01.
- Updating the Caddy core from the top-right **"Engine healthy"** pill persists the binary to `/var/lib/viya/bin/caddy` across container recreations; pulling a newer image with a newer built-in Caddy automatically takes precedence.
- Upgrade with `docker compose pull && docker compose up -d`. **Never run `docker compose down -v`**, which deletes your data volume and `master.key`.

</details>

### OpenWrt

Supports `procd`-based **amd64 / arm64 / armv7** routers (MIPS is not supported). Run as `root` over SSH:

```sh
wget -qO- https://raw.githubusercontent.com/ringer520/viya-proxy/main/install.sh | sh
# Mainland China mirror
wget -qO- https://ghproxy.net/https://raw.githubusercontent.com/ringer520/viya-proxy/main/install.sh | GH_PROXY=https://ghproxy.net/ sh
```

After installation, open `http://ROUTER_IP:8181`. Data is stored in `/opt/viya/data` and the master key in `/etc/viya/secrets/master.key`.

<details>
<summary>LuCI port 80 conflict, pinned version, and storage requirements</summary>

LuCI (`uhttpd`) owns port `80` by default on OpenWrt. Either move LuCI to `8080` or change Viya's listeners under **Web Services → Listeners**:

```sh
uci set uhttpd.main.listen_http='0.0.0.0:8080' '[::]:8080'
uci commit uhttpd && /etc/init.d/uhttpd restart
```

Pin a version and panel port:

```sh
wget -O /tmp/viya-install.sh https://raw.githubusercontent.com/ringer520/viya-proxy/main/deploy/install-openwrt.sh
VERSION=v1.0.1 VIYA_INSTALL_PORT=8181 sh /tmp/viya-install.sh
```

- Requires `curl` or `wget`, `tar`, `sha256sum`, `netstat`, UCI, and CA certificates (`ca-bundle` on opkg, `ca-certificates` on apk).
- `/opt` must be persistent storage; routine panel upgrades need ~48 MiB free in `/tmp` and initial Caddy download needs ~96 MiB. Pre-upgrade snapshots are kept in `/opt/viya/backups/install-*`.

</details>

## Upgrades & Engine Management

Viya decouples the **control plane** from the **trimmed Caddy engine**: routine panel updates only replace the ~9–10 MB Viya binary without re-downloading Caddy, and the Caddy engine is updated independently only when needed (e.g. new DNS providers or upstream security patches).

| Target | Recommended path |
| --- | --- |
| **Panel (systemd / OpenWrt)** | One-click update in **Panel Settings → Version & Updates**, or re-run `install.sh` (automatic rollback on failure) |
| **Panel (Docker)** | `docker compose pull && docker compose up -d` |
| **Caddy core (install / update / repair)** | Top-right **"Engine healthy"** status pill (restarts Caddy only while the panel stays online; rolls back automatically on failure) or `sudo /opt/viya/bin/viya install-caddy` |
| **Air-gapped / offline hosts** | Upload `viya-linux-<arch>.tar.gz` under **Panel Settings → Version & Updates → Offline archive upgrade**; upload `viya-caddy-linux-<arch>.tar.gz` or a raw `caddy` binary inside the **Caddy Core** modal (with optional SHA-256 and ELF architecture verification) |

<details>
<summary>Manual CLI offline archive upgrade & legacy (≤ v0.8.0) notes</summary>

```sh
sha256sum -c sha256sums.txt --ignore-missing
tar -xzf viya-linux-amd64.tar.gz
sudo sh viya-linux-amd64/deploy/install-debian.sh
```

The installer enforces **Caddy non-downgrade protection** and reuses any newer `/opt/viya/bin/caddy` already installed. On a brand-new air-gapped host, also download `viya-caddy-linux-<arch>.tar.gz` from the matching `caddy-v*` release and place `caddy-linux-<arch>` inside `viya-linux-<arch>/bin/` before running the script.

> Note: `v0.9.0` serves as a transition release for `<= v0.8.0` installations; re-running `install.sh` upgrades directly to the latest release from any version.

</details>

## Security Best Practices

1. **Bind to loopback on public VPS before setup**: install with `VIYA_INSTALL_LISTEN=127.0.0.1:8181`, then tunnel over SSH and open `http://127.0.0.1:8181`:
   ```sh
   ssh -L 8181:127.0.0.1:8181 root@YOUR_SERVER
   ```
2. **Block public IP access once HTTPS is ready**: enable **Panel Settings → Access & Security → Block IP access from the internet**:

   | Connection | Result |
   | --- | --- |
   | Reverse-proxy hostname pointing to the panel | Allowed (auto-discovered from sites) |
   | LAN address | Allowed |
   | Public IP or unknown hostname | `403`, refused before login |
   | Loopback / SSH tunnel | Always allowed for recovery |

3. **Protect your master key and trusted proxy headers**:
   - **Store the master key separately**: `/etc/viya/secrets/master.key` (`/var/lib/viya/master.key` in Docker) encrypts stored DNS credentials and alert secrets — never publish it alongside backups.
   - **Set `VIYA_TRUSTED_PROXIES`**: if another reverse proxy or CDN sits in front of Viya, list its CIDR so login throttling, IP bans, access logs, and force-HTTPS work accurately.

<details>
<summary>Lockout protection & SSH emergency recovery</summary>

Saving panel access rules or IP bans replays the proposed rule against your active request and rejects configurations that would lock you out. If a network change still locks you out, remove the rule over SSH:

```sh
python3 -c "
import sqlite3
c = sqlite3.connect('/var/lib/viya/viya.db')
c.execute(\"DELETE FROM panel_settings WHERE key='panel_access'\")
c.commit()"
sudo systemctl restart viya
```

</details>

## Automation & Observability

### Prometheus Metrics

Create a least-privilege token with the `read:metrics` scope under **Panel Settings → Account → Scoped API Tokens** (stored as a SHA-256 hash and never included in config exports):

```yaml
scrape_configs:
  - job_name: viya
    metrics_path: /api/v1/metrics
    authorization:
      type: Bearer
      credentials: viya_YOUR_SCOPED_TOKEN
    static_configs:
      - targets: ["127.0.0.1:8181"]
```

Additional supported token scopes: `read:config`, `write:static_files` (CI static site deploys), `write:ddns`, and `write:bans`.

### Multi-Channel Alerts

Configure any number of notification channels under **Panel Settings → Alerts** (Feishu, DingTalk, WeCom, Telegram, Discord, Bark, ntfy, Gotify, and custom Webhook) with per-channel event filtering (upstream health, Caddy status, DDNS failures, 30-day certificate expiry checks, disk thresholds, login blocks) and per-channel test delivery.

### Internal CA Root Certificate

Once a LAN site uses **Internal self-signed HTTPS**, open **SSL Certificates → Internal CA Root Certificate** to inspect the subject, expiration, and SHA-256 fingerprint, download the public-only `viya-local-root-ca.crt`, and follow the built-in trust steps for Windows, macOS, Linux, and iOS/iPadOS.

## Backups and Restore

Server-side backup tools live in `/opt/viya/scripts/` and use Python 3.6+ standard library only:

```sh
sh /opt/viya/scripts/backup-linux.sh
```

Archives are written to `/var/backups/viya/` with a manifest and SHA-256 checksums, containing a consistent SQLite copy, hosted site files, certificates, and runtime data — while excluding the master key, access logs, and `data/bin/` by default to stay compact and architecture-independent. Installer upgrade snapshots retain the latest 3 copies automatically.

<details>
<summary>Full migration (with master key), dry-run verification, and restore</summary>

```sh
# Stop service briefly and include master key (mode 0600 — keep off-host safely)
VIYA_BACKUP_INCLUDE_KEY=1 VIYA_BACKUP_STOP_SERVICE=1 sh /opt/viya/scripts/backup-linux.sh

# Verify and dry-run restore
sh /opt/viya/scripts/restore-linux.sh --verify /path/to/viya-backup.tar.gz
VIYA_RESTORE_KEY=1 sh /opt/viya/scripts/restore-linux.sh --dry-run /path/to/viya-backup.tar.gz

# Perform restore (omit VIYA_RESTORE_KEY=1 for backups without a bundled key)
VIYA_RESTORE_KEY=1 sh /opt/viya/scripts/restore-linux.sh /path/to/viya-backup.tar.gz
```

Restore backs up the current installation first and automatically rolls back if Viya or Caddy fails readiness checks. Override default paths with `VIYA_DATA_DIR`, `VIYA_MASTER_KEY_FILE`, and `VIYA_BACKUP_DIR`.

</details>

## Build from Source

Requires **Go 1.27+**, **Node.js 22**, and **pnpm 9** (the frontend is embedded via `go:embed`, so Node.js is not required at runtime):

```sh
pnpm --dir web install --frozen-lockfile
pnpm --dir web build
go build ./cmd/viya
```

Fetch the Caddy engine with `./viya install-caddy`, or build it independently under `build/caddy/` with `-tags "nobadger,nomysql,nopgx,nobbolt"`.

**Local verification suite:**

```sh
go test ./...
VIYA_E2E_CADDY_BIN=/opt/viya/bin/caddy go test -race ./cmd/viya   # includes real Caddy data-plane & RBAC matrix E2E
pnpm --dir web lint && pnpm --dir web typecheck && pnpm --dir web test
python3 -m unittest discover -s scripts -p "test_*.py"
python3 scripts/check_i18n.py
```

A zero-dependency load driver (`scripts/soak_test.py`) is also included to measure `p50 / p95 / p99` latencies under concurrency. Pushing a `v*` tag publishes 3-arch panel tarballs plus multi-arch Docker images (using notes from `docs/releases/<tag>.md`); pushing a `caddy-v*` tag builds and publishes standalone trimmed Caddy engine packages.

## Uninstall

```sh
sudo systemctl disable --now viya.service
sudo rm -f /etc/systemd/system/viya.service
sudo rm -rf /etc/systemd/system/viya.service.d /opt/viya
sudo systemctl daemon-reload
```

Database, certificates, site files, and the master key remain untouched. Remove `/var/lib/viya`, `/etc/viya`, `/var/log/viya`, and `/var/backups/viya` only when you are sure you no longer need them. On Docker, run `docker compose down` (persistent data remains in `/opt/viya/data`).

## License

Viya is released under the [MIT License](LICENSE).
