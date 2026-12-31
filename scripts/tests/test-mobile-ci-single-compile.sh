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

# Both steps must pass make the same arguments (SIM, MOBILE_DD, …), or the
# second looks for the build somewhere else or with other settings.
step_args() { sed -n "s/^ *run: make $1\([ ].*\)\{0,1\}$/args:\1/p" <<<"$job"; }
build_step="$(step_args mobile-build-for-testing)"
test_step="$(step_args mobile-test-without-building)"
{ [ -n "$build_step" ] && [ "$build_step" = "$test_step" ]; } \
  || note_fail "the Build and Test steps pass different make arguments: build=[$build_step] test=[$test_step]"

# recipe <target> [make args…]: the dry run, continuation lines joined and
# spaces squeezed.
recipe() {
  env -u MAKEFLAGS -u MFLAGS -u MOBILE_DD -u MOBILE_XCB_EXTRA -u MOBILE_FILTER make -n "$@" \
    | sed -e ':a' -e '/\\$/{N;s/\\\n//;ta' -e '}' | tr -s ' \t' '  '
}

# Each recipe runs xcodebuild once, with its own action: a prerequisite that
# builds (mobile-build) would compile a second time.
for pair in mobile-build-for-testing:build-for-testing mobile-test-without-building:test-without-building; do
  calls="$(recipe "${pair%:*}" | grep -oE '(^| )xcodebuild [a-z-]+' | awk '{ print $2 }' | tr '\n' ' ' || true)"
  [ "$calls" = "${pair#*:} " ] \
    || note_fail "${pair%:*} must run xcodebuild ${pair#*:} once and no other xcodebuild, got: $calls"
done

# The simulator starts before the compile and the tests wait for its boot.
[[ "$(recipe mobile-build-for-testing)" == *'simctl boot "'*'xcodebuild build-for-testing'* ]] \
  || note_fail "mobile-build-for-testing does not boot the simulator before the compile"
[[ "$(recipe mobile-test-without-building)" == *'simctl bootstatus "'*'" -b'*'simctl uninstall'*'xcodebuild test-without-building'* ]] \
  || note_fail "mobile-test-without-building does not wait for the boot before it uses the simulator"

# xcodebuild_args <target> <action> [make args…]: what follows the action.
xcodebuild_args() {
  local target="$1" action="$2"
  shift 2
  recipe "$target" "$@" | sed -n "s/.*xcodebuild $action //p" | sed 's/ *$//'
}

# The pair and mobile-test expand the one settings variable.
for pair in mobile-build-for-testing:build-for-testing mobile-test-without-building:test-without-building mobile-test:test; do
  args="$(xcodebuild_args "${pair%:*}" "${pair#*:}" MOBILE_TEST_SETTINGS=WT_PROBE=1)"
  grep -qw -- 'WT_PROBE=1' <<<"$args" || note_fail "${pair%:*} does not take its settings from MOBILE_TEST_SETTINGS"
done

# Exactly the test-run flags follow what the build step passes: a build setting
# on one half only would make the second half build again or miss the build.
run_flags='-test-timeouts-enabled YES -default-test-execution-time-allowance 120 -maximum-test-execution-time-allowance 120'
build="$(xcodebuild_args mobile-build-for-testing build-for-testing)"
run="$(xcodebuild_args mobile-test-without-building test-without-building)"
full="$(xcodebuild_args mobile-test test)"
grep -q -- 'CODE_SIGNING_ALLOWED=YES' <<<"$build" || note_fail "mobile-build-for-testing is not signed to run locally"
[ "$run" = "$build $run_flags" ] \
  || note_fail "mobile-test-without-building differs from the build beyond the test-run flags: build=[$build] run=[$run]"
[ "$run" = "$full" ] || note_fail "mobile-test-without-building and mobile-test differ: [$run] vs [$full]"

if [ "$FAILURES" -ne 0 ]; then
  echo "$FAILURES failure(s)"
  exit 1
fi
echo "ok"
