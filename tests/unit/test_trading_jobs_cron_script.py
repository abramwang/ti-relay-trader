from __future__ import annotations

import hashlib
import os
from pathlib import Path
import stat
import subprocess
import tempfile
import textwrap
import unittest

from tests.unit.test_trading_job_release import LAUNCHER, source_fixture


ROOT = Path(__file__).resolve().parents[2]
SCRIPT = ROOT / "scripts" / "trading-jobs-cron.sh"


class TradingJobsCronScriptTest(unittest.TestCase):
    def test_job_pins_upgrade_as_one_without_changing_the_schedule(self):
        with tempfile.TemporaryDirectory() as directory:
            temp = Path(directory).resolve()
            source = temp / "source"
            revision = source_fixture(source)
            release = temp / "release"
            result = subprocess.check_output(
                ["/usr/bin/python3", "-I", "-S", source / LAUNCHER, "build", revision, release],
                text=True, env={"PATH": os.defpath},
            )
            sha = result.strip().split("sha256=")[1]
            pins = {"RELAY_JOB_DIR": str(release), "RELAY_JOB_SHA256": sha}
            program = temp / "relayctl"
            program.write_text("#!/bin/sh\nexit 1\n")
            program.chmod(0o700)
            plan = temp / "plan"
            before, after = "# unrelated\n", "TZ=UTC\n17 2 * * * /bin/true\n"
            plan.write_text(before)
            crontab = temp / "crontab"
            crontab.write_text(
                '#!/bin/sh\nset -eu\n'
                'if [ "$1" = "-l" ]; then cat "$PLAN"; exit 0; fi\n'
                'cp "$1" "$PLAN"\n'
                'if [ "${CHANGE_AFTER_WRITE:-}" = yes ]; then echo changed >> "$PLAN"; fi\n'
            )
            crontab.chmod(0o700)
            env = {
                "PATH": f"{temp}:{os.defpath}", "PLAN": str(plan),
                "RELAYCTL_BIN": str(program), "RELAYCTL_SHA256": hashlib.sha256(program.read_bytes()).hexdigest(),
                "RELAY_PERFORMANCE_ACCOUNT_IDS": "fixture", "RELAY_CRON_LOG_DIR": str(temp / "logs"),
            }

            def invoke(action, ok=True, **extra):
                result = subprocess.run([SCRIPT, action], env={**env, **extra}, capture_output=True, text=True)
                self.assertEqual(result.returncode == 0, ok, result.stderr)
                return result

            invoke("install")
            legacy = plan.read_text() + after
            plan.write_text(legacy)
            for bad in ({"RELAY_JOB_DIR": str(release)}, {"RELAY_JOB_SHA256": sha},
                        {**pins, "RELAY_JOB_DIR": str(release) + "%bad"}, {**pins, "RELAY_JOB_SHA256": "0" * 64}):
                invoke("pin-release", False, **bad)
                self.assertEqual(plan.read_text(), legacy)

            invoke("check-release", **pins)
            self.assertEqual(plan.read_text(), legacy)
            invoke("pin-release", **pins)
            runner = f"/usr/bin/python3 -I -S {release / LAUNCHER} run {sha}"
            expected = (legacy.replace("python3 -m relay.jobs.pre_open_init", runner + " pre-open")
                        .replace("$RELAY_HOME/scripts/run-post-close-pipeline.sh", runner + " post-close")
                        .replace("$RELAY_HOME/scripts/run-canonical-performance.sh", runner + " canonical"))
            self.assertEqual(plan.read_text(), expected)
            self.assertEqual(expected.count(runner), 5)
            for action in ("install", "check-release", "pin-release"):
                invoke(action, False)
                self.assertEqual(plan.read_text(), expected)
            for drift in (
                expected.replace(sha, "0" * 64, 1),
                expected.replace(runner + " pre-open", "python3 -m relay.jobs.pre_open_init"),
                expected.replace(runner + " post-close", runner + " canonical"),
                expected.replace("1 15 *", "2 15 *"),
                expected.replace("--persist", "--dry-run"),
            ):
                plan.write_text(drift)
                invoke("pin-release", False, **pins)
                self.assertEqual(plan.read_text(), drift)

            plan.write_text(expected)
            other = temp / "other"
            subprocess.check_call(["/usr/bin/python3", "-I", "-S", source / LAUNCHER, "build", revision, other],
                                  env={"PATH": os.defpath}, stdout=subprocess.DEVNULL)
            invoke("pin-release", **{**pins, "RELAY_JOB_DIR": str(other)})
            self.assertEqual(plan.read_text(), expected.replace(str(release), str(other)))
            invoke("pin-release", **pins)
            self.assertEqual(plan.read_text(), expected)
            failed = invoke("pin-release", False, **pins, CHANGE_AFTER_WRITE="yes")
            self.assertIn("installed plan differs", failed.stderr)

            plan.write_text(expected)
            catalog = temp / "catalog.yaml"
            catalog.touch()
            snapshot_program = temp / "snapshot-relayctl"
            snapshot_program.write_text("#!/bin/sh\nexit 2\n")
            snapshot_program.chmod(0o700)
            snapshot_digest = hashlib.sha256(snapshot_program.read_bytes()).hexdigest()
            snapshots = dict(pins, RELAY_SNAPSHOT_CATALOG=str(catalog), RELAY_SNAPSHOT_PROFILE="paper",
                             RELAY_SNAPSHOT_CTL_BIN=str(snapshot_program), RELAY_SNAPSHOT_CTL_SHA256=snapshot_digest,
                             RELAY_SNAPSHOT_ACCOUNT="00000003")
            for name, bad in (("CATALOG", "relative"), ("ACCOUNT", ""), ("PROFILE", "paper%invalid"),
                              ("CTL_BIN", ""), ("CTL_SHA256", env["RELAYCTL_SHA256"])):
                invoke("install", False, **{**snapshots, "RELAY_SNAPSHOT_" + name: bad})
            invoke("pin-release", False, **snapshots)
            self.assertEqual(plan.read_text(), expected)
            invoke("install", **snapshots)
            enabled = plan.read_text()
            self.assertEqual(enabled.count(runner), 7)
            self.assertEqual(enabled.count(f"RELAYCTL_BIN={program} RELAYCTL_SHA256={env['RELAYCTL_SHA256']}"), 4)
            self.assertIn("RELAY_PERFORMANCE_ACCOUNT_IDS=fixture\n", enabled)
            for hour, kind in ((9, "open"), (15, "broker_close")):
                lines = [line for line in enabled.splitlines() if f" snapshot {kind} " in line]
                self.assertEqual(len(lines), 1)
                self.assertTrue(lines[0].startswith(f"1 {hour} * * 1-5 "))
                self.assertIn(f"RELAYCTL_BIN={snapshot_program} RELAYCTL_SHA256={snapshot_digest}", lines[0])
                self.assertIn(f"relay-snapshot-00000003.lock {runner} snapshot {kind} {catalog} paper 00000003 ", lines[0])
            invoke("check-release", **snapshots)
            for flag in ("", "1", "TRUE"):
                invoke("install", False, **snapshots, RELAY_SNAPSHOT_CLOSE_ENABLED=flag)
            invoke("install", False, **pins, RELAY_SNAPSHOT_CLOSE_ENABLED="true")
            valuation = dict(snapshots, RELAY_SNAPSHOT_CLOSE_ENABLED="true")
            invoke("pin-release", False, **valuation)
            self.assertEqual(plan.read_text(), enabled)
            invoke("install", **valuation)
            valued = plan.read_text()
            extra = [line for line in valued.splitlines() if line not in enabled.splitlines()]
            self.assertEqual(len(extra), 1)
            self.assertTrue(extra[0].startswith("15 17 * * 1-5 "))
            self.assertIn(f"RELAYCTL_BIN={snapshot_program} RELAYCTL_SHA256={snapshot_digest}", extra[0])
            self.assertIn(f"relay-snapshot-00000003.lock {runner} snapshot close {catalog} paper 00000003 ", extra[0])
            invoke("check-release", **valuation)
            invoke("install", False, **snapshots)
            invoke("pin-release", False, **snapshots, RELAY_SNAPSHOT_CLOSE_ENABLED="false")
            self.assertEqual(plan.read_text(), valued)
            plan.write_text(valued.replace(" snapshot open ", " snapshot close "))
            invoke("install", False, **valuation)
            plan.write_text(valued)
            invoke("install", **snapshots, RELAY_SNAPSHOT_CLOSE_ENABLED="false")
            self.assertEqual(plan.read_text(), enabled)
            invoke("install", False, **pins)
            invoke("pin-release", False, **{**snapshots, "RELAY_SNAPSHOT_ACCOUNT": "00000002"})
            self.assertEqual(plan.read_text(), enabled)
            invoke("pin-release", **{**snapshots, "RELAY_JOB_DIR": str(other)})
            self.assertEqual(plan.read_text(), enabled.replace(str(release), str(other)))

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
            env.pop("RELAY_JOB_DIR", None)
            env.pop("RELAY_JOB_SHA256", None)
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
