"""The existing format: one JSON file per worker and request in the state
directory, a staged directory rename for pairs, one file per delivery bundle.
It follows internal/core/history_write.go, request_history.go and
delivery_bundle_store.go, reduced to the seam the prototype compares."""
import json
import os
import shutil
import tempfile

from . import fsx

STAGE = ".history-stage-"
PENDING = ".history-pending"
BUNDLES = "delivery-bundles"
CONFIRMED = "confirmed.json"
FILE_LIMIT = 64 << 20


def worker_file(worker_id):
    return f"worker.{worker_id}.json"


def is_worker_file(name):
    return name.startswith("worker.") and name.endswith(".json")


def is_request_file(name):
    return name.startswith("request_") and name.endswith(".json")


class JsonStore:
    name = "json"

    def __init__(self, directory, steps=None):
        self.dir = directory
        self.steps = steps or fsx.Steps()
        os.makedirs(directory, mode=0o700, exist_ok=True)
        self._memory = None

    def close(self):
        pass

    # --- startup recovery (service.lock is held by the caller) ---

    def recover(self):
        for entry in os.listdir(self.dir):
            if entry.startswith(STAGE):
                shutil.rmtree(os.path.join(self.dir, entry), ignore_errors=True)
        self._finish_pending()

    def _finish_pending(self):
        pending = os.path.join(self.dir, PENDING)
        if not os.path.isdir(pending):
            return
        fsx.sync_dir(self.dir)
        for name in sorted(os.listdir(pending)):
            os.rename(os.path.join(pending, name), os.path.join(self.dir, name))
            self.steps.step(f"move {name}")
        fsx.sync_dir(self.dir)
        os.rmdir(pending)
        self.steps.step("remove pending")

    # --- the pair commit: worker + request become visible together ---

    def write_record(self, worker, request):
        """worker and request are the dict records. A failure before the
        rename of the stage publishes nothing; afterwards the batch is
        committed and recovery finishes it."""
        self.write_batch({worker_file(worker["worker"]["id"]): worker, request["request"]["request_id"] + ".json": request})

    def write_batch(self, files, full_sync_each=True):
        """Any number of record files in one staged rename. With full_sync_each
        False only the last file gets the expensive full sync and the others a
        plain fsync, as the migration does (history_write.go, fullSync)."""
        self._finish_pending()
        stage = tempfile.mkdtemp(prefix=STAGE, dir=self.dir)
        try:
            self.steps.step("stage dir")
            names = sorted(files)
            for i, name in enumerate(names):
                fsx.write_file(os.path.join(stage, name), (json.dumps(files[name]) + "\n").encode(), full=full_sync_each or i == len(names) - 1)
                self.steps.step(f"stage {name}")
            fsx.sync_dir(stage)
            self.steps.step("sync stage")
            os.rename(stage, os.path.join(self.dir, PENDING))
        except Exception:  # a Crash (BaseException) leaves the stage, like SIGKILL
            shutil.rmtree(stage, ignore_errors=True)
            raise
        try:
            self.steps.after_commit("commit rename")
            self._finish_pending()
        except fsx.Fault:
            pass  # the committed batch stays pending, the caller must not roll back

    def checkpoint(self, request):
        self._finish_pending()
        self._atomic(os.path.join(self.dir, request["request"]["request_id"] + ".json"), request)

    def _atomic(self, path, value):
        directory = os.path.dirname(path)
        fd, tmp = tempfile.mkstemp(prefix=".state-", dir=directory)
        try:
            data = (json.dumps(value) + "\n").encode()
            os.write(fd, data)
            fsx.STATS.bytes_written += len(data)
            fsx.sync_fd(fd)
            os.close(fd)
            fd = None
            self.steps.step(f"temp for {os.path.basename(path)}")
            os.rename(tmp, path)
            self.steps.after_commit(f"rename {os.path.basename(path)}")
        except Exception:
            if fd is not None:
                os.close(fd)
            if os.path.exists(tmp):
                os.unlink(tmp)
            raise

    # --- reads ---

    def _files(self):
        names = {}
        pending = os.path.join(self.dir, PENDING)
        if os.path.isdir(pending):
            for name in os.listdir(pending):
                names[name] = os.path.join(pending, name)
        for name in os.listdir(self.dir):
            if is_worker_file(name) or is_request_file(name):
                names.setdefault(name, os.path.join(self.dir, name))
        return {n: p for n, p in names.items() if is_worker_file(n) or is_request_file(n)}

    def load_all(self):
        """Returns (workers, requests, problems). Records that cannot be read
        become problems and set their worker aside; the rest is restored."""
        workers, requests, problems = {}, {}, []
        files = self._files()
        raw = {}
        for name, path in sorted(files.items()):
            try:
                with open(path, "rb") as f:
                    data = f.read(FILE_LIMIT + 1)
                if len(data) > FILE_LIMIT:
                    raise ValueError("file too large")
                raw[name] = json.loads(data)
                if not isinstance(raw[name], dict):
                    raise ValueError("not an object")
            except (OSError, ValueError) as e:
                problems.append({"name": name, "error": type(e).__name__})
        for name, record in raw.items():
            if is_worker_file(name):
                workers[record["worker"]["id"]] = record
        for name, record in raw.items():
            if is_request_file(name):
                request = record.get("request", {})
                if "worker" in record:  # combined record of an older build: normalise like the migration
                    workers.setdefault(record["worker"]["id"], {"worker": record["worker"], "worker_owner": record.get("worker_owner", "")})
                    record = {k: v for k, v in record.items() if k not in ("worker", "worker_owner")}
                requests[request["request_id"]] = record
        aside = {p["name"] for p in problems}
        for worker_id, worker in workers.items():
            for rid in worker["worker"]["request_ids"]:
                if rid not in requests and rid + ".json" not in aside:
                    problems.append({"name": rid + ".json", "error": "missing request record"})
        return workers, requests, problems

    def get_request(self, request_id):
        path = os.path.join(self.dir, request_id + ".json")
        if not os.path.exists(path):
            path = os.path.join(self.dir, PENDING, request_id + ".json")
        with open(path, "rb") as f:
            return json.loads(f.read())

    def undelivered(self, owner):
        """Finished, undelivered requests of an owner. The file layout has no
        index, so this reads every file."""
        workers, requests, _ = self.load_all()
        out = []
        for request in requests.values():
            w = workers.get(request["request"]["worker_id"])
            if w and w.get("worker_owner") == owner and not request.get("delivered") and request["request"]["status"] == "finished":
                out.append(request["request"]["request_id"])
        return sorted(out)

    # --- delivery bundles ---

    def _bundle_dir(self):
        path = os.path.join(self.dir, BUNDLES)
        os.makedirs(path, mode=0o700, exist_ok=True)
        return path

    def write_bundle(self, bundle):
        self._atomic(os.path.join(self._bundle_dir(), bundle["id"] + ".json"), bundle)
        self._memory = None

    def load_bundles(self, remove_confirmed=True):
        bundles, confirmed, problems = {}, {}, []
        directory = os.path.join(self.dir, BUNDLES)
        if not os.path.isdir(directory):
            return bundles, confirmed, problems
        path = os.path.join(directory, CONFIRMED)
        if os.path.exists(path):
            try:
                with open(path, "rb") as f:
                    confirmed = json.loads(f.read())
            except (OSError, ValueError) as e:
                problems.append({"name": CONFIRMED, "error": type(e).__name__})
        for name in sorted(os.listdir(directory)):
            if name == CONFIRMED or not name.endswith(".json") or name.startswith("."):
                continue
            try:
                with open(os.path.join(directory, name), "rb") as f:
                    bundle = json.loads(f.read())
                if bundle["id"] + ".json" != name:
                    raise ValueError("id does not match file name")
            except (OSError, ValueError, KeyError) as e:
                problems.append({"name": name, "error": type(e).__name__})
                continue
            if bundle["id"] in confirmed:
                if remove_confirmed:
                    os.unlink(os.path.join(directory, name))
                continue
            bundles[bundle["id"]] = bundle
        return bundles, confirmed, problems

    def confirm_bundle_batched(self, bundle_id, owner, now):
        """Alternative that keeps the JSON layout: the delivered flags of all
        results commit in one staged batch, then the confirmed IDs, then the
        bundle file goes. Same recovery rules, fewer syncs."""
        if self._memory is None:
            self._memory = self.load_bundles()[:2]
        bundles, confirmed = self._memory
        bundle = bundles.get(bundle_id)
        if bundle is None or bundle["owner"] != owner:
            if confirmed.get(bundle_id, {}).get("owner") == owner:
                return False
            raise KeyError(f"unknown ack {bundle_id}")
        batch = {}
        for rid in bundle["results"]:
            try:
                request = self.get_request(rid)
            except FileNotFoundError:
                continue
            request["delivered"] = True
            batch[rid + ".json"] = request
        if batch:
            self.write_batch(batch, full_sync_each=False)
        confirmed[bundle_id] = {"owner": owner, "at": now}
        self._atomic(os.path.join(self._bundle_dir(), CONFIRMED), confirmed)
        os.unlink(os.path.join(self._bundle_dir(), bundle_id + ".json"))
        self.steps.step("remove bundle")
        del bundles[bundle_id]
        return True

    def confirm_bundle(self, bundle_id, owner, now):
        """confirmBundleLocked: each result is checkpointed delivered, the
        confirmed IDs are rewritten, then the bundle file is removed. Returns
        False for an ack of this owner that was confirmed before."""
        # The service keeps bundles and confirmed IDs in memory (restoreBundles reads them once at start).
        if self._memory is None:
            self._memory = self.load_bundles()[:2]
        bundles, confirmed = self._memory
        bundle = bundles.get(bundle_id)
        if bundle is None or bundle["owner"] != owner:
            if confirmed.get(bundle_id, {}).get("owner") == owner:
                return False
            raise KeyError(f"unknown ack {bundle_id}")
        for rid in bundle["results"]:
            try:
                request = self.get_request(rid)
            except FileNotFoundError:
                continue
            request["delivered"] = True
            self.checkpoint(request)
        confirmed[bundle_id] = {"owner": owner, "at": now}
        self._atomic(os.path.join(self._bundle_dir(), CONFIRMED), confirmed)
        os.unlink(os.path.join(self._bundle_dir(), bundle_id + ".json"))
        self.steps.step("remove bundle")
        del bundles[bundle_id]
        return True
