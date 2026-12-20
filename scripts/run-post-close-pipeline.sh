#!/usr/bin/env bash
set -uo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
PYTHON_BIN="${RELAY_PYTHON_BIN:-python3}"
REPORT_DIR="${RELAY_JOB_REPORT_DIR:-/var/log/relay/reports}"
PERFORMANCE_LOCK="${RELAY_PERFORMANCE_LOCK:-/tmp/relay-performance-daily.lock}"
PERFORMANCE_ACCOUNT_IDS="${RELAY_PERFORMANCE_ACCOUNT_IDS:-}"
PERFORMANCE_HTTP_TIMEOUT_SECONDS="${RELAY_PERFORMANCE_HTTP_TIMEOUT_SECONDS:-30}"
SETTLEMENT_HTTP_TIMEOUT_SECONDS="${RELAY_SETTLEMENT_HTTP_TIMEOUT_SECONDS:-60}"
REFRESH_TIMEOUT_SECONDS="${RELAY_REFRESH_TIMEOUT_SECONDS:-180}"
RELAY_CONFIG_PATH="${RELAY_CONFIG_PATH:-$ROOT_DIR/config/relay.prod.yaml}"
export RELAY_CONFIG_PATH
export PYTHONPATH="$ROOT_DIR/src:$ROOT_DIR/sdk/python${PYTHONPATH:+:$PYTHONPATH}"

mkdir -p "$REPORT_DIR"

capture_report="$REPORT_DIR/post_close_capture.json"
post_report="$REPORT_DIR/post_close_settlement.json"
performance_report="$REPORT_DIR/performance_daily.json"
performance_publish_report="$REPORT_DIR/performance_publish.json"
target_args=()
if [[ -n "${RELAY_TARGET_DATE:-}" ]]; then
  target_args=(--target-date "$RELAY_TARGET_DATE")
fi

echo "relay post-close pipeline: starting broker close capture"
if ! "$PYTHON_BIN" -m relay.jobs.post_close_capture \
  --persist \
  --trigger cron \
  --refresh-timeout-seconds "$REFRESH_TIMEOUT_SECONDS" \
  --settlement-timeout-seconds "$SETTLEMENT_HTTP_TIMEOUT_SECONDS" \
  --output "$capture_report" \
  "${target_args[@]}"; then
  echo "relay post-close pipeline: broker close capture failed; settlement and performance skipped" >&2
  exit 1
fi

readarray -t capture_state < <("$PYTHON_BIN" - "$capture_report" <<'PY'
import json
import sys

with open(sys.argv[1], encoding="utf-8") as handle:
    report = json.load(handle)
if report.get("skipped"):
    print("skipped")
    print("")
elif report.get("ok") is not True or report.get("errors") or report.get("dry_run"):
    print("failed")
    print("")
else:
    snapshot = report.get("broker_close_snapshot") or {}
    result = snapshot.get("result") or {}
    target_date = str((report.get("trading_day") or {}).get("target_trade_date") or "").replace("-", "")
    snapshot_date = str(result.get("trade_date") or "").replace("-", "")
    successful_accounts = [
        str(item.get("account_id"))
        for item in result.get("accounts", [])
        if isinstance(item.get("account_id"), str) and item["account_id"] and item.get("asset_snapshot_written") is True and not item.get("errors")
        and type(item.get("positions_count")) is int
        and item["positions_count"] >= 0
        and type(item.get("position_snapshots_written")) is int
        and item["position_snapshots_written"] == item["positions_count"]
    ]
    account_ids = [item.get("account_id") for item in result.get("accounts", [])]
    if (snapshot.get("ok") is not True or snapshot.get("error") or result.get("errors")
            or result.get("status") != "completed" or result.get("snapshot_type") != "broker_close"
            or result.get("dry_run") or not target_date or snapshot_date != target_date
            or not successful_accounts or len(set(account_ids)) != len(account_ids)):
        print("failed")
        print("")
    else:
        print("ready")
        print(target_date)
        for account_id in successful_accounts:
            print(account_id)
PY
)

case "${capture_state[0]:-failed}" in
  skipped)
    echo "relay post-close pipeline: non-trading day; settlement and performance skipped"
    exit 0
    ;;
  ready)
    ;;
  *)
    echo "relay post-close pipeline: broker close capture report is not successful; settlement and performance skipped" >&2
    exit 1
    ;;
esac

trade_date="${capture_state[1]:-}"
if [[ ! "$trade_date" =~ ^[0-9]{8}$ ]]; then
  echo "relay post-close pipeline: invalid broker capture target_trade_date [$trade_date]" >&2
  exit 1
fi

settlement_account_args=()
for account_id in "${capture_state[@]:2}"; do
  if [[ -n "$account_id" ]]; then
    settlement_account_args+=(--account-id "$account_id")
  fi
done
if [[ ${#settlement_account_args[@]} -eq 0 ]]; then
  echo "relay post-close pipeline: broker capture returned no successful accounts" >&2
  exit 1
fi

echo "relay post-close pipeline: broker close captured for $trade_date; starting settlement"
if ! "$PYTHON_BIN" -m relay.jobs.post_close_settlement \
  "${settlement_account_args[@]}" \
  --target-date "$trade_date" \
  --skip-refresh \
  --persist \
  --trigger post_close_capture_success \
  --settlement-timeout-seconds "$SETTLEMENT_HTTP_TIMEOUT_SECONDS" \
  --output "$post_report"; then
  echo "relay post-close pipeline: settlement deferred or failed; broker close snapshot remains available" >&2
  exit 1
fi

readarray -t settlement_state < <("$PYTHON_BIN" - "$post_report" "$trade_date" <<'PY'
import json
import sys

with open(sys.argv[1], encoding="utf-8") as handle:
    report = json.load(handle)
snapshot = report.get("settlement_snapshot") or {}
result = snapshot.get("result") or {}
target_date = sys.argv[2]
reported_date = str((report.get("trading_day") or {}).get("target_trade_date") or "").replace("-", "")
snapshot_date = str(result.get("trade_date") or "").replace("-", "")
accounts = result.get("accounts") or []
identities = [item.get("account_id") for item in accounts]
successful = [
    item["account_id"] for item in accounts
    if isinstance(item.get("account_id"), str) and item["account_id"]
    and item.get("asset_snapshot_written") is True and not item.get("errors")
    and type(item.get("positions_count")) is int and item["positions_count"] >= 0
    and type(item.get("position_snapshots_written")) is int
    and item["position_snapshots_written"] == item["positions_count"]
]
if (report.get("ok") is True and not report.get("skipped") and not report.get("errors") and not report.get("dry_run")
        and snapshot.get("ok") is True and not snapshot.get("error") and not result.get("errors")
        and result.get("status") == "completed" and result.get("snapshot_type") == "close"
        and result.get("input_snapshot_type") == "broker_close" and not result.get("dry_run") and not result.get("snapshot_only")
        and reported_date == target_date and snapshot_date == target_date
        and len(set(identities)) == len(identities) and successful):
    print("ready")
    for account_id in successful:
        print(account_id)
    excluded = [str(account_id) for account_id in identities if account_id not in successful]
    if excluded:
        print("relay post-close pipeline: settlement incomplete for accounts: " + ",".join(excluded), file=sys.stderr)
else:
    print("failed")
PY
)

if [[ "${settlement_state[0]:-failed}" != "ready" ]]; then
  echo "relay post-close pipeline: settlement report is not successful; performance skipped" >&2
  exit 1
fi

if [[ -z "$PERFORMANCE_ACCOUNT_IDS" ]]; then
  echo "relay post-close pipeline: RELAY_PERFORMANCE_ACCOUNT_IDS is required" >&2
  exit 2
fi

performance_args=()
performance_account_ids=()
declare -A captured_accounts=()
declare -A settled_accounts=()
declare -A selected_accounts=()
for account_id in "${capture_state[@]:2}"; do
  if [[ -n "$account_id" ]]; then
    captured_accounts["$account_id"]=1
  fi
done
for account_id in "${settlement_state[@]:1}"; do
  if [[ -n "$account_id" ]]; then
    settled_accounts["$account_id"]=1
  fi
done
IFS=',' read -r -a configured_accounts <<< "$PERFORMANCE_ACCOUNT_IDS"
for account_id in "${configured_accounts[@]}"; do
  account_id="${account_id//[[:space:]]/}"
  if [[ -n "$account_id" && -n "${captured_accounts[$account_id]:-}" && -n "${settled_accounts[$account_id]:-}" && -z "${selected_accounts[$account_id]:-}" ]]; then
    performance_args+=(--account-id "$account_id")
    performance_account_ids+=("$account_id")
    selected_accounts["$account_id"]=1
  elif [[ -n "$account_id" && -z "${selected_accounts[$account_id]:-}" ]]; then
    echo "relay post-close pipeline: performance deferred for $account_id; complete capture and settlement required" >&2
  fi
done
if [[ ${#performance_args[@]} -eq 0 ]]; then
  echo "relay post-close pipeline: no configured performance account has complete broker and settlement snapshots" >&2
  exit 2
fi

performance_accounts_csv="$(IFS=,; echo "${performance_account_ids[*]}")"
review_args=(
  --target-date "$trade_date" --timeout "$PERFORMANCE_HTTP_TIMEOUT_SECONDS"
  --preview-timeout-seconds "${RELAY_PERFORMANCE_PREVIEW_TIMEOUT_SECONDS:-${RELAY_PERFORMANCE_HTTP_TIMEOUT_SECONDS:-60}}"
  --persist --trigger post_close_success --output "$performance_report"
)
# Parse the same arguments before publishing; this does not execute the job.
if ! "$PYTHON_BIN" - "${performance_args[@]}" "${review_args[@]}" <<'PY'
from relay.jobs.common import parse_args
parse_args("performance_daily", "check post-close review arguments")
PY
then
  echo "relay post-close pipeline: invalid review configuration; no publication attempted" >&2
  exit 2
fi
exec 9>"$PERFORMANCE_LOCK"
if ! flock -n 9; then
  echo "relay post-close pipeline: performance lock busy; no publication attempted" >&2
  exit 1
fi
attempt="$(mktemp "$REPORT_DIR/.publisher-$trade_date.XXXXXX")" || exit 1
trap 'rm -f "$attempt"' EXIT
echo "relay post-close pipeline: settlement succeeded for $trade_date; publishing performance NAV"
"$PYTHON_BIN" -m relay.jobs.relayctl_release --publish-date "$trade_date" \
  --accounts "$performance_accounts_csv" > "$attempt"
publisher_status=$?
if [[ "$publisher_status" == 78 ]]; then
  echo "relay post-close pipeline: publisher not started; check approved release" >&2
  publication_args=(--publication-blocked)
elif [[ "$publisher_status" != 0 || ! -s "$attempt" ]] || ! mv -T "$attempt" "$performance_publish_report"; then
  echo "relay post-close pipeline: publisher or receipt failed; checking ledger without retry" >&2
  publisher_status=1
  publication_args=(--publication-failed)
else
  publication_args=(--publication-report "$performance_publish_report" --publisher-sha256 "$RELAYCTL_SHA256")
fi

echo "relay post-close pipeline: verifying account publication status"
if ! "$PYTHON_BIN" -m relay.jobs.performance_daily \
  "${performance_args[@]}" \
  "${publication_args[@]}" \
  "${review_args[@]}"; then
  echo "relay post-close pipeline: performance failed" >&2
  exit 1
fi

if [[ "$publisher_status" != 0 ]]; then
  exit 1
fi
echo "relay post-close pipeline: completed for $trade_date; performance accounts=$performance_accounts_csv"
