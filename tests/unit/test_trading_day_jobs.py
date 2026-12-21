from __future__ import annotations

import json
import sys
import tempfile
import unittest
from datetime import datetime, timedelta
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import Mock, patch


REPO_ROOT = Path(__file__).resolve().parents[2]
sys.path.insert(0, str(REPO_ROOT / "src"))
sys.path.insert(0, str(REPO_ROOT / "sdk" / "python"))

from relay.jobs.common import (  # noqa: E402
    BUSINESS_TZ,
    JobOptions,
    TradingDayInfo,
    complete_account_flow,
    main_for,
    run_daily_performance,
    run_post_close_capture,
    run_post_close_settlement,
    run_pre_open_init,
    refreshed_ledger_status,
    refreshed_query_terminal_status,
    retryable_query_failure_steps,
    select_accounts,
    settlement_snapshot_client,
    order_activity_state,
)
from relay_sdk import RelayClient, RelayError  # noqa: E402
from relay_sdk.models import Asset, FillPage, OrderFeeRecord, OrderPage, PositionPage  # noqa: E402


class FakeReceipt:
    def __init__(self, account_id: str, action: str) -> None:
        self.message_id = f"msg-{account_id}-{action}"
        self.raw = {
            "account_id": account_id,
            "action": action,
            "message_id": self.message_id,
            "stream_id": f"{action}-1",
        }


class AccountSelectionTest(unittest.TestCase):
    def test_scope_check_never_enters_job_or_alert_delivery(self) -> None:
        live = dict(account_id="live", environment="production", asset_class="securities",
                    enabled=True, simulated=False, performance_enabled=True)
        rows = [live, dict(live, account_id="capture", performance_enabled=False),
                dict(live, account_id="paper", environment="test", performance_enabled=False)]
        for job, requested, selected, status, code in (
            ("post_close_capture", [], ["live", "capture"], "ok", 0),
            ("performance_canonical", [], ["live"], "ok", 0),
            ("performance_daily", ["--account-id", "capture"], [], "ok", 1),
            ("pre_open_init", ["--account-id", "paper"], [], "ok", 1),
            ("post_close_settlement", [], ["live", "capture"], "degraded", 1),
        ):
            with self.subTest(job=job), patch.object(sys, "argv", ["job", "--check-job-scope", *requested]), \
                    patch.dict("os.environ", {"RELAY_ACCOUNT_ID": ""}), patch("relay.jobs.common.RelayClient") as factory, \
                    patch("relay.jobs.common.dispatch_daily_job_alert") as alert, patch("relay.jobs.common.emit_report") as output:
                client = factory.return_value
                client.list_accounts.return_value = [SimpleNamespace(**row) for row in rows]
                client.get_job_status.return_value = {"status": status, "execution_enabled": False}
                runner = Mock()
                with self.assertRaises(SystemExit) as exit_ctx:
                    main_for(job, "test", runner)
                self.assertEqual(exit_ctx.exception.code, code)
                if selected:
                    client.get_job_status.assert_called_once_with(job, account_ids=selected)
                else:
                    client.get_job_status.assert_not_called()
                self.assertTrue(output.call_args.args[0]["check_job_scope"])
                runner.assert_not_called()
                alert.assert_not_called()
                client.record_job_run.assert_not_called()

    def test_explicit_requested_accounts_still_exclude_disabled_routes(self) -> None:
        accounts = [
            SimpleNamespace(account_id="acct-enabled", enabled=True),
            SimpleNamespace(account_id="acct-disabled", enabled=False),
        ]

        self.assertEqual(
            select_accounts(accounts, ("acct-enabled", "acct-disabled"), legacy_environment="production"),
            ["acct-enabled"],
        )


class FakeClient:
    def __init__(self) -> None:
        self.refresh_calls: list[tuple[str, str]] = []
        self.settlement_calls: list[dict[str, object]] = []
        self.status_value: dict[str, object] = {"status": "ok", "environment": "production", "timezone": "Asia/Shanghai"}
        self.status_values: list[dict[str, object]] = []
        self.status_calls = 0
        self.accounts = [
            SimpleNamespace(account_id="acct-1", enabled=True),
            SimpleNamespace(account_id="acct-disabled", enabled=False),
        ]
        self.asset_errors: set[str] = set()
        stale_at = datetime.now(BUSINESS_TZ) - timedelta(days=1)
        self.asset_updated_at: dict[str, datetime] = {}
        self.position_updated_at: dict[str, datetime] = {}
        self.default_asset_updated_at = stale_at
        self.default_position_updated_at = stale_at
        self.lagging_positions: set[str] = set()
        self.cost_status: dict[str, str] = {}
        self.nav_status: dict[str, str] = {}
        self.performance_flags: dict[str, list[str]] = {}
        self.economic_navs: dict[str, list[dict[str, object]]] = {}
        self.empty_accounts: set[str] = set()
        self.query_statuses: dict[str, dict[str, object]] = {}
        self.query_actions: dict[str, str] = {}
        self.raw_ledger_reads: list[tuple[str, str]] = []

    def status(self):
        self.status_calls += 1
        if self.status_values:
            return self.status_values.pop(0)
        return self.status_value

    def list_accounts(self):
        return self.accounts

    def refresh_orders(self, account_id: str):
        return self._refresh(account_id, "order.list.query")

    def refresh_fills(self, account_id: str):
        return self._refresh(account_id, "fill.list.query")

    def refresh_fees(self, account_id: str):
        return self._refresh(account_id, "fee.list.query")

    def refresh_asset(self, account_id: str):
        return self._refresh(account_id, "account.asset.query")

    def refresh_positions(self, account_id: str):
        return self._refresh(account_id, "account.positions.query")

    def get_command_status(self, origin_message_id: str, *, account_id: str):
        if not origin_message_id.startswith(f"msg-{account_id}-"):
            raise AssertionError("command lookup lost its account")
        status = self.query_statuses.get(origin_message_id)
        if status is not None:
            return dict(status)
        action = self.query_actions.get(origin_message_id, "")
        expected = {
            "order.list.query": "order_page",
            "fill.list.query": "fill_page",
            "fee.list.query": "fee_page",
            "account.asset.query": "asset_page",
            "account.positions.query": "position_page",
        }.get(action, "")
        return {
            "origin_message_id": origin_message_id,
            "action": action,
            "expected_result_type": expected,
            "state": "completed",
            "terminal": True,
            "success": True,
            "contradictory": False,
            "reply_count": 1,
            "terminal_count": 1,
            "replies": [{"status": "completed", "result_type": expected, "is_last": True}],
        }

    def get_asset(self, account_id: str):
        if account_id in self.asset_errors:
            raise RuntimeError("asset snapshot not found")
        if account_id in self.empty_accounts:
            return SimpleNamespace(
                account_id=account_id,
                net_asset=0.0,
                cash_available=0.0,
                cash_total=0.0,
                reverse_repo_receivable=0.0,
                market_value=0.0,
                updated_at=self.asset_updated_at.get(account_id, self.default_asset_updated_at),
            )
        return SimpleNamespace(
            account_id=account_id,
            net_asset=1000.0,
            cash_available=500.0,
            market_value=500.0,
            updated_at=self.asset_updated_at.get(account_id, self.default_asset_updated_at),
        )

    def get_positions(self, account_id: str):
        if account_id in self.empty_accounts:
            return []
        return [
            SimpleNamespace(
                account_id=account_id,
                symbol="600000",
                quantity=100,
                updated_at=self.position_updated_at.get(account_id, self.default_position_updated_at),
            )
        ]

    def get_asset_raw(self, account_id: str):
        self.raw_ledger_reads.append(("asset", account_id))
        return self.get_asset(account_id)

    def iter_position_pages(self, account_id: str, *, page_size: int, enrich: bool):
        if enrich:
            raise AssertionError("job must not request position quotes")
        self.raw_ledger_reads.append(("positions", account_id))
        rows = [dict(vars(item), exchange="SH") for item in self.get_positions(account_id)]
        yield PositionPage.from_envelope({"request_id": "positions-1", "data": {
            "positions": rows, "count": len(rows), "query": {"account_id": account_id, "limit": page_size},
        }})

    def iter_order_pages(self, *, page_size, enrich, **query):
        assert enrich is False
        yield self.list_orders_page(**query, limit=page_size)

    def iter_fill_pages(self, *, page_size, enrich, **query):
        assert enrich is False
        yield self.list_fills_page(**query, limit=page_size)

    def list_orders_page(self, **query):
        scope = dict(account_id=query["account_id"], trade_date=query["trade_date"])
        rows = [] if query["account_id"] in self.empty_accounts else [
            dict(scope, gateway_order_id="gw-working", is_terminal=False),
            dict(scope, gateway_order_id="gw-filled", is_terminal=True),
        ]
        return OrderPage.from_envelope({"request_id": "orders-1", "data": {
            "query": query, "count": len(rows), "orders": rows,
        }})

    def list_fills_page(self, **query):
        rows = [] if query["account_id"] in self.empty_accounts else [
            dict(account_id=query["account_id"], trade_date=query["trade_date"],
                 gateway_order_id="gw-filled", fill_id="fill-1")
        ]
        return FillPage.from_envelope({"request_id": "fills-1", "data": {
            "query": query, "count": len(rows), "fills": rows,
        }})

    def iter_order_fee_pages(self, account_id: str, *, page_size: int, trade_date: str):
        items = [] if account_id in self.empty_accounts else [OrderFeeRecord.from_dict({
            "account_id": account_id, "trade_date": trade_date, "fee_record_id": "fee-1",
            "fee_complete": True, "association_complete": True,
        })]
        yield SimpleNamespace(items=items, count=len(items), request_id="page-1", is_complete=True)

    def record_settlement_snapshot(self, **kwargs):
        self.settlement_calls.append(dict(kwargs))
        account_ids = list(kwargs.get("account_ids") or [])
        account_reports = []
        warnings = []
        for account_id in account_ids:
            errors = []
            if account_id in self.asset_errors:
                errors.append("asset: asset snapshot not found")
                warnings.append(f"{account_id}: asset: asset snapshot not found")
            account_reports.append({"account_id": account_id, "errors": errors})
        return {
            "run_id": kwargs.get("run_id"),
            "trade_date": kwargs.get("trade_date"),
            "status": "completed",
            "asset_snapshots": len([account_id for account_id in account_ids if account_id not in self.asset_errors]),
            "position_snapshots": 1,
            "account_error_count": len(self.asset_errors.intersection(account_ids)),
            "accounts": account_reports,
            "warnings": warnings,
        }

    def preview_cost_ledger(self, *, account_id: str, trade_date: str):
        return {
            "summary": dict(open_quantity=0, buy_quantity=0, sell_quantity=0, close_quantity=0,
                            t0_buy_quantity=0, t0_redemption_quantity=0),
            "account_id": account_id,
            "trade_date": trade_date,
            "status": self.cost_status.get(account_id, "calculated"),
            "persisted": False,
            "quality_flags": self.performance_flags.get(account_id, []),
        }

    def preview_economic_nav(self, *, account_id: str, trade_date: str):
        return {
            "nav": dict(account_id=account_id, trade_date=trade_date, open_economic_nav=0, close_economic_nav=0),
            "cash_flows": dict(external_flow_count=0, settlement_count=0, income_expense_count=0,
                               internal_flow_count=0, external_net_flow=0, settlement_adjustment=0,
                               income_expense=0, internal_transfer=0),
            "reverse_repo": dict(orders=0, receivable=0),
            "etf_settlement": dict(receipt_count=0),
            "account_id": account_id,
            "trade_date": trade_date,
            "status": self.nav_status.get(account_id, "provisional"),
            "formula_version": "performance_economic_nav.test",
            "persisted": False,
            "quality_flags": self.performance_flags.get(account_id, []),
        }

    def list_economic_nav(self, *, account_id: str, trade_date: str):
        return self.economic_navs.get(account_id, [])

    def _refresh(self, account_id: str, action: str) -> FakeReceipt:
        self.refresh_calls.append((account_id, action))
        if action == "account.asset.query":
            self.asset_updated_at[account_id] = datetime.now(BUSINESS_TZ)
        if action == "account.positions.query" and account_id not in self.lagging_positions:
            self.position_updated_at[account_id] = datetime.now(BUSINESS_TZ)
        receipt = FakeReceipt(account_id, action)
        self.query_actions[receipt.message_id] = action
        return receipt


class BatchGateClient(FakeClient):
    def __init__(self) -> None:
        super().__init__()
        self.accounts = [
            SimpleNamespace(account_id="acct-1", enabled=True),
            SimpleNamespace(account_id="acct-2", enabled=True),
            SimpleNamespace(account_id="acct-3", enabled=True),
        ]

    def _refresh(self, account_id: str, action: str) -> FakeReceipt:
        self.refresh_calls.append((account_id, action))
        receipt = FakeReceipt(account_id, action)
        self.query_actions[receipt.message_id] = action
        return receipt

    def _release_refreshes(self) -> None:
        position_queries = {
            account_id
            for account_id, action in self.refresh_calls
            if action == "account.positions.query"
        }
        if len(position_queries) != len(self.accounts):
            return
        refreshed_at = datetime.now(BUSINESS_TZ)
        for account in self.accounts:
            self.asset_updated_at[account.account_id] = refreshed_at
            self.position_updated_at[account.account_id] = refreshed_at

    def get_asset(self, account_id: str):
        self._release_refreshes()
        return super().get_asset(account_id)

    def get_positions(self, account_id: str):
        self._release_refreshes()
        return super().get_positions(account_id)


class TransientBrokerNotReadyClient(FakeClient):
    def __init__(self) -> None:
        super().__init__()
        self.action_attempts: dict[tuple[str, str], int] = {}

    def _refresh(self, account_id: str, action: str) -> FakeReceipt:
        key = (account_id, action)
        attempt = self.action_attempts.get(key, 0) + 1
        self.action_attempts[key] = attempt
        receipt = super()._refresh(account_id, action)
        receipt.message_id = f"{receipt.message_id}-{attempt}"
        receipt.raw["message_id"] = receipt.message_id
        self.query_actions[receipt.message_id] = action
        if action == "account.asset.query" and attempt == 1:
            self.query_statuses[receipt.message_id] = {
                "origin_message_id": receipt.message_id,
                "account_id": account_id,
                "action": action,
                "expected_result_type": "asset_page",
                "state": "failed",
                "terminal": True,
                "success": False,
                "contradictory": False,
                "reply_count": 1,
                "terminal_count": 1,
                "replies": [
                    {
                        "status": "failed",
                        "result_type": "error_result",
                        "code": "BROKER_NOT_READY",
                        "is_last": False,
                    }
                ],
            }
        return receipt


def trading_day(is_trading_day: bool = True) -> TradingDayInfo:
    return TradingDayInfo(
        requested_date="20260615",
        target_trade_date="20260615" if is_trading_day else "20260612",
        is_trading_day=is_trading_day,
        source="test",
        raw={},
    )


class TradingDayJobTest(unittest.TestCase):
    def test_position_summary_and_freshness_require_complete_current_pages(self):
        now = datetime.now(BUSINESS_TZ)
        earlier = now - timedelta(minutes=10)
        rows = [dict(account_id="acct-1", symbol=f"{i:06d}", exchange="SH", quantity=1,
                     updated_at=(earlier if i < 500 else now).isoformat()) for i in range(601)]

        def read(n, fault=""):
            client = FakeClient()
            client.asset_updated_at["acct-1"] = now
            sdk = RelayClient("http://localhost")
            calls = []

            def page(method, path, *, query):
                self.assertEqual((method, path), ("GET", "/v1/accounts/acct-1/positions"))
                self.assertIs(query["enrich"], False)
                self.assertEqual(query["limit"], 500)
                start = int(query["cursor"] or 0)
                calls.append(start)
                batch = rows[start:min(start + 500, n)]
                echoed = {"account_id": "acct-1", "limit": 500}
                if start:
                    echoed["cursor"] = str(start)
                data = {"positions": batch, "count": len(batch), "query": echoed}
                if start + 500 < n:
                    data["next_cursor"] = str(start + 500)
                if start and fault == "timeout":
                    raise TimeoutError("missing page")
                if start and fault == "duplicate":
                    batch[-1] = rows[0]
                if start and fault == "account":
                    batch[-1] = dict(batch[-1], account_id="other")
                if start and fault == "cursor":
                    echoed["cursor"] = "0"
                if fault == "skip":
                    data["next_cursor"] = "600"
                if fault == "missing":
                    del data["positions"]
                if fault == "history":
                    echoed["history"] = True
                return {"request_id": f"page-{start}", "data": data}

            sdk._request_envelope = page
            client.iter_position_pages = sdk.iter_position_pages
            report = {"account_id": "acct-1", "errors": []}
            complete_account_flow(client, report, trade_date="20260615", query_limit=2,
                                  check_non_terminal_orders=True)
            fresh = refreshed_ledger_status(client, "acct-1", ("asset", "positions"), now, raw_ledger_reads=True)
            return report, fresh, calls

        for n, offsets in [(0, [0]), (500, [0]), (601, [0, 500])]:
            report, fresh, calls = read(n)
            self.assertEqual(calls, offsets * 2)
            self.assertEqual(report["snapshot"]["positions_count"], n)
            self.assertEqual(report["snapshot"]["positions_scope"], "ledger_pages_complete")
            self.assertEqual(fresh["positions_count"], n)
            self.assertEqual(fresh["ok"], n != 500)
            self.assertEqual([p["request_id"] for p in report["queries"]["positions"]["pages"]],
                             [f"page-{i}" for i in offsets])
            self.assertNotIn("symbol", json.dumps(report))
        for fault in ("timeout", "duplicate", "account", "cursor", "skip", "missing", "history"):
            with self.subTest(fault=fault):
                report, fresh, _ = read(601, fault)
                self.assertFalse(report["queries"]["positions"]["ok"])
                self.assertEqual(report["snapshot"]["positions_scope"], "unavailable")
                self.assertIsNone(report["snapshot"]["positions_count"])
                self.assertIsNone(fresh["positions_count"])
                self.assertFalse(fresh["positions_fresh"])
                self.assertFalse(fresh["ok"])

    def test_daily_fee_counts_require_distinct_records_and_verified_end_of_pages(self):
        def read(rows, *, fault="", include=True):
            client = FakeClient()
            sdk = RelayClient("http://localhost")
            calls = []

            def page(method, path, *, query):
                self.assertEqual((method, path), ("GET", "/v1/accounts/acct-1/fees"))
                self.assertEqual(query["limit"], 500)
                start = int(query["cursor"] or 0)
                calls.append(start)
                batch = rows[start:start + 500]
                echoed = {k: v for k, v in query.items() if v is not None}
                data = {"fees": batch, "count": len(batch), "query": dict(echoed, account_id="acct-1"),
                        "next_cursor": str(start + 500) if len(batch) == 500 else ""}
                if start and fault == "timeout":
                    raise TimeoutError("missing page")
                if start and fault == "drift":
                    data["query"]["trade_date"] = "20260616"
                return {"request_id": f"page-{start}", "data": data}

            sdk._request_envelope = page
            client.iter_order_fee_pages = sdk.iter_order_fee_pages
            report = {"account_id": "acct-1", "errors": []}
            complete_account_flow(client, report, trade_date="20260615", query_limit=2,
                                  check_non_terminal_orders=True, include_fees=include)
            return report, calls

        rows = [dict(account_id="acct-1", trade_date="2026-06-15", fee_record_id=f"f{i}",
                     association_complete=i != 501, fee_complete=i != 1000) for i in range(1001)]
        for n, complete, offsets in [(0, 0, [0]), (500, 500, [0, 500]), (1001, 999, [0, 500, 1000])]:
            report, calls = read(rows[:n])
            snapshot = report["snapshot"]
            self.assertFalse(report["errors"])
            self.assertEqual(calls, offsets)
            self.assertEqual(snapshot["orders_scope"], "ledger_pages_complete")
            self.assertEqual(snapshot["fills_scope"], "ledger_pages_complete")
            self.assertEqual(snapshot["fees_scope"], "ledger_pages_complete")
            self.assertEqual((snapshot["fees_count"], snapshot["complete_fees_count"]), (n, complete))
            self.assertEqual([p["request_id"] for p in report["queries"]["fees"]["pages"]],
                             [f"page-{i}" for i in offsets])
            self.assertNotIn("fee_record_id", json.dumps(report))
        for fault, last in [("timeout", {}), ("drift", {}), ("duplicate", {"fee_record_id": "f0"}),
                            ("empty", {"fee_record_id": ""}), ("flag", {"association_complete": "true"})]:
            with self.subTest(fault=fault):
                report, _ = read(rows[:500] + [dict(rows[-1], **last)], fault=fault)
                self.assertTrue(report["errors"])
                self.assertFalse(report["queries"]["fees"]["ok"])
                self.assertEqual(report["snapshot"]["fees_scope"], "unavailable")
                self.assertIsNone(report["snapshot"]["fees_count"])
                self.assertIsNone(report["snapshot"]["complete_fees_count"])
        skipped, calls = read([], include=False)
        self.assertEqual(calls, [])
        self.assertEqual(skipped["snapshot"]["fees_scope"], "not_requested")
        self.assertIsNone(skipped["snapshot"]["fees_count"])

    def test_preview_timeout_is_local_to_read_only_calculations(self):
        opener = Mock()
        client = RelayClient("http://localhost", timeout=30, opener=opener)
        timeouts = []

        def respond(req, timeout):
            timeouts.append(timeout)
            if req.full_url.split("?")[0].endswith("/cost-ledger/preview"):
                raise TimeoutError("cost timed out")
            if req.full_url.split("?")[0].endswith("/economic-nav/preview"):
                data = {"account_id": "acct-1", "trade_date": "20260615", "status": "provisional"}
            else:
                data = {}
            return Mock(read=lambda: json.dumps({"data": data}).encode())

        opener.open.side_effect = respond
        batch = {"ok": True, "accounts": [{"account_id": "acct-1"}],
                 "selected_account_ids": ["acct-1"], "trading_day": trading_day().to_dict()}
        with patch("relay.jobs.common.run_daily_job", return_value=batch), patch(
            "relay.jobs.common.time.monotonic_ns", side_effect=[0, 32_000_000_000, 32_022_000_000],
        ):
            result = run_daily_performance(
                JobOptions(job_name="performance_daily", preview_timeout_seconds=60), client=client,
            )
        self.assertEqual(timeouts, [60, 60, 30])
        self.assertEqual(client.timeout, 30)
        self.assertEqual(result["accounts"][0]["performance"]["preview_timing"],
                         {"http_timeout_seconds": 60, "cost_ledger_ms": 32000, "economic_nav_ms": 22})
        self.assertEqual(result["performance_review_error_accounts"], ["acct-1"])
        self.assertEqual(result["publication_summary"]["business_blocked"], 0)

    def test_mixed_list_separates_refresh_snapshot_and_performance(self) -> None:
        client = FakeClient()
        live = dict(enabled=True, environment="production", asset_class="securities", trading_enabled=False)
        client.accounts = [
            SimpleNamespace(account_id="live", **live, performance_enabled=True),
            SimpleNamespace(account_id="capture", **live, performance_enabled=False),
            SimpleNamespace(account_id="disabled", **dict(live, enabled=False), performance_enabled=True),
            SimpleNamespace(account_id="paper", **dict(live, environment="test"), simulated=False),
            SimpleNamespace(account_id="simulated", **live, simulated=True),
            SimpleNamespace(account_id="derivative", **dict(live, asset_class="futures")),
        ]
        report = run_post_close_capture(
            JobOptions(job_name="post_close_capture", refresh_wait_seconds=0),
            client=client, trading_day=trading_day(),
        )
        self.assertTrue(report["ok"], report["errors"])
        self.assertEqual({row[0] for row in client.refresh_calls}, {"live", "capture"})
        self.assertEqual(client.settlement_calls[0]["account_ids"], ["live", "capture"])
        daily = run_daily_performance(JobOptions(job_name="performance_daily"), client=client, trading_day=trading_day())
        self.assertEqual(daily["selected_account_ids"], ["live"])
        self.assertEqual([a["account_id"] for a in daily["accounts"]], ["live"])

    def test_unverified_selection_stops_before_first_refresh(self) -> None:
        live = SimpleNamespace(account_id="live", enabled=True, environment="production", asset_class="securities")
        paper = SimpleNamespace(account_id="paper", enabled=True, environment="test", asset_class="securities")
        legacy = SimpleNamespace(account_id="old", enabled=True)
        for accounts, requested in (
            ([live, paper], ("live", "paper")), ([paper], ()), ([live, legacy], ()),
            ([live, live], ()), ([legacy], ()), ([live], ("unknown",)),
        ):
            with self.subTest(accounts=accounts, requested=requested):
                client = FakeClient()
                client.accounts = accounts
                if accounts == [legacy]:
                    client.status_value["environment"] = "test"
                report = run_pre_open_init(
                    JobOptions(job_name="pre_open_init", account_ids=requested, refresh_wait_seconds=0),
                    client=client, trading_day=trading_day(),
                )
                self.assertFalse(report["ok"])
                self.assertEqual(client.refresh_calls, [])
                self.assertEqual(client.settlement_calls, [])

    def test_pre_scope_sdk_uses_preserved_raw_account_identity(self) -> None:
        paper = SimpleNamespace(account_id="paper", enabled=True, raw={"environment": "test", "asset_class": "securities"})
        self.assertEqual(select_accounts([paper], (), legacy_environment="production"), [])
        live = SimpleNamespace(account_id="live", enabled=True, raw={"environment": "production", "asset_class": "securities"})
        self.assertEqual(select_accounts([live, paper], (), performance=True), [])
        self.assertEqual(select_accounts([live], (), performance=True), ["live"])
        live.raw["performance_enabled"] = False
        self.assertEqual(select_accounts([live], (), performance=True), [])
        for raw in ({"environment": None}, {"asset_class": ""}, {"performance_enabled": None}):
            with self.assertRaises(ValueError):
                select_accounts([SimpleNamespace(account_id="invalid", enabled=True, raw=raw)], (), legacy_environment="production")

    def test_post_close_activity_uses_server_decision_not_wall_clock(self) -> None:
        queued = dict(gateway_order_id="queued", is_terminal=False, status="working", gateway_status="working",
                      business_type="S", order_qty=100, leaves_qty=100, adapter_status_name="queued")
        self.assertEqual(order_activity_state(queued), "working")
        self.assertEqual(order_activity_state(dict(queued, day_end={"reason": "pending_review"})), "working")
        cancelled = dict(queued, status="cancelled", is_terminal=True, leaves_qty=0)
        self.assertEqual(order_activity_state(cancelled), "terminal")
        decision = dict(reason="day_end_expired", capture_run_id="batch",
                        order_query_message_id="orders", fill_query_message_id="fills")
        self.assertEqual(order_activity_state(dict(cancelled, day_end=decision)), "expired")
        for row in (dict(queued, day_end=decision), dict(cancelled, day_end={"reason": "day_end_expired"}),
                    dict(cancelled, day_end={"reason": "pending_review"}), dict(queued, is_terminal="false")):
            with self.assertRaises(ValueError):
                order_activity_state(row)

    def test_activity_pages_count_tail_and_reject_incomplete_or_repeated_rows(self):
        scope = dict(account_id="acct-1", trade_date="2026-06-15")
        working = dict(scope, is_terminal=False, status="working")
        expired = dict(scope, gateway_order_id="expired", is_terminal=True, status="cancelled",
                       day_end=dict(reason="day_end_expired", capture_run_id="batch",
                                    order_query_message_id="orders", fill_query_message_id="fills"))
        orders = [dict(working, gateway_order_id=f"o-{i}", is_terminal=True, status="filled") for i in range(500)]
        fills = [dict(scope, gateway_order_id=f"o-{i}", fill_id="same-fill-id") for i in range(500)]
        fallback = dict(scope, gateway_order_id="gw", fill_id="", order_stream_id="stream",
                        match_timestamp=123, qty=100, price=2.5)

        def read(order_rows, fill_rows, fault=""):
            client = FakeClient()
            sdk = RelayClient("http://localhost")
            calls = []

            def page(method, path, *, query):
                kind = path.split("/")[-1]
                self.assertEqual((method, path), ("GET", "/v1/history/" + kind))
                self.assertIs(query["enrich"], False)
                self.assertEqual(query["limit"], 500)
                start = int(query["cursor"] or 0)
                calls.append((kind, start))
                rows = (order_rows if kind == "orders" else fill_rows)[start:start + 500]
                echoed = {k: v for k, v in query.items() if v is not None and k != "enrich"}
                echoed["trade_date"] = scope["trade_date"]
                data = {"query": echoed, kind: rows, "count": len(rows)}
                if len(rows) == 500:
                    data["next_cursor"] = str(start + 500)
                    if kind == "orders" and fault == "missing_cursor":
                        del data["next_cursor"]
                if kind == "orders" and start:
                    if fault == "timeout":
                        raise TimeoutError("missing page")
                    if fault == "offset":
                        echoed["cursor"] = "90"
                    if fault == "drift":
                        echoed["account_id"] = "acct-2"
                    if fault == "bad_next":
                        data["next_cursor"] = "900"
                    if fault == "missing":
                        del data[kind]
                    if fault == "count":
                        data["count"] = True
                return {"data": data, "request_id": f"{kind}-{start}"}

            sdk._request_envelope = page
            client.iter_order_pages = sdk.iter_order_pages
            client.iter_fill_pages = sdk.iter_fill_pages
            report = {"account_id": "acct-1", "errors": []}
            complete_account_flow(client, report, trade_date="20260615", query_limit=1000,
                                  check_non_terminal_orders=True)
            return report, calls

        tail = [dict(working, gateway_order_id=f"pending-{i}") for i in range(23)]
        report, calls = read(orders + [expired] + tail, fills)
        self.assertFalse(report["errors"])
        self.assertEqual(calls, [("orders", 0), ("orders", 500), ("fills", 0), ("fills", 500)])
        s = report["snapshot"]
        self.assertEqual((s["orders_count"], s["fills_count"], s["non_terminal_orders"]), (524, 500, 23))
        self.assertEqual(s["day_end_expired_order_ids"], ["expired"])
        self.assertEqual(s["non_terminal_order_ids"], [f"pending-{i}" for i in range(20)])
        self.assertEqual(report["queries"]["fills"]["pages"][-1], {"count": 0, "request_id": "fills-500"})
        self.assertNotIn("same-fill-id", json.dumps(report))
        self.assertEqual(read([], fills + [fallback])[0]["snapshot"]["fills_count"], 501)
        truncated, _ = read(orders + [expired], [], "missing_cursor")
        self.assertEqual(truncated["queries"]["orders"]["pages"], [])
        self.assertEqual(truncated["snapshot"]["orders_scope"], "unavailable")
        self.assertIsNone(truncated["snapshot"]["orders_count"])
        self.assertEqual(truncated["snapshot"]["fills_count"], 0)

        for fault in ("timeout", "offset", "drift", "bad_next", "missing", "count", "duplicate", "account"):
            with self.subTest(fault=fault):
                extra = orders[0] if fault == "duplicate" else expired
                if fault == "account":
                    extra = dict(expired, account_id="other")
                report, _ = read(orders + [extra], fills, fault)
                self.assertTrue(report["errors"])
                self.assertEqual(report["snapshot"]["orders_scope"], "unavailable")
                self.assertEqual(report["snapshot"]["fills_count"], 500)
                for key in ("orders_count", "non_terminal_orders", "day_end_expired_orders"):
                    self.assertIsNone(report["snapshot"][key])
                self.assertEqual(report["queries"]["orders"]["pages"], [{"request_id": "orders-0", "count": 500}])
        for extra in (fills[0], dict(fallback, qty=True), dict(fallback, price=None),
                      dict(fallback, order_stream_id=""), dict(fallback, gateway_order_id="another")):
            with self.subTest(extra=extra):
                report, _ = read([], fills + [fallback, extra])
                self.assertEqual(report["snapshot"]["fills_scope"], "unavailable")
                self.assertIsNone(report["snapshot"]["fills_count"])
                self.assertEqual(report["snapshot"]["orders_count"], 0)

    def test_settlement_snapshot_uses_dedicated_longer_timeout(self) -> None:
        client = RelayClient(
            "http://relay.example.test",
            account_id="acct-1",
            timeout=10,
            api_key="test-key",
            trust_env=False,
        )

        snapshot_client = settlement_snapshot_client(
            client,
            JobOptions(job_name="post_close_settlement"),
        )

        self.assertIsNot(snapshot_client, client)
        self.assertEqual(snapshot_client.timeout, 60)
        self.assertEqual(snapshot_client.base_url, client.base_url)
        self.assertEqual(snapshot_client.account_id, client.account_id)
        self.assertEqual(snapshot_client.api_key, client.api_key)

    def test_daily_performance_isolates_account_quality_results(self) -> None:
        client = FakeClient()
        client.accounts = [
            SimpleNamespace(account_id="acct-ready", enabled=True),
            SimpleNamespace(account_id="acct-attention", enabled=True),
            SimpleNamespace(account_id="acct-blocked", enabled=True),
        ]
        client.performance_flags["acct-attention"] = ["net_performance_fee_incomplete"]
        client.cost_status["acct-blocked"] = "blocked"
        client.performance_flags["acct-blocked"] = ["position_quantity_not_reconciled"]
        client.economic_navs["acct-ready"] = [
            {
                "account_id": "acct-ready",
                "is_current": True,
                "performance_nav_pk": 1,
                "version": 1,
                "trade_date": "2026-06-15",
                "status": "provisional",
                "formula_version": "performance_economic_nav.test",
            }
        ]

        report = run_daily_performance(
            JobOptions(job_name="performance_daily"),
            client=client,
            trading_day=trading_day(),
        )

        self.assertTrue(report["ok"])
        self.assertEqual(
            report["performance_summary"],
            {
                "accounts": 3,
                "ready": 1,
                "attention": 1,
                "blocked": 1,
                "not_applicable": 0,
                "published": 1,
                "preview_only": 1,
            },
        )
        self.assertEqual(report["performance_ready_accounts"], ["acct-ready"])
        self.assertEqual(report["performance_attention_accounts"], ["acct-attention"])
        self.assertEqual(report["performance_blocked_accounts"], ["acct-blocked"])
        self.assertEqual(report["performance_published_accounts"], ["acct-ready"])
        self.assertEqual(report["performance_preview_only_accounts"], ["acct-attention"])
        self.assertEqual(report["accounts"][0]["performance"]["status"], "ready")
        self.assertEqual(report["accounts"][1]["performance"]["status"], "attention")
        self.assertFalse(report["accounts"][1]["performance"]["fee_complete"])
        self.assertEqual(report["accounts"][2]["performance"]["status"], "blocked")

    def test_daily_publication_is_independent_of_preview_and_read_failure(self) -> None:
        class Client(FakeClient):
            def preview_economic_nav(self, *, account_id, trade_date):
                if account_id == "written":
                    raise TimeoutError("preview timed out")
                return super().preview_economic_nav(account_id=account_id, trade_date=trade_date)

            def list_economic_nav(self, *, account_id, trade_date):
                if account_id == "unknown":
                    raise TimeoutError("read timed out")
                return super().list_economic_nav(account_id=account_id, trade_date=trade_date)

        client = Client()
        accounts = ["written", "blocked", "unknown"]
        client.accounts = [SimpleNamespace(account_id=a, enabled=True) for a in accounts]
        client.cost_status["blocked"] = "blocked"
        day = "2026-06-15"
        row = {
            "account_id": "written", "trade_date": day, "status": "provisional", "version": 2,
            "is_current": True, "performance_nav_pk": 10, "formula_version": "performance_economic_nav.test",
        }
        client.economic_navs["written"] = [row]
        items = [{
            "account_id": a, "trade_date": day,
            "cost_ledger": {"status": "calculated" if a != "blocked" else "blocked", "persisted": a != "blocked"},
            "economic_nav": {"status": "blocked", "persisted": False},
        } for a in accounts]
        items[0]["economic_nav"] = {"persisted": True, "status": "provisional", "publication": "reused", "nav": row}
        with tempfile.TemporaryDirectory() as temp:
            path = Path(temp) / "publish.json"
            path.write_text(json.dumps({"persist": True, "date_from": day, "date_to": day, "items": items}))
            options = JobOptions(job_name="performance_daily", publication_report=str(path), publisher_sha256="a" * 64)
            report = run_daily_performance(options, client=client, trading_day=trading_day())
            self.assertEqual(report["relayctl_sha256"], "a" * 64)
        self.assertTrue(report["ok"])
        self.assertEqual(report["performance_published_accounts"], ["written"])
        self.assertEqual(report["performance_review_error_accounts"], ["written"])
        self.assertEqual(report["performance_blocked_accounts"], ["written", "blocked"])
        self.assertEqual(report["performance_publication_issue_accounts"], ["unknown"])
        self.assertEqual(report["performance_preview_only_accounts"], [])
        self.assertEqual(report["publication_summary"]["reused"], 1)
        self.assertEqual(report["publication_summary"]["business_blocked"], 1)
        self.assertEqual(report["publication_summary"]["missing"], 1)
        self.assertEqual(report["publication_summary"]["unknown"], 1)
        self.assertIsNone(report["accounts"][0]["performance"]["fee_complete"])
        failed = run_daily_performance(
            JobOptions(job_name="performance_daily", publication_failed=True), client=client, trading_day=trading_day(),
        )
        self.assertFalse(failed["ok"])
        self.assertEqual(failed["performance_published_accounts"], ["written"])
        self.assertEqual(failed["publication_summary"]["write_unknown"], 3)
        blocked = run_daily_performance(
            JobOptions(job_name="performance_daily", publication_blocked=True), client=client, trading_day=trading_day(),
        )
        self.assertFalse(blocked["ok"])
        self.assertTrue(blocked["publisher_not_started"])
        self.assertEqual(blocked["performance_published_accounts"], ["written"])
        self.assertEqual(blocked["publication_summary"]["write_unknown"], 0)
        self.assertEqual(blocked["publication_summary"]["not_started"], 3)
        self.assertEqual({row["write_status"] for row in blocked["performance_publications"]}, {"not_started"})

    def empty_performance_client(self):
        client = FakeClient()
        client.accounts = [SimpleNamespace(account_id="acct-empty", enabled=True)]
        client.empty_accounts.add("acct-empty")
        client.nav_status["acct-empty"] = "blocked"
        client.performance_flags["acct-empty"] = [
            "empty_clean_start_continuation",
            "missing_positive_economic_nav",
        ]
        return client

    def test_daily_performance_does_not_assume_missing_evidence_is_zero(self):
        for field, value in (
            ("summary", {}), ("summary", {"open_quantity": False}), ("summary", {"t0_buy_quantity": 1}),
            ("cash_flows", None), ("cash_flows", {"internal_flow_count": "0"}),
            ("cash_flows", {"external_flow_count": 2}), ("reverse_repo", {"orders": 1}),
            ("etf_settlement", {"receipt_count": 1}), ("nav", {"open_economic_nav": 100}),
            ("nav", {"account_id": "other"}), ("nav", {"trade_date": "20200101"}),
            ("asset", "wrong"), ("asset", "missing"), ("asset", "error"), ("fees", "unknown"),
            ("orders", "cursor"), ("fills", "wrong_day"), ("orders", "missing"),
            ("fills", "mismatch"), ("positions", "timeout"),
        ):
            with self.subTest(field=field, value=value):
                client = self.empty_performance_client()
                args = dict(account_id="acct-empty", trade_date="20260615")
                if field == "asset":
                    if value == "error":
                        client.asset_errors.add("acct-empty")
                    else:
                        raw = vars(client.get_asset("acct-empty")).copy()
                        if value == "wrong":
                            raw["account_id"] = "wrong"
                        else:
                            del raw["cash_total"]
                        client.get_asset = Mock(return_value=Asset.from_dict(raw))
                elif field == "fees":
                    client.performance_flags["acct-empty"].append("net_performance_fee_incomplete")
                elif field == "positions":
                    client.iter_position_pages = Mock(side_effect=TimeoutError("timeout"))
                elif field in ("orders", "fills"):
                    def malformed(**query):
                        data = {"query": query, field: [], "count": 0}
                        if value == "wrong_day":
                            query["trade_date"] = "20200101"
                        elif value == "missing":
                            del data[field]
                        elif value == "cursor":
                            data["next_cursor"] = "1"
                        else:
                            data["count"] = 1
                        model = OrderPage if field == "orders" else FillPage
                        return model.from_envelope({"data": data, "request_id": "bad"})
                    setattr(client, f"list_{field}_page", malformed)
                else:
                    method = "preview_cost_ledger" if field == "summary" else "preview_economic_nav"
                    raw = getattr(client, method)(**args)
                    if value:
                        raw[field].update(value)
                    else:
                        raw[field] = value
                    setattr(client, method, Mock(return_value=raw))
                report = run_daily_performance(JobOptions(job_name="performance_daily"),
                                               client=client, trading_day=trading_day())
                self.assertEqual(report["performance_blocked_accounts"], ["acct-empty"])
                self.assertEqual(report["performance_not_applicable_accounts"], [])
                self.assertEqual(report["accounts"][0]["performance"]["reason"], "empty_account_unproven")
                self.assertEqual(client.refresh_calls, [])

    def test_daily_performance_marks_empty_clean_start_not_applicable(self) -> None:
        client = self.empty_performance_client()

        report = run_daily_performance(
            JobOptions(job_name="performance_daily"),
            client=client,
            trading_day=trading_day(),
        )

        self.assertEqual(
            report["performance_summary"],
            {
                "accounts": 1,
                "ready": 0,
                "attention": 0,
                "blocked": 0,
                "not_applicable": 1,
                "published": 0,
                "preview_only": 0,
            },
        )
        self.assertEqual(report["performance_not_applicable_accounts"], ["acct-empty"])
        self.assertEqual(report["performance_blocked_accounts"], [])
        self.assertEqual(report["accounts"][0]["performance"]["status"], "not_applicable")
        self.assertEqual(
            report["accounts"][0]["performance"]["reason"],
            "empty_account_without_performance_baseline",
        )
        self.assertNotIn(
            "daily performance has account-level attention or blocked results",
            report.get("warnings", []),
        )

    def test_daily_performance_does_not_skip_empty_marker_with_trading_activity(self) -> None:
        client = FakeClient()
        client.accounts = [SimpleNamespace(account_id="acct-active", enabled=True)]
        client.nav_status["acct-active"] = "blocked"
        client.performance_flags["acct-active"] = [
            "empty_clean_start_continuation",
            "missing_positive_economic_nav",
        ]

        report = run_daily_performance(
            JobOptions(job_name="performance_daily"),
            client=client,
            trading_day=trading_day(),
        )

        self.assertEqual(report["performance_blocked_accounts"], ["acct-active"])
        self.assertEqual(report["performance_not_applicable_accounts"], [])
        self.assertEqual(report["accounts"][0]["performance"]["status"], "blocked")

    def test_stream_runtime_attention_does_not_block_daily_job(self) -> None:
        client = FakeClient()
        client.status_value = {
            "environment": "production",
            "status": "degraded",
            "dependencies": {
                "database": {"status": "ok"},
                "redis": {"status": "ok"},
                "order_service": {"status": "ok"},
                "market": {"status": "ok"},
                "event_stream": {"status": "ok"},
                "stream_runtime": {"status": "attention"},
            },
        }

        report = run_pre_open_init(
            JobOptions(job_name="pre_open_init", refresh_wait_seconds=0),
            client=client,
            trading_day=trading_day(),
        )

        self.assertTrue(report["ok"])
        self.assertEqual(len(client.refresh_calls), 4)
        self.assertIn("all daily-job dependencies are healthy", report["warnings"][0])

    def test_degraded_required_dependency_blocks_daily_job_with_trade_date(self) -> None:
        client = FakeClient()
        client.status_value = {
            "status": "degraded",
            "dependencies": {
                "database": {"status": "error"},
                "redis": {"status": "ok"},
                "order_service": {"status": "ok"},
                "market": {"status": "ok"},
                "event_stream": {"status": "ok"},
            },
        }

        report = run_pre_open_init(
            JobOptions(job_name="pre_open_init", refresh_wait_seconds=0),
            client=client,
            trading_day=trading_day(),
        )

        self.assertFalse(report["ok"])
        self.assertEqual(report["trading_day"]["target_trade_date"], "20260615")
        self.assertIn("database", report["errors"][0])
        self.assertEqual(client.refresh_calls, [])

    def test_pre_open_waits_for_transient_required_dependency(self) -> None:
        client = FakeClient()
        client.status_values = [
            {
                "status": "degraded",
                "dependencies": {
                    "database": {"status": "ok"},
                    "redis": {"status": "timeout"},
                    "order_service": {"status": "ok"},
                    "market": {"status": "ok"},
                    "event_stream": {"status": "ok"},
                },
            },
            {"status": "ok", "environment": "production", "timezone": "Asia/Shanghai"},
        ]

        report = run_pre_open_init(
            JobOptions(
                job_name="pre_open_init",
                refresh_wait_seconds=0,
                dependency_ready_timeout_seconds=0.05,
                dependency_retry_seconds=0.01,
            ),
            client=client,
            trading_day=trading_day(),
        )

        self.assertTrue(report["ok"])
        self.assertEqual(client.status_calls, 2)
        self.assertTrue(report["dependency_wait"]["recovered"])
        self.assertEqual(report["dependency_wait"]["attempts"], 2)
        self.assertIn("recovered after 2 checks", report["warnings"][-1])

    def test_pre_open_retries_broker_not_ready_query_within_refresh_window(self) -> None:
        client = TransientBrokerNotReadyClient()

        report = run_pre_open_init(
            JobOptions(
                job_name="pre_open_init",
                refresh_wait_seconds=0,
                refresh_timeout_seconds=0.2,
                refresh_poll_seconds=0.005,
                transient_query_retry_seconds=0.01,
            ),
            client=client,
            trading_day=trading_day(),
        )

        self.assertTrue(report["ok"])
        self.assertEqual(client.action_attempts[("acct-1", "account.asset.query")], 2)
        self.assertEqual(report["accounts"][0]["refresh_freshness"]["query_retry_attempts"], 1)

    def test_pre_open_refreshes_enabled_accounts(self) -> None:
        client = FakeClient()
        report = run_pre_open_init(
            JobOptions(job_name="pre_open_init", refresh_wait_seconds=0),
            client=client,
            trading_day=trading_day(),
        )

        self.assertTrue(report["ok"])
        self.assertFalse(report["skipped"])
        self.assertEqual(
            client.refresh_calls,
            [
                ("acct-1", "order.list.query"),
                ("acct-1", "fill.list.query"),
                ("acct-1", "account.asset.query"),
                ("acct-1", "account.positions.query"),
            ],
        )
        self.assertEqual(report["accounts"][0]["snapshot"]["positions_count"], 1)
        self.assertEqual(report["accounts"][0]["snapshot"]["non_terminal_orders"], 1)
        self.assertEqual(len(client.settlement_calls), 1)
        self.assertEqual(client.settlement_calls[0]["snapshot_type"], "open")
        self.assertEqual(client.settlement_calls[0]["source"], "pre_open_init")
        self.assertEqual(client.settlement_calls[0]["trade_date"], "20260615")
        self.assertIsNone(client.settlement_calls[0]["captured_at"])
        self.assertEqual(report["open_snapshot"]["result"]["status"], "completed")

    def test_pre_open_can_recover_snapshot_at_original_capture_time(self) -> None:
        client = FakeClient()
        captured_at = "2026-06-15T09:01:04.75751+08:00"

        report = run_pre_open_init(
            JobOptions(
                job_name="pre_open_init",
                refresh_wait_seconds=0,
                skip_refresh=True,
                snapshot_captured_at=captured_at,
                snapshot_only=True,
            ),
            client=client,
            trading_day=trading_day(),
        )

        self.assertTrue(report["ok"])
        self.assertEqual(client.refresh_calls, [])
        self.assertEqual(client.settlement_calls[0]["captured_at"], captured_at)
        self.assertTrue(client.settlement_calls[0]["snapshot_only"])

    def test_daily_job_dispatches_all_accounts_before_shared_refresh_wait(self) -> None:
        client = BatchGateClient()
        report = run_pre_open_init(
            JobOptions(
                job_name="pre_open_init",
                refresh_wait_seconds=0,
                refresh_timeout_seconds=0.05,
                refresh_poll_seconds=0.01,
            ),
            client=client,
            trading_day=trading_day(),
        )

        self.assertTrue(report["ok"])
        self.assertEqual(report.get("snapshot_blocked_accounts"), None)
        self.assertEqual(
            [account_id for account_id, action in client.refresh_calls if action == "account.positions.query"],
            ["acct-1", "acct-2", "acct-3"],
        )
        self.assertEqual(client.settlement_calls[0]["account_ids"], ["acct-1", "acct-2", "acct-3"])

    def test_non_trading_day_skips_without_error(self) -> None:
        client = FakeClient()
        report = run_pre_open_init(
            JobOptions(job_name="pre_open_init", refresh_wait_seconds=0),
            client=client,
            trading_day=trading_day(is_trading_day=False),
        )

        self.assertTrue(report["ok"])
        self.assertTrue(report["skipped"])
        self.assertEqual(client.refresh_calls, [])

    def test_account_query_errors_are_reported_without_failing_job(self) -> None:
        client = FakeClient()
        client.accounts = [
            SimpleNamespace(account_id="acct-1", enabled=True),
            SimpleNamespace(account_id="acct-new", enabled=True),
        ]
        client.asset_errors = {"acct-new"}
        report = run_pre_open_init(
            JobOptions(
                job_name="pre_open_init",
                refresh_wait_seconds=0,
                refresh_timeout_seconds=0.01,
                refresh_poll_seconds=0.01,
            ),
            client=client,
            trading_day=trading_day(),
        )

        self.assertTrue(report["ok"])
        self.assertEqual(report.get("errors"), [])
        self.assertEqual(report["account_error_count"], 1)
        self.assertEqual(report["account_errors"][0]["account_id"], "acct-new")
        self.assertTrue(any("get_asset" in error for error in report["accounts"][1]["errors"]))
        self.assertEqual(report["snapshot_blocked_accounts"], ["acct-new"])
        self.assertEqual(report["open_snapshot"]["result"]["status"], "completed")
        self.assertEqual(report["open_snapshot"]["result"]["account_error_count"], 0)
        self.assertEqual(client.settlement_calls[0]["account_ids"], ["acct-1"])

    def test_post_close_capture_can_run_for_selected_account_on_non_trading_day(self) -> None:
        client = FakeClient()
        report = run_post_close_capture(
            JobOptions(
                job_name="post_close_capture",
                account_ids=("acct-1",),
                allow_non_trading_day=True,
                refresh_wait_seconds=0,
            ),
            client=client,
            trading_day=trading_day(is_trading_day=False),
        )

        self.assertTrue(report["ok"])
        self.assertFalse(report["skipped"])
        self.assertEqual(len(report["accounts"]), 1)
        self.assertEqual(report["accounts"][0]["snapshot"]["non_terminal_order_ids"], ["gw-working"])
        self.assertEqual(report["accounts"][0]["snapshot"]["fees_count"], 1)
        self.assertEqual(report["accounts"][0]["snapshot"]["complete_fees_count"], 1)
        self.assertIn(("acct-1", "fee.list.query"), client.refresh_calls)
        self.assertEqual(len(client.settlement_calls), 1)
        self.assertEqual(client.settlement_calls[0]["trade_date"], "20260612")
        self.assertEqual(client.settlement_calls[0]["account_ids"], ["acct-1"])
        self.assertEqual(client.settlement_calls[0]["snapshot_type"], "broker_close")
        self.assertIsNone(client.settlement_calls[0]["input_snapshot_type"])
        self.assertEqual(report["broker_close_snapshot"]["result"]["status"], "completed")
        self.assertEqual(
            client.refresh_calls,
            [
                ("acct-1", "account.asset.query"),
                ("acct-1", "account.positions.query"),
                ("acct-1", "order.list.query"),
                ("acct-1", "fill.list.query"),
                ("acct-1", "fee.list.query"),
            ],
        )
        self.assertGreaterEqual(client.raw_ledger_reads.count(("asset", "acct-1")), 2)
        self.assertGreaterEqual(client.raw_ledger_reads.count(("positions", "acct-1")), 2)

    def test_post_close_capture_blocks_stale_positions_snapshot(self) -> None:
        client = FakeClient()
        client.lagging_positions = {"acct-1"}
        report = run_post_close_capture(
            JobOptions(
                job_name="post_close_capture",
                account_ids=("acct-1",),
                refresh_wait_seconds=0,
                refresh_timeout_seconds=0.01,
                refresh_poll_seconds=0.01,
            ),
            client=client,
            trading_day=trading_day(),
        )

        self.assertFalse(report["ok"])
        self.assertEqual(report["snapshot_blocked_accounts"], ["acct-1"])
        self.assertEqual(report["snapshot_account_ids"], [])
        self.assertIn("no account has confirmed refreshed asset/positions", report["broker_close_snapshot"]["error"])
        self.assertEqual(client.settlement_calls, [])

    def test_post_close_capture_blocks_fresh_asset_with_failed_query_terminal(self) -> None:
        client = FakeClient()
        message_id = "msg-acct-1-account.asset.query"
        client.query_statuses[message_id] = {
            "origin_message_id": message_id,
            "account_id": "acct-1",
            "action": "account.asset.query",
            "expected_result_type": "asset_page",
            "state": "failed",
            "terminal": True,
            "success": False,
            "contradictory": False,
            "reply_count": 2,
            "terminal_count": 1,
            "replies": [
                {"status": "partial", "result_type": "asset_page", "is_last": False},
                {"status": "failed", "result_type": "error_result", "code": "QUERY_EMPTY_RESULT"},
            ],
        }

        report = run_post_close_capture(
            JobOptions(
                job_name="post_close_capture",
                account_ids=("acct-1",),
                refresh_wait_seconds=0,
                refresh_timeout_seconds=0.05,
                refresh_poll_seconds=0.01,
            ),
            client=client,
            trading_day=trading_day(),
        )

        account = report["accounts"][0]
        self.assertTrue(account["refresh_freshness"]["asset_fresh"])
        self.assertTrue(account["refresh_freshness"]["query_terminal_failure"])
        self.assertTrue(account["snapshot_blocked"])
        self.assertIn("QUERY_EMPTY_RESULT", account["errors"][0])
        self.assertFalse(report["ok"])
        self.assertEqual(client.settlement_calls, [])

    def test_post_close_capture_ignores_market_degradation(self) -> None:
        client = FakeClient()
        client.status_value = {
            "environment": "production",
            "status": "degraded",
            "timezone": "Asia/Shanghai",
            "dependencies": {
                "database": {"status": "ok"},
                "redis": {"status": "ok"},
                "order_service": {"status": "ok"},
                "market": {"status": "degraded"},
                "event_stream": {"status": "ok"},
            },
        }

        report = run_post_close_capture(
            JobOptions(job_name="post_close_capture", refresh_wait_seconds=0),
            client=client,
            trading_day=trading_day(),
        )

        self.assertTrue(report["ok"])
        self.assertEqual(client.settlement_calls[0]["snapshot_type"], "broker_close")
        self.assertIn("relay status is degraded", report["warnings"][0])

    def test_post_close_settlement_promotes_broker_close_without_oc_refresh(self) -> None:
        client = FakeClient()

        report = run_post_close_settlement(
            JobOptions(job_name="post_close_settlement"),
            client=client,
            trading_day=trading_day(),
        )

        self.assertTrue(report["ok"])
        self.assertEqual(client.refresh_calls, [])
        self.assertEqual(client.settlement_calls[0]["snapshot_type"], "close")
        self.assertEqual(client.settlement_calls[0]["input_snapshot_type"], "broker_close")

    def test_terminal_lookup_requires_matching_account_and_does_not_retry_scope_failure(self) -> None:
        client = Mock()
        result = {"account_id": "other", "message_id": "msg", "action": "account.asset.query"}
        report = {"account_id": "acct-1", "refresh": [{"step": "asset", "result": result}]}
        for invalid in (report, {"refresh": report["refresh"]}):
            status = refreshed_query_terminal_status(client, invalid)
            self.assertTrue(status["terminal_failure"])
            self.assertEqual(retryable_query_failure_steps(status), [])
        client.get_command_status.assert_not_called()

        result["account_id"] = "acct-1"
        client.get_command_status.side_effect = RelayError("unverified", code="ACCOUNT_SCOPE_MISMATCH")
        status = refreshed_query_terminal_status(client, report)
        client.get_command_status.assert_called_once_with("msg", account_id="acct-1")
        self.assertTrue(status["terminal_failure"])
        self.assertEqual(retryable_query_failure_steps(status), [])
        client.get_command_status.side_effect = TimeoutError()
        status = refreshed_query_terminal_status(client, report)
        self.assertFalse(status["terminal_failure"])
        self.assertEqual(status["commands"]["asset"]["state"], "pending")

    def test_query_terminal_without_archived_reply_remains_pending(self) -> None:
        client = FakeClient()
        message_id = "msg-acct-1-account.asset.query"
        client.query_statuses[message_id] = {
            "origin_message_id": message_id,
            "state": "pending",
            "terminal": False,
            "success": False,
            "reply_count": 0,
            "terminal_count": 0,
            "replies": [],
        }
        report = {
            "account_id": "acct-1",
            "refresh": [{
                "step": "asset",
                "ok": True,
                "result": {
                    "message_id": message_id,
                    "action": "account.asset.query",
                },
            }],
        }

        status = refreshed_query_terminal_status(client, report)

        self.assertFalse(status["ok"])
        self.assertFalse(status["terminal_failure"])
        self.assertEqual(status["commands"]["asset"]["state"], "pending")

    def test_query_terminal_report_keeps_counts_and_compacts_reply_evidence(self) -> None:
        client = FakeClient()
        message_id = "msg-acct-1-order.list.query"
        replies = [
            {
                "message_id": f"reply-{index}",
                "status": "partial",
                "result_type": "order_page",
                "is_last": False,
            }
            for index in range(100)
        ]
        replies.append(
            {
                "message_id": "reply-final",
                "status": "failed",
                "result_type": "error_result",
                "is_last": True,
                "code": "QUERY_FAILED",
                "message": "broker query failed",
            }
        )
        client.query_statuses[message_id] = {
            "origin_message_id": message_id,
            "action": "order.list.query",
            "state": "failed",
            "terminal": True,
            "success": False,
            "contradictory": True,
            "reply_count": len(replies),
            "terminal_count": 1,
            "replies": replies,
        }
        report = {
            "account_id": "acct-1",
            "refresh": [{
                "step": "orders",
                "ok": True,
                "result": {
                    "message_id": message_id,
                    "action": "order.list.query",
                },
            }],
        }

        status = refreshed_query_terminal_status(client, report)

        command = status["commands"]["orders"]
        self.assertTrue(status["terminal_failure"])
        self.assertEqual(command["reply_count"], 101)
        self.assertTrue(command["replies_truncated"])
        self.assertEqual(command["replies_in_report"], 2)
        self.assertEqual(command["replies"][0]["message_id"], "reply-0")
        self.assertEqual(command["replies"][-1]["code"], "QUERY_FAILED")


if __name__ == "__main__":
    unittest.main()
