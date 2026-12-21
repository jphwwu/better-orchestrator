"""The two benchmark inputs hold the same logical history."""
import os
import unittest

from sqlstate import fixtures
from sqlstate.common import dump_text, open_store
from tests.helpers import StoreCase


class FixtureTests(StoreCase):
    def test_json_and_sqlite_fixtures_are_equal(self):
        j, s = self.fresh("json"), self.fresh("sqlite")
        os.makedirs(j, mode=0o700)
        ids = fixtures.build(j, s, workers=4, per_worker=5, reply_bytes=500, bundles=6, per_bundle=3, confirmed=10)
        self.assertEqual(len(ids), 20)
        a, b = open_store("json", j), open_store("sqlite", s)
        self.assertEqual(dump_text(a), dump_text(b))
        b.close()

    def test_the_generator_is_deterministic(self):
        first = self.fresh("a")
        second = self.fresh("b")
        for d in (first, second):
            os.makedirs(d, mode=0o700)
        fixtures.build(first, self.fresh("sa"), 3, 3, 300, bundles=2, per_bundle=2, confirmed=2)
        fixtures.build(second, self.fresh("sb"), 3, 3, 300, bundles=2, per_bundle=2, confirmed=2)
        self.assertEqual(dump_text(open_store("json", first)), dump_text(open_store("json", second)))


if __name__ == "__main__":
    unittest.main()
