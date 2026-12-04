#!/usr/bin/env python3
"""Gemini CLI sessions -> Mousa portable memory JSONL on stdout.

    python3 gemini.py --root ~/.gemini/tmp \
      | python3 sync_batches.py -- mousa sync --source sessions --allow

Reads ROOT/<project>/chats/session-*.json and session-*.jsonl read-only. During
migration both may exist: legacy JSON is read first, current JSONL wins per valid
visible message ID, and logical IDs do not change. One record per user or gemini
message that has visible text; info messages, thoughts, images and tool calls are not
copied. User displayContent is the visible text when present, as in Gemini CLI's UI.
The latest valid visible full row for an ID wins in first-seen order; header, $set,
$patch and $rewindTo rows are context, not replayed.
"""
import argparse
import json
from pathlib import Path
import re
import sys

from common import malformed, microseconds, newest, new_counts, record_line, write_lines

ORIGIN_SYSTEM = "gemini-cli"
MAX_TIME = 2**53 - 1


def visible_text(content):
    """Visible text of Gemini content: strings and text parts, never thoughts or tool/media parts."""
    if isinstance(content, str):
        return content.strip()
    if not isinstance(content, list):
        raise TypeError("content is not text or a list")
    parts = []
    for part in content:
        if isinstance(part, str):
            parts.append(part)
        elif isinstance(part, dict):
            if part.get("thought") is not True and "text" in part:
                parts.append(part["text"])
        else:
            raise TypeError("content part is not text or an object")
    return "\n".join(parts).strip()


def source_rows(path, counts):
    """(diagnostic location, row) for legacy JSON messages or current JSONL rows."""
    try:
        if path.suffix == ".jsonl":
            with path.open("rb") as source:
                for number, line in enumerate(source, 1):
                    if not line.strip():
                        continue
                    where = f"{path.name}:{number}"
                    try:
                        row = json.loads(line)
                    except ValueError as error:
                        malformed(counts, where, error)
                        continue
                    if isinstance(row, dict) and "type" not in row and (
                        isinstance(row.get("sessionId"), str)
                        or isinstance(row.get("$set"), dict)
                        or isinstance(row.get("$patch"), dict)
                        or isinstance(row.get("$rewindTo"), str)
                    ):
                        continue
                    yield where, row
            return
        session = json.loads(path.read_bytes())
        if not isinstance(session, dict) or not isinstance(messages := session.get("messages"), list):
            raise ValueError("not a session object with a messages list")
    except (OSError, ValueError) as error:
        malformed(counts, path.name, error)
        return
    for index, message in enumerate(messages):
        yield f"{path.name}:messages[{index}]", message


def records(session, paths, counts):
    """JSON lines for one logical Gemini CLI session. Bad rows are reported and skipped."""
    file_id = f"{session.parent.parent.name}/{session.name}"
    turns = {}
    rows = (row for path in paths for row in source_rows(path, counts))
    for where, message in rows:
        try:
            if not isinstance(message, dict):
                raise ValueError("not an object")
            kind = message["type"]
            if not isinstance(kind, str):
                raise ValueError("invalid message type")
            if kind not in ("user", "gemini"):
                continue
            content = message["content"]
            if kind == "user" and message.get("displayContent") is not None:
                content = message["displayContent"]
            text = visible_text(content)
            if not text:
                continue
            turn_id = message["id"]
            if not isinstance(turn_id, str) or not re.fullmatch(r"[A-Za-z0-9_-]+", turn_id):
                raise ValueError("invalid id")
            stamp = message["timestamp"]
            if not isinstance(stamp, str):
                raise ValueError("invalid timestamp")
            when = microseconds(stamp)
            if not 0 < when <= MAX_TIME:
                raise ValueError("invalid timestamp")
        except (ValueError, KeyError, TypeError, OverflowError, OSError) as error:
            malformed(counts, where, error)
            continue
        if kind == "user":
            author = "user"
        else:
            model = message.get("model")
            author = model.strip() if isinstance(model, str) and model.strip().isprintable() else "assistant"
        # Keep the first position but replace the text when a later full row is valid.
        turns[turn_id] = (text, when, author)
    for turn_id, (text, when, author) in turns.items():
        origin_id = f"{file_id}/{turn_id}"
        yield record_line(text, ORIGIN_SYSTEM, origin_id, origin_id, when, author, counts)


def all_records(root, counts, *, limit=None):
    paths = sorted((*root.glob("*/chats/session-*.json"), *root.glob("*/chats/session-*.jsonl")))
    sessions = {}
    for path in paths:
        if path.is_symlink() or path.parent.is_symlink() or path.parent.parent.is_symlink() or not path.is_file():
            continue
        sessions.setdefault(path.with_suffix(""), []).append(path)
    for session, paths in newest(sessions.items(), limit, lambda entry: max(path.stat().st_mtime_ns for path in entry[1])):
        counts["files"] += len(paths)
        yield from records(session, paths, counts)


def main(argv):
    parser = argparse.ArgumentParser(description="Read Gemini CLI sessions as JSONL.", allow_abbrev=False)
    parser.add_argument("--root", type=Path, default=Path.home() / ".gemini/tmp", help="session root")
    args = parser.parse_args(argv)
    counts = new_counts()
    write_lines(all_records(args.root.expanduser(), counts), counts)


if __name__ == "__main__":
    main(sys.argv[1:])
