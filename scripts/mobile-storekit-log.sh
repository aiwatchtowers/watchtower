#!/bin/bash
# Prints what storekitd logged during CI's phone tests.
#
# Usage: scripts/mobile-storekit-log.sh [<folder of .xcresult bundles>]
#
# The tests run on clones of the simulator that xcodebuild deletes at the end,
# so the log comes from the result bundle, which keeps each clone's. A run
# killed at its time limit leaves a bundle nobody can read, but also its clones:
# those still booted are asked themselves. Diagnostics only: a part that fails
# says so and the rest goes on.
set -uo pipefail

BUNDLES="${1:-WatchtowerMobile/DerivedData/Logs/Test}"
WANTED='process == "storekitd" OR subsystem CONTAINS[c] "storekit"'
WORK="$(mktemp -d "${RUNNER_TEMP:-${TMPDIR:-/tmp}}/storekit-log.XXXXXX")" || exit 1
trap 'rm -rf "$WORK"' EXIT
read_archives=0

for bundle in "$BUNDLES"/*.xcresult; do
  [ -e "$bundle" ] || continue
  out="$WORK/$(basename "$bundle")"
  xcrun xcresulttool export diagnostics --path "$bundle" --output-path "$out" \
    || { echo "== $(basename "$bundle"): its diagnostics cannot be exported"; continue; }
  while IFS= read -r -d '' archive; do
    echo "== clone $(basename "$(dirname "$archive")")"
    if "${LOG_TOOL:-/usr/bin/log}" show --archive "$archive" --info --debug --style compact --predicate "$WANTED"; then
      read_archives=$((read_archives + 1))
    else
      echo "== its log cannot be read"
    fi
  done < <(find "$out" -name system.logarchive -print0)
done
[ "$read_archives" -eq 0 ] || exit 0

booted=0
echo "== no readable system.logarchive in $BUNDLES: asking the simulators still booted"
# read_live <what> [simctl options…]
read_live() {
  local what="$1" udid
  shift
  for udid in $(xcrun simctl "$@" list devices booted 2>/dev/null | grep -oE '[0-9A-F]{8}(-[0-9A-F]{4}){3}-[0-9A-F]{12}'); do
    booted=$((booted + 1))
    echo "== $what $udid"
    xcrun simctl "$@" spawn "$udid" log show --last 45m --info --debug --style compact --predicate "$WANTED" \
      || echo "== its log cannot be read"
  done
}
read_live clone --set testing
read_live simulator
[ "$booted" -gt 0 ] || echo "== no simulator is booted: there is no log"
exit 0
