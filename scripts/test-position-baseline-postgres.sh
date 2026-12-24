#!/usr/bin/env bash
set -euo pipefail
# Optional: RELAY_TEST_BASELINE_PATTERN narrows tests; the default runs both suites.
# RELAY_BASELINE_LOCAL_REDIS_SERVER enables temporary Unix-socket Redis tests.
# The explicit TestProfileWorkerIsolated selection also uses two loopback Redis ports.
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
PG_BIN="${RELAY_TEST_PG_BIN:-/usr/lib/postgresql/17/bin}"
for tool in initdb pg_ctl; do
  [[ -x "$PG_BIN/$tool" ]] || { printf 'Missing %s/%s\n' "$PG_BIN" "$tool" >&2; exit 1; }
done
# Isolated Unix socket; never read service credentials or connect to a service DB.
WORK="$(mktemp -d /tmp/relay-position-baseline-pg.XXXXXX)"
RUN=()
if [[ "$(id -u)" == 0 ]]; then
  chown nobody "$WORK"
  RUN=(runuser -u nobody --)
fi
cleanup() {
  "${RUN[@]}" "$PG_BIN/pg_ctl" -D "$WORK/data" -m immediate -w stop >/dev/null 2>&1 || true
  rm -rf -- "$WORK"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
"${RUN[@]}" mkdir "$WORK/socket"
"${RUN[@]}" "$PG_BIN/initdb" -D "$WORK/data" -A trust --no-locale -U relay_baseline_test >"$WORK/init.log"
profile=""
if [[ "${RELAY_TEST_SQL_PROFILE:-}" == 1 ]]; then
  profile="-c shared_preload_libraries=pg_stat_statements -c pg_stat_statements.track_planning=on"
fi
"${RUN[@]}" "$PG_BIN/pg_ctl" -D "$WORK/data" -l "$WORK/server.log" -o "-k $WORK/socket -h '' -p 15433 $profile" -w start
cd "$ROOT"
export RELAY_POSITION_BASELINE_ISOLATED_DATABASE_URL="host=$WORK/socket port=15433 user=relay_baseline_test dbname=postgres sslmode=disable"
if [[ "${RELAY_TEST_ORDER_SERIES:-}" == 1 ]]; then
  : "${RELAY_BASELINE_LOCAL_REDIS_SERVER:?provide a local redis-server binary for the isolated SDK load test}"
  export RELAY_TEST_LARGE_BOOK=1
  export RELAY_TEST_ORDER_REPORTS="${RELAY_TEST_ORDER_REPORTS:-1}"
  go test ./cmd/relay-docs -run '^TestHuaxinTrialIsolatedFirstQuery$/^account_orders$' -count=1 -v
else
  go test -race ./internal/ledger ./internal/accountbaseline ./internal/redisstream ./internal/worker ./cmd/relay-docs ./cmd/relayctl -run "${RELAY_TEST_BASELINE_PATTERN:-Test(PositionBaseline|CurrentAccountBaseline)}" -count=1 -v
fi
