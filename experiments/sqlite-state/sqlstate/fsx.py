"""Durable file helpers that mirror internal/core/history_write.go, plus crash injection."""
import fcntl
import os
import sys

# Go's File.Sync issues F_FULLFSYNC on macOS. Python's os.fsync does not, so
# the JSON store calls it explicitly to measure the same durability.
FULL_FSYNC = sys.platform == "darwin"


class Crash(BaseException):
    """Simulated process death. It derives from BaseException so that no
    cleanup written as `except Exception` runs, like after SIGKILL."""


class Fault(Exception):
    """An ordinary I/O error returned to the caller."""


class Steps:
    """Counts durable steps. A test sets crash_at or fault_at to the step index
    at which the operation dies or fails."""

    def __init__(self):
        self.count = 0
        self.names = []
        self.crash_at = None
        self.fault_at = None

    def step(self, name):
        index = self.count
        self.count += 1
        self.names.append(name)
        if self.crash_at == index:
            raise Crash(name)
        if self.fault_at == index:
            raise Fault(name)


    def after_commit(self, name):
        """A point after the commit: the process can die there, but no error
        can be reported to the caller any more."""
        index = self.count
        self.count += 1
        self.names.append(name)
        if self.crash_at == index:
            raise Crash(name)


class IOStats:
    def __init__(self):
        self.bytes_written = 0
        self.fsyncs = 0


STATS = IOStats()


def sync_fd(fd, full=True):
    STATS.fsyncs += 1
    if FULL_FSYNC and full:
        fcntl.fcntl(fd, fcntl.F_FULLFSYNC)
    else:
        os.fsync(fd)


def sync_dir(path):
    fd = os.open(path, os.O_RDONLY)
    try:
        sync_fd(fd)
    finally:
        os.close(fd)


def write_file(path, data, mode=0o600, excl=True, full=True):
    flags = os.O_CREAT | os.O_WRONLY | (os.O_EXCL if excl else os.O_TRUNC)
    fd = os.open(path, flags, mode)
    try:
        os.write(fd, data)
        STATS.bytes_written += len(data)
        sync_fd(fd, full)
    finally:
        os.close(fd)
