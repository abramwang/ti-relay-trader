from __future__ import annotations

import unittest
from typing import Any, Mapping
from unittest.mock import patch

from relay_sdk import (
    Asset,
    Fill,
    Order,
    OrderFeePage,
    OrderFeeRecord,
    Position,
    RelayClient,
    RelayConnectionError,
    RelayError,
    RelayEvent,
    RelayPaginationError,
    RelayTimeoutError,
    StreamReconciliation,
)


def order_row(index: int) -> dict[str, Any]:
    return {
        "account_id": "acct-1",
        "gateway_order_id": f"gw-{index:04d}",
        "trade_date": "20260902",
        "symbol": "600000",
        "exchange": "SH",
        "status": "filled",
        "is_terminal": True,
    }


def fill_row(index: int) -> dict[str, Any]:
    return {
        "account_id": "acct-1",
        "gateway_order_id": f"gw-{index:04d}",
        "fill_id": f"fill-{index:04d}",
        "trade_date": "20260902",
        "symbol": "600000",
        "exchange": "SH",
        "qty": 100,
    }


def position_row(index: int) -> dict[str, Any]:
    return {
        "account_id": "acct-1",
        "trade_date": "20260902",
        "snapshot_type": "close",
        "symbol": f"{index:06d}",
        "exchange": "SH",
        "quantity": 100,
    }


class ScriptedClient(RelayClient):
    def __init__(self, responder):
        super().__init__("http://relay.invalid", account_id="acct-1")
        self.responder = responder
        self.calls: list[tuple[str, str, Mapping[str, Any]]] = []

    def _request_envelope(self, method, path, *, query=None, json_body=None, headers=None):
        normalized_query = dict(query or {})
        self.calls.append((method, path, normalized_query))
        return self.responder(method, path, normalized_query)


def paged_responder(item_key: str, rows: list[dict[str, Any]], *, max_page_size: int = 500):
    def respond(_method: str, _path: str, query: Mapping[str, Any]) -> Mapping[str, Any]:
        requested_limit = int(query.get("limit") or 100)
        limit = min(requested_limit, max_page_size)
        cursor = str(query.get("cursor") or "")
        offset = int(cursor or 0)
        items = rows[offset : offset + limit]
        if len(items) > limit:
            items = items[:limit]
        next_cursor = ""
        if offset + len(items) < len(rows) or (limit == max_page_size and len(items) == limit):
            next_cursor = str(offset + limit)
        normalized_query = {key: value for key, value in query.items() if value not in (None, "")}
        normalized_query["limit"] = limit
        normalized_query["cursor"] = cursor
        return {
            "ok": True,
            "data": {
                item_key: items,
                "count": len(items),
                "next_cursor": next_cursor,
                "query": normalized_query,
            },
            "request_id": f"req-{offset}",
            "time": "2026-09-02T10:00:00+08:00",
        }

    return respond


class RelayPaginationTests(unittest.TestCase):
    def test_ledger_only_activity_option_survives_pagination(self):
        for kind, factory in (("order", order_row), ("fill", fill_row)):
            client = ScriptedClient(paged_responder(kind + "s", [factory(1), factory(2)]))
            for method in (f"iter_{kind}_pages", f"iter_{kind}s"):
                client.calls.clear()
                rows = list(getattr(client, method)(history=True, enrich=False, page_size=1))
                self.assertEqual(len(rows), 2)
                self.assertEqual([(m, path, q["enrich"]) for m, path, q in client.calls],
                                 [("GET", f"/v1/history/{kind}s", False)] * 2)
            getattr(client, f"list_{kind}s")(enrich=False)
            self.assertIs(client.calls[-1][2]["enrich"], False)
            getattr(client, f"list_{kind}s")()
            self.assertIsNone(client.calls[-1][2].get("enrich"))

    def test_fee_pages_include_tail_and_audit_even_if_limit_is_capped(self):
        for total, counts in ((0, [0]), (500, [500, 0]), (1293, [500, 500, 293]), (1375, [500, 500, 375])):
            with self.subTest(total=total):
                rows = [dict(account_id="acct-1", trade_date="20260902", fee_record_id=f"fee-{i}")
                        for i in range(total)]
                def respond(method, path, query):
                    self.assertEqual((method, path), ("GET", "/v1/accounts/acct-1/fees"))
                    page = paged_responder("fees", rows)(method, path, query)
                    page["data"]["query"]["account_id"] = "acct-1"
                    if not page["data"]["next_cursor"]:
                        del page["data"]["next_cursor"]
                    return page
                client = ScriptedClient(respond)
                pages = list(client.iter_order_fee_pages(trade_date="2026-09-02", page_size=2000))
                self.assertEqual([p.count for p in pages], counts)
                self.assertTrue(all(isinstance(p, OrderFeePage) for p in pages))
                self.assertTrue(all(isinstance(f, OrderFeeRecord) for p in pages for f in p.fees))
                self.assertEqual([p.request_id for p in pages], [f"req-{i*500}" for i in range(len(counts))])
                self.assertEqual([p.next_cursor for p in pages], [str(i*500) for i in range(1, len(counts))] + [""])
                self.assertTrue(pages[-1].is_complete)
                self.assertEqual(pages[-1].time, pages[-1].raw["time"])
                self.assertEqual(pages[0].query["limit"], 500)
                self.assertEqual(len(client.calls), len(counts))

    def test_fee_page_rejects_bad_scope_or_evidence(self):
        for fault in ("account", "row_account", "date", "row_date", "row_range", "filter",
                      "row_filter", "cursor", "loop", "count", "no_rows", "malformed"):
            with self.subTest(fault=fault):
                def respond(method, path, query):
                    row = dict(account_id="acct-1", trade_date="20260902", fee_complete=False)
                    result = paged_responder("fees", [row, row])(method, path, query)
                    data = result["data"]
                    data["query"]["account_id"] = "acct-1"
                    if fault == "account":
                        data["query"]["account_id"] = "wrong"
                    elif fault == "row_account":
                        row["account_id"] = "wrong"
                    elif fault == "date":
                        data["query"]["trade_date"] = "20260903"
                    elif fault in ("row_date", "row_range"):
                        row["trade_date"] = "20260903"
                    elif fault == "filter":
                        data["query"]["fee_complete"] = True
                    elif fault == "row_filter":
                        row["fee_complete"] = True
                    elif fault == "cursor":
                        data["query"]["cursor"] = "other"
                    elif fault == "loop":
                        data["next_cursor"] = "1"
                    elif fault == "count":
                        data["count"] = 0
                    elif fault == "no_rows":
                        del data["fees"]
                    elif fault == "malformed":
                        data["fees"] = [None]
                    return result

                client = ScriptedClient(respond)
                dates = (dict(date_from="20260901", date_to="20260902") if fault == "row_range"
                         else dict(trade_date="20260902"))
                with self.assertRaises(RelayPaginationError) as raised:
                    list(client.iter_order_fee_pages(page_size=1, fee_complete=False, **dates))
                self.assertEqual(raised.exception.request_id, "req-1" if fault == "loop" else "req-0")
                if fault == "loop":
                    self.assertEqual(raised.exception.code, "PAGINATION_CURSOR_LOOP")

    def test_order_page_preserves_typed_items_and_envelope(self):
        client = ScriptedClient(paged_responder("orders", [order_row(0), order_row(1)]))

        page = client.list_orders_page(trade_date="20260902", limit=1)

        self.assertIsInstance(page.items[0], Order)
        self.assertEqual(page.count, 1)
        self.assertEqual(page.next_cursor, "1")
        self.assertFalse(page.is_complete)
        self.assertEqual(page.query["trade_date"], "20260902")
        self.assertEqual(page.request_id, "req-0")
        self.assertEqual(page.time, "2026-09-02T10:00:00+08:00")

    def test_iter_orders_covers_cardinality_boundaries(self):
        for total, expected_calls in ((0, 1), (1, 1), (500, 2), (501, 2), (1001, 3)):
            with self.subTest(total=total):
                client = ScriptedClient(paged_responder("orders", [order_row(i) for i in range(total)]))
                orders = list(client.iter_orders(trade_date="20260902", page_size=500))
                self.assertEqual(len(orders), total)
                self.assertEqual(len({order.gateway_order_id for order in orders}), total)
                self.assertEqual(len(client.calls), expected_calls)

    def test_iter_order_pages_preserves_every_audit_envelope(self):
        client = ScriptedClient(paged_responder("orders", [order_row(i) for i in range(1001)]))

        pages = list(client.iter_order_pages(trade_date="20260902", page_size=500))

        self.assertEqual([page.count for page in pages], [500, 500, 1])
        self.assertEqual([page.request_id for page in pages], ["req-0", "req-500", "req-1000"])
        self.assertEqual([page.next_cursor for page in pages], ["500", "1000", ""])
        self.assertEqual([page.is_complete for page in pages], [False, False, True])
        self.assertTrue(all(page.query["trade_date"] == "20260902" for page in pages))

    def test_reconciliation_includes_all_page_audits(self):
        rows_by_path = {
            "/v1/accounts/acct-1/positions": ("positions", [position_row(i) for i in range(501)]),
            "/v1/orders": ("orders", [order_row(i) for i in range(1001)]),
            "/v1/fills": ("fills", [fill_row(i) for i in range(1)]),
        }

        def respond(method, path, query):
            item_key, rows = rows_by_path[path]
            return paged_responder(item_key, rows)(method, path, query)

        class ReconciliationClient(ScriptedClient):
            def get_asset_raw(self, account_id=None):
                return Asset(account_id=account_id or self.account_id)

        client = ReconciliationClient(respond)
        snapshot = client.reconcile_current_state(page_size=500)

        self.assertEqual((len(snapshot.positions), len(snapshot.orders), len(snapshot.fills)), (501, 1001, 1))
        self.assertEqual((len(snapshot.position_pages), len(snapshot.order_pages), len(snapshot.fill_pages)), (2, 3, 1))
        self.assertEqual(snapshot.position_pages[-1].next_cursor, "")
        self.assertEqual(snapshot.order_pages[-1].request_id, "req-1000")
        self.assertTrue(snapshot.fill_pages[-1].is_complete)
        self.assertEqual(snapshot.consistency_level, "independent_reads")
        self.assertFalse(snapshot.current_baseline_verified)
        self.assertFalse(snapshot.missing_security_means_zero)

    def test_reconciliation_does_not_upgrade_empty_reads_or_sse_cursor_to_proof(self):
        def respond(method, path, query):
            self.assertEqual(method, "GET")
            if path.endswith("/asset"):
                return {"ok": True, "data": {"asset": {"account_id": "acct-1"}}}
            item_key = {
                "/v1/accounts/acct-1/positions": "positions",
                "/v1/orders": "orders",
                "/v1/fills": "fills",
            }[path]
            return paged_responder(item_key, [])(method, path, query)

        client = ScriptedClient(respond)
        event = RelayEvent(event_id="process-epoch:10", event_type="relay.gap")
        snapshot = client.reconcile_current_state(trigger_event=event)

        self.assertEqual(snapshot.current_event_id, event.event_id)
        self.assertEqual((snapshot.positions, snapshot.orders, snapshot.fills), ((), (), ()))
        self.assertEqual(len(client.calls), 4)
        self.assertTrue(all(method == "GET" for method, _, _ in client.calls))
        self.assertFalse(snapshot.current_baseline_verified)
        self.assertFalse(snapshot.missing_security_means_zero)
        for field, value in (
            ("consistency_level", "verified"),
            ("current_baseline_verified", True),
            ("missing_security_means_zero", True),
        ):
            with self.subTest(field=field):
                with self.assertRaises(AttributeError):
                    setattr(snapshot, field, value)
                with self.assertRaises(TypeError):
                    StreamReconciliation(account_id="acct-1", reason="manual", **{field: value})

    def test_iter_fills_uses_history_route_and_typed_models(self):
        client = ScriptedClient(paged_responder("fills", [fill_row(i) for i in range(501)]))

        fills = list(
            client.iter_fills(
                account_id="acct-1",
                history=True,
                date_from="20260901",
                date_to="20260902",
                page_size=500,
            )
        )

        self.assertEqual(len(fills), 501)
        self.assertTrue(all(isinstance(item, Fill) for item in fills))
        self.assertTrue(all(path == "/v1/history/fills" for _, path, _ in client.calls))
        self.assertEqual({call[2]["date_from"] for call in client.calls}, {"20260901"})

    def test_positions_default_reads_all_ledger_rows_without_refresh_or_age_check(self):
        rows = [dict(position_row(i), trade_date="20000101") for i in range(622)]
        client = ScriptedClient(paged_responder("positions", rows))
        self.assertEqual(len(client.get_positions_raw()), 622)
        self.assertEqual([q["cursor"] for _, _, q in client.calls], [None, "500"])
        for method, path, query in client.calls:
            self.assertEqual((method, path), ("GET", "/v1/accounts/acct-1/positions"))
            self.assertIs(query["enrich"], False)
        for data in ({}, {"positions": None}, {"positions": [None]}, {"positions": [{"account_id": "other"}]},
                     {"positions": [], "query": {"account_id": "other"}}):
            with self.subTest(data=data), self.assertRaises(RelayPaginationError):
                ScriptedClient(lambda *_: {"data": data}).get_positions_raw()

    def test_explicit_positions_refresh_waits_for_its_own_command_once_then_reads_all(self):
        receipt = {"message_id": "p1", "account_id": "acct-1", "action": "account.positions.query"}
        pending = {"origin_message_id": "p1", "state": "pending", "terminal": False, "success": False,
                   "replies": [], "reply_count": 0, "terminal_count": 0}
        status = dict(pending, account_id="acct-1", action=receipt["action"], expected_result_type="position_page")
        completed = dict(status, state="completed", terminal=True, success=True, terminal_count=1)
        ledger = paged_responder("positions", [position_row(i) for i in range(501)])

        def respond(method, path, query):
            if method == "POST":
                self.assertEqual(path, "/v1/accounts/acct-1/positions/refresh")
                return {"data": receipt}
            if path == "/v1/command-status/p1":
                self.assertEqual(query, {"account_id": "acct-1"})
                return {"data": next(statuses)}
            self.assertEqual(path, "/v1/accounts/acct-1/positions")
            return ledger(method, path, query)

        statuses = iter([pending, dict(status, state="partial"), completed])
        client = ScriptedClient(respond)
        with patch("relay_sdk.client.time.sleep"):
            self.assertEqual(len(client.get_positions_raw(refresh=True)), 501)
        self.assertEqual([m for m, _, _ in client.calls], ["POST"] + ["GET"] * 5)
        for changes in ({"state": "failed", "success": False}, {"account_id": "wrong"}, {"action": "order.list.query"},
                        {"contradictory": True}, {"terminal_count": 2}, {"origin_message_id": "p2"}):
            statuses = iter([dict(completed, **changes)])
            client.calls.clear()
            with self.subTest(changes=changes), self.assertRaises(RelayError):
                client.get_positions_raw(refresh=True)
            self.assertEqual(len(client.calls), 2)
        statuses = iter([pending])
        with patch("relay_sdk.client.time.monotonic", side_effect=[0, 61]), self.assertRaises(RelayTimeoutError):
            client.get_positions(refresh=True)
        client.calls.clear()
        for kwargs in ({"history": True}, {"trade_date": "20260902"}, {"snapshot_type": "open"}):
            with self.assertRaises(ValueError):
                client.get_positions(refresh=True, **kwargs)
        self.assertEqual(client.calls, [])

    def test_iter_positions_uses_history_route_and_fixed_query(self):
        client = ScriptedClient(paged_responder("positions", [position_row(i) for i in range(1001)]))

        positions = list(
            client.iter_positions(
                history=True,
                date_from="20260901",
                date_to="20260902",
                snapshot_type="close",
                enrich=False,
                page_size=500,
            )
        )

        self.assertEqual(len(positions), 1001)
        self.assertTrue(all(isinstance(item, Position) for item in positions))
        self.assertTrue(all(path == "/v1/accounts/acct-1/positions/history" for _, path, _ in client.calls))
        self.assertEqual({call[2]["snapshot_type"] for call in client.calls}, {"close"})
        self.assertEqual([call[2].get("cursor") for call in client.calls], [None, "500", "1000"])

    def test_iter_rejects_repeated_cursor(self):
        def respond(_method, _path, query):
            cursor = str(query.get("cursor") or "")
            return {
                "ok": True,
                "data": {
                    "orders": [order_row(0)],
                    "count": 1,
                    "next_cursor": "repeat",
                    "query": {"trade_date": "20260902", "limit": 1, "cursor": cursor},
                },
                "request_id": "req-loop",
                "time": "2026-09-02T10:00:00+08:00",
            }

        client = ScriptedClient(respond)
        with self.assertRaises(RelayPaginationError) as raised:
            list(client.iter_orders(trade_date="20260902", page_size=1))
        self.assertEqual(raised.exception.code, "PAGINATION_CURSOR_LOOP")
        self.assertEqual(raised.exception.request_id, "req-loop")

    def test_iter_rejects_query_drift(self):
        calls = 0

        def respond(_method, _path, query):
            nonlocal calls
            calls += 1
            return {
                "ok": True,
                "data": {
                    "orders": [order_row(calls)],
                    "count": 1,
                    "next_cursor": str(calls),
                    "query": {
                        "trade_date": "20260902" if calls == 1 else "20260903",
                        "limit": 1,
                        "cursor": str(query.get("cursor") or ""),
                    },
                },
                "request_id": f"req-{calls}",
                "time": "2026-09-02T10:00:00+08:00",
            }

        client = ScriptedClient(respond)
        with self.assertRaises(RelayPaginationError) as raised:
            list(client.iter_orders(trade_date="20260902", page_size=1))
        self.assertEqual(raised.exception.code, "PAGINATION_QUERY_DRIFT")

    def test_iter_rejects_count_mismatch(self):
        def respond(_method, _path, query):
            return {
                "ok": True,
                "data": {
                    "fills": [fill_row(0)],
                    "count": 2,
                    "next_cursor": "",
                    "query": {"limit": query["limit"], "cursor": ""},
                },
                "request_id": "req-count",
            }

        client = ScriptedClient(respond)
        with self.assertRaises(RelayPaginationError) as raised:
            list(client.iter_fills(page_size=500))
        self.assertEqual(raised.exception.code, "PAGINATION_COUNT_MISMATCH")

    def test_iter_enforces_page_and_item_bounds(self):
        client = ScriptedClient(paged_responder("orders", [order_row(i) for i in range(1001)]))
        self.assertEqual(len(list(client.iter_orders(page_size=500, max_items=501))), 501)
        self.assertEqual(len(client.calls), 2)

        client = ScriptedClient(paged_responder("orders", [order_row(i) for i in range(501)]))
        with self.assertRaises(RelayPaginationError) as raised:
            list(client.iter_orders(page_size=500, max_pages=1))
        self.assertEqual(raised.exception.code, "PAGINATION_LIMIT_EXCEEDED")

        client = ScriptedClient(paged_responder("orders", [order_row(0)]))
        self.assertEqual(list(client.iter_orders(max_items=0)), [])
        self.assertEqual(client.calls, [])
        with self.assertRaises(ValueError):
            client.iter_orders(max_pages=0)
        with self.assertRaises(ValueError):
            client.iter_orders(max_items=-1)

    def test_iter_propagates_midstream_connection_failure(self):
        calls = 0

        def respond(_method, _path, query):
            nonlocal calls
            calls += 1
            if calls == 2:
                raise RelayConnectionError("connection lost")
            return paged_responder("orders", [order_row(0), order_row(1)], max_page_size=1)(
                _method, _path, query
            )

        client = ScriptedClient(respond)
        with self.assertRaises(RelayConnectionError):
            list(client.iter_orders(page_size=1))
        self.assertEqual(calls, 2)


if __name__ == "__main__":
    unittest.main()
