"""A database transaction ends where the file system and git begin. Both
stores behave the same at that border: the service orders the steps and the
recovery reconciles records with checkouts."""
import os
import subprocess
import unittest

from sqlstate import fsx
from sqlstate.common import open_store, run_with_crash
from sqlstate.model import request_record, worker_record
from sqlstate.reconcile import reconcile
from tests.helpers import KINDS, StoreCase


class GitBoundaryTests(StoreCase):
    def setUp(self):
        super().setUp()
        self.env = {**os.environ, "GIT_CONFIG_GLOBAL": os.devnull, "GIT_CONFIG_SYSTEM": os.devnull, "GIT_TERMINAL_PROMPT": "0"}
        self.repo = self.fresh("repo")
        os.makedirs(self.repo)
        self.git("init", "-q", "-b", "main")
        self.git("-c", "user.name=Synthetic", "-c", "user.email=synthetic@example.invalid", "commit", "-q", "--allow-empty", "-m", "base")
        self.repo = os.path.realpath(self.repo)

    def git(self, *args):
        subprocess.run(["git", "-C", self.repo, *args], check=True, capture_output=True, env=self.env)

    def worktree(self, name):
        return os.path.join(os.path.realpath(os.path.dirname(self.repo)), name)

    def mine(self, store, path):
        missing, orphans = reconcile(store, self.repo, self.env)
        return [p for p in missing if p == path], [p for p in orphans if p == path]

    def admit(self, store, path):
        store.write_record(worker_record("worker_G", "owner_A", ["request_G"], worktree=path), request_record("request_G", "worker_G", status="queued"))

    def test_receipt_first_then_checkout_leaves_a_record_without_checkout_after_a_crash(self):
        # admitWorker records the receipt before provisioning. A crash between the two is the same for both formats.
        for kind in KINDS:
            with self.subTest(kind=kind):
                path = self.worktree(f"wt-{kind}-1")
                d = self.fresh(kind)
                store = open_store(kind, d)
                self.admit(store, path)
                store.close()  # crash before `git worktree add`
                store = open_store(kind, d)
                store.recover()
                self.assertEqual(self.mine(store, path), ([path], []))
                store.close()

    def test_checkout_first_then_record_leaves_a_checkout_without_record_after_a_crash(self):
        for kind in KINDS:
            with self.subTest(kind=kind):
                path = self.worktree(f"wt-{kind}-2")
                self.git("worktree", "add", "-q", "-b", f"branch-{kind}", path)
                d = self.fresh(kind)
                store = open_store(kind, d)
                store.recover()  # crash before the record is written
                self.assertEqual(self.mine(store, path), ([], [path]))
                store.close()

    def test_rollback_of_a_transaction_does_not_remove_the_checkout(self):
        for kind in KINDS:
            with self.subTest(kind=kind):
                path = self.worktree(f"wt-{kind}-3")
                d = self.fresh(kind)

                def operation(store):
                    self.git("worktree", "add", "-q", "-b", f"branch3-{kind}", path)  # step outside of the transaction
                    self.admit(store, path)

                outcome, _, _ = run_with_crash(kind, d, operation, fault_at=0)
                self.assertEqual(outcome, "fault")
                store = open_store(kind, d)
                store.recover()
                self.assertEqual(store.load_all()[:2], ({}, {}))
                self.assertEqual(self.mine(store, path), ([], [path]))  # git kept it
                store.close()


if __name__ == "__main__":
    unittest.main()
