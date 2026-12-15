from __future__ import annotations

import hashlib
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import patch

ROOT = Path(__file__).resolve().parents[2]
sys.path.insert(0, str(ROOT / "src"))
from relay.jobs import relayctl_release as release  # noqa: E402


class RelayctlReleaseTest(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.program = Path(temp.name) / "relayctl"
        self.marker = Path(temp.name) / "calls"
        self.program.write_bytes(b'#!/bin/sh\necho "$@" >> "$CALLS"\necho approved\n')
        self.program.chmod(0o700)
        self.digest = hashlib.sha256(self.program.read_bytes()).hexdigest()
        env = patch.dict(os.environ, RELAYCTL_BIN=str(self.program), RELAYCTL_SHA256=self.digest,
                         CALLS=str(self.marker), RELAY_CONFIG_PATH="fixture.yaml")
        env.start()
        self.addCleanup(env.stop)

    def invoke(self, *args):
        return subprocess.run([sys.executable, release.__file__, *args], capture_output=True, text=True, timeout=10)

    def test_check_is_read_only_and_runtime_rechecks(self):
        checked = self.invoke("--check")
        self.assertEqual(checked.returncode, 0, checked.stderr)
        self.assertIn(self.digest, checked.stdout)
        self.assertFalse(self.marker.exists())
        self.program.write_bytes(self.program.read_bytes() + b"# changed\n")
        blocked = self.invoke("--publish-date", "20261215", "--accounts", "example")
        self.assertEqual(blocked.returncode, release.NOT_STARTED)
        self.assertFalse(self.marker.exists())

    def test_invalid_releases_are_not_executed(self):
        link = self.program.with_suffix(".link")
        link.symlink_to(self.program)
        pipe = self.program.with_suffix(".fifo")
        os.mkfifo(pipe)
        for invalid in ({"RELAYCTL_SHA256": value} for value in ("", self.digest.upper(), "0" * 64, "a" * 63)):
            with self.subTest(invalid=invalid), patch.dict(os.environ, invalid):
                with self.assertRaises(release.ReleaseError):
                    release.run_rebuild("20261215", ["example"])
        for path in ("", "relative", link, pipe, self.program.parent, self.program.with_suffix(".missing")):
            with self.subTest(path=path), patch.dict(os.environ, RELAYCTL_BIN=str(path)):
                with self.assertRaises(release.ReleaseError):
                    release.run_rebuild("20261215", ["example"])
        self.program.chmod(0o600)
        with self.assertRaises(release.ReleaseError):
            release.run_rebuild("20261215", ["example"])
        self.assertFalse(self.marker.exists())

    def test_rename_between_hash_and_exec_and_rollback(self):
        previous = self.program.with_suffix(".previous")

        def swap_then_run(command, **kwargs):
            self.program.rename(previous)
            self.program.write_bytes(b"#!/bin/sh\necho unapproved\n")
            self.program.chmod(0o700)
            return subprocess.run(command, **kwargs)

        result = release.run_rebuild("20261215", ["a", "b"], command_runner=swap_then_run)
        self.assertEqual(result, ("approved\n", self.digest))
        self.assertEqual(self.marker.read_text(), "performance-rebuild -config fixture.yaml -accounts a,b "
                         "-date-from 20261215 -date-to 20261215 -persist -timeout 10m\n")
        self.assertEqual(self.invoke("--check").returncode, release.NOT_STARTED)
        previous.replace(self.program)
        self.assertEqual(self.invoke("--check").returncode, 0)

    def test_failure_after_launch_is_not_a_pin_rejection_or_retry(self):
        self.program.write_bytes(b'#!/bin/sh\necho once >> "$CALLS"\necho private_detail >&2\nexit 78\n')
        os.environ["RELAYCTL_SHA256"] = hashlib.sha256(self.program.read_bytes()).hexdigest()
        failed = self.invoke("--publish-date", "20261215", "--accounts", "example")
        self.assertEqual(failed.returncode, 1)
        self.assertNotIn("private_detail", failed.stderr)
        self.assertEqual(self.marker.read_text(), "once\n")
