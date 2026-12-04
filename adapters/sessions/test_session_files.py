#!/usr/bin/env python3
import contextlib
import io
import json
import os
import stat
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from unittest import mock

import session_files

HERE = Path(__file__).resolve().parent
ADAPTER = HERE / "claude_code.py"
WRITER = HERE / "session_files.py"
STAMP = "2026-11-02T10:00:00.000Z"


def user_line(uuid, timestamp, content, session="sess-1", **extra):
    row = {
        "type": "user",
        "uuid": uuid,
        "sessionId": session,
        "timestamp": timestamp,
        "message": {"role": "user", "content": content},
    }
    row.update(extra)
    return row


def assistant_line(uuid, timestamp, content, session="sess-1", **extra):
    row = {
        "type": "assistant",
        "uuid": uuid,
        "sessionId": session,
        "timestamp": timestamp,
        "message": {"role": "assistant", "model": "model-a", "content": content},
    }
    row.update(extra)
    return row


def write_jsonl(root, rel, rows):
    path = root / (rel + ".jsonl")
    path.parent.mkdir(parents=True, exist_ok=True)
    with path.open("w", encoding="utf-8") as out:
        for row in rows:
            if isinstance(row, str):
                out.write(row)
            else:
                out.write(json.dumps(row, ensure_ascii=False, separators=(",", ":")))
            out.write("\n")
    return path


def append_jsonl(path, rows):
    with path.open("a", encoding="utf-8") as out:
        for row in rows:
            out.write(json.dumps(row, ensure_ascii=False, separators=(",", ":")) + "\n")


def stamp(path):
    result = path.stat()
    return result.st_mtime_ns, result.st_ino


class TestSessionFiles(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        root = Path(temporary.name)
        self.source = root / "source"
        self.tree = root / "tree"

    def output(self, name="sess-1.md"):
        return self.tree / "claude-code" / "2026-11" / "example" / name

    def writer_args(self):
        return [str(self.tree), "--raw", f"claude-code={self.source}/{{id}}.jsonl"]

    def tree_files(self):
        return sorted(path for path in self.tree.rglob("*") if path.is_file())

    def _run_pipeline(self, *writer_options, check=True):
        with tempfile.TemporaryFile() as reader_log, subprocess.Popen(
            [sys.executable, str(ADAPTER), str(self.source)],
            stdout=subprocess.PIPE,
            stderr=reader_log,
        ) as reader:
            result = subprocess.run(
                [sys.executable, str(WRITER), *self.writer_args(), *writer_options],
                stdin=reader.stdout,
                capture_output=True,
                umask=0o022,
            )
            reader.stdout.close()
            reader_status = reader.wait()
            reader_log.seek(0)
            self.assertEqual(reader_status, 0, reader_log.read().decode())
            if check:
                self.assertEqual(result.returncode, 0, result.stderr.decode())
            return result

    def _records(self):
        return subprocess.run(
            [sys.executable, str(ADAPTER), str(self.source)],
            capture_output=True,
            check=True,
        ).stdout

    def _run_in_process(self):
        previous = os.umask(0o077)
        try:
            with io.TextIOWrapper(io.BytesIO(self._records()), encoding="utf-8") as stdin, mock.patch(
                "sys.stdin", stdin
            ), contextlib.redirect_stderr(io.StringIO()):
                session_files.main(self.writer_args())
        finally:
            os.umask(previous)

    def test_unchanged_rerun_preserves_every_file(self):
        write_jsonl(
            self.source,
            "example/sess-1",
            [
                user_line("turn-one", STAMP, "The first lantern hangs beside the door."),
                assistant_line("turn-two", STAMP, "Its light reaches the small harbor."),
            ],
        )
        write_jsonl(
            self.source,
            "example/sess-2",
            [
                user_line("turn-three", STAMP, "A second lantern hangs near the pier."),
                assistant_line("turn-four", STAMP, "It marks the way across the water."),
            ],
        )

        self._run_pipeline()
        files = self.tree_files()
        self.assertEqual([self.output("sess-1.md"), self.output("sess-2.md")], files)
        for path in files:
            os.utime(path, ns=(1_000_000_000, 1_000_000_000))
        before = {path: stamp(path) for path in files}

        self._run_pipeline()
        self.assertEqual(before, {path: stamp(path) for path in self.tree_files()})

    def test_grown_session_changes_only_its_own_file(self):
        grown_raw = write_jsonl(
            self.source,
            "example/sess-1",
            [
                user_line("turn-one", STAMP, "The first lantern hangs beside the door."),
                assistant_line("turn-two", STAMP, "Its light reaches the small harbor."),
            ],
        )
        write_jsonl(
            self.source,
            "example/sess-2",
            [
                user_line("turn-three", STAMP, "A second lantern hangs near the pier."),
                assistant_line("turn-four", STAMP, "It marks the way across the water."),
            ],
        )

        self._run_pipeline()
        self.assertEqual([self.output("sess-1.md"), self.output("sess-2.md")], self.tree_files())
        other = self.output("sess-2.md")
        os.utime(other, ns=(1_000_000_000, 1_000_000_000))
        other_before = stamp(other)
        append_jsonl(grown_raw, [assistant_line("turn-added", STAMP, "A second lantern arrived.")])

        self._run_pipeline()
        self.assertEqual([self.output("sess-1.md"), self.output("sess-2.md")], self.tree_files())
        self.assertEqual(stamp(other), other_before)
        self.assertIn(b"A second lantern arrived.", self.output().read_bytes())

    def test_growth_preserves_completed_parts_and_names(self):
        first = "A first lantern. " + "z" * 70
        second = "A second lantern. " + "y" * 68
        third = "A third lantern. " + "x" * 69
        raw = write_jsonl(
            self.source,
            "example/sess-1",
            [
                user_line("turn-one", STAMP, first),
                assistant_line("turn-two", STAMP, second),
            ],
        )

        with mock.patch.object(session_files, "PART_BYTES", 160):
            self._run_in_process()
            initial = [self.output("sess-1-p01.md"), self.output()]
            self.assertEqual(initial, self.tree_files())
            for path in initial:
                os.utime(path, ns=(1_000_000_000, 1_000_000_000))
            before = {path: (path.read_bytes(), stamp(path)[0]) for path in initial}

            append_jsonl(raw, [assistant_line("turn-three", STAMP, third)])
            self._run_in_process()

        final = [self.output("sess-1-p01.md"), self.output("sess-1-p02.md"), self.output()]
        self.assertEqual(final, self.tree_files())
        for path, (old_bytes, old_mtime) in before.items():
            self.assertEqual(old_bytes, path.read_bytes())
            self.assertEqual(old_mtime, stamp(path)[0])
        self.assertIn(third.encode(), self.output("sess-1-p02.md").read_bytes())

    def test_removed_source_leaves_its_file_untouched(self):
        raw = write_jsonl(
            self.source,
            "example/sess-1",
            [user_line("turn-one", STAMP, "The lantern inventory is complete.")],
        )
        self._run_pipeline()
        path = self.output()
        os.utime(path, ns=(1_000_000_000, 1_000_000_000))
        before = (path.read_bytes(), stamp(path)[0])

        raw.unlink()
        self._run_pipeline()

        self.assertTrue(path.is_file())
        self.assertEqual(before, (path.read_bytes(), stamp(path)[0]))

    def test_truncated_source_keeps_old_file_and_other_sessions_update(self):
        first = user_line("turn-one", STAMP, "The first lantern is ready.")
        truncated = write_jsonl(
            self.source,
            "example/sess-1",
            [first, assistant_line("turn-two", STAMP, "The second lantern is ready.")],
        )
        growing = write_jsonl(
            self.source,
            "example/sess-2",
            [user_line("turn-three", STAMP, "The pier is open.", session="sess-2")],
        )
        self._run_pipeline()
        path = self.output()
        os.utime(path, ns=(1_000_000_000, 1_000_000_000))
        before = (path.read_bytes(), stamp(path)[0])
        truncated.write_bytes(truncated.read_bytes().splitlines(keepends=True)[0])
        append_jsonl(growing, [assistant_line("turn-four", STAMP, "A new ferry arrived.", session="sess-2")])

        result = self._run_pipeline(check=False)

        self.assertNotEqual(0, result.returncode, result.stderr.decode())
        self.assertEqual(before, (path.read_bytes(), stamp(path)[0]))
        self.assertIn(b"A new ferry arrived.", self.output("sess-2.md").read_bytes())
        stderr = result.stderr.decode()
        tree_path = str(path.relative_to(self.tree))
        self.assertTrue(
            any(
                "kept" in line and tree_path in line and "tree has 2 turns, stream has 1" in line
                for line in stderr.splitlines()
            ),
            stderr,
        )

    def test_allow_fewer_rewrites_truncated_source(self):
        truncated = write_jsonl(
            self.source,
            "example/sess-1",
            [
                user_line("turn-one", STAMP, "The first lantern is ready."),
                assistant_line("turn-two", STAMP, "The second lantern is ready."),
            ],
        )
        self._run_pipeline()
        path = self.output()
        self.assertIn(b"The second lantern is ready.", path.read_bytes())
        truncated.write_bytes(truncated.read_bytes().splitlines(keepends=True)[0])

        self._run_pipeline("--allow-fewer")

        data = path.read_bytes()
        self.assertIn(b"The first lantern is ready.", data)
        self.assertNotIn(b"The second lantern is ready.", data)

    def test_stricter_scrub_rewrites_text_with_same_turn_id(self):
        original = "The note contains a lantern detail."
        redacted = "The note contains a [REDACTED] detail."
        write_jsonl(self.source, "example/sess-1", [user_line("turn-one", STAMP, original)])
        records = self._records()
        argv = [sys.executable, str(WRITER), *self.writer_args()]
        result = subprocess.run(argv, input=records, capture_output=True)
        self.assertEqual(0, result.returncode, result.stderr.decode())
        path = self.output()
        self.assertIn(original.encode(), path.read_bytes())

        record = json.loads(records)
        record["text"] = redacted
        result = subprocess.run(argv, input=(json.dumps(record) + "\n").encode(), capture_output=True)

        self.assertEqual(0, result.returncode, result.stderr.decode())
        data = path.read_bytes()
        self.assertIn(redacted.encode(), data)
        self.assertNotIn(original.encode(), data)

    def test_missing_last_turn_keeps_all_parts_untouched(self):
        turns = [user_line(f"turn-{i}", STAMP, f"Lantern {i}: " + "z" * 75) for i in range(1, 5)]
        write_jsonl(self.source, "example/sess-1", turns)
        with mock.patch.object(session_files, "PART_BYTES", 160):
            self._run_in_process()
            parts = [self.output(), *(self.output(f"sess-1-p{i:02d}.md") for i in range(1, 4))]
            self.assertEqual(sorted(parts), self.tree_files())
            for path in parts:
                os.utime(path, ns=(1_000_000_000, 1_000_000_000))
            before = {path: (path.read_bytes(), stamp(path)[0]) for path in parts}
            turns[0]["message"]["content"] = "Corrected lantern: " + "z" * 75
            write_jsonl(self.source, "example/sess-1", turns[:-1])
            with self.assertRaises(SystemExit) as stopped:
                self._run_in_process()
        self.assertNotIn(stopped.exception.code, (None, 0))
        self.assertEqual(before, {path: (path.read_bytes(), stamp(path)[0]) for path in self.tree_files()})

    def test_shorter_text_with_every_turn_removes_extra_parts(self):
        turns = [user_line(f"turn-{i}", STAMP, f"Lantern {i}: " + "z" * 75) for i in range(1, 4)]
        write_jsonl(self.source, "example/sess-1", turns)
        with mock.patch.object(session_files, "PART_BYTES", 160):
            self._run_in_process()
            self.assertEqual(3, len(self.tree_files()))
            for turn in turns:
                turn["message"]["content"] = turn["message"]["content"][:12]
            write_jsonl(self.source, "example/sess-1", turns)
            self._run_in_process()
        self.assertEqual([self.output()], self.tree_files())
        data = self.output().read_bytes()
        for i in range(1, 4):
            self.assertIn(f"turn-{i}".encode(), data)
        self.assertNotIn(b"zzzz", data)

    def test_heading_shaped_text_line_does_not_block_growth(self):
        quoted = "## 2026-11-27T11:31Z model-b quoted-id"
        raw = write_jsonl(
            self.source,
            "example/sess-1",
            [user_line("turn-one", STAMP, "A heading looks like this:\n" + quoted + "\nend of quote")],
        )
        self._run_pipeline()
        append_jsonl(raw, [assistant_line("turn-two", STAMP, "The quote is noted.")])

        result = self._run_pipeline(check=False)

        self.assertEqual(0, result.returncode, result.stderr.decode())
        data = self.output().read_bytes()
        self.assertIn(b"The quote is noted.", data)
        self.assertIn(quoted.encode(), data)
        self.assertEqual([b"turn-one", b"turn-two"], session_files.HEADING.findall(data))

    def test_synthetic_credentials_never_reach_tree(self):
        anthropic = "sk-ant-" + "syntheticAnthropic123"
        github = "ghp_" + "syntheticGitHub123"
        password = "syntheticPassword123"
        bearer = "syntheticBearer123"
        pem_begin = "-----BEGIN PRIVATE KEY-----"
        pem_body = "syntheticPemBody123"
        pem_end = "-----END PRIVATE KEY-----"
        secrets = [anthropic, github, password, bearer, pem_begin, pem_body, pem_end]
        text = "\n".join(
            [
                "Inventory note",
                anthropic,
                github,
                "password=" + password,
                "Authorization: Bearer " + bearer,
                pem_begin,
                pem_body,
                pem_end,
            ]
        )
        raw = write_jsonl(self.source, "example/sess-1", [user_line("turn-one", STAMP, text)])
        raw_bytes = raw.read_bytes()
        for secret in secrets:
            with self.subTest(secret=secret):
                self.assertIn(secret.encode(), raw_bytes)

        self._run_pipeline()

        files = self.tree_files()
        self.assertTrue(files)
        self.assertIn(b"Inventory note", self.output().read_bytes())
        for path in files:
            for secret in secrets:
                with self.subTest(path=path.name, secret=secret):
                    self.assertNotIn(secret.encode(), path.read_bytes())

    def test_interrupted_write_preserves_old_or_no_file_and_cleans_temporary(self):
        temporary_root = self.source.parent
        for exists in (True, False):
            with self.subTest(exists=exists):
                case_root = temporary_root / ("exists" if exists else "absent")
                self.source = case_root / "source"
                self.tree = case_root / "tree"
                raw = write_jsonl(
                    self.source,
                    "example/sess-1",
                    [user_line("turn-one", STAMP, "The first lantern inventory is complete.")],
                )
                path = self.output()
                if exists:
                    self._run_in_process()
                    old_bytes = path.read_bytes()
                    append_jsonl(raw, [assistant_line("turn-two", STAMP, "A replacement lantern arrived.")])

                with mock.patch.object(
                    session_files.os, "fsync", side_effect=OSError("injected fsync failure")
                ), self.assertRaisesRegex(OSError, "injected fsync failure"):
                    self._run_in_process()

                if exists:
                    self.assertEqual(old_bytes, path.read_bytes())
                    self.assertEqual({path}, set(path.parent.iterdir()))
                else:
                    self.assertFalse(path.exists())
                    self.assertEqual(set(), set(path.parent.iterdir()))

    def test_hit_traces_to_raw_file_and_line(self):
        marker = "lanterntraceword"
        raw = write_jsonl(
            self.source,
            "example/sess-1",
            [
                user_line("turn-one", STAMP, "The first lantern hangs beside the door."),
                assistant_line("turn-two", STAMP, "The second lantern holds " + marker + " safely."),
            ],
        )

        self._run_pipeline()

        lines = self.output().read_text(encoding="utf-8").splitlines()
        hit = next(index for index, line in enumerate(lines) if marker in line)
        heading = next(line for line in reversed(lines[:hit]) if line.startswith("## "))
        line_id = heading.split()[-1]
        self.assertEqual("turn-two", line_id)
        raw_header = next(line for line in lines if line.startswith("raw: "))
        raw_path = Path(raw_header.removeprefix("raw: "))
        self.assertEqual(raw, raw_path)
        found = subprocess.run(
            ["grep", "-n", "-m1", "-F", "--", line_id, str(raw_path)],
            capture_output=True,
            text=True,
        )
        self.assertEqual(0, found.returncode, found.stderr)
        self.assertEqual("2", found.stdout.split(":", 1)[0])
        self.assertIn(marker, found.stdout)

    def test_tree_permissions_ignore_subprocess_umask(self):
        write_jsonl(
            self.source,
            "example/sess-1",
            [user_line("turn-one", STAMP, "The lantern inventory is complete.")],
        )

        self._run_pipeline()

        self.assertTrue(self.output().is_file())
        self.assertEqual(0o700, stat.S_IMODE(self.tree.stat().st_mode))
        directories = sorted(path for path in self.tree.rglob("*") if path.is_dir())
        files = self.tree_files()
        self.assertTrue(directories)
        self.assertTrue(files)
        for path in [self.tree, *directories]:
            self.assertEqual(0o700, stat.S_IMODE(path.stat().st_mode), path)
        for path in files:
            self.assertEqual(0o600, stat.S_IMODE(path.stat().st_mode), path)

    def test_parent_segment_rejects_entire_stream_before_any_write(self):
        write_jsonl(
            self.source,
            "example/sess-1",
            [user_line("turn-one", STAMP, "The lantern inventory is complete.")],
        )
        valid = self._records()
        bad = json.loads(valid.splitlines()[0])
        bad["origin_id"] = "example/../sess-bad/turn-bad"

        result = subprocess.run(
            [sys.executable, str(WRITER), *self.writer_args()],
            input=valid + (json.dumps(bad) + "\n").encode(),
            capture_output=True,
        )

        self.assertNotEqual(0, result.returncode)
        self.assertIn("stdin line 2:", result.stderr.decode())
        self.assertEqual([], list(self.tree.rglob("*")))


if __name__ == "__main__":
    unittest.main()
