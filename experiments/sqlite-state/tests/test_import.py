"""Legacy fixture to SQLite: complete, comparable, interruptible, repeatable."""
import json
import os
import unittest

from sqlstate import legacy
from sqlstate.common import dump_text, logical_dump, open_store, run_with_crash
from sqlstate.sqlitestore import SqliteStore
from tests.helpers import StoreCase


class ImportTests(StoreCase):
    def fixture(self):
        d = self.fresh("legacy")
        legacy.build_fixture(d)
        return d

    def test_import_is_complete_and_comparable(self):
        source = self.fixture()
        before = legacy.tree_digest(source)
        target = self.fresh("sqlite")
        report = legacy.import_legacy(source, target)
        self.assertEqual(legacy.tree_digest(source), before, "the import must not change the legacy directory")
        json_store = open_store("json", source)
        sqlite_store = open_store("sqlite", target)
        try:
            expected, actual = logical_dump(json_store), logical_dump(sqlite_store)
        finally:
            json_store.close()
            sqlite_store.close()
        self.assertEqual(actual, expected)
        # The oddities arrive as the legacy reader sees them.
        self.assertEqual(report["workers"], 5)  # 3 separate + 1 combined + 1 with broken requests
        self.assertEqual(expected["requests"]["request_L0_2"]["request"]["reply"], "pending wins")  # pending batch wins
        self.assertEqual(expected["requests"]["request_L0_0"]["request"]["reply"], "reply request_L0_0")  # abandoned stage ignored
        self.assertIn("request_C0_0", expected["requests"])
        self.assertEqual(expected["workers"]["worker_C0"]["worker_owner"], "owner_0")  # combined record split
        self.assertEqual(expected["workers"]["worker_L1"]["worker"]["future_field"], {"kept": True})
        self.assertEqual(sorted(expected["problems"]), ["request_B_0.json", "request_B_1.json"])
        self.assertEqual(expected["bundle_problems"], ["bundle_broken.json", "bundle_wrongname.json"])
        self.assertEqual(sorted(expected["bundles"]), ["bundle_one"])  # bundle_done is confirmed
        self.assertEqual(list(expected["confirmed"]), ["bundle_done"])
        self.assertEqual(sorted(report["quarantined"]), ["delivery-bundles/bundle_broken.json", "delivery-bundles/bundle_wrongname.json", "request_B_0.json"])

    def test_unreadable_records_keep_their_bytes(self):
        source = self.fixture()
        target = self.fresh("sqlite")
        legacy.import_legacy(source, target)
        store = SqliteStore(target)
        raw = store.db.execute("SELECT raw FROM quarantine WHERE name='request_B_0.json'").fetchone()[0]
        store.close()
        with open(os.path.join(source, "request_B_0.json"), "rb") as f:
            self.assertEqual(raw, f.read())

    def test_crash_during_the_import_leaves_an_empty_database_and_the_legacy_files(self):
        source = self.fixture()
        before = legacy.tree_digest(source)
        probe = self.fresh("probe")
        _, steps, names = run_with_crash("sqlite", probe, lambda s: None)
        for k in range(4):
            target = self.fresh("sqlite")
            from sqlstate import fsx
            s = fsx.Steps()
            s.crash_at = k
            try:
                legacy.import_legacy(source, target, s)
            except fsx.Crash:
                pass
            self.assertEqual(legacy.tree_digest(source), before)
            store = open_store("sqlite", target)
            if s.crash_at < 3:
                self.assertEqual(store.load_all()[:2], ({}, {}), f"crash at step {k}")
            else:  # after the commit
                self.assertEqual(len(store.load_all()[0]), 5)
            store.close()

    def test_second_import_and_mixed_directory_are_refused(self):
        source = self.fixture()
        target = self.fresh("sqlite")
        legacy.import_legacy(source, target)
        with self.assertRaises(legacy.ImportRefused):
            legacy.import_legacy(source, target)
        from sqlstate.sqlitestore import LegacyMixed
        with self.assertRaises(LegacyMixed):  # new build opening the legacy directory directly
            SqliteStore(source)

    def test_an_older_build_on_the_new_state_sees_no_history(self):
        # Build N-1 reads only worker.*.json and request_*.json. On a migrated directory it sees an empty
        # history, and anything it writes afterwards makes the directory mixed, which the new build refuses.
        source = self.fixture()
        target = self.fresh("sqlite")
        legacy.import_legacy(source, target)
        old = open_store("json", target)
        self.assertEqual(old.load_all()[:2], ({}, {}))
        from sqlstate.model import request_record, worker_record
        old.write_record(worker_record("worker_N", "owner_0", ["request_N"]), request_record("request_N", "worker_N"))
        old.close()
        from sqlstate.sqlitestore import LegacyMixed
        with self.assertRaises(LegacyMixed):
            SqliteStore(target)


if __name__ == "__main__":
    unittest.main()
