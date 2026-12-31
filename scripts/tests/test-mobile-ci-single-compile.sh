#!/bin/bash
# CI's Mobile App job compiles the phone app once: its Build step is
# build-for-testing and its Test step runs that build without compiling. That
# holds only while both take the same xcodebuild settings.
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
cd "$ROOT"

FAILURES=0
note_fail() { echo "FAIL: $1"; FAILURES=$((FAILURES + 1)); }

# The make and xcodebuild commands of the mobile-app job, comments left out.
job="$(awk '/^  mobile-app:$/ { on = 1; next } on && /^  [a-zA-Z0-9_-]+:$/ { exit } on && !/^ *#/' .github/workflows/ci.yml)"
got="$(grep -oE '(make +mobile-[a-z-]+|xcodebuild)' <<<"$job" | tr '\n' ' ' || true)"
[ "$got" = "make mobile-build-for-testing make mobile-test-without-building " ] \
  || note_fail "the mobile-app job must run mobile-build-for-testing then mobile-test-without-building and no other build, got: $got"

# xcodebuild_args <target> <action> [make args…]: what follows the action on the
# recipe's xcodebuild line, continuation lines joined and spaces squeezed.
xcodebuild_args() {
  local target="$1" action="$2"
  shift 2
  env -u MAKEFLAGS -u MFLAGS -u MOBILE_DD -u MOBILE_XCB_EXTRA make -n "$target" "$@" \
    | sed -e ':a' -e '/\\$/{N;s/\\\n//;ta' -e '}' | tr -s ' \t' '  ' \
    | sed -n "s/.*xcodebuild $action //p" | sed 's/ *$//'
}

# The pair and mobile-test expand the one settings variable.
for pair in mobile-build-for-testing:build-for-testing mobile-test-without-building:test-without-building mobile-test:test; do
  args="$(xcodebuild_args "${pair%:*}" "${pair#*:}" MOBILE_TEST_SETTINGS=WT_PROBE=1)"
  grep -qw -- 'WT_PROBE=1' <<<"$args" || note_fail "${pair%:*} does not take its settings from MOBILE_TEST_SETTINGS"
done

# Nothing but test-run flags may follow what the build step passes.
build="$(xcodebuild_args mobile-build-for-testing build-for-testing)"
run="$(xcodebuild_args mobile-test-without-building test-without-building)"
full="$(xcodebuild_args mobile-test test)"
grep -q -- 'CODE_SIGNING_ALLOWED=YES' <<<"$build" || note_fail "mobile-build-for-testing is not signed to run locally"
case "$run" in
  "$build "-test-timeouts-enabled*) ;;
  *) note_fail "mobile-test-without-building differs from the build beyond the test-run flags: build=[$build] run=[$run]" ;;
esac
[ "$run" = "$full" ] || note_fail "mobile-test-without-building and mobile-test differ: [$run] vs [$full]"

if [ "$FAILURES" -ne 0 ]; then
  echo "$FAILURES failure(s)"
  exit 1
fi
echo "ok"
