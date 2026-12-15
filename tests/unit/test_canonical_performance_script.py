from __future__ import annotations

import json
import os
from pathlib import Path
import stat
import subprocess
import tempfile
import textwrap
import unittest


ROOT = Path(__file__).resolve().parents[2]
SCRIPT = ROOT / "scripts" / "run-canonical-performance.sh"


class CanonicalPerformanceScriptTest(unittest.TestCase):
    def run_script(self, *, complete: bool, temp: Path, mode: str = "", accounts: str = "acct-1,acct-2") -> subprocess.CompletedProcess[str]:
        fake_python = temp / "python"
        if not fake_python.exists():
            fake_python.write_text(
                textwrap.dedent(
                    """\
                    #!/usr/bin/python3
                    import json
                    import os
                    from pathlib import Path
                    import sys

                    calls = Path(os.environ["CANONICAL_CALLS"])
                    with calls.open("a", encoding="utf-8") as handle:
                        handle.write(" ".join(sys.argv[1:]) + "\\n")
                    if len(sys.argv) > 1 and sys.argv[1] == "-":
                        sys.argv = sys.argv[1:]
                        exec(compile(sys.stdin.read(), "<stdin>", "exec"), {"__name__": "__main__"})
                        sys.exit(0)
                    output = Path(sys.argv[sys.argv.index("--output") + 1])
                    mode = os.environ["MODE"]
                    if mode == "crash":
                        sys.exit(1)
                    output.parent.mkdir(parents=True, exist_ok=True)
                    output.write_text(json.dumps({
                        "ok": True,
                        "trading_day": {"target_trade_date": "20260826", "is_trading_day": True},
                        "selected_account_ids": ["acct-1", "acct-2"],
                        "poll_finished": mode == "review" or os.environ["CANONICAL_COMPLETE"] == "true",
                        "completed_with_account_issues": mode == "review",
                        "canonical_completed": os.environ["CANONICAL_COMPLETE"] == "true",
                    }), encoding="utf-8")
                    """
                ),
                encoding="utf-8",
            )
            fake_python.chmod(fake_python.stat().st_mode | stat.S_IXUSR)
        env = {
            **os.environ,
            "RELAY_PYTHON_BIN": str(fake_python),
            "RELAY_JOB_REPORT_DIR": str(temp / "reports"),
            "RELAY_JOB_STATE_DIR": str(temp / "state"),
            "RELAY_PERFORMANCE_ACCOUNT_IDS": accounts,
            "MODE": mode,
            "RELAY_TARGET_DATE": "20260826",
            "CANONICAL_COMPLETE": "true" if complete else "false",
            "CANONICAL_CALLS": str(temp / "calls.log"),
        }
        return subprocess.run(
            [str(SCRIPT)],
            cwd=ROOT,
            env=env,
            check=False,
            capture_output=True,
            text=True,
        )

    def test_waiting_run_does_not_create_completion_marker(self) -> None:
        with tempfile.TemporaryDirectory() as temp_dir:
            temp = Path(temp_dir)
            result = self.run_script(complete=False, temp=temp)
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertFalse((temp / "state" / "performance-canonical-20260826.done").exists())

    def test_completed_run_creates_marker_and_suppresses_retries(self) -> None:
        with tempfile.TemporaryDirectory() as temp_dir:
            temp = Path(temp_dir)
            first = self.run_script(complete=True, temp=temp)
            self.assertEqual(first.returncode, 0, first.stderr)
            marker = temp / "state" / "performance-canonical-20260826.done"
            self.assertTrue(marker.exists())
            calls_before = (temp / "calls.log").read_text(encoding="utf-8").splitlines()

            second = self.run_script(complete=True, temp=temp)
            self.assertEqual(second.returncode, 0, second.stderr)
            calls_after = (temp / "calls.log").read_text(encoding="utf-8").splitlines()
            self.assertEqual(calls_after, calls_before)
            self.assertIn("already completed", second.stdout)
            changed = self.run_script(complete=True, temp=temp, accounts="acct-1")
            self.assertEqual(changed.returncode, 2)
            self.assertIn("scope differs", changed.stderr)

    def test_account_issues_stop_automatic_poll_without_success_marker(self) -> None:
        with tempfile.TemporaryDirectory() as folder:
            temp = Path(folder)
            result = self.run_script(complete=False, temp=temp, mode="review")
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertFalse((temp / "state/performance-canonical-20260826.done").exists())
            before = (temp / "calls.log").read_bytes()
            second = self.run_script(complete=True, temp=temp, accounts="acct-2,acct-1")
            self.assertIn("review required", second.stderr)
            self.assertEqual(before, (temp / "calls.log").read_bytes())

    def test_no_fresh_report_never_consumes_stale_success(self) -> None:
        with tempfile.TemporaryDirectory() as folder:
            temp = Path(folder)
            (temp / "reports").mkdir()
            stale = temp / "reports/performance_canonical.json"
            stale.write_text('{"canonical_completed":true}', encoding="utf-8")
            result = self.run_script(complete=False, temp=temp, mode="crash")
            self.assertNotEqual(result.returncode, 0)
            self.assertTrue((temp / "state/performance-canonical-20260826.review").exists())
            self.assertFalse((temp / "state/performance-canonical-20260826.done").exists())
            self.assertTrue(json.loads(stale.read_text())["canonical_completed"])


if __name__ == "__main__":
    unittest.main()
