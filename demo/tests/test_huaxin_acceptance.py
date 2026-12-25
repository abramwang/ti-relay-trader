"""Local safety regression only. Broker acceptance uses the actual demo."""

import unittest
from datetime import datetime, timedelta
from decimal import Decimal
from types import SimpleNamespace
from unittest.mock import Mock, patch

from demo import huaxin_acceptance as demo


class HuaxinAcceptanceTests(unittest.TestCase):
    def test_reject_production_before_refresh(self):
        client = Mock()
        client.get_account_status.return_value = SimpleNamespace(
            status="ok", account=SimpleNamespace(enabled=True, trading_enabled=True, environment="production"))
        with self.assertRaisesRegex(ValueError, "TEST route"):
            demo.run(client, "cancel", "example", Mock())
        client.refresh_account_baseline.assert_not_called()
        client.submit_order.assert_not_called()

    def test_preview_never_sends(self):
        client = Mock()
        with patch.object(demo, "preflight"), patch.object(demo, "quote", return_value=(1, "test")):
            demo.run(client, "fill", None, Mock())
        self.assertFalse(client.mock_calls)

    def test_price_bounds(self):
        now = datetime.now(demo.TZ)
        row = dict(security_id="159623.SZ", instrument_type="etf", market_level="level1",
                   trading_phase_code="T", trade_date=now.strftime("%Y%m%d"), timestamp=now.isoformat(),
                   bids=[dict(level=1, volume=1000, price=Decimal("0.817"))],
                   asks=[dict(level=1, volume=1000, price=Decimal("0.818"))],
                   limit_down=Decimal("0.74"), limit_up=Decimal("0.90"))
        self.assertEqual(demo.quote_price(row, "cancel", now), Decimal("0.805"))
        for change in (dict(timestamp=(now-timedelta(seconds=7)).isoformat()),
                       dict(security_id="510150.SH"), dict(limit_down=Decimal("0.806")),
                       dict(trading_phase_code="H")):
            with self.assertRaises(ValueError):
                demo.quote_price({**row, **change}, "cancel", now)

    def test_only_one_cancel_for_matching_working_order(self):
        client = Mock()
        working = dict(account_id=demo.ACCOUNT, gateway_order_id="mine", symbol="159623",
                       exchange="SZ", trade_side="B", order_qty=100, limit_price=0.805,
                       is_terminal=False, status="working", leaves_qty=100, cum_filled_qty=0,
                       order_stream_id="broker-ref", reject_code="")
        row = SimpleNamespace(**working)
        done = SimpleNamespace(**dict(working, status="cancelled", is_terminal=True, leaves_qty=0))
        client.list_orders.side_effect = [[row], [row], [done]]
        with patch.object(demo.time, "sleep"):
            order, _ = demo.await_order(client, "2026-12-25", "mine", "cancel", Decimal("0.805"), Mock())
        self.assertEqual(order.status, "cancelled")
        client.cancel_order.assert_called_once_with(
            "mine", cancel_id="mine-c", idempotency_key="mine-cx", expected_environment="test")
        client.reset_mock()
        client.list_orders.side_effect = [[row]]
        with self.assertRaisesRegex(ValueError, "identity"):
            demo.await_order(client, "2026-12-25", "different", "cancel", Decimal("0.805"), Mock())
        client.cancel_order.assert_not_called()
