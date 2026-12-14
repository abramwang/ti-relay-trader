#!/usr/bin/env bash
set -euo pipefail
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
PG_BIN="${RELAY_TEST_PG_BIN:-/usr/lib/postgresql/17/bin}"
WORK="$(mktemp -d /tmp/relay-broker-period-pg.XXXXXX)"
RUN=()
if [[ "$(id -u)" == 0 ]]; then chown nobody "$WORK"; RUN=(runuser -u nobody --); fi
cleanup() {
  "${RUN[@]}" "$PG_BIN/pg_ctl" -D "$WORK/data" -m immediate -w stop >/dev/null 2>&1 || true
  rm -rf -- "$WORK"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
"${RUN[@]}" mkdir "$WORK/socket"
"${RUN[@]}" "$PG_BIN/initdb" -D "$WORK/data" -A trust --no-locale -U relay_period_test >"$WORK/init.log"
"${RUN[@]}" "$PG_BIN/pg_ctl" -D "$WORK/data" -l "$WORK/server.log" -o "-k $WORK/socket -h '' -p 15437" -w start
cd "$ROOT"
RELAY_BROKER_PERIOD_TEST_DATABASE_URL="host=$WORK/socket port=15437 user=relay_period_test dbname=postgres sslmode=disable" \
  go test -race ./cmd/relayctl -run TestBrokerPeriod -count=1 -v
