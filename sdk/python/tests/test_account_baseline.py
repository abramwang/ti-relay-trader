"""Synthetic draft contract only. No network, counter, or execution calls."""

import copy
from io import BytesIO
import hashlib
from http.client import IncompleteRead
import json
import unittest
from urllib.error import HTTPError
from urllib.parse import parse_qs, urlsplit

from relay_sdk import AccountBaselineReadError, RelayCapabilityError, RelayClient, RelayError, retry_decision
from relay_sdk.account_baseline import _canonical


def encode(value):
    return json.dumps(value, ensure_ascii=False, sort_keys=True, separators=(",", ":")).encode()


def digest(value):
    return hashlib.sha256(encode(value)).hexdigest()


class Response(BytesIO):
    status = 200


class BaselineOpener:
    def __init__(self, count=501, *, optional_commands=False, mutate=None):
        self.requests, self.mutate, self.wire_mutate = [], mutate, None
        self.latest, self.validity_status, self.capability = "ab-B", "current", True
        self.rows = {resource: [] for resource in ("positions", "orders", "fills")}
        self.rows["positions"] = [
            {"record_id": f"position-{i:06d}", "security_id": f"{i:06d}.SH", "quantity": 100,
             "sellable_qty": 50, "frozen_qty": None, "sellable_includes_frozen_deduction": None,
             "note": "中文 / <>& \" \\ \n", "source_observed_at": "2026-11-19T01:00:01Z"}
            for i in range(count)]
        if optional_commands:
            self.rows["commands"] = [{"record_id": "unresolved-1", "gateway_order_id": None,
                                      "quantity_additive": False, "execution_state": "unknown"}]
        self.scope = {"environment": "test", "account_id": "a", "broker_id": "huaxin", "gateway_id": "g",
                      "trade_date": "20261119", "counter_session_id": "session-1", "connection_generation": 1}

    def manifest(self, identity):
        queries = []
        for resource, action in (("asset", "account.asset.query"), ("positions", "account.positions.query"),
                                 ("orders", "order.list.query"), ("fills", "fill.list.query")):
            count = 1 if resource == "asset" else len(self.rows[resource])
            queries.append({"resource": resource, "action": action, "origin_message_id": "query-" + resource,
                            "query_id": None, "counter_session_id": "session-1", "connection_generation": 1,
                            "trade_date": "20261119", "started_at": "2026-11-19T01:00:00Z",
                            "completed_at": "2026-11-19T01:00:01Z", "status": "completed", "last_page_seen": True,
                            "page_count": 1, "row_count": count, "pages": [{"page_index": 0, "row_count": count,
                            "message_id": "reply-" + resource, "stream": "synthetic:reply", "entry_id": f"{len(queries)+1}-0",
                            "body_sha256": "a" * 64, "is_last": True, "received_at": "2026-11-19T01:00:01Z"}]})
        return {"schema_version": "relay.account_baseline.v1", "baseline_id": identity, "scope": copy.deepcopy(self.scope),
                "publication_generation": "9007199254740993" if identity == "ab-A" else "9007199254740994",
                "ledger_revision": "9007199254740997", "collection_id": "synthetic-collection",
                "collection_started_at": "2026-11-19T01:00:00Z", "collection_completed_at": "2026-11-19T01:00:01Z",
                "published_at": "2026-11-19T01:00:02Z", "valid_until": "2026-11-19T01:01:00Z",
                "completeness": "complete", "missing_security_means_zero": True,
                "cash": {"cash_available": "12345678901234567890.123456789", "cash_total": "12345678901234567890.123456789", "frozen_cash": None, "frozen_fee": None,
                         "available_includes_frozen_deduction": None, "scope": {"kind": "counter", "currency": "CNY"}},
                "queries": queries, "resources": {name: {"total_rows": len(rows), "content_sha256": digest(rows),
                                                        "completeness": "complete"} for name, rows in self.rows.items()},
                "consistency": {"level": "reconciled_current", "broker_atomic": False,
                                "coverage_verified": True, "query_effects_reconciled": True,
                                "source_watermarks": [{"source_id": "synthetic-source", "stream": "synthetic:reply", "applied_entry_id": "4-0"}],
                                "fill_coverage": {"current_day": "synthetic-full-query", "cross_day": "synthetic-no-unresolved", "limitations": []}}, "limitations": []}

    def open(self, request, timeout=None):
        self.requests.append(request)
        assert request.get_method() == "GET" and request.data is None
        url = urlsplit(request.full_url)
        path = url.path
        query = {k: values[0] for k, values in parse_qs(url.query).items()}
        if path == "/v1/schema":
            data = {"version": "relay.trading.v1alpha1", "capabilities": ["accounts.current_baseline.v1"] if self.capability else []}
        else:
            assert path.startswith("/v1/accounts/a/baselines/")
            suffix = path.removeprefix("/v1/accounts/a/baselines/").split("/")
            identity = self.latest if suffix[0] == "current" else suffix[0]
            assert identity in ("ab-A", "ab-B")
            manifest = self.manifest(identity)
            if len(suffix) == 1:
                data = manifest
            elif suffix[1] == "validity":
                data = {"baseline_id": identity, "checked_at": "2026-11-19T01:00:03Z", "status": self.validity_status,
                        "current_ledger_revision": manifest["ledger_revision"], "valid_until": manifest["valid_until"],
                        "reasons": [] if self.validity_status == "current" else ["source_changed"]}
            else:
                resource = suffix[1]
                offset, limit = int(query.get("cursor", "0")), int(query["limit"])
                rows = copy.deepcopy(self.rows[resource][offset:offset+limit])
                total, end = len(self.rows[resource]), offset + len(rows)
                data = {"baseline_id": identity, "publication_generation": manifest["publication_generation"],
                        "ledger_revision": manifest["ledger_revision"], "resource": resource, "offset": offset,
                        "count": len(rows), "total_rows": total, "items": rows, "page_sha256": digest(rows),
                        "next_cursor": "" if end == total else str(end), "page_complete": end == total}
        if self.mutate:
            self.mutate(path, data, len(self.requests))
        envelope = {"ok": True, "data": data, "request_id": f"synthetic-{len(self.requests)}", "time": "2026-11-19T01:00:03Z"}
        raw = encode(envelope)
        if self.wire_mutate:
            raw = self.wire_mutate(path, raw)
        return Response(raw)


class RefreshOpener(BaselineOpener):
    actions = {"orders": ("order.list.query", "order_page"), "fills": ("fill.list.query", "fill_page"),
               "asset": ("account.asset.query", "asset_page"), "positions": ("account.positions.query", "position_page"),
               "fees": ("fee.list.query", "fee_page")}

    def __init__(self):
        super().__init__(count=2)
        self.posts, self.statuses = [], []
        self.receipt_change, self.result_change = {}, {}
        self.environment = "test"

    def open(self, request, timeout=None):
        url = urlsplit(request.full_url)
        if url.path == "/v1/accounts/a/status":
            assert request.get_method() == "GET"
            data = {"version": "relay.trading.v1alpha1", "status": "ok",
                    "capabilities": ["accounts.query_refresh.v1", "accounts.current_baseline.v1"],
                    "dependencies": {k: {"status": "ok", "configured": True}
                                     for k in ("database", "redis", "worker", "event_bridge")},
                    "account": {"account_id": "a", "broker_id": "huaxin", "gateway_id": "g",
                                "environment": self.environment, "asset_class": "securities",
                                "enabled": True, "trading_enabled": False, "simulated": True}}
        elif request.get_method() == "POST":
            kind = url.path.split("/")[-2]
            assert url.path == f"/v1/accounts/a/{kind}/refresh" and request.data is None
            request_id = request.get_header("X-request-id")
            self.posts.append((kind, request_id, url.query))
            data = {"request_id": request_id or "generated", "account_id": "a", "action": self.actions[kind][0],
                    "message_id": "query-" + kind, **self.receipt_change}
        elif url.path.startswith("/v1/command-status/"):
            assert request.get_method() == "GET" and url.query == "account_id=a"
            kind = url.path.split("query-")[-1]
            self.statuses.append(kind)
            action, result = self.actions[kind]
            data = {"origin_message_id": "query-" + kind, "account_id": "a", "action": action,
                    "expected_result_type": result, "state": "completed", "terminal": True,
                    "success": True, "contradictory": False, "terminal_count": 1, **self.result_change}
        else:
            return super().open(request, timeout)
        return Response(encode({"ok": True, "data": data}))


class AccountRefreshTests(unittest.TestCase):
    def setUp(self):
        self.opener = RefreshOpener()
        self.client = RelayClient(account_id="a", opener=self.opener)
        self.ids = {}

    def collect(self, **kwargs):
        opts = dict(expected_environment="test", trade_date="2026-11-19", request_prefix="plan.12:one",
                    on_receipt=lambda kind, r: self.ids.update({kind: r.message_id}))
        return self.client.refresh_account_baseline(**{**opts, **kwargs})

    def test_collect_and_reread_exact_group(self):
        snapshot = self.collect()
        kinds = ["orders", "fills", "asset", "positions"]
        self.assertEqual(self.opener.posts, [(k, "plan.12:one-" + k, "trade_date=20261119") for k in kinds])
        self.assertEqual(self.opener.statuses, kinds)
        self.assertEqual(self.ids, {k: "query-" + k for k in kinds})
        self.assertEqual(snapshot.validity["status"], "current")
        self.assertEqual(self.client.get_account_baseline(
            expected_environment="test", baseline_id=snapshot.baseline_id, expected_query_ids=self.ids,
        ).manifest, snapshot.manifest)
        self.assertEqual(len(self.opener.posts), 4)

    def test_other_group_never_supplies_current(self):
        def change(path, data, _):
            if path.endswith("/current"):
                data["queries"][0]["origin_message_id"] = "another-client"
        self.opener.mutate = change
        with self.assertRaises(AccountBaselineReadError) as exc:
            self.collect()
        self.assertEqual(exc.exception.code, "ACCOUNT_BASELINE_QUERY_MISMATCH")
        self.assertEqual(len(self.opener.posts), 4)
        self.assertEqual(len(exc.exception.responses), 1)

    def test_bad_request_before_any_post(self):
        for prefix in ("", None, "hx", "hx-x", "bad\nvalue", "a" * 119):
            with self.subTest(prefix=prefix), self.assertRaises(ValueError):
                self.collect(request_prefix=prefix)
        for kwargs in ({"trade_date": "20260229"}, {"trade_date": None}, {"on_receipt": None}):
            with self.assertRaises(ValueError):
                self.collect(**kwargs)
        for changes in ({"request_id": "bad\r\nkey"}, {"request_id": "hx-other"},
                        {"request_id": 42}, {"request_id": "1" * 129}, {"account_id": ""}):
            with self.assertRaises(ValueError):
                self.client.refresh_orders(**changes)
        for ids in ({}, {"orders": "x"}, {k: "same" for k in ("orders", "fills", "asset", "positions")}):
            with self.assertRaises(ValueError):
                self.client.get_current_account_baseline(expected_environment="test", trade_date="20261119",
                                                         expected_query_ids=ids)
        self.opener.environment = "production"
        with self.assertRaises(RelayError):
            self.collect()
        self.assertFalse(self.opener.posts)

    def test_receipt_must_be_saved_before_polling(self):
        def abort(kind, receipt):
            self.assertEqual(kind, "orders")
            raise RuntimeError("caller could not persist")
        with self.assertRaises(RuntimeError):
            self.collect(on_receipt=abort)
        self.assertEqual(len(self.opener.posts), 1)
        self.assertFalse(self.opener.statuses)

    def test_no_reissue_or_next_command_on_uncertainty(self):
        for changes in ({"replayed": True}, {"request_id": "other"}, {"account_id": "other"},
                        {"action": "fill.list.query"}, {"message_id": None}):
            self.opener.posts.clear()
            self.opener.receipt_change = changes
            with self.subTest(changes=changes), self.assertRaises(RelayError):
                self.collect()
            self.assertEqual(len(self.opener.posts), 1)
            self.assertFalse(self.opener.statuses)
        self.opener.receipt_change = {}
        for changes in ({"success": False}, {"terminal_count": 2}, {"terminal_count": True},
                        {"contradictory": True}, {"expected_result_type": "asset_page"},
                        {"replies": [{"account_id": "a", "request_id": "wrong"}]}):
            self.opener.posts.clear()
            self.opener.result_change = changes
            with self.subTest(changes=changes), self.assertRaises(RelayError):
                self.collect()
            self.assertEqual(len(self.opener.posts), 1)

    def test_single_refresh_has_no_implicit_followup(self):
        receipt = self.client.refresh_fees(request_id="a"*128, trade_date="20261119")
        self.assertEqual(self.opener.posts, [("fees", "a"*128, "trade_date=20261119")])
        self.assertFalse(self.opener.statuses)
        with self.assertRaises(RelayError):
            self.client.wait_for_refresh(receipt, account_id="another")
        self.assertTrue(self.client.wait_for_refresh(receipt).success)
        self.client.refresh_positions()
        self.assertEqual(self.opener.posts[-1], ("positions", None, ""))


class AccountBaselineTests(unittest.TestCase):
    def test_canonical_encoding_matches_existing_go_shared_vector(self):
        raw = r'{"z":null,"arr":[-0,-2,true,false,{"b":"1.2300","a":"\ud83d\ude00"}],"a":"\u4e2d<&/\u2028\u2029\n\t\u0000\\u2028"}'
        self.assertEqual(hashlib.sha256(_canonical(json.loads(raw))).hexdigest(),
                         "3f48a6270a936e8f8547f3301aa28c5e7e3606e0898dcc42c26587a8497c4d6d")

    def read(self, opener, **kwargs):
        return RelayClient(account_id="a", opener=opener).get_account_baseline(
            baseline_id="ab-A", expected_environment="test", **kwargs)

    def test_fixed_id_ignores_latest_and_reads_every_resource_then_validity(self):
        opener = BaselineOpener(optional_commands=True)
        snapshot = self.read(opener)
        self.assertEqual(snapshot.baseline_id, "ab-A")
        self.assertEqual(len(snapshot.resources["positions"]), 501)
        self.assertEqual(len(snapshot.resources["commands"]), 1)
        self.assertEqual(snapshot.manifest["publication_generation"], "9007199254740993")
        self.assertEqual(snapshot.manifest["cash"]["cash_available"], "12345678901234567890.123456789")
        self.assertIsNone(snapshot.resources["positions"][0]["frozen_qty"])
        self.assertEqual(snapshot.responses[-1].path, "/v1/accounts/a/baselines/ab-A/validity")
        self.assertEqual(len(snapshot.responses), 7)
        self.assertTrue(all(x.body_complete and json.loads(x.body) == x.envelope for x in snapshot.responses))
        self.assertFalse(any("/current" in r.full_url or "/ab-B" in r.full_url for r in opener.requests))
        again = self.read(opener)
        self.assertEqual(again.manifest, snapshot.manifest)

    def test_current_resolves_latest_once_then_pins_all_pages(self):
        opener = BaselineOpener()
        snapshot = RelayClient(account_id="a", opener=opener).get_current_account_baseline(
            trade_date="2026-11-19", expected_environment="test")
        self.assertEqual(snapshot.baseline_id, "ab-B")
        latest = [r for r in opener.requests if "/current" in r.full_url]
        self.assertEqual(len(latest), 1)
        self.assertIn("trade_date=20261119", latest[0].full_url)
        self.assertTrue(all("/ab-B/" in r.full_url for r in opener.requests[2:]))

    def test_empty_has_proof_and_partial_unavailable_do_not_become_empty_success(self):
        self.assertEqual(self.read(BaselineOpener(0)).resources["positions"], ())
        for state in ("partial", "unavailable"):
            def mutate(path, data, count):
                if path.endswith("ab-A"):
                    data.update(completeness=state, missing_security_means_zero=False, valid_until=None, ledger_revision=None)
            opener = BaselineOpener(0, mutate=mutate)
            with self.assertRaises(AccountBaselineReadError) as caught:
                self.read(opener)
            self.assertEqual(caught.exception.code, "ACCOUNT_BASELINE_" + state.upper())
            self.assertEqual(len(caught.exception.responses), 1)
            self.assertEqual(len(opener.requests), 2)

    def test_absent_capability_never_probes_draft_paths(self):
        opener = BaselineOpener()
        opener.capability = False
        with self.assertRaises(RelayCapabilityError) as caught:
            self.read(opener)
        self.assertEqual(caught.exception.code, "CAPABILITY_MISSING")
        self.assertEqual([urlsplit(r.full_url).path for r in opener.requests], ["/v1/schema"])

    def test_invalidated_fixed_id_never_switches_to_latest_and_keeps_pages(self):
        for state in ("invalidated", "expired", "unverifiable"):
            opener = BaselineOpener()
            opener.validity_status = state
            with self.assertRaises(AccountBaselineReadError) as caught:
                self.read(opener)
            error = caught.exception
            self.assertEqual(error.code, "ACCOUNT_BASELINE_" + state.upper())
            self.assertEqual(len(error.responses), 6)
            self.assertEqual(error.responses[0].envelope["data"]["baseline_id"], "ab-A")
            self.assertEqual(error.responses[-1].envelope["data"]["reasons"], ["source_changed"])
            self.assertFalse(error.retry_decision().automatic_retry)
            self.assertFalse(any("/current" in r.full_url for r in opener.requests))

    def test_page_scope_digest_and_coverage_failures_keep_offending_page(self):
        cases = {"identity": ("baseline_id", "ab-B"), "generation": ("publication_generation", "2"),
                 "revision": ("ledger_revision", "2"), "resource": ("resource", "fills"),
                 "gap": ("offset", 499), "count": ("count", True), "total": ("total_rows", 500),
                 "digest": ("page_sha256", "0"*64), "end": ("page_complete", False)}
        for name, (key, value) in cases.items():
            with self.subTest(name=name):
                def mutate(path, data, count):
                    if path.endswith("positions") and data["offset"] == 500:
                        data[key] = value
                opener = BaselineOpener(mutate=mutate)
                with self.assertRaises(AccountBaselineReadError) as caught:
                    self.read(opener)
                self.assertEqual(len(caught.exception.responses), 3)
                self.assertEqual(caught.exception.responses[-1].envelope["data"][key], value)

    def test_resource_digest_duplicate_identity_and_cross_account_rows(self):
        for scenario in ("digest", "duplicate", "account"):
            def mutate(path, data, count):
                if scenario == "digest" and path.endswith("ab-A"):
                    data["resources"]["positions"]["content_sha256"] = "0" * 64
                if scenario != "digest" and path.endswith("positions") and data["offset"] == 500:
                    data["items"][0]["record_id" if scenario == "duplicate" else "account_id"] = "position-000000" if scenario == "duplicate" else "other"
                    data["page_sha256"] = digest(data["items"])
            with self.assertRaises(AccountBaselineReadError):
                self.read(BaselineOpener(mutate=mutate))

    def test_query_proof_and_scope_are_not_inferred_from_complete_label(self):
        cases = ("query_missing", "query_partial", "query_count", "query_context", "query_page", "query_reused", "query_action", "coverage", "watermarks", "cash", "cash_integer", "scope", "revision", "atomic")
        for case in cases:
            with self.subTest(case=case):
                def mutate(path, data, count):
                    if not path.endswith("ab-A"):
                        return
                    if case == "query_missing": data["queries"].pop()
                    if case == "query_partial": data["queries"][0]["status"] = "partial"
                    if case == "query_count": data["queries"][0]["row_count"] += 1
                    if case == "query_context": data["queries"][0]["counter_session_id"] = "other"
                    if case == "query_page": data["queries"][0]["pages"][0]["page_index"] = 1
                    if case == "query_reused": data["queries"][1]["origin_message_id"] = data["queries"][0]["origin_message_id"]
                    if case == "query_action": data["queries"][3]["action"] = "trade.list.query"
                    if case == "coverage": data["consistency"]["coverage_verified"] = False
                    if case == "watermarks": del data["consistency"]["source_watermarks"]
                    if case == "cash": data["cash"] = None
                    if case == "cash_integer": data["cash"]["cash_available"] = 100
                    if case == "scope": data["scope"]["environment"] = "production"
                    if case == "revision": data["ledger_revision"] = 9007199254740997
                    if case == "atomic": data["consistency"]["broker_atomic"] = True
                with self.assertRaises(AccountBaselineReadError):
                    self.read(BaselineOpener(mutate=mutate))

    def test_validity_is_server_timed_and_version_bound_not_execution_lock(self):
        for key, value in (("baseline_id", "ab-B"), ("current_ledger_revision", "8"),
                           ("valid_until", "2026-11-19T01:02:00Z"), ("checked_at", "2026-11-19T01:01:00Z"),
                           ("checked_at", "2026-11-19T01:00:03"), ("reasons", ["unverified"])):
            def mutate(path, data, count):
                if path.endswith("validity"):
                    data[key] = value
            with self.assertRaises(AccountBaselineReadError):
                self.read(BaselineOpener(mutate=mutate))

    def test_row_page_and_byte_limits_fail_explicitly(self):
        for kwargs in ({"max_rows": 500}, {"max_pages": 1}, {"max_bytes": 100}):
            with self.assertRaises(AccountBaselineReadError) as caught:
                self.read(BaselineOpener(), **kwargs)
            self.assertEqual(caught.exception.code, "ACCOUNT_BASELINE_TOO_LARGE")
            if "max_bytes" in kwargs:
                self.assertFalse(caught.exception.responses[-1].body_complete)
                self.assertEqual(len(caught.exception.responses[-1].body), 101)
        self.assertEqual(len(self.read(BaselineOpener(10001)).resources["positions"]), 10001)

    def test_invalid_arguments_never_send_http(self):
        opener = BaselineOpener()
        for kwargs in ({"page_size": True}, {"page_size": 501}, {"max_pages": 0}, {"max_rows": 100001},
                       {"max_bytes": 0}, {"trade_date": "20260230"}):
            with self.assertRaises(ValueError):
                self.read(opener, **kwargs)
        client = RelayClient(account_id="a", opener=opener)
        for identity in (None, "", "current", "refresh", ".."):
            with self.assertRaises(ValueError):
                client.get_account_baseline(baseline_id=identity, expected_environment="test")
        self.assertEqual(opener.requests, [])

    def test_malformed_json_never_silently_normalizes(self):
        for broken in (b'{"ok":true,"ok":true,"data":{}}', b'{"ok":true,"data":{"n":NaN}}',
                       b'{"ok":true,"data":{"n":1.5}}', b'{"ok":true,"data":{"s":"\\ud800"}}', b'\xff',
                       b'{"ok":true,"data":{"n":9223372036854775808}}',
                       b'{"ok":true,"data":{"n":' + b'[' * 66 + b'0' + b']' * 66 + b'}}',
                       b'{"n":' + b'1' * 5000 + b'}'):
            for status in (200, 503):
                def wire(path, body):
                    if path == "/v1/schema":
                        return body
                    if status == 503:
                        raise HTTPError(path, status, "unavailable", {}, BytesIO(broken))
                    return broken
                opener = BaselineOpener()
                opener.wire_mutate = wire
                with self.assertRaises(AccountBaselineReadError) as caught:
                    self.read(opener)
                self.assertEqual(caught.exception.responses[-1].body, broken)
                self.assertEqual(caught.exception.responses[-1].status_code, status)
                self.assertEqual(caught.exception.status_code, status)

    def test_http_failures_keep_previous_evidence_and_do_not_retry(self):
        for status, code in ((403, "PERMISSION_DENIED"), (404, "ACCOUNT_BASELINE_UNAVAILABLE"),
                             (409, "ACCOUNT_BASELINE_SCOPE_CHANGED"), (410, "ACCOUNT_BASELINE_RETIRED"),
                             (503, "ACCOUNT_BASELINE_VERIFICATION_UNAVAILABLE")):
            def mutate(path, data, count):
                if path.endswith("positions") and data["offset"] == 500:
                    error = {"ok": False, "error": {"code": code, "message": "synthetic failure"}, "request_id": "failed-2"}
                    raise HTTPError(path, status, "failure", {}, BytesIO(encode(error)))
            opener = BaselineOpener(mutate=mutate)
            with self.assertRaises(AccountBaselineReadError) as caught:
                self.read(opener)
            error = caught.exception
            self.assertEqual((error.code, error.status_code, error.request_id), (code, status, "failed-2"))
            self.assertEqual(len(error.responses), 3)
            self.assertEqual(len(opener.requests), 4)
            self.assertEqual(json.loads(error.responses[-1].body), error.raw_response)
            self.assertFalse(error.retry_decision().automatic_retry)
            self.assertFalse(retry_decision(error).automatic_retry)

    def test_error_body_budget_is_bounded_and_explicitly_incomplete(self):
        def mutate(path, data, count):
            if path.endswith("ab-A"):
                raise HTTPError(path, 503, "unavailable", {}, BytesIO(b"x" * 1000))
        with self.assertRaises(AccountBaselineReadError) as caught:
            self.read(BaselineOpener(mutate=mutate), max_bytes=100)
        self.assertEqual(caught.exception.code, "ACCOUNT_BASELINE_TOO_LARGE")
        self.assertEqual(len(caught.exception.responses[-1].body), 101)
        self.assertFalse(caught.exception.responses[-1].body_complete)

    def test_read_failure_preserves_previous_pages_without_retry(self):
        class BrokenResponse(Response):
            def read(self, *args):
                raise failure

        class BrokenOpener(BaselineOpener):
            def open(self, request, timeout=None):
                response = super().open(request, timeout)
                if urlsplit(request.full_url).path.endswith("validity"):
                    return BrokenResponse()
                return response

        for failure in (OSError("synthetic read failure"), IncompleteRead(b'{"ok":', 30)):
            opener = BrokenOpener()
            with self.assertRaises(AccountBaselineReadError) as caught:
                self.read(opener)
            self.assertEqual(caught.exception.code, "ACCOUNT_BASELINE_VERIFICATION_UNAVAILABLE")
            self.assertEqual(len(caught.exception.responses), 6)
            self.assertEqual(caught.exception.responses[-1].body, getattr(failure, "partial", None))
            self.assertFalse(caught.exception.responses[-1].body_complete)
            self.assertEqual(len(opener.requests), 7)

    def test_repeated_cursor_and_missing_page_do_not_complete(self):
        def mutate(path, data, count):
            if path.endswith("positions") and data["offset"] == 500:
                data["next_cursor"] = "500"
        with self.assertRaises(AccountBaselineReadError):
            self.read(BaselineOpener(1001, mutate=mutate))

    def test_cumulative_byte_budget_cannot_be_reset_for_each_page(self):
        unlimited = self.read(BaselineOpener())
        size = sum(len(r.body) for r in unlimited.responses)
        self.assertEqual(self.read(BaselineOpener(), max_bytes=size).baseline_id, "ab-A")
        with self.assertRaises(AccountBaselineReadError) as caught:
            self.read(BaselineOpener(), max_bytes=size - 1)
        self.assertEqual(caught.exception.code, "ACCOUNT_BASELINE_TOO_LARGE")
        self.assertEqual(caught.exception.responses[-1].path, unlimited.responses[-1].path)


if __name__ == "__main__":
    unittest.main()
