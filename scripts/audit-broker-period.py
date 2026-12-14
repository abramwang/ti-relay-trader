#!/usr/bin/env python3
"""Reconcile a rolling broker export against frozen Relay evidence; never write DB."""

import argparse
from collections import Counter, defaultdict
from decimal import Decimal
import hashlib
import importlib.util
import json
import os
from pathlib import Path
import re

SPEC = importlib.util.spec_from_file_location(
    "broker_refresh", Path(__file__).with_name("audit-fuying13-broker-refresh.py"))
R = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(R)
B, C = R.B, R.C
FILES = {**R.NAMES, "executions": "成交", "positions": "持仓"}
DATES = {"funds": "交易日", "cash_flows": "交易日期", "settlements": "成交日期",
         "orders": "日期", "executions": "日期", "positions": "交易日"}


def iso(day):
    day = B.date(day.replace("-", ""))
    return f"{day[:4]}-{day[4:6]}-{day[6:]}"


def security(value):
    if not re.fullmatch(r"\d{6}\.(SH|SZ|BJ)", value):
        raise ValueError("invalid security identifier")
    return value


def load_snapshot(data, account=B.ACCOUNT):
    snapshot = json.loads(data, parse_float=Decimal)
    if "snapshot" in snapshot:
        snapshot = snapshot["snapshot"]
        if isinstance(snapshot, str):
            snapshot = json.loads(snapshot, parse_float=Decimal)
    if (snapshot.get("schema") != "relay.broker_period_evidence.v1"
            or snapshot.get("account_id") != account
            or snapshot.get("database_name") != "relay_trader"
            or snapshot.get("transaction_read_only") != "on"):
        raise ValueError("wrong account/database or non-read-only evidence")
    first, last = iso(snapshot["date_from"]), iso(snapshot["date_to"])
    if first > last or not snapshot.get("captured_at"):
        raise ValueError("invalid snapshot coverage")
    for bucket in ("nav", "cash", "assets", "positions", "executions"):
        for row in snapshot[bucket]:
            if row["account_id"] != account or not first <= iso(row["trade_date"]) <= last:
                raise ValueError("snapshot row outside account/date scope")
    return snapshot


def external_review(cash, snapshot):
    expected, observed = defaultdict(list), defaultdict(list)
    for row in cash:
        if row["raw_fields"]["业务科目"] in ("银证转帐存", "银证转帐取"):
            expected[iso(row["raw_fields"]["交易日期"])].append(row)
    for row in snapshot["cash"]:
        if row["flow_class"] != "external_flow":
            raise ValueError("unexpected cash scope")
        observed[row["trade_date"]].append(row)
    result = []
    for day in sorted(expected.keys() | observed.keys()):
        broker = expected[day]
        confirmed = [r for r in observed[day] if r["status"] == "confirmed"]
        want = sum((B.number(r["actual_amount"]) for r in broker), Decimal(0))
        have = sum((B.number(r["amount"]) for r in confirmed), Decimal(0))
        result.append({"trade_date": day, "broker_net_flow": str(want),
                       "relay_confirmed_net_flow": str(have), "delta": str(want-have),
                       "amount_matches": want == have, "broker_records": broker,
                       "relay_records": observed[day], "timing_and_identity_verified": False})
    return result


def position_review(rows, snapshot, funds):
    broker, relay, seen = defaultdict(dict), defaultdict(dict), set()
    for _, row in rows:
        day, sec = iso(row["交易日"]), security(row["代码"])
        key = (day, sec, row["股东代码"])
        if key in seen or not key[2]:
            raise ValueError("duplicate/empty shareholder position identity")
        seen.add(key)
        qty = B.quantity(row["持仓量"])
        broker[day][sec] = broker[day].get(sec, 0) + qty
    seen.clear()
    for row in snapshot["positions"]:
        day, kind = row["trade_date"], row["snapshot_type"]
        sec = security(row["symbol"] + "." + row["exchange"])
        key = (day, kind, sec)
        if key in seen or kind not in ("close", "broker_close"):
            raise ValueError("duplicate or wrong Relay position scope")
        seen.add(key)
        relay[(day, kind)][sec] = B.quantity(str(row["quantity"]))
    asset_days = {(r["trade_date"], r["snapshot_type"]) for r in snapshot["assets"]}
    result = []
    for day in sorted(iso(d) for d in funds):
        for kind in ("broker_close", "close"):
            # No broker rows cannot independently prove an empty day's snapshot.
            if day not in broker or (day, kind) not in asset_days:
                result.append({"trade_date": day, "snapshot_type": kind,
                               "status": "broker_rows_absent" if day not in broker else "relay_asset_missing",
                               "empty_position_proven": False})
                continue
            left, right = broker[day], relay[(day, kind)]
            differences = [{"security_id": sec, "broker_quantity": left.get(sec, 0),
                            "relay_quantity": right.get(sec, 0)}
                           for sec in sorted(left.keys() | right.keys())
                           if left.get(sec, 0) != right.get(sec, 0)]
            result.append({"trade_date": day, "snapshot_type": kind,
                           "status": "quantity_differs" if differences else "observed_quantities_match",
                           "differences": differences, "full_query_completeness_verified": False})
    return result


def execution_review(fees, snapshot):
    broker, relay = defaultdict(lambda: [0, Decimal(0)]), {}
    for order in fees["orders"]:
        if order["side"] not in ("买入", "卖出"):
            continue
        key = (iso(order["trade_date"]), order["security_id"], {"买入": "B", "卖出": "S"}[order["side"]])
        broker[key][0] += order["quantity"]
        broker[key][1] += Decimal(order["gross_cents"]) / 100
    for row in snapshot["executions"]:
        if row["business_type"] != "S" or row["trade_side"] not in ("B", "S"):
            continue
        sec = security(row["symbol"] + "." + row["exchange"])
        if sec in ("204001.SH", "131810.SZ"):
            continue
        if row["summary_rows"]:
            raise ValueError("summary fills require order-level reconciliation, not aggregate comparison")
        key = (row["trade_date"], sec, row["trade_side"])
        if key in relay:
            raise ValueError("duplicate execution group")
        relay[key] = [B.quantity(str(row["quantity"])), B.number(row["gross_amount"])]
    result = []
    for key in sorted(broker.keys() | relay.keys()):
        left, right = broker.get(key, [0, Decimal(0)]), relay.get(key, [0, Decimal(0)])
        result.append({"trade_date": key[0], "security_id": key[1], "side": key[2],
                       "broker_quantity": left[0], "relay_quantity": right[0],
                       "broker_gross": str(left[1]), "relay_gross": str(right[1]),
                       "gross_delta": str(left[1]-right[1]),
                       "status": "matched" if left == right else "differs"})
    return {"scope": "ordinary execution date/security/side aggregates; not per-fill identity or fee finality",
            "rows": result, "status_counts": dict(Counter(r["status"] for r in result))}


def order_review(rows, fees):
    orders = {}
    for line, row in rows:
        day, sec = B.date(row["日期"]), security(row["代码"])
        key = (day, sec[-2:], row["委托编号"])
        if not key[2] or key in orders:
            raise ValueError("missing/duplicate broker order identity")
        orders[key] = (line, row)
    results = []
    for order in fees["orders"]:
        key = (order["trade_date"], order["security_id"][-2:], order["broker_order_id"])
        found = orders.get(key)
        match = False
        if found:
            _, row = found
            side = "融券" if row["方向"] == "通用回购逆回购" else row["方向"]
            match = (row["代码"] == order["security_id"] and side == order["side"]
                     and B.quantity(row["已成交数量"]) == order["quantity"]
                     and B.cents(row["成交金额"]) == order["gross_cents"])
        results.append({"trade_date": key[0], "broker_order_id": key[2],
                        "execution_rows": order["execution_rows"],
                        "order_source_row": found[0] if found else None,
                        "status": "matched" if match else "missing_or_different"})
    return {"orders_in_export": len(orders), "executed_orders": results,
            "status_counts": dict(Counter(r["status"] for r in results))}


def audit(reference, previous, snapshot, account=B.ACCOUNT):
    records, captured, sources = {}, {}, {}
    for kind, name in FILES.items():
        path = reference / f"{account}_{name}.csv"
        data = path.read_bytes()
        records[kind] = list(B.rows(path, kind, account))
        if not records[kind] or path.read_bytes() != data:
            raise ValueError("empty or changing source")
        captured[path.name] = data
        days = sorted({B.date(r[DATES[kind]]) for _, r in records[kind]})
        sources[kind] = {"path": str(path), "sha256": hashlib.sha256(data).hexdigest(),
                         "bytes": len(data), "rows": len(records[kind]), "dates": days}
    funds = {r["交易日"]: r for _, r in records["funds"]}
    if (iso(min(funds)), iso(max(funds))) != (snapshot["date_from"], snapshot["date_to"]):
        raise ValueError("broker/Relay period bounds differ")
    cash = C.read_cash(reference / f"{account}_资金流水.csv", account)
    C.unique_rows(cash, account)
    _, bridges = C.fund_bridges(records["funds"], cash)
    overlap = {}
    for kind, name in ((("funds", "资金"), ("cash_flows", "资金流水")) if previous else ()):
        path = previous / f"{account}_{name}.csv"
        data = path.read_bytes()
        if kind == "cash_flows":
            additions, overlap["cash"] = C.compare_exports(C.read_cash(path, account), cash, account)
            overlap["cash"]["new_rows"] = len(additions)
        else:
            old_rows = list(B.rows(path, kind, account))
            old = {r["交易日"]: r for _, r in old_rows}
            if len(old) != len(old_rows):
                raise ValueError("duplicate previous funds day")
            shared = sorted(old.keys() & funds.keys())
            changes = [day for day in shared if old[day] != funds[day]]
            overlap["funds"] = {"shared_days": shared, "revised_days": changes}
        if path.read_bytes() != data:
            raise ValueError("previous source changed")
        captured["previous_" + path.name] = data
        sources["previous_" + kind] = {"path": str(path), "sha256": hashlib.sha256(data).hexdigest()}
    fees = R.execution_fees(records["executions"], records["settlements"], account)
    nav = []
    for row in snapshot["nav"]:
        day = row["trade_date"].replace("-", "")
        if day not in funds:
            raise ValueError("published NAV has no broker funds row")
        statement = row.get("broker_statement") or {}
        comparison = {field: str(B.number(str(statement[field])) - B.number(funds[day][column]))
                      for field, column in (("reported_close_asset", "总资产"), ("cash_total", "客户资金"),
                                            ("reported_market_value", "市值"), ("reported_daily_pnl", "当日盈亏"))
                      if field in statement}
        nav.append({"trade_date": row["trade_date"], "formula_version": row["formula_version"],
                    "input_deltas": comparison, "all_four_inputs_verified": len(comparison) == 4 and
                    all(B.number(v) == 0 for v in comparison.values()),
                    "economic_nav_minus_broker_asset": str(B.number(row["close_economic_nav"]) - B.number(funds[day]["总资产"]))})
    assets = []
    for row in snapshot["assets"]:
        day = row["trade_date"].replace("-", "")
        if row["snapshot_type"] != "close" or day not in funds:
            continue
        assets.append({"trade_date": row["trade_date"], "captured_at": row["captured_at"],
                       "broker_total_minus_relay_close": str(B.number(funds[day]["总资产"]) - B.number(row["net_asset"])),
                       "broker_cash_minus_relay_cash": str(B.number(funds[day]["客户资金"]) - B.number(row["cash_total"])),
                       "broker_market_minus_relay_market": str(B.number(funds[day]["市值"]) - B.number(row["market_value"]))})
    positions = position_review(records["positions"], snapshot, funds)
    report = {"schema": "relay.broker_period_review.v1", "account_id": account,
              "sources": sources, "source_overlap": overlap, "fund_bridges": bridges,
              "first_day_prior_asset_verified": False, "external_flows": external_review(cash, snapshot),
              "execution_fee_summary": fees["summary"], "order_comparison": order_review(records["orders"], fees),
              "relay_executions": execution_review(fees, snapshot), "positions": positions,
              "position_status_counts": dict(Counter(r["status"] for r in positions)),
              "published_nav_inputs": nav, "close_asset_comparison": assets,
              "missing_relay_close_days": sorted(set(iso(d) for d in funds) - {r["trade_date"] for r in assets}),
              "statement_only_dates": sorted(set(sources["settlements"]["dates"]) - set(funds)),
              "broker_commands": 0, "database_writes": 0, "economic_nav_publishable": False,
              "final_settlement_verified": False, "asset_inclusion_verified": False}
    report["funds"] = [{"trade_date": iso(day), "source_row": line,
                         **{key: B.cents(raw[column]) for key, column in {
                             "cash_cents": "客户资金", "deposit_cents": "入金", "withdrawal_cents": "出金",
                             "market_cents": "市值", "pnl_cents": "当日盈亏", "total_cents": "总资产"}.items()}}
                        for line, raw in records["funds"] for day in [raw["交易日"]]]
    # Recheck every source after dependent parsers have finished reading it.
    for source in sources.values():
        if hashlib.sha256(Path(source["path"]).read_bytes()).hexdigest() != source["sha256"]:
            raise ValueError("source changed during audit")
    return report, captured


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--reference", type=Path, default=Path("reference"))
    parser.add_argument("--account", required=True)
    parser.add_argument("--previous", type=Path)
    parser.add_argument("--relay-snapshot", type=Path, required=True)
    parser.add_argument("--relay-snapshot-sha256", required=True)
    parser.add_argument("--output-dir", type=Path, required=True)
    args = parser.parse_args()
    data = args.relay_snapshot.read_bytes()
    digest = hashlib.sha256(data).hexdigest()
    if digest != args.relay_snapshot_sha256:
        raise ValueError("Relay snapshot SHA256 mismatch")
    report, captured = audit(args.reference, args.previous, load_snapshot(data, args.account), args.account)
    report["relay_snapshot_sha256"] = digest
    captured["relay-evidence.json"] = data
    captured["audit.json"] = (json.dumps(report, ensure_ascii=False, sort_keys=True, indent=2,
                                         default=str) + "\n").encode()
    args.output_dir.mkdir(mode=0o700, parents=True, exist_ok=False)
    manifest = []
    for name, body in captured.items():
        with os.fdopen(os.open(args.output_dir / name, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600), "wb") as f:
            f.write(body)
        manifest.append(f"{hashlib.sha256(body).hexdigest()}  {name}")
    with (args.output_dir / "SHA256SUMS").open("x", encoding="utf-8") as f:
        f.write("\n".join(manifest) + "\n")
    print(json.dumps({"audit": str(args.output_dir / "audit.json"), "database_writes": 0,
                      "fund_bridges": report["fund_bridges"], "positions": report["position_status_counts"],
                      "executions": report["relay_executions"]["status_counts"]}, ensure_ascii=False))


if __name__ == "__main__":
    main()
