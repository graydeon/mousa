import json
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

import fake_secrets


SESSION = "agent/sessions/-Toy-Project/Session-A.jsonl"


def message(id, role, content, timestamp="1970-01-01T00:00:01.250Z", **fields):
    return {"type": "message", "id": id, "timestamp": timestamp, "message": {"role": role, "content": content, **fields}}


def expected_record(text, path, origin_id, time, author):
    return {
        "text": text,
        "path": path,
        "time": time,
        "author": author,
        "origin_system": "omp",
        "origin_id": origin_id,
    }


class OmpAdapterTests(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name) / "omp"

    def write(self, rel, *rows, mode="w"):
        path = self.root / rel
        path.parent.mkdir(parents=True, exist_ok=True)
        with path.open(mode, encoding="utf-8") as session:
            for row in rows:
                session.write(row if isinstance(row, str) else json.dumps(row))
                session.write("\n")
        return path

    def run_adapter(self, *args):
        proc = subprocess.run(
            [sys.executable, str(Path(__file__).with_name("omp.py")), str(self.root), *args],
            capture_output=True,
        )
        self.assertEqual(proc.returncode, 0, proc.stderr.decode())
        records = [json.loads(line) for line in proc.stdout.splitlines()]
        counts = json.loads(proc.stderr.splitlines()[-1])
        return proc, records, counts

    def test_exact_records_and_tool_call_switch(self):
        self.write(
            SESSION,
            {"type": "session", "version": 3},
            message("a001", "user", "  Open the map.  ", attribution="user"),
            message(
                "a002",
                "assistant",
                [
                    {"type": "text", "text": " North. "},
                    {"type": "text", "text": "   "},
                    {"type": "thinking", "thinking": "hidden"},
                    {"type": "text", "text": "South."},
                    {"type": "toolCall", "id": "Call-1", "name": "Read", "arguments": {"file_path": "map.txt"}},
                ],
                timestamp="1970-01-01T01:00:02.500+01:00",
                model="model-a",
            ),
            message("a003", "toolResult", "Tool output that must stay hidden."),
            message("a004", "user", "   "),
            message("a005", "unknown", "Unknown role text."),
        )

        _, records, counts = self.run_adapter()
        expected = [
            expected_record(
                "Open the map.",
                "omp/toy-project/session-a/a001",
                "-Toy-Project/Session-A/a001",
                1250000,
                "user",
            ),
            expected_record(
                "North.\n\nSouth.",
                "omp/toy-project/session-a/a002",
                "-Toy-Project/Session-A/a002",
                2500000,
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
                    "Read: map.txt",
                    "omp/toy-project/session-a/call-1",
                    "-Toy-Project/Session-A/Call-1",
                    2500000,
                    "model-a",
                )
            ],
        )
        self.assertEqual(counts, {"files": 1, "records": 3, "malformed": 0, "cut": 0})

    def test_authors_come_from_message_fields(self):
        rows = [
            message("aa01", "user", "default user."),
            message("aa02", "user", "explicit user.", attribution="user"),
            message("aa03", "user", "synthetic first.", synthetic=True, steering=True, attribution="agent"),
            message("aa04", "user", "steering next.", synthetic=False, steering=True, attribution="agent"),
            message("aa05", "developer", "developer note."),
            message("aa06", "custom", "run notice.", customType="RUN_Notice"),
            message("aa07", "custom", "plain custom."),
            message("aa08", "assistant", "model answer.", model="model-a"),
            message("aa09", "assistant", "fallback answer.", model=""),
        ]
        self.write(SESSION, *rows)
        self.write(
            "agent/sessions/-Toy-Project/Session-A/Helper/Nested.jsonl",
            message("bb01", "user", "prompt from parent agent.", attribution="agent"),
        )

        _, records, _ = self.run_adapter()
        labels = {row["message"]["content"] for row in rows}
        authors = {record["text"]: record["author"] for record in records if record["text"] in labels}
        self.assertEqual(
            authors,
            {
                "default user.": "user",
                "explicit user.": "user",
                "synthetic first.": "harness:synthetic",
                "steering next.": "harness:steering",
                "developer note.": "harness:developer",
                "run notice.": "harness:run-notice",
                "plain custom.": "harness:custom",
                "model answer.": "model-a",
                "fallback answer.": "assistant",
            },
        )
        nested = {record["text"]: record for record in records}["prompt from parent agent."]
        self.assertEqual(nested["author"], "parent-agent")
        self.assertEqual(nested["origin_id"], "-Toy-Project/Session-A/Helper/Nested/bb01")

    def test_two_runs_are_byte_identical(self):
        self.write("agent/sessions/Toy/z.jsonl", message("cc01", "user", "Last."))
        self.write("agent/sessions/Toy/a.jsonl", message("cc01", "user", "First."))

        first, records, _ = self.run_adapter()
        second, _, _ = self.run_adapter()
        self.assertEqual([record["text"] for record in records], ["First.", "Last."])
        self.assertEqual(first.stdout, second.stdout)

    def test_growth_only_appends_new_records(self):
        self.write(SESSION, message("a001", "user", "Before."))
        before, before_records, _ = self.run_adapter()
        self.write(
            SESSION,
            message("a002", "user", "Second."),
            message("a003", "user", "Third."),
            mode="a",
        )
        after, after_records, _ = self.run_adapter()

        self.assertTrue(after.stdout.startswith(before.stdout))
        self.assertEqual(after_records[:1], before_records)
        self.assertEqual(
            [(record["origin_id"], record["text"]) for record in after_records[1:]],
            [("-Toy-Project/Session-A/a002", "Second."), ("-Toy-Project/Session-A/a003", "Third.")],
        )

    def test_profile_prefix(self):
        row = message("a001", "user", "Same message.")
        self.write(SESSION, row)
        self.write("profiles/Example/agent/sessions/-Toy-Project/Session-A.jsonl", row)
        auth = self.write("agent/sessions/-Toy-Project/auth.json", message("dd01", "user", "Not a session."))
        (self.root / "agent/sessions/-Toy-Project/Alias.jsonl").symlink_to(auth)
        self.write("outside/Outside.jsonl", message("dd02", "user", "Outside sessions."))

        _, records, counts = self.run_adapter()
        self.assertEqual(
            [record["origin_id"] for record in records],
            ["-Toy-Project/Session-A/a001", "-Toy-Project@Example/Session-A/a001"],
        )
        profile = records[1]
        self.assertEqual(profile["path"], "omp/toy-project-example/session-a/a001")
        self.assertEqual(counts["files"], 2)

    def test_synthetic_credentials_never_reach_stdout(self):
        anthropic = fake_secrets.ANTHROPIC
        github = fake_secrets.GITHUB
        password = fake_secrets.PASSWORD
        prose = f"Use {anthropic} and {github} with password={password}."
        command = f"echo {anthropic} {github} password={password}"
        self.write(
            SESSION,
            message("a001", "user", prose),
            message(
                "a002",
                "assistant",
                [{"type": "toolCall", "id": "Call-1", "name": "Bash", "arguments": {"command": command}}],
                model="model-a",
            ),
        )

        proc, records, _ = self.run_adapter("--tool-calls")
        self.assertEqual(len(records), 2)
        for record in records:
            self.assertIn("[REDACTED:", record["text"])
        stdout = proc.stdout.decode()
        for secret in (anthropic, github, password):
            self.assertNotIn(secret, stdout)
        self.assertEqual(
            records[1],
            expected_record(
                "Bash: echo [REDACTED:openai-key] [REDACTED:github-token] password=[REDACTED:assignment]",
                "omp/toy-project/session-a/call-1",
                "-Toy-Project/Session-A/Call-1",
                1250000,
                "model-a",
            ),
        )

    def test_malformed_and_truncated_lines_are_counted(self):
        missing_time = message("aa03", "user", "Missing time.")
        del missing_time["timestamp"]
        path = self.write(
            SESSION,
            message("a001", "user", "Before."),
            "{not json",
            [],
            missing_time,
            message("a002", "user", "After."),
        )
        with path.open("a", encoding="utf-8") as session:
            session.write('{"type":"message"')

        proc, records, counts = self.run_adapter()
        self.assertEqual([record["origin_id"] for record in records], ["-Toy-Project/Session-A/a001", "-Toy-Project/Session-A/a002"])
        self.assertEqual([record["text"] for record in records], ["Before.", "After."])
        self.assertEqual(counts, {"files": 1, "records": 2, "malformed": 4, "cut": 0})
        stderr = proc.stderr.decode()
        for line in (2, 3, 4, 6):
            self.assertIn(f"malformed: -Toy-Project/Session-A.jsonl:{line}:", stderr)


if __name__ == "__main__":
    unittest.main()
