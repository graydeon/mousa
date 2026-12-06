#!/usr/bin/env python3
"""Session record stream on stdin -> one Markdown file per raw session file under OUT.

    python3 claude_code.py ~/.claude/projects \\
      | python3 session_files.py OUT --raw 'claude-code=~/.claude/projects/{id}.jsonl'

Reads the records any reader in this folder writes. Readers scrub the text; this script
writes it as is. An origin_id starts with the project, followed by the session file ID
and the turn ID.

Layout: OUT/<origin_system>/<YYYY-MM>/<project>/<rest of the file id>.md, where the month
is the time of the session's first record in stream order. A session over PART_BYTES
continues in <name>-p01.md, <name>-p02.md and so on; the first part keeps its name, so a
session that grows changes only its last part and adds new ones. --raw SYSTEM=TEMPLATE
says where a harness keeps its raw files. Use a {id} template for Claude Code and OMP;
for Codex, Hermes, Devin, Grok Build, Pi and Gemini CLI give the reader's ROOT (defaults to
~/.codex, ~/.hermes, ~/.local/share/devin/cli/transcripts, ~/.grok/sessions,
~/.pi/agent/sessions and ~/.gemini/tmp).

Writes only files whose bytes changed, each through a hidden temporary file in the same
folder and a rename, so a reader never sees half a file. A session missing from the stream
stays as it was. A session whose tree files hold a turn (a heading's line id) that the new
stream lacks keeps its files, is reported on stderr, and the run exits 1 at the end;
--allow-fewer replaces it anyway. Devin is the exception: when a step id disappears, headings already in the tree stay and unmatched stream turns are appended. Once a session's new files hold every turn its old files
held, part files beyond the new part count are removed: their turns live on in the new parts.
Folders are 0700 and files 0600. Reads the whole stream before writing anything, so a bad
record stops the run with no file touched.
"""
import argparse
import datetime
import json
import os
import re
import sys
import tempfile
from collections import Counter

PART_BYTES = 900_000
HEADING = re.compile(rb"^## \d{4}-\d\d-\d\dT\d\d:\d\dZ .* (\S+)$", re.MULTILINE)
# A text line that starts like a turn heading gets one leading space, so only real headings match.
HEADING_IN_TEXT = re.compile(r"^(?=## \d{4}-\d\d-\d\dT\d\d:\d\dZ )", re.MULTILINE | re.ASCII)
GROK_LEGACY_TURN = re.compile(
    r"^## (\d{4}-\d\d-\d\dT\d\d:\d\dZ) (.*?) (L\d+|R\d+|C\d+T\d+)\n\n(.*?)(?=^## \d{4}-\d\d-\d\dT\d\d:\d\dZ |\Z)",
    re.MULTILINE | re.DOTALL,
)
DEVIN_TURN = re.compile(
    r"^## (\d{4}-\d\d-\d\dT\d\d:\d\dZ) (.*?) (S\d+)\n\n(.*?)(?=^## \d{4}-\d\d-\d\dT\d\d:\d\dZ |\Z)",
    re.MULTILINE | re.DOTALL,
)
TRACE = "trace: grep -n -m1 '<line id from a turn heading>' <raw file>\n"


def session_key(record):
    """(origin_system, file id, line id) of a record; refuses ids that would leave OUT."""
    system, origin_id = record["origin_system"], record["origin_id"]
    parts = origin_id.split("/")
    if len(parts) < 3 or any(p in ("", ".", "..") for p in parts + [system]) or "/" in system:
        raise ValueError(f"origin_id needs <project>/<file>/<line> with plain segments: {system} {origin_id!r}")
    if system == "hermes":
        # A Hermes tool call appends /<call id> to its parent message's origin ID.
        return system, "/".join(parts[:2]), "/".join(parts[2:])
    return system, "/".join(parts[:-1]), parts[-1]


def minute(microseconds):
    """Unix microseconds -> '2026-11-28T04:13Z'."""
    moment = datetime.datetime.fromtimestamp(microseconds // 1_000_000, datetime.timezone.utc)
    return moment.strftime("%Y-%m-%dT%H:%MZ")


def read_sessions(lines):
    """{(system, file id): [(time, author, line id, text), ...]} in stream order."""
    sessions = {}
    for number, line in enumerate(lines, 1):
        if not line.strip():
            continue
        try:
            record = json.loads(line)
            system, file_id, line_id = session_key(record)
            turn = (int(record["time"]), record["author"], line_id, record["text"])
        except (ValueError, KeyError, TypeError) as error:
            sys.exit(f"stdin line {number}: {error}")
        sessions.setdefault((system, file_id), []).append(turn)
    return sessions


def source_header(system, file_id, line_id, raw_templates, historical=False):
    """Raw locator and the steps for finding a turn in it."""
    project, rest = file_id.split("/", 1)
    if system == "devin":
        root = os.path.abspath(raw_templates.get(system) or os.path.expanduser("~/.local/share/devin/cli/transcripts"))
        header = (f"raw: {root}/{rest}.json\n"
                  "trace: For heading S<n>, find n in steps[].step_id.\n")
        if historical:
            header += "trace: A missing step_id is a historical turn kept after the transcript rewrote its steps.\n"
        return header
    if system == "grok-build":
        root = os.path.abspath(raw_templates.get(system) or os.path.expanduser("~/.grok/sessions"))
        header = (f"raw: {root}/{rest}/chat_history.jsonl\n"
                  "trace: L<n> is physical line n; use sed -n '<n>p'.\n")
        if line_id.startswith("U"):
            header += (f"raw updates: {root}/{rest}/updates.jsonl\n"
                       "trace: U<n> is physical line n in updates.jsonl.\n"
                       "trace: After compaction, old L<n>, R<n> and C<n>T<n> IDs refer to historical chat rows or segments.\n")
        return (header +
                "time: Grok Build has no per-message time. Headings show session creation from summary.json; "
                "1970-01-01T00:00Z is a placeholder when creation time is unavailable.\n")
    if system == "pi":
        root = os.path.abspath(raw_templates.get(system) or os.path.expanduser("~/.pi/agent/sessions"))
        return (f"raw: {root}/{file_id}.jsonl\n"
                "trace: Match the heading ID to the top-level id of a message row.\n"
                "author: Pi labels user messages by role; the role does not identify who sent them. "
                "Assistant labels use message.model or assistant.\n")
    if system == "gemini-cli":
        root = os.path.abspath(raw_templates.get(system) or os.path.expanduser("~/.gemini/tmp"))
        base = f"{root}/{project}/chats/{rest}"
        return (f"raw: {base}.jsonl\n"
                f"raw legacy: {base}.json\n"
                "trace: Match the heading ID to the latest valid visible JSONL message row. "
                "If none, match messages[].id in legacy JSON. Compare the heading time and scrubbed text "
                "if a source has changed.\n"
                "author: Gemini CLI labels user messages by type; the type does not identify who sent them. "
                "Assistant labels use model or assistant.\n")
    if system in ("codex", "hermes"):
        root = os.path.abspath(raw_templates.get(system) or os.path.expanduser(f"~/.{system}"))
    if system == "codex":
        return (
            f"raw: rollout for session {rest} under {root}/sessions or {root}/archived_sessions\n"
            "trace: Find a rollout-*.jsonl or rollout-*.jsonl.zst containing the session ID in its name. "
            "If needed, match the ID in session_meta.payload.id (or session_id).\n"
            "trace: For .zst, read with zstd -dc first. L<n> is physical line n; use sed -n '<n>p'. "
            "Otherwise match the heading ID in payload.id or payload.call_id. "
            "If both archived and active copies exist, check both.\n"
        )
    if system == "hermes":
        if re.fullmatch(r"L[0-9]+", line_id.partition("/")[0]):
            locator = (f"raw: {root}/sessions/session_*.json (session_id: {rest})\n"
                       "trace: Match session_id, then read messages[n-1] for heading L<n>.\n"
                       "time: This JSON has no per-message time; headings show the session start.\n")
        else:
            if project == "default":
                raw = f"{root}/state.db or {root}/profiles/default/state.db"
            else:
                raw = f"{root}/profiles/{project}/state.db"
            locator = (f"raw: {raw}\n"
                       "trace: In the database, match the session ID to messages.session_id "
                       "and the heading ID to messages.id (read-only).\n")
        return (locator + "trace: For a tool call, use the heading ID before the slash.\n"
                "author: Hermes does not record a per-message author; labels are inferred, "
                "and user does not prove a person typed it. Assistant labels use the session model.\n")
    raw = raw_templates[system].replace("{id}", file_id) if system in raw_templates else f"{system}:{file_id}"
    return f"raw: {raw}\n{TRACE}"


def render(system, file_id, turns, raw_templates, historical=False):
    """{relative path: bytes} for one session's part files."""
    project, rest = file_id.split("/", 1)
    header_id = turns[0][2]
    if system == "grok-build":
        for turn in turns:
            if turn[2].startswith("U"):
                header_id = turn[2]
                break
    source = source_header(system, file_id, header_id, raw_templates, historical)
    base = f"{system}/{minute(turns[0][0])[:7]}/{project}/{rest}"
    parts, blocks, size = [], [], 0
    for time, author, line_id, text in turns:
        block = f"\n## {minute(time)} {author} {line_id}\n\n{HEADING_IN_TEXT.sub(' ', text)}\n".encode()
        if blocks and size + len(block) > PART_BYTES:
            parts.append(blocks)
            blocks, size = [], 0
        blocks.append(block)
        size += len(block)
    parts.append(blocks)
    files = {}
    for number, blocks in enumerate(parts):
        header = f"# {system} session {rest} part {number + 1}\nproject: {project}\n{source}"
        name = f"{base}.md" if number == 0 else f"{base}-p{number:02d}.md"
        files[name] = header.encode() + b"".join(blocks)
    return files


def turn_from_heading(stamp, author, line_id, body):
    time = int(datetime.datetime.fromisoformat(stamp).timestamp()) * 1_000_000
    return time, author, line_id, body.removesuffix("\n").removesuffix("\n")


def append_unmatched(kept, turns):
    """Append stream turns whose user-bit and text are not already in kept, one copy each."""
    matches = Counter((author == "user", text) for _, author, _, text in kept)
    merged = list(kept)
    for time, author, line_id, text in turns:
        key = (author == "user", HEADING_IN_TEXT.sub(" ", text))
        if matches[key]:
            matches[key] -= 1
            continue
        merged.append((time, author, line_id, text))
    return merged


def preserve_grok_turns(paths, turns):
    """Keep pre-compaction legacy turns and append only update turns without an exact match."""
    legacy = []
    for path in paths:
        with open(path, encoding="utf-8") as part:
            text = part.read()
        for stamp, author, line_id, body in GROK_LEGACY_TURN.findall(text):
            legacy.append(turn_from_heading(stamp, author, line_id, body))
    return append_unmatched(legacy, turns)


def preserve_devin_turns(paths, turns):
    """Keep headings whose step id the stream dropped, then append unmatched stream turns."""
    stream_ids = {turn[2] for turn in turns}
    kept = []
    for path in paths:
        with open(path, encoding="utf-8") as part:
            text = part.read()
        for stamp, author, line_id, body in DEVIN_TURN.findall(text):
            turn = turn_from_heading(stamp, author, line_id, body)
            if line_id not in stream_ids:
                kept.append(turn)
    return append_unmatched(kept, turns)


def part_paths(first_part):
    """Existing part files of a session: <name>.md, then <name>-p01.md, -p02.md ... while they exist."""
    paths, path = [], first_part
    while os.path.exists(path):
        paths.append(path)
        path = f"{first_part[:-3]}-p{len(paths):02d}.md"
    return paths


def line_ids(paths):
    """Line ids of the turn headings in the given files."""
    ids = set()
    for path in paths:
        with open(path, "rb") as part:
            ids.update(HEADING.findall(part.read()))
    return ids


def write_if_changed(path, data):
    """Write data to path through a temporary file and a rename, unless path already holds it."""
    try:
        with open(path, "rb") as existing:
            if existing.read() == data:
                return False
    except FileNotFoundError:
        pass
    folder = os.path.dirname(path)
    os.makedirs(folder, exist_ok=True)
    handle, temporary = tempfile.mkstemp(dir=folder, prefix="." + os.path.basename(path) + ".", suffix=".tmp")
    try:
        with os.fdopen(handle, "wb") as out:
            out.write(data)
            out.flush()
            os.fsync(out.fileno())
        os.replace(temporary, path)
    except BaseException:
        os.unlink(temporary)
        raise
    return True


def main(argv):
    parser = argparse.ArgumentParser(description="Write one Markdown file per session from records on stdin.")
    parser.add_argument("out", help="tree root")
    parser.add_argument("--raw", action="append", default=[], metavar="SYSTEM=TEMPLATE",
                        help="raw file template ({id} is the file id), or source root for Codex, Hermes, Devin, Grok Build, Pi or Gemini CLI")
    parser.add_argument("--allow-fewer", action="store_true",
                        help="replace a session even when the stream lacks turns its tree files hold")
    args = parser.parse_args(argv)
    raw_templates = {}
    for pair in args.raw:
        system, _, template = pair.partition("=")
        raw_templates[system] = os.path.expanduser(template)
    sys.stdin.reconfigure(encoding="utf-8")
    sessions = read_sessions(sys.stdin)
    os.umask(0o077)
    os.makedirs(args.out, exist_ok=True)
    os.chmod(args.out, 0o700)
    counts = {"sessions": len(sessions), "written": 0, "unchanged": 0, "removed": 0, "kept": 0}
    for (system, file_id), turns in sessions.items():
        files = [(os.path.join(args.out, name), data) for name, data in render(system, file_id, turns, raw_templates).items()]
        old_paths = part_paths(files[0][0])
        historical = False
        if (system == "grok-build" and not args.allow_fewer
                and any(turn[2].startswith("U") for turn in turns) and old_paths):
            turns = preserve_grok_turns(old_paths, turns)
            files = [(os.path.join(args.out, name), data) for name, data in render(system, file_id, turns, raw_templates).items()]
        elif (system == "devin" and not args.allow_fewer and old_paths
                and line_ids(old_paths) - {turn[2].encode() for turn in turns}):
            stream_ids = {turn[2] for turn in turns}
            turns = preserve_devin_turns(old_paths, turns)
            historical = any(turn[2] not in stream_ids for turn in turns)
            files = [(os.path.join(args.out, name), data) for name, data in
                     render(system, file_id, turns, raw_templates, historical).items()]
        old, new = line_ids(old_paths), {turn[2].encode() for turn in turns}
        if old - new and not args.allow_fewer:
            print(f"kept {files[0][0]}: tree has {len(old)} turns, stream has {len(new)}, "
                  f"{len(old - new)} missing; --allow-fewer replaces it", file=sys.stderr)
            counts["kept"] += 1
            continue
        for path, data in files:
            counts["written" if write_if_changed(path, data) else "unchanged"] += 1
        for path in old_paths[len(files):]:
            os.remove(path)
            counts["removed"] += 1
    print(json.dumps(counts), file=sys.stderr)
    if counts["kept"]:
        sys.exit(1)


if __name__ == "__main__":
    main(sys.argv[1:])
