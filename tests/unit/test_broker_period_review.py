import copy
import importlib.util
import json
import hashlib
from pathlib import Path
import sys
import tempfile
import unittest
from unittest import mock


SPEC = importlib.util.spec_from_file_location(
    "period_review", Path(__file__).resolve().parents[2] / "scripts/audit-broker-period.py")
M = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(M)


class PeriodReviewTest(unittest.TestCase):
    def test_explicit_account_parser_keeps_default_scope(self):
        with tempfile.TemporaryDirectory() as root:
            path = Path(root) / "funds.csv"
            path.write_text("客户号,交易日\nfixture-b,20261116\n", encoding="utf-8")
            self.assertEqual(list(M.B.rows(path, "funds", "fixture-b"))[0][1]["客户号"], "fixture-b")
            with self.assertRaises(ValueError):
                list(M.B.rows(path, "funds"))
        rows = [{"account_id": "fixture-b", "broker_flow_id": "00001"}]
        self.assertIn("00001", M.C.unique_rows(rows, "fixture-b"))
        with self.assertRaises(ValueError):
            M.C.unique_rows(rows)

    def test_unicode_evidence_manifest_and_no_overwrite(self):
        with tempfile.TemporaryDirectory() as root:
            root = Path(root)
            snapshot = root / "snapshot.json"
            data = json.dumps(self.snapshot()).encode()
            snapshot.write_bytes(data)
            target = root / "export"
            args = ["audit", "--account", M.B.ACCOUNT, "--relay-snapshot", str(snapshot),
                    "--relay-snapshot-sha256", hashlib.sha256(data).hexdigest(), "--output-dir", str(target)]
            report = {"fund_bridges": {}, "position_status_counts": {}, "relay_executions": {"status_counts": {}}}
            with mock.patch.object(sys, "argv", args), mock.patch.object(M, "audit", return_value=(report, {"资金.csv": b"original"})), mock.patch("builtins.print"):
                M.main()
                manifest = (target / "SHA256SUMS").read_text(encoding="utf-8")
                self.assertIn(hashlib.sha256(b"original").hexdigest() + "  资金.csv", manifest)
                self.assertEqual((target / "资金.csv").stat().st_mode & 0o777, 0o600)
                with self.assertRaises(FileExistsError):
                    M.main()

    def snapshot(self):
        return {"schema": "relay.broker_period_evidence.v1", "database_name": "relay_trader",
                "transaction_read_only": "on", "captured_at": "2026-12-11T07:00:00Z",
                "account_id": M.B.ACCOUNT, "date_from": "2026-11-13", "date_to": "2026-11-16",
                "nav": [], "cash": [], "assets": [], "positions": [], "executions": []}

    def test_snapshot_readonly_account_and_bounds(self):
        snapshot = self.snapshot()
        self.assertEqual(M.load_snapshot(json.dumps(snapshot)), snapshot)
        self.assertEqual(M.load_snapshot(json.dumps({"snapshot": json.dumps(snapshot)})), snapshot)
        for key, value in (("database_name", "test"), ("account_id", "other"),
                           ("transaction_read_only", "off"), ("date_from", "2026-12-01")):
            with self.subTest(key=key), self.assertRaises(ValueError):
                M.load_snapshot(json.dumps(dict(snapshot, **{key: value})))
        for account, day in (("other", "2026-11-16"), (M.B.ACCOUNT, "2026-11-17")):
            s = copy.deepcopy(snapshot)
            s["assets"] = [{"account_id": account, "trade_date": day}]
            with self.assertRaises(ValueError):
                M.load_snapshot(json.dumps(s))

    def test_external_cash_is_exact_and_pending_not_confirmed(self):
        s = self.snapshot()
        cash = [{"actual_amount": "-5000000.00", "cash_posted_at": "2026-11-16T09:18:43+08:00",
                 "raw_fields": {"业务科目": "银证转帐取", "交易日期": "20261116"}}]
        s["cash"] = [{"trade_date": "2026-11-16", "flow_class": "external_flow",
                      "amount": "-5000000.00", "status": "pending"}]
        result = M.external_review(cash, s)[0]
        self.assertFalse(result["amount_matches"])
        self.assertEqual(result["delta"], "-5000000.00")
        self.assertEqual(result["broker_records"][0]["cash_posted_at"], "2026-11-16T09:18:43+08:00")
        s["cash"][0]["status"] = "confirmed"
        result = M.external_review(cash, s)[0]
        self.assertTrue(result["amount_matches"])
        self.assertFalse(result["timing_and_identity_verified"])
        s["cash"][0]["amount"] = "-4999999.999999"
        self.assertFalse(M.external_review(cash, s)[0]["amount_matches"])

    def test_absent_position_day_is_not_proven_empty(self):
        s = self.snapshot()
        s["assets"] = [{"trade_date": "2026-11-16", "snapshot_type": "close"}]
        result = M.position_review([], s, {"20261116": {}})
        self.assertTrue(all(r["status"] == "broker_rows_absent" for r in result))
        self.assertTrue(all(r["empty_position_proven"] is False for r in result))

    def test_position_shareholders_aggregate_but_duplicates_reject(self):
        s = self.snapshot()
        s["assets"] = [{"trade_date": "2026-11-16", "snapshot_type": "close"}]
        s["positions"] = [{"trade_date": "2026-11-16", "snapshot_type": "close",
                           "symbol": "510300", "exchange": "SH", "quantity": 300}]
        row = {"交易日": "20261116", "代码": "510300.SH", "股东代码": "0001", "持仓量": "100"}
        rows = [(2, row), (3, dict(row, **{"股东代码": "0002", "持仓量": "200"}))]
        result = M.position_review(rows, s, {"20261116": {}})
        self.assertEqual(result[1]["status"], "observed_quantities_match")
        self.assertFalse(result[1]["full_query_completeness_verified"])
        with self.assertRaises(ValueError):
            M.position_review(rows + [(4, row)], s, {"20261116": {}})
        s["positions"][0]["quantity"] = 0
        self.assertEqual(M.position_review(rows, s, {"20261116": {}})[1]["status"], "quantity_differs")

    def order(self):
        return {"trade_date": "20261116", "security_id": "510300.SH", "side": "买入",
                "broker_order_id": "000001", "quantity": 100, "gross_cents": 10001,
                "execution_rows": [{"row": 2, "fill_id": "0009"}]}

    def test_execution_granularity_aggregates_without_rounding(self):
        s = self.snapshot()
        s["executions"] = [{"trade_date": "2026-11-16", "symbol": "510300", "exchange": "SH",
                            "business_type": "S", "trade_side": "B", "quantity": 100,
                            "gross_amount": "100.010000", "rows": 20, "summary_rows": 0}]
        fees = {"orders": [self.order()]}
        self.assertEqual(M.execution_review(fees, s)["status_counts"], {"matched": 1})
        s["executions"][0]["gross_amount"] = "100.010001"
        self.assertEqual(M.execution_review(fees, s)["status_counts"], {"differs": 1})
        s["executions"][0]["summary_rows"] = 1
        with self.assertRaises(ValueError):
            M.execution_review(fees, s)

    def test_execution_summary_etf_and_repo_are_not_ordinary_trades(self):
        s = self.snapshot()
        s["executions"] = [{"business_type": "ETF", "trade_side": "B"},
                           {"business_type": "S", "trade_side": "S", "symbol": "131810", "exchange": "SZ"}]
        result = M.execution_review({"orders": [dict(self.order(), side="融券")]}, s)
        self.assertEqual(result["rows"], [])

    def test_order_id_leading_zeros_and_qty_gross_are_required(self):
        order = self.order()
        row = {"日期": "20261116", "代码": "510300.SH", "委托编号": "000001",
               "方向": "买入", "已成交数量": "100", "成交金额": "100.01"}
        fees = {"orders": [order]}
        self.assertEqual(M.order_review([(2, row)], fees)["status_counts"], {"matched": 1})
        for key, value in (("委托编号", "1"), ("方向", "卖出"), ("已成交数量", "101"),
                           ("成交金额", "100.02"), ("代码", "510300.SZ")):
            with self.subTest(key=key):
                self.assertEqual(M.order_review([(2, dict(row, **{key: value}))], fees)["status_counts"],
                                 {"missing_or_different": 1})
        with self.assertRaises(ValueError):
            M.order_review([(2, row), (3, row)], fees)

    def test_partial_period_has_no_first_day_cash_anchor(self):
        funds = [(2, {"交易日": "20261113", "客户资金": "50", "总资产": "100", "入金": "0", "出金": "0", "当日盈亏": "7"}),
                 (3, {"交易日": "20261116", "客户资金": "40", "总资产": "90", "入金": "0", "出金": "10", "当日盈亏": "0"})]
        cash = [{"actual_amount": "-10.00", "raw_fields": {"交易日期": "20261116", "业务科目": "银证转帐取"}}]
        self.assertEqual(M.C.fund_bridges(funds, cash)[1]["cash_bridges_passed"], 1)
        funds[1][1]["客户资金"] = "40.01"
        with self.assertRaises(ValueError):
            M.C.fund_bridges(funds, cash)


if __name__ == "__main__":
    unittest.main()
