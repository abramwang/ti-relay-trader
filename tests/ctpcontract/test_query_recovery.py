import copy
import json
import unittest

from jsonschema import ValidationError
from query_contract import FORMATS, ROOT, StrictValidator, fixture_pages, validate_page


def recovery_failure(base, sync_code):
    body = copy.deepcopy(base)
    body.pop("chunk")
    body["payload"].pop("items")
    body.update(status="failed", code="QUERY_FAILED",
                message="query_result_unavailable_after_restart")
    body["adapter_context"]["query_evidence"].update(
        ticket=None, failure_stage="startup_recovery", sdk_return_code=sync_code,
        callback_error_id=None, snapshot_applied=False)
    body["adapter_context"]["standard_validation"] = {"raw_completed": None}
    return body


class QueryRecoveryTest(unittest.TestCase):
    def setUp(self):
        self.pages = fixture_pages()
        self.validators = [StrictValidator(json.loads((ROOT / name).read_text()),
                                          format_checker=FORMATS)
                           for name in ("query-page.schema.json", "query-page-fill-v2.schema.json")]

    def test_four_failures_preserve_unknowns(self):
        for name in ("asset", "positions", "orders", "fills"):
            for code in (None, 0, -2):
                with self.subTest(name=name, code=code):
                    body = recovery_failure(self.pages[name], code)
                    before = copy.deepcopy(body)
                    for validator in self.validators:
                        validator.validate(body)
                    validate_page(body)
                    self.assertEqual(body, before)

    def test_fail_closed(self):
        cases = [
            (("status",), "completed"), (("status",), "partial"),
            (("code",), "OK"), (("code",), "ORDER_SUBMIT_REJECTED"),
            (("chunk",), {"index": 0, "is_last": True}),
            (("payload", "items"), []), (("payload", "trade_date"), None),
            (("adapter_context", "standard_validation"), {}),
            (("adapter_context", "standard_validation", "raw_completed"), True),
            (("adapter_context", "standard_validation", "raw_completed"), False),
        ]
        for key, value in (("failure_stage", "before_enqueue"), ("failure_stage", "queue_expired"),
                           ("failure_stage", "other"), ("sdk_request_id", None),
                           ("sdk_request_id", 0), ("sdk_request_id", "4"),
                           ("connection_generation", None), ("callback_error_id", 0),
                           ("snapshot_applied", True)):
            cases.append((("adapter_context", "query_evidence", key), value))
        for path, value in cases:
            with self.subTest(path=path, value=value):
                body = recovery_failure(self.pages["fills"], 0)
                obj = body
                for key in path[:-1]:
                    obj = obj[key]
                obj[path[-1]] = value
                for validator in self.validators:
                    with self.assertRaises(ValidationError):
                        validator.validate(body)
        for name in ("asset", "positions", "orders", "fills"):
            body = copy.deepcopy(self.pages[name])
            body["adapter_context"]["query_evidence"]["failure_stage"] = "startup_recovery"
            for validator in self.validators:
                with self.assertRaises(ValidationError):
                    validator.validate(body)

    def test_before_enqueue_unchanged(self):
        body = recovery_failure(self.pages["fills"], None)
        evidence = body["adapter_context"]["query_evidence"]
        evidence.update(failure_stage="before_enqueue", sdk_request_id=None)
        for validator in self.validators:
            validator.validate(body)
            evidence["sdk_return_code"] = 0
            with self.assertRaises(ValidationError):
                validator.validate(body)
            evidence["sdk_return_code"] = None
