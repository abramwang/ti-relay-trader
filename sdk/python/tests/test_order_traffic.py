from datetime import datetime, timedelta, timezone
from io import BytesIO
import json
import unittest
from unittest.mock import patch

from relay_sdk import Account, AccountBaselineSnapshot, RelayClient, RelayError


class OrderTrafficTests(unittest.TestCase):
    def setUp(self):
        self.scope = dict(account_id="00001", broker_id="huaxin", gateway_id="00001",
                          asset_class="securities", environment="test")
        self.account = Account.from_dict(self.scope)
        self.now = datetime(2026, 12, 22, 2, 30, tzinfo=timezone.utc)
        clock = patch("relay_sdk.order_traffic.datetime")
        clock.start().now.return_value = self.now
        self.addCleanup(clock.stop)
        self.client = RelayClient("http://relay.invalid", account_id="00001", opener=self)
        self.calls = []
        self.data = dict(
            self.scope, trade_date="2026-12-22", counter_session_id="session", connection_generation=2,
            revision_evidence=dict(epoch="a"*32, account_revision="17", unscoped_revision="4"),
            sampled_at=self.now.isoformat(), valid_until=(self.now + timedelta(seconds=1)).isoformat(),
            policy_revision=5, complete=True, reasons=[], publication_unknown=False, paused=True, active_orders=0,
            limits=dict(daily=20000, second=20, cancel_bp=8000), counts=dict(orders=1, cancels=0, second=1),
            remaining=dict(daily=19999, second=19, cancel_ratio=0, cancel_now=0))
        manifest = dict(scope=dict(self.scope, trade_date="20261222", counter_session_id="session",
                                   connection_generation=2), ledger_revision="17",
                        revision_evidence=self.data["revision_evidence"].copy(),
                        valid_until=(self.now + timedelta(seconds=60)).isoformat())
        self.baseline = AccountBaselineSnapshot(manifest, {}, {"status": "current"}, ())

    def open(self, request, timeout):
        self.calls.append((request.get_method(), request.full_url, request.data))
        return BytesIO(json.dumps(dict(ok=True, data=self.data, request_id="traffic",
                                       time=self.now.isoformat())).encode())

    def read(self, **options):
        return self.client.get_order_traffic(expected_account=self.account, trade_date="20261222", **options)

    def test_read_only_pinned(self):
        self.assertEqual(self.read(expected_baseline=self.baseline), self.data)
        self.assertEqual(self.calls, [("GET", "http://relay.invalid/v1/accounts/00001/order-traffic", None)])
        with self.assertRaises(ValueError):
            self.read(account_id="other")
        self.assertEqual(len(self.calls), 1)

    def test_unknown_has_no_headroom(self):
        self.data.update(complete=False, reasons=["publication_unknown"], publication_unknown=True,
                         counts=None, remaining=None)
        with self.assertRaises(RelayError) as exc:
            self.read()
        self.assertEqual(exc.exception.code, "ORDER_TRAFFIC_INCOMPLETE")
        self.assertFalse(self.read(require_complete=False)["complete"])
        self.data["remaining"] = {"daily": 1}
        with self.assertRaises(RelayError):
            self.read(require_complete=False)

    def test_expired_drift_and_invalid_counts(self):
        original = self.data
        for fields in (
            dict(trade_date="2026-12-21"), dict(account_id="other"), dict(environment="production"),
            dict(connection_generation=True), dict(connection_generation=3), dict(counter_session_id="new"),
            dict(active_orders=1), dict(policy_revision=0), dict(publication_unknown=True),
            dict(revision_evidence=dict(original["revision_evidence"], unscoped_revision="5")),
            dict(valid_until=self.now.isoformat()), dict(valid_until=(self.now+timedelta(seconds=2)).isoformat()),
            dict(counts=dict(orders=1, cancels=0, second=2)), dict(paused=0),
            dict(remaining=dict(original["remaining"], cancel_now=1)),
            dict(limits=dict(original["limits"], cancel_bp=10001)),
        ):
            self.data = dict(original, **fields)
            with self.subTest(fields=fields), self.assertRaises(RelayError):
                self.read(expected_baseline=self.baseline)

    def test_fee_rule_scope_and_coverage(self):
        rule = dict(account_id="00001", effective_from="2026-12-22", status="active")
        query = dict(account_id="00001", effective_on="2026-12-22", status="active", limit=500)
        data = dict(scope=self.scope, query=query, rules=[rule], count=1, is_complete=True)
        self.data = data

        def fetch():
            return self.client.get_fee_rules(expected_account=self.account, effective_on="20261222")

        self.assertEqual(fetch().count, 1)
        self.data = dict(data, rules=[], count=0)
        self.assertEqual(fetch().rules, ())
        for fields in (dict(scope=None), dict(scope=dict(self.scope, environment="production")),
                       dict(query=dict(query, effective_on="")), dict(rules=[dict(rule, account_id="other")]),
                       dict(rules=[dict(rule, effective_to="2026-12-21")]), dict(is_complete=1)):
            self.data = dict(data, **fields)
            with self.subTest(fields=fields), self.assertRaises(RelayError):
                fetch()
