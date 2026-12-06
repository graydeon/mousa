#!/usr/bin/env python3
import gzip
import shutil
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
        self.assertEqual(list((self.root / "c").glob("*.raw.gz")), [])
        self.assertEqual(list((self.root / "c").glob("*.log")), [])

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

    def test_bad_cursor_fails_only_its_stream(self):
        self.write('bad 1s \'printf "%b" "-- cursor: \\377\\n"\'\nnext 1s \'echo good\'\n')
        result = self.collect("bad", "next")
        self.assertEqual(result.returncode, 1)
        self.assertFalse(self.root.joinpath("bad/source-cursor").exists())
        self.assertEqual(self.logs("next"), "good\n")
        self.assertIn(" bad fail ", self.runs())
        self.assertIn(" next ok ", self.runs())
        self.assertNotIn("Traceback", result.stderr)

    def test_asked_empty_window_replaces_prior_files(self):
        source = self.dir / "source"
        source.write_text("first\n")
        self.write(f"a ask 'cat {source}'\n")
        args = ("a", "--since", "1767225600", "--until", "1767229260")
        self.assertEqual(self.collect(*args).returncode, 0)
        stem = self.root / "a/20260101T000000Z-20260101T010100Z"
        self.assertEqual(stem.with_suffix(".log").read_text(), "first\n")
        self.assertEqual(gzip.decompress(stem.with_suffix(".raw.gz").read_bytes()), b"first\n")
        source.write_bytes(b"")
        self.assertEqual(self.collect(*args).returncode, 0)
        self.assertEqual(stem.with_suffix(".log").read_text(), "")
        self.assertEqual(gzip.decompress(stem.with_suffix(".raw.gz").read_bytes()), b"")

    def test_file_tail_missing_file_does_not_advance_cursor(self):
        missing = self.dir / "missing.log"
        helper = COLLECT.parent / "bin/file-tail"
        self.write(f"f 1s '{helper} - {missing}'\n")
        result = self.collect("f")
        self.assertEqual(result.returncode, 1)
        self.assertFalse(self.root.joinpath("f/cursor").exists())
        self.assertFalse(self.root.joinpath("f/source-cursor").exists())
        missing.write_text("created\n")
        self.assertEqual(self.collect("f").returncode, 0)
        self.assertEqual(self.logs("f"), "created\n")

    def test_file_tail_mid_read_shrink_fails_without_publishing_cursor(self):
        path = self.dir / "shrinking.log"
        path.write_text("0123456789\n")
        real_dd = shutil.which("dd")
        self.assertIsNotNone(real_dd)
        fake_bin = self.dir / "fake-bin"
        fake_bin.mkdir()
        fake_dd = fake_bin / "dd"
        fake_dd.write_text(f"#!/bin/sh\ntruncate -s 2 {path}\nexec {real_dd} \"$@\"\n")
        fake_dd.chmod(0o755)
        helper = COLLECT.parent / "bin/file-tail"
        self.write(f"f 1s '{helper} - {path} env PATH={fake_bin}:/usr/bin:/bin'\n")
        result = self.collect("f")
        self.assertEqual(result.returncode, 1)
        self.assertFalse(self.root.joinpath("f/cursor").exists())
        self.assertFalse(self.root.joinpath("f/source-cursor").exists())
        self.assertEqual(list((self.root / "f").glob("*.raw.gz")), [])

    def test_file_tail_rotation_and_truncate_reread_from_zero(self):
        path = self.dir / "tail.log"
        helper = COLLECT.parent / "bin/file-tail"
        path.write_text("first\n")
        self.write(f"f 1s '{helper} - {path}'\n")
        self.assertEqual(self.collect("f").returncode, 0)
        replacement = self.dir / "replacement"
        replacement.write_text("rotated\n")
        replacement.replace(path)
        self.root.joinpath("f/cursor").write_text("1\n")
        self.assertEqual(self.collect("f").returncode, 0)
        path.write_text("short\n")
        self.root.joinpath("f/cursor").write_text("1\n")
        self.assertEqual(self.collect("f").returncode, 0)
        self.assertEqual(self.logs("f"), "first\nrotated\nshort\n")

    def test_file_tail_one_mib_line_keeps_raw_exact(self):
        path = self.dir / "large.log"
        line = b"x" * (1024 * 1024) + b"\n"
        path.write_bytes(line)
        helper = COLLECT.parent / "bin/file-tail"
        self.write(f"f 1s '{helper} - {path}'\n")
        self.assertEqual(self.collect("f").returncode, 0)
        raw = gzip.decompress(next(self.root.glob("f/*.raw.gz")).read_bytes())
        self.assertEqual(raw, line)

    def test_simultaneous_collectors_write_one_copy(self):
        self.write("once 1h 'echo written'\n")
        command = [sys.executable, str(COLLECT), "--config", str(self.config), "--root", str(self.root)]
        processes = [subprocess.Popen(command, stdout=subprocess.PIPE, stderr=subprocess.PIPE) for _ in range(2)]
        for process in processes:
            out, err = process.communicate(timeout=10)
            self.assertEqual(process.returncode, 0, err.decode())
            self.assertEqual(out, b"")
        self.assertEqual(self.logs("once"), "written\n")

    def test_future_clock_cursor_is_preserved_while_stream_pauses(self):
        self.write("clock 1h 'echo unexpected'\n")
        folder = self.root / "clock"
        folder.mkdir(parents=True)
        future = str(int(time.time()) + 3600)
        folder.joinpath("cursor").write_text(future + "\n")
        self.assertEqual(self.collect().returncode, 0)
        self.assertEqual(folder.joinpath("cursor").read_text(), future + "\n")
        self.assertEqual(self.logs("clock"), "")
        self.assertNotIn(" clock ", self.runs())

    def test_bad_config_is_refused(self):
        for line in ("x 5m\n", "X 5m 'echo'\n", "x 0m 'echo'\n", "x 5 'echo'\n", "x 1m a\nx 1m b\n"):
            self.write(line)
            self.assertEqual(self.collect().returncode, 2, line)


if __name__ == "__main__":
    unittest.main()
