#!/usr/bin/env python3
import gzip
import subprocess
import sys
import tempfile
import time
import unittest
from pathlib import Path

COLLECT = Path(__file__).resolve().parent / "collect.py"


class TestCollect(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.dir = Path(temporary.name)
        self.config = self.dir / "streams"
        self.root = self.dir / "data"

    def collect(self, *args):
        return subprocess.run(
            [sys.executable, str(COLLECT), "--config", str(self.config), "--root", str(self.root), *args],
            capture_output=True, text=True)

    def runs(self):
        return "".join(p.read_text() for p in self.root.glob("runs-????-??.log"))

    def write(self, text):
        self.config.write_text(text)

    def logs(self, name):
        return "".join(p.read_text() for p in sorted((self.root / name).glob("*.log")))

    def test_window_advances_without_gaps_or_repeats(self):
        self.write("w 1s 'echo $SINCE $UNTIL'\n")
        self.assertEqual(self.collect("w").returncode, 0)
        self.root.joinpath("w/cursor").write_text("100\n")  # pretend the last run ended at 100
        self.assertEqual(self.collect().returncode, 0)
        lines = self.logs("w").split("\n")
        since, until = map(int, lines[1].split())
        self.assertEqual(since, 100)
        self.assertEqual(int(self.root.joinpath("w/cursor").read_text()), until)
        self.assertIn(" w ok ", self.runs())

    def test_failure_writes_nothing_and_retries_same_window(self):
        flag = self.dir / "fail"
        flag.touch()
        self.write(f"f 1s 'echo partial $SINCE; test ! -e {flag}'\n")
        self.collect("f")  # first run has no cursor: seeds one only on success
        self.assertFalse(self.root.joinpath("f/cursor").exists())
        self.assertEqual(self.logs("f"), "")
        self.assertIn(" f fail ", self.runs())
        self.root.joinpath("f/cursor").write_text("50\n")
        self.assertEqual(self.collect().returncode, 1)
        self.assertEqual(self.root.joinpath("f/cursor").read_text(), "50\n")
        flag.unlink()
        self.assertEqual(self.collect().returncode, 0)
        self.assertEqual(self.logs("f"), "partial 50\n")

    def test_source_cursor_is_saved_and_passed_back(self):
        self.write("j 1s 'echo \"after=$CURSOR\"; echo \"-- cursor: s=1;i=$((${#CURSOR} + 1))\"'\n")
        self.collect("j")
        time.sleep(1.1)  # windows are whole seconds
        self.collect("j")
        self.assertEqual(self.logs("j"), "after=\nafter=s=1;i=1\n")
        self.assertEqual(self.root.joinpath("j/source-cursor").read_text(), "s=1;i=8\n")
        raw = gzip.decompress(next(self.root.glob("j/*.raw.gz")).read_bytes())
        self.assertNotIn(b"-- cursor:", raw)

    def test_blank_lines_before_cursor_line_are_dropped(self):
        self.write("b 1s 'printf \"x\\n\\n-- cursor: 1:2\\n\"'\nc 1s 'printf \"\\n-- cursor: 1:2\\n\"'\n")
        self.assertEqual(self.collect("b", "c").returncode, 0)
        self.assertEqual(self.logs("b"), "x\n")
        self.assertEqual(self.logs("c"), "")
        self.assertEqual(self.root.joinpath("c/source-cursor").read_text(), "1:2\n")

    def test_raw_kept_text_filtered_and_scrubbed(self):
        self.write("t 1s 'printf \"a token=hunter2hunter2\\nb\\n\"' 'tr a-z A-Z'\n")
        self.assertEqual(self.collect("t").returncode, 0)
        raw = gzip.decompress(next(self.root.glob("t/*.raw.gz")).read_bytes())
        self.assertEqual(raw, b"a token=hunter2hunter2\nb\n")
        text = self.logs("t")
        self.assertNotIn("HUNTER2", text)
        self.assertIn("REDACTED", text)
        self.assertTrue(text.endswith("B\n"))

    def test_ask_stream_runs_only_on_request_into_its_own_file(self):
        self.write("a ask 'echo $SINCE-$UNTIL'\n")
        self.assertEqual(self.collect().returncode, 0)
        self.assertFalse(self.root.joinpath("a/cursor").exists())
        self.assertEqual(self.collect("a", "--since", "2026-01-01", "--until", "1767229260").returncode, 0)
        self.assertEqual(self.collect("a", "--since", "2026-01-01", "--until", "1767229260").returncode, 0)
        file = self.root / "a/20260101T000000Z-20260101T010100Z.log"
        self.assertEqual(file.read_text(), "1767225600-1767229260\n")
        self.assertFalse(self.root.joinpath("a/cursor").exists())
        self.assertIn("a ask - 1 ", self.root.joinpath("CATALOG").read_text())

    def test_not_due_stream_is_skipped(self):
        self.write("s 1h 'echo x'\n")
        self.collect()
        self.collect()
        self.assertEqual(self.logs("s"), "x\n")

    def test_timer_a_little_early_still_runs(self):
        self.write("e 5m 'echo ran'\n")
        self.root.joinpath("e").mkdir(parents=True)
        self.root.joinpath("e/cursor").write_text(f"{int(time.time()) - 250}\n")
        self.collect()
        self.assertEqual(self.logs("e"), "ran\n")

    def test_timeout_kills_the_whole_command(self):
        marker = self.dir / "marker"
        self.write(f"k 1s 'sh -c \"sleep 2; touch {marker}\"; echo done'\n")
        result = self.collect("k", "--timeout", "1")
        self.assertEqual(result.returncode, 1)
        self.assertIn("timed out", result.stderr)
        time.sleep(1.5)
        self.assertFalse(marker.exists())
        self.assertEqual(self.logs("k"), "")

    def test_old_day_files_are_gzipped(self):
        self.write("o 1h 'true'\n")
        folder = self.root / "o"
        folder.mkdir(parents=True)
        folder.joinpath("2020-01-01.log").write_text("old\n")
        today = time.strftime("%Y-%m-%d", time.gmtime())
        folder.joinpath(f"{today}.log").write_text("new\n")
        self.assertEqual(self.collect().returncode, 0)
        self.assertFalse(folder.joinpath("2020-01-01.log").exists())
        self.assertEqual(gzip.decompress(folder.joinpath("2020-01-01.log.gz").read_bytes()), b"old\n")
        self.assertEqual(folder.joinpath(f"{today}.log").read_text(), "new\n")
        self.assertIn(" o ok ", self.runs())
        self.assertRegex(self.root.joinpath("CATALOG").read_text(), r"\no 3600s \S+ 2 ")

    def test_condense_folds_lines_that_differ_only_in_times_and_ids(self):
        lines = "".join(f"2026-12-06T09:0{i}:01.5Z GET /healthz id=5f0c{i:04x}aa-1234 took {i}.25 ms 200\n"
                        for i in range(5))
        lines += ("2026-12-06T09:09:00Z disk full on sda\n"
                  "2026-12-06T09:09:01Z GET /healthz id=5f0c0000aa-1234 took 1.5 ms 500\n")
        out = subprocess.run([str(COLLECT.parent / "bin/condense")], input=lines,
                             capture_output=True, text=True, check=True).stdout
        self.assertEqual(out, "2026-12-06T09:00:01.5Z GET /healthz id=5f0c0000aa-1234 took 0.25 ms 200 [x5]\n"
                              "2026-12-06T09:09:00Z disk full on sda\n"
                              "2026-12-06T09:09:01Z GET /healthz id=5f0c0000aa-1234 took 1.5 ms 500\n")

    def test_bad_config_is_refused(self):
        for line in ("x 5m\n", "X 5m 'echo'\n", "x 0m 'echo'\n", "x 5 'echo'\n", "x 1m a\nx 1m b\n"):
            self.write(line)
            self.assertEqual(self.collect().returncode, 2, line)


if __name__ == "__main__":
    unittest.main()
