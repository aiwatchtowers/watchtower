#!/bin/bash
# scripts/mobile-sim-udid.py names the simulator xcodebuild picks for a
# destination, so the warm-up of CI's two phone test steps hits that device.
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
cd "$ROOT"

FAILURES=0
note_fail() { echo "FAIL: $1"; FAILURES=$((FAILURES + 1)); }

WORK_DIR="$(mktemp -d)"
trap 'rm -rf "$WORK_DIR"' EXIT

cat > "$WORK_DIR/devices.json" <<'JSON'
{ "devices": {
  "com.apple.CoreSimulator.SimRuntime.iOS-26-4": [
    { "name": "iPhone 17 Pro", "udid": "UDID-17-26", "isAvailable": true },
    { "name": "Old Only", "udid": "UDID-OLD-26", "isAvailable": true } ],
  "com.apple.CoreSimulator.SimRuntime.iOS-27-2-iPhone19-4": [
    { "name": "Folding", "udid": "UDID-FOLD-27", "isAvailable": true } ],
  "com.apple.CoreSimulator.SimRuntime.iOS-27-2": [
    { "name": "iPhone 17 Pro", "udid": "UDID-17-27", "isAvailable": true },
    { "name": "iPhone 17 Pro", "udid": "UDID-17-27-TWIN", "isAvailable": true },
    { "name": "Broken", "udid": "UDID-BROKEN", "isAvailable": false } ],
  "com.apple.CoreSimulator.SimRuntime.iOS-28-0": [
    { "name": "iPhone 17 Pro", "udid": "UDID-17-28", "isAvailable": true } ],
  "com.apple.CoreSimulator.SimRuntime.watchOS-27-2": [
    { "name": "Watch", "udid": "UDID-WATCH", "isAvailable": true } ]
} }
JSON
cat > "$WORK_DIR/xcrun" <<'STUB'
#!/bin/bash
if [ -n "${STUB_FAIL:-}" ] && [[ "$*" == *"$STUB_FAIL"* ]]; then
  printf 'first line\nsecond line\n' >&2; exit 70
fi
case "$*" in
  "simctl list devices available -j") cat "$STUB_DIR/devices.json" ;;
  "--sdk iphonesimulator --show-sdk-version") echo "${STUB_SDK:-27.3}" ;;
  *) echo "unexpected xcrun $*" >&2; exit 1 ;;
esac
STUB
chmod +x "$WORK_DIR/xcrun"

resolve() { STUB_DIR="$WORK_DIR" PATH="$WORK_DIR:$PATH" python3 scripts/mobile-sim-udid.py "$1" 2>"$WORK_DIR/err"; }
expect() { # expect <destination> <udid, empty for "no simulator named">
  local got
  if ! got="$(resolve "$1")"; then note_fail "$1 failed: $(cat "$WORK_DIR/err")"; return; fi
  if [ "$got" = "$2" ]; then echo "ok: $1 -> '$2'"; else note_fail "$1: got '$got', want '$2'"; fi
}
expect_error() { # expect_error <destination>: it fails and names the destination
  if resolve "$1" >/dev/null; then note_fail "$1 did not fail"; return; fi
  if grep -qF -- "$1" "$WORK_DIR/err"; then echo "ok: $1 is refused"; else note_fail "$1: the error does not name it: $(cat "$WORK_DIR/err")"; fi
}

# Two runtimes hold the same name: OS decides.
expect 'platform=iOS Simulator,name=iPhone 17 Pro,OS=26.4' UDID-17-26
expect 'platform=iOS Simulator,name=iPhone 17 Pro,OS=27.2' UDID-17-27
# Without OS xcodebuild takes OS:latest, the newest iOS its Xcode supports
# (man xcodebuild): with the 27.3 SDK that is 27.2, not the older 26.4 and not
# the newer 28.0; with CI's 26.4 SDK it is 26.4.
expect 'platform=iOS Simulator,name=iPhone 17 Pro' UDID-17-27
expect 'platform=iOS Simulator,name=iPhone 17 Pro,OS=latest' UDID-17-27
STUB_SDK=26.4 expect 'platform=iOS Simulator,name=iPhone 17 Pro' UDID-17-26
expect 'platform=iOS Simulator,name=Folding' UDID-FOLD-27
# A name only an older runtime has: that device, never stricter than xcodebuild.
expect 'platform=iOS Simulator,name=Old Only' UDID-OLD-26
expect 'platform=iOS Simulator,id=UDID-17-26' UDID-17-26
# id= alone: a simulator, or else a real device left to xcodebuild.
expect 'id=UDID-17-26' UDID-17-26
expect 'id=00008130-REAL-DEVICE' ''
# OS= matches by the leading numbers of the version.
expect 'platform=iOS Simulator,name=iPhone 17 Pro,OS=26' UDID-17-26
expect 'platform=iOS Simulator,name=iPhone 17 Pro,OS=27' UDID-17-27
expect 'platform=iOS Simulator,name=iPhone 17 Pro,OS=26.4.1' UDID-17-26
expect 'platform=iOS Simulator, name=iPhone 17 Pro, OS=26.4' UDID-17-26
# No simulator named: nothing to warm.
expect 'generic/platform=iOS Simulator' ''
expect 'platform=iOS,name=My iPhone' ''

expect_error 'platform=iOS Simulator,name=iPhone 99'
expect_error 'platform=iOS Simulator,name=iPhone 17 Pro,OS=25.0'
expect_error 'platform=iOS Simulator,name=Broken'
expect_error 'platform=iOS Simulator,name=Watch'
expect_error 'platform=iOS Simulator,id=UDID-NONE'
expect_error 'platform=iOS Simulator,name=iPhone 17 Pro,OS=27.x'

# A failing xcrun is one line of error, not a traceback.
for failing in 'simctl list' 'show-sdk-version'; do
  if STUB_FAIL="$failing" resolve 'platform=iOS Simulator,name=iPhone 17 Pro' >/dev/null; then
    note_fail "a failing xcrun $failing did not fail"
  elif [ "$(wc -l < "$WORK_DIR/err" | tr -d ' ')" = 1 ] && ! grep -q Traceback "$WORK_DIR/err"; then
    echo "ok: a failing xcrun $failing is one line"
  else
    note_fail "a failing xcrun $failing: $(cat "$WORK_DIR/err")"
  fi
done

if [ "$FAILURES" -ne 0 ]; then
  echo "$FAILURES failure(s)"
  exit 1
fi
echo "ok"
