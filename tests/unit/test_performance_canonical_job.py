from __future__ import annotations

import hashlib
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
from contextlib import redirect_stderr
from copy import deepcopy
from datetime import datetime
from io import StringIO
from types import SimpleNamespace
import unittest
from unittest.mock import patch


REPO_ROOT = Path(__file__).resolve().parents[2]
sys.path.insert(0, str(REPO_ROOT / "src"))
sys.path.insert(0, str(REPO_ROOT / "sdk" / "python"))

from relay.jobs.common import JobOptions, TradingDayInfo, parse_args  # noqa: E402
from relay.jobs.performance_canonical import (  # noqa: E402
    CANONICAL_PRICE_SOURCE,
    LEVEL1_FALLBACK_FLAG,
    evaluate_canonical_watermark,
    run_canonical_performance,
)


def trading_day() -> TradingDayInfo:
    return TradingDayInfo(
        requested_date="20260826",
        target_trade_date="20260826",
        is_trading_day=True,
        source="test",
        raw={},
    )


def watermark(*, target: int = 20260826, status: str = "ready") -> dict[str, object]:
    return {
        "meta": {"schema_version": "postclose_reference_watermark.v1"},
        "data": {
            "target_trade_date": target,
            "status": status,
            "generated_at": "2026-08-26T16:35:00+08:00",
            "pipeline": {"status": "success", "target_trade_date": target},
            "datasets": [
                {"name": name, "status": status, "published_watermark": target}
                for name in (
                    "daily_bar_stock_none",
                    "daily_bar_etf_none",
                    "daily_bar_index_none",
                )
            ],
        },
    }


def nav(
    account_id: str,
    *,
    version: int,
    close: float,
    price_source: str,
    fallback: bool,
) -> dict[str, object]:
    return {
        "performance_nav_pk": version,
        "is_current": True,
        "account_id": account_id,
        "trade_date": "2026-08-26",
        "version": version,
        "status": "provisional",
        "formula_version": "performance_economic_nav.test",
        "close_economic_nav": close,
        "account_day_pnl": close - 900,
        "daily_return": (close - 900) / 900,
        "source": "relay.economic_nav.rebuild",
        "quality_flags": [LEVEL1_FALLBACK_FLAG] if fallback else [],
        "pnl_components": {"market_valuation": {"price_source": price_source}},
    }


class FakeClient:
    def __init__(self) -> None:
        self.accounts = [
            SimpleNamespace(account_id="acct-ready", enabled=True),
            SimpleNamespace(account_id="acct-empty", enabled=True),
        ]
        self.navs = {
            "acct-ready": [
                nav(
                    "acct-ready",
                    version=1,
                    close=1000,
                    price_source="meridian_level1_pre_close_and_last",
                    fallback=True,
                )
            ],
            "acct-empty": [],
        }
        self.job_runs: list[dict[str, object]] = []
        self.daily_runs: list[dict[str, object]] = []
        self.recorded_jobs: list[dict[str, object]] = []

    def list_job_runs(self, **_kwargs):
        if _kwargs.get("job_names") == ["performance_daily"]:
            return self.daily_runs
        return self.job_runs

    def list_accounts(self):
        return self.accounts

    def status(self):
        return {"environment": "production", "status": "ok"}

    def list_economic_nav(self, *, account_id: str, **_kwargs):
        return list(self.navs[account_id])

    def record_job_run(self, report, **kwargs):
        self.recorded_jobs.append({"report": report, **kwargs})
        return {"run_id": "performance_daily-test"}


class CanonicalPerformanceJobTest(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        program = Path(temp.name) / "relayctl"
        program.write_bytes(b"#!/bin/sh\nexit 1\n")
        program.chmod(0o700)
        self.digest = hashlib.sha256(program.read_bytes()).hexdigest()
        self.daily = Path(temp.name) / "performance_daily.json"
        env = patch.dict(os.environ, RELAYCTL_BIN=str(program), RELAYCTL_SHA256=self.digest)
        env.start()
        self.addCleanup(env.stop)

    def test_post_close_report_only_binds_the_scheduled_cli(self):
        poll = ["--trigger", "meridian_watermark_poll"]
        evidence = ["--post-close-report", str(self.daily)]
        with patch.object(sys, "argv", ["job", *poll, *evidence]):
            self.assertEqual(parse_args("performance_canonical", "").post_close_report, str(self.daily))
        for args in (poll, evidence):
            with patch.object(sys, "argv", ["job", *args]), redirect_stderr(StringIO()), self.assertRaises(SystemExit):
                parse_args("performance_canonical", "")

    def scheduled(self, client):
        client.accounts.extend([
            SimpleNamespace(account_id="disabled", enabled=False),
            SimpleNamespace(account_id="no-close", enabled=True),
        ])
        daily = {
            "job": "performance_daily", "trigger": "post_close_success", "ok": True,
            "trading_day": trading_day().to_dict(), "relayctl_sha256": self.digest,
            "account_scope": {"environment": "production", "asset_class": "securities", "performance_only": True},
            "dry_run": False, "skipped": False, "errors": [],
            "persistence": {"ok": True, "run_id": "daily-1", "final_report_saved": True},
            "selected_account_ids": ["acct-ready", "acct-empty"],
            "performance_publication_issue_accounts": [],
            "performance_publications": [
                {"account_id": "acct-ready", "publication_status": "published", "formula_mismatch": False,
                 "write_status": "created", "performance_nav_pk": 1, "version": 1},
                {"account_id": "acct-empty", "publication_status": "missing", "formula_mismatch": False,
                 "write_status": "not_written", "performance_nav_pk": None, "version": None},
            ],
        }
        self.daily.write_text(json.dumps(daily))
        client.daily_runs = [
            {"trigger": "meridian_canonical_ready", "report": {}},
            {"job_name": daily["job"], "status": "succeeded", "trigger": daily["trigger"],
             "run_id": "daily-1", "target_trade_date": "2026-08-26", "report": daily},
        ]
        return JobOptions(job_name="performance_canonical", target_date="20260826",
                          account_ids=("acct-ready", "disabled", "no-close", "acct-empty"),
                          post_close_report=str(self.daily), trigger="meridian_watermark_poll", persist=True)

    def assert_no_rebuild(self, client, options):
        report = run_canonical_performance(
            options, client=client, trading_day=trading_day(), watermark_loader=lambda *_: watermark(),
            command_runner=lambda *_a, **_kw: self.fail("unexpected rebuild"),
            quality_runner=lambda *_a, **_kw: self.fail("unexpected quality run"),
        )
        self.assertFalse(report["ok"])
        self.assertFalse(report["canonical_completed"])
        self.assertNotIn("rebuild_account_ids", report)
        self.assertFalse(client.recorded_jobs)
        return report

    def test_scheduled_poll_requires_exact_daily_receipts_and_live_eligibility(self):
        for case in ("missing", "wrong_day", "unknown", "duplicate", "scope", "bad_pin", "foreign", "changed",
                     "failed", "ambiguous", "unconfirmed", "disabled", "disappeared", "new_version", "late_nav"):
            with self.subTest(case=case):
                client = FakeClient()
                options = self.scheduled(client)
                run = client.daily_runs[-1]
                daily = run["report"]
                if case == "wrong_day":
                    daily["trading_day"]["target_trade_date"] = "20260825"
                elif case == "unknown":
                    daily["performance_publications"][1]["write_status"] = "unknown"
                elif case == "duplicate":
                    daily["performance_publications"][1]["account_id"] = "acct-ready"
                elif case == "scope":
                    daily["account_scope"]["environment"] = "test"
                elif case == "bad_pin":
                    daily["relayctl_sha256"] = "0" * 64
                elif case == "foreign":
                    daily["selected_account_ids"][1] = "outside"
                    daily["performance_publications"][1]["account_id"] = "outside"
                elif case == "failed":
                    run["status"] = "failed"
                elif case == "ambiguous":
                    client.daily_runs.append(deepcopy(run))
                elif case == "unconfirmed":
                    daily["persistence"]["final_report_saved"] = False
                elif case == "disabled":
                    client.accounts[0].enabled = False
                elif case == "disappeared":
                    client.navs["acct-ready"] = []
                elif case == "new_version":
                    client.navs["acct-ready"][0]["version"] = 2
                elif case == "late_nav":
                    other = dict(client.navs["acct-ready"][0], account_id="acct-empty")
                    client.navs["acct-empty"] = [other]
                self.daily.write_text(json.dumps(daily))
                if case == "missing":
                    self.daily.unlink()
                if case == "changed":
                    daily["performance_publications"][0]["version"] = 2
                self.assert_no_rebuild(client, options)

    def test_invalid_pin_stops_canonical_poll_before_any_rebuild(self):
        client = FakeClient()
        calls = []
        with patch.dict(os.environ, RELAYCTL_SHA256="0" * 64):
            report = run_canonical_performance(
                JobOptions(job_name="performance_canonical", account_ids=("acct-ready",), persist=True),
                client=client, trading_day=trading_day(), watermark_loader=lambda *_: watermark(),
                command_runner=lambda *a, **kw: calls.append(a),
            )
        self.assertEqual(calls, [])
        self.assertFalse(report["ok"])
        self.assertTrue(report["poll_finished"])
        self.assertTrue(report["publisher_not_started"])
        self.assertIn("SHA256 mismatch", report["errors"][0])
        self.assertFalse(report["canonical_completed"])
        self.assertEqual(client.recorded_jobs, [])

    def test_ineligible_account_cannot_trigger_canonical_rebuild(self) -> None:
        for env in ("test", "production"):
            client = FakeClient()
            client.accounts = [SimpleNamespace(
                account_id="acct-ready", environment=env, asset_class="securities",
                enabled=True, performance_enabled=False,
            )]
            report = run_canonical_performance(
                JobOptions(job_name="performance_canonical", target_date="20260826", account_ids=("acct-ready",)),
                client=client, trading_day=trading_day(),
                watermark_loader=lambda _base, _timeout: watermark(),
                command_runner=lambda *a, **kw: self.fail("unexpected rebuild"),
            )
            self.assertFalse(report["ok"])
            self.assertIn("outside eligible selection", report["errors"][0])
            self.assertNotIn("rebuild_account_ids", report)

    def test_watermark_requires_schema_target_and_all_daily_datasets(self) -> None:
        ready = evaluate_canonical_watermark(watermark(), "20260826")
        self.assertTrue(ready["ready"])

        delayed = evaluate_canonical_watermark(watermark(target=20260825), "20260826")
        self.assertFalse(delayed["ready"])
        self.assertIn("target_trade_date_not_reached", delayed["reasons"])
        self.assertIn("daily_bar_stock_none_not_ready", delayed["reasons"])

    def test_waits_without_rebuilding_before_watermark_is_ready(self) -> None:
        client = FakeClient()
        command_calls: list[object] = []

        report = run_canonical_performance(
            JobOptions(job_name="performance_canonical", target_date="20260826"),
            client=client,
            trading_day=trading_day(),
            watermark_loader=lambda _base, _timeout: watermark(target=20260825),
            command_runner=lambda *args, **kwargs: command_calls.append((args, kwargs)),  # type: ignore[arg-type,return-value]
        )

        self.assertTrue(report["ok"])
        self.assertTrue(report["skipped"])
        self.assertTrue(report["waiting_for_meridian"])
        self.assertFalse(report["canonical_completed"])
        self.assertEqual(command_calls, [])

    def test_cron_poll_reuses_daily_run_id_before_deadline(self) -> None:
        report = run_canonical_performance(
            JobOptions(
                job_name="performance_canonical",
                target_date="20260826",
                trigger="meridian_watermark_poll",
                watermark_retry_until="19:10",
            ),
            client=FakeClient(),
            trading_day=trading_day(),
            watermark_loader=lambda _base, _timeout: watermark(target=20260825),
            current_time=datetime.fromisoformat("2026-08-26T17:10:00+08:00"),
        )

        self.assertTrue(report["ok"])
        self.assertTrue(report["waiting_for_meridian"])
        self.assertEqual(report["run_id"], "performance_canonical-20260826-watermark-poll")
        self.assertFalse(report["watermark_poll"]["deadline_exceeded"])

    def test_cron_poll_becomes_blocked_at_retry_deadline(self) -> None:
        report = run_canonical_performance(
            JobOptions(
                job_name="performance_canonical",
                target_date="20260826",
                trigger="meridian_watermark_poll",
                watermark_retry_until="19:10",
            ),
            client=FakeClient(),
            trading_day=trading_day(),
            watermark_loader=lambda _base, _timeout: watermark(target=20260825),
            current_time=datetime.fromisoformat("2026-08-26T19:10:00+08:00"),
        )

        self.assertFalse(report["ok"])
        self.assertTrue(report["blocked_by_meridian"])
        self.assertFalse(report.get("waiting_for_meridian", False))
        self.assertFalse(report["skipped"])
        self.assertTrue(report["watermark_poll"]["deadline_exceeded"])
        self.assertIn("before 19:10", report["errors"][0])

    def test_rebuilds_and_compares_level1_nav_after_watermark_is_ready(self) -> None:
        client = FakeClient()
        options = self.scheduled(client)

        def run_command(command, **_kwargs):
            self.assertIn("acct-ready,acct-empty", command)
            client.navs["acct-ready"] = [
                nav(
                    "acct-ready",
                    version=2,
                    close=1001,
                    price_source=CANONICAL_PRICE_SOURCE,
                    fallback=False,
                )
            ]
            return subprocess.CompletedProcess(
                command,
                0,
                stdout=json.dumps(
                    {
                        "date_from": "2026-08-26",
                        "date_to": "2026-08-26",
                        "persist": True,
                        "items": [
                            {
                                "account_id": "acct-ready",
                                "trade_date": "2026-08-26",
                                "cost_ledger": {"status": "calculated", "persisted": True},
                                "economic_nav": {
                                    "publication": "created",
                                    "status": "provisional",
                                    "persisted": True,
                                    "valuation": {"price_source": CANONICAL_PRICE_SOURCE},
                                    "nav": client.navs["acct-ready"][0],
                                },
                            },
                            {
                                "account_id": "acct-empty",
                                "trade_date": "2026-08-26",
                                "cost_ledger": {"status": "calculated"},
                                "economic_nav": {"status": "blocked", "persisted": False},
                            },
                        ],
                    }
                ),
                stderr="",
            )

        def quality_runner(quality_options, **_kwargs):
            self.assertEqual(quality_options.account_ids, ("acct-ready", "acct-empty"))
            return {
                "ok": True,
                "finished_at": "2026-08-26T16:36:00+08:00",
                "performance_summary": {
                    "accounts": 2,
                    "ready": 1,
                    "attention": 0,
                    "blocked": 0,
                    "not_applicable": 1,
                    "published": 1,
                    "preview_only": 0,
                },
                "performance_ready_accounts": ["acct-ready"],
                "performance_attention_accounts": [],
                "performance_blocked_accounts": [],
                "performance_not_applicable_accounts": ["acct-empty"],
                "performance_published_accounts": ["acct-ready"],
                "performance_preview_only_accounts": [],
                "warnings": [],
                "errors": [],
            }

        report = run_canonical_performance(
            options,
            client=client,
            trading_day=trading_day(),
            watermark_loader=lambda _base, _timeout: watermark(),
            command_runner=run_command,
            quality_runner=quality_runner,
        )

        self.assertTrue(report["ok"])
        self.assertTrue(report["canonical_completed"])
        self.assertEqual(report["selected_account_ids"], ["acct-ready", "acct-empty"])
        self.assertEqual(report["post_close_scope"]["deferred_account_ids"], ["disabled", "no-close"])
        self.assertEqual(report["post_close_scope"]["report_sha256"], hashlib.sha256(self.daily.read_bytes()).hexdigest())
        self.assertEqual(report["post_close_scope"]["run_id"], "daily-1")
        self.assertEqual(report["canonical_verified_accounts"], ["acct-ready"])
        self.assertEqual(report["relayctl_sha256"], self.digest)
        self.assertEqual(client.recorded_jobs[0]["report"]["relayctl_sha256"], self.digest)
        self.assertEqual(report["publication_summary"]["created"], 1)
        self.assertEqual(report["performance_blocked_accounts"], [])
        self.assertEqual(report["comparison_summary"]["compared_accounts"], 1)
        self.assertEqual(report["comparison_summary"]["max_abs_close_economic_nav_delta"], 1)
        comparison = report["nav_version_comparisons"][0]
        self.assertEqual(comparison["previous"]["price_source"], "meridian_level1_pre_close_and_last")
        self.assertEqual(comparison["canonical"]["price_source"], CANONICAL_PRICE_SOURCE)
        self.assertEqual(client.recorded_jobs[0]["job_name"], "performance_daily")
        self.assertEqual(client.recorded_jobs[0]["trigger"], "meridian_canonical_ready")

        client.job_runs = [{"job_name": "performance_canonical", "target_trade_date": "20260826",
                            "status": "succeeded", "report": report, "run_id": report["run_id"]}]
        client.recorded_jobs.clear()
        reused = run_canonical_performance(options, client=client, trading_day=trading_day(),
                                           watermark_loader=lambda *_: self.fail("reopened a terminal poll"))
        self.assertTrue(reused["canonical_completed"])
        self.assertEqual(reused["completed_run_id"], report["run_id"])
        self.daily.write_text(self.daily.read_text() + "\n")
        changed = self.assert_no_rebuild(client, options)
        self.assertTrue(changed["poll_finished"])

    def test_account_block_stops_poll_without_claiming_canonical_success(self) -> None:
        client = FakeClient()
        blocked_nav = nav(
            "acct-ready",
            version=2,
            close=1001,
            price_source=CANONICAL_PRICE_SOURCE,
            fallback=False,
        )
        blocked_nav["status"] = "blocked"
        blocked_nav["quality_flags"] = ["previous_economic_nav_gap"]
        client.navs["acct-ready"] = [blocked_nav]

        def quality_runner(*_args, **_kwargs):
            return {
                "ok": True,
                "finished_at": "2026-08-26T17:10:00+08:00",
                "performance_summary": {
                    "accounts": 1,
                    "ready": 0,
                    "attention": 0,
                    "blocked": 1,
                    "not_applicable": 0,
                    "published": 0,
                    "preview_only": 0,
                },
                "performance_ready_accounts": [],
                "performance_attention_accounts": [],
                "performance_blocked_accounts": ["acct-ready"],
                "performance_not_applicable_accounts": [],
                "performance_published_accounts": [],
                "performance_preview_only_accounts": [],
                "warnings": ["daily performance has account-level attention or blocked results"],
                "errors": [],
            }

        report = run_canonical_performance(
            JobOptions(
                job_name="performance_canonical",
                target_date="20260826",
                account_ids=("acct-ready",),
            ),
            client=client,
            trading_day=trading_day(),
            watermark_loader=lambda _base, _timeout: watermark(),
            quality_runner=quality_runner,
        )

        self.assertTrue(report["ok"])
        self.assertFalse(report["canonical_completed"])
        self.assertTrue(report["poll_finished"])
        self.assertEqual(report["canonical_unverified_accounts"], ["acct-ready"])
        self.assertTrue(report["completed_with_account_issues"])
        self.assertEqual(report["rebuild_account_ids"], [])
        self.assertEqual(report["performance_blocked_accounts"], ["acct-ready"])
        self.assertIn("account performance remains blocked", report["warnings"][0])

    def test_no_rebuild_if_job_history_is_incomplete_or_does_not_match(self) -> None:
        for run in ({}, {"job_name": "performance_daily", "run_id": "daily", "target_trade_date": "20260826",
                         "status": "succeeded", "report": {"ok": True}}):
            client = FakeClient()
            client.job_runs = [run]
            report = run_canonical_performance(
                JobOptions(job_name="performance_canonical"), client=client, trading_day=trading_day(),
                watermark_loader=lambda *_: watermark(), command_runner=lambda *a, **kw: self.fail("unexpected write"),
            )
            self.assertFalse(report["ok"])
            self.assertNotIn("rebuild_account_ids", report)
            self.assertNotIn("run_id", report)

    def test_existing_versions_outside_explicit_fallback_are_not_rebuilt(self) -> None:
        for source, status, fallback, verified in (
            (CANONICAL_PRICE_SOURCE, "provisional", False, True),
            ("unrecognized", "provisional", True, False),
            ("meridian_level1_pre_close_and_last", "provisional", False, False),
            ("meridian_level1_pre_close_and_last", "finalized", True, False),
        ):
            with self.subTest(source=source, status=status):
                client = FakeClient()
                row = nav("acct-ready", version=1, close=1000, price_source=source, fallback=fallback)
                row["status"] = status
                client.navs["acct-ready"] = [row]
                report = run_canonical_performance(
                    JobOptions(job_name="performance_canonical", account_ids=("acct-ready",)),
                    client=client, trading_day=trading_day(), watermark_loader=lambda *_: watermark(),
                    command_runner=lambda *a, **kw: self.fail("unapproved revision"),
                    quality_runner=lambda *a, **k: {"ok": True, "performance_ready_accounts": ["acct-ready"]},
                )
                self.assertEqual(report["rebuild_account_ids"], [])
                self.assertEqual(report["publication_summary"]["existing"], 1)
                self.assertEqual(report["canonical_completed"], verified)
                self.assertTrue(report["poll_finished"])

    def test_no_automatic_write_on_different_legacy_or_failed_terminal_poll(self) -> None:
        for previous in (
            {"canonical_completed": True},
            {"poll_finished": True, "canonical_completed": True, "selected_account_ids": ["other"]},
            {"poll_finished": True, "canonical_completed": False, "selected_account_ids": ["acct-ready"]},
            {"poll_finished": True, "canonical_completed": True, "ok": True, "selected_account_ids": ["acct-ready"],
             "canonical_verified_accounts": ["other"]},
        ):
            with self.subTest(previous=previous):
                client = FakeClient()
                client.job_runs = [{"job_name": "performance_canonical", "target_trade_date": "20260826", "status": "succeeded",
                                    "report": previous, "run_id": "prior"}]
                report = run_canonical_performance(
                    JobOptions(job_name="performance_canonical", account_ids=("acct-ready",)),
                    client=client, trading_day=trading_day(),
                    watermark_loader=lambda *_: watermark(), command_runner=lambda *a, **kw: self.fail("unexpected write"),
                )
                self.assertFalse(report["ok"])
                self.assertFalse(report["canonical_completed"])
                self.assertTrue(report["poll_finished"])
                self.assertNotIn("run_id", report)
                self.assertEqual(report["completed_run_id"], "prior")
                self.assertIn("prior canonical", report["errors"][0])

    def test_receipts_must_cover_exact_batch_and_current_version(self) -> None:
        for case in ("missing", "duplicate", "date", "version", "account", "cost", "readback"):
            with self.subTest(case=case):
                client = FakeClient()
                account = "acct-ready"

                def run_command(command, **kwargs):
                    row = nav(account, version=2, close=1001, price_source=CANONICAL_PRICE_SOURCE, fallback=False)
                    client.navs[account] = [row, row] if case == "readback" else [row]
                    receipt = {**row, "version": 3 if case == "version" else 2}
                    item = {
                        "account_id": account if case != "account" else "other", "trade_date": "20260826",
                        "cost_ledger": {"status": "calculated", "persisted": case != "cost"},
                        "economic_nav": {"persisted": True, "status": "provisional", "nav": receipt, "publication": "created"},
                    }
                    response = {"date_from": "20260826", "date_to": "20260825" if case == "date" else "20260826",
                                "persist": True, "items": [] if case == "missing" else [item, item] if case == "duplicate" else [item]}
                    return subprocess.CompletedProcess(command, 0, stdout=json.dumps(response))

                report = run_canonical_performance(
                    JobOptions(job_name="performance_canonical", account_ids=(account,)),
                    client=client, trading_day=trading_day(), watermark_loader=lambda *_: watermark(),
                    command_runner=run_command,
                    quality_runner=lambda *a, **k: {"ok": True, "performance_ready_accounts": [account]},
                )
                self.assertFalse(report["ok"])
                self.assertTrue(report["poll_finished"])
                self.assertFalse(report["canonical_completed"])
                self.assertEqual(report["canonical_unverified_accounts"], [account])
                self.assertEqual(report["publication_summary"]["created"], 0)
                self.assertEqual(report["performance_published_accounts"], [] if case == "readback" else [account])

    def test_skips_rebuild_when_completed_job_is_already_persisted(self) -> None:
        client = FakeClient()
        client.job_runs = [
            {
                "run_id": "performance_canonical-existing",
                "job_name": "performance_canonical",
                "target_trade_date": "2026-08-26",
                "status": "succeeded",
                "report": {
                    "ok": True, "canonical_completed": True, "poll_finished": True,
                    "selected_account_ids": ["acct-empty", "acct-ready"],
                    "canonical_verified_accounts": ["acct-ready"],
                    "performance_not_applicable_accounts": ["acct-empty"],
                },
            }
        ]

        report = run_canonical_performance(
            JobOptions(job_name="performance_canonical", target_date="20260826"),
            client=client,
            trading_day=trading_day(),
            watermark_loader=lambda _base, _timeout: watermark(),
            command_runner=lambda *a, **kw: self.fail("prior completion must not invoke CLI"),
        )

        self.assertTrue(report["canonical_completed"])
        self.assertTrue(report["skipped"])
        self.assertEqual(report["completed_run_id"], "performance_canonical-existing")
        self.assertNotIn("result", report["previous_run_query"])


if __name__ == "__main__":
    unittest.main()
