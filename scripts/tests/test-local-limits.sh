#!/bin/bash
# A local test or lint run leaves the Mac usable (#3432): GOMAXPROCS=4 and a
# lower priority, from scripts/local-limits.sh and the Makefile. In CI both do
# nothing.
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
FAILURES=0
check() { # <what> <got> <want>
    [ "$2" = "$3" ] || { echo "FAIL: $1: got '$2', want '$3'"; FAILURES=$((FAILURES + 1)); }
}

# Priorities are compared with this process's own: the test may itself run niced.
own=$(ps -o ni= -p $$ | tr -d ' ')
low=$((own > 10 ? own : 10))

# The script's effect on the process that sources it.
# shellcheck disable=SC2016 # expanded by the inner shell
src='set -eu; . "$1/scripts/local-limits.sh"; echo "${GOMAXPROCS:-unset} $(ps -o ni= -p $$ | tr -d " ")"'
check "local" "$(env -u CI -u GOMAXPROCS bash -c "$src" _ "$ROOT")" "4 $low"
check "caller's GOMAXPROCS" "$(env -u CI GOMAXPROCS=2 bash -c "$src" _ "$ROOT")" "2 $low"
check "CI" "$(env -u GOMAXPROCS CI=true bash -c "$src" _ "$ROOT")" "unset $own"
# A caller already below 10: renice cannot raise it, and that is no error.
niced=$(nice -n 15 bash -c 'ps -o ni= -p $$ | tr -d " "')
check "already lower" "$(env -u CI -u GOMAXPROCS nice -n 15 bash -c "$src" _ "$ROOT")" "4 $niced"

for s in coverage-gate.sh swift-test-sharded.sh ci-chat-tests.sh lint-go.sh; do
    grep -q '^\. .*local-limits\.sh' "$ROOT/scripts/$s" || check "scripts/$s" "no local-limits.sh" "sourced"
done

# make 3.81 (macOS) has no --eval: feed the probe rule through a second makefile on stdin.
mk() {
    printf 'p:;@echo "$${GOMAXPROCS:-unset} [$(LOW_PRIO)]"\n' |
        env -u MAKEFLAGS -u MFLAGS "$@" make --no-print-directory -C "$ROOT" -f Makefile -f - p | tail -1
}
check "make, local" "$(mk -u CI -u GOMAXPROCS)" "4 [nice -n 10]"
check "make, caller's GOMAXPROCS" "$(mk -u CI GOMAXPROCS=2)" "2 [nice -n 10]"
check "make, CI" "$(mk -u GOMAXPROCS CI=true)" "unset []"

# Every recipe line that runs a suite takes the low priority.
tests=$(grep -E $'^\t.*(go test|swift test|xcodebuild (build|test)) ' "$ROOT/Makefile")
[ "$(wc -l <<< "$tests")" -ge 14 ] || check "test recipes found" "$(wc -l <<< "$tests")" "14 or more"
check "test recipes without LOW_PRIO" "$(grep -vF '$(LOW_PRIO)' <<< "$tests" || true)" ""

# One Desktop build without the hashing flag makes the next one recompile all.
bare=$(grep -E 'cd WatchtowerDesktop && .*swift (build|test|run)' "$ROOT/Makefile" | grep -vF '$(DESKTOP_SWIFT_FLAGS)' || true)
check "Desktop recipes without DESKTOP_SWIFT_FLAGS" "$bare" ""

if [ "$FAILURES" -ne 0 ]; then
    echo "$FAILURES failure(s)"
    exit 1
fi
echo "OK"
