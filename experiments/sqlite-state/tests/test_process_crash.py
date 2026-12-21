"""SIGKILL of a real process in the middle and just after a commit."""
import os
import signal
import subprocess
import sys
import time
import unittest

from sqlstate.common import open_store
from tests.helpers import KINDS, StoreCase

CHILD = os.path.join(os.path.dirname(os.path.abspath(__file__)), "child.py")
PARK = {"json": {"mid": "stage request_K.json", "committed": "commit rename"},
        "sqlite": {"mid": "request row", "committed": "after commit"}}


class KillTests(StoreCase):
    def kill_at(self, kind, directory, where):
        marker = directory + ".marker"
        child = subprocess.Popen([sys.executable, "-I", CHILD, kind, directory, PARK[kind][where], marker],
                                 stdout=subprocess.DEVNULL, stderr=subprocess.PIPE)
        deadline = time.time() + 20
        while not os.path.exists(marker):  # the child creates the marker once it is parked
            if child.poll() is not None or time.time() > deadline:
                self.fail(f"child did not park: {child.stderr.read().decode()}")
            time.sleep(0.01)
        child.send_signal(signal.SIGKILL)
        child.wait()
        child.stderr.close()

    def test_kill_in_the_middle_publishes_nothing_and_releases_the_lock(self):
        for kind in KINDS:
            with self.subTest(kind=kind):
                d = self.fresh(kind)
                self.kill_at(kind, d, "mid")
                store = open_store(kind, d)  # a write lock held by the dead process must be gone
                store.recover()
                workers, requests, _ = store.load_all()
                self.assertEqual((workers, requests), ({}, {}))
                store.write_record({"worker": {"id": "w", "request_ids": ["r"]}, "worker_owner": "o"},
                                   {"request": {"request_id": "r", "worker_id": "w", "status": "queued"}, "delivered": False})
                store.close()

    def test_kill_right_after_the_commit_keeps_the_pair(self):
        for kind in KINDS:
            with self.subTest(kind=kind):
                d = self.fresh(kind)
                self.kill_at(kind, d, "committed")
                store = open_store(kind, d)
                store.recover()
                workers, requests, problems = store.load_all()
                self.assertEqual((list(workers), list(requests), problems), (["worker_K"], ["request_K"], []))
                store.close()

    def test_a_live_process_holding_the_write_lock_makes_a_second_writer_fail_fast(self):
        d = self.fresh("sqlite")
        marker = d + ".marker"
        child = subprocess.Popen([sys.executable, "-I", CHILD, "sqlite", d, "request row", marker], stderr=subprocess.PIPE)
        try:
            while not os.path.exists(marker):
                time.sleep(0.01)
            other = open_store("sqlite", d, timeout=0.2)
            with self.assertRaises(Exception) as caught:
                other.write_record({"worker": {"id": "w", "request_ids": ["r"]}}, {"request": {"request_id": "r", "worker_id": "w", "status": "queued"}})
            self.assertIn("locked", str(caught.exception))
            other.close()
        finally:
            child.kill()
            child.wait()
            child.stderr.close()


if __name__ == "__main__":
    unittest.main()
