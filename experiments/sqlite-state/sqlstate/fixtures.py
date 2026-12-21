"""Deterministic benchmark inputs: the same synthetic history written as
JSON files and as one database, without durability cost (it is not measured)."""
import json
import os
import random

from . import model
from .jsonstore import BUNDLES, CONFIRMED, worker_file
from .sqlitestore import SqliteStore


def bundles_for(request_ids, count, per_bundle, seed=7, owners=4):
    rng = random.Random(seed)
    for i in range(count):
        yield model.bundle_record(f"bundle_{i:06d}", f"owner_{i % owners}", rng.sample(request_ids, per_bundle), i + 1)


def confirmed_entries(count):
    return {f"bundle_old_{i:06d}": {"owner": f"owner_{i % 4}", "at": "2026-12-20T10:00:00Z"} for i in range(count)}


def build(directory_json, directory_sqlite, workers, per_worker, reply_bytes, bundles=200, per_bundle=20, confirmed=5000):
    """Returns the list of request IDs."""
    ids = []
    os.makedirs(os.path.join(directory_json, BUNDLES), mode=0o700)
    store = SqliteStore(directory_sqlite, synchronous="OFF", fullfsync=False)
    store.db.execute("BEGIN IMMEDIATE")
    for worker, requests in model.synthetic_history(workers, per_worker, reply_bytes):
        _write(directory_json, worker_file(worker["worker"]["id"]), worker)
        store._put_worker(worker)
        for request in requests:
            rid = request["request"]["request_id"]
            ids.append(rid)
            _write(directory_json, rid + ".json", request)
            store._put_request(request)
    for bundle in bundles_for(ids, bundles, per_bundle):
        _write(directory_json, f"{BUNDLES}/{bundle['id']}.json", bundle)
        store.db.execute("INSERT INTO bundles(id, owner, sequence, body) VALUES(?,?,?,?)", (bundle["id"], bundle["owner"], bundle["sequence"], json.dumps(bundle)))
    done = confirmed_entries(confirmed)
    _write(directory_json, f"{BUNDLES}/{CONFIRMED}", done)
    for bundle_id, entry in done.items():
        store.db.execute("INSERT INTO confirmed(id, owner, at) VALUES(?,?,?)", (bundle_id, entry["owner"], entry["at"]))
    store.db.execute("COMMIT")
    store.db.execute("PRAGMA wal_checkpoint(TRUNCATE)")
    store.close()
    return ids


def _write(directory, name, value):
    with open(os.path.join(directory, name), "w") as f:
        f.write(json.dumps(value) + "\n")
