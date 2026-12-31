#!/bin/bash
# scripts/mobile-storekit-log.sh reads storekitd's log from each clone's
# archive in the result bundles, and from the booted simulators when there is
# none; a part that fails does not stop the rest.
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
cd "$ROOT"

FAILURES=0
note_fail() { echo "FAIL: $1"; FAILURES=$((FAILURES + 1)); }

WORK_DIR="$(mktemp -d)"
trap 'rm -rf "$WORK_DIR"' EXIT
mkdir "$WORK_DIR/bin" "$WORK_DIR/tmp"
# A bundle here is a folder with one folder per clone; without any its export fails.
cat > "$WORK_DIR/bin/xcrun" <<'STUB'
#!/bin/bash
clone=11111111-2222-3333-4444-555555555555
case "$*" in
  "xcresulttool export diagnostics --path "*)
    ls "$5"/* >/dev/null 2>&1 || { echo "not finalised" >&2; exit 1; }
    mkdir -p "$7" && cp -R "$5/." "$7" ;;
  "simctl --set testing list devices booted") [ -z "${STUB_BOOTED:-}" ] || echo "    Clone 2 of phone ($clone) (Booted)" ;;
  "simctl list devices booted") ;;
  "simctl --set testing spawn $clone log show "*) echo "live line" ;;
  *) echo "unexpected xcrun $*" >&2; exit 64 ;;
esac
STUB
printf '#!/bin/bash\n[[ "$3" != *bad* ]] || exit 1\necho "archive line of $3"\n' > "$WORK_DIR/bin/log"
chmod +x "$WORK_DIR/bin/xcrun" "$WORK_DIR/bin/log"

archive() { mkdir -p "$WORK_DIR/$1/$2.xcresult/$3/system.logarchive"; }
# expect <case> <parts of the output…>, in this order; the script always exits 0.
expect() {
  local case="$1" out rc=0 want="*" part
  shift
  out="$(PATH="$WORK_DIR/bin:$PATH" LOG_TOOL="$WORK_DIR/bin/log" RUNNER_TEMP="$WORK_DIR/tmp" bash scripts/mobile-storekit-log.sh "$WORK_DIR/$case" 2>&1)" || rc=$?
  for part in "$@"; do want+="$part*"; done
  # shellcheck disable=SC2053 # a pattern on purpose
  if [ "$rc" = 0 ] && [[ "$out" == $want ]]; then echo "ok: $case"; else note_fail "$case: exit $rc, want $want, said: $out"; fi
}

# The first bundle is not finalised and one archive cannot be read.
mkdir -p "$WORK_DIR/several/a.xcresult"
archive several b bad-clone
archive several b clone-2
expect several "a.xcresult: its diagnostics cannot be exported" "== clone bad-clone" "its log cannot be read" "== clone clone-2" "archive line of"
mkdir -p "$WORK_DIR/killed/a.xcresult"
STUB_BOOTED=1 expect killed "cannot be exported" "no readable system.logarchive" "== clone 11111111-" "live line"
archive unreadable a bad-clone
STUB_BOOTED=1 expect unreadable "== clone bad-clone" "its log cannot be read" "no readable system.logarchive" "live line"
mkdir -p "$WORK_DIR/nothing"
expect nothing "no readable system.logarchive" "no simulator is booted"
[ -z "$(ls "$WORK_DIR/tmp")" ] || note_fail "the exported diagnostics are left behind: $(ls "$WORK_DIR/tmp")"

if [ "$FAILURES" -ne 0 ]; then
  echo "$FAILURES failure(s)"
  exit 1
fi
echo "ok"
