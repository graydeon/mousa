#!/usr/bin/env python3
import hashlib
import os
import subprocess
import sys
import tempfile
import threading
import unittest
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]

TAG = 'v0.1.0-alpha.1'
BINARY = 'mousa-linux-amd64'
GOOD = b'#!/bin/sh\nprintf "verified version\\n"\n'
BAD_VERSION = b'#!/bin/sh\nexit 7\n'
OLD = b'previous installation\n'


class InstallContractTest(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.work = Path(self.temp.name)
        self.home = self.work / 'home'
        self.tmpdir = self.work / 'tmp'
        self.home.mkdir()
        self.tmpdir.mkdir()
        self.destination = self.home / '.local' / 'bin' / 'mousa'
        self.assets = {
            '/' + BINARY: GOOD,
            '/SHA256SUMS': (hashlib.sha256(GOOD).hexdigest() + '  ' + BINARY + '\n').encode(),
        }
        self.short_path = None
        self.requests = []
        test = self

        class Handler(BaseHTTPRequestHandler):
            protocol_version = 'HTTP/1.1'

            def do_GET(self):
                test.requests.append(self.path)
                body = test.assets.get(self.path)
                if body is None:
                    self.send_error(404)
                    return
                self.send_response(200)
                length = len(body)
                if self.path == test.short_path:
                    length += 1
                self.send_header('Content-Length', str(length))
                if self.path == test.short_path:
                    self.send_header('Connection', 'close')
                    self.close_connection = True
                self.end_headers()
                self.wfile.write(body)

            def log_message(self, format, *args):
                pass

        self.server = ThreadingHTTPServer(('127.0.0.1', 0), Handler)
        self.addCleanup(self.server.server_close)
        self.addCleanup(self.server.shutdown)
        threading.Thread(target=self.server.serve_forever, daemon=True).start()
        self.base_url = f'http://127.0.0.1:{self.server.server_port}'

    def env(self):
        env = os.environ.copy()
        env.update({
            'HOME': str(self.home),
            'TMPDIR': str(self.tmpdir),
            'NO_PROXY': 'localhost,127.0.0.1',
            'no_proxy': 'localhost,127.0.0.1',
            'MOUSA_INSTALL_BASE_URL': self.base_url,
        })
        return env

    def invoke(self, env=None):
        return subprocess.run(
            ['sh', str(ROOT / 'install.sh'), TAG],
            env=self.env() if env is None else env,
            capture_output=True,
            timeout=10,
        )

    def pipeline(self):
        return subprocess.run(
            ['sh', '-c', 'curl -fsSL "$1/install.sh" | sh -s "$2"', 'pipeline', self.base_url, TAG],
            env=self.env(),
            capture_output=True,
            timeout=10,
        )

    def seed_old_install(self):
        self.destination.parent.mkdir(parents=True, exist_ok=True)
        self.destination.write_bytes(OLD)
        return self.destination

    def set_matching_artifact(self, body):
        self.assets['/' + BINARY] = body
        digest = hashlib.sha256(body).hexdigest()
        self.assets['/SHA256SUMS'] = (digest + '  ' + BINARY + '\n').encode()

    def test_truncated_script_does_not_replace_existing_install(self):
        destination = self.seed_old_install()
        script = (ROOT / 'install.sh').read_bytes()
        self.assets['/install.sh'] = b''.join(script.splitlines(keepends=True)[:-1])
        self.short_path = '/install.sh'
        result = self.pipeline()
        self.assertIn(b'curl: (18)', result.stderr)
        self.assertEqual(destination.read_bytes(), OLD)

    def test_existing_destination_directory_is_not_modified(self):
        destination = self.destination
        destination.mkdir(parents=True)
        self.assertNotEqual(self.invoke().returncode, 0)
        self.assertEqual(list(destination.iterdir()), [])

    def test_failed_version_check_preserves_previous_install(self):
        self.set_matching_artifact(BAD_VERSION)
        destination = self.seed_old_install()
        self.assertNotEqual(self.invoke().returncode, 0)
        self.assertEqual(destination.read_bytes(), OLD)

    def test_failed_rename_is_not_reported_as_install(self):
        destination = self.seed_old_install()
        fakebin = self.work / 'fakebin'
        fakebin.mkdir()
        move = fakebin / 'mv'
        move.write_text('#!/bin/sh\necho simulated-rename-failure >&2\nexit 9\n')
        move.chmod(0o755)
        env = self.env()
        env['PATH'] = f'{fakebin}:{env["PATH"]}'
        result = self.invoke(env=env)
        self.assertIn(b'simulated-rename-failure', result.stderr)
        self.assertEqual(destination.read_bytes(), OLD)
        self.assertNotEqual(result.returncode, 0, (result.stdout, result.stderr))
        self.assertNotIn(b'installed:', result.stdout)
        self.assertEqual(list(destination.parent.iterdir()), [destination])

    def test_verified_binary_installs(self):
        result = self.invoke()
        self.assertEqual(result.returncode, 0, result.stderr.decode(errors='replace'))
        lines = result.stdout.decode().splitlines()
        self.assertIn(f'installed: {self.destination}', lines)
        self.assertIn('verified version', lines)
        self.assertEqual(self.destination.read_bytes(), GOOD)
        self.assertTrue(os.access(self.destination, os.X_OK))
        self.assertEqual(self.requests, ['/' + BINARY, '/SHA256SUMS'])
        self.assertEqual(list(self.tmpdir.iterdir()), [])

    def test_truncated_binary_preserves_previous_install(self):
        destination = self.seed_old_install()
        self.short_path = '/' + BINARY
        result = self.invoke()
        self.assertNotEqual(result.returncode, 0)
        self.assertIn('could not download ' + BINARY, result.stderr.decode(errors='replace'))
        self.assertEqual(destination.read_bytes(), OLD)

    def test_tampered_binary_preserves_previous_install(self):
        destination = self.seed_old_install()
        self.assets['/' + BINARY] = b'#!/bin/sh\nprintf "tampered\\n"\n'
        result = self.invoke()
        self.assertNotEqual(result.returncode, 0)
        self.assertIn('checksum verification failed', result.stderr.decode(errors='replace'))
        self.assertEqual(destination.read_bytes(), OLD)

    def test_unsupported_platform_never_downloads(self):
        fakebin = self.work / 'fakebin'
        fakebin.mkdir()
        uname = fakebin / 'uname'
        uname.write_text('#!/bin/sh\ncase "$1" in\n  -s) printf "UnsupportedOS\\n" ;;\n  -m) printf "unsupported-arch\\n" ;;\n  *) exit 1 ;;\nesac\n')
        uname.chmod(0o755)
        env = self.env()
        env['PATH'] = str(fakebin) + os.pathsep + env.get('PATH', '')
        result = self.invoke(env=env)
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual(self.requests, [])


class ReleaseWorkflowContractTest(unittest.TestCase):
    def test_release_job_is_restricted_to_upstream(self):
        workflow = (ROOT / '.github/workflows/release.yml').read_text()
        self.assertRegex(workflow, r"(?m)^    if:\s*(?:\$\{\{\s*)?(?:github\.repository\s*==\s*'graydeon/mousa'|github\.event\.repository\.fork\s*==\s*false|!\s*github\.event\.repository\.fork)\s*(?:\}\})?\s*$")

    def test_release_creation_requires_existing_remote_tag(self):
        workflow = (ROOT / '.github/workflows/release.yml').read_text()
        release = workflow.split('gh release create', 1)[1]
        self.assertRegex(release, r'(?<!\S)--verify-tag(?=\s|$)',
                         'gh release create can recreate a missing tag at the default branch')


if __name__ == '__main__':
    if len(sys.argv) < 2:
        raise SystemExit('usage: test_review_contract.py TARGET_TREE [unittest args]')
    ROOT = Path(sys.argv.pop(1)).resolve()
    unittest.main()
