#!/usr/bin/env python3
import json
import os
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

import fake_secrets
from common import tool_call_text

HERE = Path(__file__).resolve().parent
REPO_ROOT = HERE.parents[1]
ADAPTER = HERE / "claude_code.py"
SYNC_BATCHES = HERE / "sync_batches.py"
RECORD_FIELDS = {"text", "path", "time", "author", "origin_system", "origin_id"}

TS_USER = 1793613600000000
TS_ASSISTANT = 1793613605250000
TS_FOLLOW_UP = 1793613607000000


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


def small_session_rows():
    return [
        user_line("u-1", "2026-11-02T10:00:00.000Z", "Where does the ferry schedule live?"),
        assistant_line(
            "a-1",
            "2026-11-02T10:00:05.250Z",
            [
                {"type": "text", "text": "It lives in the harbor notes."},
                {"type": "text", "text": "The tide table is beside it."},
                {"type": "tool_use", "id": "toolu_1", "name": "Bash", "input": {"command": "ls harbor"}},
            ],
        ),
        user_line(
            "u-2",
            "2026-11-02T10:00:06.000Z",
            [{"type": "tool_result", "tool_use_id": "toolu_1", "content": "notes.md"}],
        ),
        user_line("u-meta", "2026-11-02T10:00:06.500Z", "metadata text", isMeta=True),
        user_line("u-compact", "2026-11-02T10:00:06.750Z", "earlier text repeated", isCompactSummary=True),
        user_line(
            "u-3",
            "2026-11-02T10:00:07.000Z",
            [
                {"type": "text", "text": "Follow-up one."},
                {"type": "text", "text": "Follow-up two."},
            ],
        ),
    ]


def run_adapter(root, *args):
    proc = subprocess.run(
        [sys.executable, str(ADAPTER), str(root), *args],
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
    )
    records = [json.loads(line) for line in proc.stdout.splitlines()]
    summary = None
    stderr_lines = proc.stderr.strip().splitlines()
    if stderr_lines:
        try:
            summary = json.loads(stderr_lines[-1])
        except json.JSONDecodeError:
            pass
    return proc, records, summary


def expect_record(text, rel, origin, time, author):
    return {
        "text": text,
        "path": "claude-code/" + rel + "/" + origin,
        "time": time,
        "author": author,
        "origin_system": "claude-code",
        "origin_id": rel + "/" + origin,
    }


class ClaudeCodeAdapterTests(unittest.TestCase):
    def assert_record_shape(self, record):
        self.assertEqual(RECORD_FIELDS, set(record))

    def test_exact_records_and_tool_call_switch(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp) / "sessions"
            write_jsonl(root, "proj-a/sess-1", small_session_rows())

            proc, records, summary = run_adapter(root)
            self.assertEqual(0, proc.returncode, proc.stderr.decode("utf-8", "replace"))
            expected = [
                expect_record(
                    "Where does the ferry schedule live?",
                    "proj-a/sess-1",
                    "u-1",
                    TS_USER,
                    "user",
                ),
                expect_record(
                    "It lives in the harbor notes.\n\nThe tide table is beside it.",
                    "proj-a/sess-1",
                    "a-1",
                    TS_ASSISTANT,
                    "model-a",
                ),
                expect_record(
                    "Follow-up one.\n\nFollow-up two.",
                    "proj-a/sess-1",
                    "u-3",
                    TS_FOLLOW_UP,
                    "user",
                ),
            ]
            self.assertEqual(expected, records)
            for record in records:
                self.assert_record_shape(record)
            self.assertNotIn("toolu_1", [record["origin_id"].rsplit("/", 1)[-1] for record in records])
            self.assertEqual(3, summary["records"])

            proc, records, summary = run_adapter(root, "--tool-calls")
            self.assertEqual(0, proc.returncode, proc.stderr.decode("utf-8", "replace"))
            tool_record = expect_record("Bash: ls harbor", "proj-a/sess-1", "toolu_1", TS_ASSISTANT, "model-a")
            self.assertEqual(4, len(records))
            self.assertIn(tool_record, records)
            self.assertEqual(expected, [record for record in records if record != tool_record])
            self.assertEqual(4, summary["records"])

    def test_author_says_who_produced_each_line(self):
        # Field markers win over the leading tag; the tag is used only when a line has neither field.
        rows = [
            user_line("typed", "2026-11-02T10:00:00.000Z", "A typed question.", turnOrigin="human"),
            user_line("reminder-then-typed", "2026-11-02T10:00:01.000Z",
                      "<system-reminder>context</system-reminder> A typed question.", turnOrigin="human"),
            user_line("notified", "2026-11-02T10:00:02.000Z", "<task-notification>done</task-notification>",
                      turnOrigin="task_notification", promptSource="system"),
            user_line("injected", "2026-11-02T10:00:03.000Z", "Plain injected text.", promptSource="system"),
            user_line("program", "2026-11-02T10:00:04.000Z", "Sent by a program.", turnOrigin="sdk"),
            user_line("old-reminder", "2026-11-02T10:00:05.000Z", "<system-reminder>context</system-reminder>"),
            user_line("old-command", "2026-11-02T10:00:06.000Z", "<command-name>/review</command-name>"),
            user_line("delegated", "2026-11-02T10:00:07.000Z", "Survey the parser.", isSidechain=True),
            assistant_line("made-up", "2026-11-02T10:00:08.000Z", [{"type": "text", "text": "API error."}]),
            assistant_line("no-model", "2026-11-02T10:00:09.000Z", [{"type": "text", "text": "Answer."}]),
        ]
        rows[-2]["message"]["model"] = "<synthetic>"
        del rows[-1]["message"]["model"]
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp) / "sessions"
            write_jsonl(root, "proj-a/sess-1", rows)
            proc, records, _ = run_adapter(root)
            self.assertEqual(0, proc.returncode, proc.stderr.decode("utf-8", "replace"))
            authors = {record["origin_id"].rsplit("/", 1)[-1]: record["author"] for record in records}
            self.assertEqual({
                "typed": "user",
                "reminder-then-typed": "user",
                "notified": "harness:task-notification",
                "injected": "harness:system",
                "program": "sdk",
                "old-reminder": "harness:system-reminder",
                "old-command": "user",
                "delegated": "parent-agent",
                "made-up": "harness:synthetic",
                "no-model": "assistant",
            }, authors)

    def test_two_runs_are_byte_identical(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp) / "sessions"
            write_jsonl(root, "proj-a/sess-1", small_session_rows())
            first, first_records, _ = run_adapter(root)
            second, second_records, _ = run_adapter(root)
            self.assertEqual(0, first.returncode, first.stderr.decode("utf-8", "replace"))
            self.assertEqual(0, second.returncode, second.stderr.decode("utf-8", "replace"))
            self.assertTrue(first_records)
            self.assertTrue(second_records)
            self.assertEqual(first.stdout, second.stdout)

    def test_grown_session_appends_only_new_records(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp) / "sessions"
            session = write_jsonl(root, "proj-a/sess-1", small_session_rows()[:1])
            first, first_records, _ = run_adapter(root)
            self.assertEqual(0, first.returncode, first.stderr.decode("utf-8", "replace"))

            append_jsonl(session, [user_line("u-2", "2026-11-02T10:00:06.000Z", "A new question.")])
            second, second_records, _ = run_adapter(root)
            self.assertEqual(0, second.returncode, second.stderr.decode("utf-8", "replace"))
            self.assertTrue(second.stdout.startswith(first.stdout))
            self.assertEqual(len(first_records) + 1, len(second_records))
            self.assertEqual(first_records, second_records[: len(first_records)])
            self.assertEqual(["proj-a/sess-1/u-2"], [record["origin_id"] for record in second_records[len(first_records) :]])

    def test_subagent_file_gets_subagent_relative_identity(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp) / "sessions"
            write_jsonl(root, "proj/sess/subagents/agent-x", [user_line("u-1", "2026-11-02T10:00:00.000Z", "Subagent question.")])
            proc, records, _ = run_adapter(root)
            self.assertEqual(0, proc.returncode, proc.stderr.decode("utf-8", "replace"))
            self.assertEqual("proj/sess/subagents/agent-x/u-1", records[0]["origin_id"])
            self.assertEqual("claude-code/proj/sess/subagents/agent-x/u-1", records[0]["path"])

    def test_oversize_record_is_cut_to_one_mib(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp) / "sessions"
            large_text = "x" * (2 * 1024 * 1024)
            write_jsonl(root, "proj-a/sess-1", [user_line("u-large", "2026-11-02T10:00:00.000Z", large_text)])
            proc, records, summary = run_adapter(root)
            self.assertEqual(0, proc.returncode, proc.stderr.decode("utf-8", "replace"))
            self.assertEqual(1, len(records))
            lines = proc.stdout.splitlines()
            self.assertEqual(1, len(lines))
            self.assertLessEqual(len(lines[0]), 1_048_576)
            self.assertEqual("proj-a/sess-1/u-large", records[0]["origin_id"])
            self.assertRegex(records[0]["text"][-200:], r"\[cut by adapter:.*\]$")
            self.assertEqual(1, summary["cut"])

    def test_synthetic_credentials_never_reach_stdout(self):
        key_body = "ZmFrZS1wcml2YXRlLWtleS1ibG9jaw==\n" * 4
        secrets = [
            fake_secrets.ANTHROPIC,
            fake_secrets.GITHUB,
            fake_secrets.AWS,
            fake_secrets.BEARER,
            fake_secrets.PASSWORD,
            key_body,
        ]
        secret_text = "\n".join(
            [
                secrets[0],
                secrets[1],
                secrets[2],
                "Authorization: Bearer " + secrets[3],
                "password=" + secrets[4],
                "-----BEGIN RSA PRIVATE KEY-----\n" + key_body + "-----END RSA PRIVATE KEY-----",
            ]
        )
        rows = [
            user_line("u-secret", "2026-11-02T10:00:00.000Z", secret_text),
            assistant_line(
                "a-secret",
                "2026-11-02T10:00:05.250Z",
                [
                    {"type": "text", "text": secret_text},
                    {
                        "type": "tool_use",
                        "id": "toolu_secret",
                        "name": "Bash",
                        "input": {"command": "echo " + secrets[0] + " password=" + secrets[4]},
                    },
                ],
            ),
        ]
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp) / "sessions"
            write_jsonl(root, "proj-a/sess-1", rows)
            proc, records, _ = run_adapter(root, "--tool-calls")
            self.assertEqual(0, proc.returncode, proc.stderr.decode("utf-8", "replace"))
            self.assertEqual(3, len(records))
            stdout = proc.stdout.decode("utf-8")
            for secret in secrets:
                self.assertNotIn(secret, stdout)
            self.assertIn("[REDACTED:", stdout)

    def test_a_long_private_key_in_a_tool_call_leaves_nothing(self):
        lines = [f"ab/{n:02}" + "cd/ef+gh" * 7 for n in range(20)]  # made up
        key = "\n".join(["-----BEGIN PRIVATE KEY-----", *lines, "-----END PRIVATE KEY-----"])
        text = tool_call_text("Bash", {"command": f"cat > k.pem <<EOF\n{key}\nEOF"})
        self.assertEqual("Bash: cat > k.pem <<EOF [REDACTED:private-key] EOF", text)

    def test_malformed_line_is_reported_and_reading_continues(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp) / "sessions"
            write_jsonl(
                root,
                "proj-a/sess-1",
                [
                    user_line("u-1", "2026-11-02T10:00:00.000Z", "Before."),
                    "{not valid json",
                    user_line("u-2", "2026-11-02T10:00:06.000Z", "After."),
                ],
            )
            proc, records, summary = run_adapter(root)
            self.assertEqual(0, proc.returncode, proc.stderr.decode("utf-8", "replace"))
            stderr = proc.stderr.decode("utf-8", "replace")
            self.assertIn("malformed: proj-a/sess-1.jsonl:2", stderr)
            self.assertEqual(1, summary["malformed"])
            self.assertEqual(["proj-a/sess-1/u-1", "proj-a/sess-1/u-2"], [record["origin_id"] for record in records])


class ClaudeCodeEndToEndTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.hold_tmp = None
        if os.environ.get("MOUSA"):
            cls.mousa = os.environ["MOUSA"]
            return
        cls.hold_tmp = tempfile.TemporaryDirectory()
        cls.mousa = str(Path(cls.hold_tmp.name) / "mousa")
        subprocess.run(
            ["go", "build", "-o", cls.mousa, "./cmd/mousa"],
            cwd=REPO_ROOT,
            check=True,
        )

    @classmethod
    def tearDownClass(cls):
        if cls.hold_tmp is not None:
            cls.hold_tmp.cleanup()

    def sync_tree(self, root, store):
        adapter, records, _ = run_adapter(root)
        self.assertEqual(0, adapter.returncode, adapter.stderr.decode("utf-8", "replace"))
        proc = subprocess.run(
            [
                sys.executable,
                str(SYNC_BATCHES),
                "--",
                self.mousa,
                "-store",
                str(store),
                "sync",
                "--source",
                "sessions",
            ],
            input=adapter.stdout,
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
        )
        self.assertEqual(0, proc.returncode, proc.stderr.decode("utf-8", "replace"))
        return json.loads(proc.stdout), len(records)

    def test_unchanged_session_synced_twice_writes_nothing(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp) / "sessions"
            store = Path(tmp) / "s.sqlite"
            write_jsonl(root, "proj-a/sess-1", small_session_rows())
            first, count = self.sync_tree(root, store)
            self.assertEqual(count, first["added"])
            second, _ = self.sync_tree(root, store)
            self.assertEqual(0, second["added"])
            self.assertEqual(0, second["updated"])
            self.assertEqual(count, second["unchanged"])

    def test_grown_session_second_sync_adds_only_new_records(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp) / "sessions"
            store = Path(tmp) / "s.sqlite"
            session = write_jsonl(root, "proj-a/sess-1", small_session_rows()[:1])
            first, count = self.sync_tree(root, store)
            self.assertEqual(1, count)
            self.assertEqual(1, first["added"])

            append_jsonl(session, [user_line("u-2", "2026-11-02T10:00:06.000Z", "A new question.")])
            second, count = self.sync_tree(root, store)
            self.assertEqual(2, count)
            self.assertEqual(1, second["added"])
            self.assertEqual(0, second["updated"])
            self.assertEqual(1, second["unchanged"])

    def test_project_name_unfit_for_a_mousa_path_still_syncs(self):
        # Claude Code names project folders after the working directory: a leading
        # dash, capitals, and sometimes more than Mousa's 256-byte path limit.
        project = "-Home-Example--Config-Scratch-" + "Workspace-" * 21
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp) / "sessions"
            store = Path(tmp) / "s.sqlite"
            write_jsonl(root, project + "/Sess-1", [user_line("U-1", "2026-11-02T10:00:00.000Z", "A question.")])
            summary, count = self.sync_tree(root, store)
            self.assertEqual(1, summary["added"])
            _, records, _ = run_adapter(root)
            self.assertEqual(project + "/Sess-1/U-1", records[0]["origin_id"])
            self.assertLessEqual(len(records[0]["path"]), 256)
            self.assertTrue(records[0]["path"].startswith("claude-code/home-example--config-scratch-workspace-"))
            self.assertTrue(records[0]["path"].endswith("/sess-1/u-1"))

    def test_served_store_accepts_cut_record_and_rerun_writes_nothing(self):
        # A served store gets each line re-encoded by Go, which writes <, > and & as
        # six-byte escapes, and applies the 1 MiB limit to that form.
        with tempfile.TemporaryDirectory() as tmp:
            tmp = Path(tmp)
            root, store, principals = tmp / "sessions", tmp / "s.sqlite", tmp / "principals.json"
            rows = small_session_rows() + [user_line("u-wide", "2026-11-02T10:00:09.000Z", '<"&\\\n' * 400_000)]
            write_jsonl(root, "proj-a/sess-1", rows)
            subprocess.run([self.mousa, "-store", str(store), "sync", "--source", "sessions"],
                           input=b"", check=True, stdout=subprocess.PIPE)
            subprocess.run(
                [
                    self.mousa,
                    "agent",
                    "add",
                    "ingest",
                    "--config",
                    str(principals),
                    "--token-file",
                    str(tmp / "token"),
                ],
                check=True,
                stdout=subprocess.PIPE,
            )
            serve = subprocess.Popen([self.mousa, "-store", str(store), "serve", "--listen", "127.0.0.1:0",
                                      "--config", str(principals)], stdout=subprocess.PIPE, text=True)
            self.addCleanup(serve.stdout.close)
            self.addCleanup(serve.wait)
            self.addCleanup(serve.terminate)
            endpoint = serve.stdout.readline().strip()
            (tmp / "client.json").write_text(json.dumps({"endpoint": endpoint, "token_file": str(tmp / "token")}))
            env = dict(os.environ, MOUSA_CONFIG=str(tmp / "client.json"), MOUSA_HARNESS="test", MOUSA_MODEL="test")
            adapter, records, summary = run_adapter(root)
            self.assertEqual(1, summary["cut"])
            for expected in ({"added": len(records), "updated": 0, "unchanged": 0},
                             {"added": 0, "updated": 0, "unchanged": len(records)}):
                proc = subprocess.run([sys.executable, str(SYNC_BATCHES), "--", self.mousa, "sync", "--source", "sessions"],
                                      input=adapter.stdout, stdout=subprocess.PIPE, stderr=subprocess.PIPE, env=env)
                self.assertEqual(0, proc.returncode, proc.stderr.decode("utf-8", "replace"))
                result = json.loads(proc.stdout)
                self.assertEqual(expected, {key: result[key] for key in expected})

    def test_one_mib_cut_record_is_accepted_by_mousa(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp) / "sessions"
            store = Path(tmp) / "s.sqlite"
            large_text = "x" * (2 * 1024 * 1024)
            write_jsonl(root, "proj-a/sess-1", [user_line("u-large", "2026-11-02T10:00:00.000Z", large_text)])
            summary, count = self.sync_tree(root, store)
            self.assertEqual(1, count)
            self.assertEqual(1, summary["added"])
            self.assertEqual(0, summary["updated"])


if __name__ == "__main__":
    unittest.main()
