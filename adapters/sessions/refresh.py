#!/usr/bin/env python3
"""Refresh every session reader's Markdown tree."""
import argparse
import os
from pathlib import Path
import shutil
import stat
import subprocess
import sys
import time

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
SECOND = 1_000_000_000

WATCH = {
    "claude-code": ("*/", "*/*.jsonl", "*/*/", "*/*/subagents/", "*/*/subagents/*.jsonl"),
    "codex": (),
    "hermes": ("sessions/", "sessions/session_*.json", "profiles/", "profiles/*/",
               "state.db", "state.db-wal", "state.db-journal",
               "profiles/*/state.db", "profiles/*/state.db-wal", "profiles/*/state.db-journal"),
    "omp": ("agent/", "profiles/", "profiles/*/", "profiles/*/agent/"),
    "devin": ("*.json",),
    "grok-build": (),
    "pi": ("*/", "*/*.jsonl"),
    "gemini-cli": ("*/", "*/chats/", "*/chats/session-*.json", "*/chats/session-*.jsonl"),
}
WALK = {
    "codex": ("sessions", "archived_sessions"),
    "omp": ("agent/sessions", "profiles/*/agent/sessions"),
    "grok-build": (".",),
}


def raise_error(error):
    raise error


def subtree(path):
    # Readers differ on directory links. An ambiguous walk forces a full scan.
    if path.is_symlink():
        raise OSError("directory link")
    for folder, dirs, files in os.walk(path, onerror=raise_error):
        folder = Path(folder)
        yield folder
        for name in dirs:
            if (folder / name).is_symlink():
                raise OSError("directory link")
        for name in files:
            yield folder / name


def reader_paths(script):
    for name in ("refresh.py", script, "session_files.py", "common.py", "scrub.py"):
        yield HERE / name


def source_paths(harness, source, root, script):
    yield source  # Check the default root link too, if one is in use.
    yield root
    yield from reader_paths(script)
    for pattern in WATCH[harness]:
        yield from root.glob(pattern)
    for pattern in WALK.get(harness, ()):
        for folder in (root.glob(pattern) if pattern != "." else (root,)):
            yield from subtree(folder)


def changed(path, cutoff):
    info = path.lstat()
    if max(info.st_mtime_ns, info.st_ctime_ns) >= cutoff:
        return True
    if stat.S_ISLNK(info.st_mode):
        if path.parent / path.readlink() != path.resolve(strict=True):
            return True
        info = path.stat()
        return max(info.st_mtime_ns, info.st_ctime_ns) >= cutoff
    return False


def can_seal(harness, source, resolved):
    # An ancestor link can move to an older tree without touching either leaf.
    if source.parent.resolve() != source.parent:
        return False
    if source.is_symlink() and source.parent / source.readlink() != resolved:
        return False
    # Codex reports missing zstd as malformed input, not a failed process.
    return harness != "codex" or shutil.which("zstd") is not None


def valid_cutoff(output, started):
    try:
        info = output.lstat()
        cutoff = info.st_mtime_ns
        if not (stat.S_ISDIR(info.st_mode) and 0 < cutoff < info.st_ctime_ns <= started
                and cutoff % SECOND == 0):
            return None
        # The seal's ctime is when the writer finished. A later output edit also needs a scan.
        if any(changed(path, info.st_ctime_ns + 1) for path in subtree(output) if path != output):
            return None
        return cutoff
    except (OSError, RuntimeError):
        return None


def unchanged(harness, source, root, script, cutoff):
    if cutoff is None:
        return False
    try:
        return not any(changed(path, cutoff) for path in source_paths(harness, source, root, script))
    except (OSError, RuntimeError):
        return False


def claude_partial_cutoff(source, root, script, cutoff):
    if cutoff is None:
        return None
    try:
        for path in source_paths("claude-code", source, root, script):
            info = path.lstat()
            if stat.S_ISLNK(info.st_mode):
                return None
            if stat.S_ISDIR(info.st_mode) and max(info.st_mtime_ns, info.st_ctime_ns) >= cutoff:
                return None
        if any(changed(path, cutoff) for path in reader_paths(script)):
            return None
        return cutoff
    except (OSError, RuntimeError):
        return None


def mark(output, when):
    try:
        info = output.lstat()
        if stat.S_ISDIR(info.st_mode):
            os.utime(output, ns=(info.st_atime_ns, when), follow_symlinks=False)
    except FileNotFoundError:
        pass  # A successful reader can have no Markdown output.


def main(argv):
    parser = argparse.ArgumentParser(description="Refresh the Markdown session tree.")
    parser.add_argument("tree", help="private output folder")
    parser.add_argument("--force", action="store_true", help="rescan every source")
    for harness, _, default, _ in READERS:
        option = harness.removesuffix("-build").removesuffix("-cli")
        parser.add_argument(f"--{option}-root", dest=harness,
                            metavar="DIR", help=f"{harness} source, default: {default}")
    args = parser.parse_args(argv)
    try:
        tree = Path(args.tree).resolve()
    except (OSError, RuntimeError) as error:
        parser.error(f"tree: {error}")
    active = []
    failed = False
    for harness, script, default, raw_suffix in READERS:
        override = getattr(args, harness)
        root = Path(os.path.expanduser(override if override is not None else default))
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
        active.append((harness, script, root, resolved, raw_suffix, override is not None))
    if not active and not failed:
        print("no agent sessions found, so nothing was written; name a folder with an option"
              " such as --claude-code-root DIR", file=sys.stderr)

    for harness, script, source, resolved, raw_suffix, override in active:
        try:
            output = tree / harness
            started = time.time_ns()
            sealable = not override and can_seal(harness, source, resolved)
            cutoff = valid_cutoff(output, started) if sealable and not args.force else None
            if unchanged(harness, source, resolved, script, cutoff):
                print(f"{harness}: skipped, unchanged", file=sys.stderr)
                continue
            mark(output, 0)  # Do not leave a valid seal after an interrupted or failed scan.
            root = str(resolved)
            command = [sys.executable, str(HERE / script)]
            if harness in ("devin", "grok-build", "pi", "gemini-cli"):
                command.append("--root")
            command.append(root)
            if harness == "claude-code":
                partial = claude_partial_cutoff(source, resolved, script, cutoff)
                if partial is not None:
                    command += ["--changed-since-ns", str(partial)]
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
            elif sealable:
                mark(output, started - started % SECOND)
        except OSError as error:
            print(f"{harness}: {error}", file=sys.stderr)
            failed = True
    return int(failed)


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
