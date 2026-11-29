"""Exercise the documentation consumer with a real Mousa executable."""

import argparse
import hashlib
import json
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest

import docs


class DocumentationConsumerTest(unittest.TestCase):
    binary = None

    def setUp(self):
        self.temporary = tempfile.TemporaryDirectory()
        self.addCleanup(self.temporary.cleanup)
        self.root = Path(self.temporary.name)
        self.directory = self.root / "corpus"
        self.store = self.root / "store.sqlite"
        self.directory.mkdir()

    def corpus(self, text, version, second=True):
        files = {"manual.txt": text.encode("utf-8")}
        if second:
            files["removed.txt"] = b"Obsolete zephyr procedure.\n"
        manifest = {"name": "Synthetic lifecycle fixture", "version": version,
                    "revision": version, "attribution": "Synthetic test text; not upstream Git documentation.",
                    "documents": list(files), "files": {}}
        for name, data in files.items():
            (self.directory / name).write_bytes(data)
            manifest["files"][name] = {"sha256": hashlib.sha256(data).hexdigest(), "url": None}
        (self.directory / "corpus.json").write_text(json.dumps(manifest))

    def example(self, *arguments, expected=0):
        command = [sys.executable, str(Path(docs.__file__)), "--mousa", str(self.binary),
                   "--store", str(self.store), "--directory",
                   str(self.directory.parent / "unused" / ".." / self.directory.name), *arguments]
        result = subprocess.run(command, capture_output=True, text=True, timeout=60)
        self.assertEqual(result.returncode, expected, result.stderr + result.stdout)
        if expected:
            self.assertEqual(result.stdout, "")
            return json.loads(result.stderr)
        return json.loads(result.stdout)

    def cli(self, *arguments):
        return docs.invoke(self.binary, self.store, list(arguments), 30)

    def test_current_evidence_lifecycle_and_snapshot(self):
        original = "\ufeffCedar repair starts Tuesday.\r\nCafé 東京.\r"
        self.corpus(original, "one")
        self.example("sync")
        first = self.example("ask", "--budget-bytes", "256", "cedar")
        hit = first["response"]["passages"][0]
        self.assertEqual(hit["text"], "Cedar repair starts Tuesday.\nCafé 東京.\n")
        self.assertEqual(hit["location"], {"path": "manual.txt", "line_start": 1, "line_end": 2, "url": None})
        self.assertIsNone(first["answer"])
        self.assertEqual(first["support"], "not_assessed")
        saved = self.root / "saved.json"
        saved.write_text(json.dumps(first))
        self.corpus("Cedar repair moved to Friday.\n", "two", second=False)
        # A changed local revision must not acquire citations for an old store response.
        self.example("ask", "cedar", expected=1)
        self.example("sync")
        current = self.example("ask", "cedar")
        self.assertEqual(current["response"]["passages"][0]["text"], "Cedar repair moved to Friday.\n")
        removed = self.example("ask", "zephyr")
        self.assertEqual(removed["outcome"], "insufficient_evidence")
        self.assertEqual(removed["response"]["trail"]["sources"][0]["outcome"], "allow")
        self.assertFalse(removed["response"]["trail"].get("candidates"))
        self.assertFalse(removed["response"]["passages"])
        limited = self.example("ask", "--budget-bytes", "1", "cedar")
        self.assertEqual(limited["outcome"], "insufficient_evidence")
        self.assertEqual(limited["response"]["trail"]["sources"][0]["outcome"], "allow")
        self.assertTrue(any(candidate.get("omitted") == "budget"
                            for candidate in limited["response"]["trail"].get("candidates", [])))
        self.cli("access", str(self.directory), "deny")
        denied = self.example("ask", "cedar")
        self.assertEqual(denied["response"]["trail"]["sources"][0]["outcome"], "deny")
        self.assertFalse(denied["response"]["passages"])
        trail = self.cli("trail", first["response"]["trail"]["id"])
        self.assertEqual(trail, first["response"]["trail"])
        self.assertNotIn("historical", trail)
        self.assertEqual(json.loads(saved.read_text()), first)
        docs.verify_evidence(hit, original.encode("utf-8"))
        self.cli("access", str(self.directory), "allow")
        self.cli("withdraw", str(self.directory))
        self.cli("access", str(self.directory), "allow")
        withdrawn = self.example("ask", "cedar")
        self.assertEqual(withdrawn["response"]["trail"]["sources"][0]["outcome"], "deny")
        self.assertIn("source_withdrawn", withdrawn["response"]["trail"]["sources"][0]["reasons"])
        self.assertFalse(withdrawn["response"]["passages"])

    def test_source_isolation_and_changed_corpus(self):
        self.corpus("Cedar local procedure.\n", "one")
        self.example("sync")
        peer = self.root / "peer"
        peer.mkdir()
        (peer / "peer.txt").write_text("Cedar peer-exclusive procedure.\n")
        self.cli("sync", str(peer))
        response = self.example("ask", "cedar")
        self.assertEqual([h["item"] for h in response["response"]["passages"]], ["manual.txt"])
        self.assertNotIn("peer-exclusive", json.dumps(response))
        (self.directory / "manual.txt").write_text("Changed without a manifest update.\n")
        self.example("ask", "cedar", expected=1)
        self.example("sync", expected=1)
        (self.directory / "manual.txt").unlink()
        (self.directory / "manual.txt").symlink_to(peer / "peer.txt")
        self.example("sync", expected=1)

    def test_manifest_collision_refuses_before_store_changes(self):
        self.corpus("Cedar previously valid procedure.\n", "one", second=False)
        self.example("sync")
        before = self.store.read_bytes()
        self.corpus("Cedar replacement procedure.\n", "two", second=False)
        nested = self.directory / "extra"
        nested.mkdir()
        (nested / "manual.txt").write_text("Undeclared quasarneedle.\n")
        self.example("sync", expected=1)
        self.assertEqual(self.store.read_bytes(), before)
        self.assertFalse(self.cli("query", str(self.directory), "quasarneedle")["passages"])
        hits = self.cli("query", str(self.directory), "cedar")["passages"]
        self.assertEqual([h["text"] for h in hits], ["Cedar previously valid procedure.\n"])
        (nested / "manual.txt").unlink()
        self.example("sync")
        self.assertEqual(self.example("ask", "cedar")["response"]["passages"][0]["text"],
                         "Cedar replacement procedure.\n")

    def test_excluded_declared_document_preserves_store(self):
        self.corpus("Cedar valid procedure.\n", "one", second=False)
        self.example("sync")
        before = self.store.read_bytes()
        hidden = self.directory / ".hidden.txt"
        hidden.write_text("Hidden declared procedure.\n")
        manifest = json.loads((self.directory / "corpus.json").read_text())
        manifest["documents"].append(hidden.name)
        manifest["files"][hidden.name] = {
            "sha256": hashlib.sha256(hidden.read_bytes()).hexdigest(), "url": None}
        (self.directory / "corpus.json").write_text(json.dumps(manifest))
        self.example("sync", expected=1)
        self.assertEqual(self.store.read_bytes(), before)
        self.assertEqual(self.cli("status", str(self.directory))["active_items"], 1)

    def test_empty_corpus_removes_final_item_and_can_repopulate(self):
        self.corpus("Cedar final procedure.\n", "one", second=False)
        self.example("sync")
        saved = self.example("ask", "cedar")
        peer = self.root / "peer"
        peer.mkdir()
        (peer / "peer.txt").write_text("Cedar unrelated procedure.\n")
        self.cli("sync", "--allow", str(peer))
        manifest = json.loads((self.directory / "corpus.json").read_text())
        manifest["documents"] = []
        manifest["files"] = {}
        (self.directory / "corpus.json").write_text(json.dumps(manifest))
        self.example("sync")
        self.example("sync")
        self.assertFalse(self.example("ask", "cedar")["response"]["passages"])
        self.assertEqual(self.cli("status", str(self.directory))["active_items"], 0)
        self.assertTrue(self.cli("query", str(peer), "cedar")["passages"])
        self.assertEqual(saved["response"]["passages"][0]["text"], "Cedar final procedure.\n")
        saved_trail = self.cli("trail", saved["response"]["trail"]["id"])
        self.assertEqual(saved_trail, saved["response"]["trail"])
        self.corpus("Cedar restored procedure.\n", "two", second=False)
        self.example("sync")
        self.assertEqual(self.example("ask", "cedar")["response"]["passages"][0]["text"],
                         "Cedar restored procedure.\n")

    def test_referenced_passages_keep_separate_attribution(self):
        self.directory.rmdir()
        self.example("prepare")
        self.example("sync")
        packet = self.example(
            "ask", "When interactively selecting hunks with git restore, how can I show "
            "the context between nearby hunks, and what is the default?")
        by_item = {}
        for hit in packet["response"]["passages"]:
            by_item.setdefault(hit["item"], []).append(hit["text"])
            self.assertEqual(hit["location"]["path"], hit["item"])
            self.assertTrue(hit["location"]["url"].endswith("/" + hit["item"]))
        self.assertIn("Interactively select hunks", "\n".join(by_item["Documentation/git-restore.adoc"]))
        fragment = "\n".join(by_item["Documentation/diff-context-options.adoc"])
        self.assertIn("`--inter-hunk-context=<n>`", fragment)
        self.assertIn("Defaults to `diff.interHunkContext` or 0", fragment)
        # extract-v1 may release more items within the budget; each brings its own edges.
        self.assertTrue(all(edge["from_item"] in by_item for edge in packet["include_relationships"]))
        edges = [edge for edge in packet["include_relationships"]
                 if edge["from_item"] == "Documentation/git-restore.adoc"]
        self.assertEqual([(edge["from_item"], edge["to_item"]) for edge in edges],
                         [("Documentation/git-restore.adoc", "Documentation/diff-context-options.adoc")])
        self.assertEqual(edges[0]["directive"]["line_start"], 53)
        self.assertEqual(edges[0]["directive"]["path"], "Documentation/git-restore.adoc")
        self.assertEqual(edges[0]["directive"]["text"], "include::diff-context-options.adoc[]")
        parent = self.directory / edges[0]["from_item"]
        start, end = edges[0]["directive"]["byte_start"], edges[0]["directive"]["byte_end"]
        self.assertEqual(parent.read_bytes()[start:end].decode(), edges[0]["directive"]["text"])
        unrelated = self.example("ask", "Does git switch include diff-context-options.adoc for --inter-hunk-context?")
        self.assertTrue(any(h["item"] == "Documentation/git-switch.adoc" for h in unrelated["response"]["passages"]))
        self.assertTrue(any(h["item"] == "Documentation/diff-context-options.adoc" for h in unrelated["response"]["passages"]))
        self.assertFalse(any(edge["from_item"] == "Documentation/git-switch.adoc" and
                             edge["to_item"] == "Documentation/diff-context-options.adoc"
                             for edge in unrelated["include_relationships"]))
        self.assertEqual(unrelated["response"]["trail"]["sources"][0]["outcome"], "allow")
        workers = self.example(
            "ask", "How many parallel workers does checkout use by default, and what "
            "happens if the worker count is less than one?")
        text = "\n".join(hit["text"] for hit in workers["response"]["passages"]
                         if hit["item"] == "Documentation/config/checkout.adoc")
        self.assertIn("The default is one", text)
        self.assertIn("number of logical cores", text)

    def test_include_relationships_follow_current_corpus_and_access(self):
        self.corpus("Cedar procedure.\ninclude::removed.txt[]\n", "one")
        (self.directory / "removed.txt").write_text("Cedar extension.\n")
        manifest_path = self.directory / "corpus.json"
        manifest = json.loads(manifest_path.read_text())
        content = (self.directory / "removed.txt").read_bytes()
        manifest["files"]["removed.txt"]["sha256"] = hashlib.sha256(content).hexdigest()
        manifest["includes"] = {"manual.txt": ["removed.txt"]}
        manifest_path.write_text(json.dumps(manifest))
        self.example("sync")
        first = self.example("ask", "cedar")
        self.assertEqual([(edge["from_item"], edge["to_item"]) for edge in first["include_relationships"]],
                         [("manual.txt", "removed.txt")])
        self.cli("access", str(self.directory), "deny")
        denied = self.example("ask", "cedar")
        self.assertEqual(denied["response"]["trail"]["sources"][0]["outcome"], "deny")
        self.assertEqual(denied["include_relationships"], [])
        self.cli("access", str(self.directory), "allow")
        manifest["includes"] = {}
        manifest_path.write_text(json.dumps(manifest))
        self.assertEqual(self.example("ask", "cedar")["include_relationships"], [])
        manifest["includes"] = {"manual.txt": ["removed.txt"]}
        manifest_path.write_text(json.dumps(manifest))
        (self.directory / "manual.txt").write_text("Cedar procedure without an include.\n")
        manifest["files"]["manual.txt"]["sha256"] = hashlib.sha256(
            (self.directory / "manual.txt").read_bytes()).hexdigest()
        manifest_path.write_text(json.dumps(manifest))
        self.example("sync")
        self.example("ask", "cedar", expected=1)

    def test_bundled_corpus_and_insufficient_evidence(self):
        self.directory.rmdir()
        self.example("prepare")
        self.example("prepare", expected=1)
        self.example("sync")
        missing = self.example("ask", "frobnicatequantum")
        self.assertEqual(missing["outcome"], "insufficient_evidence")
        self.assertIsNone(missing["answer"])
        self.assertFalse(missing["response"]["passages"])
        packet = self.example("ask", "--budget-bytes", "4096", "overlay")
        self.assertEqual(packet["outcome"], "evidence_available")
        self.assertLessEqual(packet["response"]["trail"]["packing"]["used"], 4096)
        for hit in packet["response"]["passages"]:
            self.assertIn("/c44beea485f0f2feaf460e2ac87fdd5608d63cf0/", hit["location"]["url"])


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--mousa", type=Path, required=True)
    arguments = parser.parse_args()
    DocumentationConsumerTest.binary = arguments.mousa.resolve(strict=True)
    suite = unittest.defaultTestLoader.loadTestsFromTestCase(DocumentationConsumerTest)
    result = unittest.TextTestRunner(verbosity=2).run(suite)
    raise SystemExit(not result.wasSuccessful())
