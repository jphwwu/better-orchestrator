#!/usr/bin/env python3
"""Compares the JSON history with the SQLite prototype on one synthetic history.

    python3 -I bench.py --workers 100 --requests 100 --reply-bytes 10000 --out results/large.json

Everything runs in a temporary directory. The caches are warm (dropping the
page cache needs root). Durability is the strict one of the Go service:
F_FULLFSYNC on macOS for the JSON store, PRAGMA fullfsync for SQLite.
"""
import argparse
import json
import os
import platform
import random
import shutil
import sqlite3
import statistics
import sys
import tempfile
import threading
import time

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))

from sqlstate import fixtures, fsx  # noqa: E402
from sqlstate.common import open_store  # noqa: E402


def timed(fn):
    start = time.perf_counter()
    result = fn()
    return time.perf_counter() - start, result


def du(directory):
    return sum(os.path.getsize(os.path.join(r, f)) for r, _, fs in os.walk(directory) for f in fs)


def copy(kind, source, dest):
    if kind == "json":
        shutil.copytree(source, dest)
    else:
        os.makedirs(dest, mode=0o700)
        shutil.copy(os.path.join(source, "state.db"), os.path.join(dest, "state.db"))
        os.chmod(os.path.join(dest, "state.db"), 0o600)


def percentiles(samples):
    ordered = sorted(samples)
    pick = lambda q: ordered[min(len(ordered) - 1, int(q * len(ordered)))]
    return {"median_ms": round(statistics.median(ordered) * 1000, 3), "p95_ms": round(pick(0.95) * 1000, 3),
            "max_ms": round(ordered[-1] * 1000, 3), "n": len(ordered)}


def startup(kind, directory, reps):
    samples = []
    for _ in range(reps):
        def go():
            store = open_store(kind, directory)
            store.recover()
            store.load_all()
            store.load_bundles(remove_confirmed=False) if kind == "json" else store.load_bundles()
            store.close()
        samples.append(timed(go)[0])
    return {"median_s": round(statistics.median(samples), 3), "min_s": round(min(samples), 3), "max_s": round(max(samples), 3), "reps": reps}


def lazy_startup(directory, reps):
    """Summaries only: what a lazy loader could do and the JSON layout cannot."""
    samples = []
    for _ in range(reps):
        def go():
            store = open_store("sqlite", directory)
            rows = store.db.execute("SELECT id, worker_id, status, delivered FROM requests").fetchall()
            store.close()
            return len(rows)
        samples.append(timed(go)[0])
    return {"median_s": round(statistics.median(samples), 3), "reps": reps}


def single_access(kind, directory, ids, n=2000):
    rng = random.Random(3)
    store = open_store(kind, directory)
    sample = rng.sample(ids, min(n, len(ids)))
    samples = [timed(lambda r=r: store.get_request(r))[0] for r in sample]
    scan = timed(lambda: store.undelivered("owner_1"))[0]
    store.close()
    return {"get_request": percentiles(samples), "undelivered_scan_s": round(scan, 4)}


def streaming(kind, directory, checkpoints, step_bytes, delta=False):
    """One request streams a reply that grows by step_bytes per checkpoint."""
    store = open_store(kind, directory)
    if kind == "sqlite":
        store.db.execute("PRAGMA wal_autocheckpoint=0")
    request = store.get_request("request_00000_0000")
    request["request"]["status"] = "working"
    fsx.STATS.bytes_written = fsx.STATS.fsyncs = 0
    chunk = "x" * step_bytes
    samples = []
    wal = os.path.join(directory, "state.db-wal")
    wal_before = os.path.getsize(wal) if os.path.exists(wal) else 0
    start = time.perf_counter()
    for i in range(checkpoints):
        if delta:
            samples.append(timed(lambda i=i: store.append_chunk("request_00000_0000", i, chunk))[0])
        else:
            request["request"]["reply"] += chunk
            samples.append(timed(lambda: store.checkpoint(request))[0])
    total = time.perf_counter() - start
    if kind == "sqlite":
        written = os.path.getsize(wal) - wal_before  # WAL frames appended; autocheckpoint is off
    else:
        written = fsx.STATS.bytes_written
    store.close()
    return {"checkpoints": checkpoints, "final_reply_bytes": checkpoints * step_bytes, "total_s": round(total, 3),
            "bytes_written": written, "amplification": round(written / (checkpoints * step_bytes), 1), **percentiles(samples)}


def confirm(kind, directory, bundle_count, concurrent, method="confirm_bundle"):
    """Confirms bundles of 20 results. With concurrent=True a second thread streams
    checkpoints of a running request. A lock models Service.mu: one transition at a time."""
    store = open_store(kind, directory)
    lock = threading.Lock()
    stop = threading.Event()
    streamed = [0]
    request = store.get_request("request_00001_0000")

    def stream():
        while not stop.is_set():
            with lock:
                request["request"]["reply"] += "y" * 512
                store.checkpoint(request)
                streamed[0] += 1

    thread = threading.Thread(target=stream)
    if concurrent:
        thread.start()
    samples, waits = [], []
    if kind == "sqlite":
        pass
    for i in range(bundle_count):
        want = time.perf_counter()
        with lock:
            waits.append(time.perf_counter() - want)
            samples.append(timed(lambda i=i: getattr(store, method)(f"bundle_{i:06d}", f"owner_{i % 4}", "2026-12-21T10:00:00Z"))[0])
        time.sleep(0.001)  # lets the streaming thread take the lock
    stop.set()
    if concurrent:
        thread.join()
    store.close()
    return {"confirm": percentiles(samples), "lock_wait": percentiles(waits), "checkpoints_during": streamed[0]}


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--workers", type=int, default=100)
    parser.add_argument("--requests", type=int, default=100)
    parser.add_argument("--reply-bytes", type=int, default=10000)
    parser.add_argument("--reps", type=int, default=5)
    parser.add_argument("--checkpoints", type=int, default=300)
    parser.add_argument("--confirmed", type=int, default=5000)
    parser.add_argument("--bundles", type=int, default=100)
    parser.add_argument("--out")
    args = parser.parse_args()

    with tempfile.TemporaryDirectory(prefix="sqlstate-bench-") as tmp:
        src = {"json": os.path.join(tmp, "src-json"), "sqlite": os.path.join(tmp, "src-sqlite")}
        os.makedirs(src["json"], mode=0o700)
        started = time.perf_counter()
        ids = fixtures.build(src["json"], src["sqlite"], args.workers, args.requests, args.reply_bytes, bundles=args.bundles + 100, confirmed=args.confirmed)
        report = {"machine": {"platform": platform.platform(), "cpu": platform.processor() or platform.machine(), "python": sys.version.split()[0],
                              "sqlite": sqlite3.sqlite_version, "full_fsync": fsx.FULL_FSYNC},
                  "input": {"workers": args.workers, "requests": args.requests * args.workers, "avg_reply_bytes": args.reply_bytes,
                            "confirmed_ids": args.confirmed, "fixture_build_s": round(time.perf_counter() - started, 1),
                            "json_bytes": du(src["json"]), "sqlite_bytes": du(src["sqlite"]), "json_files": sum(len(f) for _, _, f in os.walk(src["json"]))}}
        for kind in ("json", "sqlite"):
            entry = report.setdefault(kind, {})
            entry["startup"] = startup(kind, src[kind], args.reps)
            entry["single_access"] = single_access(kind, src[kind], ids)
            for name, kwargs in (("streaming", {}),):
                dest = os.path.join(tmp, f"{kind}-stream")
                copy(kind, src[kind], dest)
                entry[name] = streaming(kind, dest, args.checkpoints, 1024)
                shutil.rmtree(dest)
            for name, concurrent in (("confirm_idle", False), ("confirm_under_streaming", True)):
                dest = os.path.join(tmp, f"{kind}-{name}")
                copy(kind, src[kind], dest)
                entry[name] = confirm(kind, dest, args.bundles, concurrent)
                shutil.rmtree(dest)
        report["json_batched_confirm"] = {}
        for name, concurrent in (("confirm_idle", False), ("confirm_under_streaming", True)):
            dest = os.path.join(tmp, f"jb-{name}")
            copy("json", src["json"], dest)
            report["json_batched_confirm"][name] = confirm("json", dest, args.bundles, concurrent, "confirm_bundle_batched")
            shutil.rmtree(dest)
        report["sqlite"]["startup_summaries_only"] = lazy_startup(src["sqlite"], args.reps)
        dest = os.path.join(tmp, "sqlite-delta")
        copy("sqlite", src["sqlite"], dest)
        report["sqlite"]["streaming_delta_rows"] = streaming("sqlite", dest, args.checkpoints, 1024, delta=True)
    text = json.dumps(report, indent=2)
    print(text)
    if args.out:
        with open(args.out, "w") as f:
            f.write(text + "\n")


if __name__ == "__main__":
    main()
