import json
import os
import sqlite3
import subprocess
import sys
import tempfile
import unittest
from contextlib import closing
from pathlib import Path

from test_codex import message, meta
from test_devin_grok import write_jsonl

UNIQUE_PI_PROSE = "bounded reader selection prose 4f7f0d2d"
PI_HEADER = {"type": "session"}


def run_check(home):
    return subprocess.run(
        [sys.executable, str(Path(__file__).with_name("check_readers.py"))],
        env={**os.environ, "HOME": str(home)},
        capture_output=True,
        text=True,
        timeout=10,
    )


def pi_file(root, name, rows, mtime):
    path = write_jsonl(root / "project" / name, rows)
    os.utime(path, ns=(mtime, mtime))
    return path


def write_pi_message(root, name="session.jsonl", mtime=1_000_000_000):
    row = {
        "type": "message",
        "id": "abcd0011",
        "message": {"role": "user", "timestamp": 1767323040123, "content": UNIQUE_PI_PROSE},
    }
    return pi_file(root, name, [PI_HEADER, row], mtime)


def write_hermes_db(path):
    path.parent.mkdir(parents=True, exist_ok=True)
    with closing(sqlite3.connect(path)) as db, db:
        db.execute("create table sessions(id text primary key, source text, model text, started_at real)")
        db.execute(
            "create table messages(id integer primary key, session_id text, role text, content text, timestamp real, display_kind text, tool_calls text)"
        )


class CheckReadersTests(unittest.TestCase):
    def test_empty_home_has_no_sessions(self):
        with tempfile.TemporaryDirectory() as tmp:
            proc = run_check(Path(tmp))
            self.assertEqual(0, proc.returncode, proc.stderr)
            self.assertIn("pi: no sessions", proc.stdout)

    def test_codex_retries_when_recent_rollouts_are_guardian_reviews(self):
        with tempfile.TemporaryDirectory() as tmp:
            home = Path(tmp)
            sessions = home / ".codex/sessions"
            for i in range(3):
                path = write_jsonl(sessions / f"rollout-review-{i}.jsonl", [
                    meta(f"Review-{i}", thread_source="guardian_review"), message("user", "Automatic review."),
                ])
                os.utime(path, (2 + i, 2 + i))
            empty = run_check(home)
            self.assertEqual(1, empty.returncode, empty.stderr)
            self.assertIn("codex: no records", empty.stderr)
            older = write_jsonl(sessions / "rollout-ordinary.jsonl", [meta("Ordinary"), message("user", "Older prose.")])
            os.utime(older, (1, 1))
            proc = run_check(home)
            self.assertEqual(0, proc.returncode, proc.stderr)
            self.assertIn("codex: ok (1 records)", proc.stdout)

    def test_valid_pi_session_is_ok_without_copying_prose(self):
        with tempfile.TemporaryDirectory() as tmp:
            home = Path(tmp)
            write_pi_message(home / ".pi/agent/sessions")

            proc = run_check(home)
            self.assertEqual(0, proc.returncode, proc.stderr)
            self.assertIn("pi: ok", proc.stdout)
            self.assertNotIn(UNIQUE_PI_PROSE, proc.stdout)
            self.assertNotIn(UNIQUE_PI_PROSE, proc.stderr)

    def test_unreadable_pi_project_fails(self):
        with tempfile.TemporaryDirectory() as tmp:
            home = Path(tmp)
            write_pi_message(home / ".pi/agent/sessions")
            project = home / ".pi/agent/sessions/project"
            project.chmod(0)
            try:
                if os.access(project, os.R_OK | os.X_OK):
                    self.skipTest("cannot deny access to fixture")
                proc = run_check(home)
                self.assertEqual(1, proc.returncode)
                self.assertIn("pi: reader failed", proc.stderr)
                self.assertNotIn(str(home), proc.stderr)
            finally:
                project.chmod(0o700)

    def test_recent_pi_prose_keeps_the_read_bounded(self):
        with tempfile.TemporaryDirectory() as tmp:
            home = Path(tmp)
            root = home / ".pi/agent/sessions"
            pi_file(root, "header-only.jsonl", [PI_HEADER], 1)
            empty = run_check(home)
            self.assertEqual(1, empty.returncode, empty.stderr)
            self.assertIn("pi: no records", empty.stderr)

            write_pi_message(root, "z-oldest.jsonl", 1_000_000_000)
            for index in range(3):
                write_pi_message(root, f"a-recent-{index}.jsonl", 2_000_000_000 + index)

            proc = run_check(home)
            self.assertEqual(0, proc.returncode, proc.stderr)
            self.assertIn("pi: ok (3 records)", proc.stdout)
            self.assertNotIn(UNIQUE_PI_PROSE, proc.stdout)
            self.assertNotIn(UNIQUE_PI_PROSE, proc.stderr)

    def test_claude_root_file_fails_but_pi_still_runs(self):
        with tempfile.TemporaryDirectory() as tmp:
            home = Path(tmp)
            claude = home / ".claude/projects"
            claude.parent.mkdir(parents=True)
            claude.write_text("not a directory", encoding="utf-8")
            write_pi_message(home / ".pi/agent/sessions")

            proc = run_check(home)
            self.assertEqual(1, proc.returncode)
            self.assertIn("claude-code: reader failed", proc.stderr)
            self.assertIn("pi: ok", proc.stdout)

    def test_hermes_retries_when_recent_database_sessions_are_empty(self):
        with tempfile.TemporaryDirectory() as tmp:
            home = Path(tmp)
            db_path = home / ".hermes/state.db"
            write_hermes_db(db_path)

            empty = run_check(home)
            self.assertEqual(0, empty.returncode, empty.stderr)
            self.assertIn("hermes: no sessions", empty.stdout)

            with closing(sqlite3.connect(db_path)) as db, db:
                db.executemany(
                    "insert into sessions values (?, ?, ?, ?)",
                    [
                        ("old", "cli", "model-a", 1.0),
                        ("new-1", "cli", "model-a", 2.0),
                        ("new-2", "cli", "model-a", 3.0),
                        ("new-3", "cli", "model-a", 4.0),
                    ],
                )
                db.execute(
                    "insert into messages values (?, ?, ?, ?, ?, ?, ?)",
                    (1, "old", "user", UNIQUE_PI_PROSE, 1.5, None, None),
                )

            proc = run_check(home)
            self.assertEqual(0, proc.returncode, proc.stderr)
            self.assertIn("hermes: ok (1 records)", proc.stdout)
            self.assertNotIn(UNIQUE_PI_PROSE, proc.stdout)
            self.assertNotIn(UNIQUE_PI_PROSE, proc.stderr)

    def test_hermes_read_error_fails_even_with_healthy_legacy_json(self):
        with tempfile.TemporaryDirectory() as tmp:
            home = Path(tmp)
            hermes = home / ".hermes"
            hermes.mkdir()
            (hermes / "state.db").write_bytes(b"not a database")
            legacy = {
                "session_id": "legacy",
                "model": "json-model",
                "platform": "cli",
                "session_start": "2026-05-15T10:45:40.322968",
                "messages": [{"role": "user", "content": UNIQUE_PI_PROSE}],
            }
            sessions = hermes / "sessions"
            sessions.mkdir()
            (sessions / "session_legacy.json").write_text(json.dumps(legacy), encoding="utf-8")

            proc = run_check(home)
            self.assertEqual(1, proc.returncode)
            self.assertIn("hermes: reader failed", proc.stderr)
            self.assertIn("read errors", proc.stderr)
            self.assertNotIn(UNIQUE_PI_PROSE, proc.stdout)
            self.assertNotIn(UNIQUE_PI_PROSE, proc.stderr)


if __name__ == "__main__":
    unittest.main()
