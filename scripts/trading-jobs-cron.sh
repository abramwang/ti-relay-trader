#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
MARKER_BEGIN="# RELAY_TRADER_CRON_BEGIN"
MARKER_END="# RELAY_TRADER_CRON_END"
JOB_PIN_RE='/usr/bin/python3 -I -S /[A-Za-z0-9_./-]+/scripts/trading-job-release\.py run [0-9a-f]{64}'
CRON_LOG_DIR="${RELAY_CRON_LOG_DIR:-/var/log/relay}"
PERFORMANCE_ACCOUNT_IDS="${RELAY_PERFORMANCE_ACCOUNT_IDS:-307000051387,307000051388,314000046830,314000045768}"

current_crontab() {
  crontab -l 2>/dev/null || true
}

without_managed_block() {
  current_crontab | sed "/^${MARKER_BEGIN}$/,/^${MARKER_END}$/d"
}

read_plan() {
  local dest="$1"
  if ! LC_ALL=C crontab -l > "$dest" 2> "$dest.error"; then
    if [[ -s "$dest" || "$(<"$dest.error")" != "no crontab for $(id -un)" ]]; then
      echo "relay cron: cannot read current plan; refusing replacement" >&2
      return 1
    fi
  fi
}

without_release_pin() {
  # Normalize only the exact wrapper for each lock. Job arguments, order and times still have to match.
  sed -E '
    s#env RELAYCTL_BIN=/[A-Za-z0-9_./-]+ RELAYCTL_SHA256=[0-9a-f]{64} (flock -n /tmp/relay-(post-close-pipeline|performance-canonical|snapshot-[0-9]+)\.lock )#\1#
    s#(flock -n /tmp/relay-snapshot-[0-9]+\.lock )'"$JOB_PIN_RE"' snapshot #\1snapshot #
    s#(flock -n /tmp/relay-pre-open-init\.lock )'"$JOB_PIN_RE"' pre-open #\1python3 -m relay.jobs.pre_open_init #
    s#(flock -n /tmp/relay-post-close-pipeline\.lock )'"$JOB_PIN_RE"' post-close #\1$RELAY_HOME/scripts/run-post-close-pipeline.sh #
    s#(flock -n /tmp/relay-performance-canonical\.lock )'"$JOB_PIN_RE"' canonical #\1$RELAY_HOME/scripts/run-canonical-performance.sh #
  ' "$1"
}

check_current_jobs() {
  local -a pins
  local expected=5 close_count
  sed -n "/^${MARKER_BEGIN}$/,/^${MARKER_END}$/p" "$1" > "$2"
  if grep -Fq 'trading-job-release.py' "$2"; then
    if [[ -z "${RELAY_JOB_DIR:-}" ]]; then
      echo "relay cron: refusing to revert pinned jobs to checkout paths" >&2
      return 1
    fi
    mapfile -t pins < <(grep -oE "$JOB_PIN_RE" "$2")
    if grep -q ' snapshot ' "$2"; then
      close_count="$(grep -c ' snapshot close ' "$2" || true)"
      if [[ "$(grep -c ' snapshot open ' "$2")" != 1 || "$(grep -c ' snapshot broker_close ' "$2")" != 1 ||
            "$close_count" -gt 1 || "$(grep -c ' snapshot ' "$2")" != $((2 + close_count)) || -z "${RELAY_SNAPSHOT_ACCOUNT:-}" ]]; then
        echo "relay cron: incomplete snapshot schedule or missing snapshot configuration" >&2
        return 1
      fi
      if [[ "$close_count" == 1 && -z "${RELAY_SNAPSHOT_CLOSE_ENABLED:-}" ]]; then
        echo "relay cron: existing close valuation requires explicit RELAY_SNAPSHOT_CLOSE_ENABLED=true or false" >&2
        return 1
      fi
      expected=$((7 + close_count))
    fi
    if [[ "${#pins[@]}" != "$expected" || "$(printf '%s\n' "${pins[@]}" | sort -u | wc -l)" != 1 ]]; then
      echo "relay cron: incomplete or inconsistent job release pins" >&2
      return 1
    fi
  fi
}

install_cron() (
  local action="$1" staging release
  local close_enabled="${RELAY_SNAPSHOT_CLOSE_ENABLED-false}"
  local -a required=()
  case "$close_enabled" in
    true) required=(--require-snapshot close) ;;
    false) ;;
    *) echo "relay cron: RELAY_SNAPSHOT_CLOSE_ENABLED must be true or false" >&2; exit 2 ;;
  esac
  local pre='python3 -m relay.jobs.pre_open_init' post='$RELAY_HOME/scripts/run-post-close-pipeline.sh'
  local canonical='$RELAY_HOME/scripts/run-canonical-performance.sh' runner
  if [[ ! "${RELAYCTL_BIN:-}" =~ ^/[A-Za-z0-9_./-]+$ ]]; then
    echo "relay cron: set RELAYCTL_BIN to an absolute cron-safe release path" >&2
    exit 2
  fi
  /usr/bin/python3 -I -S "$ROOT_DIR/src/relay/jobs/relayctl_release.py" --check
  if [[ -n "${RELAY_JOB_DIR:-}" || -n "${RELAY_JOB_SHA256:-}" ]]; then
    if [[ ! "${RELAY_JOB_DIR:-}" =~ ^/[A-Za-z0-9_./-]+$ || ! "${RELAY_JOB_SHA256:-}" =~ ^[0-9a-f]{64}$ ]]; then
      echo "relay cron: supply a cron-safe absolute RELAY_JOB_DIR and RELAY_JOB_SHA256" >&2
      exit 2
    fi
    /usr/bin/python3 -I -S "$ROOT_DIR/scripts/trading-job-release.py" check "$RELAY_JOB_DIR" "$RELAY_JOB_SHA256" "${required[@]}"
    runner="/usr/bin/python3 -I -S $RELAY_JOB_DIR/scripts/trading-job-release.py run $RELAY_JOB_SHA256"
    pre="$runner pre-open"
    post="$runner post-close"
    canonical="$runner canonical"
  fi
  local catalog="${RELAY_SNAPSHOT_CATALOG:-}" profile="${RELAY_SNAPSHOT_PROFILE:-}" account="${RELAY_SNAPSHOT_ACCOUNT:-}"
  # The approved performance binary may predate securities-snapshot.
  # Never replace that binary to enable a simulation account.
  local snapshot_bin="${RELAY_SNAPSHOT_CTL_BIN:-}" snapshot_hash="${RELAY_SNAPSHOT_CTL_SHA256:-}"
  if [[ -n "$catalog$profile$account$snapshot_bin$snapshot_hash" || "$close_enabled" == true ]]; then
    if [[ -z "${runner:-}" || ! "$catalog" =~ ^/[A-Za-z0-9_./-]+$ || ! -f "$catalog" ||
          ! "$profile" =~ ^[a-zA-Z0-9][a-zA-Z0-9_.-]*$ || ! "$account" =~ ^[0-9]+$ ||
          ! "$snapshot_bin" =~ ^/[A-Za-z0-9_./-]+$ || ! "$snapshot_hash" =~ ^[0-9a-f]{64}$ ]]; then
      echo "relay cron: snapshots require pinned jobs and relayctl, absolute catalog, profile and account" >&2
      exit 2
    fi
    RELAYCTL_BIN="$snapshot_bin" RELAYCTL_SHA256="$snapshot_hash" \
      /usr/bin/python3 -I -S "$ROOT_DIR/src/relay/jobs/relayctl_release.py" --check
  fi
  # Limit release variables to jobs that call relayctl.
  release="env RELAYCTL_BIN=$RELAYCTL_BIN RELAYCTL_SHA256=$RELAYCTL_SHA256"
  staging="$(mktemp -d)"
  trap 'rm -rf "$staging"' EXIT
  read_plan "$staging/current"
  check_current_jobs "$staging/current" "$staging/managed"
  cat > "$staging/block" <<EOF
$MARKER_BEGIN
CRON_TZ=Asia/Shanghai
TZ=Asia/Shanghai
RELAY_HOME=$ROOT_DIR
RELAY_CONFIG_PATH=$ROOT_DIR/config/relay.prod.yaml
PYTHONPATH=$ROOT_DIR/src:$ROOT_DIR/sdk/python
RELAY_BASE_URL=http://127.0.0.1:9092
RELAY_PERFORMANCE_ACCOUNT_IDS=$PERFORMANCE_ACCOUNT_IDS
RELAY_SETTLEMENT_HTTP_TIMEOUT_SECONDS=60
RELAY_REFRESH_TIMEOUT_SECONDS=180
RELAY_TRANSIENT_QUERY_RETRY_SECONDS=5

# Relay A-share pre-open initialization, 09:01 Asia/Shanghai.
1 9 * * 1-5 cd \$RELAY_HOME && flock -n /tmp/relay-pre-open-init.lock $pre --refresh-timeout-seconds \$RELAY_REFRESH_TIMEOUT_SECONDS --settlement-timeout-seconds \$RELAY_SETTLEMENT_HTTP_TIMEOUT_SECONDS --persist --trigger cron --output $CRON_LOG_DIR/reports/pre_open_init.json >> $CRON_LOG_DIR/pre_open_init.log 2>&1

# Broker close capture starts at 15:01. Settlement and performance follow their successful upstream jobs.
1 15 * * 1-5 cd \$RELAY_HOME && $release flock -n /tmp/relay-post-close-pipeline.lock $post >> $CRON_LOG_DIR/post_close_pipeline.log 2>&1

# Meridian starts its canonical parent at 16:30, then calibrates and verifies through 17:05.
# Relay first checks at 17:10, retries every 10 minutes through 19:10, and stops after one successful rebuild.
10,20,30,40,50 17 * * 1-5 cd \$RELAY_HOME && $release flock -n /tmp/relay-performance-canonical.lock $canonical >> $CRON_LOG_DIR/performance_canonical.log 2>&1
*/10 18 * * 1-5 cd \$RELAY_HOME && $release flock -n /tmp/relay-performance-canonical.lock $canonical >> $CRON_LOG_DIR/performance_canonical.log 2>&1
0,10 19 * * 1-5 cd \$RELAY_HOME && $release flock -n /tmp/relay-performance-canonical.lock $canonical >> $CRON_LOG_DIR/performance_canonical.log 2>&1
EOF
  if [[ -n "$account" ]]; then
    local snapshot="env RELAYCTL_BIN=$snapshot_bin RELAYCTL_SHA256=$snapshot_hash flock -n /tmp/relay-snapshot-$account.lock $runner snapshot"
    cat >> "$staging/block" <<EOF

# Account-scoped snapshots run independently of production performance.
1 9 * * 1-5 cd \$RELAY_HOME && $snapshot open $catalog $profile $account >> $CRON_LOG_DIR/snapshot-$account-open.log 2>&1
1 15 * * 1-5 cd \$RELAY_HOME && $snapshot broker_close $catalog $profile $account >> $CRON_LOG_DIR/snapshot-$account-broker_close.log 2>&1
EOF
    if [[ "$close_enabled" == true ]]; then
      cat >> "$staging/block" <<EOF
15 17 * * 1-5 cd \$RELAY_HOME && $snapshot close $catalog $profile $account >> $CRON_LOG_DIR/snapshot-$account-close.log 2>&1
EOF
    fi
  fi
  printf '%s\n' "$MARKER_END" >> "$staging/block"
  # Keep the block in place: moving cron environment assignments can alter
  # unrelated jobs below the original block.
  awk -v begin="$MARKER_BEGIN" -v end="$MARKER_END" -v block="$staging/block" '
    function emit(line) {
      while ((getline line < block) > 0) print line
      close(block)
    }
    $0 == begin {
      if (seen || inside) { invalid=1; exit }
      seen=1; inside=1; emit(); next
    }
    $0 == end {
      if (!inside) { invalid=1; exit }
      inside=0; next
    }
    !inside { print }
    END {
      if (inside || invalid) exit 1
      if (!seen) emit()
    }
  ' "$staging/current" > "$staging/merged"
  if [[ "$action" != install ]]; then
    without_release_pin "$staging/current" > "$staging/before"
    without_release_pin "$staging/merged" > "$staging/after"
    if ! cmp -s "$staging/before" "$staging/after"; then
      echo "relay cron: schedule differs beyond the release pins; review required" >&2
      exit 1
    fi
    echo "relay cron: existing schedule matches apart from release pins"
    if [[ "$action" == check-release ]]; then
      exit 0
    fi
  fi
  mkdir -p "$CRON_LOG_DIR/reports"
  read_plan "$staging/latest"
  if ! cmp -s "$staging/current" "$staging/latest"; then
    echo "relay cron: current plan changed; refusing replacement" >&2
    exit 1
  fi
  crontab "$staging/merged"
  read_plan "$staging/installed"
  if ! cmp -s "$staging/merged" "$staging/installed"; then
    echo "relay cron: installed plan differs; verify before any further changes" >&2
    exit 1
  fi
  echo "relay trading jobs cron installed"
)

uninstall_cron() {
  without_managed_block | crontab -
  echo "relay trading jobs cron removed"
}

status_cron() {
  current_crontab | sed -n "/^${MARKER_BEGIN}$/,/^${MARKER_END}$/p"
}

case "${1:-status}" in
  install|check-release|pin-release)
    install_cron "$1"
    ;;
  uninstall)
    uninstall_cron
    ;;
  status)
    status_cron
    ;;
  *)
    echo "usage: $0 {check-release|pin-release|install|uninstall|status}" >&2
    exit 2
    ;;
esac
