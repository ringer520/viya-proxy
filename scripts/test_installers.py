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
        self.assertIn('raw_url=$(canonical_github_url "$url")', self.text)
        self.assertIn('if [ "$mirror_url" = "$url" ]', self.text)

    def test_sample_speed_follows_redirects(self):
        # GitHub release URLs return 302 redirects to object storage; without -L
        # curl measures 0 bytes and every route ties at 0 B/s.
        self.assertIn('curl -sL -o /dev/null -r 0-524287', self.text)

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
        self.assertIn('for prefix in "${GH_PROXY:-}" "https://ghfast.top/" "https://ghproxy.net/" "https://gh-proxy.com/" ""; do', self.text)
        self.assertIn('export GH_PROXY VERSION CADDY_VERSION SKIP_CADDY_DOWNLOAD VIYA_INSTALL_PORT', self.text)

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


if __name__=='__main__':unittest.main()
