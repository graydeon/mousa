#!/usr/bin/env python3
import gzip
import json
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

    @unittest.skipUnless(shutil.which("jq"), "Loki helper needs jq")
    def test_loki_page_failure_discards_partial_window(self):
        page = self.dir / "page.json"
        page.write_text(json.dumps({"status": "success", "data": {"result": [{
            "values": [[str(50_000_000_000 + i), "first page"] for i in range(5000)],
        }]}}))
        curl = self.dir / "curl"
        curl.write_text(f'#!/bin/sh\ncase " $* " in\n'
                        f'  *" start=50000000000 "*) cat {page};;\n'
                        '  *) exit 22;;\nesac\n')
        curl.chmod(0o755)
        helper = COLLECT.parent / "bin/loki"
        self.write(f"loki 1s 'PATH={self.dir}:$PATH {helper} demo'\n")
        folder = self.root / "loki"
        folder.mkdir(parents=True)
        (folder / "cursor").write_text("50\n")

        result = self.collect("loki")

        self.assertEqual(result.returncode, 1, result.stderr)
        self.assertEqual((folder / "cursor").read_text(), "50\n")
        self.assertEqual(self.logs("loki"), "")
        self.assertEqual(list(folder.glob("*.raw.gz")), [])

    def test_docker_source_failures_hold_cursor_for_retry(self):
        docker = self.dir / "docker"
        docker.write_text('#!/bin/sh\ncase "$1" in\n'
                          '  ps) [ "$FAIL_DOCKER" != ps ] && printf "%s\\n" one two;;\n'
                          '  logs) [ "$FAIL_DOCKER:$7" != logs:two ] && printf "entry\\n";;\n'
                          'esac\n')
        docker.chmod(0o755)
        helper = COLLECT.parent / "bin/docker-logs"
        folder = self.root / "containers"
        folder.mkdir(parents=True)
        (folder / "cursor").write_text("50\n")
        for failure in ("ps", "logs"):
            with self.subTest(failure=failure):
                self.write(f"containers 1s 'PATH={self.dir}:$PATH FAIL_DOCKER={failure} {helper}'\n")
                result = self.collect("containers")
                self.assertEqual(result.returncode, 1, result.stderr)
                self.assertEqual((folder / "cursor").read_text(), "50\n")
                self.assertEqual(self.logs("containers"), "")
                self.assertEqual(list(folder.glob("*.raw.gz")), [])
        self.write(f"containers 1s 'PATH={self.dir}:$PATH {helper}'\n")
        self.assertEqual(self.collect("containers").returncode, 0)
        self.assertEqual(self.logs("containers"), "one entry\ntwo entry\n")

    def test_proxmox_guest_listing_failure_holds_cursor(self):
        ssh = self.dir / "ssh"
        ssh.write_text('#!/bin/sh\nshift 5\nexec sh -c "$1"\n')
        ssh.chmod(0o755)
        pct = self.dir / "pct"
        pct.write_text("#!/bin/sh\nexit 1\n")
        pct.chmod(0o755)
        helper = COLLECT.parent / "bin/pve-guests"
        self.write(f"guests 1s 'PATH={self.dir}:$PATH {helper} host'\n")
        folder = self.root / "guests"
        folder.mkdir(parents=True)
        (folder / "cursor").write_text("50\n")

        result = self.collect("guests")

        self.assertEqual(result.returncode, 1, result.stderr)
        self.assertEqual((folder / "cursor").read_text(), "50\n")
        self.assertEqual(self.logs("guests"), "")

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

    def test_empty_source_cursor_does_not_replace_saved_cursor(self):
        self.write('bad 1s \'printf "%s\\n" row "-- cursor: "\'\n')
        folder = self.root / "bad"
        folder.mkdir(parents=True)
        (folder / "cursor").write_text("50\n")
        (folder / "source-cursor").write_text("saved\n")

        result = self.collect("bad")

        self.assertEqual(result.returncode, 1, result.stderr)
        self.assertEqual((folder / "source-cursor").read_text(), "saved\n")
        self.assertEqual((folder / "cursor").read_text(), "50\n")
        self.assertEqual(self.logs("bad"), "")

    def test_until_requires_since(self):
        self.write("a 1s 'echo unexpected'\n")
        result = self.collect("a", "--until", "2026-01-01")
        self.assertEqual(result.returncode, 2, result.stderr)
        self.assertIn("--until requires --since", result.stderr)
        self.assertFalse(self.root.exists())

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

    def test_file_tail_same_inode_on_different_device_rereads_from_zero(self):
        path = self.dir / "tail.log"
        path.write_text("replacement\n")
        info = path.stat()
        helper = COLLECT.parent / "bin/file-tail"
        self.write(f"f 1s '{helper} - {path}'\n")
        folder = self.root / "f"
        folder.mkdir(parents=True)
        (folder / "cursor").write_text("1\n")
        (folder / "source-cursor").write_text(f"{info.st_dev + 1}:{info.st_ino}:4\n")

        result = self.collect("f")

        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.logs("f"), "replacement\n")
        self.assertEqual((folder / "source-cursor").read_text(),
                         f"{info.st_dev}:{info.st_ino}:{info.st_size}\n")

        with path.open("a") as out:
            out.write("appended\n")
        (folder / "cursor").write_text("1\n")
        self.assertEqual(self.collect("f").returncode, 0)
        self.assertEqual(self.logs("f"), "replacement\nappended\n")

    def test_file_tail_path_with_spaces_and_quote_local_and_remote(self):
        ssh = self.dir / "ssh"
        ssh.write_text('#!/bin/sh\nshift 5\nexec sh -c "$1"\n')
        ssh.chmod(0o755)
        path = self.dir / "worker's access.log"
        path.write_text("entry\n")
        helper = COLLECT.parent / "bin/file-tail"
        self.write(f'local 1s "{helper} - \\"{path}\\""\n'
                   f'remote 1s "PATH={self.dir}:$PATH {helper} host \\"{path}\\""\n')

        result = self.collect("local", "remote")

        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.logs("local"), "entry\n")
        self.assertEqual(self.logs("remote"), "entry\n")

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

    def test_truncated_window_cursor_fails_only_its_stream(self):
        for index, value in enumerate((b"", b"123")):
            with self.subTest(value=value):
                config = self.dir / f"streams{index}"
                root = self.dir / f"data{index}"
                config.write_text("bad 1s 'echo unexpected'\npeer 1s 'echo peer'\n")
                folder = root / "bad"
                folder.mkdir(parents=True)
                folder.joinpath("cursor").write_bytes(value)
                result = subprocess.run(
                    [sys.executable, str(COLLECT), "--config", str(config), "--root", str(root)],
                    capture_output=True, text=True)
                self.assertEqual(result.returncode, 1)
                self.assertEqual(folder.joinpath("cursor").read_bytes(), value)
                self.assertIn("invalid window cursor", result.stderr)
                self.assertNotIn("Traceback", result.stderr)
                self.assertEqual("".join(p.read_text() for p in (root / "peer").glob("*.log")), "peer\n")
                self.assertIn(" peer ok ", "".join(p.read_text() for p in root.glob("runs-????-??.log")))
                self.assertRegex((root / "CATALOG").read_text(), r"\nbad 1s invalid ")

    def test_truncated_source_cursor_fails_only_its_stream(self):
        self.write("bad 1s 'echo unexpected'\npeer 1s 'echo peer'\n")
        folder = self.root / "bad"
        folder.mkdir(parents=True)
        folder.joinpath("cursor").write_text("50\n")
        folder.joinpath("source-cursor").write_bytes(b"inode:4")
        result = self.collect()
        self.assertEqual(result.returncode, 1)
        self.assertEqual(folder.joinpath("cursor").read_text(), "50\n")
        self.assertEqual(folder.joinpath("source-cursor").read_bytes(), b"inode:4")
        self.assertEqual(list(folder.glob("*.log")), [])
        self.assertIn("invalid source cursor", result.stderr)
        self.assertNotIn("Traceback", result.stderr)
        self.assertEqual(self.logs("peer"), "peer\n")
        self.assertIn(" peer ok ", self.runs())

    def enospc_collect(self, target_fragments, modes, *names):
        script = f'''
import builtins, errno, sys
sys.path.insert(0, {str(COLLECT.parent)!r})
import collect
real_open = builtins.open
class PartialWrite:
    def __init__(self, path, mode):
        self.backing = real_open(path, mode)
    def __enter__(self):
        return self
    def __exit__(self, kind, error, traceback):
        self.backing.close()
    def write(self, data):
        self.backing.write(data[:4])
        self.backing.flush()
        raise OSError(errno.ENOSPC, "No space left on device")
def fake_open(path, mode="r", *args, **kwargs):
    name = str(path)
    if mode in {modes!r} and any(fragment in name for fragment in {target_fragments!r}):
        return PartialWrite(path, mode)
    return real_open(path, mode, *args, **kwargs)
builtins.open = fake_open
raise SystemExit(collect.main(["--config", sys.argv[1], "--root", sys.argv[2], *sys.argv[3:]]))
'''
        return subprocess.run(
            [sys.executable, "-c", script, str(self.config), str(self.root), *names],
            capture_output=True, text=True)

    def test_append_enospc_rolls_back_prior_outputs_and_peer_runs(self):
        self.write("full 1s 'echo new capture'\npeer 1s 'echo peer'\n")
        folder = self.root / "full"
        folder.mkdir(parents=True)
        folder.joinpath("cursor").write_text("50\n")
        day = time.strftime("%Y-%m-%d", time.gmtime())
        raw_path = folder / f"{day}.raw.gz"
        text_path = folder / f"{day}.log"
        old_raw = gzip.compress(b"old raw\n")
        raw_path.write_bytes(old_raw)
        text_path.write_text("old text\n")
        result = self.enospc_collect([str(text_path)], {"a"})
        self.assertEqual(result.returncode, 1)
        self.assertIn("No space left on device", result.stderr)
        self.assertNotIn("Traceback", result.stderr)
        self.assertEqual(raw_path.read_bytes(), old_raw)
        self.assertEqual(text_path.read_bytes(), b"old text\n")
        self.assertEqual(folder.joinpath("cursor").read_text(), "50\n")
        self.assertFalse(folder.joinpath("source-cursor").exists())
        self.assertEqual(self.logs("peer"), "peer\n")
        self.assertIn(" peer ok ", self.runs())

    def test_asked_enospc_preserves_prior_outputs(self):
        self.write("a ask 'echo replacement'\n")
        stem = self.root / "a/20260101T000000Z-20260101T010100Z"
        stem.parent.mkdir(parents=True)
        old_raw = gzip.compress(b"old raw\n")
        stem.with_suffix(".raw.gz").write_bytes(old_raw)
        stem.with_suffix(".log").write_text("old text\n")
        result = self.enospc_collect([stem.with_suffix(".log").name], {"w"}, "a", "--since", "1767225600", "--until", "1767229260")
        self.assertEqual(result.returncode, 1)
        self.assertNotIn("Traceback", result.stderr)
        self.assertEqual(stem.with_suffix(".raw.gz").read_bytes(), old_raw)
        self.assertEqual(stem.with_suffix(".log").read_bytes(), b"old text\n")

    def test_epoch_zero_until_is_valid(self):
        self.write("a ask 'echo epoch'\n")
        result = self.collect("a", "--since", "1969-12-31T23:59:59Z", "--until", "0")
        self.assertEqual(result.returncode, 0)
        matches = list((self.root / "a").glob("*-19700101T000000Z.log"))
        self.assertEqual(1, len(matches))
        self.assertEqual(matches[0].name, "19691231T235959Z-19700101T000000Z.log")

    def test_file_tail_preserves_partial_line_and_blank_lines(self):
        path = self.dir / "tail-binary.log"
        first = b"\xff\x00no newline"
        path.write_bytes(first)
        helper = COLLECT.parent / "bin/file-tail"
        self.write(f"f 1s '{helper} - {path}'\n")
        self.assertEqual(self.collect("f").returncode, 0)
        with path.open("ab") as out:
            out.write(b"\n\n\n")
        self.root.joinpath("f/cursor").write_text("1\n")
        self.root.joinpath("f/source-cursor").write_text(f"{path.stat().st_ino}:{len(first)}\n")
        self.assertEqual(self.collect("f").returncode, 0)
        raw = gzip.decompress(b"".join(p.read_bytes() for p in sorted((self.root / "f").glob("*.raw.gz"))))
        self.assertEqual(raw, first + b"\n\n\n")
        text = self.logs("f")
        self.assertNotIn("\x00", text)
        self.assertEqual(2, text.count("\ufffd"))

    def test_bad_config_is_refused(self):
        for line in ("x 5m\n", "X 5m 'echo'\n", "x 0m 'echo'\n", "x 5 'echo'\n", "x 1m a\nx 1m b\n"):
            self.write(line)
            self.assertEqual(self.collect().returncode, 2, line)


if __name__ == "__main__":
    unittest.main()
