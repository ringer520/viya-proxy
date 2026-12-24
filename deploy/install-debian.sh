#!/bin/sh
set -eu

if [ "$(id -u)" -ne 0 ]; then
  echo "Run this installer as root." >&2
  exit 1
fi

if [ ! -d /run/systemd/system ] || ! command -v systemctl >/dev/null 2>&1 || ! systemctl show-environment >/dev/null 2>&1; then
  echo "This installer requires a running systemd system." >&2
  exit 1
fi
if ! command -v python3 >/dev/null 2>&1; then
  echo "python3 is required for consistent database backup, migration and readiness checks." >&2
  exit 1
fi
# The helper scripts and inline snippets keep to the 3.6 language and standard
# library, so fail here with a readable message instead of a traceback halfway
# through an upgrade.
if ! python3 -c 'import sys; raise SystemExit(0 if sys.version_info >= (3, 6) else 1)' 2>/dev/null; then
  echo "Error: $(python3 -V 2>&1) is too old. Viya needs Python 3.6 or newer for backup, migration and readiness checks." >&2
  exit 1
fi
if ! command -v curl >/dev/null 2>&1 && ! command -v wget >/dev/null 2>&1; then
  echo "curl or wget is required for the service readiness check." >&2
  exit 1
fi

ROOT=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
case "$(uname -m)" in
  x86_64|amd64) ARCH=amd64 ;;
  aarch64|arm64) ARCH=arm64 ;;
  armv7l) ARCH=armv7 ;;
  *) echo "Unsupported architecture: $(uname -m)" >&2; exit 1 ;;
esac
viya_bin="$ROOT/bin/viya-linux-$ARCH"
caddy_bin="$ROOT/bin/caddy-linux-$ARCH"
caddy_engine_tag="${CADDY_ENGINE_TAG:-}"
if [ -z "$caddy_engine_tag" ] && [ -s "$ROOT/CADDY_ENGINE_TAG" ]; then
  caddy_engine_tag=$(tr -d ' \r\n' < "$ROOT/CADDY_ENGINE_TAG")
fi
if [ ! -x "$viya_bin" ]; then
  echo "The release package does not contain an executable Viya binary for $ARCH." >&2
  exit 1
fi
# Return 0 if tag "$1" is >= tag "$2" (e.g. caddy-v2.11.7-r10 >= caddy-v2.11.7-r2).
caddy_tag_ge() {
  awk -v a="$1" -v b="$2" '
    function parse(s, nums,    core, r, n, i, p) {
      sub(/^caddy-/, "", s); sub(/^v/, "", s)
      r = 0; core = s
      if (index(s, "-r") > 0) {
        r = substr(s, index(s, "-r") + 2)
        core = substr(s, 1, index(s, "-r") - 1)
        if (r !~ /^[0-9]+$/) return -1
      }
      if (core == "") return -1
      n = split(core, p, ".")
      for (i = 1; i <= n; i++) {
        if (p[i] !~ /^[0-9]+$/) return -1
        nums[i] = p[i] + 0
      }
      nums["len"] = n
      nums["rev"] = r + 0
      return 1
    }
    BEGIN {
      if (a == b) exit 0
      okA = parse(a, nA)
      okB = parse(b, nB)
      if (okA < 0 && okB < 0) exit (a >= b ? 0 : 1)
      if (okA > 0 && okB < 0) exit 0
      if (okA < 0 && okB > 0) exit 1
      maxL = (nA["len"] > nB["len"] ? nA["len"] : nB["len"])
      for (i = 1; i <= maxL; i++) {
        x = (i <= nA["len"] ? nA[i] : 0)
        y = (i <= nB["len"] ? nB[i] : 0)
        if (x > y) exit 0
        if (x < y) exit 1
      }
      exit (nA["rev"] >= nB["rev"] ? 0 : 1)
    }'
}

have_caddy_pkg=0
if [ -x "$caddy_bin" ]; then
  have_caddy_pkg=1
  installed_caddy_tag=""
  [ ! -r /opt/viya/bin/.caddy-engine-version ] || installed_caddy_tag=$(tr -d ' \r\n' < /opt/viya/bin/.caddy-engine-version 2>/dev/null || true)
  if [ "${CADDY_VERSION_EXPLICIT:-0}" -ne 1 ] && [ -x /opt/viya/bin/caddy ] && [ -n "$installed_caddy_tag" ] && [ -n "$caddy_engine_tag" ]; then
    if ! caddy_tag_ge "$caddy_engine_tag" "$installed_caddy_tag"; then
      echo "==> Preserving newer installed Caddy engine ($installed_caddy_tag > $caddy_engine_tag)."
      have_caddy_pkg=0
    fi
  fi
elif [ ! -x /opt/viya/bin/caddy ] && [ ! -x /var/lib/viya/bin/caddy ]; then
  echo "The release package does not contain Caddy for $ARCH and /opt/viya/bin/caddy is not installed." >&2
  echo "Run the top-level install.sh or 'viya install-caddy' to download the matching Caddy engine." >&2
  exit 1
fi

legacy_service=crpm.service
legacy_data=/var/lib/crpm
legacy_config=/etc/crpm
legacy_unit=0
viya_upgrade=0
viya_was_active=0
viya_was_enabled=0
rollback_dir=""
rollback_archive=""
rollback_ready=0
listen_dropin_written=0
custom_listen_dropin=/etc/systemd/system/viya.service.d/90-installer-listen.conf

if { [ -s "$legacy_data/crpm.db" ] || [ -s "$legacy_data/viya.db" ]; } && [ -s /var/lib/viya/viya.db ]; then
  echo "Both legacy CRPM and Viya databases exist. No files were changed." >&2
  echo "Back up both installations and choose which database to keep before retrying." >&2
  exit 1
fi
if [ -s "$legacy_data/crpm.db" ] && [ -s "$legacy_data/viya.db" ]; then
  echo "Both crpm.db and viya.db exist in $legacy_data. No files were changed; choose which database to migrate." >&2
  exit 1
fi
if [ -s /var/lib/viya/crpm.db ] && [ -s /var/lib/viya/viya.db ]; then
  echo "Both crpm.db and viya.db exist in /var/lib/viya. No files were changed." >&2
  echo "Resolve the database conflict before retrying the installation." >&2
  exit 1
fi
for keypath in \
  /var/lib/viya/master.key \
  /etc/viya/secrets/master.key \
  "$legacy_data/master.key" \
  "$legacy_config/master.key"; do
  if [ -L "$keypath" ]; then
    echo "Master key path $keypath is a symbolic link. Resolve it before retrying." >&2
    exit 1
  fi
done
for pair in \
  "/var/lib/viya/master.key:/etc/viya/secrets/master.key" \
  "$legacy_data/master.key:$legacy_config/master.key" \
  "/var/lib/viya/master.key:$legacy_config/master.key" \
  "$legacy_data/master.key:/etc/viya/secrets/master.key"; do
  left=${pair%%:*}
  right=${pair#*:}
  if [ -s "$left" ] && [ -s "$right" ] && ! cmp -s "$left" "$right"; then
    echo "Conflicting master keys found at $left and $right. No service was stopped; resolve the key conflict before retrying." >&2
    exit 1
  fi
done

if [ -x /opt/viya/bin/viya ] && [ -f /etc/systemd/system/viya.service ]; then
  viya_upgrade=1
  systemctl is-active --quiet viya.service && viya_was_active=1 || true
  systemctl is-enabled --quiet viya.service && viya_was_enabled=1 || true
fi

if [ -n "${VIYA_INSTALL_LISTEN:-}" ]; then
  if [ -s /var/lib/viya/viya.db ] || [ -s "$legacy_data/crpm.db" ] || [ -s "$legacy_data/viya.db" ]; then
    echo "VIYA_INSTALL_LISTEN is only for a fresh install. Existing installations keep their saved panel address." >&2
    exit 1
  fi
  python3 - "$VIYA_INSTALL_LISTEN" <<'PY'
import ipaddress, re, sys
value = sys.argv[1]
if "\n" in value or "\r" in value:
    raise SystemExit("Invalid VIYA_INSTALL_LISTEN: newlines are not allowed")
if value.startswith("["):
    host, sep, port = value[1:].partition("]:")
    if not sep:
        raise SystemExit("Use an address such as 127.0.0.1:8182 or [::1]:8182")
else:
    host, sep, port = value.rpartition(":")
    if not sep:
        raise SystemExit("Use an address such as 127.0.0.1:8182 or [::1]:8182")
if not port.isdigit() or not 1024 <= int(port) <= 65535:
    raise SystemExit("Panel port must be between 1024 and 65535")
if host:
    try:
        ipaddress.ip_address(host)
    except ValueError:
        if not re.fullmatch(r"[A-Za-z0-9.-]+", host):
            raise SystemExit("Panel host must be an IP address or hostname")
PY
fi

SERVICE_ENV=$(systemctl show viya.service --property=Environment --value 2>/dev/null || true)
if [ -z "$SERVICE_ENV" ] && systemctl list-unit-files "$legacy_service" --no-legend 2>/dev/null | grep -q "$legacy_service"; then
  SERVICE_ENV=$(systemctl show "$legacy_service" --property=Environment --value 2>/dev/null || true)
fi
PANEL_ENDPOINT=$(python3 - "$SERVICE_ENV" "${VIYA_INSTALL_LISTEN:-}" /var/lib/viya/viya.db "$legacy_data/crpm.db" <<'PY'
import os, shlex, sqlite3, sys
environment, override, *databases = sys.argv[1:]
settings = {}
for item in shlex.split(environment):
    if "=" in item:
        key, value = item.split("=", 1)
        settings[key] = value
# The installer deliberately defaults to a wildcard bind so a fresh server is
# reachable from the LAN. This differs from the unconfigured binary's safe
# 127.0.0.1 default; set VIYA_INSTALL_LISTEN=<LAN_IP>:8181 for a narrower
# bind. Since v0.6.3 a concrete LAN bind automatically gains loopback listeners
# in the same process, so local checks keep working without 0.0.0.0.
listen = override or settings.get("VIYA_LISTEN") or settings.get("CRPM_LISTEN") or "0.0.0.0:8181"
if listen.startswith("["):
    host, sep, port = listen[1:].partition("]:")
    if not sep: raise SystemExit("Invalid panel listen address: " + listen)
else:
    host, sep, port = listen.rpartition(":")
    if not sep: raise SystemExit("Invalid panel listen address: " + listen)
for database in databases:
    if not os.path.isfile(database): continue
    try:
        db = sqlite3.connect("file:" + database + "?mode=ro", uri=True, timeout=2)
        row = db.execute("SELECT value FROM panel_settings WHERE key='listen_port'").fetchone()
        db.close()
        if row and str(row[0]).isdigit(): port = str(row[0])
    except sqlite3.Error:
        pass
if not port.isdigit() or not 1024 <= int(port) <= 65535:
    raise SystemExit("Invalid saved panel port: " + str(port))
probe_host = host
if probe_host in ("", "0.0.0.0"): probe_host = "127.0.0.1"
elif probe_host in ("::", "[::]"): probe_host = "::1"
url_host = "[" + probe_host + "]" if ":" in probe_host else probe_host
print(url_host + "\t" + (host or "0.0.0.0") + "\t" + str(port))
PY
)
set -- $PANEL_ENDPOINT
HEALTH_HOST=$1
PANEL_BIND_HOST=$2
PANEL_PORT=$3
HEALTH_URL="http://$HEALTH_HOST:$PANEL_PORT/api/v1/health"

# A running Viya instance may own this port. Otherwise probe the exact saved
# panel address before changing files or stopping any service.
check_panel_port() {
  python3 - "$HEALTH_URL" "$PANEL_BIND_HOST" "$PANEL_PORT" <<'PY'
import socket, sys, urllib.request
url, host, port = sys.argv[1], sys.argv[2], int(sys.argv[3])
try:
    opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))
    with opener.open(url, timeout=2) as response:
        import json
        body = json.load(response)
    if body.get("ok") and body.get("caddy_ready"):
        raise SystemExit(0)
except Exception:
    pass
try:
    addresses = socket.getaddrinfo(host, port, type=socket.SOCK_STREAM, flags=socket.AI_PASSIVE)
    last_error = None
    for family, kind, proto, _, address in addresses:
        sock = socket.socket(family, kind, proto)
        try:
            sock.bind(address)
        except OSError as error:
            last_error = error
        finally:
            sock.close()
    if last_error:
        raise last_error
    if not addresses:
        raise OSError("no bind address available")
except OSError as error:
    raise SystemExit("Panel port " + str(port) + " is already occupied at " + host + ": " + str(error))
PY
}

if ! systemctl is-active --quiet viya.service && ! systemctl is-active --quiet "$legacy_service"; then
  if ! check_panel_port; then
    if [ "$viya_upgrade" -ne 0 ]; then
      echo "The configured panel port is occupied. No files were changed; change the port after resolving access to the existing installation, then retry." >&2
      exit 1
    fi
    if [ ! -r /dev/tty ] || [ ! -w /dev/tty ]; then
      echo "Rerun this installer in an interactive terminal to choose another panel port, or set VIYA_INSTALL_LISTEN=0.0.0.0:PORT." >&2
      exit 1
    fi

    while :; do
      printf 'The panel port %s is occupied. Enter a new port (1024-65535) [8182]: ' "$PANEL_PORT" >&2
      if ! IFS= read -r NEW_PANEL_PORT < /dev/tty; then
        echo "Could not read a new panel port from the terminal." >&2
        exit 1
      fi
      [ -n "$NEW_PANEL_PORT" ] || NEW_PANEL_PORT=8182
      case "$NEW_PANEL_PORT" in
        *[!0-9]*)
          echo "Enter a numeric port between 1024 and 65535." >&2
          continue
          ;;
      esac
      if [ "${#NEW_PANEL_PORT}" -gt 5 ]; then
        echo "Enter a port between 1024 and 65535." >&2
        continue
      fi
      if [ "$NEW_PANEL_PORT" -lt 1024 ] || [ "$NEW_PANEL_PORT" -gt 65535 ]; then
        echo "Enter a port between 1024 and 65535." >&2
        continue
      fi

      PANEL_PORT=$NEW_PANEL_PORT
      case "$PANEL_BIND_HOST" in
        *:*) VIYA_INSTALL_LISTEN="[$PANEL_BIND_HOST]:$PANEL_PORT" ;;
        *) VIYA_INSTALL_LISTEN="$PANEL_BIND_HOST:$PANEL_PORT" ;;
      esac
      HEALTH_URL="http://$HEALTH_HOST:$PANEL_PORT/api/v1/health"
      if check_panel_port; then
        echo "Using panel address $VIYA_INSTALL_LISTEN."
        break
      fi
    done
  fi
fi

# Host ports 80/443 belong to Caddy, but a fresh install has no sites yet, so a
# conflict here does not break the panel: Caddy boots from an empty bootstrap
# config, the readiness probe only checks the admin API, and the install
# succeeds. The failure surfaces later, on the first config apply, as
# "configuration not applied" while every site stays unreachable. So do not
# abort; report precisely who owns the port and repeat it after the install.
web_port_conflicts=""
if [ "$viya_upgrade" -eq 0 ] && ! systemctl is-active --quiet "$legacy_service"; then
  web_port_conflicts=$(python3 - <<'PY'
import errno
import os
import re
import socket
import subprocess

PORTS = [
    (socket.SOCK_STREAM, "TCP", 80),
    (socket.SOCK_STREAM, "TCP", 443),
    (socket.SOCK_DGRAM, "UDP", 443),
]
# Dual-stack: a listener bound only to [::] still blocks Caddy, and vice versa.
FAMILIES = [
    (socket.AF_INET, "0.0.0.0", "IPv4"),
    (socket.AF_INET6, "::", "IPv6"),
]


def owner_via_ss(port, socktype):
    flag = "-lntp" if socktype == socket.SOCK_STREAM else "-lnup"
    try:
        # stdout/stderr/universal_newlines keep this working on Python 3.6,
        # which is still the default python3 on several long-term distros.
        out = subprocess.run(
            ["ss", "-H", flag], stdout=subprocess.PIPE, stderr=subprocess.PIPE,
            universal_newlines=True, timeout=5
        ).stdout
    except (OSError, subprocess.SubprocessError):
        return []
    found = []
    for line in out.splitlines():
        fields = line.split()
        if len(fields) < 4 or ":" not in fields[3]:
            continue
        if fields[3].rpartition(":")[2] != str(port):
            continue
        for name, pid in re.findall(r'\("([^"]*)",pid=(\d+)', line):
            if (name, pid) not in found:
                found.append((name, pid))
    return found


def owner_via_proc(port, socktype):
    tables = ["/proc/net/tcp", "/proc/net/udp"]
    if socket.has_ipv6:
        tables += ["/proc/net/tcp6", "/proc/net/udp6"]
    if socktype == socket.SOCK_DGRAM:
        tables = [t for t in tables if t.endswith(("udp", "udp6"))]
    else:
        tables = [t for t in tables if "tcp" in t]
    suffix = ":%04X" % port
    inodes = set()
    for table in tables:
        try:
            with open(table, encoding="utf-8") as handle:
                rows = handle.read().splitlines()[1:]
        except OSError:
            continue
        for row in rows:
            cols = row.split()
            if len(cols) < 10 or not cols[1].endswith(suffix):
                continue
            if cols[9] != "0":
                inodes.add(cols[9])
    if not inodes:
        return []
    wanted = {"socket:[%s]" % inode for inode in inodes}
    found = []
    for pid in os.listdir("/proc"):
        if not pid.isdigit():
            continue
        try:
            fds = os.listdir("/proc/%s/fd" % pid)
        except OSError:
            continue
        for fd in fds:
            try:
                target = os.readlink("/proc/%s/fd/%s" % (pid, fd))
            except OSError:
                continue
            if target in wanted:
                try:
                    with open("/proc/%s/comm" % pid, encoding="utf-8") as handle:
                        name = handle.read().strip()
                except OSError:
                    name = ""
                found.append((name, pid))
                break
    return found


def unit_of(pid):
    try:
        with open("/proc/%s/cgroup" % pid, encoding="utf-8") as handle:
            text = handle.read()
    except OSError:
        return ""
    units = re.findall(r"([\w@.-]+\.service)", text)
    return units[0] if units else ""


def describe(found):
    if not found:
        return "an unidentified process"
    parts = []
    for name, pid in found[:3]:
        unit = unit_of(pid)
        parts.append("%s (pid %s%s)" % (name or "unknown", pid, ", " + unit if unit else ""))
    return ", ".join(parts)


for socktype, proto, port in PORTS:
    busy = []
    for family, host, label in FAMILIES:
        if family == socket.AF_INET6 and not socket.has_ipv6:
            continue
        try:
            sock = socket.socket(family, socktype)
        except OSError:
            continue
        try:
            sock.bind((host, port))
        except OSError as exc:
            # EADDRNOTAVAIL / EAFNOSUPPORT mean this host has no such address
            # family, which is not a conflict; only EADDRINUSE is.
            if exc.errno == errno.EADDRINUSE:
                busy.append(label)
        finally:
            sock.close()
    if not busy:
        continue
    found = owner_via_ss(port, socktype) or owner_via_proc(port, socktype)
    print(
        "Warning: %s port %d on %s is already in use by %s."
        % (proto, port, "/".join(busy), describe(found))
    )
    print(
        "  Viya still installs, but no proxy site can serve traffic until this "
        "port is free or the Web listener is moved to another port."
    )
PY
)
  if [ -n "$web_port_conflicts" ]; then
    printf '%s\n' "$web_port_conflicts" >&2
  fi
fi

rollback_install() {
  result=$?
  trap - EXIT
  if [ "$result" -eq 0 ]; then return; fi

  if [ "$viya_upgrade" -eq 1 ]; then
    if [ "$rollback_ready" -eq 1 ]; then
      echo "Installation failed; restoring the previous Viya binaries and configuration." >&2
      systemctl stop viya.service >/dev/null 2>&1 || true
      install -o viya -g viya -m 0755 "$rollback_dir/viya" /opt/viya/bin/viya
      if [ -f "$rollback_dir/caddy" ]; then
        install -o viya -g viya -m 0755 "$rollback_dir/caddy" /opt/viya/bin/caddy
      fi
      if [ -f "$rollback_dir/.caddy-engine-version" ]; then
        install -o viya -g viya -m 0644 "$rollback_dir/.caddy-engine-version" /opt/viya/bin/.caddy-engine-version
      else
        rm -f -- /opt/viya/bin/.caddy-engine-version
      fi
      install -o root -g root -m 0644 "$rollback_dir/viya.service" /etc/systemd/system/viya.service
      if [ -e "$rollback_dir/90-installer-listen.conf" ]; then
        install -d -o root -g root -m 0755 /etc/systemd/system/viya.service.d
        cp -a "$rollback_dir/90-installer-listen.conf" "$custom_listen_dropin"
      else
        rm -f -- "$custom_listen_dropin"
      fi
      systemctl daemon-reload
      if [ -n "$rollback_archive" ] && [ -x "$ROOT/scripts/restore-linux.sh" ]; then
        VIYA_DATA_DIR=/var/lib/viya VIYA_MASTER_KEY_FILE=/etc/viya/secrets/master.key sh "$ROOT/scripts/restore-linux.sh" "$rollback_archive" || {
          echo "Automatic data rollback failed. The protected backup is at $rollback_archive" >&2
          systemctl start viya.service >/dev/null 2>&1 || true
        }
      elif [ "$viya_was_active" -eq 1 ]; then
        systemctl start viya.service >/dev/null 2>&1 || true
      fi
      if [ "$viya_was_enabled" -eq 1 ]; then systemctl enable viya.service >/dev/null 2>&1 || true; else systemctl disable viya.service >/dev/null 2>&1 || true; fi
    fi
  elif [ "$legacy_unit" -eq 1 ]; then
    systemctl stop viya.service >/dev/null 2>&1 || true
    systemctl start "$legacy_service" >/dev/null 2>&1 || true
  else
    systemctl stop viya.service >/dev/null 2>&1 || true
    systemctl disable viya.service >/dev/null 2>&1 || true
    if [ "$listen_dropin_written" -eq 1 ]; then rm -f -- "$custom_listen_dropin"; fi
    systemctl daemon-reload >/dev/null 2>&1 || true
  fi
  exit "$result"
}
trap rollback_install EXIT

if [ "$viya_upgrade" -eq 1 ]; then
  stamp=$(date -u +%Y%m%dT%H%M%SZ)
  rollback_dir="/var/backups/viya/installer-$stamp"
  install -d -o root -g root -m 0700 "$rollback_dir"
  cp -a /opt/viya/bin/viya "$rollback_dir/viya"
  if [ -f /opt/viya/bin/caddy ]; then cp -a /opt/viya/bin/caddy "$rollback_dir/caddy"; fi
  if [ -f /opt/viya/bin/.caddy-engine-version ]; then cp -a /opt/viya/bin/.caddy-engine-version "$rollback_dir/.caddy-engine-version"; fi
  cp -a /etc/systemd/system/viya.service "$rollback_dir/viya.service"
  if [ -f "$custom_listen_dropin" ]; then cp -a "$custom_listen_dropin" "$rollback_dir/90-installer-listen.conf"; fi
  if [ -s /etc/viya/secrets/master.key ]; then cp -a /etc/viya/secrets/master.key "$rollback_dir/master.key"; fi
  if [ -s /var/lib/viya/viya.db ]; then
    rollback_archive=$(VIYA_DATA_DIR=/var/lib/viya VIYA_BACKUP_DIR="$rollback_dir" sh "$ROOT/scripts/backup-linux.sh")
  fi
  rollback_ready=1
  # Each snapshot holds both binaries, the unit, the master key and a full data
  # archive. Keep the three newest so repeated upgrades cannot exhaust the disk.
  ls -1dt /var/backups/viya/installer-* 2>/dev/null | tail -n +4 | while IFS= read -r old; do
    [ "$old" = "$rollback_dir" ] || rm -rf -- "$old" || true
  done
fi

if ! id viya >/dev/null 2>&1; then
  useradd --system --home-dir /var/lib/viya --shell /usr/sbin/nologin viya
fi

# Snapshot the legacy installation before migrating its files and names.
if { [ -f "$legacy_data/crpm.db" ] || [ -f "$legacy_data/viya.db" ]; } && [ -x "$ROOT/scripts/backup-linux.sh" ]; then
  legacy_backup_key="$legacy_data/master.key"
  if [ ! -s "$legacy_backup_key" ]; then legacy_backup_key="$legacy_config/secrets/master.key"; fi
  VIYA_DATA_DIR="$legacy_data" VIYA_MASTER_KEY_FILE="$legacy_backup_key" VIYA_BACKUP_DIR=/var/backups/crpm sh "$ROOT/scripts/backup-linux.sh"
fi
if [ "$viya_was_active" -eq 1 ]; then
  systemctl stop viya.service || { echo "Could not stop the running Viya service; installation cancelled." >&2; exit 1; }
else
  systemctl stop viya.service >/dev/null 2>&1 || true
fi
if systemctl list-unit-files "$legacy_service" --no-legend 2>/dev/null | grep -q "$legacy_service"; then
  legacy_unit=1
  if systemctl is-active --quiet "$legacy_service"; then
    systemctl stop "$legacy_service" || { echo "Could not stop the legacy CRPM service; installation cancelled." >&2; exit 1; }
  fi
fi

# Copy the old data first so the old service remains a usable rollback target
# until the new service has passed its readiness check.
if [ -d "$legacy_data" ] && [ ! -e /var/lib/viya/viya.db ]; then
  install -d -o viya -g viya -m 0700 /var/lib/viya
  cp -a "$legacy_data"/. /var/lib/viya/
fi
if [ -d "$legacy_config" ] && [ ! -s /etc/viya/secrets/master.key ]; then
  install -d -o root -g viya -m 0750 /etc/viya/secrets
  cp -a "$legacy_config"/. /etc/viya/
fi

# Preserve service overrides such as a custom LAN listener, translating their
# environment variable names for the Viya unit.
old_dropin=/etc/systemd/system/crpm.service.d
new_dropin=/etc/systemd/system/viya.service.d
if [ -d "$old_dropin" ] && [ ! -d "$new_dropin" ]; then
  install -d -o root -g root -m 0755 "$new_dropin"
  for file in "$old_dropin"/*.conf; do
    [ -f "$file" ] || continue
    sed 's/CRPM_/VIYA_/g' "$file" > "$new_dropin/${file##*/}"
  done
fi

# Refuse an ambiguous in-place database state instead of deleting either copy.
if [ -s /var/lib/viya/crpm.db ] && [ -s /var/lib/viya/viya.db ]; then
  echo "Both crpm.db and viya.db are present in /var/lib/viya; refusing to discard either one." >&2
  exit 1
fi

# Rename the copied database using SQLite's online backup API so the new file
# is self-contained and never depends on leftover WAL/SHM files.
if [ ! -s /var/lib/viya/viya.db ] && [ -s /var/lib/viya/crpm.db ]; then
  if ! command -v python3 >/dev/null 2>&1; then
    echo "python3 is required to migrate the legacy crpm database." >&2
    exit 1
  fi
  # Reuse the helper instead of duplicating the copy logic: Connection.backup
  # is Python 3.7+, so calling it directly aborts the migration with a
  # traceback on the Python 3.6 that CentOS, Rocky 8 and Alibaba Cloud Linux
  # still ship. The helper falls back to a transactional dump replay there.
  python3 "$ROOT/scripts/backup_archive.py" copy-db /var/lib/viya/crpm.db /var/lib/viya/viya.db
  python3 - /var/lib/viya/viya.db <<'PY'
import sqlite3, sys
db = sqlite3.connect("file:" + sys.argv[1] + "?mode=ro", uri=True)
result = db.execute("PRAGMA integrity_check").fetchone()[0]
db.close()
if result != "ok":
    raise SystemExit("Legacy Viya database migration failed integrity_check: " + str(result))
PY
  # The verified copy is now self-contained, and the original legacy directory
  # remains untouched for rollback until readiness succeeds.
  rm -f -- /var/lib/viya/crpm.db /var/lib/viya/crpm.db-wal /var/lib/viya/crpm.db-shm
fi
if [ -s /var/lib/viya/crpm.db ] && [ -s /var/lib/viya/viya.db ]; then
  echo "Database migration produced both database files; refusing to remove the legacy copy." >&2
  exit 1
fi

install -d -o viya -g viya -m 0755 /opt/viya/bin
chown viya:viya /opt/viya/bin
install -d -o viya -g viya -m 0700 /var/lib/viya
install -d -o root -g viya -m 0750 /etc/viya/secrets

legacy_key=/var/lib/viya/master.key
master_key=/etc/viya/secrets/master.key
if [ -L "$legacy_key" ] || [ -L "$master_key" ]; then
  echo "Master key paths must be regular files, not symbolic links." >&2
  exit 1
fi
if [ -s "$legacy_key" ]; then
  if [ -e "$master_key" ]; then
    if ! cmp -s "$legacy_key" "$master_key"; then
      echo "Conflicting legacy and external master keys; resolve them before upgrading." >&2
      exit 1
    fi
  else
    install -o viya -g viya -m 0600 "$legacy_key" "$master_key"
  fi
fi
if [ ! -s "$master_key" ]; then
  umask 077
  head -c 32 /dev/urandom > "$master_key"
fi
chown viya:viya "$master_key"
chmod 0600 "$master_key"

chown -R viya:viya /var/lib/viya
chmod 0700 /var/lib/viya
install -o viya -g viya -m 0755 "$viya_bin" /opt/viya/bin/viya
if [ "$have_caddy_pkg" -eq 1 ]; then
  install -o viya -g viya -m 0755 "$caddy_bin" /opt/viya/bin/caddy
  if [ -n "$caddy_engine_tag" ]; then
    printf '%s\n' "$caddy_engine_tag" > /opt/viya/bin/.caddy-engine-version
    chown viya:viya /opt/viya/bin/.caddy-engine-version
    chmod 0644 /opt/viya/bin/.caddy-engine-version
  fi
fi
install -d -o root -g root -m 0755 /opt/viya/scripts
for helper in backup-linux.sh restore-linux.sh backup_archive.py; do
  install -o root -g root -m 0755 "$ROOT/scripts/$helper" "/opt/viya/scripts/$helper"
done
install -o root -g root -m 0644 "$ROOT/deploy/systemd/viya.service" /etc/systemd/system/viya.service
if [ -n "${VIYA_INSTALL_LISTEN:-}" ]; then
  install -d -o root -g root -m 0755 /etc/systemd/system/viya.service.d
  printf '[Service]\nEnvironment=VIYA_LISTEN=%s\n' "$VIYA_INSTALL_LISTEN" > "$custom_listen_dropin"
  chmod 0644 "$custom_listen_dropin"
  listen_dropin_written=1
fi

systemctl daemon-reload
systemctl enable viya.service
systemctl restart viya.service

# Readiness probe: the health endpoint returns {"ok":true,"caddy_ready":true,...}.
# curl/wget are far more common than python3 on minimal systems, so probe with
# whichever is available and only shell out to python3 as a last resort.
probe_health() {
  url="$1"
  if command -v curl >/dev/null 2>&1; then
    curl -fsS -m 2 "$url" 2>/dev/null
  elif command -v wget >/dev/null 2>&1; then
    wget -q -T 2 -O - "$url" 2>/dev/null
  elif command -v python3 >/dev/null 2>&1; then
    python3 -c 'import sys,urllib.request;print(urllib.request.urlopen(sys.argv[1],timeout=2).read().decode())' "$url" 2>/dev/null
  else
    echo "Viya installation needs curl, wget or python3 for the readiness check." >&2
    return 2
  fi
}

SERVICE_ENV=$(systemctl show viya.service --property=Environment --value)
HEALTH_URL=$(python3 - "$SERVICE_ENV" "${VIYA_INSTALL_LISTEN:-}" /var/lib/viya/viya.db <<'PY'
import os, shlex, sqlite3, sys
environment, override, database = sys.argv[1:]
settings = {}
for item in shlex.split(environment):
    if "=" in item:
        key, value = item.split("=", 1)
        settings[key] = value
listen = override or settings.get("VIYA_LISTEN") or "0.0.0.0:8181"
if listen.startswith("["):
    host, sep, port = listen[1:].partition("]:")
    if not sep: raise SystemExit("Invalid panel listen address: " + listen)
else:
    host, sep, port = listen.rpartition(":")
    if not sep: raise SystemExit("Invalid panel listen address: " + listen)
if os.path.isfile(database):
    try:
        db = sqlite3.connect("file:" + database + "?mode=ro", uri=True, timeout=2)
        row = db.execute("SELECT value FROM panel_settings WHERE key='listen_port'").fetchone()
        db.close()
        if row and str(row[0]).isdigit(): port = str(row[0])
    except sqlite3.Error:
        pass
if not port.isdigit() or not 1024 <= int(port) <= 65535:
    raise SystemExit("Invalid saved panel port: " + str(port))
if host in ("", "0.0.0.0"): host = "127.0.0.1"
elif host in ("::", "[::]"): host = "::1"
if ":" in host: host = "[" + host + "]"
print("http://" + host + ":" + port + "/api/v1/health")
PY
)

ready=0
last_error="service did not become ready"
i=0
while [ "$i" -lt 30 ]; do
  i=$((i + 1))
  body=$(probe_health "$HEALTH_URL") || body=""
  case "$body" in
    *'"ok":true'*'"caddy_ready":true'*|*'"caddy_ready":true'*'"ok":true'*)
      ready=1; break ;;
    *)
      [ -n "$body" ] && last_error="Viya or Caddy is not ready: $body" ;;
  esac
  sleep 1
done
if [ "$ready" -ne 1 ]; then
  echo "Viya installation failed readiness check: $last_error" >&2
  systemctl stop viya.service >/dev/null 2>&1 || true
  if systemctl list-unit-files "$legacy_service" --no-legend 2>/dev/null | grep -q "$legacy_service"; then
    systemctl enable "$legacy_service" >/dev/null 2>&1 || true
    systemctl start "$legacy_service" >/dev/null 2>&1 || true
  fi
  exit 1
fi
echo "Panel address: ${HEALTH_URL%/api/v1/health}"

# From here onward Viya is healthy. Retire the old installation only after
# the new service passed its readiness check; cleanup failure must not roll
# back a working Viya service after legacy files have started moving.
trap - EXIT

# Retire legacy runtime names only after Viya is healthy; the legacy snapshot
# remains in /var/backups/viya for recovery with the documented restore tool.
if [ -d /var/log/crpm ]; then
  legacy_log_backup="/var/backups/viya/crpm-logs-$(date -u +%Y%m%dT%H%M%SZ)"
  install -d -o root -g root -m 0700 "$legacy_log_backup"
  cp -a /var/log/crpm/. "$legacy_log_backup/"
fi
if systemctl list-unit-files "$legacy_service" --no-legend 2>/dev/null | grep -q "$legacy_service"; then
  systemctl disable "$legacy_service" >/dev/null 2>&1 || true
  rm -f -- "/etc/systemd/system/$legacy_service"
fi
legacy_unit=0
rm -rf -- "$old_dropin" "$legacy_data" "$legacy_config" /opt/crpm /var/log/crpm
if [ -d /var/backups/crpm ]; then
  install -d -o root -g root -m 0700 /var/backups/viya
  cp -a /var/backups/crpm/. /var/backups/viya/
  rm -rf -- /var/backups/crpm
fi
if id crpm >/dev/null 2>&1; then userdel crpm >/dev/null 2>&1 || true; fi
if getent group crpm >/dev/null 2>&1; then groupdel crpm >/dev/null 2>&1 || true; fi
systemctl daemon-reload
systemctl --no-pager --full status viya.service
if [ -s "$legacy_key" ]; then rm -f -- "$legacy_key"; fi

# Re-state the port conflict at the very end: it is the one problem the operator
# must fix before any site works, and the earlier warning has scrolled away.
if [ -n "$web_port_conflicts" ]; then
  echo "" >&2
  echo "==================== ACTION REQUIRED ====================" >&2
  printf '%s\n' "$web_port_conflicts" >&2
  echo "" >&2
  echo "The panel is reachable and sites are saved, but none of them can serve" >&2
  echo "traffic until the ports above are released or the Web listener is moved." >&2
  echo "Find the owner:  ss -lntp 'sport = :80'" >&2
  echo "Move the port:   panel -> Web services -> listener ports" >&2
  echo "========================================================" >&2
fi

