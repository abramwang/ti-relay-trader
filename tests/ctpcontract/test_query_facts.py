"""Observation-only schema; native semantics and durable isolation are tested in Go."""

import copy
from datetime import datetime
import gzip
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

    @unittest.skipUnless(os.environ.get("RELAY_OC_QUERY_FACTS_ACCEPTANCE_DIRECTORY"), "private acceptance not configured")
    def test_private_runtime_acceptance_packet(self):
        directory = Path(os.environ["RELAY_OC_QUERY_FACTS_ACCEPTANCE_DIRECTORY"]).resolve()
        names = set()
        for line in (directory / "SHA256SUMS").read_text().splitlines():
            sha, name = line.split(None, 1)
            name = name.lstrip(" *")
            path = (directory / name).resolve()
            self.assertTrue(path.is_relative_to(directory) and path.is_file())
            self.assertNotIn(name, names)
            self.assertEqual(hashlib.sha256(path.read_bytes()).hexdigest(), sha)
            names.add(name)
        self.assertEqual(names, {str(p.relative_to(directory)) for p in directory.rglob("*")
                                 if p.is_file()} - {"SHA256SUMS"})
        self.assertEqual((directory / "query-facts.schema.json").read_bytes(),
                         (ROOT / "query-facts.schema.json").read_bytes())
        read = lambda name: decode_json((directory / name).read_text())
        handoff, binding = read("handoff.json"), read("binding.json")
        route = {k: binding["scope"][k] for k in ("env", "broker_id", "gateway_id", "account_id")}
        self.assertEqual(route["env"], "test")
        prefix = f'relay:test:v1:{route["broker_id"]}:{route["gateway_id"]}'
        commands, replies = {}, {}
        for item in read("stream-index.json"):
            self.assertIn(item["file"], names)
            raw = (directory / item["file"]).read_bytes()
            self.assertEqual(len(raw), item["bytes"])
            self.assertEqual(hashlib.sha256(raw).hexdigest(), item["sha256"])
            body = decode_json(raw.decode("utf-8"))
            if item["kind"] == "command":
                self.assertEqual(item["stream"], prefix + ":cmd.query")
                self.assertNotIn(body["message_id"], commands)
                commands[body["message_id"]] = body
                continue
            self.assertEqual(item["stream"], prefix + ":reply")
            self.assertEqual(body["routing"], route)
            FACTS.validate(body)
            with self.assertRaises(ValidationError):
                VALIDATOR.validate(body)
            replies.setdefault(body["origin_message_id"], []).append(body)
        self.assertEqual(set(replies), set(commands))
        self.assertEqual(len(commands), 3)
        expected = {q["message_id"]: q for q in handoff["queries"]}
        self.assertEqual(set(commands), set(expected))
        for mid, pages in replies.items():
            pages.sort(key=lambda p: p["chunk"]["index"])
            rows = []
            for index, page in enumerate(pages):
                self.assertEqual(page["chunk"], {"index": index, "is_last": index == len(pages) - 1})
                self.assertEqual(page["status"], "completed" if index == len(pages) - 1 else "partial")
                for key in ("request_id", "correlation_id", "idempotency_key", "action"):
                    self.assertEqual(page[key], commands[mid][key])
                self.assertEqual(page["adapter_context"]["standard_validation"], expected[mid]["standard_validation"])
                rows.extend(page["payload"]["items"])
            coverage = expected[mid]["standard_validation"]["coverage"]
            self.assertEqual(len(rows), coverage["raw_rows"])
            self.assertEqual([row["source_index"] for row in rows], list(range(len(rows))))
            self.assertEqual(len({row["observation_id"] for row in rows}), len(rows))
            self.assertEqual(sum(row["quality"]["state"] == "mapped" for row in rows), coverage["mapped_rows"])
            for row in rows:
                native = row["native"]
                raw = json.dumps(native["fields_hex"], sort_keys=True, separators=(",", ":")).encode()
                self.assertEqual(hashlib.sha256(raw).hexdigest(), native["fields_sha256"])

        summary = read("heartbeat-summary.json")
        times, stream_times, counts = [], [], {}
        with gzip.open(directory / "heartbeat-window.jsonl.gz", "rt") as stream:
            for line in stream:
                wrapper = decode_json(line)
                raw = wrapper["body"].encode("utf-8")
                self.assertEqual(len(raw), wrapper["body_bytes"])
                self.assertEqual(hashlib.sha256(raw).hexdigest(), wrapper["body_sha256"])
                body = decode_json(wrapper["body"])
                self.assertEqual(body["routing"], route)
                self.assertEqual(body["counter_session_id"], summary["session"])
                self.assertEqual(body["payload"]["trade_date"], summary["trade_date"])
                adapter = body["adapter_context"]
                self.assertEqual(adapter["connection_generation"], summary["generation"])
                self.assertFalse(adapter["admission_evidence"].get("runtime_blocked_reason"))
                self.assertTrue(body["broker_ready"])
                self.assertTrue(adapter["transport_recovery_clear"])
                reason = adapter["operation_reasons"]["query"]
                counts[reason] = counts.get(reason, 0) + 1
                times.append(datetime.fromisoformat(body["produced_at"]))
                stream_times.append(int(wrapper["entry_id"].split("-")[0]))
        self.assertEqual(len(times), summary["count"])
        self.assertEqual(counts, summary["query_reasons"])
        gaps = [(b - a).total_seconds() * 1000 for a, b in zip(times, times[1:])]
        self.assertTrue(all(gap > 0 for gap in gaps))
        self.assertAlmostEqual(max(gaps), summary["max_produced_gap_ms"])
        self.assertEqual(max(b - a for a, b in zip(stream_times, stream_times[1:])), summary["max_stream_gap_ms"])
        self.assertEqual(times[0], datetime.fromisoformat(summary["first_produced_at"]))
        self.assertEqual(times[-1], datetime.fromisoformat(summary["last_produced_at"]))
        # This packet's duration is measured by Redis entry time, not producer time.
        self.assertAlmostEqual((stream_times[-1] - stream_times[0]) / 1000, float(summary["duration_seconds"]))


if __name__ == "__main__":
    unittest.main()
