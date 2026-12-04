#!/usr/bin/env python3
"""Check that every session reader can read its newest sessions without emitting them."""
import sys
from contextlib import redirect_stderr
from importlib import import_module
import os
from pathlib import Path

sys.dont_write_bytecode = True

from common import new_counts
from refresh import READERS, WALK, WATCH, raise_error


def check_directories(harness, root):
    # A glob can silently omit an unreadable source directory.
    for pattern in WATCH[harness]:
        if pattern.endswith("/"):
            for path in root.glob(pattern):
                if harness in ("pi", "gemini-cli") and any(
                    parent.is_symlink() for parent in (path, path.parent) if parent != root
                ):
                    continue
                with os.scandir(path):
                    pass
    for pattern in WALK.get(harness, ()):
        for path in root.glob(pattern) if pattern != "." else (root,):
            for _ in os.walk(path, onerror=raise_error):
                pass


def read_records(reader, root, options, limit):
    counts = new_counts()
    counts["read_errors"] = 0
    for _ in reader.all_records(root, counts=counts, limit=limit, **options):
        pass
    return counts


def main():
    failed = False
    with open(os.devnull, "w") as diagnostics:
        for harness, script, default, _ in READERS:
            root = Path(default).expanduser()
            try:
                try:
                    with os.scandir(root):
                        pass
                except FileNotFoundError:
                    print(f"{harness}: no sessions")
                    continue
                check_directories(harness, root)
                with redirect_stderr(diagnostics):
                    reader = import_module(Path(script).stem)
                    options = {"tool_calls": False} if harness in ("claude-code", "codex", "hermes", "omp") else {}
                    counts = read_records(reader, root, options, 3)
                    if counts["files"] and not counts["records"] and not counts["read_errors"]:
                        counts = read_records(reader, root, options, None)
            except Exception as error:
                print(f"{harness}: reader failed ({type(error).__name__})", file=sys.stderr)
                failed = True
                continue
            read_errors = counts["read_errors"]
            if read_errors:
                print(f"{harness}: reader failed (read errors: {read_errors})", file=sys.stderr)
                failed = True
            elif counts["files"] and not counts["records"]:
                print(f"{harness}: no records", file=sys.stderr)
                failed = True
            elif counts["records"]:
                print(f"{harness}: ok ({counts['records']} records)")
            else:
                print(f"{harness}: no sessions")
    return int(failed)


if __name__ == "__main__":
    sys.exit(main())
