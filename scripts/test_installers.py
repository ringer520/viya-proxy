"""Installer control-flow checks in a temporary filesystem with mocked systemd.
Real shell/Python backup code runs; no host services or accounts are modified.
"""
import os
import http.server
import threading
from pathlib import Path
import shutil
import socket
import sqlite3
import subprocess
import tempfile
import unittest

ROOT = Path(__file__).resolve().parents[1]

@unittest.skipUnless(os.name == 'posix', 'POSIX installation flow runs on Linux')
class LinuxInstallerTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory(prefix='viya-install-test-')
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name)
        self.pkg = self.root/'package'
        self.mock = self.root/'mock'; self.mock.mkdir()
        self.env = dict(os.environ, PATH=str(self.mock)+':'+os.environ['PATH'], TEST_ROOT=str(self.root))
        with socket.socket() as s:
            s.bind(('127.0.0.1',0)); self.port=s.getsockname()[1]
        self.env['TEST_PORT']=str(self.port)
        for name in ['run/systemd/system','etc/systemd/system','var/lib','opt','var/backups']:
            (self.root/name).mkdir(parents=True,exist_ok=True)
        for name in ['deploy/install-debian.sh','deploy/systemd/viya.service','scripts/backup-linux.sh','scripts/restore-linux.sh','scripts/backup_archive.py']:
            dest=self.pkg/name;dest.parent.mkdir(parents=True,exist_ok=True)
            text=(ROOT/name).read_text()
            for path in ['/etc','/var','/opt','/run']:
                text=text.replace(path,str(self.root)+path)
            dest.write_text(text);dest.chmod(0o755)
        for name in ['viya','caddy']:
            p=self.pkg/f'bin/{name}-linux-amd64';p.parent.mkdir(exist_ok=True);p.write_text('#!/bin/sh\nexit 0\n');p.chmod(0o755)
        self.tool('id', 'echo 0\n')
        self.tool('chown', 'exit 0\n')
        self.tool('getent', 'case "$*" in *crpm*) exit 1;;*) exit 0;;esac\n')
        self.tool('sleep', 'exit 0\n')
        self.tool('uname','echo x86_64\n')
        self.tool('curl','if [ "${TEST_FAIL_HEALTH:-0}" = 1 ] && [ ! -f "$TEST_ROOT/rollback" ];then exit 1;fi\nprintf \'{"ok":true,"caddy_ready":true}\'\n')
        self.tool('install', '''args=''
while [ "$#" -gt 0 ];do
 case "$1" in -o|-g) shift 2;;*) args="$args '$1'";shift;;esac
done
eval 'exec /usr/bin/install '"$args"
''')
        self.tool('systemctl', '''case "$1" in
 show-environment) exit 0;;
 show) echo "VIYA_LISTEN=127.0.0.1:$TEST_PORT VIYA_DATA_DIR=$TEST_ROOT/var/lib/viya VIYA_MASTER_KEY_FILE=$TEST_ROOT/etc/viya/secrets/master.key";;
 is-active|is-enabled) case "$*" in *crpm*) exit 1;;esac; [ -f "$TEST_ROOT/running" ];;
 start) touch "$TEST_ROOT/running" "$TEST_ROOT/rollback";;
 restart|enable) touch "$TEST_ROOT/running";;
 stop|disable) rm -f "$TEST_ROOT/running";;
 list-unit-files) exit 0;;
 *) exit 0;;esac
''')
    def tool(self,name,body):
        p=self.mock/name;p.write_text('#!/bin/sh\n'+body);p.chmod(0o755)
    def run_install(self,override=True,fail=False):
        env=dict(self.env)
        if override:env['VIYA_INSTALL_LISTEN']='127.0.0.1:'+str(self.port)
        if fail:env['TEST_FAIL_HEALTH']='1'
        return subprocess.run(['sh',str(self.pkg/'deploy/install-debian.sh')],env=env,text=True,capture_output=True,timeout=30)
    def test_fresh_install_lan_override_and_key_permissions(self):
        result=self.run_install();self.assertEqual(result.returncode,0,result.stdout+result.stderr)
        self.assertTrue((self.root/'opt/viya/bin/viya').exists())
        key=self.root/'etc/viya/secrets/master.key';self.assertEqual(len(key.read_bytes()),32)
        self.assertEqual(key.stat().st_mode&0o777,0o600)
        self.assertIn(str(self.port),(self.root/'etc/systemd/system/viya.service.d/90-installer-listen.conf').read_text())
    def test_port_conflict_does_not_install(self):
        with socket.socket() as occupied:
            occupied.bind(('127.0.0.1',self.port));occupied.listen()
            result=self.run_install()
        self.assertNotEqual(result.returncode,0)
        self.assertFalse((self.root/'opt/viya/bin/viya').exists())
    def seed_upgrade(self):
        result=self.run_install();self.assertEqual(result.returncode,0,result.stderr)
        with sqlite3.connect(self.root/'var/lib/viya/viya.db') as db:
            db.execute('CREATE TABLE panel_settings(key TEXT PRIMARY KEY,value TEXT)')
            db.execute("INSERT INTO panel_settings VALUES('keep','original')")
        self.key=(self.root/'etc/viya/secrets/master.key').read_bytes()
        class Health(http.server.BaseHTTPRequestHandler):
            def do_GET(self):
                self.send_response(200);self.end_headers();self.wfile.write(b'{"ok":true,"caddy_ready":true}')
            def log_message(self,*args):pass
        server=http.server.ThreadingHTTPServer(('127.0.0.1',self.port),Health)
        threading.Thread(target=server.serve_forever,daemon=True).start()
        self.addCleanup(server.server_close);self.addCleanup(server.shutdown)

    def test_upgrade_keeps_database_and_key(self):
        self.seed_upgrade();result=self.run_install(override=False)
        self.assertEqual(result.returncode,0,result.stdout+result.stderr)
        self.assertEqual(self.key,(self.root/'etc/viya/secrets/master.key').read_bytes())
        with sqlite3.connect(self.root/'var/lib/viya/viya.db') as db:self.assertEqual(db.execute('SELECT value FROM panel_settings').fetchone()[0],'original')
        self.assertTrue(list((self.root/'var/backups/viya').glob('installer-*/*.tar.gz')))
    def test_upgrade_reuses_existing_caddy_when_package_omits_caddy(self):
        self.seed_upgrade()
        existing_caddy = (self.root/'opt/viya/bin/caddy').read_bytes()
        (self.pkg/'bin/caddy-linux-amd64').unlink()
        result = self.run_install(override=False)
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertEqual(existing_caddy, (self.root/'opt/viya/bin/caddy').read_bytes())
    def test_upgrade_health_failure_rolls_back_binary(self):
        self.seed_upgrade();old=(self.root/'opt/viya/bin/viya').read_bytes()
        (self.pkg/'bin/viya-linux-amd64').write_text('#!/bin/sh\n# new candidate\nexit 0\n')
        result=self.run_install(override=False,fail=True)
        self.assertNotEqual(result.returncode,0)
        self.assertEqual(old,(self.root/'opt/viya/bin/viya').read_bytes())
        self.assertEqual(self.key,(self.root/'etc/viya/secrets/master.key').read_bytes())

class InstallScriptMirrorTests(unittest.TestCase):
    """Static checks on install.sh: they run on every platform."""

    def setUp(self):
        self.text = (ROOT / 'install.sh').read_text()

    def test_gh_proxy_is_normalised_before_first_url_use(self):
        # The sudo re-exec and the OpenWrt bootstrap prefix a full URL with
        # GH_PROXY, so the trailing slash must be added before them.
        normalise = self.text.index('GH_PROXY="${GH_PROXY}/"')
        first_url = self.text.index('${GH_PROXY}https://raw.githubusercontent.com')
        self.assertLess(normalise, first_url)

    def test_download_fallback_unwraps_mirror_prefix(self):
        # A URL that already points at a mirror must still fall back to the
        # other mirrors without double-prefixing, so the canonical GitHub
        # address is extracted first for both big-file ranking and small files.
        self.assertIn('canonical_github_url()', self.text)
        self.assertIn('${1##*https://github.com/}', self.text)
        self.assertIn('dl_raw_url=$(canonical_github_url "$dl_orig_url")', self.text)
        self.assertIn('if [ "$dl_mirror_url" = "$dl_orig_url" ]', self.text)

    def test_sample_speed_follows_redirects(self):
        # GitHub release URLs return 302 redirects to object storage; without -L
        # curl measures 0 bytes and every route ties at 0 B/s. HTTP status is
        # also checked so fast 403/502 error pages score 0.
        self.assertIn('curl -sL -o /dev/null -r 0-262143', self.text)
        self.assertIn('%{http_code}', self.text)

    def test_openwrt_bootstrap_exports_proxy(self):
        self.assertIn('export GH_PROXY', self.text)

    def test_decoupled_caddy_engine_tag_matches_source_of_truth(self):
        engine_tag = (ROOT / 'build/caddy/ENGINE_VERSION').read_text(encoding='utf-8').strip()
        self.assertTrue(engine_tag.startswith('caddy-v'))
        self.assertIn(engine_tag, self.text)
        openwrt = (ROOT / 'deploy/install-openwrt.sh').read_text(encoding='utf-8')
        self.assertIn(engine_tag, openwrt)
        self.assertIn('viya-caddy-linux-$ARCH.tar.gz', self.text)
        self.assertIn('viya-caddy-linux-$ARCH.tar.gz', openwrt)

    def test_sudo_forwards_port_and_uses_mirror_fallbacks(self):
        self.assertIn('VIYA_INSTALL_PORT="${VIYA_INSTALL_PORT:-}"', self.text)
        self.assertIn('VIYA_MIN_SPEED="${VIYA_MIN_SPEED:-}"', self.text)
        self.assertIn('for prefix in "${GH_PROXY:-}" "https://ghproxy.net/" "https://gh-proxy.com/" "https://ghfast.top/" ""; do', self.text)
        self.assertIn('export GH_PROXY VERSION CADDY_VERSION SKIP_CADDY_DOWNLOAD VIYA_INSTALL_PORT VIYA_MIN_SPEED', self.text)

    def test_openwrt_offline_and_ipv6_and_rollback_fixes_present(self):
        openwrt = (ROOT / 'deploy/install-openwrt.sh').read_text(encoding='utf-8')
        self.assertIn('Using local extracted package at $SCRIPT_ROOT', openwrt)
        self.assertIn('Preserving newer installed Caddy engine', openwrt)
        self.assertIn('rm -f -- /opt/viya/bin/.caddy-engine-version', openwrt)
        self.assertIn('PROBE_HOST="[$PROBE_HOST]"', openwrt)

    def test_debian_non_downgrade_and_data_dir_fallback_and_rollback_present(self):
        debian = (ROOT / 'deploy/install-debian.sh').read_text(encoding='utf-8')
        self.assertIn('/var/lib/viya/bin/caddy', debian)
        self.assertIn('Preserving newer installed Caddy engine', debian)
        self.assertIn('rm -f -- /opt/viya/bin/.caddy-engine-version', debian)


def _find_posix_sh():
    found = shutil.which('sh')
    if found:
        return found
    for candidate in (r'C:\Program Files\Git\bin\sh.exe', '/bin/sh', '/usr/bin/sh'):
        if os.path.isfile(candidate):
            return candidate
    return None


@unittest.skipUnless(_find_posix_sh() is not None, 'POSIX sh required')
class ShellSimulationTests(unittest.TestCase):
    """Execute real shell syntax and helper logic using POSIX sh (Linux or Git Bash)."""

    def _run_sh(self, script):
        sh = _find_posix_sh()
        return subprocess.run([sh, '-c', script], stdout=subprocess.PIPE, stderr=subprocess.PIPE, universal_newlines=True, timeout=15)

    def test_all_installer_scripts_pass_sh_n(self):
        sh = _find_posix_sh()
        for rel in ('install.sh', 'deploy/install-debian.sh', 'deploy/install-openwrt.sh'):
            res = subprocess.run([sh, '-n', str(ROOT / rel)], stdout=subprocess.PIPE, stderr=subprocess.PIPE, universal_newlines=True, timeout=10)
            self.assertEqual(res.returncode, 0, f'{rel}: {res.stderr}')

    def test_caddy_tag_ge_comparisons_in_all_scripts(self):
        for rel in ('install.sh', 'deploy/install-debian.sh', 'deploy/install-openwrt.sh'):
            text = (ROOT / rel).read_text(encoding='utf-8')
            start = text.index('caddy_tag_ge()')
            end = text.index("}'", start) + 2
            func_src = text[start:end] + '\n}\n'
            cases = [
                ('caddy-v2.11.7-r1', 'caddy-v2.11.7-r1', 0),
                ('caddy-v2.11.7-r2', 'caddy-v2.11.7-r1', 0),
                ('caddy-v2.11.7-r10', 'caddy-v2.11.7-r2', 0),
                ('caddy-v2.12.0-r1', 'caddy-v2.11.7-r9', 0),
                ('caddy-v2.11.7-r1', 'caddy-v2.11.7-r2', 1),
                ('caddy-v2.11.7-r9', 'caddy-v2.12.0-r1', 1),
                ('caddy-v2.11.7-r1', '', 0),
                ('', 'caddy-v2.11.7-r1', 1),
            ]
            for a, b, want in cases:
                with self.subTest(script=rel, a=a, b=b):
                    res = self._run_sh(f'{func_src}\ncaddy_tag_ge "{a}" "{b}"')
                    self.assertEqual(res.returncode, want, f'{rel} caddy_tag_ge({a}, {b}) -> rc={res.returncode} err={res.stderr}')

    def test_checksum_awk_handles_star_and_dot_slash(self):
        snippet = r'''
printf '0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef *./viya-linux-amd64.tar.gz\n' | \
  awk -v file="viya-linux-amd64.tar.gz" '{ f=$2; sub(/^[*]?(\.\/)?/, "", f); if (f == file) { print $1; exit } }'
'''
        res = self._run_sh(snippet)
        self.assertEqual(res.returncode, 0, res.stderr)
        self.assertEqual(res.stdout.strip(), '0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef')

    def _extract_functions(self, rel, start_marker, end_marker):
        text = (ROOT / rel).read_text(encoding='utf-8')
        start = text.index(start_marker)
        end = text.index(end_marker, start)
        return text[start:end]

    def _make_mock_env(self, tmp_dir, curl_body):
        bin_dir = Path(tmp_dir) / 'bin'
        bin_dir.mkdir(exist_ok=True)
        for name, body in [('curl', curl_body), ('sleep', 'exit 0\n')]:
            p = bin_dir / name
            p.write_text('#!/bin/sh\n' + body, encoding='utf-8', newline='\n')
            p.chmod(0o755)
        env = dict(os.environ)
        env['TEST_TMP'] = str(tmp_dir).replace('\\', '/')
        if os.name == 'nt' and len(env['TEST_TMP']) >= 2 and env['TEST_TMP'][1] == ':':
            env['TEST_TMP'] = '/' + env['TEST_TMP'][0].lower() + env['TEST_TMP'][2:]
        return env

    def _run_sh_env(self, script, env, tmp_dir):
        sh = _find_posix_sh()
        script_file = Path(tmp_dir) / 'run.sh'
        script_file.write_text(script, encoding='utf-8', newline='\n')
        return subprocess.run(
            [sh, str(script_file)],
            env=env,
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            universal_newlines=True,
            timeout=20,
        )

    def test_install_sh_slow_fallback_prefers_most_progress_and_skips_dns_dead(self):
        funcs = self._extract_functions('install.sh', 'MIRRORS=', '# Return 0 if tag')
        curl_mock = r'''
log="$TEST_TMP/curl.log"
is_sample=0; has_limit=0; out=""; url=""
while [ "$#" -gt 0 ]; do
  case "$1" in
    -r) is_sample=1; shift 2 ;;
    --speed-limit)
      if [ "$2" -gt 1 ]; then has_limit=1; fi
      shift 2 ;;
    -o) out="$2"; shift 2 ;;
    http*) url="$1"; shift ;;
    *) shift ;;
  esac
done
if [ "$is_sample" -eq 1 ]; then
  case "$url" in
    https://github.com/*) printf '206 40000 1.0 0.2' ;;
    https://ghproxy.net/*) printf '206 30000 1.0 0.2' ;;
    https://gh-proxy.com/*) printf '206 20000 1.0 0.2' ;;
    https://ghfast.top/*) printf '000 0 1.0 0.0' ;;
  esac
  exit 0
fi
printf 'limit=%s url=%s\n' "$has_limit" "$url" >> "$log"
case "$url" in
  https://github.com/*)
    dd if=/dev/zero of="$out" bs=1 count=2000 2>/dev/null
    exit 28 ;;
  https://ghproxy.net/*)
    dd if=/dev/zero of="$out" bs=1 count=1500 2>/dev/null
    exit 28 ;;
  https://gh-proxy.com/*)
    if [ "$has_limit" -eq 1 ]; then
      dd if=/dev/zero of="$out" bs=1 count=15000 2>/dev/null
      exit 28
    fi
    printf 'OK-ARCHIVE' > "$out"
    exit 0 ;;
  https://ghfast.top/*)
    exit 6 ;;
esac
exit 1
'''
        with tempfile.TemporaryDirectory(prefix='viya-dl-test-') as tmp:
            env = self._make_mock_env(tmp, curl_mock)
            script = f'''set -eu
export PATH="$TEST_TMP/bin:$PATH"
{funcs}
GH_PROXY="https://ghproxy.net/"
VIYA_MIN_SPEED=20480
url="https://ghproxy.net/https://github.com/ringer520/viya-proxy/releases/latest/download/viya-linux-amd64.tar.gz"
dest="$TEST_TMP/archive.tar.gz"
download "$url" "$dest" big
printf 'CALLER_URL=%s\n' "$url"
printf 'CONTENT=%s\n' "$(cat "$dest")"
'''
            res = self._run_sh_env(script, env, tmp)
            self.assertEqual(res.returncode, 0, res.stdout + res.stderr)
            self.assertIn('CONTENT=OK-ARCHIVE', res.stdout)
            self.assertIn('CALLER_URL=https://ghproxy.net/https://github.com/ringer520/viya-proxy/releases/latest/download/viya-linux-amd64.tar.gz', res.stdout)
            calls = (Path(tmp) / 'curl.log').read_text(encoding='utf-8').splitlines()
            # Slow fallback invokes curl with zero-byte guard (--speed-limit 1), not 20480.
            slow_calls = [c for c in calls if c.startswith('limit=0 ') or 'speed=1 ' in c]
            self.assertEqual(len(slow_calls), 1, calls)
            self.assertIn('gh-proxy.com', slow_calls[0])
            self.assertFalse(any('ghfast.top' in c for c in slow_calls), calls)

    def test_install_sh_slow_mode_resumes_with_continue_flag(self):
        funcs = self._extract_functions('install.sh', 'MIRRORS=', '# Return 0 if tag')
        curl_mock = r'''
has_resume=0; out=""
while [ "$#" -gt 0 ]; do
  case "$1" in
    -C) has_resume=1; shift 2 ;;
    -o) out="$2"; shift 2 ;;
    *) shift ;;
  esac
done
if [ "$has_resume" -eq 0 ]; then
  printf 'part1-' > "$out"
  exit 56
fi
printf 'part2' >> "$out"
exit 0
'''
        with tempfile.TemporaryDirectory(prefix='viya-resume-test-') as tmp:
            env = self._make_mock_env(tmp, curl_mock)
            script = f'''set -eu
export PATH="$TEST_TMP/bin:$PATH"
{funcs}
download_once "https://ghproxy.net/https://github.com/ringer520/viya-proxy/releases/latest/download/a.tar.gz" "$TEST_TMP/a.tar.gz" slow
cat "$TEST_TMP/a.tar.gz"
'''
            res = self._run_sh_env(script, env, tmp)
            self.assertEqual(res.returncode, 0, res.stdout + res.stderr)
            self.assertIn('resuming (1/3)', res.stdout)
            self.assertEqual((Path(tmp) / 'a.tar.gz').read_text(encoding='utf-8'), 'part1-part2')

    def test_install_sh_sample_speed_rejects_502_and_preserves_gh_proxy_tie(self):
        funcs = self._extract_functions('install.sh', 'MIRRORS=', '# Return 0 if tag')
        curl_mock = r'''
url=""
while [ "$#" -gt 0 ]; do
  case "$1" in
    http*) url="$1"; shift ;;
    *) shift ;;
  esac
done
case "$url" in
  https://github.com/*) printf '502 8000 0.1 0.05' ;;
  *) printf '000 0 8.0 0.0' ;;
esac
exit 0
'''
        with tempfile.TemporaryDirectory(prefix='viya-rank-test-') as tmp:
            env = self._make_mock_env(tmp, curl_mock)
            script = f'''set -eu
export PATH="$TEST_TMP/bin:$PATH"
{funcs}
GH_PROXY="https://gh-proxy.com/"
u="https://gh-proxy.com/https://github.com/ringer520/viya-proxy/releases/latest/download/viya-linux-amd64.tar.gz"
printf 'SPEED=%s\n' "$(sample_speed "https://github.com/ringer520/viya-proxy/releases/latest/download/viya-linux-amd64.tar.gz")"
printf 'FIRST=%s\n' "$(rank_download_routes "$u" | head -n 1)"
'''
            res = self._run_sh_env(script, env, tmp)
            self.assertEqual(res.returncode, 0, res.stdout + res.stderr)
            self.assertIn('SPEED=0', res.stdout)
            self.assertIn('FIRST=https://gh-proxy.com/https://github.com/ringer520/viya-proxy/releases/latest/download/viya-linux-amd64.tar.gz', res.stdout)

    def test_install_sh_default_has_no_low_speed_breaker_and_resumes_in_place(self):
        funcs = self._extract_functions('install.sh', 'MIRRORS=', '# Return 0 if tag')
        # Case 1: default big mode uses only --speed-limit 1 --speed-time 45 and resumes partial download.
        curl_resume = r'''
printf '%s\n' "$*" >> "$TEST_TMP/args.log"
has_resume=0; out=""
while [ "$#" -gt 0 ]; do
  case "$1" in
    -C) has_resume=1; shift 2 ;;
    -o) out="$2"; shift 2 ;;
    *) shift ;;
  esac
done
if [ "$has_resume" -eq 0 ]; then
  printf 'part1-' > "$out"
  exit 28
fi
printf 'part2' >> "$out"
exit 0
'''
        with tempfile.TemporaryDirectory(prefix='viya-default-big-') as tmp:
            env = self._make_mock_env(tmp, curl_resume)
            env.pop('VIYA_MIN_SPEED', None)
            script = f'''set -eu
export PATH="$TEST_TMP/bin:$PATH"
{funcs}
download_once "https://ghproxy.net/https://github.com/ringer520/viya-proxy/releases/latest/download/a.tar.gz" "$TEST_TMP/a.tar.gz" big
'''
            res = self._run_sh_env(script, env, tmp)
            self.assertEqual(res.returncode, 0, res.stdout + res.stderr)
            args = (Path(tmp) / 'args.log').read_text(encoding='utf-8').splitlines()
            self.assertEqual(len(args), 2, args)
            self.assertIn('--speed-limit 1 --speed-time 45', args[0])
            self.assertNotIn('20480', args[0])
            self.assertNotIn('122880', args[0])
            self.assertIn('-C -', args[1])
            self.assertEqual((Path(tmp) / 'a.tar.gz').read_text(encoding='utf-8'), 'part1-part2')

        # Case 2: 0 bytes transferred on timeout returns immediately (1 attempt) to switch route.
        curl_zero = r'''
printf 'call\n' >> "$TEST_TMP/zero.log"
exit 28
'''
        with tempfile.TemporaryDirectory(prefix='viya-zero-big-') as tmp:
            env = self._make_mock_env(tmp, curl_zero)
            env.pop('VIYA_MIN_SPEED', None)
            script = f'''set -eu
export PATH="$TEST_TMP/bin:$PATH"
{funcs}
download_once "https://ghproxy.net/https://github.com/ringer520/viya-proxy/releases/latest/download/a.tar.gz" "$TEST_TMP/a.tar.gz" big
'''
            res = self._run_sh_env(script, env, tmp)
            self.assertEqual(res.returncode, 28, res.stdout + res.stderr)
            calls = (Path(tmp) / 'zero.log').read_text(encoding='utf-8').splitlines()
            self.assertEqual(len(calls), 1, calls)

    def test_openwrt_slow_fallback_prefers_most_progress_and_skips_dns_dead(self):
        funcs = self._extract_functions('deploy/install-openwrt.sh', 'MIRRORS=', 'probe_mirror\n')
        funcs2 = self._extract_functions('deploy/install-openwrt.sh', 'download_once(){', 'PKG=viya-linux-$ARCH')
        curl_mock = r'''
log="$TEST_TMP/curl.log"
has_limit=0; out=""; url=""
while [ "$#" -gt 0 ]; do
  case "$1" in
    --speed-limit)
      if [ "$2" -gt 1 ]; then has_limit=1; fi
      shift 2 ;;
    -o) out="$2"; shift 2 ;;
    http*) url="$1"; shift ;;
    *) shift ;;
  esac
done
printf 'limit=%s url=%s\n' "$has_limit" "$url" >> "$log"
case "$url" in
  https://github.com/*)
    dd if=/dev/zero of="$out" bs=1 count=1000 2>/dev/null
    exit 28 ;;
  https://ghproxy.net/*)
    dd if=/dev/zero of="$out" bs=1 count=1500 2>/dev/null
    exit 28 ;;
  https://gh-proxy.com/*)
    if [ "$has_limit" -eq 1 ]; then
      dd if=/dev/zero of="$out" bs=1 count=12000 2>/dev/null
      exit 28
    fi
    printf 'OPENWRT-OK' > "$out"
    exit 0 ;;
  https://ghfast.top/*)
    exit 6 ;;
esac
exit 1
'''
        with tempfile.TemporaryDirectory(prefix='viya-owrt-dl-') as tmp:
            env = self._make_mock_env(tmp, curl_mock)
            script = f'''set -eu
export PATH="$TEST_TMP/bin:$PATH"
GH_PROXY="https://ghproxy.net/"
VIYA_MIN_SPEED=20480
{funcs}
{funcs2}
download "https://ghproxy.net/https://github.com/ringer520/viya-proxy/releases/latest/download/viya-linux-amd64.tar.gz" "$TEST_TMP/a.tar.gz" big
cat "$TEST_TMP/a.tar.gz"
'''
            res = self._run_sh_env(script, env, tmp)
            self.assertEqual(res.returncode, 0, res.stdout + res.stderr)
            self.assertTrue(res.stdout.endswith('OPENWRT-OK'), res.stdout)
            calls = (Path(tmp) / 'curl.log').read_text(encoding='utf-8').splitlines()
            slow_calls = [c for c in calls if c.startswith('limit=0 ')]
            self.assertEqual(len(slow_calls), 1, calls)
            self.assertIn('gh-proxy.com', slow_calls[0])
            self.assertFalse(any('ghfast.top' in c for c in slow_calls), calls)


if __name__=='__main__':unittest.main()
