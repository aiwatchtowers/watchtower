#!/usr/bin/env bash
# Runs the already-built WatchtowerDesktop test bundle as SHARDS concurrent
# xctest processes over disjoint round-robin slices of its XCTest classes,
# next to one `swift test` process for the Swift Testing tests. No class
# runs alone any more: the classes that did (#1727) no longer measure the CPU
# against a fixed time — they compare interleaved runs on the same machine,
# or pin the work itself.
#
# Why: the suite is ~7 000 short tests (~43 ms each, measured 2026-10-13) run
# serially in one xctest process, ~5 min on a CI runner. `swift test --parallel`
# is no answer: it spawns one process per test case and took 19 min. A few
# class-level shards keep one process per slice, so a class's tests still run
# together and in order. The shards call xctest directly, not `swift test`:
# every SwiftPM process opens .build/build.db at start, even with
# --skip-build, and concurrent ones fail on its lock ("no tests found").
#
# Every process runs under a watchdog (LANE_TIMEOUT seconds, default 600): a
# lane still running then has its log printed, the summary names the test the
# log shows unfinished (if any), and its process group is killed, instead of
# the CI step timing out with no log.
#
# Usage: scripts/swift-test-sharded.sh [SHARDS]   (default 3; build first with
# `swift build --build-tests`). Each process's log is printed in full
# afterwards, then a summary of what failed (failing tests, or the last test
# a crashed lane started, and xctest crash reports); the exit status is
# non-zero when any of them fails.
#
# Compatible with bash 3.2 (macOS).

set -euo pipefail

SHARDS="${1:-3}"
if ! [[ $SHARDS =~ ^[1-9][0-9]*$ ]]; then
    echo "swift-test-sharded: SHARDS must be a positive integer, got '$SHARDS'" >&2
    exit 2
fi
LANE_TIMEOUT="${LANE_TIMEOUT:-600}"
# Checked like SHARDS: a value such as "10m" would break the watchdog's
# arithmetic, which set -e does not catch inside a function in bash 3.2.
if ! [[ $LANE_TIMEOUT =~ ^[1-9][0-9]*$ ]]; then
    echo "swift-test-sharded: LANE_TIMEOUT must be a positive number of seconds, got '$LANE_TIMEOUT'" >&2
    exit 2
fi

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
. "$ROOT/scripts/local-limits.sh"
cd "$ROOT/WatchtowerDesktop"

WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT

BIN="$(swift build --show-bin-path)"

# bundle_for <test target>: the xctest bundle holding the target's classes.
# The native build system links every test target into one
# WatchtowerDesktopPackageTests.xctest under .build/<triple>/debug; the
# swiftbuild one (the default from Swift 6.4, e.g. the Mac's runners) makes
# one <Target>.xctest per test target under .build/out/Products/Debug.
bundle_for() {
    if [[ -d "$BIN/WatchtowerDesktopPackageTests.xctest" ]]; then
        echo "$BIN/WatchtowerDesktopPackageTests.xctest"
    else
        echo "$BIN/$1.xctest"
    fi
}

# xctest_lane <shard> <Target.Class,...>: one xctest process per bundle the
# classes live in, in turn; the lane's status is its first failure's. A
# crash (a signal, status > 128) ends the lane there, so the summary's "last
# started test" is the crashed bundle's.
xctest_lane() {
    local shard=$1 target classes rc=0 r
    for target in $(tr , '\n' <<< "$2" | cut -d. -f1 | sort -u); do
        classes="$(tr , '\n' <<< "$2" | grep "^$target\." | paste -sd, -)"
        r=0
        WATCHTOWER_TEST_SHARD="$shard" NSUnbufferedIO=YES \
            xcrun xctest -XCTest "$classes" "$(bundle_for "$target")" || r=$?
        if [[ $rc -eq 0 ]]; then rc=$r; fi
        if [[ $r -gt 128 ]]; then break; fi
    done
    return "$rc"
}

if ! swift test list --skip-build > "$WORK/list" 2> "$WORK/list.err"; then
    cat "$WORK/list.err" >&2
    echo "swift-test-sharded: listing the tests failed" >&2
    exit 1
fi
# Target.Class/test -> Target.Class. A Swift Testing id carries its
# function's parentheses (Target.Suite/name()); an XCTest id never does.
grep -v '(' "$WORK/list" | cut -d/ -f1 | sort -u > "$WORK/all-classes" || true
if [[ ! -s "$WORK/all-classes" ]]; then
    echo "swift-test-sharded: no XCTest classes listed" >&2
    exit 1
fi
for target in $(cut -d. -f1 "$WORK/all-classes" | sort -u); do
    if [[ ! -d "$(bundle_for "$target")" ]]; then
        echo "swift-test-sharded: no test bundle at $(bundle_for "$target") — run swift build --build-tests first" >&2
        exit 1
    fi
done

# Each background job gets its own process group, so the watchdog can kill a
# hung lane together with the processes it started (xcrun -> xctest,
# swift test -> swift-package -> swiftpm-testing).
set -m
names=()
pids=()
status=0
# 1 once a lane ended on a signal: the summary then gives ReportCrash time.
signalled=0
# A cancelled run (Ctrl-C, a CI cancel or step timeout) takes its lanes with
# it: in their own process groups they would not get the signal.
kill_lanes() {
    local pid
    for pid in ${pids[@]+"${pids[@]}"}; do
        kill -TERM -- "-$pid" 2>/dev/null || true
    done
}
trap 'kill_lanes; exit 130' INT
trap 'kill_lanes; exit 143' TERM

# Starts "$@" as the next lane, its output in $WORK/log<lane>.
start_lane() {
    local name="$1"
    shift
    # stdin from /dev/null: with job control a background lane would otherwise
    # share the terminal's and stop on SIGTTIN when it reads it.
    "$@" < /dev/null > "$WORK/log${#pids[@]}" 2>&1 &
    names+=("$name")
    pids+=($!)
}

# Waits for the lanes from index $1 on, killing any still running after
# LANE_TIMEOUT, then prints each lane's log and folds its status into $status.
supervise() {
    local first="$1" i rc deadline=$((SECONDS + LANE_TIMEOUT)) running
    while :; do
        running=0
        for ((i = first; i < ${#pids[@]}; i++)); do
            if kill -0 "${pids[$i]}" 2>/dev/null; then running=1; fi
        done
        if [[ $running -eq 0 ]]; then break; fi
        if ((SECONDS >= deadline)); then
            for ((i = first; i < ${#pids[@]}; i++)); do
                if kill -0 "${pids[$i]}" 2>/dev/null; then
                    echo "swift-test-sharded: ${names[$i]} still running after ${LANE_TIMEOUT}s — killing it" >&2
                    : > "$WORK/killed$i"
                    kill -TERM -- "-${pids[$i]}" 2>/dev/null || true
                fi
            done
            sleep 5
            for ((i = first; i < ${#pids[@]}; i++)); do
                kill -KILL -- "-${pids[$i]}" 2>/dev/null || true
            done
            break
        fi
        sleep 5
    done
    for ((i = first; i < ${#pids[@]}; i++)); do
        rc=0
        wait "${pids[$i]}" || rc=$?
        # A passing lane folds into a CI log group; a failing one stays open.
        if [[ $rc -eq 0 ]]; then
            echo "::group::${names[$i]} passed"
            cat "$WORK/log$i"
            echo "::endgroup::"
        else
            cat "$WORK/log$i"
            echo "swift-test-sharded: ${names[$i]} failed (exit $rc)" >&2
            if ((rc > 128)); then signalled=1; fi
            summarize_failure "$i" "$rc" >> "$WORK/summary"
            status=$rc
        fi
    done
}

# unfinished_tests <log>: the "started" lines of the tests (XCTest Test Case,
# Swift Testing ◇ Test) with fewer passed/failed/skipped lines than starts, in
# start order. Counted, not deleted: Swift Testing prints no suite, so two
# tests can share a name. A parameterised test finishes as "… with N test
# cases passed after …", and its "◇ Test case passing …" lines have no finish
# at all. LC_ALL=C: macOS awk exits on bytes that are not valid UTF-8.
unfinished_tests() {
    LC_ALL=C awk '
        function started(k) { open[k]++; at[k] = NR; text[k] = $0 }
        /^Test Case .* started/ {
            k = $0; sub(/^Test Case \x27/, "", k); sub(/\x27 started.*/, "", k)
            started(k)
        }
        /^Test Case .* (passed|failed|skipped) \(/ {
            k = $0; sub(/^Test Case \x27/, "", k); sub(/\x27 (passed|failed|skipped) \(.*/, "", k)
            open[k]--
        }
        /◇ Test .* started\.?$/ && !/◇ Test (run started|case passing )/ {
            k = $0; sub(/^.*◇ Test /, "", k); sub(/ started\.?$/, "", k)
            started(k)
        }
        # match() is greedy: the last "passed after", not one in the name.
        match($0, /(✔|✘) Test .* (passed|failed) after [0-9]/) {
            k = substr($0, RSTART, RLENGTH); sub(/^(✔|✘) Test /, "", k)
            sub(/ (passed|failed) after [0-9]$/, "", k); sub(/ with [0-9]+ test cases?$/, "", k)
            open[k]--
        }
        END { for (k in open) for (n = open[k]; n > 0; n--) printf "%d\t%s\n", at[k], text[k] }
    ' "$1" | LC_ALL=C sort -n | LC_ALL=C cut -f2-
}

# Appends what failed in lane $1 (exit $2) to the end-of-run summary: its
# failing test lines, how it ended (the watchdog, a signal), and the last test
# it started — or, when it never started one, its last lines. The CI log shows
# this script's stderr out of order with the lane logs, so the summary goes to
# stdout, after every log. scripts/tests/test-swift-test-sharded-summary.sh
# runs it on fixture logs.
summarize_failure() {
    local log="$WORK/log$1" rc="$2" failed last open count
    echo "${names[$1]} (exit $rc):"
    # XCTest's assertion and "failed (" lines; Swift Testing's ✘ lines.
    failed="$(grep -aE ": error: -\[|^Test Case '.*' failed \(|✘ " "$log" || true)"
    if [[ -n $failed ]]; then
        printf '%s\n' "$failed" | sed 's/^/  /'
    fi
    # XCTest's "Test Case/Suite … started", Swift Testing's "◇ Test … started"
    # (not its "◇ Test run started." banner, which names no test).
    last="$(grep -aE "^Test Case '.*' started|^Test Suite '.*' started|◇ Test .* started" "$log" |
        grep -avE '◇ Test (run started|case passing )' | tail -n 1 || true)"
    if [[ -e "$WORK/killed$1" ]]; then
        echo "  still running after ${LANE_TIMEOUT}s, killed by the watchdog"
        # A suite's "started" line is not a test: killed before its first test,
        # the lane gets its last lines below.
        last="$(grep -aE "^Test Case '.*' started|◇ Test .* started" "$log" |
            grep -avE '◇ Test (run started|case passing )' | tail -n 1 || true)"
        # Tests the log shows started and not finished. Swift Testing runs
        # tests concurrently, so more than one can be.
        open="$(unfinished_tests "$log")"
        count=0
        if [[ -n $open ]]; then count="$(printf '%s\n' "$open" | wc -l | tr -d ' ')"; fi
        if [[ $count -eq 0 && -n $last ]]; then
            echo "  no test was running (the lane ran over budget or the process did not exit); the last test to start had finished: $last"
        elif [[ $count -eq 1 ]]; then
            echo "  running when killed: $open"
        elif [[ $count -gt 1 ]]; then
            echo "  running when killed ($count tests unfinished in the log), one of them: $(printf '%s\n' "$open" | tail -n 1)"
        fi
    elif ((rc > 128)); then
        echo "  killed by signal $((rc - 128))"
    fi
    if [[ -z $last ]]; then
        echo "  no test started; the lane's last lines:"
        tail -n 10 "$log" | sed 's/^/    /' || true
    elif [[ ! -e "$WORK/killed$1" ]]; then
        echo "  last started: $last"
    fi
}

# Prints the summary and the crash reports xctest (or Swift Testing's helper)
# left since the run began.
print_summary() {
    [[ -s "$WORK/summary" ]] || return 0
    echo "swift-test-sharded: failure summary"
    cat "$WORK/summary"
    # ReportCrash writes a report a moment after the process died.
    if ((signalled)); then sleep 2; fi
    local report
    while IFS= read -r report; do
        echo "--- crash report $report (first 200 lines)"
        head -n 200 "$report" || true
    done < <(find "$HOME/Library/Logs/DiagnosticReports" \( -name 'xctest*' -o -name 'swiftpm-testing-helper*' \) \
        -newer "$WORK/list" 2>/dev/null)
}

# WATCHTOWER_TEST_SHARD: preferences are shared across processes, so the
# test helpers' fixed defaults suites (AppState.isolated) get one per process.
# NSUnbufferedIO: what swift test sets for xctest — a lane that crashes or
# hangs still leaves its last "Test Case ... started" line in its log.
for ((s = 0; s < SHARDS; s++)); do
    classes="$(awk -v n="$SHARDS" -v i="$s" 'NR % n == i' "$WORK/all-classes" | paste -sd, -)"
    start_lane "XCTest shard $((s + 1))/$SHARDS" xctest_lane "$s" "$classes"
done
if grep -q '(' "$WORK/list"; then
    start_lane "Swift Testing" \
        env WATCHTOWER_TEST_SHARD="swift-testing" swift test --skip-build --disable-xctest
fi
supervise 0

print_summary
exit "$status"
