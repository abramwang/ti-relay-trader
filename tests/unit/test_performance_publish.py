import unittest
from contextlib import redirect_stderr
from copy import deepcopy
from io import StringIO
from unittest.mock import Mock, patch

from relay.jobs.performance_publish import main, publish_group, record_report
from relay_sdk import RelayError

from tests.unit.test_performance_plan import preview, selection


class GroupedPublicationTest(unittest.TestCase):
    def setUp(self):
        self.client = Mock()
        self.options = {"expected_scopes": {"a": "a" * 64, "b": "b" * 64}}
        self.approvals = {"a": "1" * 64, "b": "1" * 64}
        self.before = selection("preview_candidate", "preview_candidate")
        self.before.update(open_run_id="open", capture_run_id="capture", close_run_id="close")
        self.after = deepcopy(self.before)
        self.receipts = []
        for i, row in enumerate(self.after["plan"]["accounts"]):
            keys = dict(performance_nav_pk=i + 5, version=1, reconciliation_id="id" + str(i), cost_rows=0)
            row.update(status="existing_grouped", formula_version="v1", nav_status="provisional",
                       recorded_preview_sha256="1" * 64, **keys)
            self.receipts.append(dict(preview(self.before, i), publication="created", cost_status="calculated", **keys))
        self.client.preview_securities_performance.side_effect = [preview(self.before, i) for i in range(2)]

    def publish(self, writes, after=None):
        self.client.plan_securities_performance.side_effect = [self.before, self.after if after is None else after]
        self.client.publish_securities_performance.side_effect = writes
        return publish_group(self.client, self.options, self.approvals)

    def test_success_requires_independent_version_and_cost_match(self):
        self.receipts[1]["publication"] = "reused"
        result = self.publish(self.receipts)
        self.assertTrue(result["ok"])
        self.assertEqual(result["publication_summary"], {"published": 2, "created": 1, "reused": 1, "write_unknown": 0})
        for call, account in zip(self.client.publish_securities_performance.call_args_list, "ab"):
            self.assertEqual(call.kwargs["expected_scope_sha256"], account * 64)
            self.assertEqual(call.kwargs["account_ids"], list("abcdef"))
            self.assertEqual(call.kwargs["expected_preview_sha256"], self.approvals[account])
        self.client.record_job_run.assert_not_called()

    def test_timeout_stops_later_writes_without_claiming_observed_version(self):
        self.after["plan"]["accounts"][1] = self.before["plan"]["accounts"][1]
        result = self.publish([TimeoutError("private response")])
        self.assertFalse(result["ok"])
        self.assertEqual(self.client.publish_securities_performance.call_count, 1)
        self.assertEqual(result["performance_published_accounts"], ["a"])
        self.assertEqual(result["performance_publication_issue_accounts"], ["a", "b"])
        a, b = result["performance_publications"]
        self.assertEqual(a["write_status"], "unknown")
        self.assertEqual(b["reason"], "previous_write_unconfirmed")
        self.assertNotIn("private response", str(result))

    def test_different_receipt_and_current_identity_not_verified(self):
        self.after["plan"]["accounts"][1]["performance_nav_pk"] = 999
        result = self.publish(self.receipts)
        self.assertEqual(result["performance_publication_issue_accounts"], ["b"])
        self.assertEqual(result["performance_publications"][1]["write_status"], "unverified")

    def test_changed_digest_skipped_and_existing_not_resubmitted(self):
        self.approvals["b"] = "2" * 64
        self.before["plan"]["accounts"][1] = self.after["plan"]["accounts"][1]
        self.approvals["a"] = "3" * 64
        result = self.publish([])
        self.client.publish_securities_performance.assert_not_called()
        self.assertEqual(result["performance_published_accounts"], [])
        self.assertFalse(result["ok"])

    def test_refusal_is_not_a_timeout_and_report_failure_cannot_trigger_writes(self):
        result = self.publish([RelayError("conflict", status_code=409), self.receipts[1]])
        self.assertEqual(result["performance_publications"][0]["write_status"], "not_written")
        self.assertEqual(result["performance_publications"][1]["write_status"], "created")
        self.client.record_job_run.side_effect = TimeoutError()
        self.assertEqual(record_report(self.client, result), "unknown")
        self.assertEqual(self.client.record_job_run.call_count, 1)
        self.assertEqual(self.client.publish_securities_performance.call_count, 2)

    def test_missing_readback_cannot_confirm_any_writes(self):
        result = self.publish(self.receipts, after=RelayError("invalid"))
        self.assertFalse(result["ok"])
        self.assertEqual(result["publication_summary"]["unknown"], 2)
        self.assertEqual(result["performance_published_accounts"], [])

    @patch("relay.jobs.performance_plan.RelayClient")
    def test_command_requires_explicit_execution_and_exact_approvals(self, client):
        args = ["--base-url", "http://127.0.0.1:19092", "--trade-date", "20261210", "--snapshot-account-id", "a",
                "--scope", "a=" + "a" * 64, "--open-run-id", "open", "--capture-run-id", "capture", "--close-run-id", "close"]
        approval = ["--approve-preview", "b=" + "0" * 64]
        with redirect_stderr(StringIO()):
            for extra in (approval, ["--execute"], approval + approval + ["--execute"]):
                with self.assertRaises(SystemExit):
                    main(args + extra)
            self.assertEqual(main(args + approval + ["--execute"]), 1)
        self.assertFalse(client.return_value.method_calls)
