"""A legacy fixture (the JSON layout, including the oddities a real state
directory has) and the one-way import into SQLite. The import never changes
the legacy directory; a backup of it is the rollback."""
import hashlib
import json
import os

from . import fsx
from .jsonstore import BUNDLES, CONFIRMED, PENDING, STAGE, JsonStore, is_request_file, is_worker_file
from .model import bundle_record, request_record, worker_record
from .sqlitestore import SqliteStore


def build_fixture(directory):
    """Synthetic. Covers: separate records, combined records of an older
    build, a committed pending batch, an abandoned stage, an unreadable
    request, a missing request, unknown fields, bundles and confirmed IDs."""
    os.makedirs(os.path.join(directory, BUNDLES), mode=0o700, exist_ok=True)

    def put(path, value, raw=None):
        data = raw if raw is not None else (json.dumps(value) + "\n").encode()
        with open(os.path.join(directory, path), "wb") as f:
            f.write(data)
        os.chmod(os.path.join(directory, path), 0o600)

    for w in range(3):  # separate records
        ids = [f"request_L{w}_{i}" for i in range(3)]
        put(f"worker.worker_L{w}.json", worker_record(f"worker_L{w}", f"owner_{w % 2}", ids, future_field={"kept": True}))
        for i, rid in enumerate(ids):
            put(rid + ".json", request_record(rid, f"worker_L{w}", reply=f"reply {rid}", delivered=i < 2, future_field=[i]))
    combined = request_record("request_C0_0", "worker_C0", reply="combined")
    combined["worker"] = worker_record("worker_C0", "owner_0", ["request_C0_0"])["worker"]
    combined["worker_owner"] = "owner_0"
    put("request_C0_0.json", combined)
    put("worker.worker_B.json", worker_record("worker_B", "owner_1", ["request_B_0", "request_B_1"]))
    put("request_B_0.json", None, raw=b'{"request": {"request_id": "request_B_0", "worker_id": "worker_B", "status": "fin')  # cut off
    # request_B_1 is missing on purpose.
    os.makedirs(os.path.join(directory, PENDING), mode=0o700)
    put(f"{PENDING}/request_L0_2.json", request_record("request_L0_2", "worker_L0", reply="pending wins", delivered=True))
    os.makedirs(os.path.join(directory, STAGE + "abandoned"), mode=0o700)
    put(f"{STAGE}abandoned/request_L0_0.json", request_record("request_L0_0", "worker_L0", reply="never committed"))
    put(f"{BUNDLES}/bundle_one.json", bundle_record("bundle_one", "owner_0", ["request_L0_2"], 1))
    put(f"{BUNDLES}/bundle_done.json", bundle_record("bundle_done", "owner_1", ["request_L1_2"], 2))
    put(f"{BUNDLES}/bundle_wrongname.json", bundle_record("bundle_other", "owner_1", [], 3))
    put(f"{BUNDLES}/bundle_broken.json", None, raw=b"{not json")
    put(f"{BUNDLES}/{CONFIRMED}", {"bundle_done": {"owner": "owner_1", "at": "2026-12-20T10:00:00Z"}})


def read_bytes(path):
    if not os.path.exists(path):
        return None
    with open(path, "rb") as f:
        return f.read()


def tree_digest(directory):
    digest = hashlib.sha256()
    for root, dirs, files in sorted(os.walk(directory)):
        dirs.sort()
        for name in sorted(files):
            path = os.path.join(root, name)
            digest.update(os.path.relpath(path, directory).encode())
            digest.update(read_bytes(path))
    return digest.hexdigest()


class ImportRefused(Exception):
    pass


def import_legacy(legacy_dir, target_dir, steps=None):
    """Reads the legacy directory without changing it and writes everything
    in one transaction. Returns a report of what moved and what stayed behind."""
    source = JsonStore(legacy_dir)
    workers, requests, problems = source.load_all()
    bundles, confirmed, bundle_problems = source.load_bundles(remove_confirmed=False)
    # SqliteStore refuses a directory with JSON records: import into a sibling directory.
    if os.path.exists(os.path.join(target_dir, "state.db")):
        raise ImportRefused("target database exists")
    target = SqliteStore(target_dir, steps)
    raw = {}
    for p in [p for p in problems if p["error"] != "missing request record"]:
        path = os.path.join(legacy_dir, p["name"])
        if not os.path.exists(path):
            path = os.path.join(legacy_dir, PENDING, p["name"])
        raw[p["name"]] = read_bytes(path)
    for p in bundle_problems:
        path = os.path.join(legacy_dir, BUNDLES, p["name"])
        raw[BUNDLES + "/" + p["name"]] = read_bytes(path)
    with target._txn():
        for record in workers.values():
            target._put_worker(record)
        target.steps.step("workers")
        for record in requests.values():
            target._put_request(record)
        target.steps.step("requests")
        for name, error in [(p["name"], p["error"]) for p in problems] + [(BUNDLES + "/" + p["name"], p["error"]) for p in bundle_problems]:
            if error == "missing request record":
                continue  # derived on every load from the worker's request list
            target.db.execute("INSERT OR REPLACE INTO quarantine(name, error, raw) VALUES(?,?,?)", (name, error, raw.get(name)))
        for bundle in bundles.values():
            target.db.execute("INSERT INTO bundles(id, owner, sequence, body) VALUES(?,?,?,?)",
                              (bundle["id"], bundle["owner"], bundle["sequence"], json.dumps(bundle)))
        for bundle_id, entry in confirmed.items():
            target.db.execute("INSERT INTO confirmed(id, owner, at) VALUES(?,?,?)", (bundle_id, entry["owner"], entry["at"]))
        target.steps.step("bundles")
    target.steps.after_commit("imported")
    report = {"workers": len(workers), "requests": len(requests), "bundles": len(bundles), "confirmed": len(confirmed),
              "quarantined": sorted(raw), "problems": len(problems) + len(bundle_problems)}
    target.close()
    return report
