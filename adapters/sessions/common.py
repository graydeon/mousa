"""Record code every session reader shares: Mousa paths, times, the 1 MiB fit and the output loop.

A record is one JSON line with text, path, time, author, origin_system and origin_id.
origin_id keeps exact names; path is a lowercased label <origin_system>/<project>/<session>/.../<id>.
"""
import datetime
import hashlib
import json
import re
import sys

from scrub import scrub

MAX_LINE_BYTES = 1024 * 1024  # Mousa's limit for one JSONL line
CUT_MARKER = "\n[cut by adapter: {kept} of {total} bytes kept; full text in the session file]"
MAX_PATH_BYTES = 256  # Mousa's limit for a path


def path_segment(name):
    """A name as a Mousa path segment: lowercase letters, digits, '.', '_' and '-', not starting with '.' or '-'."""
    segment = re.sub(r"[^a-z0-9._-]", "-", name.lower()).lstrip(".-")
    return segment or "_"


def store_path(origin_system, label):
    """The Mousa path for a record: <origin_system>/<label>, each segment made path-safe.

    The label's first segment is the project. A project name too long for the
    256-byte limit is shortened and gets a hash of its full name, so the path stays
    the same on every run.
    """
    project, rest = label.split("/", 1)
    tail = "/".join(path_segment(part) for part in rest.split("/"))
    project_segment = path_segment(project)
    room = MAX_PATH_BYTES - len(f"{origin_system}//{tail}")
    if len(project_segment) > room:
        digest = hashlib.sha256(project.encode()).hexdigest()[:8]
        project_segment = project_segment[: max(room - 9, 1)].rstrip(".-") + "-" + digest
    return f"{origin_system}/{project_segment}/{tail}"


def microseconds(iso_time):
    """'2026-11-02T10:00:05.250Z' -> integer Unix microseconds; a time with no zone is UTC."""
    moment = datetime.datetime.fromisoformat(iso_time.replace("Z", "+00:00"))
    if moment.tzinfo is None:
        moment = moment.replace(tzinfo=datetime.timezone.utc)  # no zone: read as UTC on every host
    whole_seconds = int(moment.replace(microsecond=0).timestamp())
    return whole_seconds * 1_000_000 + moment.microsecond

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
    # Scrub before the cut: half a private key matches no rule.
    return f"{name}: " + " ".join(scrub(argument)[0].split())[:500]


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


def record_line(text, origin_system, origin_id, label, time, author, counts):
    """One scrubbed, fitted record line; counts records and cuts."""
    # Lone surrogates (from \ud800-style escapes) are not valid UTF-8; Mousa refuses them.
    clean_text = scrub(text)[0].encode("utf-8", "replace").decode()
    record = {
        "text": clean_text,
        "path": store_path(origin_system, label),
        "time": time,
        "author": author,
        "origin_system": origin_system,
        "origin_id": origin_id,
    }
    line, was_cut = fit_line(record)
    counts["records"] += 1
    counts["cut"] += was_cut
    return line


def malformed(counts, where, error, *, read_error=False):
    """Report one unreadable line or row on stderr and count it."""
    print(f"malformed: {where}: {type(error).__name__}", file=sys.stderr)
    counts["malformed"] += 1
    if "read_errors" in counts and (read_error or isinstance(error, OSError)):
        counts["read_errors"] += 1


def newest(sessions, limit, modified):
    if limit is None:
        return sessions
    return sorted(sessions, key=modified)[-limit:]


def new_counts():
    return {"files": 0, "records": 0, "malformed": 0, "cut": 0}


def write_lines(lines, counts):
    """Write record lines to stdout, then the counts as one JSON line on stderr."""
    sys.stdout.reconfigure(encoding="utf-8")
    for line in lines:
        sys.stdout.write(line + "\n")
    print(json.dumps(counts), file=sys.stderr)
