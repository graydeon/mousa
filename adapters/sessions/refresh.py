#!/usr/bin/env python3
"""Refresh every session reader's Markdown tree."""
import argparse
import os
from pathlib import Path
import stat
import subprocess
import sys

HERE = Path(__file__).resolve().parent
# Harness, reader, default root, and writer locator relative to that root.
READERS = (
    ("claude-code", "claude_code.py", "~/.claude/projects", "/{id}.jsonl"),
    ("codex", "codex.py", "~/.codex", ""),
    ("hermes", "hermes.py", "~/.hermes", ""),
    ("omp", "omp.py", "~/.omp", None),
    ("devin", "devin.py", "~/.local/share/devin/cli/transcripts", ""),
    ("grok-build", "grok.py", "~/.grok/sessions", ""),
    ("pi", "pi.py", "~/.pi/agent/sessions", ""),
    ("gemini-cli", "gemini.py", "~/.gemini/tmp", ""),
)


def main(argv):
    parser = argparse.ArgumentParser(description="Refresh the Markdown session tree.")
    parser.add_argument("tree", help="private output folder")
    for harness, _, default, _ in READERS:
        option = harness.removesuffix("-build").removesuffix("-cli")
        parser.add_argument(f"--{option}-root", dest=harness, default=default,
                            metavar="DIR", help=f"{harness} source, default: {default}")
    args = parser.parse_args(argv)
    try:
        tree = Path(args.tree).resolve()
    except (OSError, RuntimeError) as error:
        parser.error(f"tree: {error}")
    active = []
    failed = False
    for harness, script, _, raw_suffix in READERS:
        root = Path(os.path.expanduser(getattr(args, harness)))
        try:
            resolved = root.resolve(strict=True)
            if not stat.S_ISDIR(resolved.stat().st_mode):
                raise NotADirectoryError(f"source is not a directory: {root}")
        except FileNotFoundError:
            print(f"{harness}: skipped, source not found: {root}", file=sys.stderr)
            continue
        except (OSError, RuntimeError) as error:
            print(f"{harness}: {error}", file=sys.stderr)
            failed = True
            continue
        if tree.is_relative_to(resolved) or resolved.is_relative_to(tree):
            parser.error(f"tree overlaps {harness} source: {resolved}")
        active.append((harness, script, str(resolved), raw_suffix))

    for harness, script, root, raw_suffix in active:
        try:
            command = [sys.executable, str(HERE / script)]
            if harness in ("devin", "grok-build", "pi", "gemini-cli"):
                command.append("--root")
            command.append(root)
            writer_command = [sys.executable, str(HERE / "session_files.py")]
            if raw_suffix is not None:
                writer_command += ["--raw", f"{harness}={root}{raw_suffix}"]
            writer_command += ["--", str(tree)]
            print(f"{harness}: reading {root}", file=sys.stderr)
            with subprocess.Popen(command, stdout=subprocess.PIPE) as reader:
                writer = subprocess.run(writer_command, stdin=reader.stdout)
            reader_code = reader.returncode
            if reader_code or writer.returncode:
                print(f"{harness}: reader exit {reader_code}, writer exit {writer.returncode}", file=sys.stderr)
                failed = True
        except OSError as error:
            print(f"{harness}: {error}", file=sys.stderr)
            failed = True
    return int(failed)


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
