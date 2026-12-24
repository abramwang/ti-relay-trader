"""HTTP client for the Relay Trader 9092 API."""

from __future__ import annotations

import json
import math
import os
import re
import socket
import threading
import time
import uuid
from datetime import date
from typing import Any, Callable, Iterable, Mapping, TypeVar, overload
from urllib import error as urlerror
from urllib import parse, request

from .errors import (
    RelayBrokerNotReadyError,
    RelayCapabilityError,
    RelayCommandOutcomeUnknownError,
    RelayConnectionError,
    RelayError,
    RelayPaginationError,
    RelayStreamDisconnectedError,
    RelayStreamGapError,
    RelayTimeoutError,
    error_from_payload,
)
from .models import (
    Account,
    AccountReadiness,
    AccountStatus,
    Asset,
    BatchCommandReceipt,
    BatchOrderOutcome,
    BatchOrderOutcomes,
    CommandReceipt,
    ComponentTransfer,
    Fill,
    FillPage,
    FeeRulePage,
    Order,
    OrderCancelAttempt,
    OrderCancelAttemptPage,
    OrderPage,
    OrderFeePage,
    OrderFeeRecord,
    Position,
    PositionPage,
    CommandStatus,
    RelayEvent,
    SchemaCatalog,
    StreamReconciliation,
)
from .streaming import iter_sse_events
from .position_baseline import (
    PositionBaselinePage,
    PositionBaselineSnapshot,
    canonical_date,
    invalid_baseline,
    position_baseline_digest,
)
from .account_baseline import (
    AccountBaselineSnapshot, CAPABILITY as BASELINE_CAPABILITY, MAX_BYTES as BASELINE_MAX_BYTES,
    QUERY_ACTIONS, read_account_baseline,
)
from .order_traffic import check_scope, validate_traffic
from .conditional import (ACCOUNT_CAPABILITIES, CAPABILITIES as CONDITIONAL_CAPABILITIES, ENVIRONMENT_HEADER, check_key,
                          cancel_publication, check_submit_command_id, conditional_environment,
                          account_series, conditional_receipt, validate_condition)


TERMINAL_STATUSES = {"filled", "cancelled", "rejected"}
SDK_VERSION = "0.1.53"
_REFRESH_ACTIONS = {**QUERY_ACTIONS, "fees": "fee.list.query"}
_REFRESH_RESULTS = {
    "account.asset.query": "asset_page", "account.positions.query": "position_page",
    "order.list.query": "order_page", "fill.list.query": "fill_page", "fee.list.query": "fee_page",
}
TRADING_SCHEMA_VERSION = "relay.trading.v1alpha1"
JOB_STATUS_ALIASES = {"completed": "succeeded"}
_DAILY_JOBS = {"pre_open_init", "post_close_capture", "post_close_settlement", "performance_daily", "performance_canonical"}
OrderStatusCallback = Callable[[Order, RelayEvent], object]
FillCallback = Callable[[Fill, RelayEvent], object]
CancelRejectedCallback = Callable[[RelayEvent], object]
StreamReconciliationCallback = Callable[[StreamReconciliation], object]
ReceiptT = TypeVar("ReceiptT", bound=CommandReceipt)


class CallbackSubscription:
    """Background callback subscription returned by ``on_*`` helpers."""

    def __init__(self, target: Callable[[threading.Event], None], *, daemon: bool = True) -> None:
        self._stop_event = threading.Event()
        self._target = target
        self._error: BaseException | None = None
        self._thread = threading.Thread(target=self._run, daemon=daemon)

    def start(self) -> "CallbackSubscription":
        self._thread.start()
        return self

    def stop(self) -> None:
        self._stop_event.set()

    def close(self) -> None:
        self.stop()

    def join(self, timeout: float | None = None) -> None:
        self._thread.join(timeout)

    @property
    def is_alive(self) -> bool:
        return self._thread.is_alive()

    @property
    def error(self) -> BaseException | None:
        return self._error

    def _run(self) -> None:
        try:
            self._target(self._stop_event)
        except BaseException as exc:  # noqa: BLE001 - surfaced through ``error``.
            self._error = exc


class RelayClient:
    """Client for relay's 9092 HTTP API."""

    def __init__(
        self,
        base_url: str | None = None,
        *,
        account_id: str | None = None,
        timeout: float = 10.0,
        api_key: str | None = None,
        trust_env: bool = False,
        opener: Any | None = None,
    ) -> None:
        self.base_url = (base_url or os.getenv("RELAY_BASE_URL") or "http://relay-trader.quantstage.com").rstrip("/")
        self.account_id = account_id or os.getenv("RELAY_ACCOUNT_ID") or ""
        self.timeout = timeout
        self.api_key = api_key or os.getenv("RELAY_API_KEY") or ""
        self.trust_env = trust_env
        self.opener = opener or (request.build_opener() if trust_env else request.build_opener(request.ProxyHandler({})))

    def list_accounts(
        self, *, environment: str | None = None, asset_class: str | None = None, require_profiled: bool = False
    ) -> list[Account]:
        """Discover securities accounts. Profile servers default to production.

        Explicit filters require server confirmation, never a retry without
        filters. They do not select a route for subsequent commands.
        Set require_profiled for consumers that require account routing.
        """
        if environment not in (None, "production", "test", "all"):
            raise ValueError("environment must be production, test or all")
        if asset_class not in (None, "securities"):
            raise ValueError("only securities account discovery is supported")
        data = self._request("GET", "/v1/accounts", query={"environment": environment, "asset_class": asset_class})
        scope = data.get("scope")
        rows = data.get("accounts")
        mismatch = RelayError("unverified account list scope", code="ACCOUNT_SCOPE_MISMATCH")
        if not isinstance(rows, list) or not all(isinstance(row, Mapping) for row in rows):
            raise mismatch
        if "scope" not in data and environment is None and asset_class is None and not require_profiled:
            # Pre-profile servers have no filter echo or guaranteed scope fields.
            legacy = [Account.from_dict(row) for row in rows]
            if (len({a.environment for a in legacy if a.environment}) > 1
                    or len({a.account_id for a in legacy}) != len(legacy)
                    or any(a.asset_class not in ("", "securities") or "performance_enabled" in a.raw for a in legacy)):
                raise mismatch
            return legacy
        if (not isinstance(scope, Mapping) or not isinstance(scope.get("profiled"), bool)
                or (require_profiled and not scope["profiled"])):
            raise mismatch
        selected = scope.get("environment")
        allowed = (environment,) if environment else (("production",) if scope["profiled"] else ("production", "test"))
        if selected not in allowed or scope.get("asset_class") != "securities":
            raise mismatch
        seen: set[str] = set()
        accounts: list[Account] = []
        for row in rows:
            account = Account.from_dict(row)
            if (not account.account_id or account.account_id.strip() != account.account_id
                    or row.get("account_id") != account.account_id or account.account_id in seen
                    or account.asset_class != "securities"
                    or account.environment not in ("production", "test")
                    or (selected != "all" and account.environment != selected)
                    or (scope["profiled"] and account.performance_enabled is None)
                    or (account.performance_enabled and (
                        account.environment != "production" or account.simulated or not account.enabled))
                    or (scope["profiled"] and selected == "production" and account.simulated)):
                raise mismatch
            seen.add(account.account_id)
            accounts.append(account)
        return accounts

    def status(self) -> Mapping[str, Any]:
        """Return relay service and dependency health from ``GET /v1/status``."""

        return self._request("GET", "/v1/status")

    def get_fee_rules(
        self,
        account_id: str | None = None,
        *,
        effective_on: str | None = None,
        status: str | None = "active",
        limit: int = 500,
        require_complete: bool = True,
        expected_account: Account | None = None,
    ) -> FeeRulePage:
        """Read published rules with audit metadata; never infer rates or write rules."""

        if isinstance(limit, bool) or not isinstance(limit, int) or not 1 <= limit <= 500:
            raise ValueError("fee rule limit must be an integer between 1 and 500")
        if status not in (None, "", "active", "draft", "retired"):
            raise ValueError("invalid fee rule status")
        selected = account_id or self.account_id or None
        if expected_account is not None:
            if not selected or expected_account.account_id != selected:
                raise ValueError("expected_account does not match account_id")
            day = canonical_date(effective_on) if effective_on else ""
        envelope = self._request_envelope(
            "GET", "/v1/performance/fee-rules",
            query={
                "account_id": selected,
                "effective_on": effective_on, "status": status, "limit": limit,
            },
        )
        if expected_account is not None:
            data = envelope.get("data")
            if envelope.get("ok") is not True or not isinstance(data, Mapping):
                raise RelayError("invalid fee response", code="FEE_RULE_RESPONSE_INVALID")
            check_scope(data.get("scope"), expected_account)
            query = data.get("query")
            rules = data.get("rules")
            if (not isinstance(query, Mapping) or query.get("account_id") != selected
                    or query.get("status") != (status or "") or query.get("effective_on") != day
                    or type(query.get("limit")) is not int or query["limit"] != limit
                    or type(data.get("count")) is not int or type(data.get("is_complete")) is not bool
                    or not isinstance(rules, list) or len(rules) > limit
                    or any(not isinstance(r, Mapping) or r.get("account_id") != selected
                           or (status and r.get("status") != status) or (day and not _effective_fee(r, day))
                           for r in rules)):
                raise RelayError("unverified fee rule selection", code="FEE_RULE_RESPONSE_INVALID")
        page = FeeRulePage.from_envelope(envelope)
        if page.count != len(page.rules):
            raise RelayPaginationError(
                "fee rule response count does not match rules",
                code="FEE_RULE_RESPONSE_INVALID", request_id=page.request_id or None,
                raw_response=page.raw,
            )
        if require_complete and page.is_complete is not True:
            raise RelayPaginationError(
                "fee rule list is truncated or completeness is unknown; narrow account/date filters",
                code="FEE_RULE_LIST_INCOMPLETE", request_id=page.request_id or None,
                raw_response=page.raw,
            )
        return page

    def get_order_traffic(
        self, account_id: str | None = None, *, expected_account: Account, trade_date: str,
        expected_baseline: AccountBaselineSnapshot | None = None, require_complete: bool = True,
    ) -> Mapping[str, Any]:
        """Read a short-lived publication snapshot. No reservation or automatic retry."""
        selected = self._resolve_account(account_id)
        if (not isinstance(selected, str) or selected != selected.strip() or selected in (".", "..")
                or any(c in selected for c in "/%?#") or expected_account.account_id != selected):
            raise ValueError("explicit matching account required")
        day = canonical_date(trade_date)
        envelope = self._request_envelope("GET", f"/v1/accounts/{parse.quote(selected, safe='')}/order-traffic")
        return validate_traffic(envelope, expected_account, day, expected_baseline, require_complete)

    def get_account_operations(self, account_id: str | None = None) -> Mapping[str, Any]:
        """Read one securities gateway. Reject the legacy all-account snapshot."""

        account_id = self._resolve_account(account_id)
        data = self._request("GET", "/v1/operations/status", query={"account_id": account_id})
        gateways = data.get("gateways")
        if (data.get("account_id") != account_id or data.get("asset_class") != "securities"
                or data.get("environment") not in ("production", "test")
                or not isinstance(gateways, list) or len(gateways) != 1
                or not isinstance(gateways[0], Mapping) or gateways[0].get("account_id") != account_id):
            raise RelayError("unverified operations scope", code="ACCOUNT_SCOPE_MISMATCH")
        return data

    def get_account_lifecycle(self, account_id: str | None = None) -> Mapping[str, Any]:
        """Return recorded account decisions, not a trading permission or a complete timeline."""

        account_id = self._resolve_account(account_id)
        data = self._request("GET", f"/v1/accounts/{parse.quote(account_id, safe='')}/performance/lifecycle")
        env, events = data.get("environment"), data.get("events")
        if (data.get("account_id") != account_id or env not in ("production", "test")
                or not isinstance(events, list)
                or any(not isinstance(e, Mapping) or e.get("account_id") != account_id
                       or e.get("environment") != env for e in events)):
            raise RelayError("unverified lifecycle scope", code="ACCOUNT_SCOPE_MISMATCH")
        return data

    def get_account_status(
        self,
        account_id: str | None = None,
        *,
        expected_environment: str,
        required_capabilities: Iterable[str] = (),
    ) -> AccountStatus:
        """Check the selected securities account only. Never fall back to global status/schema."""
        scope = self.account_id if account_id is None else account_id
        if (not isinstance(scope, str) or not scope or scope != scope.strip() or scope in (".", "..")
                or any(c in scope for c in "/%?#") or expected_environment not in ("production", "test")):
            raise ValueError("explicit account and expected production/test environment required")
        if isinstance(required_capabilities, str):
            raise ValueError("required_capabilities must be a collection of names")
        data = self._request("GET", f"/v1/accounts/{parse.quote(scope, safe='')}/status")
        row = data.get("account")
        if (not isinstance(row, Mapping) or row.get("account_id") != scope
                or row.get("environment") != expected_environment or row.get("asset_class") != "securities"
                or not all(isinstance(row.get(k), str) and row[k] and row[k] == row[k].strip()
                           for k in ("broker_id", "gateway_id"))
                or not all(isinstance(row.get(k), bool) for k in ("enabled", "trading_enabled", "simulated"))
                or (expected_environment == "production" and row["simulated"])):
            raise RelayError("unverified account status scope", code="ACCOUNT_SCOPE_MISMATCH")
        status, checks, caps = data.get("status"), data.get("dependencies"), data.get("capabilities")
        if (status not in ("ok", "degraded") or not isinstance(checks, Mapping)
                or not {"database", "redis", "worker", "event_bridge"}.issubset(checks)
                or not all(isinstance(c, Mapping) and isinstance(c.get("status"), str) and c["status"]
                           for c in checks.values())
                or (status == "ok" and any(c["status"] != "ok" or c.get("configured") is not True for c in checks.values()))
                or not isinstance(caps, list) or not all(isinstance(c, str) and c.strip() for c in caps)):
            raise RelayError("invalid account service status", code="INVALID_ACCOUNT_STATUS")
        schema = self._check_capabilities(SchemaCatalog.from_dict(data), required_capabilities, TRADING_SCHEMA_VERSION)
        return AccountStatus(Account.from_dict(row), status, schema, checks)

    def get_account_readiness(
        self,
        account_id: str | None = None,
        *,
        force: bool = False,
        expected_account: Account | None = None,
    ) -> AccountReadiness:
        """Return account-level OC and order-entry readiness."""

        account_id = self._resolve_account(account_id)
        if expected_account is not None and expected_account.account_id != account_id:
            raise ValueError("expected_account does not match account_id")
        data = self._request(
            "GET",
            f"/v1/accounts/{parse.quote(account_id)}/readiness",
            query={"force": force},
        )
        row = data.get("readiness", data)
        if not isinstance(row, Mapping) or row.get("account_id") != account_id:
            raise RelayError("unverified readiness scope", code="ACCOUNT_SCOPE_MISMATCH")
        if expected_account is not None and any(
            not getattr(expected_account, k) or row.get(k) != getattr(expected_account, k)
            for k in ("environment", "broker_id", "gateway_id")
        ):
            raise RelayError("readiness binding changed", code="ACCOUNT_SCOPE_MISMATCH")
        return AccountReadiness.from_dict(row)

    def verify_ready(
        self,
        account_id: str | None = None,
        *,
        force: bool = True,
    ) -> AccountReadiness:
        """Fail closed unless the account can currently accept new orders."""

        readiness = self.get_account_readiness(account_id, force=force)
        if readiness.order_entry_ready:
            return readiness
        reason = readiness.order_entry_block_reason or "ORDER_ENTRY_NOT_READY"
        raise RelayBrokerNotReadyError(
            f"account {readiness.account_id} is not ready for order entry: {reason}",
            code=reason,
            raw_response=readiness.raw,
        )

    def get_schema(self) -> SchemaCatalog:
        """Return Relay's machine-readable trading schema and capabilities."""

        return SchemaCatalog.from_dict(self._request("GET", "/v1/schema"))

    def require_capabilities(
        self,
        *capabilities: str,
        schema_version: str = TRADING_SCHEMA_VERSION,
    ) -> SchemaCatalog:
        """Fail closed unless Relay advertises the required SDK contract."""

        return self._check_capabilities(self.get_schema(), capabilities, schema_version)

    @staticmethod
    def _check_capabilities(catalog: SchemaCatalog, capabilities: Iterable[str], schema_version: str) -> SchemaCatalog:
        if schema_version and catalog.version != schema_version:
            raise RelayCapabilityError(
                f"relay schema {catalog.version!r} is incompatible with required {schema_version!r}",
                code="SCHEMA_VERSION_MISMATCH",
                raw_response=catalog.raw,
            )
        required = tuple(dict.fromkeys(str(item).strip() for item in capabilities if str(item).strip()))
        missing = tuple(item for item in required if not catalog.supports(item))
        if missing:
            raise RelayCapabilityError(
                f"relay is missing required capabilities: {', '.join(missing)}",
                code="CAPABILITY_MISSING",
                raw_response={"required": required, "available": catalog.capabilities},
            )
        return catalog

    def get_asset(self, account_id: str | None = None, *, enrich: bool | None = None) -> Asset:
        account_id = self._resolve_account(account_id)
        data = self._request(
            "GET",
            f"/v1/accounts/{parse.quote(account_id)}/asset",
            query={"enrich": enrich},
        )
        return Asset.from_dict(data.get("asset", data))

    def get_asset_raw(self, account_id: str | None = None) -> Asset:
        """Return the locally stored broker asset without market-data enrichment."""

        return self.get_asset(account_id, enrich=False)

    def get_positions(
        self,
        account_id: str | None = None,
        *,
        symbol: str | None = None,
        exchange: str | None = None,
        trade_date: str | None = None,
        date_from: str | None = None,
        date_to: str | None = None,
        snapshot_type: str | None = None,
        history: bool | None = None,
        enrich: bool | None = None,
        refresh: bool = False,
    ) -> list[Position]:
        """Read all ledger pages without an age limit. Optionally refresh current holdings once."""
        if not isinstance(refresh, bool):
            raise ValueError("refresh must be a boolean")
        if refresh:
            if history or trade_date or date_from or date_to or snapshot_type:
                raise ValueError("refresh is only supported for current positions")
            self._refresh_current_positions(self._resolve_account(account_id))
        return list(self.iter_positions(
            account_id,
            symbol=symbol,
            exchange=exchange,
            trade_date=trade_date,
            date_from=date_from,
            date_to=date_to,
            snapshot_type=snapshot_type,
            history=history,
            enrich=enrich,
        ))

    def get_positions_page(
        self,
        account_id: str | None = None,
        *,
        symbol: str | None = None,
        exchange: str | None = None,
        trade_date: str | None = None,
        date_from: str | None = None,
        date_to: str | None = None,
        snapshot_type: str | None = None,
        history: bool | None = None,
        enrich: bool | None = None,
        limit: int | None = 500,
        cursor: str | None = None,
    ) -> PositionPage:
        """Return one typed current or historical position page."""

        account_id = self._resolve_account(account_id)
        path = f"/v1/accounts/{parse.quote(account_id)}/positions"
        if history:
            path += "/history"
        envelope = self._request_envelope(
            "GET",
            path,
            query={
                "symbol": symbol,
                "exchange": exchange,
                "trade_date": trade_date,
                "date_from": date_from,
                "date_to": date_to,
                "snapshot_type": snapshot_type,
                "history": history,
                "enrich": enrich,
                "limit": limit,
                "cursor": cursor,
            },
        )
        page = PositionPage.from_envelope(envelope)
        data = envelope.get("data")
        if (not isinstance(data, Mapping) or not isinstance(data.get("positions"), list)
                or len(page.items) != len(data["positions"])
                or page.query.get("account_id", account_id) != account_id
                or any(item.account_id != account_id for item in page.items)):
            raise RelayPaginationError("invalid positions or account scope", code="INVALID_POSITION_PAGE",
                                       request_id=page.request_id or None, raw_response=envelope)
        return page

    def iter_positions(
        self,
        account_id: str | None = None,
        *,
        symbol: str | None = None,
        exchange: str | None = None,
        trade_date: str | None = None,
        date_from: str | None = None,
        date_to: str | None = None,
        snapshot_type: str | None = None,
        history: bool | None = None,
        enrich: bool | None = None,
        page_size: int = 500,
        cursor: str | None = None,
        max_pages: int = 1000,
        max_items: int | None = None,
    ) -> Iterable[Position]:
        """Iterate positions until the server returns an empty cursor."""

        return _iterate_pages(
            lambda next_cursor: self.get_positions_page(
                account_id,
                symbol=symbol,
                exchange=exchange,
                trade_date=trade_date,
                date_from=date_from,
                date_to=date_to,
                snapshot_type=snapshot_type,
                history=history,
                enrich=enrich,
                limit=page_size,
                cursor=next_cursor,
            ),
            cursor=cursor,
            max_pages=max_pages,
            max_items=max_items,
        )

    def iter_position_pages(
        self,
        account_id: str | None = None,
        *,
        symbol: str | None = None,
        exchange: str | None = None,
        trade_date: str | None = None,
        date_from: str | None = None,
        date_to: str | None = None,
        snapshot_type: str | None = None,
        history: bool | None = None,
        enrich: bool | None = None,
        page_size: int = 500,
        cursor: str | None = None,
        max_pages: int = 1000,
    ) -> Iterable[PositionPage]:
        """Iterate complete position pages while retaining every audit envelope."""

        return _iterate_page_objects(
            lambda next_cursor: self.get_positions_page(
                account_id,
                symbol=symbol,
                exchange=exchange,
                trade_date=trade_date,
                date_from=date_from,
                date_to=date_to,
                snapshot_type=snapshot_type,
                history=history,
                enrich=enrich,
                limit=page_size,
                cursor=next_cursor,
            ),
            cursor=cursor,
            max_pages=max_pages,
        )

    def get_position_baseline_page(
        self,
        account_id: str | None = None,
        *,
        trade_date: str,
        snapshot_type: str = "close",
        baseline_id: str | None = None,
        cursor: str | None = None,
        limit: int = 500,
        expected_environment: str | None = None,
        account_ids: Iterable[str] | None = None,
        require_complete: bool = True,
    ) -> PositionBaselinePage:
        """GET a fixed-generation opening or closing page, retaining all evidence."""

        account_id = self._resolve_account(account_id)
        day = canonical_date(trade_date)
        if isinstance(limit, bool) or not isinstance(limit, int) or not 1 <= limit <= 500:
            raise ValueError("limit must be 1..500")
        if expected_environment not in (None, "production", "test"):
            raise ValueError("expected_environment must be production or test")
        if snapshot_type not in ("open", "close"):
            raise ValueError("snapshot_type must be open or close")
        query = {"trade_date": day, "snapshot_type": snapshot_type, "baseline_id": baseline_id, "cursor": cursor, "limit": limit}
        ids = None
        if account_ids is not None:
            ids = self._job_account_ids(account_ids)
            if account_id not in ids or expected_environment == "test":
                raise ValueError("baseline requires the original production account group")
            expected_environment = "production"
            query["account_ids"] = ",".join(ids)
        envelope = self._request_envelope(
            "GET", f"/v1/accounts/{parse.quote(account_id)}/positions/baseline",
            query=query,
        )
        page = PositionBaselinePage.from_envelope(envelope)
        b = page.baseline
        if b.account_id != account_id or b.trade_date != day or b.snapshot_type != snapshot_type or not b.broker_id or not b.gateway_id:
            raise invalid_baseline("returned baseline scope does not match the request", envelope, "POSITION_BASELINE_SCOPE_MISMATCH")
        if page.query.get("account_ids") != ids or (expected_environment is not None and b.environment != expected_environment):
            raise invalid_baseline("returned baseline environment or group does not match", envelope, "POSITION_BASELINE_SCOPE_MISMATCH")
        expected_query = {"account_id": account_id, "broker_id": b.broker_id, "gateway_id": b.gateway_id, "trade_date": day, "snapshot_type": snapshot_type, "limit": limit, "cursor": cursor or "", "baseline_id": baseline_id or ""}
        if any(page.query.get(key) != value for key, value in expected_query.items()) or page.query.get("environment") != b.environment or page.count > limit:
            raise invalid_baseline("baseline query echo/count does not match", envelope)
        if baseline_id and b.baseline_id != baseline_id:
            raise invalid_baseline("baseline generation changed", envelope, "POSITION_BASELINE_CHANGED")
        if require_complete and not b.is_complete:
            raise invalid_baseline("historical full-account baseline is not proven complete", envelope, "POSITION_BASELINE_INCOMPLETE")
        return page

    def get_position_baseline(
        self,
        account_id: str | None = None,
        *,
        trade_date: str,
        snapshot_type: str = "close",
        baseline_id: str | None = None,
        page_size: int = 500,
        max_pages: int = 1000,
        max_rows: int = 100000,
        expected_environment: str | None = None,
        account_ids: Iterable[str] | None = None,
    ) -> PositionBaselineSnapshot:
        """Verify the requested open or close for planning; never refresh or fall back."""

        if isinstance(max_pages, bool) or not isinstance(max_pages, int) or not 1 <= max_pages <= 1000:
            raise ValueError("max_pages must be 1..1000")
        if isinstance(max_rows, bool) or not isinstance(max_rows, int) or not 1 <= max_rows <= 100000:
            raise ValueError("max_rows must be 1..100000")
        rows, pages, seen_cursors = [], [], set()
        ids = self._job_account_ids(account_ids) if account_ids is not None else None
        cursor = None
        metadata = None
        for _ in range(max_pages):
            page = self.get_position_baseline_page(
                account_id, trade_date=trade_date, snapshot_type=snapshot_type, baseline_id=baseline_id, cursor=cursor, limit=page_size,
                expected_environment=expected_environment, account_ids=ids,
            )
            b = page.baseline
            if metadata is None:
                metadata = b
                baseline_id = b.baseline_id
                expected_environment = b.environment
                if b.total_rows > max_rows:
                    raise invalid_baseline("baseline exceeds the caller's row limit", page.raw, "POSITION_BASELINE_TOO_LARGE")
            elif b.raw != metadata.raw:
                raise invalid_baseline("baseline evidence changed between pages", page.raw, "POSITION_BASELINE_CHANGED")
            if page.offset != len(rows):
                raise invalid_baseline("baseline page offset has gaps or overlaps", page.raw)
            for row in page.positions:
                if rows and row.security_id <= rows[-1].security_id:
                    raise invalid_baseline("baseline securities duplicate or sorting changed", page.raw)
                rows.append(row)
            pages.append(page)
            if page.page_complete:
                if len(rows) != metadata.total_rows or position_baseline_digest(rows) != metadata.content_sha256:
                    raise invalid_baseline("baseline total/digest does not match", page.raw, "POSITION_BASELINE_DIGEST_MISMATCH")
                return PositionBaselineSnapshot(metadata, tuple(rows), tuple(pages))
            if page.next_cursor in seen_cursors:
                raise invalid_baseline("baseline cursor did not advance", page.raw)
            seen_cursors.add(page.next_cursor)
            cursor = page.next_cursor
        raise invalid_baseline("baseline exceeded max_pages without completion", pages[-1].raw, "POSITION_BASELINE_INCOMPLETE")

    def get_account_baseline(
        self, account_id: str | None = None, *, baseline_id: str,
        expected_environment: str, trade_date: str | None = None,
        expected_query_ids: Mapping[str, str] | None = None,
        page_size: int = 500, max_pages: int = 1000,
        max_rows: int = 100000, max_bytes: int = BASELINE_MAX_BYTES,
    ) -> AccountBaselineSnapshot:
        """GET-only fixed-ID reader; optionally pin the four original query IDs.

        Read every resource and final validity without resolving latest, refreshing
        the counter, or granting execution. Errors retain all received evidence.
        """
        if not isinstance(baseline_id, str) or not baseline_id:
            raise ValueError("baseline_id is required; fixed reads never resolve latest")
        return read_account_baseline(
            self, self._resolve_account(account_id), baseline_id=baseline_id,
            trade_date=trade_date, expected_environment=expected_environment,
            expected_query_ids=expected_query_ids,
            page_size=page_size, max_pages=max_pages, max_rows=max_rows, max_bytes=max_bytes,
        )

    def get_current_account_baseline(
        self, account_id: str | None = None, *, trade_date: str,
        expected_environment: str, page_size: int = 500, max_pages: int = 1000,
        expected_query_ids: Mapping[str, str] | None = None,
        max_rows: int = 100000, max_bytes: int = BASELINE_MAX_BYTES,
    ) -> AccountBaselineSnapshot:
        """Resolve current once, optionally verifying resource -> original command message ID."""
        return read_account_baseline(
            self, self._resolve_account(account_id), trade_date=trade_date,
            expected_query_ids=expected_query_ids,
            expected_environment=expected_environment, page_size=page_size,
            max_pages=max_pages, max_rows=max_rows, max_bytes=max_bytes,
        )

    def refresh_account_baseline(
        self, account_id: str | None = None, *, trade_date: str, expected_environment: str,
        request_prefix: str, on_receipt: Callable[[str, CommandReceipt], None],
    ) -> AccountBaselineSnapshot:
        """Explicitly collect four sequential queries and read exactly their baseline.

        Use a fresh, persisted prefix per run. Save each receipt in on_receipt
        before its status is polled. Failure never starts another group.
        """
        if (not callable(on_receipt) or not isinstance(request_prefix, str)
                or not re.fullmatch(r"[A-Za-z0-9][A-Za-z0-9_.:-]{0,117}", request_prefix)
                or (request_prefix + "-").startswith("hx-")):
            raise ValueError("a receipt handler and a fresh 1..118 character request prefix are required")
        if not trade_date:
            raise ValueError("trade_date is required")
        status = self.get_account_status(
            account_id, expected_environment=expected_environment,
            required_capabilities=("accounts.query_refresh.v1", BASELINE_CAPABILITY),
        )
        if status.status != "ok" or not status.account.enabled:
            raise RelayError("account unavailable for refresh", code="ACCOUNT_REFRESH_UNAVAILABLE")
        selected = status.account.account_id
        ids: dict[str, str] = {}
        # The last four commands must be contiguous. A replay is not a new observation.
        for kind in ("orders", "fills", "asset", "positions"):
            receipt = self._refresh(kind, selected, f"{request_prefix}-{kind}", trade_date)
            on_receipt(kind, receipt)
            if receipt.replayed or receipt.message_id in ids.values():
                raise RelayError("not a fresh query group", code="REFRESH_GROUP_REUSED",
                                 request_id=receipt.request_id, raw_response=receipt.raw)
            ids[kind] = receipt.message_id
            self.wait_for_refresh(receipt, account_id=selected)
        return self.get_current_account_baseline(
            selected, trade_date=trade_date, expected_environment=expected_environment,
            expected_query_ids=ids,
        )

    def get_positions_raw(self, account_id: str | None = None, *, refresh: bool = False) -> list[Position]:
        """Return locally stored broker positions without names, quotes, or PnL enrichment."""

        return self.get_positions(account_id, enrich=False, refresh=refresh)

    def _refresh_current_positions(self, account_id: str) -> None:
        receipt = self.refresh_positions(account_id)
        if receipt.action != _REFRESH_ACTIONS["positions"]:
            raise RelayError("unverified positions refresh receipt", code="INVALID_REFRESH_RECEIPT",
                             raw_response=receipt.raw)
        self.wait_for_refresh(receipt, account_id=account_id)

    def wait_for_refresh(
        self, receipt: CommandReceipt, *, account_id: str | None = None, timeout: float = 60,
    ) -> CommandStatus:
        """Poll only this refresh's status. Never repeat a POST or select another account."""
        account_id = self.account_id if account_id is None else account_id
        action = receipt.action
        if (not account_id or receipt.account_id != account_id or action not in _REFRESH_RESULTS or
                not receipt.message_id or receipt.message_id.strip() != receipt.message_id):
            raise RelayError("unverified refresh receipt", code="INVALID_REFRESH_RECEIPT",
                             raw_response=receipt.raw)
        if type(timeout) not in (int, float) or not math.isfinite(timeout) or timeout <= 0:
            raise ValueError("timeout must be a positive finite number")
        # Preserve existing error codes for get_positions_raw(refresh=True).
        prefix = "POSITION" if action == _REFRESH_ACTIONS["positions"] else "QUERY"
        deadline = time.monotonic() + timeout
        while True:
            result = self.get_command_status(receipt.message_id, account_id=account_id)
            if (result.state == "completed" and result.raw.get("terminal") is True and result.raw.get("success") is True
                    and result.raw.get("contradictory", False) is False and type(result.raw.get("terminal_count")) is int
                    and result.account_id == account_id and result.action == action
                    and result.expected_result_type == _REFRESH_RESULTS[action] and result.terminal_count == 1
                    and all(not r.request_id or not receipt.request_id or r.request_id == receipt.request_id
                            for r in result.replies)):
                return result
            if (result.state not in ("pending", "partial") or result.terminal or result.success
                    or result.contradictory or result.terminal_count or result.action not in ("", action)
                    or result.expected_result_type not in ("", _REFRESH_RESULTS[action])):
                raise RelayError(f"{action} not confirmed: {receipt.message_id} ({result.state})",
                                 code=f"{prefix}_REFRESH_FAILED", raw_response=result.raw)
            remaining = deadline - time.monotonic()
            if remaining <= 0:
                raise RelayTimeoutError(f"{action} still pending: {receipt.message_id}",
                                        code=f"{prefix}_REFRESH_PENDING", raw_response=result.raw)
            time.sleep(min(0.5, remaining))

    def refresh_asset(self, account_id: str | None = None, *, request_id: str | None = None,
                      trade_date: str | None = None) -> CommandReceipt:
        return self._refresh("asset", account_id, request_id, trade_date)

    def refresh_positions(self, account_id: str | None = None, *, request_id: str | None = None,
                          trade_date: str | None = None) -> CommandReceipt:
        return self._refresh("positions", account_id, request_id, trade_date)

    def refresh_orders(self, account_id: str | None = None, *, request_id: str | None = None,
                       trade_date: str | None = None) -> CommandReceipt:
        return self._refresh("orders", account_id, request_id, trade_date)

    def refresh_fills(self, account_id: str | None = None, *, request_id: str | None = None,
                      trade_date: str | None = None) -> CommandReceipt:
        return self._refresh("fills", account_id, request_id, trade_date)

    def refresh_fees(self, account_id: str | None = None, *, request_id: str | None = None,
                     trade_date: str | None = None) -> CommandReceipt:
        """Ask OC for order-level fees for its current broker trading day."""

        return self._refresh("fees", account_id, request_id, trade_date)

    def get_command_status(self, origin_message_id: str, *, account_id: str | None = None) -> CommandStatus:
        """Read one command's archived replies. Profile servers require an account.

        Use the explicit account or the client's default. Only clients with
        neither retain the legacy unscoped lookup; never retry without scope.
        """

        message_id = str(origin_message_id).strip()
        if not message_id:
            raise ValueError("origin_message_id is required")
        scope = self.account_id if account_id is None else account_id
        if not isinstance(scope, str) or scope.strip() != scope or (account_id is not None and not scope):
            raise ValueError("invalid account_id")
        data = self._request(
            "GET", f"/v1/command-status/{parse.quote(message_id, safe='')}",
            query={"account_id": scope} if scope else None,
        )
        mismatch = RelayError("unverified command status scope", code="ACCOUNT_SCOPE_MISMATCH")
        if data.get("origin_message_id") != message_id:
            raise mismatch
        if scope:
            for field in ("replies", "cancel_attempts"):
                rows = data.get(field, [])
                if not isinstance(rows, list) or any(
                    not isinstance(row, Mapping) or row.get("account_id") != scope for row in rows
                ):
                    raise mismatch
            # The ledger has no owner to echo before the first observation.
            empty_pending = (
                "account_id" not in data and data.get("state") == "pending"
                and data.get("terminal") is False and data.get("success") is False
                and data.get("contradictory", False) is False
                and data.get("reply_count") == 0 and data.get("terminal_count") == 0
                and data.get("replies") == [] and not data.get("cancel_attempts")
            )
            if data.get("account_id") != scope and not empty_pending:
                raise mismatch
        return CommandStatus.from_dict(data)

    def list_orders(
        self,
        *,
        account_id: str | None = None,
        gateway_order_id: str | None = None,
        origin_message_id: str | None = None,
        symbol: str | None = None,
        exchange: str | None = None,
        status: str | None = None,
        trade_date: str | None = None,
        date_from: str | None = None,
        date_to: str | None = None,
        history: bool | None = None,
        enrich: bool | None = None,
        limit: int | None = 100,
    ) -> list[Order]:
        return list(
            self.list_orders_page(
                account_id=account_id,
                gateway_order_id=gateway_order_id,
                origin_message_id=origin_message_id,
                symbol=symbol,
                exchange=exchange,
                status=status,
                trade_date=trade_date,
                date_from=date_from,
                date_to=date_to,
                history=history,
                enrich=enrich,
                limit=limit,
            ).items
        )

    def list_orders_page(
        self,
        *,
        account_id: str | None = None,
        gateway_order_id: str | None = None,
        origin_message_id: str | None = None,
        symbol: str | None = None,
        exchange: str | None = None,
        status: str | None = None,
        trade_date: str | None = None,
        date_from: str | None = None,
        date_to: str | None = None,
        history: bool | None = None,
        enrich: bool | None = None,
        limit: int | None = 100,
        cursor: str | None = None,
    ) -> OrderPage:
        """Return one typed current or historical order page."""

        query = {
            "account_id": account_id or self.account_id or None,
            "gateway_order_id": gateway_order_id,
            "origin_message_id": origin_message_id,
            "symbol": symbol,
            "exchange": exchange,
            "status": status,
            "trade_date": trade_date,
            "date_from": date_from,
            "date_to": date_to,
            "history": history,
            "enrich": enrich,
            "limit": limit,
            "cursor": cursor,
        }
        path = "/v1/history/orders" if history else "/v1/orders"
        envelope = self._request_envelope("GET", path, query=query)
        return OrderPage.from_envelope(envelope)

    def iter_orders(
        self,
        *,
        account_id: str | None = None,
        gateway_order_id: str | None = None,
        origin_message_id: str | None = None,
        symbol: str | None = None,
        exchange: str | None = None,
        status: str | None = None,
        trade_date: str | None = None,
        date_from: str | None = None,
        date_to: str | None = None,
        history: bool | None = None,
        enrich: bool | None = None,
        page_size: int = 500,
        cursor: str | None = None,
        max_pages: int = 1000,
        max_items: int | None = None,
    ) -> Iterable[Order]:
        """Iterate orders with cursor-loop, query-drift, and bound checks."""

        return _iterate_pages(
            lambda next_cursor: self.list_orders_page(
                account_id=account_id,
                gateway_order_id=gateway_order_id,
                origin_message_id=origin_message_id,
                symbol=symbol,
                exchange=exchange,
                status=status,
                trade_date=trade_date,
                date_from=date_from,
                date_to=date_to,
                history=history,
                enrich=enrich,
                limit=page_size,
                cursor=next_cursor,
            ),
            cursor=cursor,
            max_pages=max_pages,
            max_items=max_items,
        )

    def iter_order_pages(
        self,
        *,
        account_id: str | None = None,
        gateway_order_id: str | None = None,
        origin_message_id: str | None = None,
        symbol: str | None = None,
        exchange: str | None = None,
        status: str | None = None,
        trade_date: str | None = None,
        date_from: str | None = None,
        date_to: str | None = None,
        history: bool | None = None,
        enrich: bool | None = None,
        page_size: int = 500,
        cursor: str | None = None,
        max_pages: int = 1000,
    ) -> Iterable[OrderPage]:
        """Iterate complete order pages while retaining every audit envelope."""

        return _iterate_page_objects(
            lambda next_cursor: self.list_orders_page(
                account_id=account_id,
                gateway_order_id=gateway_order_id,
                origin_message_id=origin_message_id,
                symbol=symbol,
                exchange=exchange,
                status=status,
                trade_date=trade_date,
                date_from=date_from,
                date_to=date_to,
                history=history,
                enrich=enrich,
                limit=page_size,
                cursor=next_cursor,
            ),
            cursor=cursor,
            max_pages=max_pages,
        )

    def list_cancel_attempts(
        self,
        *,
        account_id: str | None = None,
        gateway_order_id: str | None = None,
        status: str | None = None,
        trade_date: str | None = None,
        date_from: str | None = None,
        date_to: str | None = None,
        limit: int | None = 100,
    ) -> list[OrderCancelAttempt]:
        """Return one page of persisted cancel-attempt evidence."""

        return list(
            self.list_cancel_attempts_page(
                account_id=account_id,
                gateway_order_id=gateway_order_id,
                status=status,
                trade_date=trade_date,
                date_from=date_from,
                date_to=date_to,
                limit=limit,
            ).items
        )

    def list_cancel_attempts_page(
        self,
        *,
        account_id: str | None = None,
        gateway_order_id: str | None = None,
        status: str | None = None,
        trade_date: str | None = None,
        date_from: str | None = None,
        date_to: str | None = None,
        limit: int | None = 100,
        cursor: str | None = None,
    ) -> OrderCancelAttemptPage:
        """Return one typed, auditable cancel-attempt page."""

        query = {
            "account_id": account_id or self.account_id or None,
            "gateway_order_id": gateway_order_id,
            "status": status,
            "trade_date": trade_date,
            "date_from": date_from,
            "date_to": date_to,
            "limit": limit,
            "cursor": cursor,
        }
        envelope = self._request_envelope("GET", "/v1/order-cancel-attempts", query=query)
        return OrderCancelAttemptPage.from_envelope(envelope)

    def iter_cancel_attempts(
        self,
        *,
        account_id: str | None = None,
        gateway_order_id: str | None = None,
        status: str | None = None,
        trade_date: str | None = None,
        date_from: str | None = None,
        date_to: str | None = None,
        page_size: int = 500,
        cursor: str | None = None,
        max_pages: int = 1000,
        max_items: int | None = None,
    ) -> Iterable[OrderCancelAttempt]:
        """Iterate persisted cancel attempts with the standard pagination checks."""

        return _iterate_pages(
            lambda next_cursor: self.list_cancel_attempts_page(
                account_id=account_id,
                gateway_order_id=gateway_order_id,
                status=status,
                trade_date=trade_date,
                date_from=date_from,
                date_to=date_to,
                limit=page_size,
                cursor=next_cursor,
            ),
            cursor=cursor,
            max_pages=max_pages,
            max_items=max_items,
        )

    def iter_cancel_attempt_pages(
        self,
        *,
        account_id: str | None = None,
        gateway_order_id: str | None = None,
        status: str | None = None,
        trade_date: str | None = None,
        date_from: str | None = None,
        date_to: str | None = None,
        page_size: int = 500,
        cursor: str | None = None,
        max_pages: int = 1000,
    ) -> Iterable[OrderCancelAttemptPage]:
        """Iterate cancel-attempt pages while retaining each audit envelope."""

        return _iterate_page_objects(
            lambda next_cursor: self.list_cancel_attempts_page(
                account_id=account_id,
                gateway_order_id=gateway_order_id,
                status=status,
                trade_date=trade_date,
                date_from=date_from,
                date_to=date_to,
                limit=page_size,
                cursor=next_cursor,
            ),
            cursor=cursor,
            max_pages=max_pages,
        )

    def list_fills(
        self,
        *,
        account_id: str | None = None,
        gateway_order_id: str | None = None,
        symbol: str | None = None,
        exchange: str | None = None,
        trade_date: str | None = None,
        date_from: str | None = None,
        date_to: str | None = None,
        history: bool | None = None,
        enrich: bool | None = None,
        limit: int | None = 100,
    ) -> list[Fill]:
        return list(
            self.list_fills_page(
                account_id=account_id,
                gateway_order_id=gateway_order_id,
                symbol=symbol,
                exchange=exchange,
                trade_date=trade_date,
                date_from=date_from,
                date_to=date_to,
                history=history,
                enrich=enrich,
                limit=limit,
            ).items
        )

    def list_fills_page(
        self,
        *,
        account_id: str | None = None,
        gateway_order_id: str | None = None,
        symbol: str | None = None,
        exchange: str | None = None,
        trade_date: str | None = None,
        date_from: str | None = None,
        date_to: str | None = None,
        history: bool | None = None,
        enrich: bool | None = None,
        limit: int | None = 100,
        cursor: str | None = None,
    ) -> FillPage:
        """Return one typed current or historical fill page."""

        query = {
            "account_id": account_id or self.account_id or None,
            "gateway_order_id": gateway_order_id,
            "symbol": symbol,
            "exchange": exchange,
            "trade_date": trade_date,
            "date_from": date_from,
            "date_to": date_to,
            "history": history,
            "enrich": enrich,
            "limit": limit,
            "cursor": cursor,
        }
        path = "/v1/history/fills" if history else "/v1/fills"
        envelope = self._request_envelope("GET", path, query=query)
        return FillPage.from_envelope(envelope)

    def iter_fills(
        self,
        *,
        account_id: str | None = None,
        gateway_order_id: str | None = None,
        symbol: str | None = None,
        exchange: str | None = None,
        trade_date: str | None = None,
        date_from: str | None = None,
        date_to: str | None = None,
        history: bool | None = None,
        enrich: bool | None = None,
        page_size: int = 500,
        cursor: str | None = None,
        max_pages: int = 1000,
        max_items: int | None = None,
    ) -> Iterable[Fill]:
        """Iterate fills with cursor-loop, query-drift, and bound checks."""

        return _iterate_pages(
            lambda next_cursor: self.list_fills_page(
                account_id=account_id,
                gateway_order_id=gateway_order_id,
                symbol=symbol,
                exchange=exchange,
                trade_date=trade_date,
                date_from=date_from,
                date_to=date_to,
                history=history,
                enrich=enrich,
                limit=page_size,
                cursor=next_cursor,
            ),
            cursor=cursor,
            max_pages=max_pages,
            max_items=max_items,
        )

    def iter_fill_pages(
        self,
        *,
        account_id: str | None = None,
        gateway_order_id: str | None = None,
        symbol: str | None = None,
        exchange: str | None = None,
        trade_date: str | None = None,
        date_from: str | None = None,
        date_to: str | None = None,
        history: bool | None = None,
        enrich: bool | None = None,
        page_size: int = 500,
        cursor: str | None = None,
        max_pages: int = 1000,
    ) -> Iterable[FillPage]:
        """Iterate complete fill pages while retaining every audit envelope."""

        return _iterate_page_objects(
            lambda next_cursor: self.list_fills_page(
                account_id=account_id,
                gateway_order_id=gateway_order_id,
                symbol=symbol,
                exchange=exchange,
                trade_date=trade_date,
                date_from=date_from,
                date_to=date_to,
                history=history,
                enrich=enrich,
                limit=page_size,
                cursor=next_cursor,
            ),
            cursor=cursor,
            max_pages=max_pages,
        )

    def list_order_fees(
        self,
        account_id: str | None = None,
        *,
        trade_date: str | None = None,
        date_from: str | None = None,
        date_to: str | None = None,
        gateway_order_id: str | None = None,
        fee_complete: bool | None = None,
        limit: int | None = 100,
    ) -> list[OrderFeeRecord]:
        """Return only the first fee page. Use iter_order_fee_pages for full coverage."""

        account_id = self._resolve_account(account_id)
        data = self._request(
            "GET",
            f"/v1/accounts/{parse.quote(account_id)}/fees",
            query={
                "trade_date": trade_date,
                "date_from": date_from,
                "date_to": date_to,
                "gateway_order_id": gateway_order_id,
                "fee_complete": fee_complete,
                "limit": limit,
            },
        )
        return [OrderFeeRecord.from_dict(item) for item in data.get("fees", [])]

    def list_order_fees_page(
        self,
        account_id: str | None = None,
        *,
        trade_date: str | None = None,
        date_from: str | None = None,
        date_to: str | None = None,
        gateway_order_id: str | None = None,
        fee_complete: bool | None = None,
        limit: int = 500,
        cursor: str | None = None,
    ) -> OrderFeePage:
        """Read a single local ledger page and verify the requested fee scope."""
        account_id = self._resolve_account(account_id)
        if type(limit) is not int or limit <= 0:
            raise ValueError("limit must be positive")
        query = dict(trade_date=trade_date, date_from=date_from, date_to=date_to,
                     gateway_order_id=gateway_order_id, fee_complete=fee_complete,
                     limit=limit, cursor=cursor)
        envelope = self._request_envelope(
            "GET", f"/v1/accounts/{parse.quote(account_id, safe='')}/fees", query=query,
        )
        return _order_fee_page(envelope, account_id, query)

    def iter_order_fee_pages(
        self,
        account_id: str | None = None,
        *,
        trade_date: str | None = None,
        date_from: str | None = None,
        date_to: str | None = None,
        gateway_order_id: str | None = None,
        fee_complete: bool | None = None,
        page_size: int = 500,
        cursor: str | None = None,
        max_pages: int = 1000,
    ) -> Iterable[OrderFeePage]:
        """Follow the server cursor, including an empty final page at the cap."""
        account = self._resolve_account(account_id)
        return _iterate_page_objects(
            lambda next_cursor: self.list_order_fees_page(
                account, trade_date=trade_date, date_from=date_from, date_to=date_to,
                gateway_order_id=gateway_order_id, fee_complete=fee_complete,
                limit=page_size, cursor=next_cursor,
            ),
            cursor=cursor,
            max_pages=max_pages,
        )

    def list_transfers(
        self,
        *,
        account_id: str | None = None,
        gateway_order_id: str | None = None,
        symbol: str | None = None,
        exchange: str | None = None,
        trade_date: str | None = None,
        date_from: str | None = None,
        date_to: str | None = None,
        basket_id: str | None = None,
        history: bool | None = None,
        limit: int | None = 100,
    ) -> list[ComponentTransfer]:
        """List ETF component transfers without mixing them into ordinary fills."""

        query = {
            "account_id": account_id or self.account_id or None,
            "gateway_order_id": gateway_order_id,
            "symbol": symbol,
            "exchange": exchange,
            "trade_date": trade_date,
            "date_from": date_from,
            "date_to": date_to,
            "basket_id": basket_id,
            "history": history,
            "limit": limit,
        }
        path = "/v1/history/transfers" if history else "/v1/transfers"
        data = self._request("GET", path, query=query)
        return [ComponentTransfer.from_dict(item) for item in data.get("transfers", [])]

    def get_job_status(self, job_name: str, *, account_ids: Iterable[str]) -> Mapping[str, Any]:
        """Check one production securities job scope, without executing a task."""

        return self._scoped_job_request(job_name, account_ids, "status")

    @staticmethod
    def _job_account_ids(account_ids: Iterable[str]) -> list[str]:
        if isinstance(account_ids, str):
            raise ValueError("a list of logical accounts is required")
        ids = list(account_ids)
        if (not ids or any(not isinstance(i, str) or not i or i.strip() != i or "," in i for i in ids)
                or len(set(ids)) != len(ids)):
            raise ValueError("distinct logical account IDs required")
        return sorted(ids)

    @staticmethod
    def _check_job_scope(data: Mapping[str, Any], job: str, ids: list[str], expected_environment: str = "production") -> None:
        scope = data.get("scope")
        if (not isinstance(scope, Mapping) or scope.get("environment") != expected_environment
                or scope.get("asset_class") != "securities" or scope.get("account_ids") != ids
                or scope.get("job_name") != job or scope.get("performance_only") is not job.startswith("performance_")):
            raise RelayError("unverified job scope", code="ACCOUNT_SCOPE_MISMATCH")

    def _scoped_job_request(
        self,
        job: str,
        account_ids: Iterable[str],
        resource: str,
        *,
        payload: Mapping[str, Any] | None = None,
        trade_date: str | None = None,
        limit: int | None = None,
        expected_environment: str = "production",
    ) -> Mapping[str, Any]:
        if job not in _DAILY_JOBS:
            raise ValueError("one daily job name and a list of logical accounts required")
        ids = self._job_account_ids(account_ids)
        if expected_environment not in ("production", "test"):
            raise ValueError("expected_environment must be production or test")
        if expected_environment == "test" and (
            payload is not None or resource != "runs" or len(ids) != 1
            or job not in ("pre_open_init", "post_close_capture", "post_close_settlement")
        ):
            raise ValueError("simulation history requires a single account and a snapshot job")
        query: dict[str, Any] = {"account_ids": ",".join(ids)}
        if trade_date is not None:
            query["trade_date"] = trade_date
        if limit is not None:
            query["limit"] = limit
        if payload is not None and not (job == "post_close_settlement" and resource == "snapshots"):
            report = payload["report"]
            if (report.get("job") != job or not isinstance(report.get("selected_account_ids"), list)
                    or not all(isinstance(i, str) for i in report["selected_account_ids"])
                    or sorted(report["selected_account_ids"]) != ids):
                raise ValueError("job report does not match selection")
        data = self._request(
            "GET" if payload is None else "POST", f"/v1/jobs/{job}/{resource}", query=query, json_body=payload,
        )
        self._check_job_scope(data, job, ids, expected_environment)
        if resource in {"runs", "snapshots"}:
            mismatch = RelayError("unverified job scope", code="ACCOUNT_SCOPE_MISMATCH")
            rows = [data.get("run")] if payload is not None else data.get("runs")
            if not isinstance(rows, list) or (payload is None and data.get("count") != len(rows)):
                raise mismatch
            for row in rows:
                if not isinstance(row, Mapping) or row.get("job_name") != job:
                    raise mismatch
                report = row.get("report")
                selected = report.get("selected_account_ids") if isinstance(report, Mapping) else None
                if not isinstance(selected, list) or not all(isinstance(i, str) for i in selected) or sorted(selected) != ids:
                    raise mismatch
                if expected_environment == "test":
                    account_scope = report.get("account_scope")
                    if (not isinstance(account_scope, Mapping) or account_scope.get("environment") != "test"
                            or account_scope.get("asset_class") != "securities" or account_scope.get("performance_only") is not False):
                        raise mismatch
        return data

    def publish_securities_open(
        self, report: Mapping[str, Any], *, run_id: str, account_ids: Iterable[str],
    ) -> Mapping[str, Any]:
        """Publish an opening snapshot from archived replies and verified previous closes.

        Supply the original pre_open_init report before snapshot publication.
        This does not refresh the broker or retry uncertain writes.
        """
        return self._publish_capture("pre_open_init", report, run_id, account_ids)

    def publish_broker_close(
        self, report: Mapping[str, Any], *, run_id: str, account_ids: Iterable[str],
    ) -> Mapping[str, Any]:
        """Publish a new grouped capture from archived replies, not a close valuation.

        A failed batch can contain committed accounts. Inspect snapshot_account_ids
        and the per-account errors; do not retry with a new run ID after a timeout.
        """
        return self._publish_capture("post_close_capture", report, run_id, account_ids)

    def _publish_capture(
        self, job: str, report: Mapping[str, Any], run_id: str, account_ids: Iterable[str],
    ) -> Mapping[str, Any]:
        if (not isinstance(run_id, str) or not run_id or run_id.strip() != run_id
                or report.get("run_id", run_id) != run_id or report.get("dry_run") is not False
                or report.get("skip_refresh") is not False or report.get("skipped")
                or any(key in report for key in ("broker_close_snapshot", "broker_close_snapshot_run_id", "settlement_snapshot",
                                                 "open_snapshot", "open_snapshot_run_id", "snapshot_account_ids", "relay_job_scope"))):
            raise ValueError("a new run ID and an unpublished, refreshed capture report are required")
        payload = {"run_id": run_id, "job_name": job, "report": dict(report), "started_at": report.get("started_at")}
        day = report.get("trading_day")
        target = day.get("target_trade_date") if isinstance(day, Mapping) else None
        if not isinstance(target, str):
            raise ValueError("capture trade date required")
        target = canonical_date(target)
        data = self._scoped_job_request(job, account_ids, "snapshots", payload=payload)
        return self._snapshot_receipt(data, run_id, target)

    def publish_securities_close(
        self, *, account_ids: Iterable[str], trade_date: str, run_id: str, capture_run_id: str,
    ) -> Mapping[str, Any]:
        """Value a scoped broker capture using server-verified daily closes. Never retries."""
        if run_id == capture_run_id or any(
            not isinstance(key, str) or not key or key.strip() != key for key in (run_id, capture_run_id)
        ):
            raise ValueError("distinct run and capture IDs required")
        target = canonical_date(trade_date)
        payload = {"trade_date": target, "run_id": run_id, "capture_run_id": capture_run_id}
        data = self._scoped_job_request("post_close_settlement", account_ids, "snapshots", payload=payload)
        return self._snapshot_receipt(data, run_id, target, capture_run_id)

    @staticmethod
    def _snapshot_receipt(
        data: Mapping[str, Any], run_id: str, target: str, capture_run_id: str | None = None,
    ) -> Mapping[str, Any]:
        kind, key = {
            "pre_open_init": ("open", "open_snapshot"),
            "post_close_capture": ("broker_close", "broker_close_snapshot"),
            "post_close_settlement": ("close", "settlement_snapshot"),
        }[data["scope"]["job_name"]]
        run = data["run"]
        mismatch = RelayError("inconsistent snapshot receipt; reconcile by run ID", code="ACCOUNT_SCOPE_MISMATCH")
        saved = run["report"]
        wrapper = saved.get(key)
        result = wrapper.get("result") if isinstance(wrapper, Mapping) else None
        if (run.get("run_id") != run_id or not isinstance(result, Mapping) or result.get("run_id") != run_id
                or result.get("snapshot_type") != kind
                or str(result.get("trade_date")).replace("-", "") != target.replace("-", "")
                or result.get("snapshot_only") is not (kind == "broker_close") or result.get("dry_run") is not False):
            raise mismatch
        if kind == "open":
            try:
                previous = canonical_date(result.get("valuation_trade_date"))
            except ValueError as exc:
                raise mismatch from exc
            if (previous >= target or saved.get("open_snapshot_run_id") != run_id
                    or result.get("source") != "pre_open_init" or result.get("valuation_source") != "meridian_1d_previous_close"):
                raise mismatch
        if kind == "close" and (saved.get("capture_run_id") != capture_run_id or result.get("input_snapshot_type") != "broker_close"
                               or result.get("source") != "post_close_settlement"):
            raise mismatch
        rows = result.get("accounts")
        ids = data["scope"]["account_ids"]
        if (not isinstance(rows, list) or len(rows) != len(ids)
                or any(not isinstance(row, Mapping) or row.get("account_id") != account
                       for row, account in zip(rows, ids))):
            raise mismatch
        written = []
        positions = 0
        for row in rows:
            if row.get("asset_snapshot_written") is True:
                n = row.get("positions_count")
                if (type(n) is not int or n < 0 or type(row.get("position_snapshots_written")) is not int
                        or row.get("position_snapshots_written") != n or row.get("errors")):
                    raise mismatch
                positions += n
                written.append(row["account_id"])
            elif row.get("asset_snapshot_written") is not False or not row.get("errors"):
                raise mismatch
        complete = written == ids
        if kind == "close" and (not written or saved.get("ok") is not complete
                                or run.get("status") != ("succeeded" if complete else "failed")):
            raise mismatch
        if kind != "broker_close" and (type(result.get("position_snapshots")) is not int
                                        or result["position_snapshots"] != positions):
            raise mismatch
        if (saved.get("snapshot_account_ids") != written
                or type(result.get("asset_snapshots")) is not int or result["asset_snapshots"] != len(written)
                or type(result.get("account_error_count")) is not int or result["account_error_count"] != len(ids) - len(written)
                or wrapper.get("ok") is not complete or result.get("status") != ("completed" if complete else "failed")
                or (not complete and (run.get("status") != "failed" or saved.get("ok") is not False))):
            raise mismatch
        return run

    def record_job_run(
        self,
        report: Mapping[str, Any],
        *,
        job_name: str | None = None,
        account_ids: Iterable[str] | None = None,
        trigger: str = "manual",
        status: str | None = None,
        run_id: str | None = None,
        target_trade_date: str | None = None,
        timezone: str | None = None,
        started_at: str | None = None,
        finished_at: str | None = None,
        duration_ms: int | None = None,
    ) -> Mapping[str, Any]:
        """Persist a trading-day job report into relay's local ledger.

        Supported statuses are ``running``, ``succeeded``, ``skipped``, and
        ``failed``. ``completed`` is accepted as an SDK-side alias for
        ``succeeded``.
        """

        normalized_status = JOB_STATUS_ALIASES.get(status or "", status)
        payload = {
            "run_id": run_id or report.get("run_id"),
            "job_name": job_name,
            "target_trade_date": target_trade_date,
            "timezone": timezone,
            "trigger": trigger,
            "status": normalized_status,
            "started_at": started_at or report.get("started_at"),
            "finished_at": finished_at or report.get("finished_at"),
            "duration_ms": duration_ms,
            "report": dict(report),
        }
        if account_ids is not None:
            job = job_name or str(report.get("job") or "")
            return self._scoped_job_request(job, account_ids, "runs", payload=payload)["run"]
        data = self._request("POST", "/v1/jobs/runs", json_body=payload)
        return data.get("run", data)

    def list_job_runs(
        self,
        *,
        job_names: Iterable[str] | None = None,
        account_ids: Iterable[str] | None = None,
        trade_date: str | None = None,
        limit: int | None = None,
        expected_environment: str | None = None,
    ) -> list[Mapping[str, Any]]:
        """Read daily runs. A scoped read expects production unless explicitly set to test."""

        if account_ids is not None:
            names = list(job_names or [])
            if len(names) != 1:
                raise ValueError("scoped history requires one job name")
            return self._scoped_job_request(
                names[0], account_ids, "runs", trade_date=trade_date, limit=limit,
                expected_environment="production" if expected_environment is None else expected_environment,
            )["runs"]
        if expected_environment is not None:
            raise ValueError("expected_environment requires scoped account_ids")
        data = self._request(
            "GET",
            "/v1/jobs/runs",
            query={
                "job_name": ",".join(str(item) for item in (job_names or []) if str(item).strip()) or None,
                "trade_date": trade_date,
                "limit": limit,
            },
        )
        return self._checked_rows(data, "runs")

    @staticmethod
    def _checked_rows(data: Mapping[str, Any], key: str) -> list[Mapping[str, Any]]:
        """A missing row or malformed batch cannot establish absence before a write."""
        rows = data.get(key)
        if (not isinstance(rows, list) or not all(isinstance(row, Mapping) for row in rows)
                or ("count" in data and (type(data["count"]) is not int or data["count"] != len(rows)))):
            raise RelayError(f"invalid {key} list", code="INVALID_RESPONSE")
        return rows

    def get_daily_review_report(self, *, trade_date: str | None = None) -> Mapping[str, Any]:
        """Return the account-level pre-open/post-close review report."""

        return self._request(
            "GET",
            "/v1/reconciliations/review-report",
            query={"trade_date": trade_date},
        )

    def record_settlement_snapshot(
        self,
        *,
        trade_date: str,
        account_ids: Iterable[str] | None = None,
        run_id: str | None = None,
        snapshot_type: str = "close",
        input_snapshot_type: str | None = None,
        source: str = "post_close_settlement",
        captured_at: str | None = None,
        snapshot_only: bool = False,
        dry_run: bool = False,
    ) -> Mapping[str, Any]:
        """Persist post-close asset/position snapshots and a reconciliation run."""

        payload = {
            "run_id": run_id,
            "trade_date": trade_date,
            "account_ids": list(account_ids or ([self.account_id] if self.account_id else [])),
            "snapshot_type": snapshot_type,
            "input_snapshot_type": input_snapshot_type,
            "source": source,
            "captured_at": captured_at,
            "snapshot_only": snapshot_only,
            "dry_run": dry_run,
        }
        return self._request("POST", "/v1/settlements/snapshots", json_body=payload)

    def get_performance_scope(self, *, account_id: str) -> Mapping[str, Any]:
        """Read a grouped production ledger binding for CLI comparison or pinned reads."""
        return self._performance_request("scope", account_id, {}, None)["scope"]

    @staticmethod
    def _check_performance_scope(scope: Any, account_id: str, expected: str | None) -> None:
        if (not isinstance(scope, Mapping) or scope.get("environment") != "production"
                or scope.get("asset_class") != "securities" or scope.get("account_id") != account_id
                or any(not isinstance(scope.get(k), str) or not scope[k].strip() for k in ("broker_id", "gateway_id"))
                or not isinstance(scope.get("scope_sha256"), str) or not re.fullmatch("[0-9a-f]{64}", scope["scope_sha256"])
                or (expected is not None and scope["scope_sha256"] != expected)):
            raise RelayError("unverified performance scope", code="ACCOUNT_SCOPE_MISMATCH")

    def _performance_request(
        self, kind: str, account_id: str | None, query: Mapping[str, Any], expected: str | None,
    ) -> Mapping[str, Any]:
        pinned = expected is not None
        if pinned and (not isinstance(expected, str) or not re.fullmatch("[0-9a-f]{64}", expected)):
            raise ValueError("expected_scope_sha256 must be a lowercase SHA256")
        if kind == "scope" or pinned:
            if (not isinstance(account_id, str) or not account_id or account_id.strip() != account_id
                    or account_id in {".", ".."} or any(c in account_id for c in "/%,")):
                raise ValueError("one explicit logical account required")
        account_id = self._resolve_account(account_id)
        method = "POST" if kind == "publish" else "GET"
        data = self._request(method, f"/v1/accounts/{parse.quote(account_id, safe='')}/performance/{kind}", query=query)
        if kind != "scope" and not pinned and "scope" not in data:
            return data  # Legacy single-environment response.
        mismatch = RelayError("unverified performance scope", code="ACCOUNT_SCOPE_MISMATCH")
        self._check_performance_scope(data.get("scope"), account_id, expected)
        if kind in {"scope", "preview", "publish"}:
            return data
        start = canonical_date(query.get("trade_date") or query.get("date_from"))
        end = canonical_date(query.get("trade_date") or query.get("date_to"))
        if kind == "daily":
            rows, count = [data.get("performance")], 1
        elif kind == "series":
            summary = data.get("summary")
            if (not isinstance(summary, Mapping) or summary.get("account_id") != account_id
                    or summary.get("date_from") != start or summary.get("date_to") != end):
                raise mismatch
            rows, count = data.get("series"), summary.get("count")
        else:
            rows = data.get("navs" if kind == "economic-nav" else "reconciliations")
            count = data.get("count")
        if not isinstance(rows, list) or type(count) is not int or count != len(rows):
            raise mismatch
        for row in rows:
            if not isinstance(row, Mapping) or row.get("account_id") != account_id:
                raise mismatch
            try:
                day = canonical_date(row.get("trade_date"))
            except ValueError as exc:
                raise mismatch from exc
            if not start <= day <= end:
                raise mismatch
        return data

    def plan_securities_performance(
        self, *, snapshot_account_ids: Iterable[str], expected_scopes: Mapping[str, str],
        trade_date: str, open_run_id: str, capture_run_id: str, close_run_id: str,
    ) -> Mapping[str, Any]:
        """Inspect the pinned performance subset without querying prices, calculating or publishing."""
        group = self._job_account_ids(snapshot_account_ids)
        if not isinstance(expected_scopes, Mapping):
            raise ValueError("account-to-scope mapping required")
        ids = self._job_account_ids(expected_scopes)
        day = canonical_date(trade_date)
        runs = {"open_run_id": open_run_id, "capture_run_id": capture_run_id, "close_run_id": close_run_id}
        if (not set(ids).issubset(group)
                or any(not isinstance(v, str) or not re.fullmatch("[0-9a-f]{64}", v) for v in expected_scopes.values())
                or any(not isinstance(v, str) or not v or v != v.strip() for v in runs.values())
                or len(set(runs.values())) != 3):
            raise ValueError("a pinned performance subset and three distinct snapshot run IDs required")
        data = self._request("GET", "/v1/jobs/performance_daily/plan", query={
            "trade_date": day, "snapshot_account_ids": ",".join(group), "account_ids": ",".join(ids),
            "expected_scope_sha256": ",".join(expected_scopes[i] for i in ids), **runs,
        })
        self._check_job_scope(data, "performance_daily", ids)
        mismatch = RelayError("unverified performance plan", code="ACCOUNT_SCOPE_MISMATCH")
        plan, scopes = data.get("plan"), data.get("account_scopes")
        if (data.get("trade_date") != day or data.get("snapshot_account_ids") != group
                or any(data.get(k) != v for k, v in runs.items())
                or data.get("read_only") is not True or data.get("execution_enabled") is not False
                or not isinstance(scopes, list) or len(scopes) != len(ids) or not isinstance(plan, Mapping)
                or not isinstance(plan.get("accounts"), list) or len(plan["accounts"]) != len(ids)):
            raise mismatch
        stages = ("open_account_ids", "captured_account_ids", "valued_account_ids")
        for key in stages:
            published = plan.get(key)
            if not isinstance(published, list) or published != [i for i in group if i in published]:
                raise mismatch
        if not set(plan["valued_account_ids"]).issubset(plan["captured_account_ids"]):
            raise mismatch
        for account, scope, row in zip(ids, scopes, plan["accounts"]):
            self._check_performance_scope(scope, account, expected_scopes[account])
            if (not isinstance(row, Mapping) or row.get("account_id") != account
                    or any(type(row.get(k)) is not int or row[k] < 0 for k in ("cost_rows", "nav_versions"))):
                raise mismatch
            status = row.get("status")
            if status == "review_required":
                if not isinstance(row.get("reason"), str) or not row["reason"].strip():
                    raise mismatch
                if "inputs" not in row:
                    continue
            elif status == "preview_candidate":
                if row["cost_rows"] or row["nav_versions"] or any(k in row for k in (
                    "performance_nav_pk", "version", "nav_status", "formula_version", "reconciliation_id", "recorded_preview_sha256",
                )):
                    raise mismatch
            elif status == "existing_grouped":
                if (row["nav_versions"] != 1 or type(row.get("version")) is not int or row["version"] != 1
                        or type(row.get("performance_nav_pk")) is not int or row["performance_nav_pk"] < 1
                        or row.get("nav_status") != "provisional"
                        or any(not isinstance(row.get(k), str) or not row[k].strip() for k in ("formula_version", "reconciliation_id"))
                        or not isinstance(row.get("recorded_preview_sha256"), str)
                        or not re.fullmatch("[0-9a-f]{64}", row["recorded_preview_sha256"])):
                    raise mismatch
            else:
                raise mismatch
            inputs = row.get("inputs")
            if ((status != "review_required" and "reason" in row) or any(account not in plan[k] for k in stages)
                    or not isinstance(inputs, Mapping) or any(inputs.get(k) != v for k, v in runs.items())
                    or not isinstance(inputs.get("baseline_id"), str) or not re.fullmatch("pb-[0-9a-f]{64}", inputs["baseline_id"])
                    or not isinstance(inputs.get("opening_snapshot_sha256"), str)
                    or not re.fullmatch("[0-9a-f]{64}", inputs["opening_snapshot_sha256"])):
                raise mismatch
            try:
                if canonical_date(inputs.get("opening_valuation_date")) >= day:
                    raise mismatch
            except ValueError as exc:
                raise mismatch from exc
        return data

    def preview_securities_performance(
        self, *, account_id: str, account_ids: Iterable[str], trade_date: str,
        baseline_id: str, expected_scope_sha256: str,
    ) -> Mapping[str, Any]:
        """Preview one production account using its original snapshot group, without publishing."""
        return self._securities_performance(account_id, account_ids, trade_date, baseline_id, expected_scope_sha256, None)

    def publish_securities_performance(
        self, *, account_id: str, account_ids: Iterable[str], trade_date: str,
        baseline_id: str, expected_scope_sha256: str, expected_preview_sha256: str,
    ) -> Mapping[str, Any]:
        """Publish the pinned grouped preview once. Verify the ledger after any ambiguous outcome."""
        if not isinstance(expected_preview_sha256, str) or not re.fullmatch("[0-9a-f]{64}", expected_preview_sha256):
            raise ValueError("a lowercase preview SHA256 is required to publish")
        return self._securities_performance(account_id, account_ids, trade_date, baseline_id,
                                            expected_scope_sha256, expected_preview_sha256)

    def _securities_performance(
        self, account_id: str, account_ids: Iterable[str], trade_date: str,
        baseline_id: str, expected_scope_sha256: str, digest: str | None,
    ) -> Mapping[str, Any]:
        ids = self._job_account_ids(account_ids)
        day = canonical_date(trade_date)
        if account_id not in ids or expected_scope_sha256 is None:
            raise ValueError("the selected account and a pinned performance scope are required")
        if not isinstance(baseline_id, str) or not re.fullmatch("pb-[0-9a-f]{64}", baseline_id):
            raise ValueError("an explicit close baseline ID is required")
        query = {
            "account_ids": ",".join(ids), "trade_date": day, "baseline_id": baseline_id,
            "expected_scope_sha256": expected_scope_sha256,
        }
        kind = "preview"
        if digest is not None:
            kind = "publish"
            query["expected_preview_sha256"] = digest
        data = self._performance_request(kind, account_id, query, expected_scope_sha256)
        mismatch = RelayError("unverified performance " + kind, code="ACCOUNT_SCOPE_MISMATCH")
        inputs = data.get("inputs")
        if (data.get("trade_date") != day or data.get("account_ids") != ids
                or not isinstance(inputs, Mapping) or inputs.get("baseline_id") != baseline_id
                or any(not isinstance(inputs.get(k), str) or not inputs[k].strip()
                       for k in ("open_run_id", "capture_run_id", "close_run_id"))):
            raise mismatch
        try:
            previous = canonical_date(inputs.get("opening_valuation_date"))
        except ValueError as exc:
            raise mismatch from exc
        if previous >= day:
            raise mismatch
        if digest is not None:
            if (data.get("preview_sha256") != digest or data.get("persisted") is not True
                    or data.get("preview_only", False) is not False or data.get("status") != "provisional"
                    or data.get("publication") not in ("created", "reused")
                    or data.get("cost_status") not in ("calculated", "estimated")
                    or type(data.get("cost_rows")) is not int or data["cost_rows"] < 0
                    or any(type(data.get(k)) is not int or data[k] < 1 for k in ("version", "performance_nav_pk"))
                    or not isinstance(data.get("reconciliation_id"), str) or not data["reconciliation_id"].strip()
                    or not isinstance(inputs.get("opening_snapshot_sha256"), str)
                    or not re.fullmatch("[0-9a-f]{64}", inputs["opening_snapshot_sha256"])):
                raise mismatch
            return data
        if data.get("preview_only") is not True or data.get("persisted") is not False:
            raise mismatch
        if "preview_sha256" in data and (not isinstance(data["preview_sha256"], str)
                                         or not re.fullmatch("[0-9a-f]{64}", data["preview_sha256"])):
            raise mismatch

        def matches(row: Any) -> bool:
            return isinstance(row, Mapping) and row.get("account_id") == account_id and row.get("trade_date") == day

        cost, nav = data.get("cost_ledger"), data.get("economic_nav")
        if (not matches(cost) or not matches(nav) or cost.get("persisted") is not False
                or nav.get("persisted") is not False or not matches(nav.get("nav"))
                or nav["nav"].get("status") != nav.get("status")
                or cost.get("status") not in ("calculated", "estimated", "blocked")
                or nav.get("status") not in ("provisional", "blocked")):
            raise mismatch
        rows = cost.get("positions")
        if rows is not None and (not isinstance(rows, list) or not all(map(matches, rows))):
            raise mismatch
        summary = cost.get("summary", {})
        flags = cost.get("quality_flags") or []
        if not isinstance(summary, Mapping) or not isinstance(flags, list):
            raise mismatch
        blocked = ("blocked" in (cost["status"], nav["status"])
                   or summary.get("t0_residual_buckets", 0) != 0 or summary.get("t0_component_buckets", 0) != 0
                   or "t0_residual_preview_only" in flags)
        if data.get("status") != ("blocked" if blocked else "preview"):
            raise mismatch
        return data

    def get_performance_daily(
        self,
        *,
        trade_date: str,
        account_id: str | None = None,
        expected_scope_sha256: str | None = None,
    ) -> Mapping[str, Any]:
        """Return one account's daily close equity and PnL summary."""

        return self._performance_request("daily", account_id, {"trade_date": trade_date}, expected_scope_sha256)

    def get_performance_contributions(
        self,
        *,
        trade_date: str | None = None,
        account_id: str | None = None,
    ) -> Mapping[str, Any]:
        """Return read-only security and strategy contribution attribution.

        When ``trade_date`` is omitted, relay resolves the current or most
        recent Meridian trading day.
        """

        account_id = self._resolve_account(account_id)
        data = self._request(
            "GET",
            f"/v1/accounts/{parse.quote(account_id)}/performance/contributions",
            query={"trade_date": trade_date},
        )
        return data.get("contribution", data)

    def get_trade_quality(
        self,
        *,
        trade_date: str | None = None,
        date_from: str | None = None,
        date_to: str | None = None,
        account_id: str | None = None,
    ) -> Mapping[str, Any]:
        """Return read-only order execution and ledger consistency quality.

        Use ``trade_date`` for one day, or ``date_from``/``date_to`` for a
        range. Relay reads its local order and fill ledgers and never refreshes
        the broker counter for this request.
        """

        if trade_date and (date_from or date_to):
            raise ValueError("trade_date cannot be combined with date_from or date_to")
        account_id = self._resolve_account(account_id)
        data = self._request(
            "GET",
            f"/v1/accounts/{parse.quote(account_id)}/performance/trade-quality",
            query={
                "trade_date": trade_date,
                "date_from": date_from,
                "date_to": date_to,
            },
        )
        return data.get("trade_quality", data)

    def get_performance_series(
        self,
        *,
        date_from: str,
        date_to: str,
        account_id: str | None = None,
        benchmark_security_id: str | None = None,
        expected_scope_sha256: str | None = None,
    ) -> Mapping[str, Any]:
        """Return close-equity performance series for an account."""

        return self._performance_request("series", account_id, {
            "date_from": date_from, "date_to": date_to, "benchmark_security_id": benchmark_security_id,
        }, expected_scope_sha256)

    def get_performance_series_csv(
        self,
        *,
        date_from: str,
        date_to: str,
        account_id: str | None = None,
        benchmark_security_id: str | None = None,
    ) -> str:
        """Return the account performance series CSV text."""

        account_id = self._resolve_account(account_id)
        return self._request_text(
            "GET",
            f"/v1/accounts/{parse.quote(account_id)}/performance/series.csv",
            query={
                "date_from": date_from,
                "date_to": date_to,
                "benchmark_security_id": benchmark_security_id,
            },
        )

    def preview_economic_nav(
        self,
        *,
        trade_date: str,
        account_id: str | None = None,
        status: str | None = None,
    ) -> Mapping[str, Any]:
        """Calculate economic NAV without writing relay's ledger."""

        account_id = self._resolve_account(account_id)
        data = self._request(
            "GET",
            f"/v1/accounts/{parse.quote(account_id)}/performance/economic-nav/preview",
            query={"trade_date": trade_date, "status": status},
        )
        return data.get("economic_nav", data)

    def preview_cost_ledger(
        self,
        *,
        trade_date: str,
        account_id: str | None = None,
    ) -> Mapping[str, Any]:
        """Calculate the trusted position cost ledger without writing it."""

        account_id = self._resolve_account(account_id)
        data = self._request(
            "GET",
            f"/v1/accounts/{parse.quote(account_id)}/performance/cost-ledger/preview",
            query={"trade_date": trade_date},
        )
        return data.get("cost_ledger", data)

    def rebuild_cost_ledger(
        self,
        *,
        trade_date: str,
        account_id: str | None = None,
    ) -> Mapping[str, Any]:
        """Recalculate and persist the trusted position cost ledger.

        Relay only accepts this request when server-side
        ``performance.settings_write_enabled`` is enabled.
        """

        account_id = self._resolve_account(account_id)
        data = self._request(
            "POST",
            f"/v1/accounts/{parse.quote(account_id)}/performance/cost-ledger/rebuild",
            query={"trade_date": trade_date},
        )
        return data.get("cost_ledger", data)

    def rebuild_economic_nav(
        self,
        *,
        trade_date: str,
        account_id: str | None = None,
        status: str = "provisional",
    ) -> Mapping[str, Any]:
        """Recalculate and persist the current economic NAV version.

        Relay only accepts this request when server-side
        ``performance.settings_write_enabled`` is enabled.
        """

        account_id = self._resolve_account(account_id)
        data = self._request(
            "POST",
            f"/v1/accounts/{parse.quote(account_id)}/performance/economic-nav/rebuild",
            json_body={"trade_date": trade_date, "status": status},
        )
        return data.get("economic_nav", data)

    def preview_economic_nav_reconciliation(
        self,
        *,
        trade_date: str,
        account_id: str | None = None,
        observed_trade_date: str | None = None,
    ) -> Mapping[str, Any]:
        """Preview T+1 observed-open-asset reconciliation without writing."""

        account_id = self._resolve_account(account_id)
        data = self._request(
            "GET",
            f"/v1/accounts/{parse.quote(account_id)}/performance/economic-nav/reconcile",
            query={"trade_date": trade_date, "observed_trade_date": observed_trade_date},
        )
        return data.get("economic_nav_reconciliation", data)

    def rebuild_economic_nav_reconciliation(
        self,
        *,
        trade_date: str,
        account_id: str | None = None,
        observed_trade_date: str | None = None,
    ) -> Mapping[str, Any]:
        """Persist T+1 observed-open-asset reconciliation.

        Relay only accepts this request when server-side
        ``performance.settings_write_enabled`` is enabled.
        """

        account_id = self._resolve_account(account_id)
        data = self._request(
            "POST",
            f"/v1/accounts/{parse.quote(account_id)}/performance/economic-nav/reconcile",
            json_body={"trade_date": trade_date, "observed_trade_date": observed_trade_date},
        )
        return data.get("economic_nav_reconciliation", data)

    def list_economic_nav(
        self,
        *,
        account_id: str | None = None,
        trade_date: str | None = None,
        date_from: str | None = None,
        date_to: str | None = None,
        expected_scope_sha256: str | None = None,
    ) -> list[Mapping[str, Any]]:
        """Return current versioned economic NAV rows from relay's ledger."""

        data = self._performance_request("economic-nav", account_id, {
            "trade_date": trade_date, "date_from": date_from, "date_to": date_to,
        }, expected_scope_sha256)
        return self._checked_rows(data, "navs")

    def list_nav_reconciliations(
        self,
        *,
        account_id: str | None = None,
        trade_date: str | None = None,
        date_from: str | None = None,
        date_to: str | None = None,
        expected_scope_sha256: str | None = None,
    ) -> list[Mapping[str, Any]]:
        """Return economic NAV reconciliation rows from relay's ledger."""

        data = self._performance_request("nav-reconciliations", account_id, {
            "trade_date": trade_date, "date_from": date_from, "date_to": date_to,
        }, expected_scope_sha256)
        items = data.get("reconciliations", [])
        return [item for item in items if isinstance(item, Mapping)]

    def confirm_nav_reconciliation(
        self,
        *,
        trade_date: str,
        operator: str,
        account_id: str | None = None,
        reconciliation_id: str | None = None,
        note: str | None = None,
        force: bool = False,
    ) -> Mapping[str, Any]:
        """Confirm T+1 reconciliation and finalize the current economic NAV."""

        return self._review_nav_reconciliation(
            "confirm",
            trade_date=trade_date,
            operator=operator,
            account_id=account_id,
            reconciliation_id=reconciliation_id,
            note=note,
            force=force,
        )

    def block_nav_reconciliation(
        self,
        *,
        trade_date: str,
        operator: str,
        account_id: str | None = None,
        reconciliation_id: str | None = None,
        note: str | None = None,
    ) -> Mapping[str, Any]:
        """Block T+1 reconciliation and mark the current economic NAV blocked."""

        return self._review_nav_reconciliation(
            "block",
            trade_date=trade_date,
            operator=operator,
            account_id=account_id,
            reconciliation_id=reconciliation_id,
            note=note,
            force=False,
        )

    def list_reconciliation_breaks(
        self,
        *,
        run_id: str | None = None,
        account_id: str | None = None,
        status: str | None = None,
        limit: int | None = 100,
    ) -> list[Mapping[str, Any]]:
        """Return post-close reconciliation breaks from relay's ledger."""

        data = self._request(
            "GET",
            "/v1/reconciliations/breaks",
            query={
                "run_id": run_id,
                "account_id": account_id or self.account_id or None,
                "status": status,
                "limit": limit,
            },
        )
        breaks = data.get("breaks", [])
        return [item for item in breaks if isinstance(item, Mapping)]

    def get_meridian_bars(
        self,
        *,
        security_id: str,
        trade_date: str | None = None,
        frequency: str = "1m",
        adjustment: str = "none",
        start_time: str | None = None,
        end_time: str | None = None,
        limit: int | None = 300,
        **extra_query: Any,
    ) -> Mapping[str, Any]:
        """Proxy Meridian market bars through relay.

        Relay forwards Meridian's bars query parameters without redefining the
        schema. If ``trade_date`` is omitted or equals today's Asia/Shanghai
        date, relay will resolve the previous/current trading day before
        querying Meridian.
        """

        query = {
            "security_id": security_id,
            "trade_date": trade_date,
            "frequency": frequency,
            "adjustment": adjustment,
            "start_time": start_time,
            "end_time": end_time,
            "limit": limit,
        }
        query.update(extra_query)
        return self._request("GET", "/v1/meridian/market/bars", query=query)

    def get_futures_terminal(self) -> Mapping[str, Any]:
        """Read the configured futures terminal, without querying the broker.

        Local orders/fills are retained event projections, not a complete
        counter snapshot. Preserve ledger errors, diagnostics and nullable
        heartbeat fields. Market-specific eligibility is in execution.markets;
        neither a command receipt nor a historical heartbeat proves readiness.
        Use a base URL ending in /futures-test for the isolated TEST terminal.
        """
        return self._request("GET", "/v1/futures/terminal")

    def get_futures_account(self, account_id: str | None = None) -> Mapping[str, Any]:
        """Select exactly one account from the read-only terminal response.

        Missing, ambiguous or inconsistent account identity raises, rather
        than returning an empty position/order list or falling back to stocks.
        Execution permissions are not inferred or modified by this reader.
        """
        account_id = account_id or self.account_id
        if not isinstance(account_id, str) or not account_id.strip():
            raise ValueError("account_id is required")
        data = self.get_futures_terminal()
        accounts = data.get("accounts")
        if not isinstance(accounts, list) or any(not isinstance(a, Mapping) for a in accounts):
            raise RelayError("invalid futures terminal accounts", code="FUTURES_TERMINAL_INVALID", raw_response=data)
        matches = [a for a in accounts if a.get("account_id") == account_id]
        if (len(matches) != 1 or not isinstance(matches[0].get("route"), Mapping)
                or matches[0]["route"].get("account_id") != account_id):
            raise RelayError("futures account missing or ambiguous", code="FUTURES_ACCOUNT_UNRESOLVED", raw_response=data)
        return matches[0]

    def get_futures_price_preview(
        self, *, security_id: str, trade_date: str,
    ) -> Mapping[str, Any]:
        """Resolve current Meridian price evidence, without authorizing or trading.

        The server owns catalog/tick resolution. A preview expires quickly and
        is not a reusable order permit; this method does not poll or refresh it.
        Native assessment quotes are deliberately not selectable here.
        """
        return self._request(
            "GET", "/v1/futures/price-preview",
            query={"security_id": security_id, "trade_date": trade_date},
        )

    def preview_futures_order(
        self, *, account_id: str, security_id: str, trade_date: str,
        trade_side: str, offset_type: str, qty: int, price: str,
        hedge_type: str = "speculation",
    ) -> Mapping[str, Any]:
        """Read-only TEST intention check, not an order or reusable permission.

        Price must be exact decimal text. No float conversion, market-source
        override, automatic reprice or submission is performed.
        """
        if not isinstance(price, str):
            raise TypeError("price must be decimal text")
        return self._request("POST", "/v1/futures/orders/preview", json_body={
            "account_id": account_id, "security_id": security_id,
            "trade_date": trade_date, "trade_side": trade_side,
            "offset_type": offset_type, "hedge_type": hedge_type,
            "qty": qty, "price": price,
        })

    def submit_futures_order(
        self, *, idempotency_key: str, account_id: str, security_id: str,
        trade_date: str, trade_side: str, offset_type: str, qty: int,
        price: str, hedge_type: str = "speculation",
    ) -> Mapping[str, Any]:
        """One explicit TEST request, without retry or automatic repricing.

        HTTP 202 means registration, not broker acceptance. Keep this key;
        inspect get_futures_order_command after timeout or an unknown result.
        A preview is not authorization. The server service is disabled unless
        explicitly wired with operator-owned account policy and live evidence.
        """
        if not isinstance(price, str):
            raise TypeError("price must be decimal text")
        if not isinstance(idempotency_key, str) or not idempotency_key:
            raise ValueError("an explicit idempotency_key is required")
        return self._request("POST", "/v1/futures/orders", json_body={
            "idempotency_key": idempotency_key,
            "order": {
                "account_id": account_id, "security_id": security_id,
                "trade_date": trade_date, "trade_side": trade_side,
                "offset_type": offset_type, "hedge_type": hedge_type,
                "qty": qty, "price": price,
            },
        })

    def cancel_futures_order(
        self, *, idempotency_key: str, account_id: str,
        gateway_order_id: str, trade_date: str,
    ) -> Mapping[str, Any]:
        """One explicit TEST cancel attempt; publication is not cancellation.

        Relay selects the retained original order/receipt. No market quote,
        caller-supplied evidence, generated replacement key or retry is used.
        """
        if not isinstance(idempotency_key, str) or not idempotency_key:
            raise ValueError("an explicit idempotency_key is required")
        return self._request("POST", "/v1/futures/cancels", json_body={
            "idempotency_key": idempotency_key, "account_id": account_id,
            "gateway_order_id": gateway_order_id, "trade_date": trade_date,
        })

    def get_futures_cancel_command(
        self, *, account_id: str, idempotency_key: str,
    ) -> Mapping[str, Any]:
        """Read original cancellation publication; never resume or retry."""
        return self._request("GET", "/v1/futures/cancel-command", query={
            "account_id": account_id, "idempotency_key": idempotency_key,
        })

    def get_futures_order_command(
        self, *, account_id: str, idempotency_key: str,
    ) -> Mapping[str, Any]:
        """Read original publication responsibility; never resume or resend."""
        return self._request("GET", "/v1/futures/order-command", query={
            "account_id": account_id, "idempotency_key": idempotency_key,
        })

    def list_futures_commands(
        self, *, account_id: str, limit: int = 50,
        before_id: int | None = None,
    ) -> Mapping[str, Any]:
        """Read persisted TEST trade intentions without requiring execution.

        Use next_before_id for the next page. Publication is not a broker
        outcome; unknown records never authorize resending. No automatic
        pagination, broker query or command publication is performed.
        """
        if (not isinstance(account_id, str) or not account_id.isascii()
                or not account_id.isdigit() or not 6 <= len(account_id) <= 20):
            raise ValueError("account_id must contain 6..20 ASCII digits")
        if type(limit) is not int or not 1 <= limit <= 100:
            raise ValueError("limit must be an integer in 1..100")
        if before_id is not None and (
            type(before_id) is not int or not 1 <= before_id <= 2**63 - 1
        ):
            raise ValueError("before_id must be a positive signed 64-bit integer")
        return self._request("GET", "/v1/futures/commands", query={
            "account_id": account_id, "limit": limit, "before_id": before_id,
        })

    def get_meridian_futures_status(self) -> Mapping[str, Any]:
        """Return Meridian's CTP futures service status through relay."""

        return self._request("GET", "/v1/meridian/futures/status")

    def get_meridian_futures_instruments(
        self,
        *,
        security_id: str | None = None,
        security_ids: str | Iterable[str] | None = None,
        source_instrument_id: str | None = None,
        source_instrument_ids: str | Iterable[str] | None = None,
        exchange_id: str | None = None,
        exchange_ids: str | Iterable[str] | None = None,
        product_id: str | None = None,
        product_ids: str | Iterable[str] | None = None,
        trading_status: str | None = None,
        trading_statuses: str | Iterable[str] | None = None,
        limit: int | None = 200,
        cursor: str | None = None,
        **extra_query: Any,
    ) -> Mapping[str, Any]:
        """Read a Meridian catalog page; preserve native IDs and publication metadata.

        A cursor belongs to one publication and query. Cursor expiry and unavailable
        exchanges raise the usual API error; this method does not restart pagination
        or infer a security_id from a native symbol.
        """

        query = {
            "security_id": security_id,
            "security_ids": _join_query_values(security_ids),
            "source_instrument_id": source_instrument_id,
            "source_instrument_ids": _join_query_values(source_instrument_ids),
            "exchange_id": exchange_id,
            "exchange_ids": _join_query_values(exchange_ids),
            "product_id": product_id,
            "product_ids": _join_query_values(product_ids),
            "trading_status": trading_status,
            "trading_statuses": _join_query_values(trading_statuses),
            "limit": limit,
            "cursor": cursor,
        }
        query.update(extra_query)
        return self._request("GET", "/v1/meridian/futures/instruments", query=query)

    def get_meridian_futures_snapshots(
        self,
        *,
        security_id: str | None = None,
        security_ids: str | Iterable[str] | None = None,
        product_id: str | None = None,
        product_ids: str | Iterable[str] | None = None,
        allow_stale: bool | None = None,
        limit: int | None = 100,
        **extra_query: Any,
    ) -> Mapping[str, Any]:
        """Return Meridian ``futures_market_snapshot.v1`` rows through relay."""

        query = {
            "security_id": security_id,
            "security_ids": _join_query_values(security_ids),
            "product_id": product_id,
            "product_ids": _join_query_values(product_ids),
            "allow_stale": allow_stale,
            "limit": limit,
        }
        query.update(extra_query)
        return self._request("GET", "/v1/meridian/futures/snapshots", query=query)

    def get_meridian_futures_bars(
        self,
        *,
        security_id: str,
        trade_date: str | None = None,
        frequency: str = "1m",
        series_type: str = "contract",
        adjustment: str = "none",
        data_scope: str | None = None,
        format: str = "json",
        limit: int | None = 300,
        **extra_query: Any,
    ) -> Mapping[str, Any]:
        """Return Meridian CTP futures bars without redefining its query contract."""

        query = {
            "security_id": security_id,
            "trade_date": trade_date,
            "frequency": frequency,
            "series_type": series_type,
            "adjustment": adjustment,
            "data_scope": data_scope,
            "format": format,
            "limit": limit,
        }
        query.update(extra_query)
        return self._request("GET", "/v1/meridian/futures/bars", query=query)

    def stream_meridian_futures_snapshots(
        self,
        *,
        security_id: str | None = None,
        security_ids: str | Iterable[str] | None = None,
        product_id: str | None = None,
        product_ids: str | Iterable[str] | None = None,
        include_existing: bool = True,
        idle_timeout: float = 30.0,
        **extra_query: Any,
    ) -> Iterable[RelayEvent]:
        """Read one Meridian futures snapshot SSE connection through relay."""

        if idle_timeout <= 0:
            raise ValueError("idle_timeout must be positive")
        query = {
            "security_id": security_id,
            "security_ids": _join_query_values(security_ids),
            "product_id": product_id,
            "product_ids": _join_query_values(product_ids),
            "include_existing": include_existing,
        }
        query.update(extra_query)
        response = self._open(
            "GET",
            "/v1/meridian/stream/futures/snapshots",
            query=query,
            timeout=idle_timeout,
        )

        def read_events() -> Iterable[RelayEvent]:
            try:
                yield from iter_sse_events(response)
            finally:
                response.close()

        return read_events()

    def stream_meridian_futures_bars(
        self,
        *,
        security_id: str,
        trade_date: str | None = None,
        frequency: str = "1m",
        include_existing: bool = True,
        idle_timeout: float = 30.0,
        **extra_query: Any,
    ) -> Iterable[RelayEvent]:
        """Read one Meridian futures minute-bar SSE connection through relay."""

        if idle_timeout <= 0:
            raise ValueError("idle_timeout must be positive")
        query = {
            "security_id": security_id,
            "trade_date": trade_date,
            "frequency": frequency,
            "include_existing": include_existing,
        }
        query.update(extra_query)
        response = self._open(
            "GET",
            "/v1/meridian/stream/futures/bars",
            query=query,
            timeout=idle_timeout,
        )

        def read_events() -> Iterable[RelayEvent]:
            try:
                yield from iter_sse_events(response)
            finally:
                response.close()

        return read_events()

    def get_meridian_instruments(
        self,
        *,
        security_id: str | None = None,
        security_ids: str | Iterable[str] | None = None,
        instrument_type: str | None = None,
        exchange: str | None = None,
        status: str | None = None,
        limit: int | None = None,
        cursor: str | None = None,
        **extra_query: Any,
    ) -> Mapping[str, Any]:
        """Return Meridian ``metadata_instrument.v2`` records through relay.

        The response preserves Meridian's authoritative ``price_tick`` fields.
        Relay's current production scope is SH/SZ; BJ is a future capability.
        """

        query = {
            "security_id": security_id,
            "security_ids": _join_query_values(security_ids),
            "instrument_type": instrument_type,
            "exchange": exchange,
            "status": status,
            "limit": limit,
            "cursor": cursor,
        }
        query.update(extra_query)
        return self._request("GET", "/v1/meridian/metadata/instruments", query=query)

    def get_meridian_metadata_status(self) -> Mapping[str, Any]:
        """Return Meridian ``metadata_status.v2`` price tick quality status."""

        return self._request("GET", "/v1/meridian/metadata/status")

    def get_meridian_adjust_factors(
        self,
        *,
        security_id: str | None = None,
        security_ids: str | Iterable[str] | None = None,
        trade_date: str | None = None,
        start_date: str | None = None,
        end_date: str | None = None,
        limit: int | None = None,
        **extra_query: Any,
    ) -> Mapping[str, Any]:
        """Proxy Meridian adjustment factors through relay.

        Relay forwards Meridian's metadata parameters as-is and preserves the
        upstream response shape.
        """

        if isinstance(security_ids, str) or security_ids is None:
            joined_security_ids = security_ids
        else:
            joined_security_ids = ",".join(str(item) for item in security_ids)
        query = {
            "security_id": security_id,
            "security_ids": joined_security_ids,
            "trade_date": trade_date,
            "start_date": start_date,
            "end_date": end_date,
            "limit": limit,
        }
        query.update(extra_query)
        return self._request("GET", "/v1/meridian/metadata/adjust-factors", query=query)

    def get_meridian_etf_components(
        self,
        *,
        security_id: str | None = None,
        security_ids: str | Iterable[str] | None = None,
        security_id_pattern: str | None = None,
        component_security_id: str | None = None,
        trade_date: str | None = None,
        start_date: str | None = None,
        end_date: str | None = None,
        limit: int | None = None,
        cursor: str | None = None,
        **extra_query: Any,
    ) -> Mapping[str, Any]:
        """Return Meridian ETF PCF component rows through relay."""

        query = {
            "security_id": security_id,
            "security_ids": _join_query_values(security_ids),
            "security_id_pattern": security_id_pattern,
            "component_security_id": component_security_id,
            "trade_date": trade_date,
            "start_date": start_date,
            "end_date": end_date,
            "limit": limit,
            "cursor": cursor,
        }
        query.update(extra_query)
        return self._request("GET", "/v1/meridian/market/etf-components", query=query)

    def get_meridian_etf_cash_components(
        self,
        *,
        security_id: str | None = None,
        security_ids: str | Iterable[str] | None = None,
        security_id_pattern: str | None = None,
        trade_date: str | None = None,
        start_date: str | None = None,
        end_date: str | None = None,
        limit: int | None = None,
        cursor: str | None = None,
        **extra_query: Any,
    ) -> Mapping[str, Any]:
        """Return Meridian ETF cash components and redemption units through relay."""

        query = {
            "security_id": security_id,
            "security_ids": _join_query_values(security_ids),
            "security_id_pattern": security_id_pattern,
            "trade_date": trade_date,
            "start_date": start_date,
            "end_date": end_date,
            "limit": limit,
            "cursor": cursor,
        }
        query.update(extra_query)
        return self._request("GET", "/v1/meridian/market/etf-cash-components", query=query)

    def get_meridian_etf_pcf_status(self) -> Mapping[str, Any]:
        """Return Meridian ETF PCF synchronization and quality status."""

        return self._request("GET", "/v1/meridian/market/etf-pcf-status")

    def get_order_intent(self, *, idempotency_key: str, account_id: str | None = None,
                         expected_environment: str | None = None) -> CommandReceipt:
        """Read a reserved order, including unresolved publication. A 404 is not permission to resend."""
        account = self._resolve_account(account_id)
        check_key(account)
        check_key(idempotency_key)
        environment = conditional_environment(expected_environment)
        data = self._request("GET", f"/v1/accounts/{parse.quote(account, safe='')}/order-intent",
                             headers={"Idempotency-Key": idempotency_key, ENVIRONMENT_HEADER: environment})
        return conditional_receipt(data, account, idempotency_key, expected_environment=environment)

    def get_cancel_intent(self, *, idempotency_key: str, cancel_id: str, gateway_order_id: str,
                          trade_date: str, submit_command_id: str, account_id: str | None = None,
                          expected_environment: str | None = None) -> CommandReceipt:
        """Recover only a published cancellation of a conditional child. Never retry or infer cancellation."""
        account = self._resolve_account(account_id)
        for value in (account, idempotency_key, cancel_id, gateway_order_id):
            check_key(value)
        check_submit_command_id(submit_command_id)
        if not isinstance(trade_date, str) or date.fromisoformat(trade_date).isoformat() != trade_date:
            raise ValueError("original trade_date must be YYYY-MM-DD")
        environment = conditional_environment(expected_environment)
        data = self._request("GET", f"/v1/accounts/{parse.quote(account, safe='')}/order-intent",
                             query={"action": "order.cancel"},
                             headers={"Idempotency-Key": idempotency_key, ENVIRONMENT_HEADER: environment})
        return cancel_publication(data, account=account, key=idempotency_key, cancel_id=cancel_id,
                                  gateway_order_id=gateway_order_id, trade_date=trade_date,
                                  submit_command_id=submit_command_id, expected_environment=environment)

    def _require_order_scope(self, account: str, environment: str, required: tuple[str, ...]) -> None:
        self.require_capabilities(*required)
        selected = self.get_account_status(account, expected_environment=environment, required_capabilities=required)
        if (selected.status != "ok" or selected.account.broker_id != "huaxin"
                or selected.account.gateway_id != account or not selected.account.enabled
                or not selected.account.trading_enabled):
            raise RelayError("conditional trading unavailable", code="ACCOUNT_SCOPE_MISMATCH")

    def _submit_scoped(self, payload: dict[str, Any], environment: str) -> CommandReceipt:
        data = self._request("POST", "/v1/orders", json_body=payload,
                             headers={ENVIRONMENT_HEADER: environment})
        return conditional_receipt(data, payload["account_id"], payload["idempotency_key"], payload,
                                   expected_environment=environment)

    def submit_order(
        self,
        *,
        symbol: str,
        exchange: str,
        side: str | None = None,
        trade_side: str | None = None,
        price: float,
        qty: int,
        account_id: str | None = None,
        business_type: str = "S",
        offset_type: str = "C",
        client_order_id: str | None = None,
        gateway_order_id: str | None = None,
        idempotency_key: str | None = None,
        trade_date: str | None = None,
        strategy_type: str | None = None,
        strategy_id: str | None = None,
        basket_id: str | None = None,
        parent_order_id: str | None = None,
        t0_order_group_id: str | None = None,
        condition: Mapping[str, Any] | None = None,
        expected_environment: str | None = None,
    ) -> CommandReceipt:
        account_id = self._resolve_account(account_id)
        protected = condition is not None or expected_environment is not None
        if protected:
            environment = conditional_environment(expected_environment)
            for key in (account_id, gateway_order_id, idempotency_key):
                check_key(key)
            if condition is not None or basket_id is not None:
                check_key(basket_id)
            if condition is not None:
                condition = validate_condition(condition)
            if not trade_date or canonical_date(trade_date) != trade_date:
                raise ValueError("protected order needs explicit YYYY-MM-DD trade_date")
            required = CONDITIONAL_CAPABILITIES if condition is not None else ACCOUNT_CAPABILITIES
            self._require_order_scope(account_id, environment, required)
        gateway_order_id = gateway_order_id or self._new_id("gw", account_id)
        client_order_id = client_order_id or gateway_order_id
        idempotency_key = idempotency_key or f"order:{account_id}:{gateway_order_id}"
        payload = {
            "account_id": account_id,
            "client_order_id": client_order_id,
            "gateway_order_id": gateway_order_id,
            "symbol": symbol,
            "exchange": exchange,
            "trade_side": trade_side or side,
            "business_type": business_type,
            "offset_type": offset_type,
            "price": price,
            "qty": qty,
            "idempotency_key": idempotency_key,
            "trade_date": trade_date,
            "strategy_type": strategy_type,
            "strategy_id": strategy_id,
            "basket_id": basket_id,
            "parent_order_id": parent_order_id,
            "t0_order_group_id": t0_order_group_id,
        }
        if condition is not None:
            payload["condition"] = condition
        if protected:
            return self._submit_scoped(payload, environment)
        data = self._request("POST", "/v1/orders", json_body=payload)
        return _require_write_receipt_action(CommandReceipt.from_dict(data), "order.submit")

    @overload
    def submit_orders(self, orders: Iterable[Mapping[str, Any]], *, account_id: str | None = None,
                      idempotency_key: str | None = None, expected_environment: None = None,
                      on_receipt: None = None) -> BatchCommandReceipt: ...

    @overload
    def submit_orders(self, orders: Iterable[Mapping[str, Any]], *, account_id: str | None = None,
                      idempotency_key: None = None, expected_environment: str,
                      on_receipt: Callable[[int, CommandReceipt], None]) -> tuple[CommandReceipt, ...]: ...

    def submit_orders(
        self,
        orders: Iterable[Mapping[str, Any]],
        *,
        account_id: str | None = None,
        idempotency_key: str | None = None,
        expected_environment: str | None = None,
        on_receipt: Callable[[int, CommandReceipt], None] | None = None,
    ) -> BatchCommandReceipt | tuple[CommandReceipt, ...]:
        """Scoped: independent single submits with a zero-based receipt callback.

        Persist all keys first. A failure can leave a published prefix. Never
        retry the sequence; inspect original keys. No scope: legacy batch wire.
        """
        account_id = self._resolve_account(account_id)
        if expected_environment is not None or on_receipt is not None:
            if expected_environment is None or not callable(on_receipt) or idempotency_key is not None:
                raise ValueError("scoped submits require expected_environment, on_receipt and only child keys")
            environment = conditional_environment(expected_environment)
            items = account_series(orders, account_id)
            self._require_order_scope(account_id, environment, ACCOUNT_CAPABILITIES)
            receipts = []
            for index, item in enumerate(items):
                receipt = self._submit_scoped(item, environment)
                raw = receipt.raw
                stop = (receipt.replayed or raw["publication"] != "published"
                        or raw["reservation"]["state"] == "unresolved" or raw.get("order_status") == "rejected")
                on_receipt(index, receipt)
                if stop:
                    raise RelayError("sequence stopped; inspect original child keys before continuing",
                                     code="ORDER_SEQUENCE_STOPPED", raw_response=raw,
                                     gateway_order_id=item["gateway_order_id"])
                receipts.append(receipt)
            return tuple(receipts)
        normalized = []
        for index, order in enumerate(orders):
            item = dict(order)
            item.setdefault("account_id", account_id)
            item.setdefault("gateway_order_id", self._new_id(f"gw{index + 1}", account_id))
            item.setdefault("client_order_id", item["gateway_order_id"])
            item.setdefault("idempotency_key", f"order:{account_id}:{item['gateway_order_id']}")
            normalized.append(item)
        batch_key = idempotency_key or f"batch:{account_id}:{uuid.uuid4().hex}"
        data = self._request(
            "POST",
            "/v1/orders/batch",
            json_body={"account_id": account_id, "orders": normalized, "idempotency_key": batch_key},
        )
        return _require_write_receipt_action(BatchCommandReceipt.from_dict(data), "order.batch.submit")

    def get_batch_order_outcomes(
        self,
        batch: BatchCommandReceipt | str,
        *,
        account_id: str | None = None,
        page_size: int = 500,
        max_pages: int = 100,
    ) -> BatchOrderOutcomes:
        """Resolve each child of a batch from the command reply and order ledger."""

        receipt = batch if isinstance(batch, BatchCommandReceipt) else None
        message_id = receipt.message_id if receipt else str(batch).strip()
        if account_id is not None and (not isinstance(account_id, str) or not account_id or account_id.strip() != account_id):
            raise ValueError("invalid account_id")
        account_id = self._resolve_account(account_id or (receipt.account_id if receipt else None))
        if receipt and (receipt.account_id != account_id or any(o.account_id != account_id for o in receipt.orders)):
            raise RelayError("unverified batch receipt scope", code="ACCOUNT_SCOPE_MISMATCH")

        if receipt is not None and receipt.replayed and not message_id:
            children = tuple(
                _resolved_batch_child(order, index=index, acceptance="replayed")
                for index, order in enumerate(receipt.orders)
            )
            return BatchOrderOutcomes(
                account_id=account_id,
                children=children,
                complete=all(child.outcome != "pending" for child in children),
            )
        if not message_id:
            raise ValueError("batch message_id is required")

        orders = tuple(
            self.iter_orders(
                account_id=account_id,
                origin_message_id=message_id,
                history=True,
                page_size=page_size,
                max_pages=max_pages,
            )
        )
        if any(order.account_id != account_id or order.origin_message_id != message_id for order in orders):
            raise RelayError("unverified batch order scope", code="ACCOUNT_SCOPE_MISMATCH")
        command_status = self.get_command_status(message_id, account_id=account_id)
        children = tuple(
            sorted(
                (
                    _resolved_batch_child(
                        order,
                        index=index,
                        acceptance="replayed" if receipt is not None and receipt.replayed else "accepted",
                        command_status=command_status,
                    )
                    for index, order in enumerate(orders)
                ),
                key=lambda child: (child.index, child.gateway_order_id),
            )
        )
        expected_ids = {order.gateway_order_id for order in receipt.orders} if receipt else set()
        actual_ids = {child.gateway_order_id for child in children}
        complete = bool(children) and all(child.outcome != "pending" for child in children)
        if expected_ids and actual_ids != expected_ids:
            complete = False
        return BatchOrderOutcomes(
            account_id=account_id,
            message_id=message_id,
            children=children,
            complete=complete,
            command_status=command_status,
        )

    def wait_batch_order_outcomes(
        self,
        batch: BatchCommandReceipt | str,
        *,
        account_id: str | None = None,
        timeout: float = 30.0,
        poll_interval: float = 0.5,
    ) -> BatchOrderOutcomes:
        """Wait until every child has a broker-level result or explicit unknown state."""

        if timeout < 0 or poll_interval <= 0:
            raise ValueError("timeout must be non-negative and poll_interval must be positive")
        deadline = time.monotonic() + timeout
        latest: BatchOrderOutcomes | None = None
        while True:
            latest = self.get_batch_order_outcomes(batch, account_id=account_id)
            if latest.complete:
                return latest
            if time.monotonic() >= deadline:
                break
            time.sleep(poll_interval)
        raise RelayTimeoutError(
            f"batch child outcomes did not complete within {timeout}s",
            code="BATCH_OUTCOME_TIMEOUT",
            raw_response={
                "message_id": latest.message_id if latest else "",
                "outcomes": [child.outcome for child in latest.children] if latest else [],
            },
        )

    def cancel_order(
        self,
        gateway_order_id: str,
        *,
        account_id: str | None = None,
        cancel_id: str | None = None,
        idempotency_key: str | None = None,
        expected_environment: str | None = None,
    ) -> CommandReceipt:
        account_id = self._resolve_account(account_id)
        headers = {}
        if expected_environment is not None:
            environment = conditional_environment(expected_environment)
            for key in (account_id, gateway_order_id, cancel_id, idempotency_key):
                check_key(key)
            self.require_capabilities(*ACCOUNT_CAPABILITIES)
            selected = self.get_account_status(account_id, expected_environment=environment, required_capabilities=ACCOUNT_CAPABILITIES)
            if selected.account.broker_id != "huaxin" or selected.account.gateway_id != account_id:
                raise RelayError("cancel account mismatch", code="ACCOUNT_SCOPE_MISMATCH")
            headers[ENVIRONMENT_HEADER] = environment
        cancel_id = cancel_id or self._new_id("cancel", account_id)
        idempotency_key = idempotency_key or f"cancel:{account_id}:{gateway_order_id}:{cancel_id}"
        payload = {
            "account_id": account_id,
            "gateway_order_id": gateway_order_id,
            "cancel_id": cancel_id,
            "idempotency_key": idempotency_key,
        }
        data = self._request("POST", f"/v1/orders/{parse.quote(gateway_order_id)}/cancel", json_body=payload, headers=headers)
        receipt = _require_write_receipt_action(CommandReceipt.from_dict(data), "order.cancel")
        if expected_environment is not None:
            prefix = "test" if environment == "test" else "prod"
            if (receipt.account_id != account_id or receipt.cancel_id != cancel_id or not receipt.message_id
                    or not receipt.stream_id or receipt.idempotency_key != idempotency_key
                    or receipt.stream_key != f"relay:{prefix}:v1:huaxin:{account_id}:cmd.trade"
                    or receipt.order is None or receipt.order.gateway_order_id != gateway_order_id
                    or receipt.order.account_id != account_id):
                raise RelayCommandOutcomeUnknownError(
                    "unverified cancel receipt; reconcile the original key without resubmitting",
                    code="CANCEL_RECEIPT_INVALID", raw_response=data)
        return receipt

    def wait_order_terminal(
        self,
        gateway_order_id: str,
        *,
        account_id: str | None = None,
        timeout: float = 30.0,
        poll_interval: float = 1.0,
    ) -> Order:
        deadline = time.monotonic() + timeout
        last_order: Order | None = None
        while time.monotonic() <= deadline:
            orders = self.list_orders(account_id=account_id, gateway_order_id=gateway_order_id, limit=1)
            if orders:
                last_order = orders[0]
                if last_order.is_terminal or last_order.status in TERMINAL_STATUSES:
                    return last_order
            time.sleep(poll_interval)
        raise RelayTimeoutError(
            f"order {gateway_order_id} did not reach terminal state within {timeout}s",
            gateway_order_id=gateway_order_id,
            raw_response=last_order.raw if last_order else None,
        )

    def stream_events(
        self,
        account_id: str | None = None,
        *,
        last_event_id: str | None = None,
        idle_timeout: float = 30.0,
    ) -> Iterable[RelayEvent]:
        """Read one SSE connection, optionally resuming from a server cursor."""

        if idle_timeout <= 0:
            raise ValueError("idle_timeout must be positive")
        account_id = account_id or self.account_id
        query = {"account_id": account_id} if account_id else None
        headers = {"Last-Event-ID": last_event_id} if last_event_id else None
        response = self._open(
            "GET",
            "/v1/events/stream",
            query=query,
            headers=headers,
            timeout=idle_timeout,
        )

        def read_events() -> Iterable[RelayEvent]:
            try:
                yield from iter_sse_events(response)
            finally:
                response.close()

        return read_events()

    def reconcile_current_state(
        self,
        account_id: str | None = None,
        *,
        reason: str = "manual",
        last_event_id: str = "",
        trigger_event: RelayEvent | None = None,
        page_size: int = 500,
        max_pages: int = 1000,
    ) -> StreamReconciliation:
        """Read all available pages of four independent ledger resources.

        This GET-only reconciliation does not refresh the counter or establish
        a shared generation, current completeness, or a freeze/execution basis.
        In particular, current_event_id is the triggering SSE cursor, not a
        watermark proving that fills are already included in the positions.
        """

        account_id = self._resolve_account(account_id)
        asset = self.get_asset_raw(account_id)
        position_pages = tuple(
            self.iter_position_pages(
                account_id, enrich=False, page_size=page_size, max_pages=max_pages
            )
        )
        order_pages = tuple(
            self.iter_order_pages(
                account_id=account_id, page_size=page_size, max_pages=max_pages
            )
        )
        fill_pages = tuple(
            self.iter_fill_pages(
                account_id=account_id, page_size=page_size, max_pages=max_pages
            )
        )
        return StreamReconciliation(
            account_id=account_id,
            reason=reason,
            last_event_id=last_event_id,
            current_event_id=trigger_event.event_id if trigger_event else "",
            asset=asset,
            positions=tuple(item for page in position_pages for item in page.items),
            orders=tuple(item for page in order_pages for item in page.items),
            fills=tuple(item for page in fill_pages for item in page.items),
            position_pages=position_pages,
            order_pages=order_pages,
            fill_pages=fill_pages,
            trigger_event=trigger_event,
        )

    def stream_events_resilient(
        self,
        account_id: str | None = None,
        *,
        last_event_id: str | None = None,
        on_reconcile_required: StreamReconciliationCallback | None = None,
        max_reconnects: int = 5,
        backoff_initial: float = 0.5,
        backoff_max: float = 8.0,
        idle_timeout: float = 30.0,
        reconciliation_page_size: int = 500,
        reconciliation_max_pages: int = 1000,
        stop_event: threading.Event | None = None,
    ) -> Iterable[RelayEvent]:
        """Read SSE with bounded reconnects and mandatory gap reconciliation."""

        account_id = self._resolve_account(account_id)
        if max_reconnects < 0:
            raise ValueError("max_reconnects must be non-negative")
        if backoff_initial < 0 or backoff_max < 0:
            raise ValueError("reconnect backoff must be non-negative")
        cursor = str(last_event_id or "").strip()
        reconnects = 0
        connection_number = 0

        while stop_event is None or not stop_event.is_set():
            connection_number += 1
            reconciled_this_connection = False
            try:
                for event in self.stream_events(
                    account_id=account_id,
                    last_event_id=cursor or None,
                    idle_timeout=idle_timeout,
                ):
                    if stop_event is not None and stop_event.is_set():
                        return

                    requires_reconciliation = event.event_type == "relay.gap" or _event_requires_reconciliation(event)
                    if connection_number > 1 and event.event_type != "relay.heartbeat" and not reconciled_this_connection:
                        requires_reconciliation = True
                    if requires_reconciliation and not reconciled_this_connection:
                        reason = _stream_reconciliation_reason(event, connection_number)
                        if on_reconcile_required is None:
                            raise RelayStreamGapError(
                                f"event stream requires full reconciliation: {reason}",
                                code="EVENT_STREAM_GAP",
                                raw_response=event.raw,
                            )
                        snapshot = self.reconcile_current_state(
                            account_id,
                            reason=reason,
                            last_event_id=cursor,
                            trigger_event=event,
                            page_size=reconciliation_page_size,
                            max_pages=reconciliation_max_pages,
                        )
                        if on_reconcile_required(snapshot) is False:
                            return
                        reconciled_this_connection = True

                    relation = _event_cursor_relation(cursor, event.event_id)
                    if relation == "duplicate":
                        continue
                    if relation == "out_of_order":
                        if not reconciled_this_connection:
                            if on_reconcile_required is None:
                                raise RelayStreamGapError(
                                    "event stream cursor moved backwards",
                                    code="EVENT_STREAM_OUT_OF_ORDER",
                                    raw_response=event.raw,
                                )
                            snapshot = self.reconcile_current_state(
                                account_id,
                                reason="event_out_of_order",
                                last_event_id=cursor,
                                trigger_event=event,
                                page_size=reconciliation_page_size,
                                max_pages=reconciliation_max_pages,
                            )
                            if on_reconcile_required(snapshot) is False:
                                return
                            reconciled_this_connection = True
                        continue
                    if relation == "epoch_changed" and not reconciled_this_connection:
                        if on_reconcile_required is None:
                            raise RelayStreamGapError(
                                "event stream cursor epoch changed without a gap signal",
                                code="EVENT_STREAM_EPOCH_CHANGED",
                                raw_response=event.raw,
                            )
                        snapshot = self.reconcile_current_state(
                            account_id,
                            reason="event_cursor_epoch_changed",
                            last_event_id=cursor,
                            trigger_event=event,
                            page_size=reconciliation_page_size,
                            max_pages=reconciliation_max_pages,
                        )
                        if on_reconcile_required(snapshot) is False:
                            return
                        reconciled_this_connection = True
                    if event.event_id:
                        cursor = event.event_id
                    yield event

                raise RelayConnectionError("relay event stream disconnected before completion")
            except (RelayConnectionError, RelayTimeoutError, socket.timeout, TimeoutError, OSError) as exc:
                reconnects += 1
                if reconnects > max_reconnects:
                    raise RelayStreamDisconnectedError(
                        f"event stream reconnect budget exhausted after {max_reconnects} attempts",
                        code="EVENT_STREAM_RECONNECT_EXHAUSTED",
                        raw_response={"last_event_id": cursor, "cause": str(exc)},
                    ) from exc
                delay = min(backoff_max, backoff_initial * (2 ** (reconnects - 1)))
                if stop_event is not None:
                    if stop_event.wait(delay):
                        return
                elif delay > 0:
                    time.sleep(delay)

    def on_order_status(
        self,
        callback: OrderStatusCallback,
        *,
        account_id: str | None = None,
        gateway_order_id: str | None = None,
        symbol: str | None = None,
        exchange: str | None = None,
        limit: int | None = 100,
        include_snapshot: bool = False,
        dedupe: bool = True,
        daemon: bool = True,
    ) -> CallbackSubscription:
        """Start a background order-status callback subscription."""

        subscription = CallbackSubscription(
            lambda stop_event: self.watch_order_status(
                callback,
                account_id=account_id,
                gateway_order_id=gateway_order_id,
                symbol=symbol,
                exchange=exchange,
                limit=limit,
                include_snapshot=include_snapshot,
                dedupe=dedupe,
                stop_event=stop_event,
            ),
            daemon=daemon,
        )
        return subscription.start()

    def on_fill(
        self,
        callback: FillCallback,
        *,
        account_id: str | None = None,
        gateway_order_id: str | None = None,
        symbol: str | None = None,
        exchange: str | None = None,
        limit: int | None = 100,
        include_snapshot: bool = False,
        dedupe: bool = True,
        daemon: bool = True,
    ) -> CallbackSubscription:
        """Start a background fill callback subscription."""

        subscription = CallbackSubscription(
            lambda stop_event: self.watch_fills(
                callback,
                account_id=account_id,
                gateway_order_id=gateway_order_id,
                symbol=symbol,
                exchange=exchange,
                limit=limit,
                include_snapshot=include_snapshot,
                dedupe=dedupe,
                stop_event=stop_event,
            ),
            daemon=daemon,
        )
        return subscription.start()

    def on_cancel_rejected(
        self,
        callback: CancelRejectedCallback,
        *,
        account_id: str | None = None,
        gateway_order_id: str | None = None,
        daemon: bool = True,
    ) -> CallbackSubscription:
        """Start a background callback for rejected or uncertain cancel attempts."""

        subscription = CallbackSubscription(
            lambda stop_event: self.watch_cancel_rejections(
                callback,
                account_id=account_id,
                gateway_order_id=gateway_order_id,
                stop_event=stop_event,
            ),
            daemon=daemon,
        )
        return subscription.start()

    def watch_order_status(
        self,
        callback: OrderStatusCallback,
        *,
        account_id: str | None = None,
        gateway_order_id: str | None = None,
        symbol: str | None = None,
        exchange: str | None = None,
        limit: int | None = 100,
        include_snapshot: bool = False,
        dedupe: bool = True,
        stop_event: threading.Event | None = None,
    ) -> None:
        """Block and invoke ``callback(order, event)`` when order state changes.

        Returning ``False`` from the callback stops the watch loop.
        """

        seen: dict[str, tuple[Any, ...]] = {}

        page_size = _callback_page_size(limit, 500)

        def emit_orders(orders: Iterable[Order], event: RelayEvent, *, filter_locally: bool = False) -> bool:
            for order in orders:
                if filter_locally and not _order_matches(order, gateway_order_id, symbol, exchange):
                    continue
                key = _order_key(order)
                state = _order_state(order)
                if dedupe and seen.get(key) == state:
                    continue
                seen[key] = state
                if callback(order, event) is False:
                    return False
            return True

        def emit(event: RelayEvent) -> bool:
            return emit_orders(
                self.iter_orders(
                    account_id=account_id,
                    gateway_order_id=gateway_order_id,
                    symbol=symbol,
                    exchange=exchange,
                    page_size=page_size,
                ),
                event,
            )

        def reconcile(snapshot: StreamReconciliation) -> object:
            event = snapshot.trigger_event or _snapshot_event("order.reconciliation")
            return emit_orders(snapshot.orders, event, filter_locally=True)

        if include_snapshot and not emit(_snapshot_event("order.snapshot")):
            return

        for event in self.stream_events_resilient(
            account_id=account_id,
            on_reconcile_required=reconcile,
            stop_event=stop_event,
        ):
            if stop_event is not None and stop_event.is_set():
                return
            if event.event_type != "order.changed":
                continue
            if not emit(event):
                return

    def watch_fills(
        self,
        callback: FillCallback,
        *,
        account_id: str | None = None,
        gateway_order_id: str | None = None,
        symbol: str | None = None,
        exchange: str | None = None,
        limit: int | None = 100,
        include_snapshot: bool = False,
        dedupe: bool = True,
        stop_event: threading.Event | None = None,
    ) -> None:
        """Block and invoke ``callback(fill, event)`` when new fills arrive.

        Returning ``False`` from the callback stops the watch loop.
        """

        seen: set[str] = set()

        page_size = _callback_page_size(limit, 500)

        def emit_fills(fills: Iterable[Fill], event: RelayEvent, *, filter_locally: bool = False) -> bool:
            for fill in fills:
                if filter_locally and not _fill_matches(fill, gateway_order_id, symbol, exchange):
                    continue
                key = _fill_key(fill)
                if dedupe and key in seen:
                    continue
                seen.add(key)
                if callback(fill, event) is False:
                    return False
            return True

        def emit(event: RelayEvent) -> bool:
            return emit_fills(
                self.iter_fills(
                    account_id=account_id,
                    gateway_order_id=gateway_order_id,
                    symbol=symbol,
                    exchange=exchange,
                    page_size=page_size,
                ),
                event,
            )

        def reconcile(snapshot: StreamReconciliation) -> object:
            event = snapshot.trigger_event or _snapshot_event("fill.reconciliation")
            return emit_fills(snapshot.fills, event, filter_locally=True)

        if include_snapshot and not emit(_snapshot_event("fill.snapshot")):
            return

        for event in self.stream_events_resilient(
            account_id=account_id,
            on_reconcile_required=reconcile,
            stop_event=stop_event,
        ):
            if stop_event is not None and stop_event.is_set():
                return
            if event.event_type != "fill.changed":
                continue
            if not emit(event):
                return

    def watch_cancel_rejections(
        self,
        callback: CancelRejectedCallback,
        *,
        account_id: str | None = None,
        gateway_order_id: str | None = None,
        stop_event: threading.Event | None = None,
    ) -> None:
        """Block and invoke ``callback(event)`` for failed cancel outcomes."""

        for event in self.stream_events_resilient(
            account_id=account_id,
            on_reconcile_required=lambda _snapshot: True,
            stop_event=stop_event,
        ):
            if stop_event is not None and stop_event.is_set():
                return
            if event.event_type != "order.cancel.rejected":
                continue
            attempt = event.data.get("cancel_attempt")
            if gateway_order_id and (
                not isinstance(attempt, Mapping) or str(attempt.get("gateway_order_id") or "") != gateway_order_id
            ):
                continue
            if callback(event) is False:
                return

    def _refresh(self, kind: str, account_id: str | None, request_id: str | None,
                 trade_date: str | None) -> CommandReceipt:
        account_id = self.account_id if account_id is None else account_id
        if (not isinstance(account_id, str) or not account_id or account_id != account_id.strip() or
                account_id in (".", "..") or any(c in account_id for c in "/%?#")):
            raise ValueError("invalid account_id")
        if request_id is not None and (not isinstance(request_id, str) or request_id.startswith("hx-")
                or not re.fullmatch(r"[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}", request_id)):
            raise ValueError("invalid or reserved refresh request_id")
        query = None
        if trade_date is not None:
            if not isinstance(trade_date, str) or not re.fullmatch(r"[0-9]{4}(?:[0-9]{4}|-[0-9]{2}-[0-9]{2})", trade_date):
                raise ValueError("trade_date must be YYYYMMDD or YYYY-MM-DD")
            query = {"trade_date": canonical_date(trade_date).replace("-", "")}
        data = self._request("POST", f"/v1/accounts/{parse.quote(account_id, safe='')}/{kind}/refresh",
                             query=query, headers={"X-Request-ID": request_id} if request_id else None)
        if request_id is not None and (data.get("request_id") != request_id or data.get("account_id") != account_id
                or data.get("action") != _REFRESH_ACTIONS[kind] or not isinstance(data.get("message_id"), str)
                or not data["message_id"].strip() or data["message_id"].strip() != data["message_id"]):
            raise RelayError("unverified refresh receipt", code="INVALID_REFRESH_RECEIPT",
                             request_id=request_id, raw_response=data)
        return CommandReceipt.from_dict(data)

    def _review_nav_reconciliation(
        self,
        action: str,
        *,
        trade_date: str,
        operator: str,
        account_id: str | None,
        reconciliation_id: str | None,
        note: str | None,
        force: bool,
    ) -> Mapping[str, Any]:
        account_id = self._resolve_account(account_id)
        data = self._request(
            "POST",
            f"/v1/accounts/{parse.quote(account_id)}/performance/nav-reconciliations/{parse.quote(action)}",
            json_body={
                "trade_date": trade_date,
                "operator": operator,
                "reconciliation_id": reconciliation_id,
                "note": note,
                "force": force,
            },
        )
        return data.get("nav_reconciliation_review", data)

    def _resolve_account(self, account_id: str | None) -> str:
        resolved = account_id or self.account_id
        if not resolved:
            raise RelayError("account_id is required")
        return resolved

    def _request(
        self,
        method: str,
        path: str,
        *,
        query: Mapping[str, Any] | None = None,
        json_body: Mapping[str, Any] | None = None,
        headers: Mapping[str, str] | None = None,
    ) -> Mapping[str, Any]:
        payload = self._request_envelope(method, path, query=query, json_body=json_body, headers=headers)
        if "data" in payload:
            data = payload.get("data")
            return data if isinstance(data, Mapping) else {"value": data}
        return payload

    def _request_envelope(
        self,
        method: str,
        path: str,
        *,
        query: Mapping[str, Any] | None = None,
        json_body: Mapping[str, Any] | None = None,
        headers: Mapping[str, str] | None = None,
    ) -> Mapping[str, Any]:
        response = self._open(method, path, query=query, json_body=json_body, headers=headers)
        body = response.read().decode("utf-8")
        payload = json.loads(body) if body else {}
        if isinstance(payload, Mapping) and payload.get("ok") is False:
            raise error_from_payload(payload, status_code=response.status)
        return payload if isinstance(payload, Mapping) else {"value": payload}

    def _request_text(
        self,
        method: str,
        path: str,
        *,
        query: Mapping[str, Any] | None = None,
    ) -> str:
        response = self._open(method, path, query=query)
        return response.read().decode("utf-8")

    def _open(
        self,
        method: str,
        path: str,
        *,
        query: Mapping[str, Any] | None = None,
        json_body: Mapping[str, Any] | None = None,
        headers: Mapping[str, str] | None = None,
        timeout: float | None = None,
        raw_http_errors: bool = False,
    ):
        url = self._url(path, query)
        request_headers = {
            "Accept": "application/json",
            "User-Agent": f"relay-sdk/{SDK_VERSION}",
        }
        data = None
        if json_body is not None:
            data = json.dumps(json_body, separators=(",", ":")).encode("utf-8")
            request_headers["Content-Type"] = "application/json"
        if self.api_key:
            request_headers["Authorization"] = f"Bearer {self.api_key}"
        request_headers.update(headers or {})
        req = request.Request(url, data=data, headers=request_headers, method=method)
        try:
            return self.opener.open(req, timeout=self.timeout if timeout is None else timeout)
        except urlerror.HTTPError as exc:
            if raw_http_errors:
                # The caller owns bounded reads, evidence retention, and close.
                return exc
            body = exc.read().decode("utf-8", errors="replace")
            try:
                payload = json.loads(body) if body else {}
            except json.JSONDecodeError:
                payload = {"error": {"message": body or exc.reason}}
            raise error_from_payload(payload, status_code=exc.code) from exc
        except socket.timeout as exc:
            raise RelayTimeoutError(f"relay request timed out: {url}") from exc
        except urlerror.URLError as exc:
            reason = getattr(exc, "reason", exc)
            if isinstance(reason, socket.timeout):
                raise RelayTimeoutError(f"relay request timed out: {url}") from exc
            raise RelayConnectionError(f"relay connection failed: {reason}") from exc

    def _url(self, path: str, query: Mapping[str, Any] | None = None) -> str:
        path = path if path.startswith("/") else "/" + path
        filtered = {}
        for key, value in (query or {}).items():
            if value is None or value == "":
                continue
            filtered[key] = str(value).lower() if isinstance(value, bool) else value
        suffix = "?" + parse.urlencode(filtered, doseq=True) if filtered else ""
        return self.base_url + path + suffix

    @staticmethod
    def _new_id(prefix: str, account_id: str) -> str:
        return f"sdk-{prefix}-{account_id}-{int(time.time() * 1000)}-{uuid.uuid4().hex[:8]}"


def _effective_fee(rule: Mapping[str, Any], day: str) -> bool:
    try:
        start = canonical_date(rule.get("effective_from"))
        end = rule.get("effective_to")
        return start <= day and (end in (None, "") or day <= canonical_date(end))
    except ValueError:
        return False


def _require_write_receipt_action(receipt: ReceiptT, expected_action: str) -> ReceiptT:
    if receipt.action == expected_action:
        return receipt
    actual = receipt.action or "<missing>"
    raise RelayCommandOutcomeUnknownError(
        f"relay write receipt action {actual!r} does not match {expected_action!r}; reconcile the ledger before retrying",
        code="WRITE_RECEIPT_ACTION_MISMATCH",
        request_id=receipt.request_id or None,
        gateway_order_id=receipt.gateway_order_id or None,
        raw_response=receipt.raw,
    )


def _join_query_values(values: str | Iterable[str] | None) -> str | None:
    if isinstance(values, str) or values is None:
        return values
    return ",".join(str(item) for item in values)


def _resolved_batch_child(
    order: Order,
    *,
    index: int,
    acceptance: str = "accepted",
    command_status: CommandStatus | None = None,
) -> BatchOrderOutcome:
    batch_index = order.adapter_context.get("batch_index")
    try:
        batch_index = int(batch_index) if batch_index is not None else index
    except (TypeError, ValueError):
        batch_index = index

    status = order.status.strip().lower()
    outcome = "pending"
    code = order.reject_code
    message = order.reject_message
    if status == "rejected":
        outcome = "rejected"
    elif status and status != "created":
        outcome = "accepted"
    elif command_status is not None:
        replies = tuple(command_status.replies)
        unknown = next(
            (reply for reply in reversed(replies) if reply.code.strip().upper() == "COMMAND_OUTCOME_UNKNOWN"),
            None,
        )
        not_ready = next(
            (reply for reply in reversed(replies) if reply.code.strip().upper() == "BROKER_NOT_READY"),
            None,
        )
        rejected = next(
            (
                reply
                for reply in reversed(replies)
                if reply.status.strip().lower() in {"failed", "rejected"}
                and reply.code.strip().upper() not in {"BROKER_NOT_READY", "COMMAND_OUTCOME_UNKNOWN"}
            ),
            None,
        )
        if unknown is not None:
            outcome, code, message = "outcome_unknown", unknown.code, unknown.message
        elif not_ready is not None:
            outcome, code, message = "broker_not_ready", not_ready.code, not_ready.message
        elif rejected is not None:
            outcome, code, message = "rejected", rejected.code, rejected.message

    return BatchOrderOutcome(
        index=batch_index,
        account_id=order.account_id,
        gateway_order_id=order.gateway_order_id,
        client_order_id=order.client_order_id,
        idempotency_key=order.idempotency_key,
        acceptance=acceptance,
        outcome=outcome,
        order_status=order.status,
        terminal=order.is_terminal,
        code=code,
        message=message,
        order=order,
    )


def _order_fee_page(
    envelope: Mapping[str, Any], account: str, query: Mapping[str, Any],
) -> OrderFeePage:
    request_id = envelope.get("request_id")

    def invalid(reason: str, code: str = "PAGINATION_QUERY_DRIFT") -> RelayPaginationError:
        return RelayPaginationError(reason, code=code, request_id=request_id, raw_response=envelope)

    def day(value: Any) -> str:
        if value is None or value == "":
            return ""
        if isinstance(value, str) and re.fullmatch(r"[0-9]{8}|[0-9]{4}-[0-9]{2}-[0-9]{2}", value):
            compact = value.replace("-", "")
            try:
                return date.fromisoformat(f"{compact[:4]}-{compact[4:6]}-{compact[6:]}").isoformat()
            except ValueError:
                pass
        raise invalid("invalid fee date")

    data = envelope.get("data")
    if not isinstance(data, Mapping) or not isinstance(request_id, str) or not request_id.strip():
        raise invalid("missing fee audit envelope")
    rows, count = data.get("fees"), data.get("count")
    if (not isinstance(rows, list) or type(count) is not int or count != len(rows)
            or count > min(query["limit"], 500)):
        raise invalid("fee page count mismatch", "PAGINATION_COUNT_MISMATCH")
    echoed = data.get("query")
    if not isinstance(echoed, Mapping) or echoed.get("account_id") != account:
        raise invalid("fee query account mismatch")
    dates = {k: day(query[k]) for k in ("trade_date", "date_from", "date_to")}
    if any(day(echoed.get(k)) != v for k, v in dates.items()):
        raise invalid("fee query date mismatch")
    if (echoed.get("cursor", "") != (query["cursor"] or "")
            or echoed.get("gateway_order_id", "") != (query["gateway_order_id"] or "")
            or echoed.get("fee_complete") is not query["fee_complete"]):
        raise invalid("fee query filter or cursor mismatch")
    next_cursor = data.get("next_cursor", "")
    if not isinstance(next_cursor, str) or next_cursor.strip() != next_cursor or (next_cursor and not rows):
        raise invalid("invalid next fee cursor")
    for row in rows:
        if not isinstance(row, Mapping) or row.get("account_id") != account:
            raise invalid("fee row account mismatch")
        actual = day(row.get("trade_date"))
        if (not actual or (dates["trade_date"] and actual != dates["trade_date"])
                or actual < dates["date_from"] or (dates["date_to"] and actual > dates["date_to"])):
            raise invalid("fee row date mismatch")
        if ((query["gateway_order_id"] and row.get("gateway_order_id") != query["gateway_order_id"])
                or (query["fee_complete"] is not None and row.get("fee_complete") is not query["fee_complete"])):
            raise invalid("fee row outside requested scope")
    return OrderFeePage(
        items=tuple(OrderFeeRecord.from_dict(item) for item in rows), count=count,
        next_cursor=next_cursor, query=dict(echoed), request_id=request_id,
        time=str(envelope.get("time") or ""), raw=dict(envelope),
    )


def _iterate_pages(
    load_page: Callable[[str | None], Any],
    *,
    cursor: str | None,
    max_pages: int,
    max_items: int | None,
) -> Iterable[Any]:
    """Flatten validated pages into a bounded business-object iterator."""

    if max_pages <= 0:
        raise ValueError("max_pages must be positive")
    if max_items is not None and max_items < 0:
        raise ValueError("max_items must be non-negative")

    def generate() -> Iterable[Any]:
        if max_items == 0:
            return

        item_count = 0
        for page in _iterate_page_objects(
            load_page,
            cursor=cursor,
            max_pages=max_pages,
        ):
            for item in page.items:
                if max_items is not None and item_count >= max_items:
                    return
                yield item
                item_count += 1

            if max_items is not None and item_count >= max_items:
                return

    return generate()


def _iterate_page_objects(
    load_page: Callable[[str | None], Any],
    *,
    cursor: str | None,
    max_pages: int,
) -> Iterable[Any]:
    """Iterate validated page objects and retain their public audit envelopes."""

    if max_pages <= 0:
        raise ValueError("max_pages must be positive")

    def generate() -> Iterable[Any]:
        current_cursor = str(cursor or "").strip()
        seen_cursors = {current_cursor} if current_cursor else set()
        expected_query: str | None = None
        page_count = 0

        while True:
            if page_count >= max_pages:
                raise RelayPaginationError(
                    f"pagination exceeded max_pages={max_pages} before reaching an empty cursor",
                    code="PAGINATION_LIMIT_EXCEEDED",
                )

            page = load_page(current_cursor or None)
            page_count += 1
            items = tuple(page.items)
            if page.count != len(items):
                raise RelayPaginationError(
                    f"page count mismatch: server={page.count}, decoded={len(items)}",
                    code="PAGINATION_COUNT_MISMATCH",
                    request_id=page.request_id or None,
                    raw_response=page.raw,
                )

            query_signature = _pagination_query_signature(page.query)
            if query_signature is not None:
                if expected_query is None:
                    expected_query = query_signature
                elif query_signature != expected_query:
                    raise RelayPaginationError(
                        "server normalized query changed while pagination was in progress",
                        code="PAGINATION_QUERY_DRIFT",
                        request_id=page.request_id or None,
                        raw_response=page.raw,
                    )

            yield page

            next_cursor = str(page.next_cursor or "").strip()
            if not next_cursor:
                return
            if next_cursor in seen_cursors:
                raise RelayPaginationError(
                    f"server repeated pagination cursor {next_cursor!r}",
                    code="PAGINATION_CURSOR_LOOP",
                    request_id=page.request_id or None,
                    raw_response=page.raw,
                )
            seen_cursors.add(next_cursor)
            current_cursor = next_cursor

    return generate()


def _pagination_query_signature(query: Mapping[str, Any]) -> str | None:
    if not query:
        return None
    fixed_query = {key: value for key, value in query.items() if key != "cursor"}
    return json.dumps(fixed_query, sort_keys=True, separators=(",", ":"), default=str)


def _callback_page_size(limit: int | None, maximum: int) -> int:
    if limit is None or limit <= 0:
        return maximum
    return min(limit, maximum)


def _order_matches(
    order: Order,
    gateway_order_id: str | None,
    symbol: str | None,
    exchange: str | None,
) -> bool:
    if gateway_order_id and order.gateway_order_id != gateway_order_id:
        return False
    if symbol and symbol not in {order.symbol, f"{order.symbol}.{order.exchange}"}:
        return False
    if exchange and order.exchange.upper() != exchange.upper():
        return False
    return True


def _fill_matches(
    fill: Fill,
    gateway_order_id: str | None,
    symbol: str | None,
    exchange: str | None,
) -> bool:
    if gateway_order_id and fill.gateway_order_id != gateway_order_id:
        return False
    if symbol and symbol not in {fill.symbol, f"{fill.symbol}.{fill.exchange}"}:
        return False
    if exchange and fill.exchange.upper() != exchange.upper():
        return False
    return True


def _event_requires_reconciliation(event: RelayEvent) -> bool:
    value = event.data.get("reconciliation_required")
    return value is True or str(value).lower() in {"1", "true", "yes"}


def _stream_reconciliation_reason(event: RelayEvent, connection_number: int) -> str:
    reason = str(event.data.get("reason") or "").strip()
    if reason:
        return reason
    resume_status = str(event.data.get("resume_status") or "").strip()
    if resume_status:
        return f"stream_{resume_status}"
    if connection_number > 1:
        return "stream_reconnected"
    return "stream_gap"


def _event_cursor_relation(previous: str, current: str) -> str:
    previous = str(previous or "").strip()
    current = str(current or "").strip()
    if not previous or not current:
        return "forward"
    if previous == current:
        return "duplicate"
    previous_parts = _parse_event_cursor(previous)
    current_parts = _parse_event_cursor(current)
    if previous_parts is None or current_parts is None:
        return "forward"
    if previous_parts[0] != current_parts[0]:
        return "epoch_changed"
    if current_parts[1] < previous_parts[1]:
        return "out_of_order"
    return "forward"


def _parse_event_cursor(cursor: str) -> tuple[str, int] | None:
    if not cursor.startswith("evt-") or "-" not in cursor[len("evt-") :]:
        return None
    epoch, sequence_text = cursor[len("evt-") :].rsplit("-", 1)
    try:
        sequence = int(sequence_text)
    except ValueError:
        return None
    if not epoch or sequence < 0:
        return None
    return epoch, sequence


def _snapshot_event(event_type: str) -> RelayEvent:
    return RelayEvent(event_type=event_type, source="relay-sdk")


def _order_key(order: Order) -> str:
    identity = order.gateway_order_id or order.client_order_id or f"{order.order_id}:{order.symbol}"
    return "|".join([order.account_id, order.trade_date, identity])


def _order_state(order: Order) -> tuple[Any, ...]:
    return (
        order.status,
        order.gateway_status,
        order.cum_filled_qty,
        order.leaves_qty,
        order.avg_fill_price,
        order.is_terminal,
        order.reject_message,
    )


def _fill_key(fill: Fill) -> str:
    if fill.fill_id:
        return "|".join([fill.account_id, fill.trade_date, fill.gateway_order_id, fill.fill_id])
    return "|".join(
        [
            fill.account_id,
            fill.trade_date,
            fill.gateway_order_id,
            fill.order_stream_id,
            str(fill.match_timestamp),
            str(fill.qty),
            str(fill.price),
        ]
    )
