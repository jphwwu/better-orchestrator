"""Store-independent helpers: crash simulation, the logical dump used to
compare formats, and the open functions."""
import json
import os

from . import fsx
from .jsonstore import JsonStore
from .model import canonical
from .sqlitestore import SqliteStore


def open_store(kind, directory, steps=None, **options):
    if kind == "json":
        options.clear()
        return JsonStore(directory, steps)
    return SqliteStore(directory, steps, **options)


def logical_dump(store):
    """Everything a service restores, in one comparable value."""
    workers, requests, problems = store.load_all()
    bundles, confirmed, bundle_problems = store.load_bundles()
    return {"workers": workers, "requests": requests, "problems": sorted(p["name"] for p in problems),
            "bundles": bundles, "confirmed": {k: v["owner"] for k, v in confirmed.items()},
            "bundle_problems": sorted(p["name"] for p in bundle_problems)}


def dump_text(store):
    return canonical(logical_dump(store))


def run_with_crash(kind, directory, operation, crash_at=None, fault_at=None, **options):
    """Runs operation(store) with a crash or fault injected at a step index.
    Returns (outcome, steps_taken) where outcome is "ok", "crash" or "fault".
    The store is abandoned after a crash and a fresh one is opened by the
    caller, like a restarted service."""
    steps = fsx.Steps()
    steps.crash_at, steps.fault_at = crash_at, fault_at
    store = open_store(kind, directory, steps, **options)
    try:
        operation(store)
        outcome = "ok"
    except fsx.Crash:
        outcome = "crash"
    except fsx.Fault:
        outcome = "fault"
    finally:
        store.db.close() if kind == "sqlite" else None
    return outcome, steps.count, steps.names


def tree_files(directory):
    out = {}
    for root, _, files in os.walk(directory):
        for name in files:
            path = os.path.join(root, name)
            out[os.path.relpath(path, directory)] = os.stat(path).st_size
    return out
