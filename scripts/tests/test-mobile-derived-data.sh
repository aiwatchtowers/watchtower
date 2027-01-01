#!/bin/bash
# The phone xcodebuild recipes build into a per-checkout DerivedData
# (MOBILE_DD, default WatchtowerMobile/DerivedData); archive and testflight do not.
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
cd "$ROOT"

FAILURES=0
note_fail() { echo "FAIL: $1"; FAILURES=$((FAILURES + 1)); }

# Default-path checks must not see the caller's overrides.
mk() { env -u MAKEFLAGS -u MFLAGS -u MOBILE_DD -u MOBILE_XCB_EXTRA make "$@"; }
# recipe_has <pattern> <make args…>: the dry run is read whole before the search. In a pipe, `grep -q` leaves at the
# match, make can die of SIGPIPE, and pipefail reports a found line as missing.
recipe_has() {
  local pattern="$1" out
  shift
  out="$(mk -n "$@")" || { echo "make -n $* failed"; return 2; }
  grep -E -q -- "$pattern" <<<"$out"
}

recipe_has '-derivedDataPath "WatchtowerMobile/DerivedData".* -showBuildSettings' mobile-run \
  || note_fail "mobile-run -showBuildSettings lacks -derivedDataPath WatchtowerMobile/DerivedData"

recipe_has '-derivedDataPath "WatchtowerMobile/DerivedData"' mobile-build \
  || note_fail "mobile-build lacks -derivedDataPath WatchtowerMobile/DerivedData"

for t in mobile-test mobile-build-for-testing mobile-test-without-building; do
  recipe_has '-derivedDataPath "x"' "$t" MOBILE_DD=x \
    || note_fail "$t MOBILE_DD=x lacks -derivedDataPath x"
done

recipe_has '-derivedDataPath "/tmp/a b"' mobile-build MOBILE_DD='/tmp/a b' \
  || note_fail "a MOBILE_DD with a space is not quoted"

if guard="$(mk -n mobile-build MOBILE_XCB_EXTRA='-derivedDataPath y' 2>&1)"; then
  note_fail "MOBILE_XCB_EXTRA with -derivedDataPath did not fail mobile-build"
else
  echo "$guard" | grep -q 'MOBILE_DD' || note_fail "guard message does not name MOBILE_DD"
fi

# The guard is not parse-time: unrelated targets stay usable.
for t in mobile-archive build; do
  mk -n "$t" MOBILE_XCB_EXTRA='-derivedDataPath y' >/dev/null 2>&1 \
    || note_fail "make -n $t fails on MOBILE_XCB_EXTRA with -derivedDataPath"
done

archive_rc=0
recipe_has '-derivedDataPath' mobile-archive || archive_rc=$?
[ "$archive_rc" -eq 1 ] || note_fail "mobile-archive carries -derivedDataPath, or its dry run failed"

if [ "$FAILURES" -ne 0 ]; then
  echo "$FAILURES failure(s)"
  exit 1
fi
echo "ok"
