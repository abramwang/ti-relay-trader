import json
import unittest
from copy import deepcopy
from contextlib import redirect_stderr, redirect_stdout
from io import StringIO
from unittest.mock import patch

from relay.jobs.performance_plan import main, preview_accounts
from relay_sdk import RelayError


def selection(*statuses):
    rows, scopes = [], []
    for account, status in zip("abcdef", statuses):
        rows.append(dict(account_id=account, status=status, inputs=dict(baseline_id="pb-" + account * 64,
                                                                       open_run_id="open")))
        scopes.append(dict(account_id=account, scope_sha256=account * 64))
    return dict(plan=dict(accounts=rows), account_scopes=scopes, trade_date="2026-12-10",
                snapshot_account_ids=list("abcdef"), read_only=True, execution_enabled=False)


def preview(result, i=0):
    return dict(scope=result["account_scopes"][i], inputs=result["plan"]["accounts"][i]["inputs"],
                status="preview", preview_sha256="1" * 64, cost_ledger=dict(status="calculated", positions=[]),
                economic_nav=dict(status="provisional", formula_version="v1", nav=dict(formula_version="v1")))


class PerformancePlanTest(unittest.TestCase):
    args = [
        "--base-url", "http://127.0.0.1:19092", "--trade-date", "20261210",
        "--snapshot-account-id", "a", "--snapshot-account-id", "b", "--scope", "a=" + "a" * 64,
        "--open-run-id", "open", "--capture-run-id", "capture", "--close-run-id", "close",
    ]

    @patch("relay.jobs.performance_plan.RelayClient")
    def test_only_reads_explicit_subset(self, client):
        inspect = client.return_value.plan_securities_performance
        for status, code in (("preview_candidate", 0), ("existing_grouped", 0), ("review_required", 2)):
            with self.subTest(status=status), redirect_stdout(StringIO()) as out:
                inspect.return_value = {"plan": {"accounts": [{"account_id": "a", "status": status}]}}
                self.assertEqual(main(self.args), code)
                self.assertEqual(json.loads(out.getvalue())["counts"][status], 1)
                inspect.assert_called_once_with(
                    snapshot_account_ids=["a", "b"], expected_scopes={"a": "a" * 64}, trade_date="20261210",
                    open_run_id="open", capture_run_id="capture", close_run_id="close",
                )
                self.assertEqual(len(client.return_value.method_calls), 1)
                client.reset_mock()

    @patch("relay.jobs.performance_plan.RelayClient")
    def test_preview_skips_non_candidates_and_isolates_failures(self, client):
        data = selection("review_required", "preview_candidate", "existing_grouped", "preview_candidate", "preview_candidate")
        data["plan"]["accounts"][0]["reason"] = "open_not_published"
        blocked = preview(data, 3)
        blocked.update(status="blocked", cost_ledger=dict(status="blocked", quality_flags=["missing_inception"]))
        api = client.return_value
        api.plan_securities_performance.return_value = data
        api.preview_securities_performance.side_effect = [TimeoutError("private"), blocked, preview(data, 4)]
        with redirect_stdout(StringIO()) as out:
            self.assertEqual(main(self.args + ["--preview"]), 2)
        rows = json.loads(out.getvalue())["previews"]
        self.assertEqual([r["status"] for r in rows], ["review_required", "preview_error", "existing_grouped", "blocked", "preview"])
        self.assertNotIn("private", out.getvalue())
        self.assertEqual(rows[0]["reason"], "open_not_published")
        self.assertEqual(rows[3]["quality_flags"], ["missing_inception"])
        self.assertEqual([r["account_id"] for r in rows if "preview_sha256" in r], ["e"])
        self.assertEqual([c.kwargs["account_id"] for c in api.preview_securities_performance.call_args_list], list("bde"))
        self.assertEqual(len(api.method_calls), 4)

    @patch("relay.jobs.performance_plan.RelayClient")
    def test_preview_requires_original_plan_evidence(self, client):
        data = selection("preview_candidate")
        for field, value in (("inputs", {"open_run_id": "wrong"}), ("scope", {}), ("preview_sha256", None),
                             ("economic_nav", dict(formula_version="v2", nav=dict(formula_version="v1")))):
            changed = deepcopy(preview(data))
            changed[field] = value
            client.preview_securities_performance.return_value = changed
            row = preview_accounts(client, data)[0]
            self.assertEqual(row["status"], "preview_error")
            self.assertNotIn("preview_sha256", row)

    @patch("relay.jobs.performance_plan.RelayClient")
    def test_invalid_options_cannot_fall_back_or_write(self, client):
        for extra in (["--persist"], ["--scope", "a=" + "b" * 64], ["--scope", "bad"],
                      ["--base-url", "http://example.invalid:9092"], ["--base-url", "http://127.0.0.1:9092/path"]):
            with self.subTest(extra=extra), redirect_stderr(StringIO()), self.assertRaises(SystemExit):
                main(self.args + extra)
        client.assert_not_called()

    @patch("relay.jobs.performance_plan.RelayClient")
    def test_api_failure_not_retried_or_exposed(self, client):
        inspect = client.return_value.plan_securities_performance
        inspect.side_effect = RelayError("private information", code="CONFLICT")
        with redirect_stdout(StringIO()) as out, redirect_stderr(StringIO()) as err:
            self.assertEqual(main(self.args), 1)
        self.assertEqual(out.getvalue(), "")
        self.assertEqual(json.loads(err.getvalue()), {"error": "CONFLICT", "read_only": True})
        self.assertEqual(inspect.call_count, 1)
