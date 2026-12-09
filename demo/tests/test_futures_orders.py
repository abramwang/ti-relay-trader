"""Synthetic client responses only; these tests never contact a live service."""

import contextlib
import io
import json
import unittest
from unittest.mock import Mock, patch

from relay_sdk import RelayTimeoutError
from demo import futures_orders as demo


def order(status="working", *, filled=0, leaves=2):
    return {"account_id": demo.ACCOUNT, "gateway_order_id": "synthetic-order",
            "trade_date": "20261208", "exchange": "DCE", "gateway_status": status,
            "order_qty": 2, "cum_filled_qty": filled, "leaves_qty": leaves,
            "limit_price": "5199.000", "native_ids": {"order_sys_id": "synthetic-sys"}}


def account(row=None):
    return {"account_id": demo.ACCOUNT, "route": dict(demo.ROUTE),
            "heartbeat": {"trade_date": "20261208", "counter_session_id": "synthetic-session"},
            "execution": {"submit_enabled": False, "cancel_enabled": False,
                          "markets": [{"exchange": "DCE", "submit_enabled": True, "cancel_enabled": True}]},
            "local_orders": [row] if row else [], "local_fills": [], "local_order_diagnostics": []}


def publication(command_id=1):
    return {"gateway_order_id": "synthetic-order", "publication": {
        "command_id": command_id, "state": "published", "command_published": True}}


class DemoTests(unittest.TestCase):
    def setUp(self):
        self.client = Mock()
        self.client.get_futures_account.return_value = account(order())
        self.client.preview_futures_order.return_value = {"price_valid": True, "blockers": [], "can_submit": False}
        self.client.submit_futures_order.return_value = publication()
        self.client.cancel_futures_order.return_value = publication(2)
        self.client.list_futures_commands.return_value = {"route": dict(demo.ROUTE), "items": []}
        self.argv = ["submit", "--price", "5199.000", "--qty", "2"]

    def run_cli(self, argv):
        output = io.StringIO()
        with patch.object(demo, "RelayClient", return_value=self.client), contextlib.redirect_stdout(output):
            result = demo.main(argv)
        return result, [json.loads(line) for line in output.getvalue().splitlines()]

    def test_default_preview_never_publishes(self):
        result, _ = self.run_cli(self.argv)
        self.assertEqual(result, 0)
        self.client.submit_futures_order.assert_not_called()
        self.client.cancel_futures_order.assert_not_called()
        self.client.preview_futures_order.assert_called_once_with(account_id=demo.ACCOUNT,
            security_id="A2701.DCE", trade_date="20261208", trade_side="B", offset_type="O",
            hedge_type="speculation", qty=2, price="5199.000")

    def test_blocked_preview_and_off_tick_do_not_submit(self):
        for preview in ({"price_valid": False, "blockers": ["price_off_tick"]},
                        {"price_valid": True, "blockers": ["broker_not_ready"]}):
            self.client.preview_futures_order.return_value = preview
            result, _ = self.run_cli(self.argv + ["--execute", "--request-id", "submit-one"])
            self.assertEqual(result, 2)
        self.client.submit_futures_order.assert_not_called()

    def test_submit_market_permission_and_actual_broker_day(self):
        result, output = self.run_cli(self.argv + ["--execute", "--request-id", "submit-one"])
        self.assertEqual(result, 0)
        self.assertEqual(self.client.submit_futures_order.call_args.kwargs["trade_date"], "20261208")
        self.assertEqual(self.client.submit_futures_order.call_args.kwargs["price"], "5199.000")
        self.assertEqual(output[-1]["status"], "working")
        self.client.cancel_futures_order.assert_not_called()

    def test_wrong_scope_or_missing_day_never_publishes(self):
        cases = []
        for field, value in (("env", "prod"), ("broker_id", "ctp_other"), ("gateway_id", "other")):
            a = account()
            a["route"][field] = value
            cases.append(a)
        a = account()
        a["heartbeat"]["trade_date"] = None
        cases.append(a)
        for a in cases:
            self.client.get_futures_account.return_value = a
            result, _ = self.run_cli(self.argv + ["--execute", "--request-id", "submit-one"])
            self.assertEqual(result, 2)
        self.client.submit_futures_order.assert_not_called()

    def test_requires_explicit_distinct_keys_before_network(self):
        submit_cancel = ["submit-cancel"] + self.argv[1:] + ["--execute"]
        cancel = ["cancel", "--gateway-order-id", "synthetic-order", "--execute"]
        variants = [(self.argv + ["--execute"], "submit --execute requires --request-id"),
                    (cancel, "cancel --execute requires --request-id"),
                    (submit_cancel, "submit-cancel --execute requires --request-id"),
                    (submit_cancel + ["--request-id", "open"], "submit-cancel --execute requires --cancel-request-id"),
                    (submit_cancel + ["--request-id", "same", "--cancel-request-id", "same"], "requires different --request-id and --cancel-request-id"),
                    (self.argv + ["--execute", "--request-id", "bad key"], "--request-id must be 1..128 ASCII characters"),
                    (submit_cancel + ["--request-id", "open", "--cancel-request-id", "bad key"], "--cancel-request-id must be 1..128 ASCII characters")]
        for argv, message in variants:
            with self.subTest(argv=argv), patch.object(demo, "RelayClient") as constructor:
                output = io.StringIO()
                with contextlib.redirect_stderr(output), self.assertRaises(SystemExit) as stopped:
                    demo.main(argv)
                self.assertEqual(stopped.exception.code, 2)
                self.assertIn(message, output.getvalue())
                self.assertIn("no request was sent", output.getvalue())
                if argv[0] in {"submit", "cancel"}:
                    self.assertNotIn("cancel-request-id", output.getvalue())
                constructor.assert_not_called()
        self.client.get_futures_account.assert_not_called()

    def test_key_format_boundaries_before_network(self):
        for key in ("", "_invalid", "invalid/key", "a" * 129, "non-ascii-\u4e00"):
            with self.subTest(key=key), patch.object(demo, "RelayClient") as constructor:
                with contextlib.redirect_stderr(io.StringIO()), self.assertRaises(SystemExit):
                    demo.main(self.argv + ["--execute", "--request-id", key])
                constructor.assert_not_called()
        for key in ("1", "a" * 128, "sdk.A_1:open-001"):
            with self.subTest(key=key):
                result, _ = self.run_cli(self.argv + ["--execute", "--request-id", key])
                self.assertEqual(result, 0)
                self.assertEqual(self.client.submit_futures_order.call_args.kwargs["idempotency_key"], key)
        self.client.cancel_futures_order.assert_not_called()

    def test_case_help_distinguishes_preview_and_cancel_keys(self):
        for case in ("submit", "submit-cancel", "cancel", "inspect"):
            with self.subTest(case=case), patch.object(demo, "RelayClient") as constructor:
                output = io.StringIO()
                with contextlib.redirect_stdout(output), self.assertRaises(SystemExit) as stopped:
                    demo.main([case, "--help"])
                self.assertEqual(stopped.exception.code, 0)
                help_text = " ".join(output.getvalue().split())
                if case == "inspect":
                    self.assertIn("does not send a command", help_text)
                else:
                    self.assertIn("required with --execute, optional for preview", help_text)
                self.assertEqual("--cancel-request-id" in help_text, case == "submit-cancel")
                constructor.assert_not_called()

    def test_submit_timeout_never_retries_or_cancels(self):
        self.client.submit_futures_order.side_effect = RelayTimeoutError("lost response")
        result, output = self.run_cli(self.argv + ["--execute", "--request-id", "submit-one"])
        self.assertEqual(result, 2)
        self.client.submit_futures_order.assert_called_once()
        self.client.cancel_futures_order.assert_not_called()
        self.assertEqual(output[-1]["request_id"], "submit-one")

    def test_unknown_publication_never_attempts_cancel(self):
        self.client.submit_futures_order.return_value = {"publication": {"command_id": 1, "state": "attempted", "command_published": None}}
        result, _ = self.run_cli(["submit-cancel"] + self.argv[1:] + ["--execute", "--request-id", "submit-one", "--cancel-request-id", "cancel-one"])
        self.assertEqual(result, 2)
        self.client.submit_futures_order.assert_called_once()
        self.client.cancel_futures_order.assert_not_called()

    def test_submit_cancel_partial_remainder_waits_for_real_cancelled(self):
        working = account(order(filled=1, leaves=1))
        done = account(order("cancelled", filled=1, leaves=0))
        done["local_fills"] = [{"gateway_order_id": "synthetic-order", "qty": 1, "price": "5199.000"}]
        self.client.get_futures_account.side_effect = [account(), working, working, working, done]
        with patch.object(demo.time, "sleep") as sleep:
            result, output = self.run_cli(["submit-cancel"] + self.argv[1:] + ["--execute", "--request-id", "submit-one", "--cancel-request-id", "cancel-one"])
        self.assertEqual(result, 0)
        self.client.submit_futures_order.assert_called_once()
        self.client.cancel_futures_order.assert_called_once_with(account_id=demo.ACCOUNT,
            gateway_order_id="synthetic-order", trade_date="20261208", idempotency_key="cancel-one")
        sleep.assert_called_once()
        self.assertEqual(output[-1]["status"], "cancelled")
        self.assertEqual(output[-1]["order"]["cum_filled_qty"], 1)
        self.assertEqual(len(output[-1]["fills"]), 1)

    def test_fill_wins_before_cancel_no_replacement_or_close(self):
        self.client.get_futures_account.side_effect = [account(), account(order()), account(order("filled", filled=2, leaves=0))]
        result, output = self.run_cli(["submit-cancel"] + self.argv[1:] + ["--execute", "--request-id", "submit-one", "--cancel-request-id", "cancel-one"])
        self.assertEqual(result, 2)
        self.assertEqual(output[-1]["gateway_status"], "filled")
        self.client.cancel_futures_order.assert_not_called()
        self.client.submit_futures_order.assert_called_once()

    def test_cancel_preview_does_not_publish(self):
        result, _ = self.run_cli(["cancel", "--gateway-order-id", "synthetic-order"])
        self.assertEqual(result, 0)
        self.client.cancel_futures_order.assert_not_called()

    def test_cancel_timeout_never_retries(self):
        self.client.cancel_futures_order.side_effect = RelayTimeoutError("lost cancel response")
        result, output = self.run_cli(["cancel", "--gateway-order-id", "synthetic-order", "--execute", "--request-id", "cancel-one"])
        self.assertEqual(result, 2)
        self.client.cancel_futures_order.assert_called_once()
        self.assertEqual(output[-1]["request_id"], "cancel-one")

    def test_cancel_rejection_does_not_change_working_order(self):
        self.client.list_futures_commands.return_value = {"route": dict(demo.ROUTE), "items": [
            {"command_id": 2, "response": {"state": "failed", "code": "BROKER_CANCEL_REJECTED", "message": "native rejection"}}]}
        result, output = self.run_cli(["cancel", "--gateway-order-id", "synthetic-order", "--execute", "--request-id", "cancel-one"])
        self.assertEqual(result, 2)
        self.assertEqual(output[-1]["status"], "working")
        self.assertFalse(output[-1]["success"])
        self.assertEqual(output[-1]["response"]["code"], "BROKER_CANCEL_REJECTED")

    def test_missing_or_bad_order_projection_cannot_cancel(self):
        for a in (account(), {**account(order()), "local_order_error": "unavailable"}):
            self.client.get_futures_account.return_value = a
            result, _ = self.run_cli(["cancel", "--gateway-order-id", "synthetic-order", "--execute", "--request-id", "cancel-one"])
            self.assertEqual(result, 2)
        self.client.cancel_futures_order.assert_not_called()

    def test_cancel_failure_is_not_success_even_if_other_cancel_wins(self):
        self.client.get_futures_account.side_effect = [account(order()), account(order("cancelled", leaves=0))]
        self.client.list_futures_commands.return_value = {"route": dict(demo.ROUTE), "items": [
            {"command_id": 2, "response": {"state": "failed", "code": "BROKER_CANCEL_REJECTED"}}]}
        result, output = self.run_cli(["cancel", "--gateway-order-id", "synthetic-order", "--execute", "--request-id", "cancel-one"])
        self.assertEqual(result, 2)
        self.assertEqual(output[-1]["status"], "cancelled")
        self.assertFalse(output[-1]["success"])

    def test_broker_rejection_preserves_raw_diagnostics(self):
        a = account(order("rejected", leaves=0))
        a["local_order_diagnostics"] = [{"gateway_order_id": "synthetic-order", "message": "native rejection", "native_error_code": None, "embedded_code": "40045"}]
        self.client.get_futures_account.return_value = a
        result, output = self.run_cli(self.argv + ["--execute", "--request-id", "submit-one"])
        self.assertEqual(result, 2)
        self.assertIsNone(output[-1]["diagnostics"][0]["native_error_code"])
        self.assertEqual(output[-1]["diagnostics"][0]["embedded_code"], "40045")

    def test_command_failure_without_order_stops(self):
        self.client.get_futures_account.return_value = account()
        self.client.list_futures_commands.return_value = {"route": dict(demo.ROUTE), "items": [
            {"command_id": 1, "response": {"state": "failed", "code": "ORDER_SUBMIT_REJECTED"}}]}
        result, output = self.run_cli(self.argv + ["--execute", "--request-id", "submit-one"])
        self.assertEqual(result, 2)
        self.assertIsNone(output[-1]["order"])

    def test_no_event_timeout_is_not_failure_terminal(self):
        self.client.get_futures_account.return_value = account()
        with patch.object(demo.time, "monotonic", side_effect=[0, 31]):
            result, output = self.run_cli(self.argv + ["--execute", "--request-id", "submit-one"])
        self.assertEqual(result, 2)
        self.assertTrue(any(e["event"] == "observation_timeout" for e in output))
        self.client.submit_futures_order.assert_called_once()
        self.client.cancel_futures_order.assert_not_called()

    def test_history_pagination_and_wrong_route(self):
        self.client.list_futures_commands.side_effect = [
            {"route": dict(demo.ROUTE), "items": [], "next_before_id": 100},
            {"route": dict(demo.ROUTE), "items": [{"command_id": 1, "response": {"state": "failed"}}]}]
        self.assertEqual(demo.command_response(self.client, 1), {"state": "failed"})
        self.assertEqual(self.client.list_futures_commands.call_args.kwargs["before_id"], 100)
        self.client.list_futures_commands.side_effect = None
        self.client.list_futures_commands.return_value = {"route": {"env": "prod"}}
        with self.assertRaises(ValueError):
            demo.command_response(self.client, 1)

    def test_inspect_only_reads_original_key(self):
        self.client.get_futures_order_command.return_value = publication()
        result, _ = self.run_cli(["inspect", "--request-id", "original-key"])
        self.assertEqual(result, 0)
        self.client.get_futures_order_command.assert_called_once_with(account_id=demo.ACCOUNT, idempotency_key="original-key")
        self.client.submit_futures_order.assert_not_called()
        self.client.cancel_futures_order.assert_not_called()


if __name__ == "__main__":
    unittest.main()
