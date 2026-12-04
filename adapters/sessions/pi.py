#!/usr/bin/env python3
"""Pi sessions -> Mousa portable memory JSONL on stdout.

    python3 pi.py --root ~/.pi/agent/sessions \
      | python3 sync_batches.py -- mousa sync --source sessions --allow

Reads ROOT/<project>/*.jsonl read-only. One record per user or assistant message row
that has visible text; session, custom and tool-result rows, thinking blocks and tool
calls are not copied.
"""
import argparse
import json
from pathlib import Path
import re
import sys

from common import malformed, newest, new_counts, record_line, write_lines

ORIGIN_SYSTEM = "pi"
MAX_TIME = 2**53 - 1


def visible_text(content):
    """Visible text of Pi message content; thinking and tool-call blocks stay out."""
    if isinstance(content, str):
        return content.strip()
    if not isinstance(content, list):
        raise TypeError("content is not text or a list")
    parts = []
    for block in content:
        if not isinstance(block, dict):
            raise TypeError("content block is not an object")
        if block["type"] == "text":
            parts.append(block["text"])
    return "\n".join(parts).strip()


def records(path, counts):
    """JSON lines for one Pi session file. Bad rows are reported and skipped."""
    file_id = f"{path.parent.name}/{path.stem}"
    try:
        with path.open("rb") as source:
            for number, line in enumerate(source, 1):
                try:
                    row = json.loads(line)
                    if not isinstance(row, dict):
                        raise ValueError("not an object")
                    if row["type"] != "message":
                        continue
                    message = row["message"]
                    if not isinstance(message, dict):
                        raise ValueError("message is not an object")
                    role = message["role"]
                    if role not in ("user", "assistant"):
                        continue
                    text = visible_text(message["content"])
                    if not text:
                        continue
                    turn_id = row["id"]
                    if not isinstance(turn_id, str) or not re.fullmatch(r"[A-Za-z0-9_-]+", turn_id):
                        raise ValueError("invalid id")
                    stamp = message["timestamp"]
                    if type(stamp) is not int or not 0 < stamp * 1000 <= MAX_TIME:
                        raise ValueError("invalid timestamp")
                except (KeyError, TypeError, ValueError) as error:
                    malformed(counts, f"{path.name}:{number}", error)
                    continue
                origin_id = f"{file_id}/{turn_id}"
                if role == "user":
                    author = "user"
                else:
                    model = message.get("model")
                    author = model.strip() if isinstance(model, str) and model.strip().isprintable() else "assistant"
                yield record_line(text, ORIGIN_SYSTEM, origin_id, origin_id, stamp * 1000, author, counts)
    except OSError as error:
        malformed(counts, path.name, error)


def all_records(root, counts, *, limit=None):
    paths = (path for path in sorted(root.glob("*/*.jsonl"))
             if not path.is_symlink() and not path.parent.is_symlink() and path.is_file())
    for path in newest(paths, limit, lambda path: path.stat().st_mtime_ns):
        counts["files"] += 1
        yield from records(path, counts)


def main(argv):
    parser = argparse.ArgumentParser(description="Read Pi sessions as JSONL.", allow_abbrev=False)
    parser.add_argument("--root", type=Path, default=Path.home() / ".pi/agent/sessions", help="session root")
    args = parser.parse_args(argv)
    counts = new_counts()
    write_lines(all_records(args.root.expanduser(), counts), counts)


if __name__ == "__main__":
    main(sys.argv[1:])
