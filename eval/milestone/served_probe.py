#!/usr/bin/env python3
"""Replay JSONL `/v1/query` request bodies against one `mousa serve`.

The workload file holds one JSON body per line, in the form `POST /v1/query`
accepts: `scope`, `text`, `budget_bytes` and `limit`. Each worker owns one
token and one persistent HTTP connection and walks the workload from its own
offset with a stride of the worker count. With --once the workers stop after
one pass; otherwise they run for --idle seconds, then an optional served sync
runs and the probe reports latency before and during it. Latency is the
HTTP round trip measured by the client.
"""
import argparse, http.client, json, subprocess, threading, time, urllib.parse
from pathlib import Path


def pct(v, q):
    return v[min(len(v) - 1, int(q * len(v)))] if v else 0.0


def summarize(samples, start, end):
    w = [s for s in samples if start <= s["at"] < end]
    lat = sorted(s["ms"] for s in w)
    ok = sorted(s["ms"] for s in w if not s["error"])
    errors = {}
    for s in w:
        if s["error"]:
            errors[s["error"]] = errors.get(s["error"], 0) + 1
    r = lambda x: round(x, 1)
    return {"queries": len(w), "p50_ms": r(pct(lat, .5)), "p90_ms": r(pct(lat, .9)), "p99_ms": r(pct(lat, .99)),
            "max_ms": r(lat[-1] if lat else 0), "ok": len(ok), "ok_p50_ms": r(pct(ok, .5)), "ok_p99_ms": r(pct(ok, .99)),
            "qps": r(len(w) / max(.001, end - start)), "errors": errors}


def worker(i, url, token, bodies, n_workers, once, stop, out, t0):
    conn = http.client.HTTPConnection(url.hostname, url.port, timeout=35)
    headers = {"Authorization": "Bearer " + token, "Content-Type": "application/json"}
    k = i
    while not stop.is_set() and not (once and k >= len(bodies)):
        line = k % len(bodies)
        k += n_workers
        at, t = time.perf_counter() - t0, time.perf_counter()
        error = ""
        try:
            conn.request("POST", "/v1/query", body=bodies[line], headers=headers)
            resp = conn.getresponse()
            payload = resp.read()
            if resp.status != 200:
                try:
                    error = json.loads(payload)["error"]["code"]
                except Exception:
                    error = "http_%d" % resp.status
        except Exception as exc:
            error = type(exc).__name__
            conn.close()
            conn = http.client.HTTPConnection(url.hostname, url.port, timeout=35)
        out.append({"at": at, "ms": (time.perf_counter() - t) * 1000, "error": error, "line": line})
    conn.close()


def main(argv=None):
    ap = argparse.ArgumentParser()
    ap.add_argument("--url", required=True)
    ap.add_argument("--tokens", required=True, help="file with one bearer token per line")
    ap.add_argument("--workload", required=True, help="JSONL, one /v1/query body per line")
    ap.add_argument("--queriers", type=int, default=16)
    ap.add_argument("--once", action="store_true", help="one pass over the workload, no sync")
    ap.add_argument("--warmup", type=float, default=5)
    ap.add_argument("--idle", type=float, default=30)
    ap.add_argument("--tail", type=float, default=3)
    ap.add_argument("--sync", nargs=argparse.REMAINDER, help="served sync command; stdin from --sync-input")
    ap.add_argument("--sync-input")
    ap.add_argument("--out", required=True)
    a = ap.parse_args(argv)
    url = urllib.parse.urlparse(a.url)
    tokens = Path(a.tokens).read_text().split()
    bodies = [l for l in Path(a.workload).read_text().splitlines() if l.strip()]
    if len(tokens) < a.queriers:
        raise SystemExit("not enough tokens")
    t0, stop = time.perf_counter(), threading.Event()
    outs = [[] for _ in range(a.queriers)]
    threads = [threading.Thread(target=worker, args=(i, url, tokens[i], bodies, a.queriers, a.once, stop, outs[i], t0))
               for i in range(a.queriers)]
    for t in threads:
        t.start()
    report = {"queriers": a.queriers, "workload_lines": len(bodies)}
    if a.once:
        for t in threads:
            t.join()
        samples = [s for o in outs for s in o]
        report["all"] = summarize(samples, 0, time.perf_counter() - t0)
    else:
        time.sleep(a.warmup + a.idle)
        s0 = time.perf_counter() - t0
        if a.sync:
            with open(a.sync_input, "rb") as f:
                p = subprocess.run(a.sync, stdin=f, capture_output=True)
            report["sync"] = {"exit": p.returncode, "stderr_tail": p.stderr.decode(errors="replace")[-300:]}
        s1 = time.perf_counter() - t0
        report["sync_wall_s"] = round(s1 - s0, 2)
        time.sleep(a.tail)
        stop.set()
        for t in threads:
            t.join()
        samples = [s for o in outs for s in o]
        report["idle"] = summarize(samples, a.warmup, s0)
        if a.sync:
            report["during"] = summarize(samples, s0, s1)
    report["samples"] = sorted(([s["line"], round(s["ms"], 2), s["error"], round(s["at"], 3)] for o in outs for s in o), key=lambda x: x[3])
    Path(a.out).write_text(json.dumps(report) + "\n")
    print(json.dumps({k: v for k, v in report.items() if k != "samples"}, indent=1))


if __name__ == "__main__":
    main()
