#!/usr/bin/env python3
"""Codex sessions -> Mousa portable memory JSONL on stdout.

    python3 codex.py ~/.codex [--tool-calls] [--guardian-reviews] | python3 sync_batches.py -- mousa sync --source sessions --allow

Reads ROOT/sessions/YYYY/MM/DD/rollout-*.jsonl and ROOT/archived_sessions/**/rollout-*.jsonl
read-only, plain or zstd-compressed (.jsonl.zst, read with the external `zstd` binary;
Python 3.12's standard library has no zstd). One record per user or assistant message
that has text. Developer messages (instructions Codex sends the model), reasoning, tool
results and agent-to-agent messages are not copied. A forked subagent session starts with
a copy of its parent's history; those lines are skipped, the parent's file holds them.
With --tool-calls, each tool call also becomes one short record.
Guardian review sessions are skipped unless --guardian-reviews is given.

origin_id is <project>/<session id>/<message id> (<project> is the last folder of the
session's cwd, "-" if none; L<line number> for a line with no id), so it does not change
when Codex archives or compresses the file.
"""
import argparse
import glob
import json
import os
import re
import subprocess
import sys

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from common import malformed, microseconds, newest, new_counts, record_line, tool_call_text, write_lines

ORIGIN_SYSTEM = "codex"
TOOL_CALLS = ("function_call", "custom_tool_call", "local_shell_call")


def session_files(root):
    """Rollout files under root, sorted by name so output order is fixed."""
    paths = []
    for folder in ("sessions", "archived_sessions"):
        for pattern in ("rollout-*.jsonl", "rollout-*.jsonl.zst"):
            paths += glob.glob(os.path.join(root, folder, "**", pattern), recursive=True)
    return sorted(paths, key=lambda p: (os.path.basename(p), p))


def file_lines(path, counts):
    """The file's lines as text; .zst files go through `zstd -dc`.

    An unreadable file, or a damaged archive, is counted malformed; what did decompress is kept.
    """
    name = os.path.basename(path)
    try:
        if path.endswith(".zst"):
            done = subprocess.run(["zstd", "-dcq", path], stdout=subprocess.PIPE, stderr=subprocess.PIPE, check=False)
            if done.returncode != 0:
                malformed(counts, name, RuntimeError("zstd exit " + str(done.returncode)), read_error=True)
            text = done.stdout.decode("utf-8", "replace")
        else:
            with open(path, encoding="utf-8", errors="replace", newline="") as session:
                text = session.read()
    except OSError as error:
        malformed(counts, name, error)
        return []
    # Not splitlines(): it also splits at U+2028 and other characters a JSON string may hold.
    return text.split("\n")


def text_of(content):
    """Text blocks of a message joined by a blank line."""
    if not isinstance(content, list):
        return ""
    texts = [b.get("text", "").strip() for b in content
             if isinstance(b, dict) and b.get("type") in ("input_text", "output_text")]
    return "\n\n".join(t for t in texts if t)


def slug(name):
    return re.sub(r"[^a-z0-9]+", "-", name.lower()).strip("-")


def session_author(meta):
    """Who stands in the person's place in this session, when the session itself says it.

    It replaces "user" for messages a person would otherwise have typed; Codex's own
    context messages keep their harness:<kind>. None means a person.
    """
    source = meta.get("source")
    if meta.get("thread_source") == "guardian_review":
        return "harness:guardian-review"  # Codex's automatic review of an agent's request
    if isinstance(source, dict) and "subagent" in source:
        return "parent-agent"
    if source == "exec":
        return "sdk"  # codex exec: the prompt came on a command line
    return None


def user_author(payload, text):
    """Who wrote a user message: user, or harness:<kind> for context Codex added itself.

    Newer Codex marks each content item's kind: kinds starting user. (text, image,
    goal) came from the person; any other kind becomes the author, as
    harness:agents-md-instructions.
    Older files lack the kinds; there a leading <tag> or '# AGENTS.md' marks Codex's own text.
    """
    meta = payload.get("internal_chat_message_metadata_passthrough")
    kinds = meta.get("content_item_kinds") if isinstance(meta, dict) else None
    if isinstance(kinds, list) and kinds:
        other = [k for k in kinds if isinstance(k, str) and not k.startswith("user.")]
        if not other:
            return "user"
        return "harness:" + slug(other[0])
    tag = re.match(r"<([a-z_-]+)", text)
    if tag:
        return "harness:" + slug(tag.group(1))
    if text.startswith("# AGENTS.md"):
        return "harness:agents-md"
    return "user"


def records(path, counts, tool_calls, seen_ids, guardian_reviews=False):
    """JSON lines for one session file. Bad lines are reported on stderr and counted.

    A session can sit in more than one file (sessions/ and archived_sessions/, plain and
    .zst); each origin_id is emitted once, from the first file that has it.
    """
    name = os.path.basename(path)
    lines = file_lines(path, counts)
    session, project, fixed_author, history_end, model = None, "-", None, 0, "assistant"
    for index, raw in enumerate(lines):
        if not raw.strip():
            continue
        try:
            entry = json.loads(raw)
            if not isinstance(entry, dict):
                raise ValueError("not an object")
            kind, payload = entry.get("type"), entry.get("payload")
            if not isinstance(payload, dict):
                raise ValueError("no payload")
            if kind == "session_meta" and session is None:
                session_id = payload.get("id") or payload.get("session_id")
                if not isinstance(session_id, str) or not session_id:
                    raise ValueError("session_meta without id")
                session_id.encode("utf-8")  # a lone surrogate cannot go out as UTF-8
                session = session_id
                project = re.split(r"[\\/]", str(payload.get("cwd") or "").rstrip("\\/"))[-1] or "-"
                fixed_author = session_author(payload)
                if fixed_author == "harness:guardian-review" and not guardian_reviews:
                    return
                history_end = payload.get("subagent_history_start_ordinal") or 0
                continue
            if kind == "turn_context" and isinstance(payload.get("model"), str) and payload["model"]:
                model = payload["model"]
                continue
            if kind != "response_item":
                continue
            if int(entry.get("ordinal", index)) < history_end:
                continue  # copied from the parent session
            found = list(texts_of_item(payload, index, model, fixed_author, tool_calls))
            time = microseconds(entry["timestamp"]) if found else 0
            if found and session is None:
                raise ValueError("record before session_meta")
        except (ValueError, KeyError, TypeError, AttributeError) as error:
            malformed(counts, f"{name}:{index + 1}", error)
            continue
        for suffix, author, text in found:
            origin_id = f"{project}/{session}/{suffix}"
            if origin_id in seen_ids:
                continue
            seen_ids.add(origin_id)
            yield record_line(text, ORIGIN_SYSTEM, origin_id, origin_id, time, author, counts)


def texts_of_item(payload, index, model, fixed_author, tool_calls):
    """(id suffix, author, text) for each record one response item gives."""
    item_type, role = payload.get("type"), payload.get("role")
    suffix = str(payload.get("id") or f"L{index + 1}")
    suffix.encode("utf-8")
    if item_type == "message" and role in ("user", "assistant"):
        text = text_of(payload.get("content"))
        if text:
            if role == "assistant":
                yield suffix, model, text
            else:
                author = user_author(payload, text)
                yield suffix, fixed_author if author == "user" and fixed_author else author, text
    elif tool_calls and item_type in TOOL_CALLS:
        arguments = payload.get("arguments") or payload.get("input") or payload.get("action")
        if isinstance(arguments, str):
            try:
                arguments = json.loads(arguments)
            except ValueError:
                arguments = {"command": arguments}
        call_id = str(payload.get("call_id") or suffix)
        call_id.encode("utf-8")
        yield call_id, model, tool_call_text(payload.get("name") or item_type, arguments)


def all_records(root, tool_calls, counts, guardian_reviews=False, *, limit=None):
    seen_ids = set()
    files = newest(session_files(root), limit, lambda path: os.stat(path).st_mtime_ns)
    for path in files:
        counts["files"] += 1
        yield from records(path, counts, tool_calls, seen_ids, guardian_reviews)


def main(argv):
    parser = argparse.ArgumentParser(description="Read Codex sessions as JSONL.", allow_abbrev=False)
    parser.add_argument("root")
    parser.add_argument("--tool-calls", action="store_true", help="include tool calls")
    parser.add_argument("--guardian-reviews", action="store_true", help="include automatic review sessions")
    args = parser.parse_args(argv)
    counts = new_counts()
    write_lines(all_records(args.root, args.tool_calls, counts, args.guardian_reviews), counts)


if __name__ == "__main__":
    main(sys.argv[1:])
