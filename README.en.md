# Viya

<p align="center"><img src="assets/logo.png" alt="Viya" width="112"></p>

<p align="center"><strong>A self-hosted visual control panel for Caddy</strong><br>Reverse proxies, static sites, TLS certificates, dynamic DNS and TCP/UDP forwarding in one console.</p>

<p align="center"><a href="README.md">简体中文</a> · English</p>

<p align="center"><a href="https://viya.861010.xyz/"><strong>Project website: viya.861010.xyz</strong></a> — features, screenshots and nine live themes</p>

<p align="center">
  <a href="https://github.com/ringer520/viya-proxy/releases/latest"><img alt="Release" src="https://img.shields.io/github/v/release/ringer520/viya-proxy?color=blue"></a>
  <a href="https://hub.docker.com/r/ringer520/viya-proxy"><img alt="Docker" src="https://img.shields.io/badge/docker-ringer520%2Fviya--proxy-2496ed?logo=docker&logoColor=white"></a>
  <a href="LICENSE"><img alt="License" src="https://img.shields.io/badge/license-MIT-green"></a>
</p>

<p align="center"><img src="docs/screenshots/02-overview.webp" alt="Viya overview: resources, traffic trends and pending issues"></p>

**Contents:** [Quick start](#quick-start) · [Security](#security) · [Features](#features) · [Screenshots](#screenshots) · [Installation](#installation) · [Backups](#backups-and-restore) · [Build from source](#build-from-source) · [Uninstall](#uninstall)

## Quick start

```sh
curl -fsSL https://raw.githubusercontent.com/ringer520/viya-proxy/main/install.sh | sh
```

For servers in mainland China or regions with restricted GitHub access, use an accelerated mirror (passing `GH_PROXY` is recommended):

```sh
curl -fsSL https://ghproxy.net/https://raw.githubusercontent.com/ringer520/viya-proxy/main/install.sh | GH_PROXY=https://ghproxy.net/ sh
# Or backup mirror
curl -fsSL https://gh-proxy.com/https://raw.githubusercontent.com/ringer520/viya-proxy/main/install.sh | GH_PROXY=https://gh-proxy.com/ sh
```

Open `http://SERVER_IP:8181` afterwards and create the administrator account. systemd Linux and OpenWrt are supported, with amd64, arm64 and armv7 builds; see [Installation](#installation) for Docker.

> [!IMPORTANT]
> After installing with the script on this page or with Docker, the panel listens on `0.0.0.0:8181` (all interfaces) and the first administrator can be created from any IP that can reach it. **On a VPS or any machine reachable from the internet, read [Security](#security) before initialising.** An unconfigured binary has a different default: `127.0.0.1:8181` (loopback only). See [Installation](#installation) for the difference.

## Security

Viya holds your domains, certificates and all forwarded traffic. The defaults are conservative, but three things can only be decided by you.

### Before initialising

- **Never expose an uninitialised panel to the internet.** Creating the first administrator does not check the source address, so whoever opens it first becomes the administrator.
- **On a VPS, bind the panel to loopback at install time** and initialise through an SSH tunnel:

```sh
# On the server: the panel only listens locally
VIYA_INSTALL_LISTEN=127.0.0.1:8181 sh install.sh

# Then tunnel and open http://127.0.0.1:8181 locally
ssh -L 8181:127.0.0.1:8181 root@YOUR_SERVER
```

### Once HTTPS works

Turn on **Panel settings → Access & security → Block IP access from the internet**. Afterwards:

| How you connect | Result |
| --- | --- |
| A hostname that reverse-proxies to the panel | Allowed (discovered from the site table, no list to maintain) |
| A LAN address | Allowed |
| A public IP or an unknown hostname | 403, refused before the login form |
| The host itself / an SSH tunnel | Allowed, so a wrong rule can be undone |

For tighter control, expand "Advanced" in the same card: explicit hostnames, source networks and the HTTPS redirect.

<details>
<summary>Lockout protection and recovery</summary>

Saving replays the new rules against the request you are making. A rule that would cut you off is rejected with a message instead of being saved.

If you do get locked out, remove the row over SSH:

```sh
python3 -c "
import sqlite3
c = sqlite3.connect('/var/lib/viya/viya.db')
c.execute(\"DELETE FROM panel_settings WHERE key='panel_access'\")
c.commit()"
sudo systemctl restart viya
```

</details>

### Always

- **Keep the master key separate.** `/etc/viya/secrets/master.key` decides whether stored DNS credentials can be decrypted. Storing it next to the backup means the credentials are not encrypted at all.
- **Exported configuration contains live credentials and certificates.** Do not share it.
- **Any reverse proxy in front of the panel must be in `VIYA_TRUSTED_PROXIES`.** Otherwise every visitor looks like one address, which breaks login throttling, region bans and the audit log, and turns "force HTTPS" into a redirect loop.

## Features

| Area | What it does |
| --- | --- |
| Web services | Reverse proxy, static site (with built-in file manager, batch delete and **SPA fallback**) and URL redirect; managed per HTTP/HTTPS listener with path matching, **SSE streaming**, upstream tuning (including skipping TLS verification for self-signed upstreams), cloning and enable/disable |
| TLS certificates | Issuance and auto-renewal, progress, custom upload; sites can reuse a matching wildcard certificate; **internal CA root certificate download with multi-OS trust guide** |
| Dynamic DNS | A / AAAA / CNAME; follow the interface or pin an address, scheduled and manual updates; a pinned address that disappears is reported, not silently replaced |
| DNS credentials | **11 providers** (Cloudflare, DNSPod, Alibaba Cloud, Huawei Cloud, GoDaddy, Namecheap, DigitalOcean, Vultr, DuckDNS, Porkbun, Hetzner); encrypted at rest with a separate master key |
| TCP / UDP forwarding | Single- or dual-protocol rules with **TCP PROXY Protocol (v1 / v2)** and 30-day connection and traffic stats, counted separately from web traffic |
| Access control | IP/CIDR bans (with **one-click ban from access logs and duration presets**), access rules with lockout protection, login throttling, automatic banning, security headers, **config change audit** and **scoped API tokens** |
| Operations | **Standalone Caddy core install/update with automatic rollback (Docker persistence & offline upload upgrades)**, **panel offline archive upgrades**, **9 alert channels** (Feishu, DingTalk, WeCom, Telegram, Discord, Bark, ntfy, Gotify, Webhook), **Prometheus `/api/v1/metrics`**, low-latency resource monitoring, access and program logs, traffic trends up to 90 days, encrypted config export/import, automatic recovery points (keeps 5) with **pre-rollback diff & redacted Caddy JSON preview** |
| Accounts and UI | Multi-admin and read-only accounts, Chinese/English, six base themes plus three anime themes |

## Screenshots

The overview shows server resources, traffic trends over a selectable range and the services that need attention; clicking the web error rate breaks errors down by site and status code (aggregate counts only — individual requests are not stored).

<details>
<summary>More screens</summary>

| Web services | TCP / UDP forwarding |
| --- | --- |
| ![Web services](docs/screenshots/03-proxy-sites.webp) | ![Port forwarding](docs/screenshots/04-layer4.webp) |

| Dynamic DNS | TLS certificates |
| --- | --- |
| ![Dynamic DNS](docs/screenshots/05-ddns.webp) | ![Certificates](docs/screenshots/06-certificates.webp) |

| DNS credentials | IP bans |
| --- | --- |
| ![DNS credentials](docs/screenshots/07-dns-providers.webp) | ![IP bans](docs/screenshots/08-ip-bans.webp) |

| Access logs |
| --- |
| ![Access logs](docs/screenshots/09-logs.webp) |

</details>

## Installation

### Linux (systemd)

```sh
curl -fsSL https://raw.githubusercontent.com/ringer520/viya-proxy/main/install.sh | sh
```

For servers in mainland China or regions with restricted GitHub access, use an accelerated mirror (passing `GH_PROXY` is recommended):

```sh
curl -fsSL https://ghproxy.net/https://raw.githubusercontent.com/ringer520/viya-proxy/main/install.sh | GH_PROXY=https://ghproxy.net/ sh
# Or backup mirror
curl -fsSL https://gh-proxy.com/https://raw.githubusercontent.com/ringer520/viya-proxy/main/install.sh | GH_PROXY=https://gh-proxy.com/ sh
```

The installer verifies release SHA-256 checksums, creates a systemd service and enables it at boot. Fresh installs include the trimmed Caddy engine (~17 MB) by default, while routine panel packages (~7 MB) and Caddy engine builds are released independently. `v0.9.0` serves as a transition release that still bundles the trimmed Caddy binary so existing `<= v0.8.0` installs can web self-update directly; subsequent routine panel updates replace only the Viya binary without re-downloading Caddy. **Non-downgrade protection** ensures that re-running the installer or upgrading offline preserves any newer Caddy core already installed. Missing-core installation, standalone Caddy updates, and repairs are managed from the top-right **"Engine healthy"** status pill in the panel (restarting only the Caddy process while the panel stays online, with automatic rollback if startup fails). It needs `curl` or `wget`, `tar`, `python3` (3.6+) and system CA certificates, and will try to install missing dependencies with the system package manager. Before fetching large archives the installer samples 256 KiB from every route and orders them by measured throughput; low-speed abort is disabled by default so slow links keep downloading, switching source only after 45 seconds of zero bytes transferred and resuming in place on transient drops. Running it as a normal user works too: it re-runs itself through `sudo`.

<details>
<summary>Port conflicts, firewall and pinning a version</summary>

If the default port is taken, the installer prompts for another one, or you can set it directly:

```sh
curl -fsSL https://raw.githubusercontent.com/ringer520/viya-proxy/main/install.sh | VIYA_INSTALL_LISTEN=0.0.0.0:8182 sh
```

With a host firewall enabled, allow the panel TCP port from your LAN as well as the web service ports (usually 80/443).

Pin a release:

```sh
curl -fsSL https://raw.githubusercontent.com/ringer520/viya-proxy/main/install.sh | VERSION=v1.0.0 sh
```

You can also override the Caddy engine tag or skip downloading Caddy when `/opt/viya/bin/caddy` is already installed:

```sh
curl -fsSL https://raw.githubusercontent.com/ringer520/viya-proxy/main/install.sh | SKIP_CADDY_DOWNLOAD=1 sh
# Or install/update the Caddy engine directly
sudo /opt/viya/bin/viya install-caddy
```

Environment variables must stay on the right side of the pipe.

</details>

<details>
<summary>Service management and self-update</summary>

```sh
sudo systemctl status viya.service
sudo journalctl -u viya.service -f
sudo systemctl restart viya.service
```

systemd installs can check for and apply Viya panel updates from panel settings (replacing only the panel binary without re-downloading Caddy). The Caddy core can be checked, installed, updated, or repaired independently from the top-right **"Engine healthy"** status pill, or from the terminal via `sudo /opt/viya/bin/viya install-caddy`. Docker deployments upgrade the panel by pulling a new image, while the Caddy core can also be updated directly from the status pill.

**Run only one panel instance.** The `VIYA_LISTEN` default depends on how Viya is deployed: a bare, unconfigured binary uses `127.0.0.1:8181` (loopback only), while the systemd installer and the Docker image both set `0.0.0.0:8181` (all interfaces). Pass `VIYA_INSTALL_LISTEN=<LAN_IP>:8181` at install time for a narrower bind. Since v0.6.3, binding to a concrete LAN IP makes **the same process** also listen on `127.0.0.1:<port>` (and `[::1]` when IPv6 is available). Local health checks, self-proxy sites and LAN clients therefore reach the same accounts and sites, without exposing the panel on any other interface. A wildcard or loopback bind already covers loopback, so no extra listener is created.

```sh
ss -lntp | grep 8181                                    # several lines are fine, but all must belong to the same viya.service PID
sudo journalctl -u viya.service | grep 'Viya API listening'   # startup log includes addresses / data_dir / version / pid
/opt/viya/bin/viya version                              # prints the build and exits; never starts the server
```

If a second listener belongs to a different PID, stop that process with `sudo kill <PID>`. Viya takes an instance lock on the data directory, so a duplicate start is refused with the directory in the error; it also warns when the panel port is already bound on another address. Running the bare binary without environment variables now fails immediately because its default loopback port is already owned by the service, instead of silently creating a second panel.

**Automatic restarts require a service supervisor.** Changing the panel port, self-update and port rollback only exit when a systemd system unit or OpenWrt procd will bring the process back. Containers and binaries launched by hand in an SSH session are never stopped: port changes return a clear error, and self-update installs the new binary but asks for a manual restart, so the panel cannot lock itself out from the browser.

</details>

### Docker

The database, certificates, site files, Caddy data, logs and master key all live in `/var/lib/viya` inside the container, so map a single host directory. The repository ships the same configuration as [`docker-compose.yml`](docker-compose.yml), ready for `docker compose up -d`.

```sh
sudo mkdir -p /opt/viya/data && cd /opt/viya
```

```yaml
services:
  viya:
    image: ringer520/viya-proxy:latest
    container_name: viya
    restart: unless-stopped
    ports:
      - "8181:8181"       # panel
      - "80:80"           # HTTP sites and HTTP-01 validation
      - "443:443"         # HTTPS sites
      - "443:443/udp"     # HTTP/3 (optional)
    volumes:
      - /opt/viya/data:/var/lib/viya
```

```sh
docker compose up -d
docker compose logs -f viya
```

Open `http://SERVER_IP:8181`. Upgrade the panel with `docker compose pull && docker compose up -d`. The Caddy core can also be updated directly from the top-right **"Engine healthy"** status pill (or via `docker exec viya /opt/viya/bin/viya install-caddy`); downloaded updates persist at `/var/lib/viya/bin/caddy` across container recreations, and a newer pulled image containing a newer Caddy binary automatically takes precedence.

<details>
<summary>Port conflicts, certificate validation and update caveats</summary>

- To avoid a panel port clash, change the host side, for example `18181:8181`.
- Free host ports 80/443 first, and keep the site listening ports consistent with the mappings.
- HTTP-01 validation needs port 80 reachable from the internet; use DNS-01 otherwise.
- Back up `/opt/viya/data` before updating and keep its `master.key`, or stored DNS credentials can no longer be decrypted.
- **Never update with `docker compose down -v`** — it deletes the data volume.

</details>

### OpenWrt

Supports **amd64, arm64 and armv7** on procd-based OpenWrt; MIPS is not supported. Run as root over SSH:

```sh
wget -qO- https://raw.githubusercontent.com/ringer520/viya-proxy/main/install.sh | sh
```

The generic entry point detects OpenWrt and calls the dedicated installer. A fresh install serves `http://ROUTER_IP:8181`, keeps data in `/opt/viya/data` and the master key in `/etc/viya/secrets/master.key`.

<details>
<summary>Port 80 conflicts (LuCI) and advanced options</summary>

Port 80 on OpenWrt belongs to LuCI's uhttpd by default, while Viya's web listeners default to 80/443. The installer names the process holding the port and continues anyway, but **saved sites cannot serve traffic** until the port is freed or the listeners are moved — the symptom is a failed configuration apply. Two ways out:

```sh
# Move LuCI off 80 (it then listens on 8080)
uci set uhttpd.main.listen_http='0.0.0.0:8080' '[::]:8080'
uci commit uhttpd && /etc/init.d/uhttpd restart

# Or leave LuCI alone and move 80/443 in the panel under Web services → Listeners
```

Pin a version and port:

```sh
wget -O /tmp/viya-install.sh https://raw.githubusercontent.com/ringer520/viya-proxy/main/deploy/install-openwrt.sh
VERSION=v1.0.0 VIYA_INSTALL_PORT=8181 sh /tmp/viya-install.sh
```

Requires `curl` or `wget`, `tar`, `sha256sum`, `netstat`, UCI and HTTPS CA certificates (`ca-bundle` on opkg systems, `ca-certificates` on apk systems). `/opt` must be persistent or an attached external volume; routine panel updates need roughly 48 MiB free in `/tmp`, and initial Caddy engine download needs roughly 96 MiB. The installer never opens WAN ports on its own. On low-memory routers, prefer external storage or a separate Linux host.

The OpenWrt installer supports offline extracted packages (`sh viya-linux-<arch>/deploy/openwrt/install.sh`), Caddy core non-downgrade protection and IPv6 listen-address health probes (`[::1]`). It has been verified in a BusyBox ash container simulation, but not on every router model; confirm firmware, CPU, storage and networking on the actual hardware. Before upgrading, copy data, keys and the binary to `/opt/viya/backups/install-*`.

</details>

### Manual update

In addition to one-click self-update under **Panel Settings → Version & Updates**, you can upgrade manually at any time (database, certificates, site files and the master key are preserved):

**Linux (systemd)**

1. **Re-run the installer (recommended)** — stops the service, backs up the current database and binaries, upgrades in place, and rolls back automatically on failure (`v0.9.0` is a transition release so existing `<= v0.8.0` installs can also use one-click web self-update directly; from `v0.10.0` onward web self-update downloads only the ~7 MB panel package):

```sh
curl -fsSL https://raw.githubusercontent.com/ringer520/viya-proxy/main/install.sh | sh
# Mainland China mirror
curl -fsSL https://ghproxy.net/https://raw.githubusercontent.com/ringer520/viya-proxy/main/install.sh | GH_PROXY=https://ghproxy.net/ sh
```

2. **Offline / manual archive upgrade** — download the panel release tarball (`viya-linux-amd64.tar.gz`, `arm64`, or `armv7`) and `sha256sums.txt` from [Releases](https://github.com/ringer520/viya-proxy/releases), verify the checksum, and run the bundled installer (reuses an existing `/opt/viya/bin/caddy`; for a fresh offline host, also download `viya-caddy-linux-<arch>.tar.gz` from the matching `caddy-v*` engine release and place `caddy-linux-<arch>` inside `viya-linux-<arch>/bin/`):

```sh
sha256sum -c sha256sums.txt --ignore-missing
tar -xzf viya-linux-amd64.tar.gz
sudo sh viya-linux-amd64/deploy/install-debian.sh
```

> To replace only the panel binary without touching the systemd unit, helper scripts or installed Caddy engine:
> ```sh
> sudo systemctl stop viya.service
> sudo install -m 755 viya-linux-amd64/bin/viya-linux-amd64 /opt/viya/bin/viya
> # To also install or update the Caddy engine: sudo /opt/viya/bin/viya install-caddy
> sudo systemctl start viya.service
> ```

**Docker**

```sh
docker compose pull && docker compose up -d
```

**OpenWrt**

Re-run the installer (or extract the tarball and run `sh viya-linux-<arch>/deploy/openwrt/install.sh`):

```sh
wget -qO- https://raw.githubusercontent.com/ringer520/viya-proxy/main/install.sh | sh
```

## Backups and restore

The backup tools live in `/opt/viya/scripts/` and need Python 3.6 or newer (standard library only). Installers keep the three newest installer snapshots (`/var/backups/viya/installer-*`, or `/opt/viya/backups/install-*` on OpenWrt) and prune the rest.

```sh
sh /opt/viya/scripts/backup-linux.sh
```

A normal backup contains a consistent SQLite copy, hosted site files, certificates and runtime data, but **not** the master key, access logs or `data/bin/` (persisted Caddy engine binaries), keeping archives compact and architecture-independent. Archives land in `/var/backups/viya/` with a manifest, SHA-256 checksums and the key fingerprint.

<details>
<summary>Full migration, verification, restore and retention</summary>

For a full migration, stop the service briefly and include the master key; the script restarts whatever was running before (run as root, or prefix with `sudo`):

```sh
VIYA_BACKUP_INCLUDE_KEY=1 VIYA_BACKUP_STOP_SERVICE=1 sh /opt/viya/scripts/backup-linux.sh
```

A full backup holds accounts, credentials and private keys, is not additionally encrypted, is written with mode `0600`, and should be copied somewhere protected off the machine. Site roots outside the data directory need their own backup.

Verify and rehearse a restore without touching the current install:

```sh
sh /opt/viya/scripts/restore-linux.sh --verify /path/to/viya-backup.tar.gz
VIYA_RESTORE_KEY=1 sh /opt/viya/scripts/restore-linux.sh --dry-run /path/to/viya-backup.tar.gz
```

Restoring a full backup requires explicitly accepting the bundled key; for a normal backup omit `VIYA_RESTORE_KEY=1` and supply the original master key:

```sh
VIYA_RESTORE_KEY=1 sh /opt/viya/scripts/restore-linux.sh /path/to/viya-backup.tar.gz
```

Restore backs up the current data first, verifies, then swaps it in and checks that Viya and Caddy come up; a failed start rolls the data and key back. The target must already have Viya installed with the same data directory; `VIYA_DATA_DIR`, `VIYA_MASTER_KEY_FILE` and `VIYA_BACKUP_DIR` override the paths.

</details>

## Build from source

Go 1.27+, Node.js 22 and pnpm 9. The frontend is embedded in the binary, so no Node.js or external database is needed at runtime.

```sh
pnpm --dir web install --frozen-lockfile
pnpm --dir web build
go build ./cmd/viya
```

The frontend is written to `internal/web/dist/`, which is generated and not committed. Always run `pnpm --dir web build` first, otherwise `go build` fails because `go:embed` cannot find the files. The Caddy engine can be fetched with `./viya install-caddy` or built independently from `build/caddy/` with `-tags "nobadger,nomysql,nopgx,nobbolt"`.

Before pushing, run:

```sh
go test ./...
VIYA_E2E_CADDY_BIN=/opt/viya/bin/caddy go test -race ./cmd/viya   # includes real Caddy data-plane and RBAC matrix E2E
pnpm --dir web test        # vitest; covers lazy loading and partial-save retries
python3 -m unittest discover -s scripts -p "test_*.py"
python3 scripts/check_i18n.py
```

You can also run the zero-dependency `scripts/soak_test.py` driver against a live instance to measure `p50 / p95 / p99` latency under concurrent load. The Go tests, Vitest suite and `check_i18n.py` all run in the `checks` workflow, so an untranslated Chinese string or a missing English entry fails the build.

Pushing a `v*` tag triggers GitHub Actions to build amd64 / arm64 / armv7 panel packages with SHA-256 files plus multi-arch Docker images (release notes come from `docs/releases/<tag>.md`); pushing a `caddy-v*` tag publishes the standalone trimmed Caddy engine packages.

## Uninstall

```sh
sudo systemctl disable --now viya.service
sudo rm -f /etc/systemd/system/viya.service
sudo rm -rf /etc/systemd/system/viya.service.d /opt/viya
sudo systemctl daemon-reload
```

This keeps the database, certificates, site files and master key. Once the data is definitely not needed, remove `/var/lib/viya`, `/etc/viya`, `/var/log/viya` and `/var/backups/viya` separately. For Docker, run `docker compose down`; persistent data remains in `/opt/viya/data`.

## License

Viya is released under the [MIT License](LICENSE).
