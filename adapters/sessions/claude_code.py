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
import datetime
import glob
import hashlib
import json
import os
import re
import sys

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from scrub import scrub

ORIGIN_SYSTEM = "claude-code"
MAX_LINE_BYTES = 1024 * 1024  # Mousa's limit for one JSONL line
CUT_MARKER = "\n[cut by adapter: {kept} of {total} bytes kept; full text in the session file]"
MAX_PATH_BYTES = 256  # Mousa's limit for a path


def path_segment(name):
    """A name as a Mousa path segment: lowercase letters, digits, '.', '_' and '-', not starting with '.' or '-'."""
    segment = re.sub(r"[^a-z0-9._-]", "-", name.lower()).lstrip(".-")
    return segment or "_"


def store_path(origin_id):
    """The Mousa path for a record: claude-code/<project>/<session>/.../<uuid>, lowercased.

    origin_id keeps the exact file name; the path is a readable label that a query
    hit shows. A project name too long for the 256-byte limit is shortened and gets
    a hash of its full name, so the path stays the same on every run.
    """
    project, rest = origin_id.split("/", 1)
    tail = "/".join(path_segment(part) for part in rest.split("/"))
    project_segment = path_segment(project)
    room = MAX_PATH_BYTES - len(f"{ORIGIN_SYSTEM}//{tail}")
    if len(project_segment) > room:
        digest = hashlib.sha256(project.encode()).hexdigest()[:8]
        project_segment = project_segment[: max(room - 9, 1)].rstrip(".-") + "-" + digest
    return f"{ORIGIN_SYSTEM}/{project_segment}/{tail}"


def session_files(root):
    """Session files under root, sorted, as (path, rel) with rel lacking .jsonl."""
    paths = glob.glob(os.path.join(root, "*", "*.jsonl"))
    paths += glob.glob(os.path.join(root, "*", "*", "subagents", "*.jsonl"))
    return sorted((p, os.path.relpath(p, root)[: -len(".jsonl")]) for p in paths)


def microseconds(iso_time):
    """'2026-11-02T10:00:05.250Z' -> integer Unix microseconds."""
    moment = datetime.datetime.fromisoformat(iso_time.replace("Z", "+00:00"))
    whole_seconds = int(moment.replace(microsecond=0).timestamp())
    return whole_seconds * 1_000_000 + moment.microsecond


def text_of(content):
    """Text of a message: a plain string, or the text blocks of a list joined by a blank line."""
    if isinstance(content, str):
        return content.strip()
    if not isinstance(content, list):
        return ""
    texts = [b.get("text", "").strip() for b in content if isinstance(b, dict) and b.get("type") == "text"]
    return "\n\n".join(t for t in texts if t)


def tool_call_text(name, tool_input):
    """One line: tool name and the argument that says what it did."""
    if not isinstance(tool_input, dict):
        tool_input = {}
    for key in ("command", "file_path", "pattern", "url", "query", "prompt"):
        if isinstance(tool_input.get(key), str):
            argument = tool_input[key]
            break
    else:
        argument = json.dumps(tool_input, sort_keys=True)
    return f"{name}: " + " ".join(argument.split())[:500]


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


def sent_bytes(line):
    """Bytes the line takes as Mousa sends it to a served store.

    The served client re-encodes each line with Go's encoder, which writes <, > and &
    as 6-byte \\u003c escapes and U+2028/U+2029 as 6 bytes instead of 3, and the
    server applies the 1 MiB limit to that form. Fitting this size fits both paths.
    """
    html = line.count("<") + line.count(">") + line.count("&")
    separators = line.count("\u2028") + line.count("\u2029")
    return len(line.encode()) + 5 * html + 3 * separators


def fit_line(record):
    """The record as one JSON line, its text cut to fit Mousa's line limit. Returns (line, was_cut)."""
    line = json.dumps(record, ensure_ascii=False)
    if sent_bytes(line) <= MAX_LINE_BYTES:
        return line, False
    text = record["text"]
    total = len(text.encode())
    keep = len(text)
    while True:
        # Shrink by the overshoot; JSON escaping can make a character cost more than one byte.
        kept_text = text[:keep]
        record["text"] = kept_text + CUT_MARKER.format(kept=len(kept_text.encode()), total=total)
        line = json.dumps(record, ensure_ascii=False)
        overshoot = sent_bytes(line) - MAX_LINE_BYTES
        if overshoot <= 0:
            return line, True
        keep -= max(overshoot // 6, 1)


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
                print(f"malformed: {rel}.jsonl:{line_number}: {type(error).__name__}", file=sys.stderr)
                counts["malformed"] += 1
                continue
            for suffix, author, text in found:
                origin_id = f"{rel}/{suffix}"
                # Lone surrogates (from \ud800-style escapes) are not valid UTF-8; Mousa refuses them.
                clean_text = scrub(text)[0].encode("utf-8", "replace").decode()
                record = {
                    "text": clean_text,
                    "path": store_path(origin_id),
                    "time": time,
                    "author": author,
                    "origin_system": ORIGIN_SYSTEM,
                    "origin_id": origin_id,
                }
                line, was_cut = fit_line(record)
                counts["records"] += 1
                counts["cut"] += was_cut
                yield line


def main(argv):
    if len(argv) not in (1, 2) or (len(argv) == 2 and argv[1] != "--tool-calls"):
        sys.exit("usage: claude_code.py ROOT [--tool-calls]")
    root, tool_calls = argv[0], len(argv) == 2
    sys.stdout.reconfigure(encoding="utf-8")
    counts = {"files": 0, "records": 0, "malformed": 0, "cut": 0}
    for path, rel in session_files(root):
        counts["files"] += 1
        for line in records(path, rel, tool_calls, counts):
            sys.stdout.write(line + "\n")
    print(json.dumps(counts), file=sys.stderr)


if __name__ == "__main__":
    main(sys.argv[1:])
