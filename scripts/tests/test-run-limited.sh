#!/bin/bash
# A local `swift test` recipe cannot run for ever: scripts/run-limited.sh ends
# the command with what it started once the limit passes, and every Makefile
# recipe that runs `swift test` goes through it.
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
RUN="$ROOT/scripts/run-limited.sh"
WORK="$(mktemp -d)"
# A fixture that outlives a broken run-limited.sh is killed here.
cleanup() {
    local f
    for f in "$WORK"/pid.*; do
        [ -s "$f" ] && kill -KILL "$(cat "$f")" 2>/dev/null || true
    done
    rm -rf "$WORK"
}
trap cleanup EXIT
FAILURES=0
check() { # <what> <got> <want>
    [ "$2" = "$3" ] || { echo "FAIL: $1: got '$2', want '$3'"; FAILURES=$((FAILURES + 1)); }
}
status() { local rc=0; "$@" > "$WORK/out" 2>&1 || rc=$?; echo "$rc"; }
alive() { # <pid file>
    [ -s "$1" ] || { echo "no pid file"; return; }
    case "$(ps -o stat= -p "$(cat "$1")" 2>/dev/null)" in
    "" | Z*) echo gone ;;
    *) echo alive ;;
    esac
}
# Waits for a file the fixture writes as its first step.
await_file() { local n=0; until [ -s "$1" ]; do n=$((n + 1)); [ "$n" -lt 400 ] || return 1; sleep 0.05; done; }

# Fixtures. Each writes the pid of the process that must not survive.
cat > "$WORK/hang.sh" << 'FIX'
sleep 300 &
echo $! > "$1"
wait
FIX
# As SwiftPM starts xctest: a child in a process group of its own.
cat > "$WORK/own-group.sh" << 'FIX'
perl -e 'setpgrp(0, 0); open(F, ">", $ARGV[0]); print F $$; close(F); sleep 300' "$1" &
wait
FIX
cat > "$WORK/deaf.sh" << 'FIX'
trap '' TERM
sleep 300 &
echo $! > "$1"
wait
FIX

check "a passing command" "$(status bash "$RUN" 30 true)" "0"
check "a passing command adds no output" "$(cat "$WORK/out")" ""
check "the command's own status" "$(status bash "$RUN" 30 sh -c 'exit 3')" "3"
# Killed by a signal of its own, not by the limit: no job report from bash.
# shellcheck disable=SC2016 # expanded by the inner shell
check "a command a signal killed" "$(status bash "$RUN" 30 sh -c 'kill -TERM $$')" "143"
check "a command a signal killed adds no output" "$(cat "$WORK/out")" ""
check "no command" "$(status bash "$RUN" 30)" "2"
check "a limit that is no number" "$(status bash "$RUN" 10m true)" "2"

# The limit: status 124, and what the command started is gone.
check "a hung command" "$(status bash "$RUN" 1 sh "$WORK/hang.sh" "$WORK/pid.hang")" "124"
check "a hung command's child" "$(alive "$WORK/pid.hang")" "gone"
check "the message, and nothing from bash's job control" "$(sed -n 1p "$WORK/out")" "run-limited: still running after 1s, ended: sh $WORK/hang.sh $WORK/pid.hang"
check "the message is two lines" "$(wc -l < "$WORK/out" | tr -d ' ')" "2"

check "a child in its own group" "$(status bash "$RUN" 1 sh "$WORK/own-group.sh" "$WORK/pid.group")" "124"
check "a child in its own group, after" "$(alive "$WORK/pid.group")" "gone"

check "a command deaf to TERM" "$(status env RUN_LIMITED_GRACE=1 bash "$RUN" 1 sh "$WORK/deaf.sh" "$WORK/pid.deaf")" "124"
check "a command deaf to TERM, after" "$(alive "$WORK/pid.deaf")" "gone"

# The reader of the output has gone (make … | head): the command is ended all the same.
{
    rc=0
    bash "$RUN" 1 sh "$WORK/hang.sh" "$WORK/pid.pipe" || rc=$?
    echo "$rc" > "$WORK/rc.pipe"
} 2>&1 | true || true
check "a closed output pipe" "$(cat "$WORK/rc.pipe")" "124"
check "a closed output pipe, the child" "$(alive "$WORK/pid.pipe")" "gone"

# A TERM to the script takes the command with it, one deaf to TERM too.
RUN_LIMITED_GRACE=1 bash "$RUN" 300 sh "$WORK/deaf.sh" "$WORK/pid.cancel" > /dev/null 2>&1 &
runner=$!
await_file "$WORK/pid.cancel" || check "the command started" "no" "yes"
kill -TERM "$runner"
rc=0
wait "$runner" || rc=$?
check "a cancelled run's status" "$rc" "143"
check "a cancelled run's child" "$(alive "$WORK/pid.cancel")" "gone"

# A closed terminal (HUP) and Ctrl-C (INT) end the command too.
for sig in HUP:129 INT:130; do
    # A shell without job control starts a background job with INT ignored,
    # and bash cannot trap a signal it was started with ignored.
    perl -e '$SIG{INT} = "DEFAULT"; exec @ARGV' bash "$RUN" 300 sh "$WORK/hang.sh" "$WORK/pid.${sig%:*}" > /dev/null 2>&1 &
    runner=$!
    await_file "$WORK/pid.${sig%:*}" || check "the command started" "no" "yes"
    kill "-${sig%:*}" "$runner"
    rc=0
    wait "$runner" || rc=$?
    check "status after ${sig%:*}" "$rc" "${sig#*:}"
    check "the child after ${sig%:*}" "$(alive "$WORK/pid.${sig%:*}")" "gone"
done

# A TERM to make (a cancelled recipe) reaches the script: the recipe execs it.
printf 't:\n\tcd . && exec bash "%s" 300 sh "%s" "%s"\n' "$RUN" "$WORK/hang.sh" "$WORK/pid.make" > "$WORK/Makefile"
env -u MAKEFLAGS -u MFLAGS make -f "$WORK/Makefile" -C "$WORK" t > /dev/null 2>&1 &
runner=$!
await_file "$WORK/pid.make" || check "the recipe started" "no" "yes"
kill -TERM "$runner"
{ wait "$runner" || true; } 2>/dev/null
n=0
while [ "$(alive "$WORK/pid.make")" = alive ] && [ "$n" -lt 200 ]; do
    n=$((n + 1))
    sleep 0.05
done
check "a cancelled make's child" "$(alive "$WORK/pid.make")" "gone"

# Every recipe line that runs `swift test` is limited, locally; CI has step timeouts.
lines=$(grep -E $'^\t.*swift test ' "$ROOT/Makefile")
[ "$(wc -l <<< "$lines")" -ge 7 ] || check "swift test recipes found" "$(wc -l <<< "$lines")" "7 or more"
# exec: make's TERM goes to the recipe's shell, which must be the script.
# Nothing between the script and the command: a VAR=value there would be run as the command.
# shellcheck disable=SC2016 # make variables, matched as text
check 'swift test recipes without "exec $(SWIFT_TEST_WATCH) $(LOW_PRIO) "' "$(grep -vF 'exec $(SWIFT_TEST_WATCH) $(LOW_PRIO) ' <<< "$lines" || true)" ""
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
