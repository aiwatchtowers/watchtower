#!/bin/bash
# CI's Mobile App job compiles the phone app once: its Build step is
# build-for-testing and its Test step runs that build without compiling. That
# holds only while both take the same xcodebuild settings. The Test step can
# run the test classes on simulator clones in parallel (MOBILE_TEST_WORKERS);
# CI passes 1, since on its 3-core runner only one of three clones ran tests.
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
cd "$ROOT"

FAILURES=0
note_fail() { echo "FAIL: $1"; FAILURES=$((FAILURES + 1)); }

# Every line of the mobile-app job that says make, comments left out, is one of
# the two steps, whole. A second target, another make call or an argument one
# step has and the other lacks changes a line.
job="$(awk '/^  mobile-app:$/ { on = 1; next } on && /^  [a-zA-Z0-9_-]+:$/ { exit } on && !/^ *#/' .github/workflows/ci.yml)"
got="$(grep -w make <<<"$job" || true)"
want='        run: make mobile-build-for-testing SIM="$SIM"
        run: make mobile-test-without-building SIM="$SIM" MOBILE_TEST_WORKERS=1'
[ "$got" = "$want" ] || note_fail "the mobile-app job must call make exactly as
$want
and it has
$got"
if grep -qw xcodebuild <<<"$job"; then note_fail "the mobile-app job calls xcodebuild itself"; fi
# Extra xcodebuild arguments would not show in the recipes below, and a retry
# would hide a flake.
for word in MOBILE_XCB_EXTRA retry-tests test-iterations; do
  if grep -q -- "$word" <<<"$job"; then note_fail "the mobile-app job names $word"; fi
done
# The number of clones is on the Test step's line above and nowhere else.
uses="$(grep -v '^ *#' .github/workflows/ci.yml | grep -c MOBILE_TEST_WORKERS || true)"
[ "$uses" = 1 ] || note_fail "ci.yml names MOBILE_TEST_WORKERS $uses times, want once, on the Test step"

# The job caches the package checkouts and nothing else of DerivedData: a wider
# path would bring back another run's build products. One entry per
# Package.resolved (no restore-keys), under a key that prune-spm-cache (every
# "<os>-spm-" entry) and Swift Test's restore never match.
cached="$(grep -E '^ +path: .*DerivedData' <<<"$job" || true)"
want_cached='          path: WatchtowerMobile/DerivedData/SourcePackages
          path: WatchtowerMobile/DerivedData/SourcePackages'
[ "$cached" = "$want_cached" ] \
  || note_fail "the mobile-app job must cache DerivedData/SourcePackages only, in its restore and its save, and it has
$cached"
if grep -q 'restore-keys' <<<"$job"; then note_fail "the mobile-app job's cache has restore-keys"; fi
key="$(grep -F 'key: ${{ runner.os }}-' <<<"$job" || true)"
[[ "$key" =~ ^\ +key:\ \$\{\{\ runner\.os\ \}\}-mobile-spm-v[0-9]+-\$\{\{\ hashFiles\(\'WatchtowerMobile/WatchtowerMobile\.xcodeproj/project\.xcworkspace/xcshareddata/swiftpm/Package\.resolved\'\)\ \}\}$ ]] \
  || note_fail "the mobile-app job's cache key must be <os>-mobile-spm-v<n>-<hash of the project's Package.resolved>, and it is
$key"

# step <name>: that step of the job, whole.
step() {
  awk -v name="      - name: $1" '/^      - / { on = ($0 == name) } on && !/^$/' <<<"$job"
}

# Only the storekitd log may fail quietly: anywhere else a red step must be red.
quiet="$(grep -c continue-on-error <<<"$job" || true)"
log_quiet="$(step "Keep storekitd's log" | grep -c continue-on-error || true)"
[ "$quiet" = "$log_quiet" ] || note_fail "the mobile-app job has continue-on-error outside the storekitd log step"

# Test passed or failed, the job's last step checks how many tests ran.
count_step="$(step 'Check how many tests ran')"
want_count="      - name: Check how many tests ran
        if: \${{ !cancelled() && steps.test.outcome != 'skipped' }}
        timeout-minutes: 5
        run: python3 scripts/mobile-test-count.py"
[ "$count_step" = "$want_count" ] || note_fail "the mobile-app job must have exactly the step
$want_count
and it has
$count_step"
[ "$(grep '^      - ' <<<"$job" | tail -1)" = '      - name: Check how many tests ran' ] \
  || note_fail "the step that counts the tests must come after the diagnostics, last in the mobile-app job"
[ "$(step Test | grep -cE '^        id: test$')" = 1 ] || note_fail "the Test step has no id for the step that counts the tests"

# recipe <target> [make args…]: the dry run, continuation lines joined and
# spaces squeezed.
recipe() {
  env -u MAKEFLAGS -u MFLAGS -u MOBILE_DD -u MOBILE_XCB_EXTRA -u MOBILE_FILTER -u MOBILE_TEST_WORKERS make -n "$@" \
    | sed -e ':a' -e '/\\$/{N;s/\\\n//;ta' -e '}' | tr -s ' \t' '  '
}

# Each recipe runs xcodebuild once, with its own action: a prerequisite that
# builds (mobile-build) would compile a second time.
for pair in mobile-build-for-testing:build-for-testing mobile-test-without-building:test-without-building; do
  calls="$(recipe "${pair%:*}" | grep -oE '(^| )xcodebuild [a-z-]+' | awk '{ print $2 }' | tr '\n' ' ' || true)"
  [ "$calls" = "${pair#*:} " ] \
    || note_fail "${pair%:*} must run xcodebuild ${pair#*:} once and no other xcodebuild, got: $calls"
done

# The simulator starts before the compile and the tests wait for its boot, and
# the one looked up from the destination is what simctl and xcodebuild both use.
lookup="mobile-sim-udid.py 'WT_DEST'"*"dest='WT_DEST'"*'dest="platform=iOS Simulator,id=$udid"'
[[ "$(recipe mobile-build-for-testing MOBILE_DEST=WT_DEST)" == *$lookup*'simctl boot "$udid"'*'xcodebuild build-for-testing'*'-destination "$dest"'* ]] \
  || note_fail "mobile-build-for-testing does not boot and build for the destination's simulator"
[[ "$(recipe mobile-test-without-building MOBILE_DEST=WT_DEST)" == *$lookup*'simctl bootstatus "$udid" -b'*'simctl uninstall "$udid"'*'xcodebuild test-without-building'*'-destination "$dest"'* ]] \
  || note_fail "mobile-test-without-building does not wait for and test on the destination's simulator"

# xcodebuild_args <target> <action> [make args…]: what follows the action.
xcodebuild_args() {
  local target="$1" action="$2"
  shift 2
  recipe "$target" MOBILE_DEST=WT_DEST "$@" | sed -n "s/.*xcodebuild $action //p" \
    | sed -e 's/ *$//' -e "s/-destination \"\$dest\"/-destination 'WT_DEST'/"
}

# The pair and mobile-test expand the one settings variable.
for pair in mobile-build-for-testing:build-for-testing mobile-test-without-building:test-without-building mobile-test:test; do
  args="$(xcodebuild_args "${pair%:*}" "${pair#*:}" MOBILE_TEST_SETTINGS=WT_PROBE=1)"
  grep -qw -- 'WT_PROBE=1' <<<"$args" || note_fail "${pair%:*} does not take its settings from MOBILE_TEST_SETTINGS"
done

# Exactly the test-run flags follow what the build step passes: a build setting
# on one half only would make the second half build again or miss the build.
# With more than one worker the second half also gets the parallel flags; by
# default it is mobile-test's one stream.
run_flags='-test-timeouts-enabled YES -default-test-execution-time-allowance 120 -maximum-test-execution-time-allowance 120'
parallel_flags='-parallel-testing-enabled YES -parallel-testing-worker-count'
build="$(xcodebuild_args mobile-build-for-testing build-for-testing)"
run="$(xcodebuild_args mobile-test-without-building test-without-building)"
full="$(xcodebuild_args mobile-test test)"
grep -q -- 'CODE_SIGNING_ALLOWED=YES' <<<"$build" || note_fail "mobile-build-for-testing is not signed to run locally"
[ "$run" = "$build $run_flags" ] \
  || note_fail "mobile-test-without-building differs from the build beyond the test-run flags: build=[$build] run=[$run]"
[ "$full" = "$build $run_flags" ] \
  || note_fail "mobile-test differs from the build beyond the test-run flags: build=[$build] full=[$full]"
three="$(xcodebuild_args mobile-test-without-building test-without-building MOBILE_TEST_WORKERS=3)"
[ "$three" = "$full $parallel_flags 3" ] || note_fail "MOBILE_TEST_WORKERS=3 does not run three workers: [$three]"
one="$(xcodebuild_args mobile-test-without-building test-without-building MOBILE_TEST_WORKERS=1)"
[ "$one" = "$full" ] || note_fail "MOBILE_TEST_WORKERS=1 is not mobile-test's one stream: [$one] vs [$full]"
if grep -q -- '-parallel-testing' <<<"$(recipe mobile-test MOBILE_TEST_WORKERS=3)"; then
  note_fail "the local mobile-test runs on parallel clones"
fi

if [ "$FAILURES" -ne 0 ]; then
  echo "$FAILURES failure(s)"
  exit 1
fi
echo "ok"
