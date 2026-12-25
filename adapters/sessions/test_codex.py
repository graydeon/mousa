import json
import os
import shutil
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

import fake_secrets


SESSION = "sessions/2026/01/02/rollout-toy.jsonl"
TS = "1970-01-01T00:00:01.250Z"


def event(kind, payload, timestamp=TS, **fields):
    return {"timestamp": timestamp, "type": kind, "payload": payload, **fields}


def meta(session="Toy-Session", source="cli", **fields):
    return event("session_meta", {"id": session, "cwd": "/example/work/Toy-Project/", "source": source, **fields})


def message(role, text, id=None, kinds=None, **fields):
    if isinstance(text, str):
        text = [{"type": "output_text" if role == "assistant" else "input_text", "text": text}]
    payload = {"type": "message", "role": role, "content": text}
    if id is not None:
        payload["id"] = id
    if kinds is not None:
        payload["internal_chat_message_metadata_passthrough"] = {"content_item_kinds": kinds}
    return event("response_item", payload, **fields)


def call(cmd):
    return event(
        "response_item",
        {"type": "function_call", "name": "Shell", "call_id": "Call-1", "arguments": json.dumps({"cmd": cmd})},
        timestamp="1970-01-01T00:00:03.750Z",
    )


def expected_record(text, path, origin_id, time, author):
    return {
        "text": text,
        "path": path,
        "time": time,
        "author": author,
        "origin_system": "codex",
        "origin_id": origin_id,
    }


class CodexAdapterTests(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)

    def write(self, rel, *rows, mode="w"):
        path = self.root / rel
        path.parent.mkdir(parents=True, exist_ok=True)
        with path.open(mode, encoding="utf-8") as session:
            for row in rows:
                session.write(row if isinstance(row, str) else json.dumps(row, ensure_ascii=False))
                session.write("\n")
        return path

    def run_adapter(self, *args, env=None):
        proc = subprocess.run(
            [sys.executable, str(Path(__file__).with_name("codex.py")), str(self.root), *args],
            capture_output=True,
            env=env,
        )
        self.assertEqual(proc.returncode, 0, proc.stderr.decode())
        records = [json.loads(line) for line in proc.stdout.split(b"\n") if line]
        counts = json.loads(proc.stderr.splitlines()[-1])
        return proc, records, counts

    def test_exact_records_and_tool_call_switch(self):
        self.write(
            SESSION,
            meta(),
            message("user", "  Open the map.  ", "msg_U", ["user.text"]),
            event("turn_context", {"model": "model-a"}),
            message("developer", "Not a user message.", "msg_dev"),
            message(
                "assistant",
                [
                    {"type": "output_text", "text": " North. "},
                    {"type": "output_text", "text": "   "},
                    {"type": "summary_text", "text": "Hidden."},
                    {"type": "output_text", "text": "South."},
                ],
                timestamp="1970-01-01T01:00:02.500+01:00",
            ),
            call("ls map"),
            event("response_item", {"type": "function_call_output", "call_id": "Call-1", "output": "Hidden result."}),
        )

        _, records, counts = self.run_adapter()
        expected = [
            expected_record(
                "Open the map.",
                "codex/toy-project/toy-session/msg_u",
                "Toy-Project/Toy-Session/msg_U",
                1_250_000,
                "user",
            ),
            expected_record(
                "North.\n\nSouth.",
                "codex/toy-project/toy-session/l5",
                "Toy-Project/Toy-Session/L5",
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
                    'Shell: {"cmd": "ls map"}',
                    "codex/toy-project/toy-session/call-1",
                    "Toy-Project/Toy-Session/Call-1",
                    3_750_000,
                    "model-a",
                )
            ],
        )
        self.assertEqual(counts, {"files": 1, "records": 3, "malformed": 0, "cut": 0})

    def test_authors_follow_kinds_session_source_and_latest_model(self):
        self.write(
            SESSION,
            meta(),
            message("user", "Typed text.", "msg_text", ["user.text"]),
            message(
                "user",
                [
                    {"type": "input_image", "image_url": "example"},
                    {"type": "input_text", "text": "Image question."},
                ],
                "msg_image",
                ["user.image", "user.text"],
            ),
            message("user", "Follow the rules.", "msg_rules", ["agents_md.instructions"]),
            message("user", "<environment_context>old context</environment_context>", "msg_env"),
            message("user", "Old plain question.", "msg_old"),
            message("assistant", "Before context.", "msg_before"),
            event("turn_context", {"model": "model-a"}),
            message("assistant", "Answer A.", "msg_a"),
            event("turn_context", {"model": "model-b"}),
            message("assistant", "Answer B.", "msg_b"),
        )
        self.write(
            "sessions/2026/01/02/rollout-fork.jsonl",
            meta("Fork", {"subagent": {"thread_spawn": {}}}),
            message("user", "Child prompt.", "msg_child"),
        )
        self.write(
            "sessions/2026/01/02/rollout-review.jsonl",
            meta("Review", "cli", thread_source="guardian_review"),
            message("user", "Review prompt.", "msg_review"),
        )
        self.write(
            "sessions/2026/01/02/rollout-exec.jsonl",
            meta("Exec", "exec"),
            message("user", "Exec prompt.", "msg_exec"),
            message("user", "Exec rules.", "msg_exec_rules", ["agents_md.instructions"]),
        )

        _, records, _ = self.run_adapter("--guardian-reviews")
        self.assertEqual(
            {record["origin_id"]: record["author"] for record in records},
            {
                "Toy-Project/Toy-Session/msg_text": "user",
                "Toy-Project/Toy-Session/msg_image": "user",
                "Toy-Project/Toy-Session/msg_rules": "harness:agents-md-instructions",
                "Toy-Project/Toy-Session/msg_env": "harness:environment-context",
                "Toy-Project/Toy-Session/msg_old": "user",
                "Toy-Project/Toy-Session/msg_before": "assistant",
                "Toy-Project/Toy-Session/msg_a": "model-a",
                "Toy-Project/Toy-Session/msg_b": "model-b",
                "Toy-Project/Fork/msg_child": "parent-agent",
                "Toy-Project/Review/msg_review": "harness:guardian-review",
                "Toy-Project/Exec/msg_exec": "sdk",
                "Toy-Project/Exec/msg_exec_rules": "harness:agents-md-instructions",
            },
        )

    def test_guardian_reviews_are_opt_in(self):
        self.write(SESSION, meta(), message("user", "Keep this question."), call("normal"))
        self.write(
            "archived_sessions/rollout-review.jsonl",
            meta("Review", thread_source="guardian_review"),
            message("user", "Review request.", "req"),
            event("turn_context", {"model": "review-model"}),
            message("assistant", "Review answer.", "answer"),
            call("review"),
        )
        def ids(*args):
            return {record["origin_id"] for record in self.run_adapter(*args)[1]}
        ordinary = {"Toy-Project/Toy-Session/L2"}
        review = {"Toy-Project/Review/req", "Toy-Project/Review/answer"}
        ordinary_call = {"Toy-Project/Toy-Session/Call-1"}
        review_call = {"Toy-Project/Review/Call-1"}
        self.assertEqual(ids(), ordinary)
        self.assertEqual(ids("--tool-calls"), ordinary | ordinary_call)
        self.assertEqual(ids("--guardian-reviews"), ordinary | review)
        self.assertEqual(ids("--guardian-reviews", "--tool-calls"), ordinary | review | ordinary_call | review_call)

    def test_fork_omits_ordinals_before_history_start(self):
        self.write(
            SESSION,
            meta("Fork", {"subagent": {"thread_spawn": {}}}, subagent_history_start_ordinal=100),
            message("user", "Copied parent prose.", "msg_parent", ordinal=99),
            message("user", "Boundary prompt.", "msg_boundary", ordinal=100),
            message("assistant", "New answer.", "msg_new", ordinal=101),
        )

        _, records, _ = self.run_adapter()
        self.assertEqual([record["origin_id"] for record in records], ["Toy-Project/Fork/msg_boundary", "Toy-Project/Fork/msg_new"])

    @unittest.skipUnless(shutil.which("zstd"), "zstd not on PATH")
    def test_compressed_archive_matches_plain_and_deduplicates(self):
        plain = self.write(SESSION, meta(), message("user", "Archive me."))
        plain_proc, plain_records, plain_counts = self.run_adapter()
        self.assertEqual(plain_counts["files"], 1)
        self.assertEqual(plain_counts["records"], 1)
        self.assertEqual(plain_records[0]["origin_id"], "Toy-Project/Toy-Session/L2")

        saved = self.root / "saved.jsonl"
        plain.rename(saved)
        archive = self.root / "archived_sessions/rollout-toy.jsonl.zst"
        archive.parent.mkdir(parents=True)
        subprocess.run(["zstd", "-q", "-o", str(archive), str(saved)], check=True)

        archived_proc, archived_records, archived_counts = self.run_adapter()
        self.assertEqual(archived_proc.stdout, plain_proc.stdout)
        self.assertEqual(archived_counts["files"], 1)
        self.assertEqual(archived_counts["records"], 1)
        self.assertEqual(archived_records[0]["origin_id"], "Toy-Project/Toy-Session/L2")

        plain.write_bytes(saved.read_bytes())
        duplicate_proc, duplicate_records, duplicate_counts = self.run_adapter()
        self.assertEqual(duplicate_proc.stdout, plain_proc.stdout)
        self.assertEqual(duplicate_counts["files"], 2)
        self.assertEqual(duplicate_counts["records"], 1)
        self.assertEqual(duplicate_records[0]["origin_id"], "Toy-Project/Toy-Session/L2")

    def test_replay_and_growth_preserve_earlier_records(self):
        self.write(SESSION, meta(), message("user", "Before.", "msg_1"))
        first, first_records, _ = self.run_adapter()
        second, _, _ = self.run_adapter()
        self.assertEqual(first.stdout, second.stdout)
        self.assertEqual(first_records[0]["origin_id"], "Toy-Project/Toy-Session/msg_1")

        self.write(SESSION, message("user", "Second.", "msg_2"), message("user", "Third.", "msg_3"), mode="a")
        after, after_records, _ = self.run_adapter()
        self.assertTrue(after.stdout.startswith(first.stdout))
        self.assertEqual(after_records[:1], first_records)
        self.assertEqual(
            [(record["origin_id"], record["text"]) for record in after_records[1:]],
            [("Toy-Project/Toy-Session/msg_2", "Second."), ("Toy-Project/Toy-Session/msg_3", "Third.")],
        )

    def test_synthetic_credentials_never_reach_stdout(self):
        anthropic = fake_secrets.ANTHROPIC
        github = fake_secrets.GITHUB
        password = fake_secrets.PASSWORD
        self.write(
            SESSION,
            meta(),
            message("user", f"Use {anthropic} and {github} with password={password}."),
            call(f"echo {anthropic} {github} password={password}"),
        )

        proc, records, _ = self.run_adapter("--tool-calls")
        self.assertEqual(len(records), 2)
        for record in records:
            self.assertIn("[REDACTED:", record["text"])
        stdout = proc.stdout.decode()
        for secret in (anthropic, github, password):
            self.assertNotIn(secret, stdout)

    def test_malformed_and_truncated_lines_are_counted(self):
        path = self.write(
            SESSION,
            meta(),
            message("user", "Before.", "msg_first"),
            "{not json",
            message("user", "After.", "msg_after"),
        )
        with path.open("a", encoding="utf-8") as session:
            session.write('{"type":"response_item"')

        proc, records, counts = self.run_adapter()
        self.assertEqual([record["origin_id"] for record in records], ["Toy-Project/Toy-Session/msg_first", "Toy-Project/Toy-Session/msg_after"])
        self.assertEqual(counts, {"files": 1, "records": 2, "malformed": 2, "cut": 0})
        stderr = proc.stderr.decode()
        self.assertIn("malformed: rollout-toy.jsonl:3:", stderr)
        self.assertIn("malformed: rollout-toy.jsonl:5:", stderr)

    def test_unicode_separators_are_part_of_one_record(self):
        text = "North\u2028Middle\u0085South."
        path = self.write(SESSION, meta(), message("user", text, "msg_sep"))
        self.assertIn(text.encode(), path.read_bytes())

        _, records, counts = self.run_adapter()
        self.assertEqual(len(records), 1)
        self.assertEqual(records[0]["text"], text)
        self.assertEqual(records[0]["origin_id"], "Toy-Project/Toy-Session/msg_sep")
        self.assertEqual(counts, {"files": 1, "records": 1, "malformed": 0, "cut": 0})


    def test_bad_message_fields_are_counted_and_reading_continues(self):
        bad_messages = {
            "timestamp": message("user", "Bad timestamp.", "msg_bad", timestamp=None),
            "text": message("user", [{"type": "input_text", "text": None}], "msg_bad"),
            "id": message("user", "Bad ID.", "msg_\ud800"),
        }
        for field, bad in bad_messages.items():
            with self.subTest(field=field):
                # Escape the lone surrogate so the fixture itself is valid UTF-8.
                self.write(SESSION, meta(), message("user", "Before.", "msg_before"),
                           json.dumps(bad), message("user", "After.", "msg_after"))
                proc, records, counts = self.run_adapter()
                self.assertEqual([r["origin_id"] for r in records],
                                 ["Toy-Project/Toy-Session/msg_before", "Toy-Project/Toy-Session/msg_after"])
                self.assertEqual(counts["malformed"], 1)
                self.assertIn(b"malformed: rollout-toy.jsonl:3:", proc.stderr)

    def test_bad_meta_does_not_override_a_valid_header(self):
        self.write(SESSION, meta(42), meta(source="exec"), message("user", "After.", "msg_after"))
        _, records, counts = self.run_adapter()
        self.assertEqual(counts["malformed"], 1)
        self.assertEqual([(r["origin_id"], r["author"]) for r in records], [("Toy-Project/Toy-Session/msg_after", "sdk")])

    def test_stale_archive_does_not_hide_active_turns(self):
        prefix = [meta(), message("user", "Before.", "msg_before")]
        self.write("archived_sessions/rollout-toy.jsonl", *prefix)
        self.write(SESSION, *prefix, message("assistant", "New answer.", "msg_new"))
        _, records, counts = self.run_adapter()
        self.assertEqual([r["origin_id"] for r in records], ["Toy-Project/Toy-Session/msg_before", "Toy-Project/Toy-Session/msg_new"])
        self.assertEqual(counts["records"], 2)

    def test_unreadable_rollout_does_not_block_next_file(self):
        bad = self.write("sessions/2026/01/02/rollout-a.jsonl", meta("Unreadable"))
        self.write(SESSION, meta(), message("user", "After.", "msg_after"))
        self.addCleanup(bad.chmod, 0o600)
        bad.chmod(0)
        if os.access(bad, os.R_OK):
            self.skipTest("cannot deny access to JSONL fixture")

        proc, records, counts = self.run_adapter()
        self.assertEqual([r["origin_id"] for r in records], ["Toy-Project/Toy-Session/msg_after"])
        self.assertEqual(counts["malformed"], 1)
        self.assertIn(b"malformed: rollout-a.jsonl:", proc.stderr)

    @unittest.skipUnless(shutil.which("zstd"), "zstd not on PATH")
    def test_damaged_archive_reports_error_and_keeps_decoded_records(self):
        plain = self.write("prefix.jsonl", meta("Compressed"), message("user", "Decoded.", "msg_ok"))
        archive = self.root / "archived_sessions/rollout-a.jsonl.zst"
        archive.parent.mkdir()
        subprocess.run(["zstd", "-q", "-o", str(archive), str(plain)], check=True)
        with archive.open("ab") as stream:
            stream.write(b"broken tail")
        self.write(SESSION, meta(), message("user", "After.", "msg_after"))

        _, records, counts = self.run_adapter()
        self.assertEqual([r["origin_id"] for r in records], ["Toy-Project/Compressed/msg_ok", "Toy-Project/Toy-Session/msg_after"])
        self.assertEqual(counts["malformed"], 1)

    def test_naive_timestamp_does_not_depend_on_host_zone(self):
        self.write(SESSION, meta(), message("user", "No offset.", "msg_naive", timestamp="2026-05-15T10:45:40.000001"))
        utc, _, utc_counts = self.run_adapter(env={**os.environ, "TZ": "UTC0"})
        central, _, central_counts = self.run_adapter(env={**os.environ, "TZ": "CST6CDT"})
        self.assertEqual(utc_counts["records"] + utc_counts["malformed"], 1)
        self.assertEqual(utc_counts, central_counts)
        self.assertEqual(utc.stdout, central.stdout)

    def test_windows_cwd_uses_project_basename(self):
        self.write(SESSION, meta(cwd=r"C:\work\Toy-Project"), message("user", "Question.", "msg_a"))
        _, records, _ = self.run_adapter()
        self.assertEqual([r["path"] for r in records], ["codex/toy-project/toy-session/msg_a"])

    def test_non_rollout_jsonl_is_ignored(self):
        self.write("archived_sessions/notes.jsonl", meta("Notes"), message("user", "Unrelated notes.", "msg_notes"))
        self.write(SESSION, meta(), message("user", "Question.", "msg_a"))
        _, records, counts = self.run_adapter()
        self.assertEqual([r["origin_id"] for r in records], ["Toy-Project/Toy-Session/msg_a"])
        self.assertEqual(counts["files"], 1)

    def test_writer_traces_to_rollout_line(self):
        raw = self.write("sessions/2026/01/02/rollout-2026-01-02-Toy-Session.jsonl", meta(),
                         message("user", "Use the physical line."), message("assistant", "Find this ID.", "msg_3"))
        proc, _, _ = self.run_adapter()
        with tempfile.TemporaryDirectory() as out:
            writer = subprocess.run(
                [sys.executable, str(Path(__file__).with_name("session_files.py")), out, "--raw", f"codex={os.path.relpath(self.root)}"],
                input=proc.stdout, capture_output=True,
            )
            self.assertEqual(writer.returncode, 0, writer.stderr.decode())
            tree_file, = Path(out).rglob("*.md")
            text = tree_file.read_text(encoding="utf-8")
        self.assertIn(f"{self.root / 'sessions'} or {self.root / 'archived_sessions'}", text)
        self.assertIn("Toy-Session", next(line for line in text.splitlines() if line.startswith("raw:")))
        self.assertIn("zstd -dc", text)
        self.assertIn("L<n> is physical line n", text)
        self.assertIn("payload.id or payload.call_id", text)
        headings = [line.split()[-1] for line in text.splitlines() if line.startswith("## ")]
        raw_lines = [json.loads(line) for line in raw.read_text(encoding="utf-8").splitlines()]
        self.assertEqual(headings, ["L2", raw_lines[2]["payload"]["id"]])
        self.assertIn("Use the physical line.", str(raw_lines[int(headings[0][1:]) - 1]))


if __name__ == "__main__":
    unittest.main()
