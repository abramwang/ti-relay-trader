#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
PYTHON_BIN="${RELAY_PYTHON_BIN:-python3}"
REPORT_DIR="${RELAY_JOB_REPORT_DIR:-/var/log/relay/reports}"
STATE_DIR="${RELAY_JOB_STATE_DIR:-/var/log/relay/state}"
PERFORMANCE_ACCOUNT_IDS="${RELAY_PERFORMANCE_ACCOUNT_IDS:-}"
RELAY_CONFIG_PATH="${RELAY_CONFIG_PATH:-$ROOT_DIR/config/relay.prod.yaml}"
RELAYCTL_BIN="${RELAYCTL_BIN:-$ROOT_DIR/.runtime/bin/relayctl}"
export PYTHONPATH="$ROOT_DIR/src:$ROOT_DIR/sdk/python${PYTHONPATH:+:$PYTHONPATH}"

if [[ -z "$PERFORMANCE_ACCOUNT_IDS" ]]; then
  echo "relay canonical performance: RELAY_PERFORMANCE_ACCOUNT_IDS is required" >&2
  exit 2
fi

target_date="${RELAY_TARGET_DATE:-$(TZ=Asia/Shanghai date +%Y%m%d)}"
if [[ ! "$target_date" =~ ^[0-9]{8}$ ]]; then
  echo "relay canonical performance: invalid target date [$target_date]" >&2
  exit 2
fi

mkdir -p "$REPORT_DIR" "$STATE_DIR"
report="$REPORT_DIR/performance_canonical.json"
marker="$STATE_DIR/performance-canonical-$target_date"

account_args=()
accounts=()
IFS=',' read -r -a configured_accounts <<< "$PERFORMANCE_ACCOUNT_IDS"
for account_id in "${configured_accounts[@]}"; do
  account_id="${account_id//[[:space:]]/}"
  if [[ -n "$account_id" ]]; then
    account_args+=(--account-id "$account_id")
    accounts+=("$account_id")
  fi
done
if [[ ${#account_args[@]} -eq 0 ]]; then
  echo "relay canonical performance: no valid performance accounts configured" >&2
  exit 2
fi

selection="$(printf '%s\n' "${accounts[@]}" | LC_ALL=C sort -u | paste -sd, -)"
for state in review skipped done; do
  if [[ -f "$marker.$state" ]]; then
    if [[ "$(<"$marker.$state")" != "$target_date $selection" ]]; then
      echo "relay canonical performance: prior marker scope differs or is unknown; review required" >&2
      exit 2
    fi
    case "$state" in
      done) echo "relay canonical performance: already completed for $target_date" ;;
      skipped) echo "relay canonical performance: not applicable for $target_date" ;;
      review) echo "relay canonical performance: polling stopped for $target_date; review required" >&2; exit 1 ;;
    esac
    exit 0
  fi
done

# Never consume yesterday's report after a failed or interrupted invocation.
attempt="$(mktemp "$REPORT_DIR/.canonical-$target_date.XXXXXX")"
trap 'rm -f "$attempt"' EXIT
export RELAY_CONFIG_PATH RELAYCTL_BIN
set +e
"$PYTHON_BIN" -m relay.jobs.performance_canonical \
  "${account_args[@]}" \
  --target-date "$target_date" \
  --timeout "${RELAY_PERFORMANCE_HTTP_TIMEOUT_SECONDS:-30}" \
  --persist \
  --trigger meridian_watermark_poll \
  --watermark-retry-until "${RELAY_CANONICAL_WATERMARK_RETRY_UNTIL:-19:10}" \
  --output "$attempt"
status=$?
set -e

if [[ ! -s "$attempt" ]]; then
  printf '%s\n' "$target_date $selection" > "$marker.review"
  echo "relay canonical performance: missing fresh report; review required" >&2
  exit 1
fi
if ! state="$("$PYTHON_BIN" - "$attempt" "$target_date" "$selection" "$status" <<'PY'
import json
import sys

with open(sys.argv[1], encoding="utf-8") as handle:
    report = json.load(handle)
day = report.get("trading_day", {})
if str(day.get("target_trade_date", "")).replace("-", "") != sys.argv[2]:
    raise ValueError("canonical report date mismatch")
if report.get("poll_finished") is not True:
    print("waiting")
elif day.get("is_trading_day") is False and report.get("skipped") and report.get("ok"):
    print("skipped")
elif sorted(report.get("selected_account_ids", [])) != sys.argv[3].split(","):
    raise ValueError("canonical report account selection mismatch")
elif sys.argv[4] != "0" or report.get("ok") is not True:
    print("review")
elif report.get("canonical_completed") is True and not report.get("completed_with_account_issues"):
    print("done")
elif report.get("skipped") and not report.get("completed_with_account_issues"):
    print("skipped")
else:
    print("review")
PY
)"
then
  printf '%s\n' "$target_date $selection" > "$marker.review"
  exit 1
fi
mv "$attempt" "$report"
if [[ "$state" != waiting ]]; then
  printf '%s\n' "$target_date $selection" > "$marker.$state"
fi

exit "$status"
