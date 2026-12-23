"""Build and verify the private, fixed-code directory used by scheduled trading jobs."""

from __future__ import annotations

import argparse
from datetime import datetime
import hashlib
import os
from pathlib import Path
import re
import stat
import subprocess
import sys
from zoneinfo import ZoneInfo


ROOT = Path(__file__).resolve().parents[1]
SNAPSHOT_KINDS = ("open", "broker_close", "close")
PIPES = {
    "post-close": "scripts/run-post-close-pipeline.sh",
    "canonical": "scripts/run-canonical-performance.sh",
}
# Never copy the checkout, credentials, reports, or unrelated command entrypoints.
FILES = {
    "scripts/trading-job-release.py", *PIPES.values(), "src/relay/__init__.py",
    *(f"src/relay/jobs/{name}.py" for name in (
        "__init__", "alerts", "common", "pre_open_init", "post_close_capture", "post_close_settlement",
        "performance_daily", "performance_canonical", "performance_evidence", "relayctl_release",
    )),
    *(f"sdk/python/relay_sdk/{name}.py" for name in (
        "__init__", "client", "models", "errors", "streaming", "account_baseline", "position_baseline", "order_traffic", "conditional",
    )),
}
DIRECTORIES = {str(parent) for name in FILES for parent in Path(name).parents}


def release_digest(root: Path, *, allow_legacy: bool = False) -> str:
    """Include revision, path and exact content. Extra importable files are not allowed."""
    if not root.is_absolute() or root.resolve() != root:
        raise ValueError("expected a canonical absolute release directory")
    pending = [root]
    found = {}
    while pending:
        directory = pending.pop()
        if stat.S_IMODE(directory.stat().st_mode) != 0o500:
            raise ValueError("release directory must have mode 0500")
        for path in directory.iterdir():
            name = path.relative_to(root).as_posix()
            attrs = path.lstat()
            if name in DIRECTORIES and stat.S_ISDIR(attrs.st_mode):
                pending.append(path)
                continue
            if name not in FILES and name != "REVISION":
                raise ValueError("unexpected job release entry")
            if (not stat.S_ISREG(attrs.st_mode) or attrs.st_nlink != 1
                    or stat.S_IMODE(attrs.st_mode) != 0o400):
                raise ValueError(f"invalid release file: {name}")
            found[name] = hashlib.sha256(path.read_bytes()).hexdigest()
    expected = FILES | {"REVISION"}
    # Read-only validation of the previous fixed package still checks its
    # exact external digest and imports. New builds and launches require all files.
    legacy = expected - {"sdk/python/relay_sdk/conditional.py"}
    if found.keys() != expected and not (allow_legacy and found.keys() == legacy):
        raise ValueError("incomplete job release")
    manifest = "".join(f"{found[name]}  {name}\n" for name in sorted(found))
    return hashlib.sha256(manifest.encode()).hexdigest()


def build(root: Path, revision: str) -> str:
    if not re.fullmatch("[0-9a-f]{40}", revision):
        raise ValueError("supply a full Git commit id")

    def git(*args: str) -> bytes:
        return subprocess.check_output(["git", "--no-replace-objects", *args], cwd=ROOT)

    if git("cat-file", "-t", revision) != b"commit\n":
        raise ValueError("expected a commit")
    blobs = {}
    for record in git("ls-tree", "-rz", revision, "--", *sorted(FILES)).split(b"\0"):
        if not record:
            continue
        info, name = record.decode().split("\t", 1)
        mode, kind, oid = info.split()
        if name not in FILES or mode not in {"100644", "100755"} or kind != "blob":
            raise ValueError("unsupported job source entry")
        blobs[name] = git("cat-file", "blob", oid)
    if blobs.keys() != FILES:
        raise ValueError("missing job source in commit")
    if not root.is_absolute() or root.resolve() != root:
        raise ValueError("expected a canonical absolute release directory")
    root.mkdir(mode=0o700)
    for name, content in {**blobs, "REVISION": (revision + "\n").encode()}.items():
        path = root / name
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_bytes(content)
        path.chmod(0o400)
    for directory in sorted(DIRECTORIES, reverse=True):
        (root / directory).chmod(0o500)
    return release_digest(root)


def environment(root: Path) -> dict[str, str]:
    # Keep the existing external config and alert paths. Neither belongs in the release.
    env = {k: v for k, v in os.environ.items() if not k.startswith("PYTHON") and k != "BASH_ENV"}
    env.update(PYTHONPATH=f"{root}/src:{root}/sdk/python", PYTHONDONTWRITEBYTECODE="1",
               PYTHONNOUSERSITE="1", RELAY_PYTHON_BIN=sys.executable)
    return env


def check(root: Path) -> None:
    for script in PIPES.values():
        subprocess.run(["/bin/bash", "-n", root / script], check=True)
    # Import the deployed modules with neither a network request nor a job run.
    subprocess.run([sys.executable, "-S", "-B", "-c",
                    "from relay.jobs import pre_open_init, post_close_capture, post_close_settlement, "
                    "performance_daily, performance_canonical"], cwd=root, env=environment(root), check=True)


def run_snapshot(args: list[str], env: dict[str, str]) -> None:
    if len(args) != 4:
        raise ValueError("scheduled snapshot requires kind, catalog, profile and account")
    kind, catalog, profile, account = args
    if (kind not in SNAPSHOT_KINDS or not Path(catalog).is_absolute()
            or not re.fullmatch(r"[a-zA-Z0-9][a-zA-Z0-9_.-]*", profile)
            or not re.fullmatch(r"[0-9]+", account)):
        raise ValueError("invalid scheduled snapshot arguments")
    # Collection checks the live counter window. Valuation must use only the
    # original published batch, even when OC has already stopped for the day.
    sys.dont_write_bytecode = True
    sys.path[:0] = [str(ROOT / "src"), str(ROOT / "sdk/python")]
    from relay.jobs.relayctl_release import ReleaseError, verified_release

    day = datetime.now(ZoneInfo("Asia/Shanghai")).date()
    prefix = f"daily-{day:%Y%m%d}-{account}"
    source = ["-capture-run-id", f"{prefix}-broker_close"] if kind == "close" else ["-collect"]
    env["RELAY_CONFIG_PATH"] = catalog
    # Process-local provenance only; older pinned CLIs may ignore this label.
    env["RELAY_SNAPSHOT_TRIGGER"] = "cron"
    env.pop("RELAY_PERFORMANCE_ACCOUNT_IDS", None)
    try:
        with verified_release() as (fd, _):
            subprocess.run([
                f"/proc/self/fd/{fd}", "securities-snapshot", "-config", catalog, "-profile", profile,
                "-account", account, "-kind", kind, "-trade-date", day.isoformat(),
                "-run-id", f"{prefix}-{kind}", *source, "-publish",
            ], pass_fds=(fd,), cwd=ROOT, env=env, check=True)
    except ReleaseError as exc:
        raise ValueError(f"snapshot not started: {exc}") from exc


def run(job: str, args: list[str]) -> None:
    env = environment(ROOT)
    home = Path(env.get("RELAY_HOME", ""))
    if not home.is_absolute() or not Path(env.get("RELAY_CONFIG_PATH", "")).is_absolute():
        raise ValueError("scheduled jobs require absolute RELAY_HOME and RELAY_CONFIG_PATH")
    env.setdefault("RELAY_ALERT_CONFIG_PATH", str(home / "config/relay.alerts.env"))
    if job == "snapshot":
        return run_snapshot(args, env)
    if job == "pre-open":
        argv = [sys.executable, "-B", "-S", "-m", "relay.jobs.pre_open_init", *args]
    elif not args:
        argv = ["/bin/bash", str(ROOT / PIPES[job])]
    else:
        raise ValueError("unexpected pipeline arguments")
    os.chdir(ROOT)
    os.execve(argv[0], argv, env)


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    commands = parser.add_subparsers(dest="action", required=True)
    pack = commands.add_parser("build")
    pack.add_argument("revision")
    pack.add_argument("directory", type=Path)
    verify = commands.add_parser("check")
    verify.add_argument("directory", type=Path)
    verify.add_argument("sha256")
    verify.add_argument("--require-snapshot", choices=SNAPSHOT_KINDS,
                        help="require this scheduled snapshot capability in the pinned runner")
    launch = commands.add_parser("run")
    launch.add_argument("sha256")
    launch.add_argument("job", choices=["pre-open", "snapshot", *PIPES])
    launch.add_argument("args", nargs=argparse.REMAINDER)
    opts = parser.parse_args()
    root = getattr(opts, "directory", ROOT)
    if opts.action == "build":
        digest = build(root, opts.revision)
    else:
        digest = release_digest(root, allow_legacy=opts.action == "check")
        if opts.sha256 != digest:
            raise ValueError("job release SHA256 mismatch")
    revision = (root / "REVISION").read_text().strip()
    if opts.action != "run":
        if opts.action == "check" and opts.require_snapshot and root != ROOT:
            # Probe the verified runner, not the checkout installing the plan.
            subprocess.run([sys.executable, "-I", "-S", root / "scripts/trading-job-release.py",
                            "check", root, digest, "--require-snapshot", opts.require_snapshot], check=True)
            return
        check(root)
    print(f"job release: revision={revision} sha256={digest}", flush=True)
    if opts.action == "run":
        run(opts.job, opts.args)


if __name__ == "__main__":
    try:
        main()
    except (OSError, ValueError, subprocess.CalledProcessError) as exc:
        sys.exit(f"relay jobs: {exc}")
