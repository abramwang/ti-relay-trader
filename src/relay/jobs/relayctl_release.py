"""Verify the approved Linux relayctl release before a single-day performance write."""

from __future__ import annotations

import argparse
import hashlib
import os
import re
import stat
import subprocess
import sys
from contextlib import contextmanager
from pathlib import Path
from typing import Callable, Iterator


ROOT = Path(__file__).resolve().parents[3]
NOT_STARTED = 78


class ReleaseError(RuntimeError):
    """The performance publisher was not launched."""


@contextmanager
def verified_release() -> Iterator[tuple[int, str]]:
    expected = os.environ.get("RELAYCTL_SHA256", "")
    if not re.fullmatch("[0-9a-f]{64}", expected):
        raise ReleaseError("RELAYCTL_SHA256 must be an approved lowercase SHA256")
    path = Path(os.environ.get("RELAYCTL_BIN", ""))
    if not path.is_absolute():
        raise ReleaseError("RELAYCTL_BIN must be an absolute release path")
    try:
        fd = os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
    except OSError as exc:
        raise ReleaseError("cannot open relayctl release") from exc
    try:
        try:
            mode = os.fstat(fd).st_mode
            if (not stat.S_ISREG(mode) or mode & (stat.S_ISUID | stat.S_ISGID)
                    or not os.access(f"/proc/self/fd/{fd}", os.X_OK)):
                raise ReleaseError("relayctl must be a regular executable")
            digest = hashlib.sha256()
            while chunk := os.read(fd, 1024 * 1024):
                digest.update(chunk)
            if digest.hexdigest() != expected:
                raise ReleaseError("relayctl SHA256 mismatch")
            os.lseek(fd, 0, os.SEEK_SET)
        except OSError as exc:
            raise ReleaseError("cannot verify relayctl release") from exc
        yield fd, expected
    finally:
        os.close(fd)


def run_rebuild(
    day: str,
    accounts: list[str],
    *,
    command_runner: Callable[..., subprocess.CompletedProcess[str]] = subprocess.run,
) -> tuple[str, str]:
    if (not re.fullmatch("[0-9]{8}", day) or not accounts or len(set(accounts)) != len(accounts)
            or any(not a or a.strip() != a or "," in a for a in accounts)):
        raise ReleaseError("invalid single-day performance batch")
    config = os.getenv("RELAY_CONFIG_PATH", "").strip() or str(ROOT / "config" / "relay.prod.yaml")
    with verified_release() as (fd, digest):
        # Pass the open file, not its name: a concurrent release rename cannot swap the program.
        command = [
            f"/proc/self/fd/{fd}", "performance-rebuild", "-config", config,
            "-accounts", ",".join(accounts), "-date-from", day, "-date-to", day,
            "-persist", "-timeout", "10m",
        ]
        print(f"performance publisher: verified relayctl sha256={digest}", file=sys.stderr)
        completed = command_runner(
            command, pass_fds=(fd,), cwd=ROOT, check=False, capture_output=True, text=True,
        )
    if completed.returncode != 0:
        raise RuntimeError(f"relayctl exited {completed.returncode}; verify ledger before retry")
    return completed.stdout, digest


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    mode = parser.add_mutually_exclusive_group(required=True)
    mode.add_argument("--check", action="store_true")
    mode.add_argument("--publish-date", metavar="YYYYMMDD")
    parser.add_argument("--accounts")
    args = parser.parse_args()
    if args.check and args.accounts is not None:
        parser.error("--check does not accept --accounts")
    if not args.check and not args.accounts:
        parser.error("--publish-date requires --accounts")
    try:
        if args.check:
            with verified_release() as (_, digest):
                print(f"verified relayctl sha256={digest}")
        else:
            output, _ = run_rebuild(args.publish_date, args.accounts.split(","))
            sys.stdout.write(output)
    except ReleaseError as exc:
        print(f"performance publisher not started: {exc}", file=sys.stderr)
        return NOT_STARTED
    except (OSError, RuntimeError, UnicodeError) as exc:
        print(f"performance publisher failed: {type(exc).__name__}; check ledger", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
