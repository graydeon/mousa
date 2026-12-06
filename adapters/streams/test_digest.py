#!/usr/bin/env python3
import gzip
import shutil
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

DIGEST = Path(__file__).resolve().parent / "digest.py"


def normal(day, n=100):
    return "".join(f"{day}T10:{i % 60:02d}:00Z web[{100 + i}]: GET /api/item/{i * 7919} id=ab{i:06x}cd 200 in {i}.5 ms\n"
                   for i in range(n))


class TestDigest(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name)
        self.web = self.root / "web"
        self.web.mkdir()
        for d in range(1, 8):
            day = f"2026-01-0{d}"
            text = normal(day)
            if d == 1:  # older days may be gzipped
                self.web.joinpath(f"{day}.log.gz").write_bytes(gzip.compress(text.encode()))
            else:
                self.web.joinpath(f"{day}.log").write_text(text)
        (self.root / "empty").mkdir()

    def digest(self, *extra):
        result = subprocess.run([sys.executable, str(DIGEST), "--root", str(self.root), "--day", "2026-01-08",
                                 "--ignore", str(self.root / "no-ignore-file"), *extra],
                                capture_output=True, text=True, check=True)
        return result.stdout

    def test_normal_day_prints_nothing_alarming(self):
        self.web.joinpath("2026-01-08.log").write_text(normal("2026-01-08"))
        out = self.digest()
        self.assertNotIn("web", out)
        self.assertIn("2 streams with nothing to show", out)
        self.assertNotIn("no earlier days", out)

    def test_new_error_is_listed_first_with_its_line(self):
        text = normal("2026-01-08")
        text += "2026-01-08T11:00:00Z app[7]: worker started on queue mail\n" * 20
        text += "2026-01-08T11:00:01Z disk[42]: error writing block 123456 on sda [x3]\n"
        self.web.joinpath("2026-01-08.log").write_text(text)
        lines = self.digest().splitlines()
        start = lines.index("web")
        self.assertRegex(lines[start + 1], r"^ !new x3 .*web/2026-01-08\.log:121  .*error writing block")
        self.assertRegex(lines[start + 2], r"^  new x20 .*web/2026-01-08\.log:101  .*worker started")
        self.assertNotIn("volume", "\n".join(lines))

    def test_volume_spike_is_flagged(self):
        self.web.joinpath("2026-01-08.log").write_text(normal("2026-01-08", 1000))
        out = self.digest()
        self.assertIn("web\n  volume 1000 lines, expected about 100 (10.0x)", out)
        self.assertNotIn("new x", out)

    def test_stream_without_history_shows_only_error_lines_and_one_note(self):
        fresh = self.root / "fresh"
        fresh.mkdir()
        fresh.joinpath("2026-01-08.log").write_text(
            normal("2026-01-08") + "2026-01-08T12:00:00Z db[9]: connect to replica: Connection timed out [x7]\n")
        self.web.joinpath("2026-01-08.log").write_text(normal("2026-01-08"))
        out = self.digest()
        self.assertEqual(out.count("no earlier days"), 1)
        self.assertIn("fresh\n !x7 fresh/2026-01-08.log:101  ", out)
        self.assertNotIn("GET /api/item", out)
        self.assertIn("2 streams with nothing to show", out)

    def test_ignore_file_drops_harmless_lines_only(self):
        self.web.joinpath("2026-01-08.log").write_text(
            normal("2026-01-08") + "perl: warning: Setting locale failed. [x203]\n"
            "2026-01-08T11:00:01Z disk[42]: error writing block 123456 on sda\n")
        ignore = self.root / "ignore"
        ignore.write_text("# harmless\nSetting locale failed\n")
        out = self.digest("--ignore", str(ignore))
        self.assertNotIn("locale", out)
        self.assertIn("error writing block", out)
        self.assertIn("locale", self.digest())

    def test_ignore_expressions_have_independent_flags_and_groups(self):
        self.web.joinpath("2026-01-08.log").write_text(
            normal("2026-01-08") + "CACHE MISS\nrepeat repeat\nnew disk error\n")
        ignore = self.root / "ignore"
        ignore.write_text("(?i)cache miss\n(repeat) \\1\n")

        out = self.digest("--ignore", str(ignore))

        self.assertNotIn("CACHE MISS", out)
        self.assertNotIn("repeat repeat", out)
        self.assertIn("new disk error", out)

    def test_new_errors_lead_the_digest_across_streams(self):
        old_error = "2026-01-0{d}T09:00:00Z disk[42]: error reading block 77 on sdb\n"
        for d in range(2, 8):
            path = self.web / f"2026-01-0{d}.log"
            path.write_text(path.read_text() + old_error.format(d=d))
        api = self.root / "api"
        api.mkdir()
        for d in range(1, 8):
            api.joinpath(f"2026-01-0{d}.log").write_text(normal(f"2026-01-0{d}"))
        self.web.joinpath("2026-01-08.log").write_text(
            normal("2026-01-08") + old_error.format(d=8)
            + "2026-01-08T11:00:01Z app[7]: queue mail failed: connection refused [x4]\n")
        api.joinpath("2026-01-08.log").write_text(
            normal("2026-01-08") + "2026-01-08T11:30:00Z api[9]: panic: nil map in handler 55\n")
        lines = self.digest().splitlines()
        top = lines.index("new error kinds, not in the 7 days before:")
        self.assertEqual(top, 1)
        self.assertRegex(lines[top + 1], r"^ x4 web/2026-01-08\.log:102  .*connection refused")
        self.assertRegex(lines[top + 2], r"^ x1 api/2026-01-08\.log:101  .*panic: nil map")
        self.assertNotIn("error reading block", "\n".join(lines[top:top + 4]))
        self.assertTrue(lines[top + 3] == "" or not lines[top + 3].startswith(" x"))

    def test_json_lines_fold_by_level_logger_and_message(self):
        line = ('{{"level":"error","ts":17939902{i}.36,"logger":"http.log.error","msg":"dial tcp 10.0.0.{i}:8800: '
                'connect: no route to host","request":{{"remote_port":"4{i}366","uri":"/item/{w}"}}}}\n')
        self.web.joinpath("2026-01-08.log").write_text(normal("2026-01-08") + "".join(line.format(i=i, w=chr(97 + i % 26) * 3) for i in range(10, 40)))
        out = self.digest()
        self.assertIn("new x30 web/2026-01-08.log:101", out)
        self.assertNotIn("more new kinds", out)

    def test_own_digest_stream_and_skip_list_are_left_out(self):
        self.web.joinpath("2026-01-08.log").write_text(
            normal("2026-01-08") + "2026-01-08T11:00:01Z disk[42]: error writing block 123456 on sda\n")
        own = self.root / "digest"
        own.mkdir()
        own.joinpath("2026-01-08.log").write_text(
            " x1 web/2026-01-08.log:1  error writing block never seen\n")
        other = self.root / "other"
        other.mkdir()
        other.joinpath("2026-01-08.log").write_text("2026-01-08T11:00:01Z app: panic: skipped stream\n")

        out = self.digest()
        self.assertIn("error writing block 123456", out)
        self.assertNotIn("digest/", out)
        self.assertNotIn("never seen", out)
        self.assertIn("other/2026-01-08.log", out)
        self.assertIn("panic: skipped stream", out)
        self.assertIn("1 streams with nothing to show", out)
        self.assertIn("no earlier days for 1 streams", out)

        skipped = self.digest("--skip", "other")
        self.assertNotIn("other/", skipped)
        self.assertNotIn("panic", skipped)
        self.assertNotIn("digest/", skipped)
        self.assertNotIn("no earlier days", skipped)
        self.assertIn("error writing block 123456", skipped)
        self.assertIn("1 streams with nothing to show", skipped)

    def test_collector_stores_the_run_and_the_report_skips_itself(self):
        self.web.joinpath("2026-01-08.log").write_text(
            normal("2026-01-08") + "2026-01-08T11:00:01Z disk[42]: error writing block 123456 on sda\n")
        own = self.root / "digest"
        own.mkdir()
        own.joinpath("2026-01-08.log").write_text("marker own-stream-line should stay unread\n")
        held = Path(tempfile.mkdtemp())
        self.addCleanup(shutil.rmtree, held, True)
        store = held / "store"
        config = held / "streams"
        config.write_text(
            "digest 6h "
            f"'{sys.executable} {DIGEST} --root {self.root} --day 2026-01-08 --ignore {self.root / 'no-ignore-file'}'\n")
        result = subprocess.run(
            [sys.executable, str(DIGEST.parent / "collect.py"), "--config", str(config), "--root", str(store), "digest"],
            capture_output=True, text=True)
        self.assertEqual(0, result.returncode, result.stderr)
        logs = list((store / "digest").glob("*.log"))
        self.assertEqual(1, len(logs))
        text = logs[0].read_text()
        self.assertIn("error writing block 123456", text)
        self.assertNotIn("own-stream-line", text)
        self.assertNotIn("digest/", text)

    def test_json_lines_without_known_keys_keep_their_text(self):
        self.web.joinpath("2026-01-08.log").write_text(
            normal("2026-01-08") + '{"event":"login failed","user":"aa"}\n{"stream":"x","log":"disk error on sdz"}\n')
        out = self.digest()
        self.assertIn("login failed", out)
        self.assertIn("disk error on sdz", out)


if __name__ == "__main__":
    unittest.main()
