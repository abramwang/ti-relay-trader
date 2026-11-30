"""Observation-only schema; native semantics and durable isolation are tested in Go."""

import copy
import hashlib
import json
import os
from pathlib import Path
import unittest

from jsonschema import ValidationError
from query_contract import FORMATS, ROOT, StrictValidator, VALIDATOR, decode_json, fixture_pages


SCHEMA = decode_json((ROOT / "query-facts.schema.json").read_text())
StrictValidator.check_schema(SCHEMA)
FACTS = StrictValidator(SCHEMA, format_checker=FORMATS)


def facts_page(kind):
    body = copy.deepcopy(fixture_pages()[kind])
    result = {"orders": "order", "fills": "fill", "asset": "asset"}[kind]
    body["result_type"] = result + "_facts_page"
    body["status"], body["chunk"] = "completed", {"index": 0, "is_last": True}
    body["payload"]["representation"] = "ctp.query_facts.v1"
    fields = {"BrokerID": "3939393900000000000000"}
    digest = hashlib.sha256(json.dumps(fields, sort_keys=True, separators=(",", ":")).encode()).hexdigest()
    body["payload"]["items"] = [{
        "observation_id": "ctp-query-observation-v1-" + "a" * 64,
        "source_index": 0,
        "native": {"format": "ctp.6.7.13.named-member-hex.le.v1",
                   "collected_at": body["produced_at"], "fields_hex": fields, "fields_sha256": digest},
        "values": None,
        "quality": {"state": "unresolved", "association": "unassociated", "issues": ["conversion_unavailable"]},
        "ledger_eligible": False, "risk_eligible": False,
    }]
    body["adapter_context"]["query_evidence"]["snapshot_applied"] = False
    body["adapter_context"]["standard_validation"] = {
        "raw_completed": True, "facts_complete": True,
        "standard_status": "failed", "standard_reason": "conversion_unavailable",
        "ledger_eligible": False, "risk_eligible": False,
        "coverage": {"scope": "whole_result", "raw_rows": 1, "observed_rows": 1,
                     "mapped_rows": 0, "unresolved_rows": 1},
    }
    return body


class QueryFactsSchemaTest(unittest.TestCase):
    def reject(self, body):
        with self.assertRaises(ValidationError):
            FACTS.validate(body)

    def test_three_observation_results_are_not_business_pages(self):
        for kind in ("orders", "fills", "asset"):
            with self.subTest(kind=kind):
                body = facts_page(kind)
                before = copy.deepcopy(body)
                FACTS.validate(body)
                self.assertEqual(before, body)
                with self.assertRaises(ValidationError):
                    VALIDATOR.validate(body)

    def test_eligibility_types_and_nulls(self):
        paths = [("routing", "env", "prod"), ("result_type", "asset_facts_page"),
                 ("adapter_context", "query_evidence", "sdk_request_id", None),
                 ("adapter_context", "query_evidence", "snapshot_applied", True),
                 ("adapter_context", "standard_validation", "raw_completed", None),
                 ("adapter_context", "standard_validation", "risk_eligible", True),
                 ("adapter_context", "standard_validation", "output_complete", False),
                 ("payload", "items", 0, "ledger_eligible", None),
                 ("payload", "items", 0, "source_index", 1.0),
                 ("payload", "items", 0, "native", "fields_hex", "BrokerID", None),
                 ("payload", "items", 0, "native", "fields_sha256", "a" * 64 + "\n"),
                 ("payload", "items", 0, "observation_id", "economic-fill-1")]
        for *path, value in paths:
            with self.subTest(path=path):
                body = facts_page("fills")
                target = body
                for part in path[:-1]:
                    target = target[part]
                target[path[-1]] = value
                self.reject(body)

    def test_partial_means_pagination_and_failure_has_no_rows(self):
        body = facts_page("orders")
        body["status"] = "partial"
        self.reject(body)
        body["chunk"]["is_last"] = False
        FACTS.validate(body)
        body["status"], body["code"] = "failed", "QUERY_FAILED"
        del body["chunk"]
        del body["payload"]["items"]
        quality = body["adapter_context"]["standard_validation"]
        del quality["coverage"]
        quality["facts_complete"], quality["raw_completed"] = False, False
        FACTS.validate(body)
        body["payload"]["items"] = []
        self.reject(body)

    def test_startup_unknown_is_not_invented_false(self):
        body = facts_page("asset")
        body["status"], body["code"] = "failed", "QUERY_FAILED"
        del body["chunk"]
        del body["payload"]["items"]
        quality = body["adapter_context"]["standard_validation"]
        del quality["coverage"]
        quality["facts_complete"], quality["raw_completed"] = False, None
        evidence = body["adapter_context"]["query_evidence"]
        evidence["failure_stage"], evidence["ticket"], evidence["callback_error_id"] = "startup_recovery", None, None
        FACTS.validate(body)
        quality["raw_completed"] = False
        self.reject(body)

    @unittest.skipUnless(os.environ.get("RELAY_OC_QUERY_FACTS_DIRECTORY"), "private candidate not configured")
    def test_private_oc_candidate_four_pages(self):
        directory = Path(os.environ["RELAY_OC_QUERY_FACTS_DIRECTORY"])
        pages = 0
        for kind, expected in (("order", 73), ("fill", 38), ("asset", 1)):
            wrapper = decode_json((directory / (kind + ".facts.json")).read_text())
            rows = []
            for body in wrapper["messages"]:
                FACTS.validate(body)
                with self.assertRaises(ValidationError):
                    VALIDATOR.validate(body)
                rows.extend(body["payload"]["items"])
                pages += 1
            self.assertEqual(len(rows), expected)
            self.assertEqual([row["source_index"] for row in rows], list(range(expected)))
            self.assertEqual(len({row["observation_id"] for row in rows}), expected)
        self.assertEqual(pages, 4)


if __name__ == "__main__":
    unittest.main()
