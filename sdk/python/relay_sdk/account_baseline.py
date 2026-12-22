"""Read and verify current-account evidence without refreshing the broker."""

from __future__ import annotations

from dataclasses import dataclass, field
from datetime import datetime
import hashlib
from http.client import HTTPException
import json
import re
from typing import Any, Mapping
from urllib.parse import quote

from .errors import AccountBaselineReadError, RelayError, error_from_payload
from .position_baseline import canonical_date


CAPABILITY = "accounts.current_baseline.v1"
QUERY_ACTIONS = {
    "orders": "order.list.query", "fills": "fill.list.query",
    "asset": "account.asset.query", "positions": "account.positions.query",
}
RESOURCES = ("positions", "orders", "fills", "commands")
MAX_BYTES = 128 * 1024 * 1024


@dataclass(frozen=True)
class AccountBaselineResponse:
    path: str
    query: Mapping[str, Any]
    body: bytes | None = field(repr=False)
    envelope: Mapping[str, Any] = field(repr=False)
    body_complete: bool = True
    status_code: int | None = None


@dataclass(frozen=True)
class AccountBaselineSnapshot:
    manifest: Mapping[str, Any]
    resources: Mapping[str, tuple[Mapping[str, Any], ...]]
    validity: Mapping[str, Any]
    responses: tuple[AccountBaselineResponse, ...] = field(repr=False)

    @property
    def baseline_id(self) -> str:
        return self.manifest["baseline_id"]


def _canonical(value) -> bytes:
    _check_json_depth(value)
    return json.dumps(value, ensure_ascii=False, sort_keys=True, separators=(",", ":"), allow_nan=False).encode("utf-8")


def _check_json_depth(value, depth=0):
    if depth > 64:
        raise ValueError("baseline JSON nesting exceeds 64 levels")
    if isinstance(value, dict):
        for item in value.values():
            _check_json_depth(item, depth + 1)
    elif isinstance(value, list):
        for item in value:
            _check_json_depth(item, depth + 1)


def _json_integer(value):
    number = int(value)
    if not -9223372036854775808 <= number <= 9223372036854775807:
        raise ValueError("baseline JSON integer outside int64; versions must be strings")
    return number


def _unique_object(pairs):
    result = {}
    for key, value in pairs:
        if key in result:
            raise ValueError("duplicate JSON member")
        result[key] = value
    return result


def _no_float(value):
    raise ValueError("JSON numbers must be integers; decimals must be strings")


def _text(value) -> bool:
    return isinstance(value, str) and 0 < len(value) <= 256 and value.strip() == value and not any(ord(c) < 32 for c in value)


def _integer(value) -> bool:
    return type(value) is int and 0 <= value <= 9223372036854775807


def _version(value) -> bool:
    return isinstance(value, str) and re.fullmatch(r"0|[1-9][0-9]{0,127}", value) is not None


def _digest(value) -> bool:
    return isinstance(value, str) and re.fullmatch(r"[0-9a-f]{64}", value) is not None


def _instant(value):
    if not isinstance(value, str):
        return None
    try:
        at = datetime.fromisoformat(value.replace("Z", "+00:00"))
        return at if at.tzinfo is not None else None
    except ValueError:
        return None


class _Reader:
    def __init__(self, client, budget):
        self.client, self.remaining, self.responses = client, budget, []

    def fail(self, message, code="ACCOUNT_BASELINE_RESPONSE_INVALID"):
        envelope = self.responses[-1].envelope if self.responses else {}
        status = self.responses[-1].status_code if self.responses else None
        raise AccountBaselineReadError(message, code=code, request_id=envelope.get("request_id"),
                                       status_code=status, raw_response=envelope, responses=self.responses)

    def check(self, condition, message, code="ACCOUNT_BASELINE_RESPONSE_INVALID"):
        if not condition:
            self.fail(message, code)

    def get(self, path, query=None):
        query = dict(query or {})
        if self.remaining <= 0:
            self.fail("baseline response budget exhausted", "ACCOUNT_BASELINE_TOO_LARGE")
        status = None
        try:
            response = self.client._open("GET", path, query=query, raw_http_errors=True)
            try:
                status = response.status
                raw = response.read(self.remaining + 1)
            finally:
                response.close()
        except RelayError as exc:
            self.responses.append(AccountBaselineResponse(path, query, None, exc.raw_response, False, exc.status_code))
            raise AccountBaselineReadError(exc.message, code=exc.code, request_id=exc.request_id,
                                           status_code=exc.status_code, raw_response=exc.raw_response,
                                           responses=self.responses) from exc
        except (OSError, HTTPException) as exc:
            partial = getattr(exc, "partial", None)
            partial = partial[:self.remaining + 1] if isinstance(partial, bytes) else None
            self.responses.append(AccountBaselineResponse(path, query, partial, {}, False, status))
            raise AccountBaselineReadError("baseline response could not be read",
                                           code="ACCOUNT_BASELINE_VERIFICATION_UNAVAILABLE",
                                           status_code=status, responses=self.responses) from exc
        self.responses.append(AccountBaselineResponse(path, query, raw, {}, len(raw) <= self.remaining, status))
        self.check(len(raw) <= self.remaining, "baseline response exceeds byte budget", "ACCOUNT_BASELINE_TOO_LARGE")
        self.remaining -= len(raw)
        try:
            envelope = json.loads(raw.decode("utf-8"), object_pairs_hook=_unique_object,
                                  parse_int=_json_integer, parse_float=_no_float, parse_constant=_no_float)
            # Validate escaped Unicode as well as raw UTF-8; preserve raw separately.
            _canonical(envelope)
        except (ValueError, UnicodeError, RecursionError):
            self.fail("invalid baseline JSON/UTF-8")
        self.check(isinstance(envelope, dict), "baseline envelope must be an object")
        self.responses[-1] = AccountBaselineResponse(path, query, raw, envelope, status_code=status)
        if status >= 400 or envelope.get("ok") is False:
            exc = error_from_payload(envelope, status_code=status)
            raise AccountBaselineReadError(exc.message, code=exc.code, request_id=exc.request_id,
                                           status_code=status, raw_response=envelope, responses=self.responses)
        self.check(envelope.get("ok") is True and isinstance(envelope.get("data"), dict), "missing successful baseline envelope")
        return envelope["data"]


def _query_evidence(reader, manifest, scope, expected_query_ids):
    """Check the published query proof structure, not broker economic semantics."""
    actions = QUERY_ACTIONS
    seen, messages, origins = set(), set(), set()
    for query in manifest["queries"]:
        reader.check(isinstance(query, dict), "invalid query proof")
        resource = query.get("resource")
        reader.check(isinstance(resource, str) and resource in actions and resource not in seen, "query resource missing or duplicate")
        seen.add(resource)
        reader.check(query.get("action") == actions[resource] and _text(query.get("origin_message_id"))
                     and query.get("status") == "completed" and query.get("last_page_seen") is True,
                     "query completion unproven", "ACCOUNT_BASELINE_COVERAGE_UNVERIFIED")
        reader.check(query["origin_message_id"] not in origins, "query command identity reused")
        if expected_query_ids is not None:
            reader.check(query["origin_message_id"] == expected_query_ids[resource],
                         "baseline belongs to a different query group", "ACCOUNT_BASELINE_QUERY_MISMATCH")
        origins.add(query["origin_message_id"])
        reader.check(_integer(query.get("connection_generation")) and all(query.get(key) == scope[key] for key in ("counter_session_id", "connection_generation", "trade_date")),
                     "query scope changed", "ACCOUNT_BASELINE_SCOPE_CHANGED")
        start, end = _instant(query.get("started_at")), _instant(query.get("completed_at"))
        reader.check(start is not None and end is not None and start <= end, "invalid query collection times")
        pages = query.get("pages")
        reader.check(isinstance(pages, list) and _integer(query.get("page_count")) and query["page_count"] == len(pages)
                     and len(pages) > 0 and _integer(query.get("row_count")), "missing query pages/counts")
        count = 0
        for index, page in enumerate(pages):
            reader.check(isinstance(page, dict), "invalid query source page")
            reader.check(_integer(page.get("page_index")) and page["page_index"] == index
                         and _integer(page.get("row_count")) and type(page.get("is_last")) is bool
                         and page["is_last"] == (index == len(pages) - 1), "query pages have gaps or invalid last page")
            reader.check(all(_text(page.get(k)) for k in ("message_id", "stream", "entry_id"))
                         and _digest(page.get("body_sha256")) and _instant(page.get("received_at")) is not None,
                         "missing source page identity/digest/time")
            reader.check(page["message_id"] not in messages, "query source message reused")
            messages.add(page["message_id"])
            count += page["row_count"]
        reader.check(count == query["row_count"], "query row count mismatch")
    reader.check(seen == set(actions), "required query evidence missing", "ACCOUNT_BASELINE_COVERAGE_UNVERIFIED")


def read_account_baseline(client, account_id, *, baseline_id=None, trade_date=None,
                          expected_environment, expected_query_ids=None, page_size=500, max_pages=1000,
                          max_rows=100000, max_bytes=MAX_BYTES):
    """Read one pinned publication; only the server can establish source coverage."""
    if not _text(account_id) or expected_environment not in ("test", "production"):
        raise ValueError("account and explicit expected_environment are required")
    if baseline_id is not None and (not _text(baseline_id) or baseline_id in ("current", "refresh", ".", "..")):
        raise ValueError("baseline_id must be a fixed publication identifier")
    if expected_query_ids is not None:
        if not isinstance(expected_query_ids, Mapping):
            raise ValueError("expected_query_ids must map each resource to its command message ID")
        expected_query_ids = dict(expected_query_ids)
        if (expected_query_ids.keys() != QUERY_ACTIONS.keys() or
                not all(_text(v) for v in expected_query_ids.values()) or
                len(set(expected_query_ids.values())) != len(QUERY_ACTIONS)):
            raise ValueError("expected_query_ids requires four distinct original command message IDs")
    day = canonical_date(trade_date).replace("-", "") if trade_date is not None else None
    if baseline_id is None and day is None:
        raise ValueError("trade_date is required for current baseline selection")
    for name, value, maximum in (("page_size", page_size, 500), ("max_pages", max_pages, 1000),
                                 ("max_rows", max_rows, 100000), ("max_bytes", max_bytes, MAX_BYTES)):
        if type(value) is not int or not 1 <= value <= maximum:
            raise ValueError(f"{name} must be 1..{maximum}")
    client.require_capabilities(CAPABILITY)
    reader = _Reader(client, max_bytes)
    check = reader.check
    base = f"/v1/accounts/{quote(account_id, safe='')}/baselines/"
    manifest = reader.get(base + quote(baseline_id, safe='')) if baseline_id is not None else reader.get(base + "current", {"trade_date": day})
    check(manifest.get("schema_version") == "relay.account_baseline.v1", "unsupported baseline schema")
    identity = manifest.get("baseline_id")
    check(_text(identity) and identity not in ("current", "refresh", ".", ".."), "missing fixed baseline ID")
    check(baseline_id is None or identity == baseline_id, "server substituted a different baseline", "ACCOUNT_BASELINE_SCOPE_CHANGED")
    scope = manifest.get("scope")
    check(isinstance(scope, dict), "missing baseline scope")
    check(scope.get("environment") == expected_environment and scope.get("account_id") == account_id
          and (day is None or scope.get("trade_date") == day), "baseline scope changed", "ACCOUNT_BASELINE_SCOPE_CHANGED")
    check(all(_text(scope.get(k)) for k in ("broker_id", "gateway_id", "counter_session_id"))
          and _integer(scope.get("connection_generation")) and scope["connection_generation"] > 0, "missing source identity")
    try:
        valid_day = canonical_date(scope.get("trade_date")).replace("-", "") == scope.get("trade_date")
    except (ValueError, TypeError):
        valid_day = False
    check(valid_day, "invalid source trade date")
    state = manifest.get("completeness")
    check(state in ("complete", "partial", "unavailable"), "invalid completeness")
    check(state == "complete", "baseline is not complete", "ACCOUNT_BASELINE_" + state.upper())
    generation, revision = manifest.get("publication_generation"), manifest.get("ledger_revision")
    check(_version(generation) and generation != "0" and _version(revision), "missing durable version strings")
    consistency = manifest.get("consistency")
    check(isinstance(consistency, dict), "missing consistency evidence")
    check(consistency.get("level") == "reconciled_current" and consistency.get("broker_atomic") is False
          and consistency.get("coverage_verified") is True and consistency.get("query_effects_reconciled") is True
          and manifest.get("missing_security_means_zero") is True, "baseline coverage is unverified", "ACCOUNT_BASELINE_COVERAGE_UNVERIFIED")
    check(isinstance(consistency.get("source_watermarks"), list) and bool(consistency["source_watermarks"])
          and all(isinstance(item, dict) for item in consistency["source_watermarks"])
          and isinstance(consistency.get("fill_coverage"), dict) and bool(consistency["fill_coverage"]),
          "missing source watermarks/fill coverage evidence", "ACCOUNT_BASELINE_COVERAGE_UNVERIFIED")
    check(isinstance(manifest.get("cash"), dict) and isinstance(manifest.get("queries"), list)
          and bool(manifest["queries"]) and isinstance(manifest.get("limitations"), list), "missing cash/query evidence")
    for key in ("cash_available", "cash_total", "frozen_cash", "frozen_fee"):
        cash = manifest["cash"]
        check(key in cash and (cash[key] is None or isinstance(cash[key], str)
              and re.fullmatch(r"-?(?:0|[1-9][0-9]*)(?:\.[0-9]+)?", cash[key]) is not None),
              "cash amounts must remain decimal strings or null")
    _query_evidence(reader, manifest, scope, expected_query_ids)
    times = [_instant(manifest.get(k)) for k in ("collection_started_at", "collection_completed_at", "published_at", "valid_until")]
    check(all(t is not None for t in times) and times[0] <= times[1] <= times[2] < times[3], "invalid collection/validity times")
    metadata = manifest.get("resources")
    check(isinstance(metadata, dict) and set(RESOURCES[:3]).issubset(metadata)
          and not set(metadata).difference(RESOURCES), "missing or unsupported resources")
    resources = {}
    fixed = base + quote(identity, safe='')
    for resource in RESOURCES:
        if resource not in metadata:
            continue
        meta = metadata[resource]
        check(isinstance(meta, dict) and meta.get("completeness") == "complete", "resource is incomplete", "ACCOUNT_BASELINE_PARTIAL")
        total = meta.get("total_rows")
        check(_integer(total) and _digest(meta.get("content_sha256")), "invalid resource count/digest")
        check(total <= max_rows, "resource exceeds row budget", "ACCOUNT_BASELINE_TOO_LARGE")
        rows, cursors, cursor = [], set(), ""
        digest = hashlib.sha256(b"[")
        for _ in range(max_pages):
            page = reader.get(fixed + "/" + resource, {"limit": page_size, "cursor": cursor})
            check(page.get("baseline_id") == identity and page.get("publication_generation") == generation
                  and page.get("ledger_revision") == revision and page.get("resource") == resource,
                  "page changed identity/version/resource", "ACCOUNT_BASELINE_SCOPE_CHANGED")
            items, count, offset = page.get("items"), page.get("count"), page.get("offset")
            check(isinstance(items, list) and all(isinstance(item, dict) for item in items)
                  and _integer(count) and _integer(offset) and _integer(page.get("total_rows")), "invalid resource page")
            check(count == len(items) and count <= page_size and offset == len(rows)
                  and page["total_rows"] == total and offset + count <= total, "page gap/overlap/count mismatch")
            check(hashlib.sha256(_canonical(items)).hexdigest() == page.get("page_sha256"), "page digest mismatch", "ACCOUNT_BASELINE_DIGEST_MISMATCH")
            complete, next_cursor = page.get("page_complete"), page.get("next_cursor")
            check(type(complete) is bool and isinstance(next_cursor, str) and len(next_cursor) <= 4096,
                  "invalid page completion/cursor")
            check(complete == (offset + count == total) and bool(next_cursor) != complete
                  and (count > 0 or complete), "page termination mismatch")
            for item in items:
                record_id = item.get("record_id")
                check(_text(record_id) and (not rows or record_id > rows[-1]["record_id"]),
                      "resource record identities duplicate or are not ordered")
                check("account_id" not in item or item["account_id"] == account_id,
                      "resource row belongs to a different account", "ACCOUNT_BASELINE_SCOPE_CHANGED")
                if rows:
                    digest.update(b",")
                digest.update(_canonical(item))
                rows.append(item)
            if complete:
                digest.update(b"]")
                check(digest.hexdigest() == meta["content_sha256"], "resource digest mismatch", "ACCOUNT_BASELINE_DIGEST_MISMATCH")
                break
            check(next_cursor not in cursors, "repeated page cursor")
            cursors.add(next_cursor)
            cursor = next_cursor
        else:
            reader.fail("resource exceeded page budget", "ACCOUNT_BASELINE_TOO_LARGE")
        resources[resource] = tuple(rows)
    validity = reader.get(fixed + "/validity")
    check(validity.get("baseline_id") == identity, "validity changed identity", "ACCOUNT_BASELINE_SCOPE_CHANGED")
    status = validity.get("status")
    check(status in ("current", "invalidated", "expired", "unverifiable"), "invalid validity status")
    check(isinstance(validity.get("reasons"), list) and all(isinstance(x, str) for x in validity["reasons"]), "missing validity reasons")
    checked = _instant(validity.get("checked_at"))
    check(checked is not None and checked >= times[2], "invalid server verification time")
    check(status == "current", "baseline is not currently valid", "ACCOUNT_BASELINE_" + status.upper())
    check(validity.get("current_ledger_revision") == revision and validity.get("valid_until") == manifest["valid_until"]
          and not validity["reasons"], "validity version/evidence changed", "ACCOUNT_BASELINE_INVALIDATED")
    check(checked < times[3], "baseline expired at server verification", "ACCOUNT_BASELINE_EXPIRED")
    return AccountBaselineSnapshot(manifest, resources, validity, tuple(reader.responses))
