#!/usr/bin/env python3
"""Grok Build sessions -> Mousa portable memory JSONL on stdout.

    python3 grok.py --root ~/.grok/sessions \
      | python3 sync_batches.py -- mousa sync --source sessions --allow

Reads chat_history.jsonl from session subdirectories below ROOT, read-only. Pass the
sessions directory as ROOT, not an individual session directory. One record per user row without a
synthetic_reason and per assistant row that has text; system, reasoning and tool_result
rows and tool calls are not copied. Grok Build has no per-message time: records use the
sibling summary.json creation time, or the positive placeholder 1 microsecond when that
creation time is unavailable.
"""
import argparse
import json
from pathlib import Path
import sys

from common import malformed, microseconds, newest, new_counts, record_line, write_lines

ORIGIN_SYSTEM = "grok-build"
MAX_TIME = 2**53 - 1


def session_time(path, counts):
    """Session creation time in Unix microseconds, or 1 when unavailable."""
    summary_path = path.with_name("summary.json")
    if summary_path.is_symlink() or not summary_path.exists():
        return 1
    try:
        summary = json.loads(summary_path.read_bytes())
        if not isinstance(summary, dict):
            raise ValueError("not an object")
        time = microseconds(summary["created_at"])
        if not 0 < time <= MAX_TIME:
            raise ValueError("invalid created_at")
        return time
    except (OSError, ValueError, TypeError, KeyError, AttributeError, OverflowError) as error:
        malformed(counts, f"{path.parent.name}/summary.json", error)
        return 1


def user_text(content):
    """Visible text of a Grok user row, without exact harness context wrappers."""
    if not isinstance(content, list):
        raise TypeError("content is not a list")
    parts = []
    for block in content:
        if not isinstance(block, dict):
            raise TypeError("content block is not an object")
        if block.get("type") != "text":
            continue
        text = block["text"]
        if not isinstance(text, str):
            raise TypeError("text block is not text")
        text = text.strip()
        if text.startswith("<user_info>") and text.endswith("</user_info>"):
            continue
        if text.startswith("<user_query>") and text.endswith("</user_query>"):
            text = text[len("<user_query>"):-len("</user_query>")].strip()
        if text:
            parts.append(text)
    return "\n\n".join(parts)


def update_records(path, relative, file_id, time, counts):
    """JSON lines for one compacted Grok session update log."""
    try:
        updates = path.open("rb")
    except OSError as error:
        malformed(counts, relative, error)
        return
    with updates:
        for number, raw in enumerate(updates, 1):
            if not raw.strip():
                continue
            try:
                row = json.loads(raw)
                if row["method"] != "session/update":
                    continue
                params = row["params"]
                update = params["update"]
                kind = update["sessionUpdate"]
                if kind not in ("user_message_chunk", "agent_message_chunk"):
                    continue
                if update["content"]["type"] != "text":
                    continue
                text = update["content"]["text"]
                if not isinstance(text, str):
                    raise TypeError("text block is not text")
                if kind == "user_message_chunk":
                    text = user_text([update["content"]])
                    author = "user"
                else:
                    text = text.strip()
                    author = "assistant"
                if not text:
                    continue
            except (ValueError, TypeError, KeyError, AttributeError, OverflowError, OSError) as error:
                malformed(counts, f"{relative}:{number}", error)
                continue
            origin_id = f"{file_id}/U{number}"
            yield record_line(text, ORIGIN_SYSTEM, origin_id, origin_id, time, author, counts)


def records(path, root, counts):
    """JSON lines for one Grok chat history. Bad rows are reported and skipped."""
    relative = path.relative_to(root).as_posix()
    file_id = "sessions/" + path.parent.relative_to(root).as_posix()
    time = session_time(path, counts)
    updates = path.with_name("updates.jsonl")
    checkpoints = path.parent / "compaction_checkpoints"
    if (not updates.is_symlink() and updates.is_file() and not checkpoints.is_symlink()
            and any(checkpoints.glob("*.json"))):
        yield from update_records(updates, updates.relative_to(root).as_posix(), file_id, time, counts)
        return
    try:
        session = path.open("rb")
    except OSError as error:
        malformed(counts, relative, error)
        return
    with session:
        for number, raw in enumerate(session, 1):
            if not raw.strip():
                continue
            try:
                row = json.loads(raw)
                if not isinstance(row, dict):
                    raise ValueError("not an object")
                kind = row["type"]
                if kind == "user":
                    if "synthetic_reason" in row:
                        continue
                    text = user_text(row["content"])
                    author = "user"
                elif kind == "assistant":
                    content = row["content"]
                    if not isinstance(content, str):
                        raise TypeError("content is not text")
                    text = content.strip()
                    model = row.get("model_id")
                    author = model.strip() if isinstance(model, str) and model.strip() else "assistant"
                else:
                    continue
                if not text:
                    continue
            except (ValueError, TypeError, KeyError, AttributeError, OverflowError, OSError) as error:
                malformed(counts, f"{relative}:{number}", error)
                continue
            origin_id = f"{file_id}/L{number}"
            yield record_line(text, ORIGIN_SYSTEM, origin_id, origin_id, time, author, counts)


def all_records(root, counts, *, limit=None):
    paths = (path for path in sorted(root.rglob("chat_history.jsonl"))
             if path.parent != root and not path.is_symlink() and path.is_file())
    for path in newest(paths, limit, lambda path: path.stat().st_mtime_ns):
        counts["files"] += 1
        yield from records(path, root, counts)


def main(argv):
    parser = argparse.ArgumentParser(description="Read Grok Build sessions as JSONL.", allow_abbrev=False)
    parser.add_argument("--root", type=Path, default=Path.home() / ".grok/sessions", help="session root")
    args = parser.parse_args(argv)
    counts = new_counts()
    write_lines(all_records(args.root.expanduser(), counts), counts)


if __name__ == "__main__":
    main(sys.argv[1:])
