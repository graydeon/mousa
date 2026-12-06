#!/usr/bin/env python3
"""Print what changed in the stream files: new error kinds first, then volume against the last days and kinds of line never seen before."""
import argparse
from datetime import datetime, timedelta, timezone
import gzip
import json
import os
from pathlib import Path
import re
import statistics
import sys

# Times, long numbers, decimals and hex IDs vary between lines of the same kind (condense folds on these).
VARIABLE = re.compile(
    r"\d{4}-\d\d-\d\d[T ]\d\d:\d\d:\d\d(?:[.,]\d+)?(?:Z|[+-]\d\d:?\d\d)?"  # ISO time
    r"|\d\d/\w{3}/\d{4}:\d\d:\d\d:\d\d(?: [+-]\d{4})?|\d\d:\d\d:\d\d(?:\.\d+)?"  # other times
    r"|[0-9a-fA-F]{8,}(?:-[0-9a-fA-F]{4,})*|\d+\.\d+(?!\.\d)|\d{4,}")
DIGITS = re.compile(r"\d+")
REPEAT = re.compile(r" \[x(\d+)\]\Z")  # written by bin/condense
ALARM = re.compile(r"error|fail|fatal|panic|denied|refused|timed out|unreachable|no route|critical|"
                   r"\boom\b|out of memory|segfault|corrupt|unhealthy|status[=:\" ]{1,3}5\d\d\b|\" 5\d\d\b",
                   re.IGNORECASE)


def normalize(line):
    """A line's kind for novelty: every number masked, so counters and serials do not make it new.
    A JSON log line's kind is its level, logger and message, not its per-request fields."""
    if line.startswith("{"):
        try:
            record = json.loads(line)
        except ValueError:
            record = None
        keys = [k for k in ("level", "logger", "msg", "message", "event", "error") if k in record] \
            if isinstance(record, dict) else []
        if keys:
            line = " ".join(f"{k}={record[k]}" for k in keys)
    return DIGITS.sub("#", VARIABLE.sub("#", line))


def read(path):
    """Yield (line number, text, count) for a day text file, plain or gzipped."""
    opener = gzip.open if path.suffix == ".gz" else open
    with opener(path, "rt", encoding="utf-8", errors="replace") as lines:
        for number, line in enumerate(lines, 1):
            line = line.rstrip("\n")
            repeat = REPEAT.search(line)
            yield number, (line[:repeat.start()] if repeat else line), int(repeat[1]) if repeat else 1


def day_file(folder, day):
    for name in (f"{day}.log", f"{day}.log.gz"):
        if (folder / name).exists():
            return folder / name
    return None


def digest(folder, day, history, fraction, top, ignore=None):
    """Return (report lines, whether the stream has earlier days, new error-like kinds as
    (count, line number, text)). Without earlier days every line is new, so only error-like
    kinds are shown and none counts as a new error."""
    today = day_file(folder, day)
    if today is None:
        return [], True, []
    seen, volumes = set(), []
    for back in range(1, history + 1):
        path = day_file(folder, (datetime.fromisoformat(day) - timedelta(days=back)).strftime("%Y-%m-%d"))
        if path:
            volume = 0
            for _, text, count in read(path):
                seen.add(normalize(text))
                volume += count
            volumes.append(volume)
    total, new = 0, {}
    for number, text, count in read(today):
        total += count
        key = normalize(text)
        if key not in seen and not (ignore and ignore.search(text)):
            entry = new.setdefault(key, [0, number, text])
            entry[0] += count
    report = []
    if volumes:
        expected = statistics.median(volumes) * fraction
        ratio = total / expected if expected else float("inf")
        if total >= 50 and (ratio >= 3 or ratio <= 1 / 3):
            report.append(f"  volume {total} lines, expected about {expected:.0f} ({ratio:.1f}x)")
        kinds = list(new.values())
    else:
        kinds = [e for e in new.values() if ALARM.search(e[2])]
    ranked = sorted(kinds, key=lambda e: -e[0] * (10 if ALARM.search(e[2]) else 1))
    for count, number, text in ranked[:top]:
        flag = "!" if ALARM.search(text) else " "
        report.append(f" {flag}{'new ' if volumes else ''}x{count} {today.parent.name}/{today.name}:{number}  {text[:200]}")
    if len(ranked) > top:
        report.append(f"  ... {len(ranked) - top} more {'new ' if volumes else 'error-like '}kinds of line")
    errors = [e for e in ranked if volumes and ALARM.search(e[2])]
    return report, bool(volumes), errors


def main(argv):
    parser = argparse.ArgumentParser(description="What changed in the stream files today.")
    parser.add_argument("--root", default="~/.local/share/mousa/streams")
    parser.add_argument("--day", help="UTC day YYYY-MM-DD, default today (compared pro rata)")
    parser.add_argument("--days", type=int, default=7, help="earlier days to compare with")
    parser.add_argument("--top", type=int, default=5, help="new kinds of line shown per stream")
    parser.add_argument("--ignore", default="~/.config/mousa/digest-ignore",
                        help="file of regular expressions, one per line, for lines never worth showing")
    parser.add_argument("--skip", action="append", default=[], metavar="NAME",
                        help="stream directory to leave out, besides digest (repeatable)")
    args = parser.parse_args(argv)
    skip = {"digest", *args.skip}
    root = Path(os.path.expanduser(args.root))
    ignore = None
    try:
        patterns = [line for line in Path(os.path.expanduser(args.ignore)).read_text().splitlines()
                    if line.strip() and not line.startswith("#")]
        ignore = re.compile("|".join(f"(?:{p})" for p in patterns)) if patterns else None
    except FileNotFoundError:
        pass
    except (OSError, re.error) as error:
        parser.error(f"--ignore: {error}")
    now = datetime.now(timezone.utc)
    day = args.day or now.strftime("%Y-%m-%d")
    midnight = datetime.fromisoformat(day).replace(tzinfo=timezone.utc)
    fraction = min(1.0, max((now - midnight).total_seconds() / 86400, 1 / 24))
    print(f"streams digest {day}, {fraction:.0%} of the day, against {args.days} days before"
          f" in {root} ('!' = error-like; raw: rg -z -F 'text' NAME/{day}.raw.gz)")
    quiet, fresh, sections, errors = 0, [], [], []
    for folder in sorted(p for p in root.iterdir() if p.is_dir() and p.name not in skip):
        report, history, new_errors = digest(folder, day, args.days, fraction, args.top, ignore)
        errors += [(count, f"{folder.name}/{day_file(folder, day).name}:{number}", text)
                   for count, number, text in new_errors]
        if not history:
            fresh.append(folder.name)
        if report:
            sections.append(folder.name + "\n" + "\n".join(report))
        else:
            quiet += 1
    if errors:
        # What is new leads: error kinds no earlier day of the same stream had.
        print(f"new error kinds, not in the {args.days} days before:")
        errors.sort(key=lambda e: -e[0])
        for count, where, text in errors[:15]:
            print(f" x{count} {where}  {text[:200]}")
        if len(errors) > 15:
            print(f" ... {len(errors) - 15} more")
        print()
    if fresh:
        print(f"no earlier days for {len(fresh)} streams; for those only error-like lines are shown")
    if sections:
        print("\n".join(sections))
    print(f"{quiet} streams with nothing to show")
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
