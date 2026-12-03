#!/usr/bin/env python3
"""Feed JSONL on stdin to a sync command in batches that fit Mousa's per-invocation limits.

    python3 claude_code.py ROOT | python3 sync_batches.py -- mousa -store S sync --source sessions --allow

Runs the command once per batch and prints one JSON summary: batches and the
number of added, updated and unchanged items. Stops at the first failing batch
and exits with its code; batches already applied stay applied, and a rerun
replays them as unchanged.
"""
import json
import subprocess
import sys

MAX_RECORDS = 10_000  # Mousa: nonblank records per invocation
MAX_BYTES = 64 * 1024 * 1024  # Mousa: input bytes per invocation, line endings included


def batches(lines, max_records, max_bytes):
    """Group lines (each ending in a newline) into lists within both limits."""
    batch, size = [], 0
    for line in lines:
        if not line.strip():
            continue
        length = len(line.encode())
        if batch and (len(batch) == max_records or size + length > max_bytes):
            yield batch
            batch, size = [], 0
        batch.append(line)
        size += length
    if batch:
        yield batch


def sync(lines, cmd, max_records=MAX_RECORDS, max_bytes=MAX_BYTES):
    """Run cmd per batch. Returns (exit code, summary dict)."""
    summary = {"batches": 0, "added": 0, "updated": 0, "unchanged": 0}
    for batch in batches(lines, max_records, max_bytes):
        done = subprocess.run(cmd, input="".join(batch), capture_output=True, encoding="utf-8")
        if done.returncode != 0:
            sys.stderr.write(done.stderr)
            return done.returncode, summary
        result = json.loads(done.stdout)
        summary["batches"] += 1
        for key in ("added", "updated", "unchanged"):
            summary[key] += len(result.get(key, []))
    return 0, summary


def main(argv):
    if not argv or argv[0] != "--" or len(argv) < 2:
        sys.exit("usage: sync_batches.py -- CMD [ARGS...]")
    sys.stdin.reconfigure(encoding="utf-8")
    lines = (line if line.endswith("\n") else line + "\n" for line in sys.stdin)
    code, summary = sync(lines, argv[1:])
    print(json.dumps(summary))
    sys.exit(code)


if __name__ == "__main__":
    main(sys.argv[1:])
