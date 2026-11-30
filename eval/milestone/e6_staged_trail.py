"""Before/after contention benchmark for E6, the request stage.

`main` is the pinned base tree (argument: a `git archive` tarball of it); `e6`
is this tree. In the shared mode (one Store, as `mousa serve`) e6 enables the
stage with -stage; in the separate mode (16 CLI-like Stores) neither stages.
Synthetic data, as E4 and E5.
"""

import json
import os
from pathlib import Path
import shutil
import sqlite3
import statistics
import subprocess
import sys
import tarfile
import tempfile


ROOT = Path.cwd()
ENV = dict(os.environ, CGO_ENABLED="0", GOMAXPROCS="4")
WRITES = 1024
READS = 2048
PAIRS = 3
MODES = tuple(os.environ.get("E6_MODES", "shared separate").split())


def run(*args, env=ENV, cwd=ROOT, **kwargs):
    return subprocess.run(args, cwd=cwd, env=env, check=True, **kwargs)


def patch(text, anchor, extra):
    assert text.count(anchor) == 1, anchor
    return text.replace(anchor, anchor + extra)


def build(out, tree, label):
    cli, probe = out / f"{label}-cli", out / f"{label}-probe"
    run("go", "build", "-o", cli, "./cmd/mousa", cwd=tree)
    source = tree / "eval/milestone/contention_probe/main.go"
    text = source.read_text()
    text = patch(text, "var latencies []time.Duration", "\nvar successful []time.Duration")
    text = patch(text, "latencies = append(latencies, s.latency)",
                 "\nif s.err == \"\" { successful = append(successful, s.latency) }")
    text = patch(text, 'P99MS    float64        `json:"p99_ms"`', '\nP99SuccessMS *float64 `json:"p99_success_ms"`')
    text = patch(text, "p.PerSec = float64(len(in)) / span.Seconds()", """
    if len(successful) != 0 {
        slices.Sort(successful)
        value := ms(successful[(99*len(successful)+99)/100-1])
        p.P99SuccessMS = &value
    }""")
    replacement = out / f"{label}-probe.go"
    replacement.write_text(text)
    overlay = out / f"{label}-overlay.json"
    overlay.write_text(json.dumps({"Replace": {str(source): str(replacement)}}))
    run("go", "build", "-overlay", overlay, "-o", probe, "./eval/milestone/contention_probe", cwd=tree)
    return cli, probe


def corpus(path, count, name):
    with path.open("w") as output:
        for i in range(count):
            text = f"Case {name} {i} for topic{i % 113}.\n"
            text += f"The harbor wind and tides affect berth {i % 31} on Tuesday.\n" * 48
            print(json.dumps({"id": f"doc-{i:05}", "text": text}), file=output)


def probe_once(cli, probe, arm, mode, trial, out):
    store = out / f"{arm}-{mode}-{trial}.sqlite"
    shutil.copyfile(out / "seed.sqlite", store)
    args = [probe, "-bin", cli, "-store", store, "-source", "reader",
            "-queriers", os.environ.get("E6_QUERIERS", "16") if arm == "e6" else "16", "-queries", out / "terms",
            "-sync-source", "writer", "-sync-file", out / "write.jsonl",
            "-warmup", "3s", "-tail", "2s"]
    if mode == "shared":
        args.append("-shared")
        if arm == "e6":
            args.append("-stage")
    result = run(*args, capture_output=True, text=True, timeout=900)
    report = json.loads(result.stdout)
    sync_failed = report["sync"]["exit_code"] != 0
    during = report["during"]
    errors = sum(during["errors"].values())
    seconds = report["sync"]["wall_ms"] / 1000
    answered = sum(phase["queries"] - sum(phase["errors"].values())
                   for phase in report.values() if isinstance(phase, dict) and "queries" in phase and "errors" in phase)
    row = dict(arm=arm, mode=mode, pair=trial, sync_seconds=seconds, docs_s=WRITES / seconds,
               attempts=during["queries"], errors=during["errors"],
               successful_per_s=(during["queries"] - errors) / seconds,
               success_p50_ms=during["p50_ms"], success_p99_ms=during["p99_success_ms"],
               all_p99_ms=during["p99_ms"], max_ms=during["max_ms"], stages=report["stages"],
               sync_failed=sync_failed, sync_stderr=report["sync"].get("stderr_tail", "")[-200:] if sync_failed else "",
               answered=answered)
    with sqlite3.connect(f"{store.as_uri()}?mode=ro", uri=True) as db:
        receipts, changes, trails = [db.execute("SELECT count(*) FROM log WHERE kind = ?", (kind,)).fetchone()[0]
                                     for kind in ("ingest_receipt", "item_change", "trail")]
        assert sync_failed or receipts == changes == READS + WRITES, (receipts, changes)
    row["receipts"] = receipts
    row["trail_leaves"] = trails
    stage = Path(str(store) + ".stage")
    if stage.exists():
        with sqlite3.connect(f"{stage.as_uri()}?mode=ro", uri=True) as db:
            row["left_staged"] = db.execute("SELECT count(*) FROM staged").fetchone()[0]
    # Every answered query left exactly one trail leaf.
    row["trails_match_answers"] = trails == answered
    print("RUN", json.dumps(row), flush=True)
    if trial == 0:
        run(cli, "-store", store, "verify", stdout=subprocess.DEVNULL)
        print("VERIFY ok", arm, mode, flush=True)
    return row


def main():
    archive = Path(sys.argv[1]).resolve(strict=True)
    run("df", "-T", ".")
    with tempfile.TemporaryDirectory(dir=ROOT) as directory:
        out = Path(directory)
        base = out / "main-tree"
        base.mkdir()
        with tarfile.open(archive) as tar:
            tar.extractall(base, filter="data")
        bins = {"main": build(out, base, "main"), "e6": build(out, ROOT, "e6")}
        corpus(out / "write.jsonl", WRITES, "writer")
        corpus(out / "read.jsonl", READS, "reader")
        (out / "terms").write_text("".join(f"topic{i}\n" for i in range(113)))
        with (out / "read.jsonl").open() as seed:
            run(bins["main"][0], "-store", out / "seed.sqlite", "sync",
                "--source", "reader", "--allow", stdin=seed, stdout=subprocess.DEVNULL)
        assert not (out / "seed.sqlite-wal").exists()
        rows = []
        for mode in MODES:
            for trial in range(PAIRS):
                for arm in ("main", "e6")[::(-1 if trial % 2 else 1)]:
                    rows.append(probe_once(*bins[arm], arm, mode, trial, out))
        for mode in MODES:
            for arm in ("main", "e6"):
                selected = [row for row in rows if row["arm"] == arm and row["mode"] == mode]
                print("SYNCFAIL", mode, arm, sum(row["sync_failed"] for row in selected), "of", len(selected), flush=True)
                for metric in ("docs_s", "success_p50_ms", "success_p99_ms", "all_p99_ms", "successful_per_s"):
                    values = [row[metric] for row in selected if row[metric] is not None and not row["sync_failed"]]
                    print("MEDIAN", mode, arm, metric, statistics.median(values) if values else None, flush=True)


if __name__ == "__main__":
    main()
