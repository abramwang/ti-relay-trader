"""Only used with TestTerminalLocalBrowser's ephemeral portal and fixture."""

from pathlib import Path
import sys
from types import SimpleNamespace
from urllib.parse import urlsplit

sys.path.insert(0, str(Path(__file__).resolve().parents[2] / "scripts"))
import terminal_local_refresh as local


directory, server = Path(sys.argv[1]), sys.argv[2]
assert urlsplit(server).hostname == "127.0.0.1" and urlsplit(server).port != 9092
check, send, repeat, inspect = (local.Refresh(directory, "0001") for _ in range(4))
local.ORIGIN = server
assert check.run("check") == {"state": "page_verified", "clicked": False}
assert not check.marker.exists()
done = send.run("execute")
assert done["positions"] == 0 and done["asset"] == 1
assert done["batch"] == local.private_file(send.marker)
try:
    repeat.run("execute")
except ValueError:
    pass
else:
    raise AssertionError("reused execution binding")
assert inspect.run("inspect") == done


def attempt(path, origin, intent):
    req = SimpleNamespace(url=server + path, method="POST", post_data_buffer=None,
                          headers={"origin": origin, "x-relay-intent": intent})
    repeat.armed, repeat.blocked = True, False
    repeat.guard(SimpleNamespace(request=req, abort=lambda: None))
    assert repeat.blocked


target = repeat.prefix + "/refresh/" + done["batch"]
repeat.marker = directory / "unknown.batch"
attempt(target.replace("0001/", "other/"), server, local.INTENT)
attempt(target, server, "other")
attempt(target, "http://wrong.invalid", local.INTENT)
assert not repeat.marker.exists()


def dropped(*args, **kwargs):
    assert repeat.marker.exists()
    raise TimeoutError()


repeat.request = dropped
attempt(target, server, local.INTENT)
assert local.private_file(repeat.marker) == done["batch"]
try:
    local.reserve(repeat.marker, done["batch"])
except FileExistsError:
    pass
else:
    raise AssertionError("replaced unresolved batch")
