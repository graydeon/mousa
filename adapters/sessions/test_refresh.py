#!/usr/bin/env python3
import json
import os
import shutil
import subprocess
import sys
import tempfile
import time
import unittest
from pathlib import Path

HERE = Path(__file__).resolve().parent
SECOND = 1_000_000_000


def next_second():
    time.sleep((SECOND - time.time_ns() % SECOND) / SECOND + 0.02)


class TestRefresh(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name)
        self.claude = self.root / "custom claude"
        self.claude_file = self.claude / "project/session.jsonl"
        self.claude_file.parent.mkdir(parents=True)
        self.default_claude_file = self.root / "home/.claude/projects/project/session.jsonl"
        omp_file = self.root / "home/.omp/agent/sessions/project/session.jsonl"
        omp_file.parent.mkdir(parents=True)
        omp_file.write_text(
            json.dumps({
                "type": "message",
                "id": "id-omp",
                "timestamp": "2026-01-02T03:04:00Z",
                "message": {"role": "user", "content": "OMP prose."},
            }) + "\n",
            encoding="utf-8",
        )
        self.tree = self.root / "tree"
        self.omp_markdown = self.tree / "omp/2026-01/project/session.md"

    @staticmethod
    def claude_line(uuid, text):
        return json.dumps({
            "type": "user",
            "uuid": uuid,
            "timestamp": "2026-01-02T03:04:00Z",
            "message": {"role": "user", "content": text},
        }) + "\n"

    def write_claude_file(self, path=None, uuid="id-claude", text="Claude prose.", mode="w"):
        path = self.claude_file if path is None else path
        path.parent.mkdir(parents=True, exist_ok=True)
        with path.open(mode, encoding="utf-8") as session:
            session.write(self.claude_line(uuid, text))

    def refresh(self, *extra, default_claude=False, path=None):
        env = {**os.environ, "HOME": str(self.root / "home")}
        if path is not None:
            env["PATH"] = str(path)
        command = [sys.executable, str(HERE / "refresh.py")]
        if not default_claude:
            command += ["--claude-code-root", self.claude.name]
        command += list(extra)
        command.append(str(self.tree))
        return subprocess.run(
            command,
            cwd=self.root,
            env=env,
            capture_output=True,
            text=True,
            timeout=10,
        )

    @property
    def claude_markdown(self):
        return self.tree / "claude-code/2026-01/project/session.md"

    def file_versions(self):
        versions = {}
        for path in self.tree.rglob("*.md"):
            info = path.stat()
            versions[path] = (info.st_ino, info.st_mtime_ns)
        return versions

    @staticmethod
    def reader_summaries(result):
        summaries = []
        for line in result.stderr.splitlines():
            try:
                value = json.loads(line)
            except ValueError:
                continue
            if isinstance(value, dict) and "files" in value:
                summaries.append(value)
        return summaries

    def seed_default_tree(self, *extra):
        self.write_claude_file(self.default_claude_file)
        next_second()
        result = self.refresh(*extra, default_claude=True)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("claude-code: reading", result.stderr)
        return result

    def assert_defaults_skipped(self, result):
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("claude-code: skipped, unchanged", result.stderr)
        self.assertIn("omp: skipped, unchanged", result.stderr)
        self.assertNotIn("claude-code: reading", result.stderr)

    @staticmethod
    def write_jsonl(path, rows, mode="w"):
        path.parent.mkdir(parents=True, exist_ok=True)
        with path.open(mode, encoding="utf-8") as session:
            for row in rows:
                session.write(row if isinstance(row, str) else json.dumps(row))
                session.write("\n")

    @staticmethod
    def codex_event(kind, payload):
        return {"timestamp": "2026-01-02T03:04:00Z", "type": kind, "payload": payload}

    def codex_message(self, message_id, text, role="user"):
        kind = "input_text" if role == "user" else "output_text"
        return self.codex_event("response_item", {
            "type": "message",
            "role": role,
            "id": message_id,
            "content": [{"type": kind, "text": text}],
        })

    def write_codex_rollout(self, path, session_id, *messages):
        meta = self.codex_event("session_meta", {
            "id": session_id,
            "cwd": "/example/work/Toy-Project/",
            "source": "cli",
        })
        self.write_jsonl(path, [meta, *messages])

    def test_no_sources_says_that_nothing_was_written(self):
        shutil.rmtree(self.root / "home")
        shutil.rmtree(self.claude)
        result = self.refresh(default_claude=True)
        self.assertEqual(result.returncode, 0)
        self.assertIn("no agent sessions found", result.stderr)
        self.assertFalse(self.tree.exists())

    def test_reader_failure_does_not_stop_other_harnesses(self):
        self.claude_file.mkdir()  # Claude's glob includes the name; opening a directory fails
        result = self.refresh()
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("claude-code: reader exit 1, writer exit 0", result.stderr)
        self.assertIn("OMP prose.", self.omp_markdown.read_text())

    def test_writer_failure_does_not_stop_other_harnesses(self):
        self.write_claude_file()
        self.tree.mkdir()
        (self.tree / "claude-code").touch()  # blocks only that harness's output path
        result = self.refresh()
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("claude-code: reader exit 0, writer exit 1", result.stderr)
        self.assertIn("OMP prose.", self.omp_markdown.read_text())

    def test_output_aliasing_a_source_is_rejected_before_writing(self):
        self.write_claude_file()
        omp_root = self.root / "home/.omp"
        self.tree.symlink_to(omp_root, target_is_directory=True)
        result = self.refresh()
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("tree overlaps omp source", result.stderr)
        self.assertFalse((omp_root / "claude-code").exists())
        self.assertFalse((omp_root / "omp").exists())

    def test_unchanged_refresh_does_not_rewrite_files(self):
        self.write_claude_file()
        result = self.refresh()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("codex: skipped", result.stderr)
        claude_markdown = self.tree / "claude-code/2026-01/project/session.md"
        self.assertIn("Claude prose.", claude_markdown.read_text())
        self.assertIn(f"raw: {self.claude_file}", claude_markdown.read_text())
        self.assertIn("OMP prose.", self.omp_markdown.read_text())

        before = self.file_versions()
        result = self.refresh()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.file_versions(), before)

    def test_unchanged_defaults_skip_without_rewriting(self):
        self.seed_default_tree()
        before = self.file_versions()
        result = self.refresh(default_claude=True)
        self.assert_defaults_skipped(result)
        self.assertEqual(self.file_versions(), before)

    def test_force_reads_defaults_without_rewriting_unchanged_markdown(self):
        self.seed_default_tree()
        before = self.file_versions()
        result = self.refresh("--force", default_claude=True)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("claude-code: reading", result.stderr)
        self.assertNotIn("claude-code: skipped, unchanged", result.stderr)
        self.assertEqual(self.file_versions(), before)

    def test_claude_growth_and_ctime_only_edit_are_read(self):
        self.seed_default_tree()
        self.write_claude_file(self.default_claude_file, "id-new", "New prose.", mode="a")
        next_second()
        result = self.refresh(default_claude=True)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("claude-code: reading", result.stderr)
        markdown = self.claude_markdown.read_text()
        self.assertIn(" id-claude\n", markdown)
        self.assertIn(" id-new\n", markdown)
        self.assertIn("New prose.", markdown)

        before = self.default_claude_file.stat()
        with self.default_claude_file.open("w", encoding="utf-8") as session:
            session.write(self.claude_line("id-claude", "Edited prose."))
            session.write(self.claude_line("id-new", "New prose."))
        os.utime(self.default_claude_file, ns=(before.st_atime_ns, before.st_mtime_ns))
        result = self.refresh(default_claude=True)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("claude-code: reading", result.stderr)
        markdown = self.claude_markdown.read_text()
        self.assertIn("Edited prose.", markdown)
        self.assertIn(" id-claude\n", markdown)
        self.assertIn(" id-new\n", markdown)

    def test_changed_claude_file_is_read_selectively_until_structure_changes(self):
        first = self.default_claude_file
        second = self.root / "home/.claude/projects/project2/other.jsonl"
        self.write_claude_file(first, "id-first", "First prose.")
        self.write_claude_file(second, "id-second", "Second prose.")
        next_second()
        result = self.refresh(default_claude=True)
        self.assertEqual(result.returncode, 0, result.stderr)
        first_markdown = self.claude_markdown
        second_markdown = self.tree / "claude-code/2026-01/project2/other.md"
        self.assertIn("First prose.", first_markdown.read_text())
        self.assertIn("Second prose.", second_markdown.read_text())

        next_second()
        before = first.stat()
        with first.open("w", encoding="utf-8") as session:
            session.write(self.claude_line("id-first", "First prose."))
            session.write(self.claude_line("id-first-edit", "Edited selective prose."))
        os.utime(first, ns=(before.st_atime_ns, before.st_mtime_ns))
        second_version = (second_markdown.stat().st_ino, second_markdown.stat().st_mtime_ns)
        result = self.refresh(default_claude=True)
        self.assertEqual(result.returncode, 0, result.stderr)
        summaries = self.reader_summaries(result)
        self.assertTrue(any(summary["files"] == 1 for summary in summaries), result.stderr)
        self.assertIn("Edited selective prose.", first_markdown.read_text())
        self.assertEqual((second_markdown.stat().st_ino, second_markdown.stat().st_mtime_ns), second_version)
        self.assertIn("Second prose.", second_markdown.read_text())

        second_markdown.unlink()
        result = self.refresh(default_claude=True)
        self.assertEqual(result.returncode, 0, result.stderr)
        summaries = self.reader_summaries(result)
        self.assertTrue(any(summary["files"] == 2 for summary in summaries), result.stderr)
        self.assertIn("Second prose.", second_markdown.read_text())

        next_second()
        renamed = second.parent.parent / "renamed2"
        second.parent.rename(renamed)
        result = self.refresh(default_claude=True)
        self.assertEqual(result.returncode, 0, result.stderr)
        summaries = self.reader_summaries(result)
        self.assertTrue(any(summary["files"] == 2 for summary in summaries), result.stderr)
        renamed_markdown = self.tree / "claude-code/2026-01/renamed2/other.md"
        self.assertIn("Second prose.", renamed_markdown.read_text())

    def test_no_prose_growth_scans_once_without_touching_markdown(self):
        self.seed_default_tree()
        before = self.claude_markdown.stat().st_mtime_ns
        with self.default_claude_file.open("a", encoding="utf-8") as session:
            session.write('{"type":"queue-operation"}\n')
        next_second()
        result = self.refresh(default_claude=True)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("claude-code: reading", result.stderr)
        self.assertEqual(self.claude_markdown.stat().st_mtime_ns, before)
        self.assert_defaults_skipped(self.refresh(default_claude=True))

    def test_codex_active_and_archive_growth_stays_one_session(self):
        active = self.root / "home/.codex/sessions/rollout-active.jsonl"
        archive = self.root / "home/.codex/archived_sessions/rollout-archive.jsonl"
        self.write_codex_rollout(active, "Shared", self.codex_message("active-id", "Active prose."))
        self.write_codex_rollout(
            archive,
            "Shared",
            self.codex_message("archive-id", "Archive prose.", role="assistant"),
        )
        self.seed_default_tree()
        self.write_jsonl(active, [self.codex_message("appended-id", "Appended prose.")], mode="a")
        result = self.refresh(default_claude=True)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("codex: reading", result.stderr)
        markdown = (self.tree / "codex/2026-01/Toy-Project/Shared.md").read_text()
        for message_id, prose in (
            ("active-id", "Active prose."),
            ("archive-id", "Archive prose."),
            ("appended-id", "Appended prose."),
        ):
            self.assertIn(f" {message_id}\n", markdown)
            self.assertIn(prose, markdown)

    def test_source_mtime_equal_to_the_seal_second_is_read(self):
        self.seed_default_tree("--force")
        output = self.tree / "claude-code"
        self.write_claude_file(self.default_claude_file, "boundary-id", "Boundary prose.", mode="a")
        info = self.default_claude_file.stat()
        sealed = (output.stat().st_mtime_ns // SECOND) * SECOND
        os.utime(self.default_claude_file, ns=(info.st_atime_ns, sealed))
        result = self.refresh(default_claude=True)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("claude-code: reading", result.stderr)
        self.assertIn("Boundary prose.", self.claude_markdown.read_text())

    def test_override_reads_invalidates_and_default_scan_recovers(self):
        self.seed_default_tree()
        self.write_claude_file(uuid="id-claude", text="Override prose.")
        result = self.refresh()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("claude-code: reading", result.stderr)
        markdown = self.claude_markdown.read_text()
        self.assertIn("Override prose.", markdown)
        self.assertIn(f"raw: {self.claude_file}", markdown)
        self.assertEqual((self.tree / "claude-code").stat().st_mtime_ns, 0)

        result = self.refresh(default_claude=True)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("claude-code: reading", result.stderr)
        markdown = self.claude_markdown.read_text()
        self.assertIn("Claude prose.", markdown)
        self.assertIn(f"raw: {self.default_claude_file}", markdown)

    def test_deleted_nested_markdown_is_detected_and_rewritten(self):
        self.seed_default_tree()
        self.claude_markdown.unlink()
        result = self.refresh(default_claude=True)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("claude-code: reading", result.stderr)
        self.assertIn("Claude prose.", self.claude_markdown.read_text())

    def test_default_root_with_aliased_ancestor_never_skips(self):
        home = self.root / "home"
        profiles = [self.root / "profile-a", self.root / "profile-b"]
        for profile, text in zip(profiles, ("First profile prose.", "Second profile prose.")):
            self.write_claude_file(profile / "projects/project/session.jsonl", text=text)
        link = home / ".claude"
        link.symlink_to(profiles[0], target_is_directory=True)
        next_second()
        result = self.refresh(default_claude=True)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("First profile prose.", self.claude_markdown.read_text())
        link.unlink()
        link.symlink_to(profiles[1], target_is_directory=True)
        result = self.refresh(default_claude=True)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("Second profile prose.", self.claude_markdown.read_text())

    @unittest.skipUnless(shutil.which("zstd"), "zstd is unavailable")
    def test_codex_rescans_when_zstd_returns(self):
        rollouts = self.root / "home/.codex/sessions"
        self.write_codex_rollout(rollouts / "rollout-plain.jsonl", "Plain", self.codex_message("plain-id", "Plain prose."))
        raw = self.root / "compressed.jsonl"
        self.write_codex_rollout(raw, "Compressed", self.codex_message("compressed-id", "Compressed prose."))
        compressed = rollouts / "rollout-compressed.jsonl.zst"
        with compressed.open("wb") as out:
            subprocess.run(["zstd", "-cq", str(raw)], stdout=out, check=True)
        empty_path = self.root / "empty-path"
        empty_path.mkdir()
        next_second()
        result = self.refresh(default_claude=True, path=empty_path)
        self.assertEqual(result.returncode, 0, result.stderr)
        base = self.tree / "codex/2026-01/Toy-Project"
        self.assertIn("Plain prose.", (base / "Plain.md").read_text())
        self.assertFalse((base / "Compressed.md").exists())
        result = self.refresh(default_claude=True)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("Compressed prose.", (base / "Compressed.md").read_text())

    def test_refreshes_pi_default_and_gemini_override(self):
        pi = self.root / "home/.pi/agent/sessions/project/session.jsonl"
        gemini = self.root / "custom gemini/project/chats/session-example.json"
        pi.parent.mkdir(parents=True)
        gemini.parent.mkdir(parents=True)
        pi.write_text(json.dumps({
            "type": "message",
            "id": "pi-turn",
            "message": {"role": "user", "timestamp": 1767323040000, "content": "Pi prose."},
        }) + "\n", encoding="utf-8")
        gemini.write_text(json.dumps({"messages": [{
            "type": "gemini",
            "id": "gemini-turn",
            "timestamp": "2026-01-02T03:04:00Z",
            "model": "example-model",
            "content": "Gemini prose.",
        }]}), encoding="utf-8")

        result = self.refresh("--gemini-root", "custom gemini")

        self.assertEqual(result.returncode, 0, result.stderr)
        pi_markdown = (self.tree / "pi/2026-01/project/session.md").read_text()
        self.assertIn("Pi prose.", pi_markdown)
        self.assertIn(f"raw: {pi}\n", pi_markdown)
        gemini_markdown = (self.tree / "gemini-cli/2026-01/project/session-example.md").read_text()
        self.assertIn("Gemini prose.", gemini_markdown)
        self.assertIn(f"raw: {gemini.with_suffix('.jsonl')}\nraw legacy: {gemini}\n", gemini_markdown)


if __name__ == "__main__":
    unittest.main()
