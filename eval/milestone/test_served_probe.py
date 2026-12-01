"""Served-probe tests. Run: python3 -m unittest discover -s eval/milestone"""
import contextlib
import io
import json
import tempfile
import threading
import unittest
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

import served_probe as sp


def body(i):
    return {"scope": "s", "text": "q%d" % i, "budget_bytes": 1000, "limit": 1}


def run_once(bodies, queriers, busy=()):
    seen = []

    class Handler(BaseHTTPRequestHandler):
        protocol_version = "HTTP/1.1"

        def do_POST(self):
            raw = self.rfile.read(int(self.headers["Content-Length"]))
            got = json.loads(raw)
            seen.append(got)
            if got["text"] in busy:
                status, payload = 503, {"error": {"code": "busy"}}
            else:
                status, payload = 200, {}
            raw = json.dumps(payload).encode()
            self.send_response(status)
            self.send_header("Content-Length", str(len(raw)))
            self.end_headers()
            self.wfile.write(raw)

        def log_message(self, *args):
            pass

    server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
    thread = threading.Thread(target=server.serve_forever)
    thread.start()
    try:
        with tempfile.TemporaryDirectory() as d:
            d = Path(d)
            (d / "tokens").write_text("\n".join("t%d" % i for i in range(queriers)) + "\n")
            (d / "workload").write_text("".join(json.dumps(x) + "\n" for x in bodies))
            out = d / "out.json"
            args = ["--url", "http://127.0.0.1:%d" % server.server_address[1],
                    "--tokens", str(d / "tokens"), "--workload", str(d / "workload"),
                    "--queriers", str(queriers), "--once", "--out", str(out)]
            with contextlib.redirect_stdout(io.StringIO()):
                sp.main(args)
            written = json.loads(out.read_text())
    finally:
        server.shutdown()
        server.server_close()
        thread.join()
    return written, seen


class Once(unittest.TestCase):
    """Fails if one pass does not cover the workload exactly once."""

    def test_three_workers_cover_ten_lines_once(self):
        written, seen = run_once([body(i) for i in range(10)], 3)
        self.assertEqual(sorted(int(x["text"][1:]) for x in seen), list(range(10)))
        self.assertEqual(written["all"]["queries"], 10)
        self.assertEqual(len(written["samples"]), 10)
        self.assertEqual(written["all"]["errors"], {})


class Errors(unittest.TestCase):
    """Fails if error replies are counted as successful latency samples."""

    def test_error_code_counted_and_not_ok(self):
        written, _ = run_once([body(i) for i in range(4)], 1, {"q1", "q3"})
        self.assertEqual(written["all"]["errors"], {"busy": 2})
        self.assertEqual(written["all"]["ok"], 2)

    def test_error_latency_excluded_from_ok_percentiles(self):
        samples = [{"at": 0, "ms": 10, "error": ""},
                   {"at": 0, "ms": 15, "error": "busy"},
                   {"at": 0, "ms": 20, "error": ""}]
        s = sp.summarize(samples, 0, 1)
        self.assertEqual(s["errors"], {"busy": 1})
        self.assertEqual(s["ok_p50_ms"], 20)
        self.assertEqual(s["ok_p99_ms"], 20)


class Percentiles(unittest.TestCase):
    def test_known_percentiles(self):
        samples = [{"at": 0, "ms": i, "error": ""} for i in range(1, 101)]
        s = sp.summarize(samples, 0, 1)
        self.assertEqual(s["p50_ms"], 51)
        self.assertEqual(s["p99_ms"], 100)


if __name__ == "__main__":
    unittest.main()
