#!/usr/bin/env python3
"""Read-only checks of a private OC acceptance packet; no broker/Redis access."""

import argparse
import gzip
import hashlib
import json
from pathlib import Path
import struct


def require(ok, message):
    if not ok:
        raise ValueError(message)


def digest(raw):
    return hashlib.sha256(raw).hexdigest()


def canonical(value):
    return json.dumps(value, sort_keys=True, separators=(",", ":"),
                      ensure_ascii=False, allow_nan=False).encode("utf-8")


def unique_object(pairs):
    result = {}
    for key, value in pairs:
        require(key not in result, "duplicate JSON key")
        result[key] = value
    return result


def decode(raw):
    return json.loads(raw, object_pairs_hook=unique_object)


def native_text(value):
    return bytes.fromhex(value).split(b"\x00", 1)[0].decode("ascii").strip(" ")


def verify_records(lines):
    records, summaries, adjacent = [], [], 0
    previous = None
    for line in lines:
        wrapper = decode(line)
        if wrapper.get("kind") == "identity_checkpoint_summary":
            summaries.append(wrapper)
            continue
        record = wrapper["record"]
        require(digest(canonical(record)) == wrapper["sha256"], "audit record digest")
        if previous:
            require(record["sequence"] > previous["record"]["sequence"], "audit sequence order")
            if record["sequence"] == previous["record"]["sequence"] + 1:
                require(record["previous"] == previous["sha256"], "adjacent audit link")
                adjacent += 1
        previous = wrapper
        records.append(record)
    return records, summaries, adjacent


def audit(directory):
    directory = directory.resolve()
    names = set()
    for line in (directory / "SHA256SUMS").read_text().splitlines():
        sha, name = line.split(None, 1)
        name = name.lstrip(" *")
        path = (directory / name).resolve()
        require(path.is_relative_to(directory) and path.is_file(), "unsafe manifest path")
        require(name not in names and digest(path.read_bytes()) == sha, "manifest digest or duplicate")
        names.add(name)
    actual = {str(p.relative_to(directory)) for p in directory.rglob("*") if p.is_file()}
    require(names == actual - {"SHA256SUMS"}, "unlisted packet file")
    summary = decode((directory / "summary.json").read_bytes())
    route = summary["route"]
    require(route["env"] == "test", "not a TEST packet")
    prefix = "relay:test:v1:" + route["broker_id"] + ":" + route["gateway_id"]
    with gzip.open(directory / "selected-native-audit.jsonl.gz", "rb") as stream:
        records, checkpoints, adjacent = verify_records(stream)
    entries = [r["entry"] for r in records]
    commands = {}
    for item in summary["commands"]:
        mid = item["message_id"]
        require(Path(mid).name == mid and mid not in commands, "command identity")
        raw = (directory / "commands" / (mid + ".json")).read_bytes()
        command = decode(raw)
        require(command["message_id"] == mid, "command filename")
        commands[mid] = (command, item["entry_id"])
    outputs, replies = {}, {}
    for path in sorted((directory / "outputs").glob("*.json")):
        raw = path.read_bytes()
        output = decode(raw)
        mid, origin = output["message_id"], output["origin_message_id"]
        require(mid == path.stem and mid not in outputs and origin in commands, "output identity")
        require(output["routing"] == route, "output route")
        command = commands[origin][0]
        for key in ("request_id", "correlation_id", "idempotency_key"):
            require(output[key] == command[key], "output command correlation")
        matches = [e for e in entries if e.get("kind") in
                   ("command_output_published", "event_output_published") and
                   e.get("body", "").encode("utf-8") == raw]
        require(len(matches) == 1, "missing or ambiguous byte-identical publication")
        publication = matches[0]
        suffix = "event" if output["message_type"] == "event" else "reply"
        require(publication["stream"] == prefix + ":" + suffix, "publication physical key")
        outputs[mid] = output
        if suffix == "reply":
            require(origin not in replies, "this packet expects one reply per command")
            replies[origin] = output
            stream = prefix + (":cmd.query" if command["action"].endswith(".query") else ":cmd.trade")
            matches = [e for e in entries if e.get("kind") == "command_ack_state" and
                       e["command_key"] == publication["command_key"]]
            require(len(matches) == 1, "missing matching ACK audit")
            delivery = [d for d in matches[0]["deliveries"].values() if
                        d["stream"] == stream and d["entry_id"] == commands[origin][1] and
                        d["command_key"] == publication["command_key"]]
            require(len(delivery) == 1 and delivery[0]["acked"] is True, "durable ACK evidence")
    require(len(replies) == len(commands), "missing command output")
    queries, trade_requests = [], []
    for e in entries:
        if e.get("kind") == "query_result":
            command, _ = commands[e["origin_message_id"]]
            raw = e["raw"]
            require(e["action"] == command["action"] and e["counter_session_id"] == summary["session"], "query identity")
            require(raw["last_seen"] is True and raw["state"] == "completed" and raw["submit_return_code"] == 0, "incomplete raw query")
            queries.append({"action": e["action"], "rows": len(raw["rows"]), "last_seen": raw["last_seen"], "raw_application": e["raw_application"]})
        if e.get("kind") != "trade_request":
            continue
        command, _ = commands[e["origin_message_id"]]
        fields, payload = e["raw"]["fields_hex"], command["payload"]
        reply = replies[command["message_id"]]
        require(reply["adapter_context"]["sdk_request_id"] == e["sdk_request_id"], "SDK request association")
        if command["action"] == "order.submit":
            require(struct.unpack("<i", bytes.fromhex(fields["VolumeTotalOriginal"]))[0] == payload["order_qty"], "request quantity changed")
            require(struct.unpack("<d", bytes.fromhex(fields["LimitPrice"]))[0] == float(payload["limit_price"]), "request price changed")
            require(native_text(fields["InstrumentID"]) == payload["symbol"] and native_text(fields["ExchangeID"]) == payload["exchange"], "request contract changed")
            require(fields["Direction"] == {"B": "30", "S": "31"}[payload["trade_side"]], "request side changed")
            require(bytes.fromhex(fields["CombOffsetFlag"])[0] == ord({"O": "0", "C": "1", "CT": "3", "CY": "4"}[payload["offset_type"]]), "request offset changed")
        trade_requests.append(e["sdk_request_id"])
    hb = decode((directory / "heartbeat.json").read_bytes())
    require(digest(hb["body"].encode()) == hb["sha256"], "heartbeat original digest")
    events = [v for v in outputs.values() if v["message_type"] == "event"]
    fills = [v["payload"] for v in events if v["event_type"] == "fill.event"]
    start = [e for e in entries if e.get("kind") == "start"]
    require(len(start) == 1 and len(checkpoints) == 1, "start/checkpoint count")
    require(start[0]["identity_observation_archive"] == checkpoints[0]["observation_archive"], "archive descriptor changed")
    return {"manifest_files": len(names), "verified_audit_records": len(records), "adjacent_links": adjacent,
            "full_chain_verified": False, "native_archive_file_verified": False,
            "commands_with_publication_and_ack_audit": len(replies), "byte_matched_outputs": len(outputs),
            "event_count": len(events), "fill_count": len(fills), "fill_quantity": sum(f["qty"] for f in fills),
            "trade_request_records": len(trade_requests), "queries": queries,
            "start_heartbeat_seconds": start[0]["heartbeat_seconds"], "start_output_stream_max_len": start[0]["output_stream_max_len"],
            "live_transport_verified": False, "business_state_written": False}


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("directory", type=Path)
    args = parser.parse_args()
    print(json.dumps(audit(args.directory), ensure_ascii=False, indent=2))
