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
import shutil
import signal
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


def read_cursor(path):
    try:
        value = path.read_text(encoding="utf-8")
    except FileNotFoundError:
        return None
    if not re.fullmatch(r"-?[0-9]+\n", value):
        raise ValueError("invalid window cursor (expected Unix seconds followed by a newline)")
    seconds = int(value)
    utc(seconds)
    return seconds


def replace(path, text):
    temp = path.with_name(f".{path.name}.tmp")
    temp.write_text(text)
    os.replace(temp, path)


def shell(command, env, data, timeout, what):
    """Run a shell command; on timeout kill its whole process group (ssh, pipes)."""
    with subprocess.Popen(command, shell=True, env=env, stdin=subprocess.DEVNULL if data is None else subprocess.PIPE,
                          stdout=subprocess.PIPE, start_new_session=True) as process:
        try:
            out, _ = process.communicate(data, timeout=timeout)
        except subprocess.TimeoutExpired:
            os.killpg(process.pid, signal.SIGKILL)
            process.communicate()
            raise RuntimeError(f"{what} timed out after {timeout} s") from None
    if process.returncode:
        raise RuntimeError(f"{what} exit {process.returncode}")
    return out


def run(name, stream, since, until, cursor, timeout):
    """Run one window. Return (raw, text, cursor) or raise RuntimeError."""
    _, command, text_filter = stream
    env = dict(os.environ, SINCE=str(since), UNTIL=str(until), CURSOR=cursor, STREAM=name)
    raw = shell(command, env, None, timeout, "command")
    # A source with its own cursor (journalctl --show-cursor) ends with a cursor marker.
    head, _, tail = raw.rstrip(b"\n").rpartition(b"\n")
    marker = next((value for value in (b"-- cursor: ", b"-- cursor-bytes: ") if tail.startswith(value)), b"")
    if marker:
        try:
            cursor = tail[len(marker):].decode().strip()
        except UnicodeDecodeError:
            raise RuntimeError("source cursor is not UTF-8") from None
        if not cursor or "\r" in cursor:
            raise RuntimeError("invalid source cursor (expected one nonempty line)")
        if marker == b"-- cursor-bytes: ":
            raw = head
        else:
            head = head.rstrip(b"\n")  # blank lines before the cursor line are dropped
            raw = head + b"\n" if head else b""
    text = shell(text_filter, env, raw, timeout, "text filter") if text_filter else raw
    text, _ = scrub(text.decode("utf-8", "replace").replace("\x00", "\ufffd"))
    if text and not text.endswith("\n"):
        text += "\n"
    return raw, text, cursor


def rollback_outputs(states, touched):
    for path in touched:
        size = states[path]
        try:
            if size is None:
                path.unlink(missing_ok=True)
            else:
                with path.open("r+b") as out:
                    out.truncate(size)
        except OSError as error:
            print(f"{path}: rollback failed: {error}", file=sys.stderr)


def keep(folder, stem, raw, text, mode):
    raw_path = folder / f"{stem}.raw.gz"
    text_path = folder / f"{stem}.log"
    outputs = [(path, data, opener, suffix)
               for path, data, opener, suffix in ((raw_path, raw, gzip.open, "b"), (text_path, text, open, ""))
               if data or (mode == "w" and path.exists())]
    if mode == "a":
        states = {}
        for path, _, _, _ in outputs:
            try:
                states[path] = path.stat().st_size
            except FileNotFoundError:
                states[path] = None
        touched = []
        try:
            for path, data, opener, suffix in outputs:
                touched.append(path)
                with opener(path, mode + suffix) as out:
                    out.write(data)
        except OSError:
            rollback_outputs(states, touched)
            raise
        return

    staged = []
    try:
        for path, data, opener, suffix in outputs:
            temp = path.with_name(f".{path.name}.tmp")
            staged.append((temp, path))
            with opener(temp, "w" + suffix) as out:
                out.write(data)
        for temp, path in staged:
            os.replace(temp, path)
    finally:
        for temp, _ in staged:
            try:
                temp.unlink(missing_ok=True)
            except OSError as error:
                print(f"{temp}: cleanup failed: {error}", file=sys.stderr)


def compress(root, now, days):
    """Gzip day text files older than days; ripgrep -z still searches them."""
    cutoff = utc(now - days * 86400, "%Y-%m-%d")
    for path in root.glob("*/????-??-??.log"):
        if path.stem < cutoff:
            temp = path.with_name(f".{path.name}.gz.tmp")
            with open(path, "rb") as source, gzip.open(temp, "wb") as out:
                shutil.copyfileobj(source, out)
            os.replace(temp, path.with_name(path.name + ".gz"))
            path.unlink()


def catalog(root, streams):
    lines = ["# name every last-until days text-bytes last-run(status/time)\n"]
    for name, (every, _, _) in streams.items():
        folder = root / name
        cursor = folder / "cursor"
        last = folder / "last"
        logs = list(folder.glob("*.log")) + list(folder.glob("*.log.gz"))
        try:
            previous = read_cursor(cursor)
            last_until = utc(previous) if previous is not None else "-"
        except (OSError, ValueError, OverflowError):
            last_until = "invalid"
        lines.append(" ".join((
            name, "ask" if every == "ask" else f"{every}s",
            last_until,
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
    parser.add_argument("--until", type=when, help="window end for --since, default now")
    parser.add_argument("--gzip-after", type=int, default=7, metavar="DAYS", help="gzip day text files older than this")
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
    if args.until is not None and args.since is None:
        parser.error("--until requires --since")
    root = Path(os.path.expanduser(args.root))
    root.mkdir(parents=True, exist_ok=True)
    lock = open(root / ".lock", "w")
    fcntl.flock(lock, fcntl.LOCK_EX)

    now = int(time.time())
    failed = False
    for name in args.names or streams:
        every = streams[name][0]
        folder = root / name
        try:
            folder.mkdir(exist_ok=True)
        except OSError as error:
            print(f"{name}: {error}", file=sys.stderr)
            failed = True
            continue
        cursor = folder / "cursor"
        source_cursor = folder / "source-cursor"
        asked = args.since is not None
        if asked:
            since, until = args.since, (args.until if args.until is not None else now)
        elif every == "ask" and not args.names:
            continue
        else:
            until = now
            try:
                previous = read_cursor(cursor)
            except (OSError, ValueError, OverflowError) as error:
                print(f"{name}: {error}", file=sys.stderr)
                failed = True
                continue
            if previous is not None:
                since = previous
            elif every == "ask":
                print(f"{name}: an ask stream needs --since", file=sys.stderr)
                failed = True
                continue
            else:
                since = now - every
            # A timer fires up to a minute late or early: due within a fifth of the interval.
            if not args.names and until - since < every - every // 5:
                continue
        if until <= since:
            print(f"{name}: empty window", file=sys.stderr)
            failed = True
            continue
        started = time.monotonic()
        try:
            if asked or not source_cursor.exists():
                saved = ""
            else:
                saved = source_cursor.read_text(encoding="utf-8")
                if not saved.endswith("\n") or not saved[:-1].strip() or "\n" in saved[:-1]:
                    raise ValueError("invalid source cursor (expected one nonempty line)")
                saved = saved.strip()
            raw, text, new_cursor = run(name, streams[name], since, until, saved, args.timeout)
            if asked:  # A window asked for by hand is its own file, so asking again replaces it.
                keep(folder, f"{utc(since, '%Y%m%dT%H%M%SZ')}-{utc(until, '%Y%m%dT%H%M%SZ')}", raw, text, "w")
            else:
                keep(folder, utc(until - 1, "%Y-%m-%d"), raw, text, "a")
                if new_cursor != saved:
                    replace(source_cursor, f"{new_cursor}\n")
                replace(cursor, f"{until}\n")
        except (OSError, RuntimeError, ValueError) as error:
            print(f"{name}: {error}", file=sys.stderr)
            status, raw, text = "fail", b"", ""
            failed = True
        else:
            status = "ok"
        line = (f"{utc(now)} {name} {status} {utc(since)} {utc(until)} "
                f"{text.count(chr(10))} {len(raw)} {time.monotonic() - started:.1f}\n")
        try:
            with open(root / f"runs-{utc(now, '%Y-%m')}.log", "a") as out:
                out.write(line)
            replace(folder / "last", line)
        except OSError as error:
            print(f"{name}: {error}", file=sys.stderr)
            failed = True
    try:
        compress(root, now, args.gzip_after)
    except OSError as error:
        print(f"compress: {error}", file=sys.stderr)
        failed = True
    try:
        catalog(root, streams)
    except OSError as error:
        print(f"catalog: {error}", file=sys.stderr)
        failed = True
    return int(failed)


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
