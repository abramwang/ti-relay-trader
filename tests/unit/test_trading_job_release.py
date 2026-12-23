from __future__ import annotations

import hashlib
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import unittest


ROOT = Path(__file__).resolve().parents[2]
LAUNCHER = Path("scripts/trading-job-release.py")


def source_fixture(path: Path, *, probes: bool = False) -> str:
    """Use real dependencies, but never run an account job in a packaging test."""
    path.mkdir()
    for name in ("src/relay", "sdk/python/relay_sdk"):
        shutil.copytree(ROOT / name, path / name, ignore=shutil.ignore_patterns("__pycache__"))
    (path / "scripts").mkdir()
    shutil.copyfile(ROOT / LAUNCHER, path / LAUNCHER)
    for job, script in (("post-close", "run-post-close-pipeline.sh"), ("canonical", "run-canonical-performance.sh")):
        target = path / "scripts" / script
        if probes:
            target.write_text(f'exec "$RELAY_PYTHON_BIN" -m relay.jobs.pre_open_init {job}\n')
        else:
            shutil.copyfile(ROOT / "scripts" / script, target)
    if probes:
        (path / "src/relay/jobs/pre_open_init.py").write_text(
            "import json, os, sys, relay_sdk\n"
            "if __name__ == '__main__':\n"
            "    print(json.dumps([sys.argv[1:], os.getcwd(), relay_sdk.__file__,\n"
            "                      os.environ['RELAY_CONFIG_PATH'], os.environ['RELAY_ALERT_CONFIG_PATH']]))\n"
        )
    (path / "src/relay/jobs/local_override.py").write_text("raise AssertionError\n")
    (path / "unrelated.env").write_text("fixture\n")

    def git(*args: str) -> str:
        return subprocess.check_output(
            ["git", "-c", "user.name=Test", "-c", "user.email=test@example.invalid",
             "-c", "core.hooksPath=/dev/null", "-c", "commit.gpgSign=false", *args],
            cwd=path, text=True, env={k: v for k, v in os.environ.items() if not k.startswith("GIT_")},
        ).strip()

    git("init", "-q", "--object-format=sha1")
    git("add", "src", "sdk", "scripts", "unrelated.env")
    git("commit", "-qm", "fixture")
    return git("rev-parse", "HEAD")


class TradingJobReleaseTest(unittest.TestCase):
    def setUp(self) -> None:
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.temp = Path(directory.name).resolve()
        self.source = self.temp / "source"
        self.release = self.temp / "jobs"
        self.env = {
            "PATH": os.defpath, "RELAY_HOME": str(self.temp),
            "RELAY_CONFIG_PATH": str(self.temp / "external.yaml"),
            "PYTHONPATH": str(self.source / "src"), "RELAY_PYTHON_BIN": "/bin/false",
        }

    def invoke(self, *args, ok=True):
        script = (self.release if args[0] == "run" else self.source) / LAUNCHER
        result = subprocess.run([sys.executable, "-I", "-S", script, *args], cwd=self.source,
                                env=self.env, capture_output=True, text=True)
        self.assertEqual(result.returncode == 0, ok, result.stderr)
        return result

    def build(self, *, probes=False) -> str:
        revision = source_fixture(self.source, probes=probes)
        (self.source / "src/relay/jobs/common.py").write_text("raise AssertionError('checkout')\n")
        result = self.invoke("build", revision, self.release)
        self.assertEqual((self.release / "REVISION").read_text(), revision + "\n")
        return result.stdout.strip().split("sha256=")[1]

    def test_build_from_commit_is_repeatable_and_never_overwrites(self):
        digest = self.build()
        revision = (self.release / "REVISION").read_text().strip()
        self.invoke("build", "HEAD", self.temp / "bad", ok=False)
        self.invoke("build", revision, self.release, ok=False)
        self.assertIn(digest, self.invoke("build", revision, self.temp / "other").stdout)
        self.invoke("run", digest, "pre-open", "--help")
        self.invoke("check", self.release, digest)
        self.invoke("check", self.release, digest, "--require-snapshot", "close")
        self.assertTrue((self.release / "sdk/python/relay_sdk/conditional.py").is_file())
        self.assertFalse(list(self.release.rglob("*.env")))
        self.assertFalse(list(self.release.rglob("*.pyc")))
        self.assertFalse((self.release / "src/relay/jobs/local_override.py").exists())
        self.assertFalse((self.release / "src/relay/jobs/performance_publish.py").exists())

    def test_each_entrypoint_uses_the_release_and_original_config(self):
        digest = self.build(probes=True)
        for job in ("pre-open", "post-close", "canonical"):
            args = ["--trigger", "cron"] if job == "pre-open" else []
            result = self.invoke("run", digest, job, *args)
            self.assertEqual(json.loads(result.stdout.splitlines()[-1]), [
                args or [job], str(self.release), str(self.release / "sdk/python/relay_sdk/__init__.py"),
                self.env["RELAY_CONFIG_PATH"], str(self.temp / "config/relay.alerts.env"),
            ])
        self.invoke("run", digest, "canonical", "--extra", ok=False)
        self.env["RELAY_CONFIG_PATH"] = "relative.yaml"
        self.invoke("run", digest, "pre-open", ok=False)

    def test_daily_snapshot_uses_pinned_program_and_own_account_only(self):
        digest = self.build()
        program = self.temp / "relayctl"
        program.write_text(
            "#!/usr/bin/python3\nimport json,os,sys\n"
            "print(json.dumps([sys.argv[1:], os.environ['RELAY_CONFIG_PATH'],"
            "os.environ.get('RELAY_PERFORMANCE_ACCOUNT_IDS'), os.environ.get('RELAY_SNAPSHOT_TRIGGER')]))\n"
        )
        program.chmod(0o700)
        self.env.update(RELAYCTL_BIN=str(program), RELAYCTL_SHA256=hashlib.sha256(program.read_bytes()).hexdigest(),
                        RELAY_PERFORMANCE_ACCOUNT_IDS="production")
        args = [str(self.temp / "routes.yaml"), "paper", "00000003"]
        for kind in ("open", "broker_close", "close"):
            result = self.invoke("run", digest, "snapshot", kind, *args)
            command, config, performance, trigger = json.loads(result.stdout.splitlines()[-1])
            self.assertEqual(trigger, "cron")
            self.assertEqual(config, args[0])
            self.assertIsNone(performance)
            day = command[command.index("-trade-date") + 1]
            self.assertRegex(day, r"^\d{4}-\d{2}-\d{2}$")
            prefix = f"daily-{day.replace('-', '')}-00000003"
            source = ["-capture-run-id", prefix + "-broker_close"] if kind == "close" else ["-collect"]
            self.assertEqual(command, [
                "securities-snapshot", "-config", args[0], "-profile", "paper", "-account", "00000003",
                "-kind", kind, "-trade-date", day, "-run-id", f"{prefix}-{kind}",
                *source, "-publish",
            ])
        self.invoke("run", digest, "snapshot", "close", *args, "-collect", ok=False)
        self.invoke("run", digest, "snapshot", "close", *args, "-capture-run-id", "other", ok=False)
        self.invoke("run", digest, "snapshot", "settle", *args, ok=False)
        self.invoke("run", digest, "snapshot", "open", *args, "-publish", ok=False)
        self.env["RELAYCTL_SHA256"] = "0" * 64
        self.assertIn("not started", self.invoke("run", digest, "snapshot", "close", *args, ok=False).stderr)
        self.assertIn("not started", self.invoke("run", digest, "snapshot", "open", *args, ok=False).stderr)

    def test_runtime_refuses_changed_code_extra_files_and_links(self):
        digest = self.build(probes=True)

        def rejected(expected):
            result = self.invoke("run", digest, "pre-open", ok=False)
            self.assertIn(expected, result.stderr)
            self.assertEqual(result.stdout, "")

        self.invoke("run", "0" * 64, "pre-open", ok=False)
        module = self.release / "src/relay/jobs/common.py"
        module.chmod(0o600)
        rejected("invalid release file")
        module.write_text("raise AssertionError\n")
        module.chmod(0o400)
        rejected("SHA256 mismatch")
        module.parent.chmod(0o700)
        module.unlink()
        module.parent.chmod(0o500)
        rejected("incomplete job release")
        module.parent.chmod(0o700)
        module.symlink_to(self.source / "src/relay/jobs/common.py")
        module.parent.chmod(0o500)
        rejected("invalid release file")
        self.release.chmod(0o700)
        (self.release / "relay.py").touch()
        self.release.chmod(0o500)
        rejected("unexpected job release entry")
