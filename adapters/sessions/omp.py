#!/usr/bin/env python3
"""OMP session files -> Mousa portable memory JSONL on stdout.

    python3 omp.py ~/.omp [--tool-calls] | python3 sync_batches.py -- mousa sync --source sessions --allow

Reads ROOT/agent/sessions/<project>/... and ROOT/profiles/<profile>/agent/sessions/<project>/...
read-only; a subagent's file sits in a folder named after its parent session file.
One record per user, developer, custom or assistant message that has text; tool results
are not copied. With --tool-calls, each tool call also becomes one short record.
origin_id is <project>/<file under the project, without .jsonl>/<line id>; a profile's
project is <project>@<profile>.
"""
import json
from pathlib import Path
import sys

from common import malformed, microseconds, newest, new_counts, record_line, tool_call_text, write_lines

ORIGIN_SYSTEM = "omp"


def session_files(root):
    """Session files as (path, relative identity), default sessions before profiles."""
    root = Path(root)
    roots = [(root / "agent/sessions", "")]
    roots.extend((p, "@" + p.parents[1].name) for p in root.glob("profiles/*/agent/sessions"))
    paths = []
    for sessions, profile in roots:
        for path in sessions.rglob("*.jsonl"):
            project, *rest = path.relative_to(sessions).with_suffix("").parts
            if rest and path.is_file() and not path.is_symlink():  # never follow a link out of the tree
                paths.append((path, "/".join([project + profile, *rest])))
    return sorted(paths, key=lambda item: str(item[0]))


def text_of(content):
    """Text of a message: a string, or text blocks joined by a blank line."""
    if isinstance(content, str):
        return content.strip()
    if not isinstance(content, list):
        raise TypeError("invalid content")
    texts = [b["text"].strip() for b in content if isinstance(b, dict) and b.get("type") == "text"]
    return "\n\n".join(t for t in texts if t)


def author_of(role, message):
    """Who produced a message, from OMP's role and message fields."""
    if role == "assistant":
        model = message.get("model")
        return model if isinstance(model, str) and model else "assistant"
    if role == "user":
        if message.get("synthetic") is True:
            return "harness:synthetic"
        if message.get("steering") is True:
            return "harness:steering"
        return "parent-agent" if message.get("attribution") == "agent" else "user"
    if role == "developer":
        return "harness:developer"
    if role == "custom":
        kind = message.get("customType")
        return "harness:" + (kind.lower().replace("_", "-") if isinstance(kind, str) and kind else "custom")
    return None


def texts_of_line(entry, tool_calls):
    """(id suffix, author, text) for each record one session line gives."""
    message = entry.get("message")
    if entry.get("type") != "message" or not isinstance(message, dict):
        return
    role = message.get("role")
    author = author_of(role, message)
    if author is None:
        return
    content = message.get("content")
    if text := text_of(content):
        yield entry["id"], author, text
    if tool_calls and role == "assistant" and isinstance(content, list):
        for block in content:
            if isinstance(block, dict) and block.get("type") == "toolCall" and block.get("id"):
                yield block["id"], author, tool_call_text(block.get("name"), block.get("arguments"))


def records(path, rel, tool_calls, counts):
    """JSON lines for one session file. Bad lines are reported on stderr and counted."""
    with path.open(encoding="utf-8", errors="replace") as session:
        for line_number, raw in enumerate(session, 1):
            if not raw.strip():
                continue
            try:
                entry = json.loads(raw)
                if not isinstance(entry, dict):
                    raise ValueError("not an object")
                found = list(texts_of_line(entry, tool_calls))
                time = microseconds(entry["timestamp"]) if found else 0
            except (ValueError, KeyError, TypeError, AttributeError) as error:
                malformed(counts, f"{rel}.jsonl:{line_number}", error)
                continue
            for suffix, author, text in found:
                origin_id = f"{rel}/{suffix}"
                yield record_line(text, ORIGIN_SYSTEM, origin_id, origin_id, time, author, counts)


def all_records(root, tool_calls, counts, *, limit=None):
    files = newest(session_files(root), limit, lambda pair: pair[0].stat().st_mtime_ns)
    for path, rel in files:
        counts["files"] += 1
        yield from records(path, rel, tool_calls, counts)


def main(argv):
    if len(argv) not in (1, 2) or (len(argv) == 2 and argv[1] != "--tool-calls"):
        sys.exit("usage: omp.py ROOT [--tool-calls]")
    counts = new_counts()
    write_lines(all_records(argv[0], len(argv) == 2, counts), counts)


if __name__ == "__main__":
    main(sys.argv[1:])
