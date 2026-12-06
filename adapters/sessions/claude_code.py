#!/usr/bin/env python3
"""Claude Code sessions -> Mousa portable memory JSONL on stdout.

    python3 claude_code.py ~/.claude/projects [--tool-calls] | python3 sync_batches.py -- mousa sync --source sessions --allow

Reads ROOT/<project>/<session>.jsonl and ROOT/<project>/<session>/subagents/<agent>.jsonl
read-only. One record per user or assistant line that has text. Tool results are not
copied; a record's path names the session file and line uuid, so a reader can open
the raw line with `grep -n <uuid> ROOT/<rel>.jsonl`. With --tool-calls, each tool call
also becomes one short record.

Every value comes from the session file itself, so the same file always gives the
same records, and Mousa's replay rule turns a rerun into no writes.
"""
import glob
import json
import os
import re
import sys

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from common import malformed, microseconds, newest, new_counts, record_line, tool_call_text, write_lines

ORIGIN_SYSTEM = "claude-code"






def session_files(root):
    """Session files under root, sorted, as (path, rel) with rel lacking .jsonl."""
    paths = glob.glob(os.path.join(root, "*", "*.jsonl"))
    paths += glob.glob(os.path.join(root, "*", "*", "subagents", "*.jsonl"))
    return sorted((p, os.path.relpath(p, root)[: -len(".jsonl")]) for p in paths)




def text_of(content):
    """Text of a message: a plain string, or the text blocks of a list joined by a blank line."""
    if isinstance(content, str):
        return content.strip()
    if not isinstance(content, list):
        return ""
    texts = [b.get("text", "").strip() for b in content if isinstance(b, dict) and b.get("type") == "text"]
    return "\n\n".join(t for t in texts if t)




# Leading tags Claude Code puts on lines it writes itself into the user's turn.
# Only used when a line carries neither turnOrigin nor promptSource (older versions).
HARNESS_TAGS = ("task-notification", "system-reminder", "scheduled-task", "local-command-stdout",
                "local-command-stderr", "local-command-caveat", "bash-stdout", "bash-stderr")


def user_author(entry, text):
    """Who wrote a user-role line: user, parent-agent, sdk or harness:<kind>.

    Decided from the line's own fields; the leading tag only when it has none.
    """
    if entry.get("isSidechain") is True:
        return "parent-agent"  # in a subagent file the "user" is the agent that called it
    origin = entry.get("turnOrigin")
    if isinstance(origin, str) and origin:
        if origin == "human":
            return "user"
        if origin == "sdk":
            return "sdk"
        return "harness:" + origin.replace("_", "-")
    if entry.get("promptSource") == "system":
        return "harness:system"
    tag = re.match(r"<([a-z-]+)", text)
    if tag and tag.group(1) in HARNESS_TAGS:
        return "harness:" + tag.group(1)
    return "user"


def assistant_author(message):
    """The model id from the line, harness:synthetic for messages Claude Code made itself."""
    model = message.get("model")
    if model == "<synthetic>":
        return "harness:synthetic"
    return model if isinstance(model, str) and model else "assistant"


def texts_of_line(entry, tool_calls):
    """(id suffix, author, text) for each record one session line gives."""
    kind = entry.get("type")
    message = entry.get("message") or {}
    if kind not in ("user", "assistant") or not isinstance(message, dict):
        return
    if entry.get("isMeta") or entry.get("isCompactSummary"):
        return
    text = text_of(message.get("content"))
    author = user_author(entry, text) if kind == "user" else assistant_author(message)
    if text and entry.get("uuid"):
        yield entry["uuid"], author, text
    if tool_calls and kind == "assistant" and isinstance(message.get("content"), list):
        for block in message["content"]:
            if isinstance(block, dict) and block.get("type") == "tool_use" and block.get("id"):
                yield block["id"], author, tool_call_text(block.get("name"), block.get("input"))






def records(path, rel, tool_calls, counts):
    """JSON lines for one session file. Bad lines are reported on stderr and counted."""
    with open(path, encoding="utf-8", errors="replace") as session:
        for line_number, raw in enumerate(session, 1):
            if not raw.strip():
                continue
            try:
                entry = json.loads(raw)
                if not isinstance(entry, dict):
                    raise ValueError("not an object")
                found = list(texts_of_line(entry, tool_calls))
                time = microseconds(entry["timestamp"]) if found else 0
            except (ValueError, KeyError, TypeError) as error:
                malformed(counts, f"{rel}.jsonl:{line_number}", error)
                continue
            for suffix, author, text in found:
                origin_id = f"{rel}/{suffix}"
                yield record_line(text, ORIGIN_SYSTEM, origin_id, origin_id, time, author, counts)


def all_records(root, tool_calls, counts, *, limit=None, changed_since_ns=None):
    files = newest(session_files(root), limit, lambda pair: os.stat(pair[0]).st_mtime_ns)
    for path, rel in files:
        if changed_since_ns is not None:
            info = os.stat(path)
            if max(info.st_mtime_ns, info.st_ctime_ns) < changed_since_ns:
                continue
        counts["files"] += 1
        yield from records(path, rel, tool_calls, counts)


def main(argv):
    changed_since_ns = None
    if len(argv) == 3 and argv[1] == "--changed-since-ns":
        try:
            changed_since_ns = int(argv[2])
        except ValueError:
            sys.exit("usage: claude_code.py ROOT [--tool-calls]")
        argv = argv[:1]
    if len(argv) not in (1, 2) or (len(argv) == 2 and argv[1] != "--tool-calls"):
        sys.exit("usage: claude_code.py ROOT [--tool-calls]")
    counts = new_counts()
    write_lines(all_records(argv[0], len(argv) == 2, counts, changed_since_ns=changed_since_ns), counts)


if __name__ == "__main__":
    main(sys.argv[1:])
