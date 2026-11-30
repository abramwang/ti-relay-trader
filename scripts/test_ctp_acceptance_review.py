"""Synthetic safety checks for the read-only private acceptance reviewer."""

import importlib.util
from pathlib import Path
import unittest

SPEC = importlib.util.spec_from_file_location("acceptance", Path(__file__).with_name("audit-ctp-acceptance.py"))
REVIEW = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(REVIEW)


class AcceptanceReviewTest(unittest.TestCase):
    def wrapped(self, sequence, previous="", kind="query_result"):
        record = {"sequence": sequence, "previous": previous, "entry": {"kind": kind}}
        return {"record": record, "sha256": REVIEW.digest(REVIEW.canonical(record))}

    def test_adjacent_and_selected_gaps(self):
        first = self.wrapped(10)
        second = self.wrapped(11, first["sha256"])
        third = self.wrapped(15, "unselected-prefix")
        records, summaries, adjacent = REVIEW.verify_records(map(REVIEW.canonical, [first, second, third]))
        self.assertEqual((len(records), len(summaries), adjacent), (3, 0, 1))

    def test_changed_record(self):
        row = self.wrapped(10)
        row["record"]["entry"]["kind"] = "changed"
        with self.assertRaisesRegex(ValueError, "digest"):
            REVIEW.verify_records([REVIEW.canonical(row)])

    def test_wrong_adjacent_link(self):
        with self.assertRaisesRegex(ValueError, "adjacent"):
            REVIEW.verify_records(map(REVIEW.canonical, [self.wrapped(10), self.wrapped(11, "wrong")]))

    def test_duplicate_or_reversed_sequence(self):
        for sequence in (9, 10):
            with self.assertRaisesRegex(ValueError, "sequence"):
                REVIEW.verify_records(map(REVIEW.canonical, [self.wrapped(10), self.wrapped(sequence)]))

    def test_summary_not_hash_chain_record(self):
        _, summaries, adjacent = REVIEW.verify_records([b'{"kind":"identity_checkpoint_summary"}'])
        self.assertEqual((len(summaries), adjacent), (1, 0))

    def test_duplicate_json_key(self):
        with self.assertRaisesRegex(ValueError, "duplicate JSON"):
            REVIEW.decode(b'{"record":1,"record":2}')

    def test_native_nul_and_zero_prefix(self):
        self.assertEqual(REVIEW.native_text(b" 0012\x00junk".hex()), "0012")
        self.assertEqual(REVIEW.native_text(b"\x00OLD".hex()), "")


if __name__ == "__main__":
    unittest.main()
