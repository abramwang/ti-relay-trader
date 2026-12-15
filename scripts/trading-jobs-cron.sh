#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
MARKER_BEGIN="# RELAY_TRADER_CRON_BEGIN"
MARKER_END="# RELAY_TRADER_CRON_END"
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
  sed -E 's#env RELAYCTL_BIN=/[A-Za-z0-9_./-]+ RELAYCTL_SHA256=[0-9a-f]{64} (flock -n /tmp/relay-(post-close-pipeline|performance-canonical)\.lock )#\1#' "$1"
}

install_cron() (
  local action="$1" staging release
  if [[ ! "${RELAYCTL_BIN:-}" =~ ^/[A-Za-z0-9_./-]+$ ]]; then
    echo "relay cron: set RELAYCTL_BIN to an absolute cron-safe release path" >&2
    exit 2
  fi
  python3 "$ROOT_DIR/src/relay/jobs/relayctl_release.py" --check
  # Limit these variables to the two publisher jobs, including every canonical poll.
  release="env RELAYCTL_BIN=$RELAYCTL_BIN RELAYCTL_SHA256=$RELAYCTL_SHA256"
  staging="$(mktemp -d)"
  trap 'rm -rf "$staging"' EXIT
  read_plan "$staging/current"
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
1 9 * * 1-5 cd \$RELAY_HOME && flock -n /tmp/relay-pre-open-init.lock python3 -m relay.jobs.pre_open_init --refresh-timeout-seconds \$RELAY_REFRESH_TIMEOUT_SECONDS --settlement-timeout-seconds \$RELAY_SETTLEMENT_HTTP_TIMEOUT_SECONDS --persist --trigger cron --output $CRON_LOG_DIR/reports/pre_open_init.json >> $CRON_LOG_DIR/pre_open_init.log 2>&1

# Broker close capture starts at 15:01. Settlement and performance follow their successful upstream jobs.
1 15 * * 1-5 cd \$RELAY_HOME && $release flock -n /tmp/relay-post-close-pipeline.lock \$RELAY_HOME/scripts/run-post-close-pipeline.sh >> $CRON_LOG_DIR/post_close_pipeline.log 2>&1

# Meridian starts its canonical parent at 16:30, then calibrates and verifies through 17:05.
# Relay first checks at 17:10, retries every 10 minutes through 19:10, and stops after one successful rebuild.
10,20,30,40,50 17 * * 1-5 cd \$RELAY_HOME && $release flock -n /tmp/relay-performance-canonical.lock \$RELAY_HOME/scripts/run-canonical-performance.sh >> $CRON_LOG_DIR/performance_canonical.log 2>&1
*/10 18 * * 1-5 cd \$RELAY_HOME && $release flock -n /tmp/relay-performance-canonical.lock \$RELAY_HOME/scripts/run-canonical-performance.sh >> $CRON_LOG_DIR/performance_canonical.log 2>&1
0,10 19 * * 1-5 cd \$RELAY_HOME && $release flock -n /tmp/relay-performance-canonical.lock \$RELAY_HOME/scripts/run-canonical-performance.sh >> $CRON_LOG_DIR/performance_canonical.log 2>&1
$MARKER_END
EOF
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
      echo "relay cron: schedule differs beyond the publisher pin; review required" >&2
      exit 1
    fi
    echo "relay cron: existing schedule matches apart from publisher pin"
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
