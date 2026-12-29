#!/bin/bash
# A local `swift test` recipe cannot run for ever: scripts/run-limited.sh kills
# the command with what it started once the limit passes, and every Makefile
# recipe that runs `swift test` goes through it.
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
RUN="$ROOT/scripts/run-limited.sh"
WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT
FAILURES=0
check() { # <what> <got> <want>
    [ "$2" = "$3" ] || { echo "FAIL: $1: got '$2', want '$3'"; FAILURES=$((FAILURES + 1)); }
}
status() { local rc=0; "$@" > "$WORK/out" 2>&1 || rc=$?; echo "$rc"; }
alive() { kill -0 "$1" 2>/dev/null && echo alive || echo gone; }
# Waits for a file the child writes; the child writes it at once.
await_file() { local n=0; until [ -s "$1" ]; do n=$((n + 1)); [ "$n" -lt 200 ] || return 1; sleep 0.05; done; }

check "a passing command" "$(status bash "$RUN" 30 true)" "0"
check "a passing command adds no output" "$(cat "$WORK/out")" ""
check "the command's own status" "$(status bash "$RUN" 30 sh -c 'exit 3')" "3"
check "no command" "$(status bash "$RUN" 30)" "2"
check "a limit that is no number" "$(status bash "$RUN" 10m true)" "2"

# The limit: the command and the process it started are both gone, status 124.
# shellcheck disable=SC2016 # expanded by the inner shell
hang='sleep 300 & echo $! > "$1"; wait'
check "a hung command" "$(status bash "$RUN" 1 sh -c "$hang" _ "$WORK/child")" "124"
check "the hung command's child" "$(alive "$(cat "$WORK/child")")" "gone"
grep -q 'still running after 1s' "$WORK/out" || check "the message" "$(cat "$WORK/out")" "still running after 1s"

# A TERM to the script (a cancelled make) takes the command with it.
bash "$RUN" 300 sh -c "$hang" _ "$WORK/child2" > /dev/null 2>&1 &
runner=$!
await_file "$WORK/child2" || check "the command started" "no" "yes"
kill -TERM "$runner"
rc=0
wait "$runner" || rc=$?
check "a cancelled run's status" "$rc" "143"
n=0
while [ "$(alive "$(cat "$WORK/child2")")" = alive ] && [ "$n" -lt 100 ]; do n=$((n + 1)); sleep 0.05; done
check "a cancelled run's child" "$(alive "$(cat "$WORK/child2")")" "gone"

# Every recipe line that runs `swift test` is limited, locally; CI has step timeouts.
lines=$(grep -E $'^\t.*swift test ' "$ROOT/Makefile")
[ "$(wc -l <<< "$lines")" -ge 6 ] || check "swift test recipes found" "$(wc -l <<< "$lines")" "6 or more"
check "swift test recipes without SWIFT_TEST_WATCH" "$(grep -vF '$(SWIFT_TEST_WATCH)' <<< "$lines" || true)" ""
# The script takes the command as its first word: a VAR=value in front of the command would be run as one.
check "swift test recipes with words between SWIFT_TEST_WATCH and LOW_PRIO" "$(grep -vF '$(SWIFT_TEST_WATCH) $(LOW_PRIO) ' <<< "$lines" || true)" ""
recipe() { env -u MAKEFLAGS -u MFLAGS -u SWIFT_TEST_LIMIT "$@" make -n -C "$ROOT" kit-test | grep 'swift test'; }
case "$(recipe -u CI)" in
*"scripts/run-limited.sh\" 1800 "*) ;;
*) check "kit-test, local" "$(recipe -u CI)" "…run-limited.sh\" 1800 …" ;;
esac
case "$(recipe -u CI SWIFT_TEST_LIMIT=60)" in
*"scripts/run-limited.sh\" 60 "*) ;;
*) check "kit-test, caller's limit" "$(recipe -u CI SWIFT_TEST_LIMIT=60)" "…run-limited.sh\" 60 …" ;;
esac
case "$(recipe CI=true)" in
*run-limited*) check "kit-test, CI" "$(recipe CI=true)" "no run-limited.sh" ;;
esac

if [ "$FAILURES" -ne 0 ]; then
    echo "$FAILURES failure(s)"
    exit 1
fi
echo "OK"
