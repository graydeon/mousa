#!/usr/bin/env python3
"""Hermes sessions -> Mousa portable memory JSONL on stdout.

    python3 hermes.py ~/.hermes [--tool-calls] | python3 sync_batches.py -- mousa sync --source sessions --allow

Reads ROOT/state.db (profile "default") and ROOT/profiles/<profile>/state.db, opened
read-only, and ROOT/sessions/session_*.json for older sessions no state.db holds.
One record per user or assistant message that has text; tool results are not copied.
With --tool-calls, each tool call also becomes one short record.

Hermes records no author on a message. A user message is `user` unless the session or
the message says otherwise: display_kind (a Hermes notice), the session's source
(subagent, cron, oneshot), or, as the fallback, a leading text Hermes is known to write.
The model is recorded per session, not per message, so every assistant line of a session
gets the session's model. The older JSON sessions record no time per message; their
records all carry the session's start time, which Hermes wrote as local time with no
zone and this reader reads in the local zone (set TZ to the zone Hermes ran in).
"""
import datetime
import glob
import json
import os
import sqlite3
import sys
import urllib.request

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from common import malformed, newest, new_counts, record_line, tool_call_text, write_lines

ORIGIN_SYSTEM = "hermes"

# Leading texts Hermes itself puts in the user's turn, and the harness kind each gets.
# Only used when the message's display_kind and the session's source say nothing.
HARNESS_PREFIXES = (
    ("[CONTEXT COMPACTION", "compaction"),
    ("This session is being continued", "compaction"),
    ("[Your active task list", "task-list"),
    ("[Continuing toward", "goal"),
    ("[Note: model", "model-note"),
    ("[System:", "system"),
    ("[IMPORTANT: Background", "background-process"),
    ("[IMPORTANT: The user has invoked", "skill"),
    ("[ASYNC DELEGATION", "async-delegation"),
    ("You've reached the maximum", "limit"),
)
SOURCE_AUTHORS = {"subagent": "parent-agent", "cron": "harness:cron", "oneshot": "sdk"}


def user_author(source, display_kind, text):
    """Who wrote a user message: user, parent-agent, sdk or harness:<kind>."""
    if display_kind == "steer":
        return "user"  # an out-of-band message the person sent mid-run
    if display_kind:
        return "harness:" + display_kind.replace("_", "-")
    if source in SOURCE_AUTHORS:
        return SOURCE_AUTHORS[source]
    for prefix, kind in HARNESS_PREFIXES:
        if text.startswith(prefix):
            return "harness:" + kind
    if text.startswith("@file:tickets/"):
        return "sdk"  # a pool ticket another agent filed
    return "user"


def microseconds(seconds):
    """Unix seconds as a float -> integer microseconds."""
    return round(float(seconds) * 1_000_000)


def tool_calls_of(raw):
    """(call id, name, arguments) for each call in a message's tool_calls (JSON text or a list)."""
    calls = json.loads(raw) if isinstance(raw, (str, bytes)) and raw else raw or []
    for call in calls if isinstance(calls, list) else []:
        function = call.get("function") or {}
        arguments = function.get("arguments") or call.get("arguments")
        if isinstance(arguments, str):
            try:
                arguments = json.loads(arguments)
            except ValueError:
                arguments = {"command": arguments}
        yield call.get("id"), function.get("name") or call.get("name") or "tool", arguments


def texts_of_message(source, model, role, content, display_kind, raw_calls, tool_calls):
    """(id suffix, author, text) for each record one message gives; suffix '' is the message."""
    text = content.strip() if isinstance(content, str) else ""
    if role == "user" and text:
        yield "", user_author(source, display_kind, text), text
    elif role == "assistant":
        author = model or "assistant"
        if text:
            yield "", author, text
        if tool_calls:
            for call_id, name, arguments in tool_calls_of(raw_calls):
                if call_id:
                    yield "/" + call_id, author, tool_call_text(name, arguments)


def databases(root):
    """(profile, path) for each state.db, default first, then profiles by name."""
    found = [("default", os.path.join(root, "state.db"))]
    found += [(p.split(os.sep)[-2], p) for p in sorted(glob.glob(os.path.join(root, "profiles", "*", "state.db")))]
    return [(profile, path) for profile, path in found if os.path.exists(path)]


def database_records(profile, path, counts, tool_calls, seen_sessions, *, limit=None):
    """Record lines for messages in one state.db, ordered by session and message id."""
    con = sqlite3.connect(f"file:{urllib.request.pathname2url(path)}?mode=ro", uri=True)
    try:
        columns = {row[1] for row in con.execute("pragma table_info(messages)")}
        display = "m.display_kind" if "display_kind" in columns else "NULL"
        ids = ()
        if limit is None:
            seen_sessions.update(row[0] for row in con.execute("select id from sessions"))
        else:
            session_columns = {row[1] for row in con.execute("pragma table_info(sessions)")}
            if "started_at" in session_columns:
                selected = "SELECT id FROM sessions ORDER BY started_at DESC, id DESC LIMIT ?"
            else:
                selected = ("SELECT s.id FROM sessions AS s LEFT JOIN (SELECT session_id, max(timestamp) AS latest"
                            " FROM messages GROUP BY session_id) AS m ON s.id=m.session_id"
                            " ORDER BY m.latest DESC, s.id DESC LIMIT ?")
            ids = tuple(row[0] for row in con.execute(selected, (limit,)))
            seen_sessions.update(ids)
            counts["files"] += len(ids)
            if not ids:
                return
        where = " where m.role in ('user', 'assistant')"
        if limit is not None:
            where += f" and m.session_id in ({','.join('?' for _ in ids)})"
        rows = con.execute(
            f"select m.session_id, m.id, m.role, m.content, m.timestamp, {display}, m.tool_calls,"
            " s.source, s.model from messages m left join sessions s on s.id = m.session_id"
            + where + " order by m.session_id, m.id", ids)
        for session, message_id, role, content, timestamp, display_kind, raw_calls, source, model in rows:
            try:
                found = list(texts_of_message(source, model, role, content, display_kind, raw_calls, tool_calls))
                time = microseconds(timestamp) if found else 0
            except (ValueError, TypeError, AttributeError, OverflowError) as error:
                malformed(counts, f"{profile}/state.db:messages.id={message_id}", error)
                continue
            for suffix, author, text in found:
                origin_id = f"{profile}/{session}/{message_id}{suffix}"
                yield record_line(text, ORIGIN_SYSTEM, origin_id, origin_id, time, author, counts)
    finally:
        con.close()


def json_records(path, counts, tool_calls, seen_sessions):
    """Record lines for one older session_*.json file whose session no state.db holds."""
    name = os.path.basename(path)
    try:
        with open(path, encoding="utf-8", errors="replace") as session_file:
            session = json.load(session_file)
        session_id = session["session_id"]
        messages = session["messages"]
        # Hermes wrote the machine's local time with no zone; a naive time is read in the
        # local zone (TZ) of the machine running this reader.
        start = datetime.datetime.fromisoformat(session["session_start"])
        time = microseconds(start.timestamp())
        if not isinstance(messages, list) or not isinstance(session_id, str):
            raise ValueError("messages is not a list or session_id is not text")
    except (OSError, ValueError, KeyError, TypeError) as error:
        malformed(counts, name, error)
        return
    if session_id in seen_sessions:
        return
    source = session.get("platform")
    for index, message in enumerate(messages, 1):
        try:
            found = list(texts_of_message(source, session.get("model"), message.get("role"), message.get("content"),
                                          None, message.get("tool_calls"), tool_calls))
        except (ValueError, TypeError, AttributeError) as error:
            malformed(counts, f"{name}:messages[{index - 1}]", error)
            continue
        for suffix, author, text in found:
            origin_id = f"default/{session_id}/L{index}{suffix}"
            yield record_line(text, ORIGIN_SYSTEM, origin_id, origin_id, time, author, counts)


def all_records(root, tool_calls, counts, *, limit=None):
    seen_sessions = set()
    for profile, path in databases(root):
        if limit is None:
            counts["files"] += 1
        try:
            yield from database_records(profile, path, counts, tool_calls, seen_sessions, limit=limit)
        except sqlite3.Error as error:  # a damaged or locked database; the others still run
            malformed(counts, f"{profile}/state.db", error, read_error=True)
    legacy = newest(sorted(glob.glob(os.path.join(root, "sessions", "session_*.json"))), limit,
                    lambda path: os.stat(path).st_mtime_ns)
    for path in legacy:
        counts["files"] += 1
        yield from json_records(path, counts, tool_calls, seen_sessions)


def main(argv):
    if len(argv) not in (1, 2) or (len(argv) == 2 and argv[1] != "--tool-calls"):
        sys.exit("usage: hermes.py ROOT [--tool-calls]")
    counts = new_counts()
    write_lines(all_records(argv[0], len(argv) == 2, counts), counts)


if __name__ == "__main__":
    main(sys.argv[1:])
