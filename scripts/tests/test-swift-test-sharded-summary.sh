#!/bin/bash
# Tests for scripts/swift-test-sharded.sh's end-of-run failure summary
# (summarize_failure + print_summary), extracted verbatim from the script and
# run on fixture lane logs — no build, no xctest.
#
# Covers:
#   - an XCTest assertion                      → the assertion and failed lines,
#     the last started test
#   - SIGSEGV (exit 139) after an assertion    → the assertion AND the signal AND
#     the last started test
#   - a lane the watchdog killed               → "still running after …s, killed
#     by the watchdog", not a bare signal; the test it names is one the log
#     shows unfinished, a finished last test is not blamed (XCTest and Swift
#     Testing, a failed last test, concurrent Swift Testing tests)
#   - a startup exit with no test started      → the lane's last 10 lines
#   - a Swift Testing ✘ failure                → the ✘ lines
#   - a Swift Testing crash                    → the last "◇ Test … started"
#   - Swift Testing dies after its run banner  → "no test started" and the
#     log tail, not the banner as a test
#   - CoreData's "error:" log noise            → not reported as a failure
#   - print_summary: nothing failed → no output; a crash report of xctest or
#     swiftpm-testing-helper written during the run is printed, an older one
#     and another process's are not
# shellcheck disable=SC2034  # LANE_TIMEOUT, signalled, names: read by the eval'd functions
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
SCRIPT="$SCRIPT_DIR/../swift-test-sharded.sh"

FAILURES=0

note_fail() {
    echo "FAIL: $1"
    FAILURES=$((FAILURES + 1))
}

# check <label> <haystack> <needle>
check() {
    case "$2" in
        *"$3"*) echo "ok: $1" ;;
        *)
            note_fail "$1 — missing: $3"
            printf '%s\n' "$2" | sed 's/^/    | /'
            ;;
    esac
}

# check_absent <label> <haystack> <needle>
check_absent() {
    case "$2" in
        *"$3"*)
            note_fail "$1 — unexpected: $3"
            printf '%s\n' "$2" | sed 's/^/    | /'
            ;;
        *) echo "ok: $1" ;;
    esac
}

FUNCS="$(sed -n '/^unfinished_tests() {/,/^}/p;/^summarize_failure() {/,/^}/p;/^print_summary() {/,/^}/p' "$SCRIPT")"
case "$FUNCS" in
    *"summarize_failure() {"*"print_summary() {"*) ;;
    *)
        echo "FAIL: could not extract the summary functions from $SCRIPT"
        exit 1
        ;;
esac
eval "$FUNCS"

WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT
HOME="$WORK/home"
mkdir -p "$HOME/Library/Logs/DiagnosticReports"
# The script's globals the extracted functions read.
LANE_TIMEOUT=600
signalled=0
names=()

# lane <index> <name> <log text>
lane() {
    names[$1]="$2"
    printf '%s\n' "$3" > "$WORK/log$1"
}

# --- an XCTest assertion
lane 0 "XCTest shard 1/3" "Test Suite 'B' started at now.
CoreData: error: Failed to create NSXPCConnection
Test Case '-[A.B testX]' started.
/x/B.swift:9: error: -[A.B testX] : XCTAssertTrue failed
Test Case '-[A.B testX]' failed (0.1 seconds)."
out="$(summarize_failure 0 1)"
check "assertion: header" "$out" "XCTest shard 1/3 (exit 1):"
check "assertion: error line" "$out" "  /x/B.swift:9: error: -[A.B testX] : XCTAssertTrue failed"
check "assertion: failed line" "$out" "  Test Case '-[A.B testX]' failed (0.1 seconds)."
check "assertion: last started" "$out" "  last started: Test Case '-[A.B testX]' started."
check_absent "assertion: no signal" "$out" "signal"
check_absent "assertion: CoreData noise" "$out" "CoreData"

# --- SIGSEGV after an assertion
lane 1 "XCTest shard 2/3" "Test Case '-[A.B testX]' started.
/x/B.swift:9: error: -[A.B testX] : XCTAssertEqual failed
Test Case '-[A.B testX]' failed (0.1 seconds).
Test Case '-[A.C testY]' started."
out="$(summarize_failure 1 139)"
check "segv: assertion" "$out" "error: -[A.B testX] : XCTAssertEqual failed"
check "segv: signal" "$out" "  killed by signal 11"
check "segv: last started" "$out" "  last started: Test Case '-[A.C testY]' started."

# --- the watchdog killed a lane while a test ran
lane 2 "XCTest shard 3/3" "Test Suite 'D' started at now.
Test Case '-[A.D testOk]' started.
Test Case '-[A.D testOk]' passed (0.1 seconds).
Test Case '-[A.D testHangs]' started."
: > "$WORK/killed2"
out="$(summarize_failure 2 143)"
check "watchdog: says so" "$out" "  still running after 600s, killed by the watchdog"
check_absent "watchdog: no old wording" "$out" "hung past"
check_absent "watchdog: no bare signal" "$out" "killed by signal"
check "watchdog: running test" "$out" "  running when killed: Test Case '-[A.D testHangs]' started."
check_absent "watchdog: not no-test" "$out" "no test was running"

# --- killed after the last test passed
lane 7 "XCTest shard 1/3" "Test Case '-[A.D testLast]' started.
Test Case '-[A.D testLast]' passed (0.1 seconds).
Test Suite 'D' passed at now."
: > "$WORK/killed7"
out="$(summarize_failure 7 143)"
check "over budget: says so" "$out" "  still running after 600s, killed by the watchdog"
check "over budget: no test running" "$out" "  no test was running (the lane ran over budget or the process did not exit); the last test to start had finished: Test Case '-[A.D testLast]' started."
check_absent "over budget: no blame" "$out" "running when killed"
check_absent "over budget: no last started" "$out" "last started"

# --- the last test failed, then the watchdog killed the lane
lane 8 "XCTest shard 1/3" "Test Case '-[A.D testBad]' started.
/x/D.swift:3: error: -[A.D testBad] : XCTAssertTrue failed
Test Case '-[A.D testBad]' failed (0.1 seconds)."
: > "$WORK/killed8"
out="$(summarize_failure 8 143)"
check "failed then killed: failure shown" "$out" "  Test Case '-[A.D testBad]' failed (0.1 seconds)."
check "failed then killed: no test running" "$out" "  no test was running"
check_absent "failed then killed: no blame" "$out" "running when killed"

# --- a Swift Testing lane killed: one test finished, one still running
lane 9 "Swift Testing" "◇ Test run started.
◇ Test first() started.
◇ Test second() started.
✔ Test first() passed after 0.001 seconds.
◇ Test third() started.
✔ Test third() passed after 0.001 seconds."
: > "$WORK/killed9"
out="$(summarize_failure 9 143)"
check "swift testing killed: says so" "$out" "  still running after 600s, killed by the watchdog"
check "swift testing killed: unfinished test" "$out" "  running when killed: ◇ Test second() started."
check_absent "swift testing killed: finished one not blamed" "$out" "third()"

# --- a Swift Testing lane killed with two unfinished tests: no claim of one
lane 10 "Swift Testing" "◇ Test run started.
◇ Test a() started.
◇ Test b() started."
: > "$WORK/killed10"
out="$(summarize_failure 10 143)"
check "swift testing two open: counts" "$out" "  running when killed (2 tests unfinished in the log), one of them: ◇ Test b() started."

# --- a Swift Testing lane killed after everything finished
lane 11 "Swift Testing" "◇ Test run started.
◇ Test a() started.
✘ Test a() failed after 0.001 seconds with 1 issue."
: > "$WORK/killed11"
out="$(summarize_failure 11 143)"
check "swift testing over budget: no test running" "$out" "  no test was running"

# --- a skipped test is finished too; raw bytes in a log do not break the summary
lane 12 "XCTest shard 3/3" "Test Case '-[A.S testSkipped]' started.
Test Case '-[A.S testSkipped]' skipped (0.001 seconds).
$(printf 'noise \377\376\200 bytes')
Test Case '-[A.S testRuns]' started."
: > "$WORK/killed12"
out="$(LC_ALL=en_US.UTF-8 summarize_failure 12 143)" || note_fail "raw bytes: summarize_failure failed"
check "skipped + raw bytes: only the running test" "$out" "  running when killed: Test Case '-[A.S testRuns]' started."

# --- Swift Testing's real formats: parameterised tests, names with status
# words, two tests of one name
lane 13 "Swift Testing" "◇ Test run started.
◇ Test \"params\" started.
◇ Test case passing 1 argument provider → \"codex\" to \"params\" started.
✔ Test \"params\" with 2 test cases passed after 0.020 seconds.
◇ Test \"works when started from editor, passed after 2 tries\" started.
✔ Test \"works when started from editor, passed after 2 tries\" passed after 0.001 seconds."
: > "$WORK/killed13"
out="$(summarize_failure 13 143)"
check "swift testing formats: no test running" "$out" "  no test was running"
check_absent "swift testing formats: no blame" "$out" "running when killed"

lane 14 "Swift Testing" "◇ Test run started.
◇ Test \"same name\" started.
◇ Test \"same name\" started.
✔ Test \"same name\" passed after 0.001 seconds."
: > "$WORK/killed14"
out="$(summarize_failure 14 143)"
check "swift testing same name: the other still runs" "$out" "  running when killed: ◇ Test \"same name\" started."

# --- the last test to start is the test, not one of its argument cases
lane 16 "Swift Testing" "◇ Test \"params\" started.
◇ Test case passing 1 argument provider → \"codex\" to \"params\" started.
✔ Test \"params\" with 1 test case passed after 0.020 seconds."
: > "$WORK/killed16"
out="$(summarize_failure 16 143)"
check "argument case: names the test" "$out" "had finished: ◇ Test \"params\" started."

# --- killed after a suite started, before any test: not a finished test
lane 15 "XCTest shard 1/3" "Test Suite 'Foo' started at 2026-12-19 10:00:00.000.
loading"
: > "$WORK/killed15"
out="$(summarize_failure 15 143)"
check "killed before a test: says so" "$out" "  no test started; the lane's last lines:"
check_absent "killed before a test: no finished test" "$out" "had finished"

# --- a startup exit with no test started
log="dyld: Library not loaded"
for n in 1 2 3 4 5 6 7 8 9 10 11 12; do log="$log
line $n"; done
lane 3 "XCTest shard 1/3" "$log"
out="$(summarize_failure 3 1)"
check "startup: says no test started" "$out" "  no test started; the lane's last lines:"
check "startup: last line" "$out" "    line 12"
check "startup: tenth from the end" "$out" "    line 3"
check_absent "startup: older lines left out" "$out" "Library not loaded"

# --- a Swift Testing failure
lane 4 "Swift Testing" "◇ Test run started.
◇ Suite \"Parser\" started.
◇ Test parsesEmpty() started.
✘ Test parsesEmpty() recorded an issue at P.swift:4:5: Expectation failed: (x → 1) == 2
✘ Test parsesEmpty() failed after 0.001 seconds with 1 issue.
✘ Test run with 3 tests failed after 0.1 seconds with 1 issue."
out="$(summarize_failure 4 1)"
check "swift testing: issue" "$out" "  ✘ Test parsesEmpty() recorded an issue at P.swift:4:5"
check "swift testing: last started" "$out" "  last started: ◇ Test parsesEmpty() started."

# --- a Swift Testing crash
lane 5 "Swift Testing" "◇ Test run started.
◇ Test first() started.
✔ Test first() passed after 0.001 seconds.
◇ Test crashes() started."
out="$(summarize_failure 5 134)"
check "swift testing crash: signal" "$out" "  killed by signal 6"
check "swift testing crash: last started" "$out" "  last started: ◇ Test crashes() started."

# --- Swift Testing dies after printing only its run banner
lane 6 "Swift Testing" "[0/1] Planning build
◇ Test run started.
↳ Testing Library Version: 1743"
out="$(summarize_failure 6 134)"
check "banner only: no test started" "$out" "  no test started; the lane's last lines:"
check "banner only: log tail" "$out" "    ↳ Testing Library Version: 1743"
check_absent "banner only: banner is no test" "$out" "last started:"

# --- print_summary
: > "$WORK/summary"
out="$(print_summary)"
if [[ -z $out ]]; then echo "ok: nothing failed, no summary"; else note_fail "nothing failed but a summary printed: $out"; fi

reports="$HOME/Library/Logs/DiagnosticReports"
printf 'old report\n' > "$reports/xctest-old.ips"
touch -t 202001010000 "$reports/xctest-old.ips"
touch -t 202001020000 "$WORK/list"
printf 'xctest crash body\n' > "$reports/xctest-2026-10-22.ips"
printf 'helper crash body\n' > "$reports/swiftpm-testing-helper-2026-10-22.ips"
printf 'other body\n' > "$reports/Safari-2026-10-22.ips"
summarize_failure 1 139 > "$WORK/summary"
out="$(print_summary)"
check "print: heading" "$out" "swift-test-sharded: failure summary"
check "print: lane summary" "$out" "  killed by signal 11"
check "print: xctest report" "$out" "xctest crash body"
check "print: helper report" "$out" "helper crash body"
check_absent "print: older report" "$out" "old report"
check_absent "print: another process" "$out" "other body"

if ((FAILURES > 0)); then
    echo "$FAILURES check(s) failed"
    exit 1
fi
echo "all summary checks passed"
