"""Backup and restore, schema compatibility, damaged records, file modes and
the WAL/durability settings, with their error paths."""
import json
import os
import shutil
import sqlite3
import stat
import unittest

from sqlstate.common import dump_text, open_store
from sqlstate.model import request_record, worker_record
from sqlstate.sqlitestore import SCHEMA_VERSION, NotPrivate, SchemaTooNew, SqliteStore
from tests.helpers import StoreCase


class BackupTests(StoreCase):
    def test_backup_api_restores_every_commit(self):
        d = self.fresh("sqlite")
        self.seed("sqlite", d)
        store = open_store("sqlite", d)
        store.write_record(worker_record("worker_late", "owner_A", ["request_late"]), request_record("request_late", "worker_late"))
        copy = self.fresh("restore")
        os.makedirs(copy, mode=0o700)
        target = sqlite3.connect(os.path.join(copy, "state.db"))
        store.db.backup(target)  # consistent while the service keeps writing
        target.close()
        os.chmod(os.path.join(copy, "state.db"), 0o600)
        expected = dump_text(store)
        store.close()
        self.assertEqual(self.dump("sqlite", copy), expected)

    def test_copying_only_the_database_file_loses_wal_commits(self):
        # The hazard of the JSON habit "cp the files": recent commits live in state.db-wal until a checkpoint.
        d = self.fresh("sqlite")
        self.seed("sqlite", d)
        store = open_store("sqlite", d)
        store.db.execute("PRAGMA wal_checkpoint(TRUNCATE)")
        store.write_record(worker_record("worker_late", "owner_A", ["request_late"]), request_record("request_late", "worker_late"))
        self.assertGreater(os.path.getsize(os.path.join(d, "state.db-wal")), 0)
        copy = self.fresh("naive")
        os.makedirs(copy, mode=0o700)
        shutil.copy(os.path.join(d, "state.db"), os.path.join(copy, "state.db"))
        os.chmod(os.path.join(copy, "state.db"), 0o600)
        restored = open_store("sqlite", copy)
        self.assertNotIn("worker_late", restored.load_all()[0])  # silently missing, no error
        restored.close()
        store.close()

    def test_json_backup_is_a_directory_copy(self):
        d = self.fresh("json")
        self.seed("json", d)
        copy = self.fresh("backup")
        shutil.copytree(d, copy)
        self.assertEqual(self.dump("json", copy), self.dump("json", d))

    def test_restore_replaces_a_broken_database(self):
        d = self.fresh("sqlite")
        self.seed("sqlite", d)
        good = self.fresh("good")
        store = open_store("sqlite", d)
        os.makedirs(good, mode=0o700)
        target = sqlite3.connect(os.path.join(good, "state.db"))
        store.db.backup(target)
        target.close()
        store.db.execute("PRAGMA wal_checkpoint(TRUNCATE)")
        store.close()
        with open(os.path.join(d, "state.db"), "r+b") as f:
            f.write(b"\x00" * 100)  # destroys the header
        with self.assertRaises(sqlite3.DatabaseError):
            open_store("sqlite", d)
        for name in os.listdir(d):
            os.unlink(os.path.join(d, name))
        shutil.copy(os.path.join(good, "state.db"), os.path.join(d, "state.db"))
        os.chmod(os.path.join(d, "state.db"), 0o600)
        self.assertIn("worker_1", json.loads(self.dump("sqlite", d))["workers"])


class SchemaTests(StoreCase):
    def test_a_newer_schema_is_refused_and_left_untouched(self):
        d = self.fresh("sqlite")
        self.seed("sqlite", d)
        db = sqlite3.connect(os.path.join(d, "state.db"))
        db.execute(f"PRAGMA user_version={SCHEMA_VERSION + 1}")
        db.close()
        with self.assertRaises(SchemaTooNew):
            open_store("sqlite", d)
        db = sqlite3.connect(os.path.join(d, "state.db"))
        self.assertEqual(db.execute("PRAGMA user_version").fetchone()[0], SCHEMA_VERSION + 1)
        self.assertEqual(db.execute("SELECT count(*) FROM workers").fetchone()[0], 3)
        db.close()

    def test_unknown_record_fields_survive_a_round_trip(self):
        # A record field added by a later build rides along in the body column; no migration is needed for it.
        d = self.fresh("sqlite")
        store = open_store("sqlite", d)
        store.write_record(worker_record("w", "o", ["r"], from_the_future={"a": [1, 2]}), request_record("r", "w", extra_field="kept"))
        store.close()
        workers, requests, _ = open_store("sqlite", d).load_all()
        self.assertEqual(workers["w"]["worker"]["from_the_future"], {"a": [1, 2]})
        self.assertEqual(requests["r"]["request"]["extra_field"], "kept")

    def test_a_missing_table_is_reported_by_verify(self):
        d = self.fresh("sqlite")
        self.seed("sqlite", d)
        store = open_store("sqlite", d)
        store.db.execute("DROP TABLE quarantine")
        self.assertIn("missing table quarantine", store.verify())
        store.close()


class DamageTests(StoreCase):
    def test_a_broken_row_sets_only_that_record_aside(self):
        d = self.fresh("sqlite")
        self.seed("sqlite", d)
        store = open_store("sqlite", d)
        store.db.execute("UPDATE requests SET body='{broken' WHERE id='request_2'")
        workers, requests, problems = store.load_all()
        store.close()
        self.assertEqual(sorted(requests), ["request_1", "request_3"])
        self.assertEqual([p["name"] for p in problems], ["request_2.json"])

    def test_a_broken_file_sets_only_that_record_aside_in_json_too(self):
        d = self.fresh("json")
        self.seed("json", d)
        with open(os.path.join(d, "request_2.json"), "wb") as f:
            f.write(b"{broken")
        workers, requests, problems = open_store("json", d).load_all()
        self.assertEqual(sorted(requests), ["request_1", "request_3"])
        self.assertEqual([p["name"] for p in problems], ["request_2.json"])

    def test_unreadable_json_file_is_a_problem_not_a_crash(self):
        d = self.fresh("json")
        self.seed("json", d)
        os.chmod(os.path.join(d, "request_2.json"), 0)
        try:
            _, requests, problems = open_store("json", d).load_all()
        finally:
            os.chmod(os.path.join(d, "request_2.json"), 0o600)
        self.assertEqual([p["name"] for p in problems], ["request_2.json"])
        self.assertNotIn("request_2", requests)

    def test_a_damaged_header_loses_the_whole_history_of_the_database_format(self):
        # The blast radius differs: one broken JSON file costs one record, a broken header costs everything
        # until a backup is restored. The page content has no checksum, so a flipped text byte stays silent.
        d = self.fresh("sqlite")
        self.seed("sqlite", d)
        store = open_store("sqlite", d)
        store.db.execute("PRAGMA wal_checkpoint(TRUNCATE)")
        store.close()
        path = os.path.join(d, "state.db")
        with open(path, "r+b") as f:
            data = bytearray(f.read())
            offset = data.index(b"done worker_1")
            data[offset:offset + 4] = b"DONE"  # still valid JSON text
            f.seek(0)
            f.write(data)
        store = open_store("sqlite", d)
        self.assertEqual(store.verify(), [])  # undetected
        self.assertEqual(store.load_all()[1]["request_1"]["request"]["reply"], "DONE worker_1")
        store.close()
        with open(path, "r+b") as f:
            f.write(b"\xff" * 16)
        with self.assertRaises(sqlite3.DatabaseError):
            open_store("sqlite", d)


class PermissionTests(StoreCase):
    def modes(self, d):
        return {n: stat.S_IMODE(os.stat(os.path.join(d, n)).st_mode) for n in os.listdir(d)}

    def test_database_wal_and_shm_are_private(self):
        old = os.umask(0o022)  # the common default would give 0644
        try:
            d = self.fresh("sqlite")
            self.seed("sqlite", d)
            store = open_store("sqlite", d)
            store.write_record(worker_record("w", "o", ["r"]), request_record("r", "w"))
            modes = self.modes(d)
            store.close()
        finally:
            os.umask(old)
        self.assertEqual(modes, {"state.db": 0o600, "state.db-wal": 0o600, "state.db-shm": 0o600})

    def test_a_database_with_other_access_is_refused(self):
        d = self.fresh("sqlite")
        self.seed("sqlite", d)
        os.chmod(os.path.join(d, "state.db"), 0o644)
        with self.assertRaises(NotPrivate):
            open_store("sqlite", d)

    def test_read_only_database_fails_the_write_and_keeps_the_data(self):
        d = self.fresh("sqlite")
        self.seed("sqlite", d)
        before = self.dump("sqlite", d)
        os.chmod(os.path.join(d, "state.db"), 0o400)
        try:
            store = open_store("sqlite", d)
            with self.assertRaises(sqlite3.OperationalError):
                store.write_record(worker_record("w", "o", ["r"]), request_record("r", "w"))
            store.close()
        finally:
            os.chmod(os.path.join(d, "state.db"), 0o600)
        self.assertEqual(self.dump("sqlite", d), before)

    def test_a_read_only_directory_fails_json_saves_before_publishing(self):
        d = self.fresh("json")
        self.seed("json", d)
        before = self.dump("json", d)
        os.chmod(d, 0o500)
        try:
            store = open_store("json", d)
            with self.assertRaises(OSError):
                store.write_record(worker_record("w", "o", ["r"]), request_record("r", "w"))
        finally:
            os.chmod(d, 0o700)
        self.assertEqual(self.dump("json", d), before)


class WalSettingTests(StoreCase):
    def pragma(self, store, name):
        return store.db.execute(f"PRAGMA {name}").fetchone()[0]

    def test_configured_durability(self):
        d = self.fresh("sqlite")
        store = open_store("sqlite", d)
        self.assertEqual(self.pragma(store, "journal_mode"), "wal")
        self.assertEqual(self.pragma(store, "synchronous"), 2)  # FULL
        self.assertEqual(self.pragma(store, "fullfsync"), 1)
        self.assertEqual(self.pragma(store, "checkpoint_fullfsync"), 1)
        store.close()

    def test_a_second_connection_does_not_inherit_the_durability_settings(self):
        # journal_mode WAL persists in the file; synchronous and fullfsync are per connection. A tool or a
        # second code path that opens the database itself writes with the library defaults.
        d = self.fresh("sqlite")
        open_store("sqlite", d).close()
        other = sqlite3.connect(os.path.join(d, "state.db"))
        self.assertEqual(other.execute("PRAGMA journal_mode").fetchone()[0], "wal")
        self.assertEqual(other.execute("PRAGMA fullfsync").fetchone()[0], 0)
        other.close()

    def test_a_long_reader_keeps_the_wal_from_shrinking(self):
        d = self.fresh("sqlite")
        store = open_store("sqlite", d)
        store.db.execute("PRAGMA wal_autocheckpoint=0")
        reader = sqlite3.connect(os.path.join(d, "state.db"), isolation_level=None)
        reader.execute("BEGIN")
        reader.execute("SELECT count(*) FROM requests").fetchone()
        for i in range(50):
            store.write_record(worker_record(f"w{i}", "o", [f"r{i}"]), request_record(f"r{i}", f"w{i}", reply="x" * 8192))
        busy = store.db.execute("PRAGMA wal_checkpoint(TRUNCATE)").fetchone()
        wal = os.path.join(d, "state.db-wal")
        size_with_reader = os.path.getsize(wal)
        reader.execute("COMMIT")
        reader.close()
        done = store.db.execute("PRAGMA wal_checkpoint(TRUNCATE)").fetchone()
        self.assertEqual(busy[0], 1)  # blocked by the reader
        self.assertGreater(size_with_reader, 400_000)
        self.assertEqual((done[0], os.path.getsize(wal)), (0, 0))
        store.close()

    def test_acknowledged_commits_survive_without_a_clean_close(self):
        d = self.fresh("sqlite")
        store = open_store("sqlite", d)
        store.write_record(worker_record("w", "o", ["r"]), request_record("r", "w"))
        # Do not close: a new connection must find the commit through the WAL.
        self.assertIn("w", open_store("sqlite", d).load_all()[0])
        store.close()


if __name__ == "__main__":
    unittest.main()
