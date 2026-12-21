"""Child process for the SIGKILL tests: performs part of an operation, tells
the parent through a marker file and then waits to be killed."""
import os
import sys
import time

sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.abspath(__file__))))

from sqlstate import fsx  # noqa: E402
from sqlstate.common import open_store  # noqa: E402
from sqlstate.model import request_record, worker_record  # noqa: E402

kind, directory, point, marker = sys.argv[1:5]


class Park(fsx.Steps):
    """Parks at the named step: the process is idle in the middle of the operation."""

    def step(self, name):
        super().step(name)
        if name == point:
            self.park()

    after_commit = step

    def park(self):
        open(marker, "w").close()
        time.sleep(600)


store = open_store(kind, directory, Park())
store.recover()
store.write_record(worker_record("worker_K", "owner_A", ["request_K"]), request_record("request_K", "worker_K", status="queued"))
