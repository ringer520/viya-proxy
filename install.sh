#!/bin/sh
# Viya one-line installer for Linux systems booted with systemd.
#
#   curl -fsSL https://raw.githubusercontent.com/ringer520/viya-proxy/main/install.sh | sh
#
# The script detects the CPU architecture, downloads the matching prebuilt
# release, extracts it, and hands off to the bundled install-debian.sh (which
# provisions the service user, data directory, master key, systemd unit and
# readiness check).

set -eu

REPO="ringer520/viya-proxy"

# Mirror candidates in one place: the Go self-updater probes the same hosts, and
# third-party mirrors come and go, so keeping the list here avoids editing three
# loops whenever it changes.
MIRRORS="https://ghproxy.net/ https://gh-proxy.com/ https://ghfast.top/"

# Normalise GH_PROXY before anything reads it: the sudo re-exec, the OpenWrt
# bootstrap and the release URLs all concatenate it with an absolute URL, so a
# missing trailing slash produces "https://ghproxy.nethttps://…".
GH_PROXY="${GH_PROXY:-}"
if [ -n "$GH_PROXY" ]; then
  case "$GH_PROXY" in
    */) ;;
    *) GH_PROXY="${GH_PROXY}/" ;;
  esac
fi

# Pick a mirror when direct GitHub access is unavailable. This runs before the
# OpenWrt branch: routers in mainland China are exactly the hosts that cannot
# reach raw.githubusercontent.com, and they used to hit the bootstrap download
# with no mirror at all.
probe_mirror() {
  [ -z "${GH_PROXY:-}" ] || return 0
  pm_target="https://github.com/${REPO}/releases/latest/download/sha256sums.txt"
  if command -v curl >/dev/null 2>&1; then
    curl -fsSL -I --connect-timeout 4 --max-time 8 "$pm_target" >/dev/null 2>&1 && return 0
    for pm_mirror in $MIRRORS; do
      if curl -fsSL -I --connect-timeout 4 --max-time 8 "${pm_mirror}${pm_target}" >/dev/null 2>&1; then
        GH_PROXY="$pm_mirror"
        echo "==> Direct GitHub releases unreachable; using mirror: $GH_PROXY"
        return 0
      fi
    done
  elif command -v wget >/dev/null 2>&1; then
    wget --spider -T 6 -q "$pm_target" >/dev/null 2>&1 && return 0
    for pm_mirror in $MIRRORS; do
      if wget --spider -T 6 -q "${pm_mirror}${pm_target}" >/dev/null 2>&1; then
        GH_PROXY="$pm_mirror"
        echo "==> Direct GitHub releases unreachable; using mirror: $GH_PROXY"
        return 0
      fi
    done
  fi
  return 0
}

# One download attempt. "$3" picks the timeout policy:
#   fast  small files (checksums, bootstrap script)
#   big   release archive: NO low-speed circuit breaker by default (only a 45s
#         zero-byte hang guard + -C - auto-resume when partial data arrived).
#         Set VIYA_MIN_SPEED=<bytes/s> > 0 to opt into a minimum-speed cutoff.
#   slow  last resort: same no-low-speed-breaker resume loop for opt-in fallback
# Note: POSIX sh has no `local`, so helper variables use unique prefixes to
# avoid clobbering callers (in particular download()'s original URL).
download_once() {
  do_url="$1"
  do_dest="$2"
  do_mode="${3:-fast}"
  if command -v curl >/dev/null 2>&1; then
    case "$do_mode" in
      big|slow)
        do_min_speed=0
        if [ "$do_mode" = big ]; then
          do_min_speed="${VIYA_MIN_SPEED:-0}"
          case "$do_min_speed" in
            ''|*[!0-9]*) do_min_speed=0 ;;
          esac
        fi
        if [ "$do_min_speed" -gt 0 ]; then
          curl -fL --connect-timeout 10 --max-time 900 \
            --speed-limit "$do_min_speed" --speed-time 25 --progress-bar "$do_url" -o "$do_dest"
          return $?
        fi
        do_attempt=1
        do_rc=0
        while [ "$do_attempt" -le 3 ]; do
          do_rc=0
          if [ "$do_attempt" -gt 1 ] && [ -s "$do_dest" ]; then
            curl -fL -C - --connect-timeout 15 --max-time 1800 \
              --speed-limit 1 --speed-time 45 --progress-bar "$do_url" -o "$do_dest" || do_rc=$?
            if [ "$do_rc" -eq 33 ]; then
              rm -f "$do_dest"
              do_rc=0
              curl -fL --connect-timeout 15 --max-time 1800 \
                --speed-limit 1 --speed-time 45 --progress-bar "$do_url" -o "$do_dest" || do_rc=$?
            fi
          else
            curl -fL --connect-timeout 15 --max-time 1800 \
              --speed-limit 1 --speed-time 45 --progress-bar "$do_url" -o "$do_dest" || do_rc=$?
          fi
          if [ "$do_rc" -eq 0 ]; then
            return 0
          fi
          case "$do_rc" in
            18|28|35|52|55|56)
              if [ -s "$do_dest" ] && [ "$do_attempt" -lt 3 ]; then
                echo "==> Connection interrupted (curl $do_rc); resuming ($do_attempt/3)..."
                sleep 2
                do_attempt=$((do_attempt + 1))
                continue
              fi
              return "$do_rc"
              ;;
            *)
              return "$do_rc"
              ;;
          esac
        done
        return "$do_rc"
        ;;
      *)
        curl -fL --retry 1 --connect-timeout 10 --max-time 120 --progress-bar "$do_url" -o "$do_dest"
        ;;
    esac
  elif command -v wget >/dev/null 2>&1; then
    # -T bounds a stalled read on both GNU and busybox wget; --tries differs
    # between the two, so leave retries to the mirror loop below. wget has no
    # byte-rate guard, which is why the slow mode also raises its timeout.
    if [ "$do_mode" = slow ]; then
      wget -T 60 "$do_url" -O "$do_dest"
    else
      wget -T 20 "$do_url" -O "$do_dest"
    fi
  else
    echo "Error: neither curl nor wget is available. Install one and retry." >&2
    exit 1
  fi
}

# Sample ~256 KiB from a candidate and print its speed in bytes per second.
# Only HTTP 200/206 responses count so fast 403/502 error pages score 0.
sample_speed() {
  ss_url="$1"
  # -L follows GitHub release 302 redirects to object storage; --max-filesize
  # makes a server that ignores Range fail immediately instead of streaming the
  # entire archive into /dev/null just to time it.
  ss_metrics=$(curl -sL -o /dev/null -r 0-262143 --connect-timeout 4 -m 8 --max-filesize 1048576 \
    -w '%{http_code} %{size_download} %{time_total} %{time_starttransfer}' "$ss_url" 2>/dev/null || true)
  # shellcheck disable=SC2086
  set -- $ss_metrics
  awk -v code="${1:-000}" -v size="${2:-0}" -v total="${3:-0}" -v ttfb="${4:-0}" 'BEGIN {
    if ((code != "200" && code != "206") || size <= 0) { print 0; exit }
    window = total - ttfb
    if (window < 0.05) window = 0.05
    printf "%.0f\n", size / window
  }'
}

# Strip any leading mirror prefix and return the canonical GitHub URL.
canonical_github_url() {
  case "$1" in
    https://github.com/*|https://raw.githubusercontent.com/*)
      printf '%s\n' "$1"
      ;;
    *https://github.com/*)
      printf 'https://github.com/%s\n' "${1##*https://github.com/}"
      ;;
    *https://raw.githubusercontent.com/*)
      printf 'https://raw.githubusercontent.com/%s\n' "${1##*https://raw.githubusercontent.com/}"
      ;;
  esac
}

# Print the candidates fastest-first, preserving input order on ties (so an
# explicit GH_PROXY stays ahead of direct GitHub when sampling ties at 0).
rank_download_routes() {
  rr_url="$1"
  if ! command -v curl >/dev/null 2>&1; then
    printf '%s\n' "$rr_url"
    return 0
  fi
  rr_raw_url=$(canonical_github_url "$rr_url")
  rr_idx=0
  rr_ranked=$(
    {
      printf '%s\n' "$rr_url"
      if [ -n "$rr_raw_url" ]; then
        [ -z "${GH_PROXY:-}" ] || printf '%s\n' "${GH_PROXY}${rr_raw_url}"
        for rr_mirror in $MIRRORS; do printf '%s\n' "${rr_mirror}${rr_raw_url}"; done
        printf '%s\n' "$rr_raw_url"
      fi
    } | awk 'NF && !seen[$0]++' | while IFS= read -r rr_candidate; do
      rr_idx=$((rr_idx + 1))
      printf '%s %s %s\n' "$(sample_speed "$rr_candidate")" "$rr_idx" "$rr_candidate"
    done | sort -k1,1rn -k2,2n | awk '{ sub(/^[^ ]+ [^ ]+ /, ""); print }'
  )
  if [ -n "$rr_ranked" ]; then
    printf '%s\n' "$rr_ranked"
  else
    printf '%s\n' "$rr_url"
  fi
}

# Try the chosen route first, then every other mirror. The URL may already
# carry a mirror prefix, so reduce it to the canonical GitHub address and skip
# the mirror that just failed.
download() {
  dl_orig_url="$1"
  dl_dest="$2"
  dl_mode="${3:-fast}"
  if [ "$dl_mode" = big ]; then
    if command -v curl >/dev/null 2>&1; then
      echo "==> Probing fastest download route..."
    fi
    dl_ranked=$(rank_download_routes "$dl_orig_url")
    dl_best_url=""
    dl_best_bytes=0
    dl_dead_urls="
"
    while IFS= read -r dl_candidate; do
      [ -n "$dl_candidate" ] || continue
      rm -f "$dl_dest"
      [ "$dl_candidate" = "$dl_orig_url" ] || echo "==> Trying ranked route: $dl_candidate"
      dl_rc=0
      download_once "$dl_candidate" "$dl_dest" "$dl_mode" || dl_rc=$?
      if [ "$dl_rc" -eq 0 ]; then
        return 0
      fi
      if [ -f "$dl_dest" ]; then
        dl_got_bytes=$(wc -c < "$dl_dest" 2>/dev/null | tr -d ' \t\r\n' || echo 0)
        case "$dl_got_bytes" in
          ''|*[!0-9]*) dl_got_bytes=0 ;;
        esac
        if [ "$dl_got_bytes" -gt "$dl_best_bytes" ]; then
          dl_best_bytes="$dl_got_bytes"
          dl_best_url="$dl_candidate"
        fi
        rm -f "$dl_dest"
      fi
      if [ "$dl_rc" -eq 6 ]; then
        dl_dead_urls="${dl_dead_urls}${dl_candidate}
"
      fi
    done <<EOF
$dl_ranked
EOF
    dl_min_speed="${VIYA_MIN_SPEED:-0}"
    case "$dl_min_speed" in
      ''|*[!0-9]*) dl_min_speed=0 ;;
    esac
    if [ "$dl_min_speed" -gt 0 ]; then
      dl_slow_list=$(
        {
          [ -z "$dl_best_url" ] || printf '%s\n' "$dl_best_url"
          printf '%s\n' "$dl_orig_url"
          printf '%s\n' "$dl_ranked"
        } | awk 'NF && !seen[$0]++'
      )
      while IFS= read -r dl_candidate; do
        [ -n "$dl_candidate" ] || continue
        case "$dl_dead_urls" in
          *"
${dl_candidate}
"*) continue ;;
        esac
        rm -f "$dl_dest"
        echo "==> No route finished above the speed guard; retrying without speed limit: $dl_candidate"
        echo "    This can take several minutes on a slow link; progress is shown below."
        if download_once "$dl_candidate" "$dl_dest" slow; then
          return 0
        fi
      done <<EOF
$dl_slow_list
EOF
    fi
    rm -f "$dl_dest"
    echo "Error: failed to download $dl_orig_url" >&2
    exit 1
  fi
  rm -f "$dl_dest"
  if download_once "$dl_orig_url" "$dl_dest" "$dl_mode"; then
    return 0
  fi

  dl_raw_url=$(canonical_github_url "$dl_orig_url")
  if [ -n "$dl_raw_url" ]; then
    for dl_mirror in $MIRRORS ""; do
      dl_mirror_url="${dl_mirror}${dl_raw_url}"
      if [ "$dl_mirror_url" = "$dl_orig_url" ]; then
        continue
      fi
      rm -f "$dl_dest"
      echo "==> Download failed. Retrying via route: ${dl_mirror_url}"
      if download_once "$dl_mirror_url" "$dl_dest" "$dl_mode"; then
        return 0
      fi
    done
  fi

  rm -f "$dl_dest"
  echo "Error: failed to download $dl_orig_url" >&2
  exit 1
}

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

if [ "$(id -u)" -ne 0 ]; then
  if ! command -v sudo >/dev/null 2>&1; then
    echo "Error: this installer needs root privileges. Install sudo or run the command as root." >&2
    exit 1
  fi
  if [ -f "$0" ]; then
    # Started from a saved file (`curl -o install.sh` then `sh install.sh`):
    # reuse it instead of fetching the script again over the same flaky link.
    exec sudo env VERSION="${VERSION:-}" CADDY_VERSION="${CADDY_VERSION:-}" \
      SKIP_CADDY_DOWNLOAD="${SKIP_CADDY_DOWNLOAD:-}" \
      VIYA_INSTALL_LISTEN="${VIYA_INSTALL_LISTEN:-}" \
      VIYA_INSTALL_PORT="${VIYA_INSTALL_PORT:-}" \
      VIYA_MIN_SPEED="${VIYA_MIN_SPEED:-}" \
      GH_PROXY="${GH_PROXY:-}" sh "$0"
  fi
  # Piped through `curl | sh`: the script body lives on stdin, so it cannot be
  # handed to a second shell and has to be fetched again under sudo. Try the
  # configured GH_PROXY first, then public mirrors and direct GitHub.
  exec sudo env VERSION="${VERSION:-}" CADDY_VERSION="${CADDY_VERSION:-}" \
    SKIP_CADDY_DOWNLOAD="${SKIP_CADDY_DOWNLOAD:-}" \
    VIYA_INSTALL_LISTEN="${VIYA_INSTALL_LISTEN:-}" \
    VIYA_INSTALL_PORT="${VIYA_INSTALL_PORT:-}" \
    VIYA_MIN_SPEED="${VIYA_MIN_SPEED:-}" \
    GH_PROXY="${GH_PROXY:-}" \
    sh -c 'set -eu; task=$(mktemp -d); trap "rm -rf \"$task\"" EXIT; raw="https://raw.githubusercontent.com/ringer520/viya-proxy/main/install.sh"; ok=0; for prefix in "${GH_PROXY:-}" "https://ghproxy.net/" "https://gh-proxy.com/" "https://ghfast.top/" ""; do url="${prefix}${raw}"; if command -v curl >/dev/null 2>&1; then if curl -fL --retry 1 --connect-timeout 8 --max-time 60 "$url" -o "$task/install.sh"; then ok=1; break; fi; else if wget -T 15 -O "$task/install.sh" "$url"; then ok=1; break; fi; fi; done; [ "$ok" -eq 1 ] || { echo "Error: failed to download install.sh under sudo." >&2; exit 1; }; sh "$task/install.sh"'
fi

if [ "$(uname -s)" != "Linux" ]; then
  echo "Error: Viya supports Linux only." >&2
  exit 1
fi

# OpenWrt uses procd and its persistent-storage installer.
if [ -r /etc/openwrt_release ]; then
  probe_mirror
  stage=$(mktemp -d /tmp/viya-bootstrap.XXXXXX)
  trap 'rm -rf "$stage"' EXIT
  export GH_PROXY VERSION CADDY_VERSION SKIP_CADDY_DOWNLOAD VIYA_INSTALL_PORT VIYA_MIN_SPEED
  download "${GH_PROXY}https://raw.githubusercontent.com/${REPO}/main/deploy/install-openwrt.sh" "$stage/install.sh" fast
  sh "$stage/install.sh"
  exit $?
fi

# The bundled installer provisions a systemd unit. On procd (OpenWrt) or other
# init systems, install manually — see the README's procd section.
if [ ! -d /run/systemd/system ] || ! command -v systemctl >/dev/null 2>&1 || ! systemctl show-environment >/dev/null 2>&1; then
  echo "Error: this installer must run on a system booted with systemd." >&2
  echo "For OpenWrt / procd, follow the manual install steps in the README." >&2
  exit 1
fi

# Probing takes up to a few seconds per mirror, so it only runs once the host is
# known to be a supported systemd machine (or the OpenWrt branch above).
probe_mirror

# Detect the CPU architecture and pick the matching prebuilt release.
case "$(uname -m)" in
  x86_64|amd64)  ARCH="amd64" ;;
  aarch64|arm64) ARCH="arm64" ;;
  armv7l)         ARCH="armv7" ;;
  *) echo "Error: unsupported architecture '$(uname -m)'. Viya supports x86_64, aarch64 and armv7." >&2; exit 1 ;;
esac

PKG="viya-linux-$ARCH"
TARBALL="$PKG.tar.gz"

# Pin a version with: curl ... | VERSION=v1.2.3 sh
if [ -n "${VERSION:-}" ]; then
  RELEASE_URL="${GH_PROXY}https://github.com/${REPO}/releases/download/${VERSION}"
else
  RELEASE_URL="${GH_PROXY}https://github.com/${REPO}/releases/latest/download"
fi
BASE_URL="${RELEASE_URL}/${TARBALL}"
CHECKSUM_URL="${RELEASE_URL}/sha256sums.txt"

# --- Dependency preflight ---------------------------------------------------
# Viya releases ship the static panel binary (~7 MB), and this installer fetches
# the decoupled static Caddy engine (~17 MB) on demand, so there are no runtime
# libraries to install. Downloading and extracting archives still needs tar +
# curl/wget, and every HTTPS request afterwards (release download, Let's Encrypt
# ACME, one-click self-update) needs the system CA bundle. Minimal images often
# lack one or more of these, so install the missing ones through the host
# package manager.
have() { command -v "$1" >/dev/null 2>&1; }

ca_bundle_present() {
  [ -s /etc/ssl/certs/ca-certificates.crt ] && return 0
  [ -s /etc/pki/tls/certs/ca-bundle.crt ] && return 0
  [ -s /etc/ssl/cert.pem ] && return 0
  [ -d /etc/ssl/certs ] && [ -n "$(ls -A /etc/ssl/certs 2>/dev/null)" ] && return 0
  return 1
}

MISSING=""
have tar || MISSING="$MISSING tar"
have curl || have wget || MISSING="$MISSING curl"
ca_bundle_present || MISSING="$MISSING ca-certificates"
have sha256sum || MISSING="$MISSING sha256sum"
have python3 || MISSING="$MISSING python3"

if [ -n "$MISSING" ]; then
  echo "==> Installing required tools:$MISSING"
  PKGS=""
  case "$MISSING" in *tar*) PKGS="$PKGS tar" ;; esac
  case "$MISSING" in *curl*) PKGS="$PKGS curl" ;; esac
  case "$MISSING" in *ca-certificates*) PKGS="$PKGS ca-certificates" ;; esac
  case "$MISSING" in *sha256sum*) PKGS="$PKGS coreutils" ;; esac
  case "$MISSING" in *python3*) PKGS="$PKGS python3" ;; esac
  if have apt-get; then
    apt-get update -qq && apt-get install -y -qq $PKGS
  elif have dnf; then
    dnf install -y -q $PKGS
  elif have yum; then
    yum install -y -q $PKGS
  elif have apk; then
    apk add --no-cache $PKGS
  elif have zypper; then
    zypper --non-interactive install $PKGS
  elif have pacman; then
    PKGS=$(echo "$PKGS" | sed 's/python3/python/')
    pacman -Sy --noconfirm $PKGS
  else
    echo "Error: missing required tools:$MISSING and no supported package manager found." >&2
    echo "Install them manually (e.g. apt-get install$PKGS) and re-run this script." >&2
    exit 1
  fi
fi

# Fail early with a clear message rather than a cryptic download error.
have tar || { echo "Error: tar is required." >&2; exit 1; }
{ have curl || have wget; } || { echo "Error: neither curl nor wget is available." >&2; exit 1; }
have sha256sum || { echo "Error: sha256sum is required to verify the release archive." >&2; exit 1; }
have python3 || { echo "Error: python3 is required for safe database backup and migration." >&2; exit 1; }
# The backup helper sticks to the Python 3.6 standard library so older
# long-term distributions keep working; anything older fails with one clear line.
if ! python3 -c 'import sys; raise SystemExit(0 if sys.version_info >= (3, 6) else 1)' 2>/dev/null; then
  echo "Error: $(python3 -V 2>&1) is too old. Viya needs Python 3.6 or newer for safe database backup and migration." >&2
  exit 1
fi

TASK_TMPDIR="$(mktemp -d)"
trap 'rm -rf "$TASK_TMPDIR"' EXIT

echo "==> Downloading Viya from ${BASE_URL}"
download "$BASE_URL" "$TASK_TMPDIR/$TARBALL" big
download "$CHECKSUM_URL" "$TASK_TMPDIR/sha256sums.txt" fast

EXPECTED=$(awk -v file="$TARBALL" '{ f=$2; sub(/^[*]?(\.\/)?/, "", f); if (f == file) { print $1; exit } }' "$TASK_TMPDIR/sha256sums.txt")
if [ "${#EXPECTED}" -ne 64 ]; then
  echo "Error: no valid SHA-256 entry found for $TARBALL." >&2
  exit 1
fi
ACTUAL=$(sha256sum "$TASK_TMPDIR/$TARBALL" | awk '{print $1}')
if [ "$ACTUAL" != "$EXPECTED" ]; then
  echo "Error: release archive checksum mismatch; refusing to install." >&2
  exit 1
fi
echo "==> Release archive checksum verified."

echo "==> Extracting $TARBALL"
tar -tzf "$TASK_TMPDIR/$TARBALL" | awk -v p="$PKG/" 'index($0, p) != 1 || $0 ~ /(^|\/)\.\.(\/|$)/ { bad=1 } END { exit bad }' || {
  echo "Error: invalid paths in release archive." >&2
  exit 1
}
tar -xzf "$TASK_TMPDIR/$TARBALL" -C "$TASK_TMPDIR"
if [ ! -f "$TASK_TMPDIR/$PKG/deploy/install-debian.sh" ] || [ ! -x "$TASK_TMPDIR/$PKG/bin/viya-linux-$ARCH" ]; then
  echo "Error: release archive is incomplete or does not match architecture $ARCH." >&2
  exit 1
fi

CADDY_VERSION_EXPLICIT=0
CADDY_ENGINE_TAG="${CADDY_VERSION:-}"
if [ -n "$CADDY_ENGINE_TAG" ]; then
  CADDY_VERSION_EXPLICIT=1
elif [ -s "$TASK_TMPDIR/$PKG/CADDY_ENGINE_TAG" ]; then
  CADDY_ENGINE_TAG=$(tr -d ' \r\n' < "$TASK_TMPDIR/$PKG/CADDY_ENGINE_TAG")
fi
[ -n "$CADDY_ENGINE_TAG" ] || CADDY_ENGINE_TAG="caddy-v2.11.7-r1"

# Viya releases ship only the panel (~7 MB). Download the decoupled Caddy
# engine on demand when installing fresh or when a newer engine tag is needed;
# never downgrade a newer engine installed independently from the panel.
if [ ! -x "$TASK_TMPDIR/$PKG/bin/caddy-linux-$ARCH" ]; then
  INSTALLED_CADDY_TAG=""
  [ ! -r /opt/viya/bin/.caddy-engine-version ] || INSTALLED_CADDY_TAG=$(tr -d ' \r\n' < /opt/viya/bin/.caddy-engine-version 2>/dev/null || true)
  SKIP_ENGINE=0
  if [ -x /opt/viya/bin/caddy ]; then
    if [ "${SKIP_CADDY_DOWNLOAD:-0}" = "1" ]; then
      SKIP_ENGINE=1
    elif [ "$CADDY_VERSION_EXPLICIT" -eq 1 ]; then
      [ "$INSTALLED_CADDY_TAG" = "$CADDY_ENGINE_TAG" ] && SKIP_ENGINE=1
    elif [ -n "$INSTALLED_CADDY_TAG" ] && caddy_tag_ge "$INSTALLED_CADDY_TAG" "$CADDY_ENGINE_TAG"; then
      SKIP_ENGINE=1
    fi
  fi
  if [ "$SKIP_ENGINE" -eq 1 ]; then
    echo "==> Reusing installed Caddy engine (${INSTALLED_CADDY_TAG:-existing}); skipping engine download."
  else
    CADDY_TARBALL="viya-caddy-linux-$ARCH.tar.gz"
    CADDY_RELEASE_URL="${GH_PROXY}https://github.com/${REPO}/releases/download/${CADDY_ENGINE_TAG}"
    echo "==> Downloading Caddy engine (${CADDY_ENGINE_TAG}) from ${CADDY_RELEASE_URL}/${CADDY_TARBALL}"
    download "${CADDY_RELEASE_URL}/${CADDY_TARBALL}" "$TASK_TMPDIR/$CADDY_TARBALL" big
    download "${CADDY_RELEASE_URL}/sha256sums.txt" "$TASK_TMPDIR/caddy-sha256sums.txt" fast
    CADDY_EXPECTED=$(awk -v file="$CADDY_TARBALL" '{ f=$2; sub(/^[*]?(\.\/)?/, "", f); if (f == file) { print $1; exit } }' "$TASK_TMPDIR/caddy-sha256sums.txt")
    if [ "${#CADDY_EXPECTED}" -ne 64 ]; then
      echo "Error: no valid SHA-256 entry found for $CADDY_TARBALL." >&2
      exit 1
    fi
    CADDY_ACTUAL=$(sha256sum "$TASK_TMPDIR/$CADDY_TARBALL" | awk '{print $1}')
    if [ "$CADDY_ACTUAL" != "$CADDY_EXPECTED" ]; then
      echo "Error: Caddy engine archive checksum mismatch; refusing to install." >&2
      exit 1
    fi
    echo "==> Caddy engine checksum verified."
    mkdir -p "$TASK_TMPDIR/caddy-stage"
    tar -tzf "$TASK_TMPDIR/$CADDY_TARBALL" | awk '$0 ~ /(^|\/)\.\.(\/|$)/ || $0 ~ /^\// { bad=1 } END { exit bad }' || {
      echo "Error: invalid paths in Caddy engine archive." >&2
      exit 1
    }
    tar -xzf "$TASK_TMPDIR/$CADDY_TARBALL" -C "$TASK_TMPDIR/caddy-stage"
    if [ -x "$TASK_TMPDIR/caddy-stage/caddy-linux-$ARCH" ]; then
      mv -f "$TASK_TMPDIR/caddy-stage/caddy-linux-$ARCH" "$TASK_TMPDIR/$PKG/bin/caddy-linux-$ARCH"
    elif [ -x "$TASK_TMPDIR/caddy-stage/bin/caddy-linux-$ARCH" ]; then
      mv -f "$TASK_TMPDIR/caddy-stage/bin/caddy-linux-$ARCH" "$TASK_TMPDIR/$PKG/bin/caddy-linux-$ARCH"
    else
      echo "Error: Caddy engine archive does not contain caddy-linux-$ARCH." >&2
      exit 1
    fi
  fi
fi

echo "==> Installing"
CADDY_ENGINE_TAG="$CADDY_ENGINE_TAG" CADDY_VERSION_EXPLICIT="$CADDY_VERSION_EXPLICIT" sh "$TASK_TMPDIR/$PKG/deploy/install-debian.sh"

echo
echo "==> Viya installed successfully."
echo "    Open the panel from a trusted LAN:"
PANEL_PORT=${VIYA_INSTALL_LISTEN:-}
PANEL_PORT=${PANEL_PORT##*:}
if [ -z "$PANEL_PORT" ]; then
  PANEL_PORT=$(python3 - <<'PY' 2>/dev/null || true
import shlex, sqlite3, subprocess
port = "8181"
try:
    env = subprocess.check_output(["systemctl", "show", "viya.service", "--property=Environment", "--value"], universal_newlines=True)
    settings = dict(item.split("=", 1) for item in shlex.split(env) if "=" in item)
    listen = settings.get("VIYA_LISTEN", "")
    if listen.startswith("["):
        port = listen[listen.rfind("]:") + 2:]
    elif ":" in listen:
        port = listen.rsplit(":", 1)[1]
except Exception:
    pass
try:
    db = sqlite3.connect("file:/var/lib/viya/viya.db?mode=ro", uri=True, timeout=2)
    row = db.execute("SELECT value FROM panel_settings WHERE key='listen_port'").fetchone()
    if row and str(row[0]).isdigit(): port = str(row[0])
except Exception:
    pass
print(port if port.isdigit() else "8181")
PY
  )
fi
[ -n "$PANEL_PORT" ] || PANEL_PORT=8181
if command -v hostname >/dev/null 2>&1; then
  LAN_IPS=$(hostname -I 2>/dev/null || true)
  if [ -n "$LAN_IPS" ]; then
    for LAN_IP in $LAN_IPS; do
      case "$LAN_IP" in
        *:*) printf '      http://[%s]:%s\n' "$LAN_IP" "$PANEL_PORT" ;;
        *) printf '      http://%s:%s\n' "$LAN_IP" "$PANEL_PORT" ;;
      esac
    done
  else
    printf '      http://<server-LAN-IP>:%s\n' "$PANEL_PORT"
  fi
else
  printf '      http://<server-LAN-IP>:%s\n' "$PANEL_PORT"
fi
# Describe the address the unit was actually installed with. The bare binary
# defaults to loopback, while the installer defaults to a wildcard bind; a
# custom VIYA_INSTALL_LISTEN can be either, so a fixed "all interfaces" line
# would be wrong for tunnel-only and single-LAN-IP installs.
PANEL_BIND_HOST=$(python3 - <<'PY' 2>/dev/null || true
import shlex, subprocess
try:
    env = subprocess.check_output(
        ["systemctl", "show", "viya.service", "--property=Environment", "--value"],
        universal_newlines=True,
    )
    settings = dict(item.split("=", 1) for item in shlex.split(env) if "=" in item)
    listen = settings.get("VIYA_LISTEN", "")
    host = listen.rsplit(":", 1)[0] if ":" in listen else listen
    print(host.strip("[]").lower())
except Exception:
    pass
PY
  )
if [ "$PANEL_BIND_HOST" = "127.0.0.1" ] || [ "$PANEL_BIND_HOST" = "::1" ] || [ "$PANEL_BIND_HOST" = "localhost" ]; then
  printf '    The panel is bound to loopback only; open it through an SSH tunnel.\n'
elif [ "$PANEL_BIND_HOST" = "0.0.0.0" ] || [ "$PANEL_BIND_HOST" = "::" ] || [ -z "$PANEL_BIND_HOST" ]; then
  printf '    The panel listens on all interfaces; restrict TCP %s to your LAN in the host firewall if needed.\n' "$PANEL_PORT"
else
  printf '    The panel is bound to %s; make sure that address is reachable from your LAN.\n' "$PANEL_BIND_HOST"
fi
