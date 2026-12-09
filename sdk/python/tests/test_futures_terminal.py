"""Offline HTTP boundary checks, with no broker or Redis access."""

import json
import unittest
from io import BytesIO
from urllib.error import URLError

from relay_sdk import RelayClient, RelayConnectionError, RelayError


class Response(BytesIO):
    status = 200


class Opener:
    def __init__(self, data):
        self.data = data
        self.requests = []

    def open(self, req, timeout=None):
        self.requests.append(req)
        if isinstance(self.data, Exception):
            raise self.data
        return Response(json.dumps({"ok": True, "data": self.data}).encode())


class FuturesTerminalTests(unittest.TestCase):
    def test_prefixed_get_keeps_nullable_fields_and_diagnostics(self):
        account = {"account_id": "990000001", "route": {"env": "test", "account_id": "990000001"},
                   "heartbeat": {"trade_date": None}, "local_orders": [], "local_fills": [],
                   "local_order_diagnostics": [{"native_error_code": None, "message": "raw error"}],
                   "ledger_error": "unavailable", "execution": {"submit_enabled": False,
                   "markets": [{"exchange": "DCE", "submit_enabled": True}]}}
        opener = Opener({"accounts": [account]})
        client = RelayClient("http://relay.invalid/futures-test/", account_id="990000001", opener=opener)
        self.assertEqual(client.get_futures_account(), account)
        req = opener.requests[0]
        self.assertEqual(req.full_url, "http://relay.invalid/futures-test/v1/futures/terminal")
        self.assertEqual(req.get_method(), "GET")
        self.assertIsNone(req.data)

    def test_unresolved_account_does_not_become_empty_success(self):
        account = {"account_id": "990000001", "route": {"account_id": "990000001"}}
        for accounts in (None, {}, [None], [], [account, account],
                         [{"account_id": "990000001"}],
                         [{"account_id": "990000001", "route": {"account_id": "990000002"}}]):
            with self.subTest(accounts=accounts):
                client = RelayClient(opener=Opener({"accounts": accounts}))
                with self.assertRaises(RelayError):
                    client.get_futures_account("990000001")

    def test_empty_account_rejected_before_request(self):
        opener = Opener({})
        client = RelayClient(opener=opener)
        client.account_id = ""
        with self.assertRaises(ValueError):
            client.get_futures_account()
        self.assertEqual(opener.requests, [])

    def test_write_prefix_exact_price_and_no_retry_after_lost_response(self):
        intention = dict(account_id="990000001", security_id="A2701.DCE", trade_date="20261208",
                         trade_side="B", offset_type="O", qty=2, price="5199.000")
        opener = Opener(URLError("response lost"))
        client = RelayClient("http://relay.invalid/futures-test", opener=opener)
        with self.assertRaises(RelayConnectionError):
            client.submit_futures_order(idempotency_key="stable-submit", **intention)
        self.assertEqual(len(opener.requests), 1)
        self.assertEqual(opener.requests[0].full_url, "http://relay.invalid/futures-test/v1/futures/orders")
        self.assertEqual(json.loads(opener.requests[0].data), {
            "idempotency_key": "stable-submit", "order": {**intention, "hedge_type": "speculation"}})
        with self.assertRaises(RelayConnectionError):
            client.cancel_futures_order(idempotency_key="stable-cancel", account_id="990000001",
                                        gateway_order_id="synthetic-order", trade_date="20261208")
        self.assertEqual(len(opener.requests), 2)
        self.assertEqual(opener.requests[-1].full_url, "http://relay.invalid/futures-test/v1/futures/cancels")
        for method in (client.get_futures_order_command, client.get_futures_cancel_command):
            with self.assertRaises(RelayConnectionError):
                method(account_id="990000001", idempotency_key="stable-submit")
            self.assertEqual(opener.requests[-1].get_method(), "GET")


if __name__ == "__main__":
    unittest.main()
