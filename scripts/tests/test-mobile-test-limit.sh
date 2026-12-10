#!/bin/bash
# make mobile-test limits each test's run time, so one hung test cannot hold the run for ever.
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
cd "$ROOT"

recipe="$(env -u MAKEFLAGS -u MFLAGS -u MOBILE_DD -u MOBILE_XCB_EXTRA make -n mobile-test)"
for flag in '-test-timeouts-enabled YES' \
  '-default-test-execution-time-allowance 120' \
  '-maximum-test-execution-time-allowance 120'; do
  if ! grep -qw -- "$flag" <<<"$recipe"; then
    echo "FAIL: mobile-test lacks $flag"
    exit 1
  fi
done
echo "ok"
