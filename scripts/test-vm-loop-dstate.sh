#!/bin/bash
set -eu
. "$(dirname "$0")/vm-loop-e2e.sh"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
sleep() { :; }
dstate_snapshot() {
    local n
    n=$(cat "$tmp/count")
    echo $((n + 1)) > "$tmp/count"
    case "$scenario:$n" in
        transient:0) printf '%s\n' '42:awk' ;;
        persistent:*) printf '%s\n' '42:ublk-loop' ;;
        reused:0) printf '%s\n' '42:ublk-loop' ;;
        reused:*) printf '%s\n' '42:other' ;;
    esac
}
for scenario in transient persistent reused; do
    echo 0 > "$tmp/count"
    got=$(stuck_dstate)
    expected=''
    [ "$scenario" != persistent ] || expected='42:ublk-loop'
    [ "$got" = "$expected" ] || { echo "$scenario: got $got, expected $expected" >&2; exit 1; }
done
