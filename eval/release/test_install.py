#!/usr/bin/env python3
"""Check install.sh against dry-run artifacts on a local file server."""

import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import threading
from http.server import SimpleHTTPRequestHandler, ThreadingHTTPServer

ARTIFACTS = (
    "mousa-linux-amd64",
    "mousa-linux-arm64",
    "mousa-darwin-arm64",
    "SHA256SUMS",
)
LINUX_AMD64 = "mousa-linux-amd64"


def fail(message):
    print(f"install test: {message}", file=sys.stderr)
    return 1


def main(argv):
    if len(argv) not in (3, 4):
        print("usage: test_install.py INSTALLER ARTIFACT_DIR [RELEASE_VERSION]", file=sys.stderr)
        return 2
    installer = Path(argv[1]).resolve()
    source = Path(argv[2]).resolve()
    expected_release = argv[3] if len(argv) == 4 else ""
    missing = [name for name in ARTIFACTS if not (source / name).is_file()]
    if missing:
        return fail(f"artifact directory is missing {', '.join(missing)}")

    with tempfile.TemporaryDirectory() as temporary:
        temporary = Path(temporary)
        served = temporary / "served"
        served.mkdir()
        for name in ARTIFACTS:
            shutil.copy2(source / name, served / name)

        class Handler(SimpleHTTPRequestHandler):
            def __init__(self, *args, **kwargs):
                super().__init__(*args, directory=str(served), **kwargs)

            def do_GET(self):
                self.server.paths.append(self.path)
                super().do_GET()

            def log_message(self, format, *args):
                pass

        server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        server.paths = []
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()
        base_url = f"http://127.0.0.1:{server.server_port}"
        try:
            def invoke(home):
                env = os.environ.copy()
                env["HOME"] = str(home)
                env["MOUSA_INSTALL_BASE_URL"] = base_url
                env["NO_PROXY"] = "127.0.0.1,localhost"
                env["no_proxy"] = "127.0.0.1,localhost"
                return subprocess.run(
                    ["sh", str(installer), "v0.1.0-alpha.1"],
                    env=env,
                    stdout=subprocess.PIPE,
                    stderr=subprocess.PIPE,
                    text=True,
                    timeout=30,
                )

            good_home = temporary / "good-home"
            good_home.mkdir()
            good = invoke(good_home)
            if good.returncode != 0:
                return fail(f"good install exited {good.returncode}: {good.stderr}")
            installed = good_home / ".local" / "bin" / "mousa"
            prefix = f"installed: {installed}\n"
            if not good.stdout.startswith(prefix):
                return fail(f"good install output did not start with the installed path: {good.stdout!r}")
            try:
                report = json.loads(good.stdout[len(prefix):])
            except json.JSONDecodeError as error:
                return fail(f"installed binary did not print version JSON: {error}")
            commit = report.get("source_commit", "")
            if len(commit) != 40 or any(char not in "0123456789abcdef" for char in commit):
                return fail(f"installed binary reported invalid source_commit {commit!r}")
            if expected_release and report.get("release_version") != expected_release:
                return fail(f"installed binary reported release_version {report.get('release_version')!r}")

            binary = served / LINUX_AMD64
            mutated = bytearray(binary.read_bytes())
            mutated[0] ^= 1
            binary.write_bytes(mutated)
            bad_home = temporary / "bad-home"
            bad_home.mkdir()
            bad = invoke(bad_home)
            if bad.returncode == 0:
                return fail("tampered binary unexpectedly installed")
            if "checksum" not in bad.stderr.lower():
                return fail(f"tampered binary refusal did not mention checksum: {bad.stderr}")
            if (bad_home / ".local" / "bin" / "mousa").exists():
                return fail("tampered binary was installed before checksum verification")

            expected_paths = [f"/{LINUX_AMD64}", "/SHA256SUMS"] * 2
            if server.paths != expected_paths:
                return fail(f"unexpected installer requests: {server.paths}")
        finally:
            server.shutdown()
            server.server_close()
            thread.join(timeout=5)
    print("install.sh local server test: OK")
    return 0


if __name__ == "__main__":
    raise SystemExit(main(sys.argv))
