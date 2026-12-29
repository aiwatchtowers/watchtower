#!/usr/bin/env bash
# Runs a command and kills it, with every process it started, when it is still
# running after a number of seconds. The local `swift test` recipes run under
# it (Makefile, SWIFT_TEST_LIMIT): `swift test` has no limit of its own, and a
# test that waits for ever held a session for 2.5 hours (2026-12-29), with a
# second run behind it waiting for the first one's build lock.
#
# Usage: scripts/run-limited.sh <seconds> <command> [args...]
#
# Exit status: the command's own; 124 when the limit ended it; 2 for a wrong
# call. An INT or TERM to this script ends the command too. A KILL of this
# script cannot be caught: the command then keeps running.
#
# Compatible with bash 3.2 (macOS).

set -u

if [[ $# -lt 2 ]] || ! [[ $1 =~ ^[1-9][0-9]*$ ]]; then
    echo "usage: run-limited.sh <seconds> <command> [args...]" >&2
    exit 2
fi
limit="$1"
shift

flag="$(mktemp)" || exit 2
rm -f "$flag"
trap 'rm -f "$flag"' EXIT

# Job control gives the command and the watcher a process group each, so a
# kill reaches what the command started (swift test -> swift-build, xctest).
# stdin from /dev/null: a background job that reads the terminal stops on SIGTTIN.
set -m
"$@" < /dev/null &
cmd=$!

(
    sleep "$limit"
    kill -0 "$cmd" 2>/dev/null || exit 0
    : > "$flag"
    echo "run-limited: still running after ${limit}s, killing it: $*" >&2
    kill -TERM -- "-$cmd" 2>/dev/null
    sleep 5
    kill -KILL -- "-$cmd" 2>/dev/null
) &
watcher=$!

end_both() {
    kill -TERM -- "-$cmd" 2>/dev/null
    kill -TERM -- "-$watcher" 2>/dev/null
}
trap 'end_both; exit 130' INT
trap 'end_both; exit 143' TERM

rc=0
wait "$cmd" || rc=$?

if [[ -e $flag ]]; then
    # The watcher still has the KILL to send to what ignored the TERM.
    wait "$watcher" 2>/dev/null
    echo "run-limited: the last test the output above shows as started is the one that hung; SWIFT_TEST_LIMIT=<seconds> changes the limit" >&2
    exit 124
fi
kill -TERM -- "-$watcher" 2>/dev/null
# Reaped here, quietly: bash would otherwise report the ended job on exit.
wait "$watcher" 2>/dev/null
exit "$rc"
