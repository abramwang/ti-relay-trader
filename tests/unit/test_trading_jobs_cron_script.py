from __future__ import annotations

import hashlib
import os
from pathlib import Path
import stat
import subprocess
import tempfile
import textwrap
import unittest


ROOT = Path(__file__).resolve().parents[2]
SCRIPT = ROOT / "scripts" / "trading-jobs-cron.sh"


class TradingJobsCronScriptTest(unittest.TestCase):
    def test_installs_canonical_polling_after_meridian_parent_window(self) -> None:
        with tempfile.TemporaryDirectory() as temp_dir:
            temp = Path(temp_dir)
            program = temp / "relayctl"
            program.write_bytes(b"#!/bin/sh\nexit 1\n")
            program.chmod(0o700)
            digest = hashlib.sha256(program.read_bytes()).hexdigest()
            crontab_file = temp / "crontab.txt"
            fake_crontab = temp / "crontab"
            fake_crontab.write_text(
                textwrap.dedent(
                    """\
                    #!/usr/bin/env bash
                    set -euo pipefail
                    if [[ "${1:-}" == "-l" ]]; then
                      if [[ "${FAIL_READ:-}" == yes ]]; then exit 1; fi
                      [[ -f "$FAKE_CRONTAB_FILE" ]] && cat "$FAKE_CRONTAB_FILE"
                      if [[ "${RACE_PLAN:-}" == yes ]]; then echo '# updated elsewhere' >> "$FAKE_CRONTAB_FILE"; fi
                      exit 0
                    fi
                    if [[ -n "${1:-}" ]]; then
                      cat "$1" > "$FAKE_CRONTAB_FILE.next"
                    else
                      cat > "$FAKE_CRONTAB_FILE.next"
                    fi
                    mv "$FAKE_CRONTAB_FILE.next" "$FAKE_CRONTAB_FILE"
                    """
                ),
                encoding="utf-8",
            )
            fake_crontab.chmod(fake_crontab.stat().st_mode | stat.S_IXUSR)
            env = {
                **os.environ,
                "PATH": f"{temp}:{os.environ['PATH']}",
                "FAKE_CRONTAB_FILE": str(crontab_file),
                "RELAYCTL_BIN": str(program),
                "RELAYCTL_SHA256": digest,
                "RELAY_CRON_LOG_DIR": str(temp / "logs"),
            }
            env.pop("RELAY_PERFORMANCE_ACCOUNT_IDS", None)
            unrelated = "# unrelated job\n5 2 * * * /bin/true\n"
            crontab_file.write_text(unrelated, encoding="utf-8")
            for bad in ({"RELAYCTL_BIN": "/tmp/example%invalid"}, {"FAIL_READ": "yes"}, {"RELAYCTL_SHA256": ""},
                        {"RELAYCTL_SHA256": "0" * 64}):
                refused = subprocess.run([str(SCRIPT), "install"], cwd=ROOT, env={**env, **bad},
                                         capture_output=True, text=True)
                self.assertNotEqual(refused.returncode, 0)
                self.assertEqual(crontab_file.read_text(), unrelated)

            result = subprocess.run(
                [str(SCRIPT), "install"],
                cwd=ROOT,
                env=env,
                check=False,
                capture_output=True,
                text=True,
            )

            self.assertEqual(result.returncode, 0, result.stderr)
            installed = crontab_file.read_text(encoding="utf-8")
            pin = f"env RELAYCTL_BIN={program} RELAYCTL_SHA256={digest} flock"
            self.assertEqual(installed.count(pin), 4)
            for line in installed.splitlines():
                if "run-post-close-pipeline.sh" in line or "run-canonical-performance.sh" in line:
                    self.assertIn(pin, line)
            self.assertIn("10,20,30,40,50 17 * * 1-5", installed)
            self.assertIn("*/10 18 * * 1-5", installed)
            self.assertIn("0,10 19 * * 1-5", installed)
            self.assertIn(
                "RELAY_PERFORMANCE_ACCOUNT_IDS=307000051387,307000051388,314000046830,314000045768\n",
                installed,
            )
            self.assertNotIn("40,50 16 * * 1-5", installed)
            self.assertTrue(installed.startswith(unrelated))
            self.assertIn("1 9 * * 1-5", installed)
            self.assertIn("1 15 * * 1-5", installed)
            self.assertNotIn("501000114077", installed)
            self.assertNotIn("307000051389", installed)

            def invoke(action, **overrides):
                return subprocess.run([str(SCRIPT), action], cwd=ROOT, env={**env, **overrides},
                                      capture_output=True, text=True)

            old = installed.replace(pin, "flock")
            crontab_file.write_text(old)
            checked = invoke("check-release")
            self.assertEqual(checked.returncode, 0, checked.stderr)
            self.assertEqual(crontab_file.read_text(), old)
            self.assertNotEqual(invoke("pin-release", RELAY_PERFORMANCE_ACCOUNT_IDS="changed").returncode, 0)
            self.assertEqual(crontab_file.read_text(), old)
            drift = old.replace("1 15 *", "5 15 *")
            crontab_file.write_text(drift)
            self.assertNotEqual(invoke("check-release").returncode, 0)
            self.assertNotEqual(invoke("pin-release").returncode, 0)
            self.assertEqual(crontab_file.read_text(), drift)
            crontab_file.write_text(old)
            self.assertNotEqual(invoke("pin-release", RACE_PLAN="yes").returncode, 0)
            self.assertTrue(crontab_file.read_text().startswith(old + "# updated elsewhere"))
            crontab_file.write_text(old)
            applied = invoke("pin-release")
            self.assertEqual(applied.returncode, 0, applied.stderr)
            self.assertEqual(crontab_file.read_text(), installed)

            following = "TZ=UTC\n17 2 * * * /bin/true\n"
            installed += following
            crontab_file.write_text(installed, encoding="utf-8")

            repeated = subprocess.run([str(SCRIPT), "install"], cwd=ROOT, env=env, capture_output=True, text=True)
            self.assertEqual(repeated.returncode, 0, repeated.stderr)
            self.assertEqual(crontab_file.read_text(encoding="utf-8"), installed)
            env["RELAY_PERFORMANCE_ACCOUNT_IDS"] = "custom-account"
            overridden = subprocess.run([str(SCRIPT), "install"], cwd=ROOT, env=env, capture_output=True, text=True)
            self.assertEqual(overridden.returncode, 0, overridden.stderr)
            updated = crontab_file.read_text(encoding="utf-8")
            self.assertTrue(updated.startswith(unrelated))
            self.assertIn("RELAY_PERFORMANCE_ACCOUNT_IDS=custom-account\n", updated)
            self.assertNotIn("314000045768", updated)
            self.assertTrue(updated.endswith(following))

            invalid = updated + "# RELAY_TRADER_CRON_BEGIN\n"
            crontab_file.write_text(invalid, encoding="utf-8")
            refused = subprocess.run([str(SCRIPT), "install"], cwd=ROOT, env=env, capture_output=True, text=True)
            self.assertNotEqual(refused.returncode, 0)
            self.assertEqual(crontab_file.read_text(encoding="utf-8"), invalid)


if __name__ == "__main__":
    unittest.main()
