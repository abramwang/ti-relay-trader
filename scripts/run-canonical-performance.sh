#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
PYTHON_BIN="${RELAY_PYTHON_BIN:-python3}"
REPORT_DIR="${RELAY_JOB_REPORT_DIR:-/var/log/relay/reports}"
STATE_DIR="${RELAY_JOB_STATE_DIR:-/var/log/relay/state}"
PERFORMANCE_ACCOUNT_IDS="${RELAY_PERFORMANCE_ACCOUNT_IDS:-}"
PERFORMANCE_LOCK="${RELAY_PERFORMANCE_LOCK:-/tmp/relay-performance-daily.lock}"
RELAY_CONFIG_PATH="${RELAY_CONFIG_PATH:-$ROOT_DIR/config/relay.prod.yaml}"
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
daily="$REPORT_DIR/performance_daily.json"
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

# The outer cron lock only serializes polls, not a late post-close publisher.
exec 9>"$PERFORMANCE_LOCK"
if ! flock -n 9; then
  echo "relay canonical performance: performance lock busy; no publication attempted" >&2
  exit 1
fi
selection="$(printf '%s\n' "${accounts[@]}" | LC_ALL=C sort -u | paste -sd, -)"
digest=""
if [[ -f "$daily" ]]; then
  digest="$(sha256sum "$daily")"
  digest="${digest%% *}"
fi
scope="$target_date $selection ${digest:-no-report}"
for state in review skipped done; do
  if [[ -f "$marker.$state" ]]; then
    if [[ "$(<"$marker.$state")" != "$scope" ]]; then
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
export RELAY_CONFIG_PATH
set +e
"$PYTHON_BIN" -m relay.jobs.performance_canonical \
  "${account_args[@]}" \
  --target-date "$target_date" \
  --timeout "${RELAY_PERFORMANCE_HTTP_TIMEOUT_SECONDS:-30}" \
  --preview-timeout-seconds "${RELAY_PERFORMANCE_PREVIEW_TIMEOUT_SECONDS:-${RELAY_PERFORMANCE_HTTP_TIMEOUT_SECONDS:-60}}" \
  --persist \
  --trigger meridian_watermark_poll \
  --post-close-report "$daily" \
  --watermark-retry-until "${RELAY_CANONICAL_WATERMARK_RETRY_UNTIL:-19:10}" \
  --output "$attempt"
status=$?
set -e

if [[ ! -s "$attempt" ]]; then
  printf '%s\n' "$scope" > "$marker.review"
  echo "relay canonical performance: missing fresh report; review required" >&2
  exit 1
fi
if ! state="$("$PYTHON_BIN" - "$attempt" "$target_date" "$selection" "$status" "$digest" <<'PY'
import json
import sys

with open(sys.argv[1], encoding="utf-8") as handle:
    report = json.load(handle)
day = report.get("trading_day", {})
scope = report.get("post_close_scope", {})
configured = sys.argv[3].split(",")
selected = sorted(report.get("selected_account_ids", []))
if str(day.get("target_trade_date", "")).replace("-", "") != sys.argv[2]:
    raise ValueError("canonical report date mismatch")
if report.get("poll_finished") is not True:
    print("waiting")
elif sys.argv[4] != "0" or report.get("ok") is not True:
    print("review")
elif day.get("is_trading_day") is False and report.get("skipped"):
    print("skipped")
elif (day.get("is_trading_day") is not True or not selected or not scope.get("run_id")
      or not sys.argv[5] or scope.get("report_sha256") != sys.argv[5]
      or scope.get("configured_account_ids") != configured or scope.get("selected_account_ids") != selected
      or not isinstance(scope.get("deferred_account_ids"), list)
      or sorted(selected + scope["deferred_account_ids"]) != configured):
    raise ValueError("canonical report account selection mismatch")
elif report.get("canonical_completed") is True and not report.get("completed_with_account_issues"):
    print("done")
elif report.get("skipped") and not report.get("completed_with_account_issues"):
    print("skipped")
else:
    print("review")
PY
)"
then
  printf '%s\n' "$scope" > "$marker.review"
  exit 1
fi
mv "$attempt" "$report"
if [[ "$state" != waiting ]]; then
  printf '%s\n' "$scope" > "$marker.$state"
fi

exit "$status"
