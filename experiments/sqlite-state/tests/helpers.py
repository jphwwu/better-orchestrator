import tempfile
import unittest

from sqlstate import fsx
from sqlstate.common import dump_text, open_store
from sqlstate.model import bundle_record, request_record, worker_record

KINDS = ("json", "sqlite")


class StoreCase(unittest.TestCase):
    def setUp(self):
        self._tmp = tempfile.TemporaryDirectory(prefix="sqlstate-test-")
        self.addCleanup(self._tmp.cleanup)
        self.counter = 0

    def fresh(self, name="state"):
        self.counter += 1
        return f"{self._tmp.name}/{name}{self.counter}"

    def seed(self, kind, directory):
        """Two workers of two owners, a finished undelivered request each and a
        bundle covering both of owner_A's results."""
        store = open_store(kind, directory)
        store.recover()
        for w, owner in (("worker_1", "owner_A"), ("worker_2", "owner_A"), ("worker_3", "owner_B")):
            r = f"request_{w[-1]}"
            store.write_record(worker_record(w, owner, [r]), request_record(r, w, reply="done " + w))
        store.write_bundle(bundle_record("bundle_a", "owner_A", ["request_1", "request_2"], 1))
        store.write_bundle(bundle_record("bundle_b", "owner_B", ["request_3"], 2))
        store.close()

    def dump(self, kind, directory, recover=True):
        store = open_store(kind, directory)
        if recover:
            store.recover()
        try:
            return dump_text(store)
        finally:
            store.close()
