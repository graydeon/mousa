#!/usr/bin/env python3
"""Collect log and data streams into plain day files, one config line per stream."""
import argparse
from datetime import datetime, timezone
import fcntl
import gzip
import os
from pathlib import Path
import re
import shlex
import subprocess
import sys
import time

sys.path.insert(0, str(Path(__file__).resolve().parent.parent / "sessions"))
from scrub import scrub  # noqa: E402

NAME_RE = re.compile(r"[a-z0-9][a-z0-9._-]*\Z")
UNITS = {"s": 1, "m": 60, "h": 3600, "d": 86400}


def parse_config(path):
    streams = {}
    for number, line in enumerate(Path(path).read_text().splitlines(), 1):
        if not line.strip() or line.lstrip().startswith("#"):
            continue
        fields = shlex.split(line)
        if len(fields) not in (3, 4):
            raise ValueError(f"{path}:{number}: want: name every command [text-filter]")
        name, every = fields[0], fields[1]
        if not NAME_RE.match(name) or name in streams:
            raise ValueError(f"{path}:{number}: bad or repeated name: {name}")
        if every != "ask":
            match = re.fullmatch(r"(\d+)([smhd])", every)
            if not match or int(match[1]) == 0:
                raise ValueError(f"{path}:{number}: every is ask or a number with s, m, h or d: {every}")
            every = int(match[1]) * UNITS[match[2]]
        streams[name] = (every, fields[2], fields[3] if len(fields) == 4 else None)
    return streams


def when(text):
    if text.isdigit():
        return int(text)
    moment = datetime.fromisoformat(text)
    if moment.tzinfo is None:
        moment = moment.replace(tzinfo=timezone.utc)
    return int(moment.timestamp())


def utc(seconds, fmt="%Y-%m-%dT%H:%M:%SZ"):
    return datetime.fromtimestamp(seconds, timezone.utc).strftime(fmt)


def replace(path, text):
    temp = path.with_name(f".{path.name}.tmp")
    temp.write_text(text)
    os.replace(temp, path)


def run(name, stream, since, until, cursor, timeout):
    """Run one window. Return (raw, text, cursor) or raise RuntimeError."""
    _, command, text_filter = stream
    env = dict(os.environ, SINCE=str(since), UNTIL=str(until), CURSOR=cursor, STREAM=name)
    try:
        result = subprocess.run(command, shell=True, env=env, stdout=subprocess.PIPE, timeout=timeout)
        if result.returncode:
            raise RuntimeError(f"command exit {result.returncode}")
        raw = result.stdout
        # A source with its own cursor (journalctl --show-cursor) ends with "-- cursor: X".
        head, _, tail = raw.rstrip(b"\n").rpartition(b"\n")
        if tail.startswith(b"-- cursor: "):
            cursor = tail[11:].decode()
            head = head.rstrip(b"\n")  # blank lines before the cursor line are dropped
            raw = head + b"\n" if head else b""
        text = raw
        if text_filter:
            result = subprocess.run(text_filter, shell=True, env=env, input=raw,
                                    stdout=subprocess.PIPE, timeout=timeout)
            if result.returncode:
                raise RuntimeError(f"text filter exit {result.returncode}")
            text = result.stdout
    except subprocess.TimeoutExpired:
        raise RuntimeError(f"timed out after {timeout} s") from None
    text, _ = scrub(text.decode("utf-8", "replace"))
    if text and not text.endswith("\n"):
        text += "\n"
    return raw, text, cursor


def keep(folder, stem, raw, text, mode):
    if raw:
        with gzip.open(folder / f"{stem}.raw.gz", mode + "b") as out:
            out.write(raw)
    if text:
        with open(folder / f"{stem}.log", mode) as out:
            out.write(text)


def catalog(root, streams):
    lines = ["# name every last-until days text-bytes last-run(status/time)\n"]
    for name, (every, _, _) in streams.items():
        folder = root / name
        cursor = folder / "cursor"
        last = folder / "last"
        logs = list(folder.glob("*.log"))
        lines.append(" ".join((
            name, "ask" if every == "ask" else f"{every}s",
            utc(int(cursor.read_text())) if cursor.exists() else "-",
            str(len(logs)), str(sum(p.stat().st_size for p in logs)),
            "/".join(last.read_text().split()[2::-2]) if last.exists() else "-",
        )) + "\n")
    replace(root / "CATALOG", "".join(lines))


def main(argv):
    parser = argparse.ArgumentParser(description="Collect due streams, or run named streams now.")
    parser.add_argument("names", nargs="*", help="streams to run now (default: every due stream)")
    parser.add_argument("--config", default="~/.config/mousa/streams")
    parser.add_argument("--root", default="~/.local/share/mousa/streams")
    parser.add_argument("--since", type=when, help="window start, Unix seconds or ISO time (UTC if no zone)")
    parser.add_argument("--until", type=when, help="window end, default now")
    parser.add_argument("--timeout", type=int, default=600, help="seconds per command")
    args = parser.parse_args(argv)
    os.umask(0o077)
    try:
        streams = parse_config(os.path.expanduser(args.config))
    except (OSError, ValueError) as error:
        parser.error(str(error))
    unknown = [name for name in args.names if name not in streams]
    if unknown:
        parser.error(f"unknown stream: {' '.join(unknown)}")
    if args.since is not None and not args.names:
        parser.error("--since needs stream names")
    root = Path(os.path.expanduser(args.root))
    root.mkdir(parents=True, exist_ok=True)
    lock = open(root / ".lock", "w")
    fcntl.flock(lock, fcntl.LOCK_EX)

    now = int(time.time())
    failed = False
    for name in args.names or streams:
        every = streams[name][0]
        folder = root / name
        folder.mkdir(exist_ok=True)
        cursor = folder / "cursor"
        source_cursor = folder / "source-cursor"
        asked = args.since is not None
        if asked:
            since, until = args.since, args.until or now
        elif every == "ask" and not args.names:
            continue
        else:
            until = now
            if cursor.exists():
                since = int(cursor.read_text())
            elif every == "ask":
                print(f"{name}: an ask stream needs --since", file=sys.stderr)
                failed = True
                continue
            else:
                since = now - every
            if not args.names and until - since < every:
                continue
        if until <= since:
            print(f"{name}: empty window", file=sys.stderr)
            failed = True
            continue
        started = time.monotonic()
        try:
            saved = "" if asked or not source_cursor.exists() else source_cursor.read_text().strip()
            raw, text, new_cursor = run(name, streams[name], since, until, saved, args.timeout)
        except (OSError, RuntimeError) as error:
            print(f"{name}: {error}", file=sys.stderr)
            status, raw, text = "fail", b"", ""
            failed = True
        else:
            status = "ok"
            if asked:  # A window asked for by hand is its own file, so asking again replaces it.
                keep(folder, f"{utc(since, '%Y%m%dT%H%M%SZ')}-{utc(until, '%Y%m%dT%H%M%SZ')}", raw, text, "w")
            else:
                keep(folder, utc(until - 1, "%Y-%m-%d"), raw, text, "a")
                if new_cursor != saved:
                    replace(source_cursor, f"{new_cursor}\n")
                replace(cursor, f"{until}\n")
        line = (f"{utc(now)} {name} {status} {utc(since)} {utc(until)} "
                f"{text.count(chr(10))} {len(raw)} {time.monotonic() - started:.1f}\n")
        with open(root / "runs.log", "a") as out:
            out.write(line)
        replace(folder / "last", line)
    catalog(root, streams)
    return int(failed)


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
