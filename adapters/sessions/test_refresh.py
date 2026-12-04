#!/usr/bin/env python3
import json
import os
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

HERE = Path(__file__).resolve().parent


class TestRefresh(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name)
        self.claude = self.root / "custom claude"
        self.claude_file = self.claude / "project/session.jsonl"
        self.claude_file.parent.mkdir(parents=True)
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

    def write_claude_file(self):
        self.claude_file.write_text(
            json.dumps({
                "type": "user",
                "uuid": "id-claude",
                "timestamp": "2026-01-02T03:04:00Z",
                "message": {"role": "user", "content": "Claude prose."},
            }) + "\n",
            encoding="utf-8",
        )

    def refresh(self, *options):
        env = {**os.environ, "HOME": str(self.root / "home")}
        return subprocess.run(
            [sys.executable, str(HERE / "refresh.py"), "--claude-code-root", self.claude.name, *options, str(self.tree)],
            cwd=self.root,
            env=env,
            capture_output=True,
            text=True,
            timeout=10,
        )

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

        def file_versions():
            versions = {}
            for path in self.tree.rglob("*.md"):
                info = path.stat()
                versions[path] = (info.st_ino, info.st_mtime_ns)
            return versions

        before = file_versions()
        result = self.refresh()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(file_versions(), before)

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
