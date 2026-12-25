import json
import os
import sqlite3
import subprocess
import sys
import tempfile
import unittest
from contextlib import closing
from pathlib import Path

import fake_secrets


def row(id, session, role, text, timestamp=1.25, display_kind=None, tool_calls=None):
    return (id, session, role, text, timestamp, display_kind, tool_calls)


def calls(cmd):
    return json.dumps([
        {
            "id": "Call-1",
            "type": "function",
            "function": {"name": "Shell", "arguments": json.dumps({"command": cmd})},
        }
    ])


def expected_record(text, path, origin_id, time, author):
    return {
        "text": text,
        "path": path,
        "time": time,
        "author": author,
        "origin_system": "hermes",
        "origin_id": origin_id,
    }


class HermesAdapterTests(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)

    def write_db(self, sessions, rows, rel="state.db", *, legacy=False):
        path = self.root / rel
        path.parent.mkdir(parents=True, exist_ok=True)
        with closing(sqlite3.connect(path)) as db, db:
            db.execute("create table sessions(id text primary key, source text, model text)")
            if legacy:
                db.execute(
                    "create table messages(id integer primary key, session_id text, role text, content text, timestamp real, tool_calls text)"
                )
            else:
                db.execute(
                    "create table messages(id integer primary key, session_id text, role text, content text, timestamp real, display_kind text, tool_calls text)"
                )
            db.executemany("insert into sessions values (?, ?, ?)", sessions)
            if legacy:
                db.executemany("insert into messages values (?, ?, ?, ?, ?, ?)", [r[:5] + r[6:] for r in rows])
            else:
                db.executemany("insert into messages values (?, ?, ?, ?, ?, ?, ?)", rows)
        return path

    def write_json(self, name, session_id, *messages):
        path = self.root / "sessions" / f"session_{name}.json"
        path.parent.mkdir(parents=True, exist_ok=True)
        payload = {
            "session_id": session_id,
            "model": "json-model",
            "platform": "cli",
            "session_start": "2026-05-15T10:45:40.322968",
            "messages": list(messages),
        }
        path.write_text(json.dumps(payload, ensure_ascii=False), encoding="utf-8")
        return path

    def run_adapter(self, *args, env=None):
        proc = subprocess.run(
            [sys.executable, str(Path(__file__).with_name("hermes.py")), str(self.root), *args],
            capture_output=True,
            env=env,
        )
        self.assertEqual(proc.returncode, 0, proc.stderr.decode())
        records = [json.loads(line) for line in proc.stdout.split(b"\n") if line]
        counts = json.loads(proc.stderr.splitlines()[-1])
        return proc, records, counts

    def render_sessions(self, *args):
        proc, _, _ = self.run_adapter(*args, env={**os.environ, "TZ": "UTC0"})
        with tempfile.TemporaryDirectory() as out:
            writer = subprocess.run(
                [sys.executable, str(Path(__file__).with_name("session_files.py")), out, "--raw", f"hermes={self.root}"],
                input=proc.stdout, capture_output=True,
            )
            self.assertEqual(writer.returncode, 0, writer.stderr.decode())
            return {path.stem: path.read_text(encoding="utf-8") for path in Path(out).rglob("*.md")}

    def test_exact_records_and_tool_call_switch(self):
        self.write_db(
            [("Toy-Session", "cli", "model-a")],
            [
                row(4, "Toy-Session", "session_meta", "Hidden meta."),
                row(3, "Toy-Session", "tool", "Hidden output."),
                row(2, "Toy-Session", "assistant", " North. ", timestamp=2.5, tool_calls=calls("ls map")),
                row(1, "Toy-Session", "user", " Open the map. "),
            ],
        )

        _, records, counts = self.run_adapter()
        expected = [
            expected_record(
                "Open the map.",
                "hermes/default/toy-session/1",
                "default/Toy-Session/1",
                1_250_000,
                "user",
            ),
            expected_record(
                "North.",
                "hermes/default/toy-session/2",
                "default/Toy-Session/2",
                2_500_000,
                "model-a",
            ),
        ]
        self.assertEqual(records, expected)
        self.assertEqual(counts, {"files": 1, "records": 2, "malformed": 0, "cut": 0})

        _, records, counts = self.run_adapter("--tool-calls")
        self.assertEqual(
            records,
            expected
            + [
                expected_record(
                    "Shell: ls map",
                    "hermes/default/toy-session/2/call-1",
                    "default/Toy-Session/2/Call-1",
                    2_500_000,
                    "model-a",
                )
            ],
        )
        self.assertEqual(counts, {"files": 1, "records": 3, "malformed": 0, "cut": 0})

    def test_authors_and_legacy_profile_schema(self):
        self.write_db(
            [
                ("Main", "cli", "model-a"),
                ("Fork", "subagent", None),
                ("Job", "cron", None),
                ("Task", "oneshot", None),
            ],
            [
                row(1, "Main", "user", "Normal question."),
                row(2, "Main", "user", "[CONTEXT COMPACTION summary follows]"),
                row(3, "Main", "user", "@file:tickets/example.txt"),
                row(4, "Main", "assistant", "Main answer."),
                row(5, "Fork", "user", "Child prompt."),
                row(6, "Fork", "user", "Steer this.", display_kind="steer"),
                row(7, "Fork", "user", "Model switched.", display_kind="model_switch"),
                row(8, "Fork", "assistant", "Fork answer."),
                row(9, "Job", "user", "Cron prompt."),
                row(10, "Task", "user", "Oneshot prompt."),
            ],
        )
        self.write_db(
            [("Legacy", "cli", None)],
            [row(1, "Legacy", "user", "Older schema.")],
            "profiles/Example/state.db",
            legacy=True,
        )

        _, records, _ = self.run_adapter()
        self.assertEqual(
            {record["origin_id"]: record["author"] for record in records},
            {
                "default/Main/1": "user",
                "default/Main/2": "harness:compaction",
                "default/Main/3": "sdk",
                "default/Main/4": "model-a",
                "default/Fork/5": "parent-agent",
                "default/Fork/6": "user",
                "default/Fork/7": "harness:model-switch",
                "default/Fork/8": "assistant",
                "default/Job/9": "harness:cron",
                "default/Task/10": "sdk",
                "Example/Legacy/1": "user",
            },
        )
        legacy = {record["origin_id"]: record for record in records}["Example/Legacy/1"]
        self.assertEqual(legacy["path"], "hermes/example/legacy/1")

    def test_json_sessions_deduplicate_and_use_local_start_time(self):
        self.write_db([("Stored", "cli", "model-a")], [row(1, "Stored", "user", "From SQLite.")])
        self.write_json("stored", "Stored", {"role": "user", "content": "Duplicate JSON text."})
        self.write_json(
            "older",
            "Older",
            {"role": "user", "content": "From JSON."},
            {"role": "tool", "content": "Hidden output."},
            {"role": "assistant", "content": "Old answer."},
        )

        env = {**os.environ, "TZ": "America/Chicago"}
        _, records, counts = self.run_adapter(env=env)
        self.assertEqual(
            records,
            [
                expected_record(
                    "From SQLite.",
                    "hermes/default/stored/1",
                    "default/Stored/1",
                    1_250_000,
                    "user",
                ),
                expected_record(
                    "From JSON.",
                    "hermes/default/older/l1",
                    "default/Older/L1",
                    1_778_859_940_322_968,
                    "user",
                ),
                expected_record(
                    "Old answer.",
                    "hermes/default/older/l3",
                    "default/Older/L3",
                    1_778_859_940_322_968,
                    "json-model",
                ),
            ],
        )
        self.assertEqual(counts, {"files": 3, "records": 3, "malformed": 0, "cut": 0})

    def test_writer_traces_to_database_row_or_json_message(self):
        db = self.write_db(
            [("Stored", "cli", "model-a")],
            [row(12, "Stored", "assistant", "Row text.", tool_calls=calls("paint"))],
            rel="profiles/Example/state.db",
        )
        raw = self.write_json(
            "older-file",
            "Legacy",
            {"role": "tool", "content": "Skipped."},
            {"role": "assistant", "content": "Legacy text.", "tool_calls": json.loads(calls("paint"))},
        )

        sessions = self.render_sessions("--tool-calls")
        self.assertIn(f"raw: {db}\n", sessions["Stored"])
        self.assertIn("messages.id", sessions["Stored"])
        self.assertIn("raw: " + str(raw.parent / "session_*.json") + " (session_id: Legacy)\n", sessions["Legacy"])
        self.assertIn("messages[n-1]", sessions["Legacy"])
        headings = {
            name: [line.split()[-1] for line in text.splitlines() if line.startswith("## ")]
            for name, text in sessions.items()
        }
        self.assertEqual(headings["Stored"], ["12", "12/Call-1"])
        self.assertEqual(headings["Legacy"], ["L2", "L2/Call-1"])
        self.assertEqual(set(sessions), {"Stored", "Legacy"})

    def test_writer_traces_default_profile_database(self):
        db = self.write_db(
            [("DefaultProfile", "cli", "model-a")],
            [row(12, "DefaultProfile", "user", "Default profile text.")],
            rel="profiles/default/state.db",
        )
        session = self.render_sessions()["DefaultProfile"]
        self.assertIn(f"raw: {self.root / 'state.db'} or {db}\n", session)
        self.assertIn("messages.session_id", session)
        self.assertIn("messages.id", session)

    def test_writer_qualifies_hermes_authors_and_legacy_times(self):
        self.write_db([("Stored", "cli", "model-a")], [row(1, "Stored", "user", "From the database.")])
        self.write_json("legacy", "Legacy", {"role": "user", "content": "Old prompt."}, {"role": "assistant", "content": "Old reply."})

        sessions = self.render_sessions()
        headers = {name: text.split("\n## ", 1)[0] for name, text in sessions.items()}
        for header in headers.values():
            self.assertIn("Hermes does not record a per-message author", header)
            self.assertIn("user does not prove a person typed it", header)
        self.assertIn("no per-message time", headers["Legacy"])
        self.assertIn("session start", headers["Legacy"])
        self.assertNotIn("no per-message time", headers["Stored"])
        self.assertNotIn("session start", headers["Stored"])

    def test_replay_and_growth_preserve_earlier_records(self):
        db = self.write_db([("Main", "cli", "model-a")], [row(1, "Main", "user", "Before.")])
        first, first_records, _ = self.run_adapter()
        second, _, _ = self.run_adapter()
        self.assertTrue(first_records)
        self.assertEqual(first.stdout, second.stdout)

        sql = "insert into messages values (?, ?, ?, ?, ?, ?, ?)"
        with closing(sqlite3.connect(db)) as con, con:
            con.executemany(
                sql,
                [
                    row(2, "Main", "assistant", "Second."),
                    row(3, "Main", "user", "Third."),
                ],
            )
        after, after_records, _ = self.run_adapter()
        self.assertTrue(after.stdout.startswith(first.stdout))
        self.assertEqual(after_records[:1], first_records)
        self.assertEqual(
            [(record["origin_id"], record["text"]) for record in after_records[1:]],
            [("default/Main/2", "Second."), ("default/Main/3", "Third.")],
        )

    def test_database_can_be_read_without_writes(self):
        db = self.write_db([("Main", "cli", "model-a")], [row(1, "Main", "user", "Read only.")])
        before = (db.read_bytes(), db.stat().st_mtime_ns)
        self.addCleanup(db.chmod, 0o644)
        self.addCleanup(db.parent.chmod, 0o755)
        db.chmod(0o444)
        db.parent.chmod(0o555)

        _, records, _ = self.run_adapter()
        self.assertEqual(records[0]["origin_id"], "default/Main/1")
        self.assertEqual((db.read_bytes(), db.stat().st_mtime_ns), before)

    def test_synthetic_credentials_never_reach_stdout(self):
        anthropic = fake_secrets.ANTHROPIC
        github = fake_secrets.GITHUB
        password = fake_secrets.PASSWORD
        self.write_db(
            [("Main", "cli", "model-a")],
            [
                row(1, "Main", "user", f"Use {anthropic} and {github} with password={password}."),
                row(2, "Main", "assistant", "", tool_calls=calls(f"echo {anthropic} {github} password={password}")),
            ],
        )

        proc, records, _ = self.run_adapter("--tool-calls")
        self.assertEqual(len(records), 2)
        for record in records:
            self.assertIn("[REDACTED:", record["text"])
        stdout = proc.stdout.decode()
        for secret in (anthropic, github, password):
            self.assertNotIn(secret, stdout)
        self.assertEqual([record["origin_id"] for record in records], ["default/Main/1", "default/Main/2/Call-1"])

    def test_malformed_rows_and_json_do_not_block_good_records(self):
        self.write_db(
            [("Main", "cli", "model-a")],
            [
                row(1, "Main", "user", "Before."),
                row(2, "Main", "assistant", None, tool_calls=b"\xff"),
                row(3, "Main", "user", "Missing time.", timestamp=None),
                row(4, "Main", "user", "After."),
            ],
        )
        bad = self.write_json("bad", "Bad", {"role": "user", "content": "Bad JSON."})
        bad.write_text("{", encoding="utf-8")
        self.write_json("good", "Good", {"role": "user", "content": "After bad JSON."})

        proc, records, counts = self.run_adapter("--tool-calls")
        self.assertEqual(
            [(record["origin_id"], record["text"]) for record in records],
            [
                ("default/Main/1", "Before."),
                ("default/Main/4", "After."),
                ("default/Good/L1", "After bad JSON."),
            ],
        )
        self.assertEqual(counts, {"files": 3, "records": 3, "malformed": 3, "cut": 0})
        stderr = proc.stderr.decode()
        self.assertIn("default/state.db:messages.id=2", stderr)
        self.assertIn("default/state.db:messages.id=3", stderr)
        self.assertIn("malformed: session_bad.json:", stderr)

    def test_unreadable_json_file_does_not_block_next_file(self):
        unreadable = self.write_json("a", "Hidden", {"role": "user", "content": "Hidden."})
        self.write_json("z", "Next", {"role": "user", "content": "Still readable."})
        self.addCleanup(unreadable.chmod, 0o600)
        unreadable.chmod(0)
        if os.access(unreadable, os.R_OK):
            self.skipTest("cannot deny access to JSON fixture")

        proc, records, counts = self.run_adapter()
        self.assertEqual(
            [(record["origin_id"], record["text"]) for record in records],
            [("default/Next/L1", "Still readable.")],
        )
        self.assertEqual(counts, {"files": 2, "records": 1, "malformed": 1, "cut": 0})
        self.assertIn("malformed: session_a.json:", proc.stderr.decode())


    def test_corrupt_profile_database_does_not_block_json_sessions(self):
        bad = self.root / "profiles/Bad/state.db"
        bad.parent.mkdir(parents=True)
        bad.write_bytes(b"not a database")
        self.write_json("good", "Good", {"role": "user", "content": "After."})
        _, records, counts = self.run_adapter()
        self.assertEqual([r["origin_id"] for r in records], ["default/Good/L1"])
        self.assertEqual(counts["malformed"], 1)

    def test_database_path_with_question_mark_is_opened_in_place(self):
        parent = self.root
        self.root = parent / "Data?copy"
        self.write_db([("Main", "cli", None)], [row(1, "Main", "user", "Question.")])
        _, records, _ = self.run_adapter()
        self.assertEqual([r["origin_id"] for r in records], ["default/Main/1"])
        self.assertFalse((parent / "Data").exists())

    def test_bad_json_session_id_does_not_block_next_file(self):
        self.write_json("a", ["bad"], {"role": "user", "content": "Bad ID."})
        self.write_json("z", "Next", {"role": "user", "content": "After."})
        proc, records, counts = self.run_adapter()
        self.assertEqual([r["origin_id"] for r in records], ["default/Next/L1"])
        self.assertEqual(counts["malformed"], 1)
        self.assertIn(b"malformed: session_a.json:", proc.stderr)

    def test_nonfinite_database_timestamp_is_counted_and_reading_continues(self):
        self.write_db([("Main", "cli", None)], [
            row(1, "Main", "user", "Before."),
            row(2, "Main", "user", "Nonfinite time.", timestamp=float("inf")),
            row(3, "Main", "user", "After."),
        ])
        proc, records, counts = self.run_adapter()
        self.assertEqual([r["origin_id"] for r in records], ["default/Main/1", "default/Main/3"])
        self.assertEqual(counts["malformed"], 1)
        self.assertIn(b"malformed: default/state.db:messages.id=2:", proc.stderr)


if __name__ == "__main__":
    unittest.main()
