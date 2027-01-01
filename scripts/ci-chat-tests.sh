#!/usr/bin/env bash
# CI's run of the chat package's tests (ci.yml, "Test (chat package)") in two
# passes: the slow classes below under `swift test --parallel`, then all the
# others in one process.
#
# Why two: `--parallel` starts one process per test case, which costs about
# 0.25 s each. The slow classes (hosted feeds that wait for real layout) are
# 11% of the tests and 85% of the time, so they gain from it; the other ~1000
# take a minute at most in one process and would take longer in a thousand. The
# Kit's 2400 tests take 25 s in all, so CI runs them serially.
#
# ChatFeedScrollCostTests is slow too but stays in the serial pass, as a
# precaution: it compares instruction counts within 10%, and missed that once in
# 40 runs of this script while it was on the list. The cause is unknown; nothing
# shows that running in parallel is it.
#
# The passes split on one regex (--filter / --skip), so a new class lands in
# the serial pass. The run fails when a test `swift test list` names ran in
# neither pass, and when a class below is gone (renamed: update the list).
# Both passes always run, so a failure in one does not hide the other's. They
# run one after the other: two SwiftPM processes fail on .build's lock.
#
# Usage: scripts/ci-chat-tests.sh. Compatible with bash 3.2 (macOS).

set -euo pipefail

SLOW='ChatFeedReadingPlaceTests|ChatReadingPlaceLoadTests|ChatFeedOnePathTests|ChatFeedReaderPlaceTests|ShortChatLayoutTests|ChatFeedNewestRowTests|ChatFeedGestureTests'
# The cores of the hosted arm64 runner. Explicit, so a larger machine keeps
# the same load. The Intel runner a rerun may get uses 3 too, on purpose.
WORKERS=3

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
. "$ROOT/scripts/local-limits.sh"
cd "$ROOT/WatchtowerChat"
WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT

swift build --build-tests
# XCTest only: Swift Testing tests, if the package gets any, follow the same
# regex but are not counted here.
swift test list --skip-build --disable-swift-testing > "$WORK/list"
grep -E '^[A-Za-z0-9_]+\.[A-Za-z0-9_]+/' "$WORK/list" | sort -u > "$WORK/all" || true
[ -s "$WORK/all" ] || { echo "ci-chat-tests: swift test list named no test" >&2; exit 1; }
for class in $(tr '|' ' ' <<< "$SLOW"); do
    grep -q "^ChatUITests\.$class/" "$WORK/all" \
        || { echo "ci-chat-tests: no class $class in ChatUITests: update SLOW" >&2; exit 1; }
done

rc=0
echo "==> slow classes, $WORKERS workers"
start=$SECONDS
swift test --skip-build --parallel --num-workers "$WORKERS" --filter "^ChatUITests\.($SLOW)/" \
    --xunit-output "$WORK/parallel.xml" || rc=1
echo "==> slow classes: $((SECONDS - start))s; the other classes, one process"
start=$SECONDS
swift test --skip-build --skip "^ChatUITests\.($SLOW)/" 2>&1 | tee "$WORK/serial.log" || rc=1
echo "==> the other classes: $((SECONDS - start))s"

touch "$WORK/parallel.xml"
{
    sed -nE 's/.*<testcase classname="([^"]+)" name="([^"]+)".*/\1\/\2/p' "$WORK/parallel.xml"
    { grep -aoE "Test Case '-\[[^] ]+ [^] ]+\]' started" "$WORK/serial.log" || true; } \
        | sed -E "s/.*-\[([^ ]+) ([^]]+)\].*/\1\/\2/"
} | sort -u > "$WORK/ran"
comm -23 "$WORK/all" "$WORK/ran" > "$WORK/missing"
echo "==> ran $(comm -12 "$WORK/all" "$WORK/ran" | wc -l | tr -d ' ') of $(wc -l < "$WORK/all" | tr -d ' ') tests"
if [ -s "$WORK/missing" ]; then
    echo "ci-chat-tests: these tests did not run:" >&2
    cat "$WORK/missing" >&2
    rc=1
fi
exit "$rc"
