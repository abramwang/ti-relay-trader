from io import BytesIO
import json
import unittest

from relay_sdk import RelayClient, RelayError
from relay_sdk.conditional import ACCOUNT_CAPABILITIES, CAPABILITIES


class SerialOrders(unittest.TestCase):
    def setUp(self):
        self.account = dict(account_id="00012345", environment="test", gateway_id="00012345",
                            asset_class="securities", broker_id="huaxin", enabled=True,
                            simulated=True, trading_enabled=True)
        self.calls = []
        self.stream = "relay:test:v1:huaxin:00012345:cmd.trade"
        self.assertions = []
        self.client = RelayClient("http://relay.invalid", account_id=self.account["account_id"], opener=self)
        self.params = dict(symbol="515300", exchange="SH", trade_side="B", price=1.243, qty=100,
                           gateway_order_id="order-1", basket_id="basket", idempotency_key="key-1",
                           trade_date="2026-12-23", condition=dict(
                               baseline_id="ab-example", ledger_revision="81", policy_revision=6,
                               fee_rule_id="fee", fee_rule_version=1, parent_command_id=None))
        self.capabilities = list(CAPABILITIES)

    def open(self, request, timeout):
        self.calls.append((request.get_method(), request.full_url, request.data))
        if request.full_url.endswith(("/orders", "/order-intent")):
            self.assertions.append(request.get_header("X-relay-expected-environment"))
        meta = dict(version="relay.trading.v1alpha1", capabilities=self.capabilities)
        if request.full_url.endswith("/schema"):
            data = meta
        elif request.full_url.endswith("/order-intent?action=order.cancel"):
            self.assertEqual(request.get_method(), "GET")
            self.assertEqual(request.get_header("Idempotency-key"), "attempt-key")
            self.assertEqual(request.get_header("X-relay-expected-environment"), self.env)
            data = self.publication
        elif request.full_url.endswith("/status"):
            deps = {k: dict(configured=True, status="ok") for k in ("database", "redis", "worker", "event_bridge")}
            data = dict(meta, status="ok", account=self.account, dependencies=deps)
        elif request.full_url.endswith("/orders"):
            original = json.loads(request.data)
            managed = "condition" not in original
            condition = original.pop("condition", {k:v for k,v in self.params["condition"].items() if v is not None})
            self.assertNotIn("parent_command_id", condition)
            self.result = data = dict(
                account_id="00012345", action="order.submit", command_id="7", message_id="msg-7",
                acceptance="accepted", publication="published", stream_id="10-0", replayed=False, account_managed=managed,
                stream_key=self.stream, idempotency_key=original["idempotency_key"],
                counter_session_id="session", connection_generation=1, order=original,
                condition=condition, revision_before="81", revision_after="83", order_status="created",
                cum_filled_qty=0, reservation=dict(id="sr-7", state="held", resource="cash",
                                                 amount="124.40", estimated_fee="0.10", remaining_qty=100,
                                                 cancel_budget="reserved"))
            if hasattr(self, "change_receipt"):
                self.change_receipt(data)
        else:
            self.assertEqual(request.full_url, "http://relay.invalid/v1/accounts/00012345/order-intent")
            self.assertEqual(request.get_method(), "GET")
            self.assertEqual(request.get_header("Idempotency-key"), "key-1")
            data = self.result
        return BytesIO(json.dumps(dict(ok=True, data=data)).encode())

    def test_cancel_recovery_requires_original_child_and_published_attempt(self):
        args = dict(idempotency_key="attempt-key", cancel_id="attempt", submit_command_id="7",
                    gateway_order_id="order-1", trade_date="2026-12-23")
        order = dict(account_id="00012345", gateway_order_id="order-1", trade_date="2026-12-23")
        for self.env, route in (("test", "test"), ("production", "prod")):
            original = dict(account_id="00012345", action="order.cancel", cancel_id="attempt",
                            submit_command_id="7", command_id="8", message_id="msg-8", request_id="req-8",
                            stream_key=f"relay:{route}:v1:huaxin:00012345:cmd.trade", stream_id="12-0",
                            publication="published", replayed=True, idempotency_key="attempt-key", order=order)
            self.publication = original
            got = self.client.get_cancel_intent(**args, expected_environment=self.env)
            self.assertEqual(got.raw, original)
            for field, wrong in (("stream_id", "0-0"), ("stream_id", "not-an-id"), ("action", "order.submit"),
                                 ("idempotency_key", "other"), ("cancel_id", "wrong"), ("message_id", "attempt"),
                                 ("submit_command_id", "6"), ("command_id", "7"), ("replayed", False),
                                 ("publication", "dispatch_unknown"), ("account_id", "wrong"), ("stream_key", "wrong"),
                                 ("order", dict(order, gateway_order_id="other")), ("order", dict(order, trade_date="2026-12-22"))):
                self.publication = dict(original, **{field: wrong})
                with self.assertRaises(RelayError) as err:
                    self.client.get_cancel_intent(**args, expected_environment=self.env)
                self.assertEqual(err.exception.code, "CANCEL_PUBLICATION_INVALID")
        self.assertTrue(all(method == "GET" and data is None for method, _, data in self.calls))
        self.calls.clear()
        for field, wrong in (("submit_command_id", "007"), ("cancel_id", ""), ("trade_date", "20261223")):
            with self.assertRaises(ValueError):
                self.client.get_cancel_intent(**dict(args, **{field: wrong}))
        self.assertFalse(self.calls)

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

    def test_same_code_both_scopes(self):
        for env, prefix in (("test", "test"), ("production", "prod")):
            with self.subTest(env=env):
                self.account.update(environment=env, simulated=False)
                self.stream = f"relay:{prefix}:v1:huaxin:00012345:cmd.trade"
                receipt = self.client.submit_order(**self.params, expected_environment=env)
                before = len(self.calls)
                original = self.client.get_order_intent(idempotency_key="key-1", expected_environment=env)
                self.assertEqual(self.assertions[-2:], [env, env])
                self.assertEqual(len(self.calls), before + 1)
                self.assertEqual(original.raw, receipt.raw)
                self.assertNotIn("expected_environment", original.raw["order"])
        with self.assertRaises(RelayError) as err:
            self.client.get_order_intent(idempotency_key="key-1")
        self.assertEqual(err.exception.code, "CONDITIONAL_RECEIPT_INVALID")
        self.assertEqual(self.assertions[-1], "test")

    def test_wrong_binding_never_submits(self):
        for field, value in (("environment", "production"), ("account_id", "00012346"),
                             ("gateway_id", "other"), ("broker_id", "other")):
            old = self.account[field]
            self.account[field] = value
            with self.assertRaises(RelayError) as err:
                self.client.submit_order(**self.params, expected_environment="test")
            self.assertEqual(err.exception.code, "ACCOUNT_SCOPE_MISMATCH")
            self.account[field] = old
        self.assertFalse(self.assertions)

    def test_wrong_stream_is_not_an_ack(self):
        for part, wrong in ((":test:", ":prod:"), ("huaxin", "other"), ("00012345", "00012346")):
            self.stream = "relay:test:v1:huaxin:00012345:cmd.trade".replace(part, wrong)
            for call in (lambda: self.client.submit_order(**self.params, expected_environment="test"),
                         lambda: self.client.get_order_intent(idempotency_key="key-1", expected_environment="test")):
                with self.assertRaises(RelayError) as err:
                    call()
                self.assertEqual(err.exception.code, "CONDITIONAL_RECEIPT_INVALID")
        self.assertEqual(sum(c[0] == "POST" for c in self.calls), 3)

    def test_invalid_scope_never_calls_network(self):
        for env in ("", "prod", "TEST", " production"):
            with self.assertRaises(ValueError):
                self.client.submit_order(**self.params, expected_environment=env)
            with self.assertRaises(ValueError):
                self.client.get_order_intent(idempotency_key="key-1", expected_environment=env)
        self.assertFalse(self.calls)

    def test_account_order_without_basket(self):
        self.capabilities = list(ACCOUNT_CAPABILITIES)
        params = dict(self.params, condition=None, basket_id=None, expected_environment="test")
        receipt = self.client.submit_order(**params)
        self.assertTrue(receipt.raw["account_managed"])
        self.assertNotIn("condition", json.loads(self.calls[-1][2]))
        self.assertEqual(receipt.message_id, self.client.get_order_intent(
            idempotency_key="key-1", expected_environment="test").message_id)
        self.result.pop("account_managed")
        with self.assertRaises(RelayError):
            self.client.get_order_intent(idempotency_key="key-1", expected_environment="test")

    def series(self):
        self.capabilities = list(ACCOUNT_CAPABILITIES)
        first = self.params.copy()
        del first["condition"], first["basket_id"]
        return [first, dict(first, gateway_order_id="order-2", idempotency_key="key-2")]

    def test_scoped_sequence(self):
        seen = []
        receipts = self.client.submit_orders(self.series(), expected_environment="test",
            on_receipt=lambda index, r: seen.append((index, r.raw["idempotency_key"])))
        self.assertEqual(seen, [(0, "key-1"), (1, "key-2")])
        self.assertEqual(len(receipts), 2)
        self.assertEqual(self.assertions, ["test", "test"])
        self.assertEqual([m for m, _, _ in self.calls], ["GET", "GET", "POST", "POST"])
        self.assertFalse(any("/batch" in url for _, url, _ in self.calls))

    def test_sequence_preflights_all_children(self):
        a, b = self.series()
        for change in (dict(idempotency_key="key-1"), dict(gateway_order_id="order-1"), dict(account_id="other"),
                       dict(trade_date="2026-12-24"), dict(qty=True), dict(price=float("nan")), dict(condition={})):
            with self.assertRaises(ValueError):
                self.client.submit_orders([a, dict(b, **change)],expected_environment="test", on_receipt=lambda *_: None)
        for kwargs in (dict(expected_environment="test"), dict(on_receipt=lambda *_: None),
                       dict(expected_environment="test", on_receipt=lambda *_: None, idempotency_key="aggregate")):
            with self.assertRaises(ValueError):
                self.client.submit_orders([a,b], **kwargs)
        self.assertFalse(self.calls)

    def test_sequence_stops_before_next_write(self):
        def unknown(data):
            data.update(publication="dispatch_unknown", stream_id=None)
            data["reservation"]["state"] = "unresolved"
        for mutate in (unknown, lambda d: d.update(replayed=True), lambda d: d.update(order_status="rejected")):
            self.setUp()
            self.change_receipt = mutate
            saved = []
            with self.assertRaises(RelayError) as error:
                self.client.submit_orders(self.series(), expected_environment="test",
                    on_receipt=lambda i, r: saved.append(i))
            self.assertEqual(error.exception.code, "ORDER_SEQUENCE_STOPPED")
            self.assertEqual(saved, [0])
            self.assertEqual(self.assertions, ["test"])
        self.setUp()
        del self.change_receipt
        def failed_write(i, receipt):
            raise OSError("no local journal")
        with self.assertRaises(OSError):
            self.client.submit_orders(self.series(), expected_environment="test", on_receipt=failed_write)
        self.assertEqual(self.assertions, ["test"])

    def test_no_fallback_to_old_service(self):
        with self.assertRaises(RelayError):
            self.client.submit_order(**dict(self.params, condition=None), expected_environment="test")
        with self.assertRaises(RelayError):
            self.client.cancel_order("order-1", cancel_id="cancel", idempotency_key="ck", expected_environment="test")
        self.assertFalse(any(call[0] == "POST" for call in self.calls))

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
