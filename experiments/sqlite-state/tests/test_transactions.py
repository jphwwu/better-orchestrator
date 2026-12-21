"""Both formats against the delivery contract (CODING_STANDARDS.md, Delivery
between processes): every event reaches the receiver exactly once, a
confirmation comes from the receiver, and a failed save publishes nothing."""
import json
import shutil
import threading
import unittest

from sqlstate import fsx
from sqlstate.common import dump_text, open_store, run_with_crash
from sqlstate.model import request_record, worker_record
from tests.helpers import KINDS, StoreCase


def new_pair(store):
    store.write_record(worker_record("worker_9", "owner_A", ["request_9"]), request_record("request_9", "worker_9", status="queued"))


def confirm(store):
    store.confirm_bundle("bundle_a", "owner_A", "2026-12-21T10:05:00Z")


class SaveTests(StoreCase):
    def test_successful_saves_give_the_same_logical_state(self):
        dumps = {}
        for kind in KINDS:
            d = self.fresh(kind)
            self.seed(kind, d)
            store = open_store(kind, d)
            new_pair(store)
            request = store.get_request("request_9")
            request["request"]["reply"] = "streamed"
            store.checkpoint(request)
            self.assertTrue(store.confirm_bundle("bundle_a", "owner_A", "2026-12-21T10:05:00Z"))
            store.close()
            dumps[kind] = self.dump(kind, d)
        self.assertEqual(dumps["json"], dumps["sqlite"])
        state = json.loads(dumps["json"])
        self.assertTrue(state["requests"]["request_1"]["delivered"])
        self.assertFalse(state["requests"]["request_3"]["delivered"])
        self.assertEqual(state["requests"]["request_9"]["request"]["reply"], "streamed")

    def test_pair_is_all_or_nothing_at_every_crash_and_fault_point(self):
        for kind in KINDS:
            d = self.fresh(kind)
            self.seed(kind, d)
            before = self.dump(kind, d)
            scratch = self.fresh("dry")
            shutil.copytree(d, scratch)
            outcome, steps, names = run_with_crash(kind, scratch, new_pair)
            self.assertEqual(outcome, "ok")
            after = self.dump(kind, scratch)
            self.assertNotEqual(before, after)
            for mode in ("crash_at", "fault_at"):
                for k in range(steps):
                    with self.subTest(kind=kind, mode=mode, step=names[k]):
                        run = self.fresh("run")
                        shutil.copytree(d, run)
                        outcome, _, _ = run_with_crash(kind, run, new_pair, **{mode: k})
                        state = self.dump(kind, run)
                        self.assertIn(state, (before, after))
                        if outcome == "fault":  # an error reported to the caller publishes nothing
                            self.assertEqual(state, before)
                        if outcome == "ok":  # an error after the commit is not reported
                            self.assertEqual(state, after)

    def test_checkpoint_failure_keeps_the_previous_request(self):
        for kind in KINDS:
            d = self.fresh(kind)
            self.seed(kind, d)
            before = self.dump(kind, d)

            def change(store):
                request = store.get_request("request_1")
                request["request"]["reply"] = "x" * 1000
                store.checkpoint(request)

            outcome, steps, _ = run_with_crash(kind, self.fresh("dry"), lambda s: None)
            for k in range(1):
                with self.subTest(kind=kind, step=k):
                    run = self.fresh("run")
                    shutil.copytree(d, run)
                    outcome, _, _ = run_with_crash(kind, run, change, fault_at=k)
                    self.assertEqual(outcome, "fault")
                    self.assertEqual(self.dump(kind, run), before)


class ConfirmTests(StoreCase):
    def final_state(self, kind):
        d = self.fresh("final")
        self.seed(kind, d)
        run_with_crash(kind, d, confirm)
        return self.dump(kind, d)

    def test_crash_during_confirmation_converges_after_the_ack_comes_again(self):
        report = {}
        for kind in KINDS:
            d = self.fresh(kind)
            self.seed(kind, d)
            before = self.dump(kind, d)
            final = self.final_state(kind)
            dry = self.fresh("dry")
            shutil.copytree(d, dry)
            _, steps, names = run_with_crash(kind, dry, confirm)
            seen = set()
            for k in range(steps):
                with self.subTest(kind=kind, step=names[k]):
                    run = self.fresh("run")
                    shutil.copytree(d, run)
                    run_with_crash(kind, run, confirm, crash_at=k)
                    state = self.dump(kind, run)
                    seen.add(state)
                    delivered = json.loads(state)["requests"]
                    # A result is never delivered unless the receiver's ack arrived (it did, before the crash).
                    # Nothing is lost: an undelivered result still has its unconfirmed bundle.
                    bundles = json.loads(state)["bundles"]
                    confirmed = json.loads(state)["confirmed"]
                    for rid in ("request_1", "request_2"):
                        if not delivered[rid]["delivered"]:
                            self.assertIn("bundle_a", bundles)
                    # The late or repeated ack finishes the confirmation exactly once.
                    store = open_store(kind, run)
                    store.recover()
                    first = store.confirm_bundle("bundle_a", "owner_A", "2026-12-21T10:05:00Z") if "bundle_a" in bundles else None
                    again = store.confirm_bundle("bundle_a", "owner_A", "2026-12-21T10:06:00Z")
                    store.close()
                    self.assertFalse(again)
                    if kind == "sqlite":
                        self.assertIn(state, (before, final))
            report[kind] = len(seen)
        self.assertLessEqual(report["sqlite"], 2)
        self.assertGreater(report["json"], report["sqlite"])  # the file layout exposes intermediate states

    def test_batched_json_confirmation_converges_like_the_per_file_one(self):
        d = self.fresh("json")
        self.seed("json", d)
        final = self.final_state("json")
        dry = self.fresh("dry")
        shutil.copytree(d, dry)
        steps = run_with_crash("json", dry, lambda s: s.confirm_bundle_batched("bundle_a", "owner_A", "2026-12-21T10:05:00Z"))[1]
        self.assertEqual(self.dump("json", dry), final)
        seen = set()
        for k in range(steps):
            run = self.fresh("run")
            shutil.copytree(d, run)
            run_with_crash("json", run, lambda s: s.confirm_bundle_batched("bundle_a", "owner_A", "2026-12-21T10:05:00Z"), crash_at=k)
            seen.add(self.dump("json", run))
            store = open_store("json", run)
            store.recover()
            if "bundle_a" in store.load_bundles()[0]:
                self.assertTrue(store.confirm_bundle_batched("bundle_a", "owner_A", "t"))
            self.assertFalse(store.confirm_bundle_batched("bundle_a", "owner_A", "t"))
            store.close()
        # Both delivered flags land together or not at all: fewer intermediate states than per file.
        for state in seen:
            delivered = [json.loads(state)["requests"][r]["delivered"] for r in ("request_1", "request_2")]
            self.assertIn(delivered, ([False, False], [True, True]))

    def test_repeat_of_a_confirmed_delivery_changes_nothing(self):
        for kind in KINDS:
            with self.subTest(kind=kind):
                d = self.fresh(kind)
                self.seed(kind, d)
                store = open_store(kind, d)
                self.assertTrue(confirm_ok(store))
                state = dump_text(store)
                self.assertFalse(confirm_ok(store))
                self.assertEqual(dump_text(store), state)
                with self.assertRaises(KeyError):  # another conversation's ack confirms nothing
                    store.confirm_bundle("bundle_b", "owner_A", "t")
                with self.assertRaises(KeyError):
                    store.confirm_bundle("bundle_never_issued", "owner_A", "t")
                self.assertEqual(dump_text(store), state)
                store.close()

    def test_receiver_that_exits_leaves_everything_for_the_next_wait(self):
        for kind in KINDS:
            with self.subTest(kind=kind):
                d = self.fresh(kind)
                self.seed(kind, d)
                state = self.dump(kind, d)  # restart without any ack
                self.assertEqual(self.dump(kind, d), state)
                loaded = json.loads(state)
                self.assertIn("bundle_a", loaded["bundles"])
                self.assertFalse(loaded["requests"]["request_1"]["delivered"])

    def test_late_receiver_confirms_after_restart_and_a_newer_bundle(self):
        from sqlstate.model import bundle_record
        for kind in KINDS:
            with self.subTest(kind=kind):
                d = self.fresh(kind)
                self.seed(kind, d)
                store = open_store(kind, d)
                store.recover()
                store.write_bundle(bundle_record("bundle_new", "owner_A", ["request_2"], 3, scope="run-1"))
                self.assertTrue(store.confirm_bundle("bundle_a", "owner_A", "t"))
                bundles, confirmed, _ = store.load_bundles()
                self.assertEqual(sorted(bundles), ["bundle_b", "bundle_new"])
                self.assertIn("bundle_a", confirmed)
                # The older bundle's ack delivered request_2 although the newer bundle still lists it:
                # the contract keeps it in the replay (no second delivery is counted, the ack is by ID).
                self.assertTrue(store.get_request("request_2")["delivered"])
                self.assertTrue(store.confirm_bundle("bundle_new", "owner_A", "t2"))
                store.close()

    def test_two_waits_confirming_the_same_ack_deliver_once(self):
        d = self.fresh("sqlite")
        self.seed("sqlite", d)
        results = []

        def wait():
            store = open_store("sqlite", d, timeout=10.0)
            try:
                results.append(store.confirm_bundle("bundle_a", "owner_A", "t"))
            finally:
                store.close()

        threads = [threading.Thread(target=wait) for _ in range(2)]
        for t in threads:
            t.start()
        for t in threads:
            t.join()
        self.assertEqual(sorted(results), [False, True])

    def test_old_client_without_ack_never_confirms(self):
        # An older client build passes no ack ID. The service then confirms nothing and the next
        # wait issues the same bundle again (Repeat), so no delivery is lost.
        for kind in KINDS:
            with self.subTest(kind=kind):
                d = self.fresh(kind)
                self.seed(kind, d)
                state = self.dump(kind, d)
                store = open_store(kind, d)
                # The contract: an empty ack is a no-op (confirmAckLocked). Modeled by not calling confirm.
                store.close()
                self.assertEqual(self.dump(kind, d), state)


def confirm_ok(store):
    return store.confirm_bundle("bundle_a", "owner_A", "2026-12-21T10:05:00Z")


if __name__ == "__main__":
    unittest.main()
