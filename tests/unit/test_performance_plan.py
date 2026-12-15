import json
import unittest
from contextlib import redirect_stderr, redirect_stdout
from io import StringIO
from unittest.mock import patch

from relay.jobs.performance_plan import main
from relay_sdk import RelayError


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
