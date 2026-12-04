#!/usr/bin/env python3
"""Devin CLI transcripts -> Mousa portable memory JSONL on stdout.

    python3 devin.py --root ~/.local/share/devin/cli/transcripts \
      | python3 sync_batches.py -- mousa sync --source sessions --allow

Reads the direct *.json files under ROOT read-only, one record per user or agent step
that has message text. System steps, observations, reasoning and tool calls are not copied.
A truncated transcript is one malformed JSON object, not a JSONL file whose later lines can
be salvaged; it is reported once and the reader continues with the next file.
"""
import argparse
import json
from pathlib import Path
import sys

from common import malformed, microseconds, newest, new_counts, record_line, write_lines

ORIGIN_SYSTEM = "devin"
MAX_TIME = 2**53 - 1


def model_name(entry):
    name = entry.get("model_name") if isinstance(entry, dict) else None
    return name.strip() if isinstance(name, str) else ""


def records(path, counts):
    """JSON lines for one Devin transcript. A bad file or step is reported and skipped."""
    try:
        transcript = json.loads(path.read_bytes())
        if not isinstance(transcript, dict):
            raise ValueError("not an object")
        steps = transcript["steps"]
        if not isinstance(steps, list):
            raise ValueError("steps is not a list")
    except (OSError, ValueError, TypeError, KeyError) as error:
        malformed(counts, path.name, error)
        return

    session_model = model_name(transcript.get("agent"))
    for position, step in enumerate(steps, 1):
        try:
            if not isinstance(step, dict):
                raise ValueError("not an object")
            source = step.get("source")
            if source not in ("user", "agent"):
                continue
            message = step["message"]
            if not isinstance(message, str):
                raise TypeError("message is not text")
            text = message.strip()
            if not text:
                continue
            step_id = step["step_id"]
            if type(step_id) is not int or step_id < 0:
                raise ValueError("invalid step_id")
            time = microseconds(step["timestamp"])
            if not 0 < time <= MAX_TIME:
                raise ValueError("invalid timestamp")
        except (ValueError, TypeError, KeyError, AttributeError, OverflowError, OSError) as error:
            malformed(counts, f"{path.name}:steps[{position - 1}]", error)
            continue
        origin_id = f"transcripts/{path.stem}/S{step_id}"
        author = "user" if source == "user" else model_name(step) or session_model or "assistant"
        yield record_line(text, ORIGIN_SYSTEM, origin_id, origin_id, time, author, counts)


def all_records(root, counts, *, limit=None):
    paths = (path for path in sorted(root.glob("*.json")) if not path.is_symlink() and path.is_file())
    for path in newest(paths, limit, lambda path: path.stat().st_mtime_ns):
        counts["files"] += 1
        yield from records(path, counts)


def main(argv):
    parser = argparse.ArgumentParser(description="Read Devin CLI transcripts as JSONL.", allow_abbrev=False)
    parser.add_argument("--root", type=Path, default=Path.home() / ".local/share/devin/cli/transcripts",
                        help="transcript root")
    args = parser.parse_args(argv)
    counts = new_counts()
    write_lines(all_records(args.root.expanduser(), counts), counts)


if __name__ == "__main__":
    main(sys.argv[1:])
