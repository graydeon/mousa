#!/usr/bin/env python3
import json
import re
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

import fake_secrets

HERE = Path(__file__).resolve().parent
WRITER = HERE / "session_files.py"
STAMP = "2026-11-02T10:00:05.250Z"
TS_USER = 1793613600000000
TS_STAMP = 1793613605250000
SECRET = fake_secrets.PASSWORD
RECORD_FIELDS = {"text", "path", "time", "author", "origin_system", "origin_id"}


def run_reader(reader, root):
    return subprocess.run([sys.executable, str(HERE / reader), "--root", str(root)], capture_output=True, check=True)


def parse_reader(proc):
    stdout = proc.stdout.decode()
    stderr = proc.stderr.decode()
    records = [json.loads(line) for line in stdout.splitlines()]
    stderr_lines = stderr.strip().splitlines()
    summary = json.loads(stderr_lines[-1]) if stderr_lines else {}
    return records, summary, stderr


def write_json(path, value):
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(json.dumps(value, ensure_ascii=False, separators=(",", ":")), encoding="utf-8")


def devin_transcript(agent_model="model-default"):
    return {
        "agent": {"model_name": agent_model},
        "steps": [
            {
                "source": "user",
                "step_id": 0,
                "timestamp": "2026-11-02T10:00:00Z",
                "message": f"password={SECRET} and the lighthouse",
            },
            "<malformed step>",
            {
                "source": "agent",
                "step_id": 3,
                "timestamp": STAMP,
                "message": "the harbor",
                "model_name": "model-exact",
                "tool_calls": [{"name": "lookup", "arguments": {"query": "harbor"}}],
                "observation": "ignore this",
            },
            {"source": "agent", "step_id": 4, "timestamp": STAMP, "message": "session model"},
            {"source": "system", "step_id": 5, "message": "injected context"},
        ],
    }


def write_devin_fixture(root, transcript=None):
    root.mkdir(parents=True, exist_ok=True)
    (root / "aa.json").write_bytes(b'{"agent":{"model_name":"cut off"')
    write_json(root / "sess.json", transcript if transcript is not None else devin_transcript())
    return root / "sess.json"


def grok_rows():
    return [
        {"type": "system", "content": "injected context"},
        {
            "type": "user",
            "content": [
                {"type": "text", "text": "<user_info>injected context</user_info>"},
                {"type": "text", "text": f"<user_query>password={SECRET} and the lighthouse</user_query>"},
            ],
        },
        '{"type":"user","content":[',
        {
            "type": "user",
            "synthetic_reason": "system_reminder",
            "content": [{"type": "text", "text": "injected reminder"}],
        },
        {
            "type": "assistant",
            "model_id": "model-exact",
            "content": "the harbor",
            "tool_calls": [{"name": "lookup", "arguments": {"query": "harbor"}}],
        },
        {"type": "tool_result", "content": "ignore this"},
    ]


def write_jsonl(path, rows):
    path.parent.mkdir(parents=True, exist_ok=True)
    with path.open("w", encoding="utf-8") as out:
        for row in rows:
            if isinstance(row, str):
                out.write(row)
            else:
                out.write(json.dumps(row, ensure_ascii=False, separators=(",", ":")))
            out.write("\n")
    return path


def write_grok_fixture(root, rel="project%2Fname/session", rows=None, summary=True):
    chat = write_jsonl(root / rel / "chat_history.jsonl", rows if rows is not None else grok_rows())
    if summary:
        write_json(chat.with_name("summary.json"), {"created_at": "2026-11-02T10:00:00Z"})
    return chat


def run_writer(reader, root, tree, system):
    proc = run_reader(reader, root)
    return proc, subprocess.run(
        [sys.executable, str(WRITER), str(tree), "--raw", f"{system}={root}"],
        input=proc.stdout,
        capture_output=True,
        check=True,
    )


def writer_summary(proc):
    return json.loads(proc.stderr.decode().strip().splitlines()[-1])


class DevinReaderTests(unittest.TestCase):
    def test_records_are_exact_scrubbed_and_malformed_input_is_counted(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp) / "devin"
            write_devin_fixture(root)

            first = run_reader("devin.py", root)
            records, summary, stderr = parse_reader(first)

            self.assertEqual(["transcripts/sess/S0", "transcripts/sess/S3", "transcripts/sess/S4"],
                             [record["origin_id"] for record in records])
            self.assertEqual(["user", "model-exact", "model-default"], [record["author"] for record in records])
            self.assertEqual([TS_USER, TS_STAMP, TS_STAMP], [record["time"] for record in records])
            self.assertEqual("password=[REDACTED:assignment] and the lighthouse", records[0]["text"])
            self.assertEqual("the harbor", records[1]["text"])
            self.assertEqual("session model", records[2]["text"])
            for record in records:
                self.assertEqual(RECORD_FIELDS, set(record))
                self.assertEqual("devin", record["origin_system"])
            combined = (first.stdout + first.stderr).decode()
            self.assertNotIn(SECRET, combined)
            for omitted in ("ignore this", "tool_calls", "observation", "injected context"):
                self.assertNotIn(omitted, combined)

            malformed = [line for line in stderr.splitlines() if line.startswith("malformed:")]
            self.assertEqual(2, len(malformed), stderr)
            self.assertTrue(any("aa.json" in line for line in malformed), stderr)
            self.assertTrue(any("sess.json:steps[1]" in line for line in malformed), stderr)
            self.assertNotIn("malformed step", "\n".join(malformed))
            self.assertNotIn("lighthouse", "\n".join(malformed))
            self.assertEqual({"files": 2, "records": 3, "malformed": 2, "cut": 0}, summary)

            second = run_reader("devin.py", root)
            self.assertEqual(first.stdout, second.stdout)

    def test_append_preserves_prefix_and_missing_models_fall_back_to_assistant(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp) / "devin"
            root.mkdir()
            path = root / "sess.json"
            transcript = devin_transcript()
            write_json(path, transcript)
            first = run_reader("devin.py", root)

            transcript["steps"].append(
                {"source": "agent", "step_id": 6, "timestamp": STAMP, "message": "after append", "model_name": "model-next"}
            )
            write_json(path, transcript)
            second = run_reader("devin.py", root)
            self.assertTrue(second.stdout.startswith(first.stdout))
            appended = [json.loads(line) for line in second.stdout.decode().splitlines()][-1]
            self.assertEqual("transcripts/sess/S6", appended["origin_id"])
            self.assertEqual("model-next", appended["author"])

            write_json(root / "fallback.json", {"agent": {}, "steps": [
                {"source": "agent", "step_id": 1, "timestamp": STAMP, "message": "no model recorded"}
            ]})
            third = run_reader("devin.py", root)
            fallback = [json.loads(line) for line in third.stdout.decode().splitlines()
                        if json.loads(line)["origin_id"] == "transcripts/fallback/S1"]
            self.assertEqual("assistant", fallback[0]["author"])

    def test_writer_header_points_to_raw_json_and_step_id(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp) / "devin"
            root.mkdir()
            write_json(root / "sess.json", devin_transcript())
            tree = Path(tmp) / "tree"

            _, result = run_writer("devin.py", root, tree, "devin")

            output = tree / "devin" / "2026-11" / "transcripts" / "sess.md"
            text = output.read_text(encoding="utf-8")
            self.assertIn(f"raw: {root}/sess.json\n", text)
            self.assertIn("trace: For heading S<n>, find n in steps[].step_id.\n", text)
            self.assertIn("## 2026-11-02T10:00Z user S0", text)
            self.assertEqual(1, writer_summary(result)["written"])

    def test_same_step_id_replaces_text(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp) / "devin"
            root.mkdir()
            path = root / "sess.json"
            transcript = devin_transcript()
            write_json(path, transcript)
            tree = Path(tmp) / "tree"
            run_writer("devin.py", root, tree, "devin")
            output = tree / "devin" / "2026-11" / "transcripts" / "sess.md"

            transcript["steps"][0]["message"] = "a rewritten lighthouse note"
            write_json(path, transcript)
            _, result = run_writer("devin.py", root, tree, "devin")

            text = output.read_text(encoding="utf-8")
            self.assertIn(" user S0\n\na rewritten lighthouse note\n", text)
            self.assertNotIn("and the lighthouse", text)
            self.assertNotIn("password=", text)
            self.assertEqual(1, writer_summary(result)["written"])

    def test_rewritten_step_ids_keep_prior_turns_and_append(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp) / "devin"
            root.mkdir()
            path = root / "sess.json"
            repeat = "repeat question"
            transcript = {
                "agent": {"model_name": "model-default"},
                "steps": [
                    {"source": "user", "step_id": 1, "timestamp": "2026-11-02T10:00:00Z", "message": "old unavailable user"},
                    {"source": "user", "step_id": 2, "timestamp": STAMP, "message": repeat},
                    {"source": "agent", "step_id": 3, "timestamp": STAMP, "message": "old unavailable prose"},
                    {"source": "agent", "step_id": 4, "timestamp": STAMP, "message": "overlap answer", "model_name": "model-exact"},
                ],
            }
            write_json(path, transcript)
            tree = Path(tmp) / "tree"
            run_writer("devin.py", root, tree, "devin")
            output = tree / "devin" / "2026-11" / "transcripts" / "sess.md"

            transcript["steps"] = [
                {"source": "system", "step_id": 9, "timestamp": STAMP, "message": "old unavailable user\n\nold unavailable prose"},
                {"source": "user", "step_id": 10, "timestamp": STAMP, "message": repeat},
                {"source": "agent", "step_id": 12, "timestamp": STAMP, "message": "overlap answer", "model_name": "model-exact"},
                {"source": "agent", "step_id": 14, "timestamp": STAMP, "message": "fresh reply", "model_name": "model-exact"},
            ]
            write_json(path, transcript)
            reader, first = run_writer("devin.py", root, tree, "devin")
            text = output.read_text(encoding="utf-8")
            self.assertIn("trace: A missing step_id is a historical turn kept after the transcript rewrote its steps.\n", text)
            self.assertIn(" user S1\n\nold unavailable user\n", text)
            self.assertIn(" model-default S3\n\nold unavailable prose\n", text)
            self.assertIn(" user S2\n\nrepeat question\n", text)
            self.assertIn(" model-exact S4\n\noverlap answer\n", text)
            self.assertEqual(1, text.count(repeat))
            self.assertEqual(1, text.count("overlap answer"))
            self.assertNotIn(" S10\n", text)
            self.assertNotIn(" S12\n", text)
            self.assertIn(" model-exact S14\n\nfresh reply\n", text)
            self.assertEqual(1, writer_summary(first)["written"])

            second = subprocess.run(
                [sys.executable, str(WRITER), str(tree), "--raw", f"devin={root}"],
                input=reader.stdout,
                capture_output=True,
                check=True,
            )
            self.assertEqual(0, writer_summary(second)["written"])
            self.assertEqual(1, writer_summary(second)["unchanged"])

            transcript["steps"] = [
                {"source": "user", "step_id": 20, "timestamp": STAMP, "message": repeat},
                {"source": "agent", "step_id": 21, "timestamp": STAMP, "message": "overlap answer", "model_name": "model-exact"},
                {"source": "agent", "step_id": 22, "timestamp": STAMP, "message": "fresh reply", "model_name": "model-exact"},
                {"source": "user", "step_id": 23, "timestamp": STAMP, "message": "after second rewrite"},
            ]
            write_json(path, transcript)
            _, third = run_writer("devin.py", root, tree, "devin")
            text = output.read_text(encoding="utf-8")
            for heading in ("user S1", "user S2", "model-default S3", "model-exact S4", "model-exact S14"):
                self.assertIn(heading, text)
            self.assertEqual(1, text.count("fresh reply"))
            self.assertIn(" user S23\n\nafter second rewrite\n", text)
            self.assertNotIn(" S20\n", text)
            self.assertEqual(1, writer_summary(third)["written"])

            transcript["steps"] = transcript["steps"][:-1]
            write_json(path, transcript)
            kept_reader = run_reader("devin.py", root)
            kept = subprocess.run(
                [sys.executable, str(WRITER), str(tree), "--raw", f"devin={root}"],
                input=kept_reader.stdout,
                capture_output=True,
                check=True,
            )
            self.assertIn("after second rewrite", output.read_text(encoding="utf-8"))
            self.assertEqual(0, kept.returncode)

            replaced = subprocess.run(
                [sys.executable, str(WRITER), str(tree), "--allow-fewer", "--raw", f"devin={root}"],
                input=kept_reader.stdout,
                capture_output=True,
                check=True,
            )
            text = output.read_text(encoding="utf-8")
            self.assertNotIn("after second rewrite", text)
            self.assertNotIn(" user S1\n", text)
            self.assertIn("fresh reply", text)
            self.assertEqual(1, writer_summary(replaced)["written"])


class GrokReaderTests(unittest.TestCase):
    def test_records_are_exact_scrubbed_and_rows_are_filtered(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp) / "grok"
            write_grok_fixture(root)

            first = run_reader("grok.py", root)
            records, summary, stderr = parse_reader(first)

            self.assertEqual(["sessions/project%2Fname/session/L2", "sessions/project%2Fname/session/L5"],
                             [record["origin_id"] for record in records])
            self.assertEqual(["user", "model-exact"], [record["author"] for record in records])
            self.assertEqual([TS_USER, TS_USER], [record["time"] for record in records])
            self.assertEqual("password=[REDACTED:assignment] and the lighthouse", records[0]["text"])
            self.assertEqual("the harbor", records[1]["text"])
            for record in records:
                self.assertEqual(RECORD_FIELDS, set(record))
                self.assertEqual("grok-build", record["origin_system"])
            combined = (first.stdout + first.stderr).decode()
            self.assertNotIn(SECRET, combined)
            for omitted in ("injected context", "injected reminder", "ignore this", "tool_calls"):
                self.assertNotIn(omitted, combined)

            malformed = [line for line in stderr.splitlines() if line.startswith("malformed:")]
            self.assertEqual(1, len(malformed), stderr)
            self.assertIn("project%2Fname/session/chat_history.jsonl:3", malformed[0])
            self.assertNotIn("lighthouse", malformed[0])
            self.assertEqual({"files": 1, "records": 2, "malformed": 1, "cut": 0}, summary)

            second = run_reader("grok.py", root)
            self.assertEqual(first.stdout, second.stdout)

    def test_append_preserves_prefix_and_missing_model_falls_back_to_assistant(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp) / "grok"
            chat = write_grok_fixture(root)
            first = run_reader("grok.py", root)

            with chat.open("a", encoding="utf-8") as out:
                out.write(json.dumps({"type": "assistant", "content": "after append"}, separators=(",", ":")) + "\n")
            second = run_reader("grok.py", root)
            self.assertTrue(second.stdout.startswith(first.stdout))
            records = [json.loads(line) for line in second.stdout.decode().splitlines()]
            self.assertEqual("sessions/project%2Fname/session/L7", records[-1]["origin_id"])
            self.assertEqual("assistant", records[-1]["author"])
            self.assertEqual(TS_USER, records[-1]["time"])

    def test_missing_summary_in_flat_session_uses_positive_placeholder_time(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp) / "grok"
            write_grok_fixture(
                root,
                rel="flat",
                rows=[
                    {"type": "system", "content": "injected context"},
                    {"type": "user", "content": [{"type": "text", "text": "the lighthouse"}]},
                ],
                summary=False,
            )

            proc = run_reader("grok.py", root)
            records, summary, _ = parse_reader(proc)
            self.assertEqual(["sessions/flat/L2"], [record["origin_id"] for record in records])
            self.assertEqual([1], [record["time"] for record in records])
            self.assertEqual(0, summary["malformed"])

    def test_invalid_row_shapes_are_malformed_and_later_rows_continue(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp) / "grok"
            write_grok_fixture(root, rows=[
                ["not", "an", "object"],
                "not an object",
                {"type": "user", "content": "not a block list"},
                {"type": "user", "content": [{"type": "text", "text": "the lighthouse"}]},
            ])

            proc = run_reader("grok.py", root)
            records, summary, stderr = parse_reader(proc)
            self.assertEqual(["sessions/project%2Fname/session/L4"], [record["origin_id"] for record in records])
            self.assertEqual(3, summary["malformed"])
            self.assertEqual(3, len([line for line in stderr.splitlines() if line.startswith("malformed:")]))

    def test_symlinked_chat_history_is_not_followed(self):
        with tempfile.TemporaryDirectory() as tmp:
            base = Path(tmp)
            root = base / "grok"
            outside = write_jsonl(base / "outside.jsonl", [
                {"type": "user", "content": [{"type": "text", "text": "the lighthouse"}]}
            ])
            linked = root / "linked"
            linked.mkdir(parents=True)
            (linked / "chat_history.jsonl").symlink_to(outside)

            proc = run_reader("grok.py", root)
            records, summary, _ = parse_reader(proc)
            self.assertEqual([], records)
            self.assertEqual(0, summary["files"])

    def test_writer_header_trace_time_and_unchanged_rerun(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp) / "grok"
            write_grok_fixture(root)
            tree = Path(tmp) / "tree"

            reader, first = run_writer("grok.py", root, tree, "grok-build")
            output = tree / "grok-build" / "2026-11" / "sessions" / "project%2Fname" / "session.md"
            text = output.read_text(encoding="utf-8")
            self.assertIn(f"raw: {root}/project%2Fname/session/chat_history.jsonl\n", text)
            self.assertIn("trace: L<n> is physical line n; use sed -n '<n>p'.\n", text)
            self.assertIn("time: Grok Build has no per-message time.", text)
            self.assertIn("## 2026-11-02T10:00Z user L2", text)
            self.assertEqual(1, writer_summary(first)["written"])

            second = subprocess.run(
                [sys.executable, str(WRITER), str(tree), "--raw", f"grok-build={root}"],
                input=reader.stdout,
                capture_output=True,
                check=True,
            )
            self.assertEqual(0, writer_summary(second)["written"])
            self.assertEqual(1, writer_summary(second)["unchanged"])


    def test_compacted_updates_preserve_legacy_and_append_only_ids(self):
        def update(kind, text=None, content_type="text"):
            content = {"type": content_type}
            if text is not None:
                content["text"] = text
            return {"method": "session/update", "params": {"update": {"sessionUpdate": kind, "content": content}}}

        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp) / "grok"
            repeat = "repeat question"
            rows = [
                {"type": "system", "content": "injected context"},
                {"type": "user", "content": [{"type": "text", "text": "old unavailable user"}]},
                {"type": "user", "content": [{"type": "text", "text": repeat}]},
                {"type": "assistant", "content": "old unavailable prose"},
                {"type": "assistant", "content": "overlap answer"},
            ]
            chat = write_grok_fixture(root, rows=rows)
            tree = Path(tmp) / "tree"

            run_writer("grok.py", root, tree, "grok-build")
            output = tree / "grok-build" / "2026-11" / "sessions" / "project%2Fname" / "session.md"
            text = output.read_text(encoding="utf-8")
            self.assertIn(" user L3", text)
            output.write_text(text.replace(" assistant L4", " assistant R4", 1), encoding="utf-8")

            write_jsonl(chat, [
                {"type": "system", "content": "compacted synthetic row"},
                {"type": "assistant", "content": "physically shifted row"},
            ])
            checkpoints = chat.parent / "compaction_checkpoints"
            checkpoints.mkdir()
            write_json(checkpoints / "checkpoint.json", {})
            updates_path = chat.with_name("updates.jsonl")
            updates = [
                {"method": "session/init", "params": {}},
                update("user_message_chunk", repeat),
                update("agent_message_chunk", "overlap answer"),
                update("agent_message_chunk", repeat),
                update("user_message_chunk", repeat),
                update("agent_thought_chunk", "hidden thought"),
                update("user_message_chunk", content_type="image"),
                update("agent_message_chunk", "fresh compacted reply"),
            ]
            write_jsonl(updates_path, updates)

            reader, first = run_writer("grok.py", root, tree, "grok-build")
            records = [json.loads(line) for line in reader.stdout.decode().splitlines()]
            self.assertIn("sessions/project%2Fname/session/U2", [record["origin_id"] for record in records])
            text = output.read_text(encoding="utf-8")
            self.assertIn(f"raw: {root}/project%2Fname/session/chat_history.jsonl\n", text)
            self.assertIn(f"raw updates: {root}/project%2Fname/session/updates.jsonl\n", text)
            self.assertIn("trace: U<n> is physical line n in updates.jsonl.\n", text)
            self.assertIn("old L<n>, R<n> and C<n>T<n> IDs refer to historical chat rows or segments", text)
            self.assertIn(" user L2\n\nold unavailable user\n", text)
            self.assertIn(" assistant R4\n\nold unavailable prose\n", text)
            self.assertEqual(1, text.count("overlap answer"))
            self.assertNotIn(" user U2\n", text)
            self.assertNotIn(" assistant U3\n", text)
            user_repeat = re.findall(r"^## \S+ user (\S+)\n\nrepeat question\n", text, re.MULTILINE)
            assistant_repeat = re.findall(r"^## \S+ assistant (\S+)\n\nrepeat question\n", text, re.MULTILINE)
            self.assertEqual(["L3", "U5"], user_repeat)
            self.assertEqual(["U4"], assistant_repeat)
            self.assertIn(" assistant U8\n\nfresh compacted reply\n", text)
            self.assertEqual(1, writer_summary(first)["written"])

            second = subprocess.run(
                [sys.executable, str(WRITER), str(tree), "--raw", f"grok-build={root}"],
                input=reader.stdout,
                capture_output=True,
                check=True,
            )
            self.assertEqual(0, writer_summary(second)["written"])
            self.assertEqual(1, writer_summary(second)["unchanged"])

            with updates_path.open("a", encoding="utf-8") as out:
                out.write(json.dumps(update("agent_message_chunk", "after second rewrite"), separators=(",", ":")) + "\n")
            write_jsonl(chat, [
                {"type": "system", "content": "second physically rewritten chat"},
                {"type": "assistant", "content": "different physical rows"},
            ])
            reader, third = run_writer("grok.py", root, tree, "grok-build")
            text = output.read_text(encoding="utf-8")
            for heading in ("user L2", "user L3", "assistant R4", "assistant L5",
                            "assistant U4", "user U5", "assistant U8", "assistant U9"):
                self.assertIn(heading, text)
            self.assertIn("after second rewrite", text)
            self.assertEqual(1, writer_summary(third)["written"])

            updates_path.write_text("".join(updates_path.read_text(encoding="utf-8").splitlines(keepends=True)[:-1]),
                                    encoding="utf-8")
            shrunk_reader = run_reader("grok.py", root)
            shrunk = subprocess.run(
                [sys.executable, str(WRITER), str(tree), "--raw", f"grok-build={root}"],
                input=shrunk_reader.stdout,
                capture_output=True,
            )
            self.assertEqual(1, shrunk.returncode)
            self.assertIn("kept ", shrunk.stderr.decode())
            self.assertIn(" assistant U9\n\nafter second rewrite\n", output.read_text(encoding="utf-8"))


if __name__ == "__main__":
    unittest.main()
