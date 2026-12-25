#!/usr/bin/env python3
import json
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

import fake_secrets
from test_devin_grok import parse_reader, run_reader, run_writer, write_json, write_jsonl, writer_summary

HERE = Path(__file__).resolve().parent
WRITER = HERE / "session_files.py"
SECRET = fake_secrets.PASSWORD
FIELDS = {"text", "path", "time", "author", "origin_system", "origin_id"}
USER_TEXT = f"password={SECRET} and the lighthouse"


def pi_rows():
    return [
        {"type": "session"},
        {
            "type": "message",
            "id": "abcd0010",
            "message": {
                "role": "user",
                "timestamp": 1767323040123,
                "content": [{"type": "text", "text": USER_TEXT}],
            },
        },
        '{"type":"message","id":"broken"',
        {
            "type": "message",
            "id": "abcd0011",
            "message": {
                "role": "assistant",
                "timestamp": 1767323040456,
                "model": "model-exact",
                "content": [
                    {"type": "text", "text": "harbor"},
                    {"type": "thinking", "thinking": "hidden thought"},
                    {"type": "toolCall", "arguments": {"command": "hidden command"}},
                ],
            },
        },
        {
            "type": "message",
            "id": "abcd0009",
            "message": {"role": "toolResult", "content": [{"type": "text", "text": "hidden tool result"}]},
        },
        {"type": "custom_message", "content": "hidden injected row"},
        {
            "type": "message",
            "id": "abcd9999",
            "message": {"role": "assistant", "timestamp": None, "content": "bad timestamp"},
        },
        {
            "type": "message",
            "id": "abcd0012",
            "message": {"role": "assistant", "timestamp": 1767323041000, "content": "fallback prose"},
        },
    ]


def write_pi_fixture(root):
    return write_jsonl(root / "project" / "2026-01-02_session.jsonl", pi_rows())


def gemini_session():
    return {
        "messages": [
            {
                "type": "user",
                "id": "u-01",
                "timestamp": "2026-01-02T03:04:00.123Z",
                "content": [{"text": "hidden expanded prompt"}],
                "displayContent": [
                    {"text": USER_TEXT},
                    {"inlineData": {"data": "hidden image"}},
                ],
            },
            "bad row",
            {
                "type": "gemini",
                "id": "a-01",
                "timestamp": "2026-01-02T03:04:00.456Z",
                "model": "model-exact",
                "content": "harbor",
                "thoughts": [{"description": "hidden thought"}],
                "toolCalls": [{"args": {"command": "hidden command"}}],
            },
            {"type": "info", "id": "i-01", "content": "hidden status"},
            {"type": "gemini", "id": "bad-time", "timestamp": None, "content": "bad timestamp"},
            {"type": "gemini", "id": "a-02", "timestamp": "2026-01-02T03:04:01Z", "content": "fallback prose"},
        ]
    }


def write_gemini_fixture(root):
    chat = root / "project" / "chats" / "session-harbor.json"
    write_json(chat, gemini_session())
    bad = root / "other" / "chats" / "session-bad.json"
    bad.parent.mkdir(parents=True, exist_ok=True)
    bad.write_text('{"messages":[{"type":"user"', encoding="utf-8")
    write_json(root / "project" / "session-outside.json", {"messages": [{"type": "user", "id": "outside", "content": "not scanned"}]})
    return chat


def lines(proc):
    return proc.stdout.decode().splitlines()


class PiReaderTests(unittest.TestCase):
    def test_records_are_exact_scrubbed_and_malformed_rows_are_counted(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp) / "pi"
            write_pi_fixture(root)

            first = run_reader("pi.py", root)
            records, summary, stderr = parse_reader(first)

            self.assertEqual([
                "project/2026-01-02_session/abcd0010",
                "project/2026-01-02_session/abcd0011",
                "project/2026-01-02_session/abcd0012",
            ], [record["origin_id"] for record in records])
            self.assertEqual(["user", "model-exact", "assistant"], [record["author"] for record in records])
            self.assertEqual([1767323040123000, 1767323040456000, 1767323041000000],
                             [record["time"] for record in records])
            self.assertEqual("password=[REDACTED:assignment] and the lighthouse", records[0]["text"])
            self.assertEqual("harbor", records[1]["text"])
            self.assertEqual("fallback prose", records[2]["text"])
            for record in records:
                self.assertEqual(FIELDS, set(record))
                self.assertEqual("pi", record["origin_system"])
            combined = (first.stdout + first.stderr).decode()
            self.assertNotIn(SECRET, combined)
            for omitted in ("hidden thought", "hidden command", "hidden tool result", "hidden injected row"):
                self.assertNotIn(omitted, combined)

            malformed = [line for line in stderr.splitlines() if line.startswith("malformed:")]
            self.assertEqual(2, len(malformed), stderr)
            self.assertTrue(any("2026-01-02_session.jsonl:3" in line for line in malformed), stderr)
            self.assertTrue(any("2026-01-02_session.jsonl:7" in line for line in malformed), stderr)
            self.assertEqual({"files": 1, "records": 3, "malformed": 2, "cut": 0}, summary)

            second = run_reader("pi.py", root)
            self.assertEqual(first.stdout, second.stdout)

    def test_append_preserves_prefix_and_adds_one_record_with_its_id(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp) / "pi"
            chat = write_pi_fixture(root)
            first = run_reader("pi.py", root)

            row = {
                "type": "message",
                "id": "abcd0013",
                "message": {"role": "assistant", "timestamp": 1767323041789, "model": "model-next", "content": "after append"},
            }
            with chat.open("a", encoding="utf-8") as out:
                out.write(json.dumps(row, separators=(",", ":")) + "\n")
            second = run_reader("pi.py", root)
            self.assertTrue(second.stdout.startswith(first.stdout))
            self.assertEqual(len(lines(first)) + 1, len(lines(second)))
            appended = json.loads(lines(second)[-1])
            self.assertEqual("project/2026-01-02_session/abcd0013", appended["origin_id"])
            self.assertEqual("model-next", appended["author"])

    def test_writer_header_points_to_raw_jsonl_and_rerun_writes_nothing(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp) / "pi"
            write_pi_fixture(root)
            tree = Path(tmp) / "tree"

            reader, first = run_writer("pi.py", root, tree, "pi")
            output = tree / "pi" / "2026-01" / "project" / "2026-01-02_session.md"
            text = output.read_text(encoding="utf-8")
            self.assertIn(f"raw: {root}/project/2026-01-02_session.jsonl\n", text)
            self.assertIn("trace: Match the heading ID to the top-level id of a message row.\n", text)
            self.assertIn("author: Pi labels user messages by role; the role does not identify who sent them. "
                          "Assistant labels use message.model or assistant.\n", text)
            self.assertIn("## 2026-01-02T03:04Z user abcd0010", text)
            self.assertEqual(1, writer_summary(first)["written"])

            second = subprocess.run(
                [sys.executable, str(WRITER), str(tree), "--raw", f"pi={root}"],
                input=reader.stdout,
                capture_output=True,
                check=True,
            )
            self.assertEqual(0, writer_summary(second)["written"])
            self.assertEqual(1, writer_summary(second)["unchanged"])

    def test_symlinked_leaf_and_project_directory_are_not_followed(self):
        with tempfile.TemporaryDirectory() as tmp:
            base = Path(tmp)
            root = base / "pi"
            outside_project = base / "outside-project"
            write_jsonl(outside_project / "2026-01-02_session.jsonl", pi_rows())
            root.mkdir()
            (root / "linked-project").symlink_to(outside_project, target_is_directory=True)
            real = root / "project"
            real.mkdir(parents=True)
            (real / "linked.jsonl").symlink_to(outside_project / "2026-01-02_session.jsonl")

            proc = run_reader("pi.py", root)
            records, summary, _ = parse_reader(proc)
            self.assertEqual([], records)
            self.assertEqual(0, summary["files"])


class GeminiReaderTests(unittest.TestCase):
    def test_records_are_exact_scrubbed_and_malformed_input_is_counted(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp) / "gemini"
            write_gemini_fixture(root)

            first = run_reader("gemini.py", root)
            records, summary, stderr = parse_reader(first)

            self.assertEqual(["project/session-harbor/u-01", "project/session-harbor/a-01", "project/session-harbor/a-02"],
                             [record["origin_id"] for record in records])
            self.assertEqual(["user", "model-exact", "assistant"], [record["author"] for record in records])
            self.assertEqual([1767323040123000, 1767323040456000, 1767323041000000],
                             [record["time"] for record in records])
            self.assertEqual("password=[REDACTED:assignment] and the lighthouse", records[0]["text"])
            self.assertEqual("harbor", records[1]["text"])
            self.assertEqual("fallback prose", records[2]["text"])
            for record in records:
                self.assertEqual(FIELDS, set(record))
                self.assertEqual("gemini-cli", record["origin_system"])
            combined = (first.stdout + first.stderr).decode()
            self.assertNotIn(SECRET, combined)
            for omitted in ("hidden expanded prompt", "hidden image", "hidden thought", "hidden command", "hidden status"):
                self.assertNotIn(omitted, combined)

            malformed = [line for line in stderr.splitlines() if line.startswith("malformed:")]
            self.assertEqual(3, len(malformed), stderr)
            self.assertTrue(any("session-harbor.json:messages[1]" in line for line in malformed), stderr)
            self.assertTrue(any("session-harbor.json:messages[4]" in line for line in malformed), stderr)
            self.assertTrue(any("session-bad.json" in line for line in malformed), stderr)
            self.assertNotIn("session-outside.json", stderr)
            self.assertEqual({"files": 2, "records": 3, "malformed": 3, "cut": 0}, summary)

            second = run_reader("gemini.py", root)
            self.assertEqual(first.stdout, second.stdout)

    def test_append_preserves_prefix_and_adds_one_record_with_its_id(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp) / "gemini"
            chat = write_gemini_fixture(root)
            first = run_reader("gemini.py", root)

            session = gemini_session()
            session["messages"].append({
                "type": "user",
                "id": "u-02",
                "timestamp": "2026-01-02T03:04:02Z",
                "content": ["mixed", {"text": "nondisplay parts"}, {"inlineData": {"data": "hidden image"}}],
            })
            write_json(chat, session)
            second = run_reader("gemini.py", root)
            self.assertTrue(second.stdout.startswith(first.stdout))
            self.assertEqual(len(lines(first)) + 1, len(lines(second)))
            appended = json.loads(lines(second)[-1])
            self.assertEqual("project/session-harbor/u-02", appended["origin_id"])
            self.assertEqual("mixed\nnondisplay parts", appended["text"])

    def test_nondisplay_user_content_accepts_string_and_mixed_list(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp) / "gemini"
            write_json(root / "forms" / "chats" / "session-forms.json", {"messages": [
                {"type": "user", "id": "u-list", "timestamp": "2026-01-02T03:04:00Z", "content": [
                    "first", {"text": "  second  "}, {"text": " third"}, {"thought": True, "text": "hidden thought"}, {"inlineData": {"data": "hidden image"}}
                ]},
                {"type": "user", "id": "u-string", "timestamp": "2026-01-02T03:04:01Z", "content": "string prose"},
            ]})

            proc = run_reader("gemini.py", root)
            records, summary, _ = parse_reader(proc)
            self.assertEqual(["forms/session-forms/u-list", "forms/session-forms/u-string"],
                             [record["origin_id"] for record in records])
            self.assertEqual(["first\n  second  \n third", "string prose"], [record["text"] for record in records])
            self.assertEqual(0, summary["malformed"])


    def test_jsonl_keeps_latest_valid_full_row_and_retains_history(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp) / "gemini"
            rows = [
                {"sessionId": "synthetic", "projectHash": "p"},
                {
                    "type": "user",
                    "id": "user-turn",
                    "timestamp": "2026-01-02T03:04:00Z",
                    "content": [{"text": "original user prompt"}],
                },
                {
                    "type": "gemini",
                    "id": "answer",
                    "timestamp": "2026-01-02T03:04:00Z",
                    "model": "model-exact",
                    "content": "draft answer",
                },
                {"$set": {"lastUpdated": "2026-01-02T03:05:00Z"}},
                '{"type":"gemini"',
                {"$rewindTo": "user-turn"},
                {"$patch": {"removeIds": ["user-turn"], "updates": [{"id": "answer", "content": "context-only patch"}], "orderIds": ["answer"]}},
                {
                    "type": "gemini",
                    "id": "answer",
                    "timestamp": "2026-01-02T03:04:00Z",
                    "model": "model-exact",
                    "content": "final answer",
                    "toolCalls": [{"args": {"command": "hidden command"}}],
                },
                {"type": "gemini", "id": "answer", "timestamp": None, "content": "invalid replacement"},
            ]
            chat = write_jsonl(root / "project" / "chats" / "session-current.jsonl", rows)

            first = run_reader("gemini.py", root)
            records, summary, stderr = parse_reader(first)

            self.assertEqual(["project/session-current/user-turn", "project/session-current/answer"],
                             [record["origin_id"] for record in records])
            self.assertEqual(["original user prompt", "final answer"], [record["text"] for record in records])
            self.assertEqual(["user", "model-exact"], [record["author"] for record in records])
            self.assertEqual({"files": 1, "records": 2, "malformed": 2, "cut": 0}, summary)
            malformed = [line for line in stderr.splitlines() if line.startswith("malformed:")]
            self.assertEqual(2, len(malformed), stderr)
            self.assertTrue(any("session-current.jsonl:5" in line for line in malformed), stderr)
            self.assertTrue(any("session-current.jsonl:9" in line for line in malformed), stderr)
            combined = (first.stdout + first.stderr).decode()
            for omitted in ("draft answer", "context-only patch", "hidden command", "invalid replacement"):
                self.assertNotIn(omitted, combined)

            repeated = run_reader("gemini.py", root)
            self.assertEqual(first.stdout, repeated.stdout)

            row = {"type": "user", "id": "later", "timestamp": "2026-01-02T03:06:00Z", "content": "later prose"}
            with chat.open("a", encoding="utf-8") as out:
                out.write(json.dumps(row, separators=(",", ":")) + "\n")
            appended_run = run_reader("gemini.py", root)
            self.assertTrue(appended_run.stdout.startswith(first.stdout))
            self.assertEqual(len(lines(first)) + 1, len(lines(appended_run)))
            appended = json.loads(lines(appended_run)[-1])
            self.assertEqual("project/session-current/later", appended["origin_id"])


    def test_interrupted_jsonl_migration_preserves_legacy_only_turns(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp) / "gemini"
            first = {"type": "user", "id": "first", "timestamp": "2026-01-02T03:04:00Z", "content": "legacy first"}
            second = {**first, "id": "second", "content": "legacy second"}
            legacy = root / "project/chats/session-partial.json"
            current = legacy.with_suffix(".jsonl")
            write_json(legacy, {"messages": [first, second]})
            old = run_reader("gemini.py", root)
            write_jsonl(current, [{"sessionId": "synthetic"}, {**first, "content": "current first"}])

            combined = run_reader("gemini.py", root)
            records, summary, _ = parse_reader(combined)

            self.assertEqual(["project/session-partial/first", "project/session-partial/second"],
                             [record["origin_id"] for record in records])
            self.assertEqual(["current first", "legacy second"], [record["text"] for record in records])
            self.assertEqual(2, summary["files"])

            tree = Path(tmp) / "tree"
            legacy_only = subprocess.run(
                [sys.executable, str(WRITER), str(tree), "--raw", f"gemini-cli={root}"],
                input=old.stdout,
                capture_output=True,
                check=True,
            )
            self.assertEqual(1, writer_summary(legacy_only)["written"])
            output = tree / "gemini-cli/2026-01/project/session-partial.md"
            markdown = output.read_text(encoding="utf-8")
            self.assertIn(f"raw: {current}\nraw legacy: {legacy}\n", markdown)
            self.assertIn("legacy second", markdown)

            merged = subprocess.run(
                [sys.executable, str(WRITER), str(tree), "--raw", f"gemini-cli={root}"],
                input=combined.stdout,
                capture_output=True,
                check=True,
            )
            self.assertEqual(1, writer_summary(merged)["written"])
            markdown = output.read_text(encoding="utf-8")
            self.assertEqual(2, markdown.count("\n## "))
            self.assertIn("current first", markdown)
            self.assertIn("legacy second", markdown)
            self.assertNotIn("legacy first", markdown)

    def test_jsonl_migration_keeps_session_identity_and_traces_correct_file(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp) / "gemini"
            first_row = {
                "type": "user",
                "id": "turn-id",
                "timestamp": "2026-01-02T03:04:00Z",
                "content": "migrated prose",
            }
            write_json(root / "project" / "chats" / "session-migrated.json", {"messages": [first_row]})
            tree = Path(tmp) / "tree"

            first_reader, first_writer = run_writer("gemini.py", root, tree, "gemini-cli")
            output = tree / "gemini-cli" / "2026-01" / "project" / "session-migrated.md"
            self.assertIn(f"raw: {root}/project/chats/session-migrated.jsonl\n"
                          f"raw legacy: {root}/project/chats/session-migrated.json\n",
                          output.read_text(encoding="utf-8"))
            self.assertEqual(1, writer_summary(first_writer)["written"])

            second_row = {
                "type": "user",
                "id": "new-turn",
                "timestamp": "2026-01-02T03:05:00Z",
                "content": "new prose",
            }
            write_jsonl(root / "project" / "chats" / "session-migrated.jsonl",
                        [{"sessionId": "synthetic"}, first_row, second_row])
            second_reader, second_writer = run_writer("gemini.py", root, tree, "gemini-cli")

            self.assertTrue(second_reader.stdout.startswith(first_reader.stdout))
            records, summary, _ = parse_reader(second_reader)
            self.assertEqual(["project/session-migrated/turn-id", "project/session-migrated/new-turn"],
                             [record["origin_id"] for record in records])
            self.assertEqual(2, summary["files"])
            self.assertEqual(2, summary["records"])
            markdown = list((tree / "gemini-cli").rglob("*.md"))
            self.assertEqual(1, len(markdown))
            text = output.read_text(encoding="utf-8")
            self.assertIn(f"raw: {root}/project/chats/session-migrated.jsonl\n"
                          f"raw legacy: {root}/project/chats/session-migrated.json\n", text)
            self.assertIn("trace: Match the heading ID to the latest valid visible JSONL message row. "
                          "If none, match messages[].id in legacy JSON. Compare the heading time and scrubbed text "
                          "if a source has changed.\n", text)

            rerun = subprocess.run(
                [sys.executable, str(WRITER), str(tree), "--raw", f"gemini-cli={root}"],
                input=second_reader.stdout,
                capture_output=True,
                check=True,
            )
            self.assertEqual(0, writer_summary(rerun)["written"])
            self.assertEqual(1, writer_summary(rerun)["unchanged"])

    def test_writer_header_points_to_raw_json_and_rerun_writes_nothing(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp) / "gemini"
            write_gemini_fixture(root)
            tree = Path(tmp) / "tree"

            reader, first = run_writer("gemini.py", root, tree, "gemini-cli")
            output = tree / "gemini-cli" / "2026-01" / "project" / "session-harbor.md"
            text = output.read_text(encoding="utf-8")
            self.assertIn(f"raw: {root}/project/chats/session-harbor.jsonl\n"
                          f"raw legacy: {root}/project/chats/session-harbor.json\n", text)
            self.assertIn("trace: Match the heading ID to the latest valid visible JSONL message row. "
                          "If none, match messages[].id in legacy JSON. Compare the heading time and scrubbed text "
                          "if a source has changed.\n", text)
            self.assertIn("author: Gemini CLI labels user messages by type; the type does not identify who sent them. "
                          "Assistant labels use model or assistant.\n", text)
            self.assertIn("## 2026-01-02T03:04Z user u-01", text)
            self.assertEqual(1, writer_summary(first)["written"])

            second = subprocess.run(
                [sys.executable, str(WRITER), str(tree), "--raw", f"gemini-cli={root}"],
                input=reader.stdout,
                capture_output=True,
                check=True,
            )
            self.assertEqual(0, writer_summary(second)["written"])
            self.assertEqual(1, writer_summary(second)["unchanged"])

    def test_symlinked_leaf_and_source_directories_are_not_followed(self):
        with tempfile.TemporaryDirectory() as tmp:
            base = Path(tmp)
            root = base / "gemini"
            outside = base / "outside"
            write_json(outside / "chats" / "session-harbor.json", gemini_session())
            root.mkdir()
            (root / "linked-project").symlink_to(outside, target_is_directory=True)
            real = root / "project"
            real.mkdir(parents=True)
            (real / "chats").symlink_to(outside / "chats", target_is_directory=True)
            plain = root / "plain" / "chats"
            plain.mkdir(parents=True)
            (plain / "session-linked.json").symlink_to(outside / "chats" / "session-harbor.json")

            proc = run_reader("gemini.py", root)
            records, summary, _ = parse_reader(proc)
            self.assertEqual([], records)
            self.assertEqual(0, summary["files"])


if __name__ == "__main__":
    unittest.main()
