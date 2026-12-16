#!/usr/bin/env bash
# Manage one fixed TEST receipt release. Never select the active production
# configuration, rebuild a binary, provision Redis or bind a checkpoint here.
set -euo pipefail
umask 077
fail() { printf '%s\n' "$*" >&2; exit 1; }
[[ $# == 4 ]] || fail "usage: $0 start|status|stop RELEASE_DIR PROFILE 127.0.0.1:PORT"
action=$1
dir=$(realpath -e -- "$2")
profile=$3
addr=$4
[[ "$profile" =~ ^[a-zA-Z0-9][a-zA-Z0-9._-]*$ && "$addr" =~ ^127\.0\.0\.1:[0-9]{1,5}$ ]] || fail "invalid profile or health address"
[[ -O "$dir" && -d "$dir" && $(stat -c %a "$dir") == 700 ]] || fail "expected a private release directory"
bin="$dir/relay-test-receiver"
config="$dir/routes.yaml"
pidfile="$dir/worker.pid"
args=("$bin" -require-test-receive-only -account-routes "$config" -profile "$profile" -health-addr "$addr")
exec 9>"$dir/service.lock"
flock -n 9 || fail "another operation is in progress"
pid=""
if [[ -f "$pidfile" ]]; then
    read -r pid < "$pidfile"
    [[ "$pid" =~ ^[1-9][0-9]*$ ]] || fail "invalid worker PID"
fi

matches() {
    [[ -n "$pid" && "/proc/$pid/exe" -ef "$bin" ]] &&
        cmp -s "/proc/$pid/cmdline" <(printf '%s\0' "${args[@]}")
}
ready() {
    matches && curl --noproxy '*' -fs --max-time 2 "http://$addr/readyz" |
        jq -e --arg profile "$profile" '.service=="relay-worker" and .status=="ready" and
            .environment=="test" and .account_profile==$profile and (.profile_proof | length)==64' >/dev/null
}
if [[ -n "$pid" ]] && kill -0 "$pid" 2>/dev/null && [[ -e "/proc/$pid/exe" ]]; then
    matches || fail "worker PID belongs to another program or profile"
fi

case "$action" in
    start)
        [[ -x "$bin" && -f "$config" && -O "$config" && $(stat -c %a "$config") == 600 ]] || fail "check release files"
        if ! matches; then
            [[ ! -e "$dir/worker.log" || -f "$dir/worker.log" ]] || fail "invalid log path"
            setsid "${args[@]}" 9>&- </dev/null >>"$dir/worker.log" 2>&1 &
            pid=$!
            printf '%s\n' "$pid" > "$pidfile"
        fi
        for _ in {1..80}; do
            if ready; then
                echo "TEST receipt worker ready pid=$pid profile=$profile"
                exit 0
            fi
            kill -0 "$pid" 2>/dev/null || break
            sleep 0.25
        done
        fail "not ready; inspect the private worker.log before another operation"
        ;;
    stop)
        if matches; then
            kill -TERM "$pid"
            for _ in {1..80}; do
                matches || break
                sleep 0.25
            done
            if matches; then fail "normal stop not confirmed; no forced termination"; fi
        fi
        echo "TEST receipt worker stopped"
        ;;
    status)
        ready || fail "receipt worker not ready"
        echo "TEST receipt worker ready pid=$pid profile=$profile"
        ;;
    *) fail "expected start, status or stop" ;;
esac
