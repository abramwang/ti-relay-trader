"""Prepare a fresh, verification-only Huaxin TEST portal binding, offline."""

import argparse
import hashlib
import json
import os
from pathlib import Path
import re
import secrets
import stat


def prepare(directory, account, routes, tool, expected):
    if not re.fullmatch(r"[0-9]{1,32}", account):
        raise ValueError("a single numeric TEST account is required")
    for path in (directory, routes, tool):
        if not path.is_absolute() or path.resolve() != path:
            raise ValueError("use absolute paths without links")
    if not routes.is_file() or not tool.is_file() or not os.access(tool, os.X_OK):
        raise ValueError("missing route catalog or executable")
    if tool.stat().st_mode & 0o022:
        raise ValueError("tool is group or world writable")
    digest = hashlib.sha256()
    with tool.open("rb") as f:
        for block in iter(lambda: f.read(1024 * 1024), b""):
            digest.update(block)
    if expected != digest.hexdigest():
        raise ValueError("tool does not match the approved digest")
    parent = directory.parent.stat()
    if parent.st_uid != os.geteuid() or parent.st_mode & 0o022:
        raise ValueError("use an owned parent without group or world write access")
    directory.mkdir(mode=0o700)
    secret = secrets.token_hex(32)
    config = {
        "access_mode": "verify_only",
        "account_id": account,
        "origin": "http://127.0.0.1:19196",
        "proxy_token_sha256": hashlib.sha256(secret.encode("ascii")).hexdigest(),
        "relayctl": str(tool),
        "relayctl_sha256": expected,
        "routes": str(routes),
    }
    # Publish the config last. Never reuse an interrupted directory.
    for name, data in (("operator.key", secret), ("verify.json", json.dumps(config))):
        with os.fdopen(os.open(directory / name, os.O_CREAT | os.O_EXCL | os.O_WRONLY,
                               stat.S_IRUSR), "w", encoding="ascii") as f:
            f.write(data)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--directory", type=Path, required=True)
    parser.add_argument("--account", required=True)
    parser.add_argument("--routes", type=Path, required=True)
    parser.add_argument("--relayctl", type=Path, required=True)
    parser.add_argument("--sha256", required=True)
    args = parser.parse_args()
    try:
        prepare(args.directory, args.account, args.routes, args.relayctl, args.sha256)
    except (OSError, ValueError) as exc:
        parser.error(str(exc))
