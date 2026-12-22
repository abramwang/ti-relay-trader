from io import BytesIO
import json
import unittest

from relay_sdk import RelayClient, RelayError
from relay_sdk.conditional import CAPABILITIES


class SerialOrders(unittest.TestCase):
    def setUp(self):
        self.account = dict(account_id="00012345", environment="test", gateway_id="00012345",
                            asset_class="securities", broker_id="huaxin", enabled=True,
                            simulated=True, trading_enabled=True)
        self.calls = []
        self.client = RelayClient("http://relay.invalid", account_id=self.account["account_id"], opener=self)
        self.params = dict(symbol="515300", exchange="SH", trade_side="B", price=1.243, qty=100,
                           gateway_order_id="order-1", basket_id="basket", idempotency_key="key-1",
                           trade_date="2026-12-23", condition=dict(
                               baseline_id="ab-example", ledger_revision="81", policy_revision=6,
                               fee_rule_id="fee", fee_rule_version=1, parent_command_id=None))
        self.capabilities = list(CAPABILITIES)

    def open(self, request, timeout):
        self.calls.append((request.get_method(), request.full_url, request.data))
        meta = dict(version="relay.trading.v1alpha1", capabilities=self.capabilities)
        if request.full_url.endswith("/schema"):
            data = meta
        elif request.full_url.endswith("/status"):
            deps = {k: dict(configured=True, status="ok") for k in ("database", "redis", "worker", "event_bridge")}
            data = dict(meta, status="ok", account=self.account, dependencies=deps)
        elif request.full_url.endswith("/orders"):
            original = json.loads(request.data)
            condition = original.pop("condition")
            self.assertNotIn("parent_command_id", condition)
            self.result = data = dict(
                account_id="00012345", action="order.submit", command_id="7", message_id="msg-7",
                acceptance="accepted", publication="published", stream_id="10-0", replayed=False,
                stream_key="relay:test:v1:huaxin:00012345:cmd.trade", idempotency_key="key-1",
                counter_session_id="session", connection_generation=1, order=original,
                condition=condition, revision_before="81", revision_after="83", order_status="created",
                cum_filled_qty=0, reservation=dict(id="sr-7", state="held", resource="cash",
                                                 amount="124.40", estimated_fee="0.10", remaining_qty=100,
                                                 cancel_budget="reserved"))
        else:
            self.assertEqual(request.full_url, "http://relay.invalid/v1/accounts/00012345/order-intent")
            self.assertEqual(request.get_method(), "GET")
            self.assertEqual(request.get_header("Idempotency-key"), "key-1")
            data = self.result
        return BytesIO(json.dumps(dict(ok=True, data=data)).encode())

    def test_submit_and_lookup(self):
        receipt = self.client.submit_order(**self.params)
        self.assertEqual(receipt.raw["command_id"], "7")
        self.assertEqual(receipt.order.order_qty, 100)
        self.result.update(publication="dispatch_unknown", stream_id=None)
        self.result["reservation"].update(state="unresolved", cancel_budget="unknown")
        self.assertEqual(self.client.get_order_intent(idempotency_key="key-1").raw["publication"], "dispatch_unknown")
        self.result["account_id"] = "other"
        with self.assertRaises(RelayError):
            self.client.get_order_intent(idempotency_key="key-1")
        self.assertEqual(sum(c[0] == "POST" for c in self.calls), 1)

    def test_no_fallback(self):
        for k in ("idempotency_key", "basket_id", "trade_date", "gateway_order_id"):
            with self.assertRaises(ValueError):
                self.client.submit_order(**dict(self.params, **{k: None}))
        with self.assertRaises(ValueError):
            self.client.submit_order(**dict(self.params, condition={}))
        self.capabilities.pop()
        with self.assertRaises(RelayError):
            self.client.submit_order(**self.params)
        self.capabilities = list(CAPABILITIES)
        self.account["environment"] = "production"
        with self.assertRaises(RelayError):
            self.client.submit_order(**self.params)
        self.assertFalse(any(c[0] == "POST" for c in self.calls))
