#!/bin/sh
# OpenWrt/procd installer. Data and master keys remain on persistent storage.
set -eu
[ "$(id -u)" -eq 0 ] || { echo 'Run as root.' >&2; exit 1; }
[ -r /etc/openwrt_release ] && [ -x /sbin/procd ] && command -v uci >/dev/null 2>&1 || { echo 'This installer requires OpenWrt with procd and UCI.' >&2; exit 1; }
case "$(uname -m)" in x86_64|amd64) ARCH=amd64;;aarch64|arm64) ARCH=arm64;;armv7l|armv7) ARCH=armv7;;*) echo 'Supported: amd64, arm64, armv7. MIPS is not supported.' >&2;exit 1;;esac
for tool in tar sha256sum awk df du; do command -v "$tool" >/dev/null 2>&1 || { echo "Missing tool: $tool" >&2;exit 1; };done
if [ ! -s /etc/ssl/certs/ca-certificates.crt ] && [ ! -s /etc/ssl/cert.pem ];then
 echo 'Install HTTPS certificates first: opkg update && opkg install ca-bundle (or apk add ca-certificates on apk-based OpenWrt).' >&2;exit 1
fi
# Return 0 if tag "$1" is >= tag "$2" (e.g. caddy-v2.11.7-r10 >= caddy-v2.11.7-r2).
caddy_tag_ge(){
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
GH_PROXY="${GH_PROXY:-}"
if [ -n "$GH_PROXY" ]; then case "$GH_PROXY" in */) ;; *) GH_PROXY="${GH_PROXY}/" ;; esac; fi
# Same mirror list as install.sh and the Go self-updater. A router in mainland
# China usually cannot reach github.com at all, and this installer used to have
# no fallback whatsoever: one dead URL and the upgrade stalled.
MIRRORS="https://ghproxy.net/ https://gh-proxy.com/ https://ghfast.top/"
probe_mirror(){
 [ -z "$GH_PROXY" ] || return 0
 pm_target='https://github.com/ringer520/viya-proxy/releases/latest/download/sha256sums.txt'
 if command -v curl >/dev/null 2>&1;then
  curl -fsSL -I --connect-timeout 4 --max-time 8 "$pm_target" >/dev/null 2>&1 && return 0
  for pm_mirror in $MIRRORS;do
   if curl -fsSL -I --connect-timeout 4 --max-time 8 "${pm_mirror}${pm_target}" >/dev/null 2>&1;then GH_PROXY="$pm_mirror";echo "==> Direct GitHub releases unreachable; using mirror: $GH_PROXY";return 0;fi
  done
 else
  wget --spider -T 6 -q "$pm_target" >/dev/null 2>&1 && return 0
  for pm_mirror in $MIRRORS;do
   if wget --spider -T 6 -q "${pm_mirror}${pm_target}" >/dev/null 2>&1;then GH_PROXY="$pm_mirror";echo "==> Direct GitHub releases unreachable; using mirror: $GH_PROXY";return 0;fi
  done
 fi
 return 0
}
probe_mirror
BASE="${GH_PROXY}https://github.com/ringer520/viya-proxy/releases/latest/download"
[ -z "${VERSION:-}" ] || BASE="${GH_PROXY}https://github.com/ringer520/viya-proxy/releases/download/$VERSION"
STAGE=$(mktemp -d /tmp/viya-install.XXXXXX)
BACKUP='';CHANGED=0;WAS_RUNNING=0;SUCCESS=0;STOPPED=0;HAD_SERVICE=0
cleanup(){
 result=$?
 if [ "$CHANGED" -eq 1 ] && [ "$SUCCESS" -eq 0 ];then
  /etc/init.d/viya stop || true
  for file in viya caddy;do [ ! -f "$BACKUP/$file" ] || { cp "$BACKUP/$file" "/opt/viya/bin/$file.rollback"; chmod 755 "/opt/viya/bin/$file.rollback"; mv -f "/opt/viya/bin/$file.rollback" "/opt/viya/bin/$file"; };done
  if [ -f "$BACKUP/.caddy-engine-version" ];then cp -a "$BACKUP/.caddy-engine-version" /opt/viya/bin/.caddy-engine-version;else rm -f -- /opt/viya/bin/.caddy-engine-version;fi
  if [ -d "$BACKUP/data" ];then
   [ ! -d "$DATA_DIR" ] || mv "$DATA_DIR" "$BACKUP/failed-data"
   cp -a "$BACKUP/data" "$DATA_DIR"
  fi
  echo "Installation failed. Previous files restored where available. Backup: $BACKUP" >&2
 fi
 if [ "$SUCCESS" -eq 0 ];then
  if [ "$HAD_SERVICE" -eq 0 ] && [ "$CHANGED" -eq 1 ];then /etc/init.d/viya disable || true;fi
  if [ "$STOPPED" -eq 1 ] && [ "$WAS_RUNNING" -eq 1 ];then /etc/init.d/viya start || true;fi
 fi
 rm -rf "$STAGE"
 exit "$result"
}
trap cleanup EXIT
trap 'exit 1' HUP INT TERM
# One attempt. $3 picks the timeout policy: fast (small files), big (release
# archive: NO low-speed breaker by default, only 45s zero-byte stall guard +
# -C - auto-resume; set VIYA_MIN_SPEED > 0 to opt in), slow (opt-in fallback).
# Prefixed names avoid clobbering caller variables in busybox POSIX sh.
download_once(){
 do_url=$1;do_dest=$2;do_mode=${3:-fast}
 if command -v curl >/dev/null 2>&1;then
  case "$do_mode" in
   big|slow)
    do_min_speed=0
    if [ "$do_mode" = big ];then
     do_min_speed="${VIYA_MIN_SPEED:-0}"
     case "$do_min_speed" in ''|*[!0-9]*) do_min_speed=0;;esac
    fi
    if [ "$do_min_speed" -gt 0 ];then
     curl -fL --connect-timeout 15 --max-time 900 --speed-limit "$do_min_speed" --speed-time 25 --progress-bar "$do_url" -o "$do_dest"
     return $?
    fi
    do_attempt=1;do_rc=0
    while [ "$do_attempt" -le 3 ];do
     do_rc=0
     if [ "$do_attempt" -gt 1 ] && [ -s "$do_dest" ];then
      curl -fL -C - --connect-timeout 15 --max-time 1800 --speed-limit 1 --speed-time 45 --progress-bar "$do_url" -o "$do_dest" || do_rc=$?
      if [ "$do_rc" -eq 33 ];then
       rm -f "$do_dest";do_rc=0
       curl -fL --connect-timeout 15 --max-time 1800 --speed-limit 1 --speed-time 45 --progress-bar "$do_url" -o "$do_dest" || do_rc=$?
      fi
     else
      curl -fL --connect-timeout 15 --max-time 1800 --speed-limit 1 --speed-time 45 --progress-bar "$do_url" -o "$do_dest" || do_rc=$?
     fi
     [ "$do_rc" -eq 0 ] && return 0
     case "$do_rc" in
      18|28|35|52|55|56)
       if [ -s "$do_dest" ] && [ "$do_attempt" -lt 3 ];then
        echo "==> Connection interrupted (curl $do_rc); resuming ($do_attempt/3)..."
        sleep 2;do_attempt=$((do_attempt + 1));continue
       fi
       return "$do_rc"
       ;;
      *) return "$do_rc";;
     esac
    done
    return "$do_rc"
    ;;
   *) curl -fL --retry 2 --connect-timeout 15 --max-time 120 --progress-bar "$do_url" -o "$do_dest";;
  esac
 elif command -v wget >/dev/null 2>&1;then
  if [ "$do_mode" = slow ];then wget -T 60 -O "$do_dest" "$do_url";else wget -T 20 -O "$do_dest" "$do_url";fi
 else echo 'Install curl or wget first.' >&2;exit 1;fi
}
download(){
 dl_orig_url=$1;dl_dest=$2;dl_mode=${3:-fast}
 dl_raw=''
 case "$dl_orig_url" in
  https://github.com/*) dl_raw="$dl_orig_url";;
  *https://github.com/*) dl_raw="https://github.com/${dl_orig_url##*https://github.com/}";;
 esac
 dl_candidates=$(
  {
   printf '%s\n' "$dl_orig_url"
   if [ -n "$dl_raw" ];then
    for dl_mirror in $MIRRORS;do printf '%s\n' "${dl_mirror}${dl_raw}";done
    printf '%s\n' "$dl_raw"
   fi
  } | awk 'NF && !seen[$0]++'
 )
 dl_best_url='';dl_best_bytes=0;dl_dead_urls="
"
 while IFS= read -r dl_candidate;do
  [ -n "$dl_candidate" ] || continue
  rm -f "$dl_dest"
  [ "$dl_candidate" = "$dl_orig_url" ] || echo "==> Retrying via route: ${dl_candidate}"
  dl_rc=0
  download_once "$dl_candidate" "$dl_dest" "$dl_mode" || dl_rc=$?
  [ "$dl_rc" -eq 0 ] && return 0
  if [ -f "$dl_dest" ];then
   dl_got_bytes=$(wc -c < "$dl_dest" 2>/dev/null | tr -d ' \t\r\n' || echo 0)
   case "$dl_got_bytes" in ''|*[!0-9]*) dl_got_bytes=0;;esac
   if [ "$dl_got_bytes" -gt "$dl_best_bytes" ];then dl_best_bytes="$dl_got_bytes";dl_best_url="$dl_candidate";fi
   rm -f "$dl_dest"
  fi
  if [ "$dl_rc" -eq 6 ];then dl_dead_urls="${dl_dead_urls}${dl_candidate}
";fi
 done <<EOF
$dl_candidates
EOF
 dl_min_speed="${VIYA_MIN_SPEED:-0}"
 case "$dl_min_speed" in ''|*[!0-9]*) dl_min_speed=0;;esac
 if [ "$dl_mode" = big ] && [ "$dl_min_speed" -gt 0 ];then
  dl_slow_list=$(
   {
    [ -z "$dl_best_url" ] || printf '%s\n' "$dl_best_url"
    printf '%s\n' "$dl_orig_url"
    printf '%s\n' "$dl_candidates"
   } | awk 'NF && !seen[$0]++'
  )
  while IFS= read -r dl_candidate;do
   [ -n "$dl_candidate" ] || continue
   case "$dl_dead_urls" in *"
${dl_candidate}
"*) continue;;esac
   rm -f "$dl_dest"
   echo "==> No route finished above the speed guard; retrying without speed limit: $dl_candidate"
   download_once "$dl_candidate" "$dl_dest" slow && return 0
  done <<EOF
$dl_slow_list
EOF
 fi
 rm -f "$dl_dest"
 return 1
}
PKG=viya-linux-$ARCH
SCRIPT_ROOT=$(CDPATH= cd -- "$(dirname -- "$0")/../.." 2>/dev/null && pwd || true)
PKG_ROOT=''
if [ -n "$SCRIPT_ROOT" ] && [ -f "$SCRIPT_ROOT/bin/viya-linux-$ARCH" ] && [ ! -L "$SCRIPT_ROOT/bin/viya-linux-$ARCH" ] && [ -f "$SCRIPT_ROOT/deploy/openwrt/viya" ];then
 echo "==> Using local extracted package at $SCRIPT_ROOT"
 PKG_ROOT="$SCRIPT_ROOT"
else
 DOWNLOAD_FREE=$(df -Pk "$STAGE" | awk 'END{print $4}')
 [ "$DOWNLOAD_FREE" -ge 49152 ] || { echo 'At least 48 MiB free in /tmp is required for download and extraction.' >&2;exit 1; }
 echo "==> Downloading $PKG"
 download "$BASE/$PKG.tar.gz" "$STAGE/$PKG.tar.gz" big || { echo 'Release archive download failed on every mirror.' >&2;exit 1; }
 download "$BASE/sha256sums.txt" "$STAGE/sha256sums.txt" fast || { echo 'Checksum download failed on every mirror.' >&2;exit 1; }
 EXPECTED=$(awk -v f="$PKG.tar.gz" '{ n=$2; sub(/^[*]?(\.\/)?/, "", n); if (n==f) { print $1; exit } }' "$STAGE/sha256sums.txt")
 [ "${#EXPECTED}" -eq 64 ] || { echo 'Release checksum missing.' >&2;exit 1; }
 ACTUAL=$(sha256sum "$STAGE/$PKG.tar.gz" | awk '{print $1}')
 [ "$EXPECTED" = "$ACTUAL" ] || { echo 'Checksum mismatch; installation cancelled.' >&2;exit 1; }
 tar -tzf "$STAGE/$PKG.tar.gz" | awk -v p="$PKG/" 'index($0,p)!=1||$0~/(^|\/)\.\.(\/|$)/{bad=1} END{exit bad}' || { echo 'Invalid archive paths.' >&2;exit 1; }
 tar -xzf "$STAGE/$PKG.tar.gz" -C "$STAGE"
 rm -f "$STAGE/$PKG.tar.gz"
 PKG_ROOT="$STAGE/$PKG"
fi
for file in "bin/viya-linux-$ARCH" deploy/openwrt/viya;do [ -f "$PKG_ROOT/$file" ] && [ ! -L "$PKG_ROOT/$file" ] || { echo "Package file missing/invalid: $file" >&2;exit 1; };done

DATA_DIR=$(uci -q get viya.main.data_dir || true)
[ -n "$DATA_DIR" ] || DATA_DIR=$(sed -n 's/^DATA_DIR=\(\/[-A-Za-z0-9_/.]*\)$/\1/p' /etc/init.d/viya 2>/dev/null || true)
DATA_DIR=${DATA_DIR:-/opt/viya/data}
case "$DATA_DIR" in */../*|*/..|*/./*|*/.) echo 'Invalid data path.' >&2;exit 1;;esac
case "$DATA_DIR" in /opt/viya/*|/mnt/*|/media/*) ;;*) echo 'Custom data path needs a manual backup/install. Use /opt/viya/data or a mounted /mnt or /media subdirectory.' >&2;exit 1;;esac
[ ! -L "$DATA_DIR" ] || { echo 'Data directory must not be a symlink.' >&2;exit 1; }

CADDY_VERSION_EXPLICIT=0
CADDY_ENGINE_TAG="${CADDY_VERSION:-}"
if [ -n "$CADDY_ENGINE_TAG" ];then
 CADDY_VERSION_EXPLICIT=1
elif [ -s "$PKG_ROOT/CADDY_ENGINE_TAG" ];then
 CADDY_ENGINE_TAG=$(tr -d ' \r\n' < "$PKG_ROOT/CADDY_ENGINE_TAG")
fi
[ -n "$CADDY_ENGINE_TAG" ] || CADDY_ENGINE_TAG='caddy-v2.11.7-r1'
INSTALLED_CADDY_TAG=''
[ ! -r /opt/viya/bin/.caddy-engine-version ] || INSTALLED_CADDY_TAG=$(tr -d ' \r\n' < /opt/viya/bin/.caddy-engine-version 2>/dev/null || true)
EXISTING_CADDY=0
if [ -x /opt/viya/bin/caddy ] || [ -x "$DATA_DIR/bin/caddy" ];then
 EXISTING_CADDY=1
 [ -n "$INSTALLED_CADDY_TAG" ] || [ ! -r "$DATA_DIR/bin/.caddy-engine-version" ] || INSTALLED_CADDY_TAG=$(tr -d ' \r\n' < "$DATA_DIR/bin/.caddy-engine-version" 2>/dev/null || true)
fi
HAVE_CADDY_PKG=0
if [ -f "$PKG_ROOT/bin/caddy-linux-$ARCH" ] && [ ! -L "$PKG_ROOT/bin/caddy-linux-$ARCH" ];then
 HAVE_CADDY_PKG=1
 if [ "$CADDY_VERSION_EXPLICIT" -eq 0 ] && [ "$EXISTING_CADDY" -eq 1 ] && [ -n "$INSTALLED_CADDY_TAG" ] && ! caddy_tag_ge "$CADDY_ENGINE_TAG" "$INSTALLED_CADDY_TAG";then
  echo "==> Preserving newer installed Caddy engine ($INSTALLED_CADDY_TAG > $CADDY_ENGINE_TAG)."
  HAVE_CADDY_PKG=0
 fi
else
 SKIP_ENGINE=0
 if [ "$EXISTING_CADDY" -eq 1 ];then
  if [ "${SKIP_CADDY_DOWNLOAD:-0}" = "1" ];then
   SKIP_ENGINE=1
  elif [ "$CADDY_VERSION_EXPLICIT" -eq 1 ];then
   [ "$INSTALLED_CADDY_TAG" = "$CADDY_ENGINE_TAG" ] && SKIP_ENGINE=1
  elif [ -n "$INSTALLED_CADDY_TAG" ] && caddy_tag_ge "$INSTALLED_CADDY_TAG" "$CADDY_ENGINE_TAG";then
   SKIP_ENGINE=1
  fi
 fi
 if [ "$SKIP_ENGINE" -eq 1 ];then
  echo "==> Reusing installed Caddy engine (${INSTALLED_CADDY_TAG:-existing}); skipping engine download."
 else
  CADDY_FREE=$(df -Pk "$STAGE" | awk 'END{print $4}')
  [ "$CADDY_FREE" -ge 98304 ] || { echo 'At least 96 MiB free in /tmp is required to download and extract the Caddy engine.' >&2;exit 1; }
  CADDY_TARBALL="viya-caddy-linux-$ARCH.tar.gz"
  CADDY_BASE="${GH_PROXY}https://github.com/ringer520/viya-proxy/releases/download/$CADDY_ENGINE_TAG"
  echo "==> Downloading Caddy engine ($CADDY_ENGINE_TAG)"
  download "$CADDY_BASE/$CADDY_TARBALL" "$STAGE/$CADDY_TARBALL" big || { echo 'Caddy engine archive download failed on every mirror.' >&2;exit 1; }
  download "$CADDY_BASE/sha256sums.txt" "$STAGE/caddy-sha256sums.txt" fast || { echo 'Caddy engine checksum download failed on every mirror.' >&2;exit 1; }
  CADDY_EXPECTED=$(awk -v f="$CADDY_TARBALL" '{ n=$2; sub(/^[*]?(\.\/)?/, "", n); if (n==f) { print $1; exit } }' "$STAGE/caddy-sha256sums.txt")
  [ "${#CADDY_EXPECTED}" -eq 64 ] || { echo 'Caddy engine checksum missing.' >&2;exit 1; }
  CADDY_ACTUAL=$(sha256sum "$STAGE/$CADDY_TARBALL" | awk '{print $1}')
  [ "$CADDY_EXPECTED" = "$CADDY_ACTUAL" ] || { echo 'Caddy engine checksum mismatch; installation cancelled.' >&2;exit 1; }
  tar -tzf "$STAGE/$CADDY_TARBALL" | awk '$0~/(^|\/)\.\.(\/|$)/||$0~/^\//{bad=1} END{exit bad}' || { echo 'Invalid Caddy archive paths.' >&2;exit 1; }
  mkdir -p "$STAGE/caddy-stage"
  tar -xzf "$STAGE/$CADDY_TARBALL" -C "$STAGE/caddy-stage"
  rm -f "$STAGE/$CADDY_TARBALL"
  if [ -f "$STAGE/caddy-stage/caddy-linux-$ARCH" ] && [ ! -L "$STAGE/caddy-stage/caddy-linux-$ARCH" ];then
   CADDY_SRC="$STAGE/caddy-stage/caddy-linux-$ARCH"
  elif [ -f "$STAGE/caddy-stage/bin/caddy-linux-$ARCH" ] && [ ! -L "$STAGE/caddy-stage/bin/caddy-linux-$ARCH" ];then
   CADDY_SRC="$STAGE/caddy-stage/bin/caddy-linux-$ARCH"
  else
   echo "Caddy archive missing caddy-linux-$ARCH." >&2;exit 1
  fi
  HAVE_CADDY_PKG=1
 fi
fi
[ -n "${CADDY_SRC:-}" ] || CADDY_SRC="$PKG_ROOT/bin/caddy-linux-$ARCH"
PORT=${VIYA_INSTALL_PORT:-8181}
case "$PORT" in ''|*[!0-9]*) echo 'Invalid panel port.' >&2;exit 1;;esac
[ "$PORT" -ge 1024 ] && [ "$PORT" -le 65535 ] || { echo 'Panel port must be 1024-65535.' >&2;exit 1; }
if [ ! -f /etc/init.d/viya ];then
 port_busy(){ netstat -lnt 2>/dev/null | awk -v p=":$PORT" '$4~p"$"{found=1}END{exit !found}'; }
 command -v netstat >/dev/null 2>&1 || { echo 'netstat is required for the port conflict check.' >&2;exit 1; }
 while port_busy;do
  echo "Panel port $PORT is occupied." >&2
  if [ -r /dev/tty ] && [ -w /dev/tty ];then
   printf 'Choose a new panel port (1024-65535): ' >/dev/tty; read -r PORT </dev/tty
   case "$PORT" in ''|*[!0-9]*) exit 1;;esac
   [ "$PORT" -ge 1024 ] && [ "$PORT" -le 65535 ] || exit 1
  else echo 'Set VIYA_INSTALL_PORT to an available port and retry.' >&2;exit 1;fi
 done
fi

# Ports 80/443 belong to Caddy, but a fresh install has no sites yet, so a
# conflict here does not break the panel: Caddy boots from an empty bootstrap
# config, the readiness probe only checks the admin API, and the install
# succeeds. The failure surfaces later, on the first config apply, as
# "configuration not applied" while every site stays unreachable.
#
# On OpenWrt this is not an edge case: LuCI's uhttpd owns :80 by default, so the
# default Web listener cannot bind unless LuCI moves aside. Report precisely who
# owns the port and repeat it after the install instead of aborting.
#
# OpenWrt ships no python3 and no ss, so unlike install-debian.sh this probes
# listening sockets with busybox netstat. A server port that is taken is by
# definition in the LISTEN state, which makes netstat a faithful substitute.
web_port_conflicts=""
# Prints "<families>|<owners>" for a listening socket, or nothing when free.
web_port_owner(){
 case "$1" in
  tcp) wpo_table=$(netstat -lntp 2>/dev/null || true);;
  udp) wpo_table=$(netstat -lnup 2>/dev/null || true);;
  *) return 1;;
 esac
 printf '%s\n' "$wpo_table" | awk -v want=":$2" '
  {
   if ($4 !~ (want "$")) next
   # Dual stack: a socket bound only to [::] still blocks Caddy, and vice versa.
   if (split($4, parts, ":") > 2) v6 = 1; else v4 = 1
   for (i = 5; i <= NF; i++) {
    if ($i ~ /^[0-9]+\//) {
     split($i, kv, "/")
     key = kv[1] " " kv[2]
     if (!(key in seen)) { seen[key] = 1; list[++count] = key }
    }
   }
  }
  END {
   if (!v4 && !v6) exit 1
   fam = v4 ? "IPv4" : ""
   if (v6) fam = (fam == "" ? "IPv6" : fam "/IPv6")
   who = ""
   for (i = 1; i <= count; i++) {
    # netstat -p prints "PID/program", so the name is the second half.
    split(list[i], kv, " ")
    # No systemd units here; name the owning service explicitly instead.
    tail = (kv[2] == "uhttpd") ? ", LuCI web interface" : ""
    item = (kv[2] == "" ? "unknown" : kv[2]) " (pid " kv[1] tail ")"
    who = (who == "" ? item : who ", " item)
   }
   if (who == "") who = "an unidentified process"
   printf "%s|%s\n", fam, who
  }'
}
if [ ! -f /etc/init.d/viya ] && command -v netstat >/dev/null 2>&1;then
 for spec in 'tcp 80' 'tcp 443' 'udp 443';do
  wpo_info=$(web_port_owner ${spec% *} ${spec#* } || true)
  [ -n "$wpo_info" ] || continue
  web_port_conflicts="${web_port_conflicts}Warning: $(printf '%s' "${spec% *}" | tr 'a-z' 'A-Z') port ${spec#* } on ${wpo_info%%|*} is already in use by ${wpo_info#*|}.
  Viya still installs, but no proxy site can serve traffic until this port is free or the Web listener is moved to another port.
"
 done
 if [ -n "$web_port_conflicts" ];then printf '%s\n' "$web_port_conflicts" >&2;fi
fi
mkdir -p /opt/viya/bin /etc/viya/secrets
NEED=$(du -sk "$PKG_ROOT/bin" | awk '{print $1}')
if [ "$HAVE_CADDY_PKG" -eq 1 ] && [ -f "$CADDY_SRC" ];then NEED=$((NEED + $(du -sk "$CADDY_SRC" | awk '{print $1}')));fi
if [ -d "$DATA_DIR" ];then NEED=$((NEED + $(du -sk "$DATA_DIR" | awk '{print $1}')));fi
# Keep both old binaries and a consistent stopped-service data copy on upgrades.
NEED=$((NEED * 2 + 8192));FREE=$(df -Pk /opt/viya | awk 'END{print $4}')
[ "$FREE" -ge "$NEED" ] || { echo "Insufficient persistent storage: need about $NEED KiB, available $FREE KiB." >&2;exit 1; }
BACKUP=/opt/viya/backups/install-$(date -u +%Y%m%d-%H%M%S)
mkdir -p "$BACKUP";chmod 700 "$BACKUP"
# Every snapshot copies both binaries and the whole data directory. Keep the
# three newest so repeated upgrades cannot fill the overlay.
ls -1dt /opt/viya/backups/install-* 2>/dev/null | tail -n +4 | while IFS= read -r old;do
 [ "$old" = "$BACKUP" ] || rm -rf "$old" || true
done
if [ -f /etc/init.d/viya ];then
 HAD_SERVICE=1
 /etc/init.d/viya running >/dev/null 2>&1 && WAS_RUNNING=1 || true
 cp /etc/init.d/viya "$BACKUP/init-script"
 /etc/init.d/viya stop
 STOPPED=1
fi
for file in viya caddy;do [ ! -f "/opt/viya/bin/$file" ] || cp -a "/opt/viya/bin/$file" "$BACKUP/$file";done
[ ! -f /opt/viya/bin/.caddy-engine-version ] || cp -a /opt/viya/bin/.caddy-engine-version "$BACKUP/.caddy-engine-version"
[ ! -d "$DATA_DIR" ] || cp -a "$DATA_DIR" "$BACKUP/data"
[ ! -d /etc/viya/secrets ] || cp -a /etc/viya/secrets "$BACKUP/secrets"
CHANGED=1
cp "$PKG_ROOT/bin/viya-linux-$ARCH" "/opt/viya/bin/viya.new";chmod 755 "/opt/viya/bin/viya.new";mv -f "/opt/viya/bin/viya.new" "/opt/viya/bin/viya"
if [ "$HAVE_CADDY_PKG" -eq 1 ];then
 cp "$CADDY_SRC" "/opt/viya/bin/caddy.new";chmod 755 "/opt/viya/bin/caddy.new";mv -f "/opt/viya/bin/caddy.new" "/opt/viya/bin/caddy"
 [ -z "$CADDY_ENGINE_TAG" ] || printf '%s\n' "$CADDY_ENGINE_TAG" > /opt/viya/bin/.caddy-engine-version
fi
if [ ! -f /etc/init.d/viya ];then
 cp "$PKG_ROOT/deploy/openwrt/viya" /etc/init.d/viya
 if [ ! -f /etc/config/viya ];then
  printf "config viya 'main'\n\toption listen '0.0.0.0:%s'\n\toption data_dir '/opt/viya/data'\n" "$PORT" > /etc/config/viya
 fi
fi
chmod 755 /etc/init.d/viya
/etc/init.d/viya enable
/etc/init.d/viya start
LISTEN=$(uci -q get viya.main.listen || true)
if command -v netstat >/dev/null 2>&1;then
 ACTUAL_LISTEN=$(netstat -lntp 2>/dev/null | awk '$7 ~ /\/viya$/ {print $4;exit}')
 [ -z "$ACTUAL_LISTEN" ] || LISTEN=$ACTUAL_LISTEN
fi
LISTEN=${LISTEN:-127.0.0.1:8181};PORT=${LISTEN##*:}
PROBE_HOST=${LISTEN%:*};case "$PROBE_HOST" in 0.0.0.0|'') PROBE_HOST=127.0.0.1;;'::'|'[::]') PROBE_HOST='[::1]';;\[*\]) ;;*:*) PROBE_HOST="[$PROBE_HOST]";;esac
READY=0
for attempt in 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15;do
 if command -v curl >/dev/null 2>&1;then HEALTH=$(curl -fsS --max-time 3 "http://$PROBE_HOST:$PORT/api/v1/health" || true)
 else HEALTH=$(wget -qO- "http://$PROBE_HOST:$PORT/api/v1/health" || true);fi
 if printf '%s' "$HEALTH" | grep -q '"caddy_ready":true';then READY=1;break;fi
 sleep 1
done
[ "$READY" -eq 1 ] || { echo 'Readiness check failed. Check logread -e viya.' >&2;exit 1; }
SUCCESS=1
echo '==> Viya installed, healthy and enabled at boot.'
echo "==> Panel: http://<router-LAN-IP>:$PORT (existing custom service/listen configuration is preserved)."
echo "==> Upgrade backup: $BACKUP"
if [ -n "$web_port_conflicts" ];then
 echo "==================== ACTION REQUIRED ====================" >&2
 printf '%s\n' "$web_port_conflicts" >&2
 echo "The panel is reachable and sites are saved, but none of them can serve" >&2
 echo "traffic until the ports above are released or the Web listener is moved." >&2
 echo "Find the owner:  netstat -lntp | grep ':80 '" >&2
 echo "Free port 80:    uci set uhttpd.main.listen_http='0.0.0.0:8080' '[::]:8080'" >&2
 echo "                 uci commit uhttpd && /etc/init.d/uhttpd restart" >&2
 echo "Move Viya:       panel -> Web services -> listener ports" >&2
 echo "========================================================" >&2
fi
