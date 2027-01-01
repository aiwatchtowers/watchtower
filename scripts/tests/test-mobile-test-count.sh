#!/bin/bash
# scripts/mobile-test-count.py fails CI's phone tests when the newest run holds
# fewer tests than its floor, or no bundle it can read.
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
cd "$ROOT"

FAILURES=0
note_fail() { echo "FAIL: $1"; FAILURES=$((FAILURES + 1)); }

WORK_DIR="$(mktemp -d)"
trap 'rm -rf "$WORK_DIR"' EXIT
mkdir "$WORK_DIR/bin"
# A bundle here is a folder with the summary xcresulttool would print.
cat > "$WORK_DIR/bin/xcrun" <<'STUB'
#!/bin/bash
[ "$1 $2 $3 $4 $5 $7" = "xcresulttool get test-results summary --path --compact" ] || { echo "unexpected xcrun $*" >&2; exit 64; }
cat "$6/summary.json" 2>/dev/null || { echo "Error: not a result bundle" >&2; exit 1; }
STUB
chmod +x "$WORK_DIR/bin/xcrun"

FLOOR="$(sed -n 's/^FLOOR = \([0-9]*\)$/\1/p' scripts/mobile-test-count.py)"
[ -n "$FLOOR" ] || { echo "FAIL: no FLOOR in scripts/mobile-test-count.py"; exit 1; }

# bundle <case> <name> [summary]: without a summary the bundle is unreadable.
bundle() {
  mkdir -p "$WORK_DIR/$1/$2.xcresult"
  [ $# -lt 3 ] || printf '%s\n' "$3" > "$WORK_DIR/$1/$2.xcresult/summary.json"
}
summary() { printf '{"result":"Passed","totalTestCount":%s,"passedTests":%s,"skippedTests":0}' "$1" "$1"; }
# expect <case> <exit> <part of the output>
expect() {
  local out rc=0
  out="$(PATH="$WORK_DIR/bin:$PATH" python3 scripts/mobile-test-count.py "$WORK_DIR/$1" 2>&1)" || rc=$?
  if [ "$rc" = "$2" ] && [[ "$out" == *"$3"* ]]; then echo "ok: $1"; else note_fail "$1: exit $rc, want $2 with '$3', said: $out"; fi
}

bundle at-floor Test-1 "$(summary "$FLOOR")"
expect at-floor 0 "$FLOOR tests in Test-1.xcresult"
bundle below Test-1 "$(summary $((FLOOR - 1)))"
expect below 1 "only $((FLOOR - 1)) tests"
mkdir "$WORK_DIR/none"
expect none 1 "no result bundle"
expect no-folder 1 "no result bundle"
bundle unreadable Test-1
expect unreadable 1 "cannot read Test-1.xcresult: xcresulttool exited 1: Error: not a result bundle"
bundle not-json Test-1 "oops"
expect not-json 1 "cannot read Test-1.xcresult"
bundle no-total Test-1 '{"result":"Passed"}'
expect no-total 1 "no totalTestCount"
# The newest run decides, whatever an older one ran.
bundle newest-short Test-App-2026.12.31_09-00-00-+0000 "$(summary "$FLOOR")"
bundle newest-short Test-App-2026.12.31_10-00-00-+0000 "$(summary 12)"
expect newest-short 1 "only 12 tests"
bundle newest-whole Test-App-2026.12.31_09-00-00-+0000
bundle newest-whole Test-App-2026.12.31_10-00-00-+0000 "$(summary "$FLOOR")"
expect newest-whole 0 "10-00-00"

if [ "$FAILURES" -ne 0 ]; then
  echo "$FAILURES failure(s)"
  exit 1
fi
echo "ok"
