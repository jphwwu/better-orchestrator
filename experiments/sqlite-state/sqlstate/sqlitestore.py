"""The same seam on one SQLite database (WAL). Records keep their full JSON in
a body column, so unknown fields survive; only the fields that queries need
are columns. Every operation of the JSON store that spans several files is one
transaction here."""
import json
import os
import sqlite3

from . import fsx

SCHEMA_VERSION = 1
DB_NAME = "state.db"

SCHEMA = """
CREATE TABLE workers(id TEXT PRIMARY KEY, owner TEXT NOT NULL, aside INTEGER NOT NULL DEFAULT 0, body TEXT NOT NULL) STRICT;
CREATE TABLE requests(id TEXT PRIMARY KEY, worker_id TEXT NOT NULL, status TEXT NOT NULL,
                      delivered INTEGER NOT NULL, body TEXT NOT NULL) STRICT;
CREATE INDEX requests_by_worker ON requests(worker_id);
CREATE INDEX requests_undelivered ON requests(status, delivered);
CREATE TABLE bundles(id TEXT PRIMARY KEY, owner TEXT NOT NULL, sequence INTEGER NOT NULL, body TEXT NOT NULL) STRICT;
CREATE TABLE confirmed(id TEXT PRIMARY KEY, owner TEXT NOT NULL, at TEXT NOT NULL) STRICT;
CREATE TABLE quarantine(name TEXT PRIMARY KEY, error TEXT NOT NULL, raw BLOB) STRICT;
CREATE TABLE request_chunks(request_id TEXT NOT NULL, n INTEGER NOT NULL, text TEXT NOT NULL, PRIMARY KEY(request_id, n)) STRICT;
"""


class NotPrivate(Exception):
    pass


def check_private(path):
    """Like readPrivateFile in the Go service: another mode or owner than the service writes is refused."""
    info = os.stat(path)
    if info.st_mode & 0o077 or info.st_uid != os.getuid():
        raise NotPrivate(f"{path}: mode {oct(info.st_mode & 0o777)} or owner is not the service's")


class SchemaTooNew(Exception):
    pass


class LegacyMixed(Exception):
    pass


class SqliteStore:
    name = "sqlite"

    def __init__(self, directory, steps=None, journal="WAL", synchronous="FULL", fullfsync=True, timeout=0.2):
        self.dir = directory
        self.steps = steps or fsx.Steps()
        os.makedirs(directory, mode=0o700, exist_ok=True)
        self.path = os.path.join(directory, DB_NAME)
        if not os.path.exists(self.path):
            # Create the file ourselves: SQLite would use 0644 & ~umask, and -wal/-shm copy the mode of this file.
            os.close(os.open(self.path, os.O_CREAT | os.O_WRONLY, 0o600))
        check_private(self.path)
        self.db = sqlite3.connect(self.path, isolation_level=None, timeout=timeout, check_same_thread=False)
        self.db.execute(f"PRAGMA journal_mode={journal}")
        self.db.execute(f"PRAGMA synchronous={synchronous}")
        if fullfsync:  # the equivalent of Go's F_FULLFSYNC in File.Sync on macOS
            self.db.execute("PRAGMA fullfsync=ON")
            self.db.execute("PRAGMA checkpoint_fullfsync=ON")
        version = self.db.execute("PRAGMA user_version").fetchone()[0]
        if version > SCHEMA_VERSION:
            raise SchemaTooNew(f"database has schema {version}, this build knows {SCHEMA_VERSION}")
        self._refuse_mixed()
        if version == 0:
            self.db.execute("BEGIN IMMEDIATE")
            for statement in filter(None, (s.strip() for s in SCHEMA.split(";"))):
                self.db.execute(statement)
            self.db.execute(f"PRAGMA user_version={SCHEMA_VERSION}")
            self.db.execute("COMMIT")

    def _refuse_mixed(self):
        """Json history files next to a fresh database mean an older build
        wrote them, or the import has not run. Never guess which one wins."""
        for name in os.listdir(self.dir):
            if name.startswith("worker.") or name.startswith("request_") or name == ".history-pending":
                raise LegacyMixed(f"{name} is a JSON history record; import it first")

    def close(self):
        self.db.close()

    def recover(self):
        pass  # SQLite recovers itself when the first connection opens the WAL

    def _txn(self):
        return _Txn(self)

    # --- pair commit ---

    def write_record(self, worker, request):
        with self._txn():
            self._put_worker(worker)
            self.steps.step("worker row")
            self._put_request(request)
            self.steps.step("request row")
        self.steps.after_commit("after commit")

    def _put_worker(self, worker):
        self.db.execute("INSERT INTO workers(id, owner, body) VALUES(?,?,?) ON CONFLICT(id) DO UPDATE SET owner=excluded.owner, body=excluded.body",
                        (worker["worker"]["id"], worker.get("worker_owner", ""), json.dumps(worker)))

    def _put_request(self, request):
        r = request["request"]
        self.db.execute("INSERT INTO requests(id, worker_id, status, delivered, body) VALUES(?,?,?,?,?) "
                        "ON CONFLICT(id) DO UPDATE SET status=excluded.status, delivered=excluded.delivered, body=excluded.body",
                        (r["request_id"], r["worker_id"], r["status"], int(bool(request.get("delivered"))), json.dumps(request)))

    def checkpoint(self, request):
        with self._txn():
            self._put_request(request)
            self.steps.step("request row")
        self.steps.after_commit("after commit")

    def append_chunk(self, request_id, n, text):
        """Streaming variant: append the delta instead of rewriting the reply."""
        with self._txn():
            self.db.execute("INSERT INTO request_chunks(request_id, n, text) VALUES(?,?,?)", (request_id, n, text))

    # --- reads ---

    def load_all(self):
        workers, requests, problems = {}, {}, []
        # A body that does not parse is a problem of that record only, as a broken file is in the JSON store.
        for wid, body in self.db.execute("SELECT id, body FROM workers"):
            try:
                workers[wid] = json.loads(body)
            except ValueError:
                problems.append({"name": f"worker.{wid}.json", "error": "ValueError"})
        for rid, body in self.db.execute("SELECT id, body FROM requests"):
            try:
                requests[rid] = json.loads(body)
            except ValueError:
                problems.append({"name": rid + ".json", "error": "ValueError"})
        for name, error in self.db.execute("SELECT name, error FROM quarantine WHERE name NOT LIKE 'delivery-bundles/%'"):
            problems.append({"name": name, "error": error})
        for worker in workers.values():
            for rid in worker["worker"]["request_ids"]:
                if rid not in requests and not any(p["name"] == rid + ".json" for p in problems):
                    problems.append({"name": rid + ".json", "error": "missing request record"})
        return workers, requests, problems

    def verify(self):
        """Structural problems of the database file. Row contents are checked by load_all."""
        problems = [row[0] for row in self.db.execute("PRAGMA integrity_check") if row[0] != "ok"]
        tables = {row[0] for row in self.db.execute("SELECT name FROM sqlite_master WHERE type='table'")}
        problems += [f"missing table {t}" for t in ("workers", "requests", "bundles", "confirmed", "quarantine") if t not in tables]
        return problems

    def get_request(self, request_id):
        row = self.db.execute("SELECT body FROM requests WHERE id=?", (request_id,)).fetchone()
        if row is None:
            raise FileNotFoundError(request_id)
        return json.loads(row[0])

    def undelivered(self, owner):
        rows = self.db.execute("SELECT r.id FROM requests r JOIN workers w ON w.id=r.worker_id "
                               "WHERE w.owner=? AND r.delivered=0 AND r.status='finished' ORDER BY r.id", (owner,))
        return [r[0] for r in rows]

    # --- delivery bundles ---

    def write_bundle(self, bundle):
        with self._txn():
            self.db.execute("INSERT OR REPLACE INTO bundles(id, owner, sequence, body) VALUES(?,?,?,?)",
                            (bundle["id"], bundle["owner"], bundle["sequence"], json.dumps(bundle)))

    def load_bundles(self):
        bundles = {i: json.loads(b) for i, b in self.db.execute("SELECT id, body FROM bundles")}
        confirmed = {i: {"owner": o, "at": a} for i, o, a in self.db.execute("SELECT id, owner, at FROM confirmed")}
        problems = [{"name": n.split("/", 1)[1], "error": e} for n, e in
                    self.db.execute("SELECT name, error FROM quarantine WHERE name LIKE 'delivery-bundles/%'")]
        return bundles, confirmed, problems

    def confirm_bundle(self, bundle_id, owner, now):
        """Results delivered, ID confirmed and bundle removed in one commit."""
        with self._txn():
            row = self.db.execute("SELECT owner, body FROM bundles WHERE id=?", (bundle_id,)).fetchone()
            if row is None or row[0] != owner:
                done = self.db.execute("SELECT owner FROM confirmed WHERE id=?", (bundle_id,)).fetchone()
                if done and done[0] == owner:
                    return False
                raise KeyError(f"unknown ack {bundle_id}")
            bundle = json.loads(row[1])
            for rid in bundle["results"]:
                found = self.db.execute("SELECT body FROM requests WHERE id=?", (rid,)).fetchone()
                if found:
                    request = json.loads(found[0])
                    request["delivered"] = True
                    self._put_request(request)
                    self.steps.step(f"delivered {rid}")
            self.db.execute("INSERT INTO confirmed(id, owner, at) VALUES(?,?,?)", (bundle_id, owner, now))
            self.db.execute("DELETE FROM bundles WHERE id=?", (bundle_id,))
            self.steps.step("confirmed row")
        self.steps.after_commit("after commit")
        return True


class _Txn:
    """BEGIN IMMEDIATE ... COMMIT. A Fault rolls back. A Crash abandons the
    transaction without rollback or commit, as a killed process does: SQLite
    discards it when the next connection reads the log."""

    def __init__(self, store):
        self.store = store

    def __enter__(self):
        self.store.db.execute("BEGIN IMMEDIATE")

    def __exit__(self, kind, value, tb):
        if kind is None:
            self.store.db.execute("COMMIT")
        elif issubclass(kind, Exception):
            self.store.db.execute("ROLLBACK")
        return False
