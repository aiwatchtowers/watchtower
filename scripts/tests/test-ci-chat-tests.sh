#!/bin/bash
# CI runs the chat package's tests in a parallel and a serial pass
# (scripts/ci-chat-tests.sh): between them every test runs, and a failure, a
# crash or a dropped test in either pass is red. A fake `swift` runs the names
# the script's own --filter / --skip pick from a small list.
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
SCRIPT="$ROOT/scripts/ci-chat-tests.sh"
WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT
FAILURES=0
note_fail() { echo "FAIL: $1"; FAILURES=$((FAILURES + 1)); }

step="$(awk '/^      - name: Test \(chat package\)$/ { on = 1; next } on && /^(      - |  [a-z])/ { exit } on' "$ROOT/.github/workflows/ci.yml")"
grep -qx '        run: bash ../scripts/ci-chat-tests.sh' <<< "$step" \
    || note_fail "ci.yml's Test (chat package) step does not run ci-chat-tests.sh: $step"

mkdir "$WORK/bin"
# DROP: a test that silently does not run. RED: the pass that fails.
# CRASH: the serial pass dies at this test, so nothing after it runs.
cat > "$WORK/bin/swift" << 'STUB'
#!/bin/bash
echo "$*" >> "$FAKE/calls"
[ "$1" != build ] || exit 0
[ "$1 $2" != "test list" ] || { cat "$FAKE/names"; exit 0; }
filter=. skip='^$' xml='' pass=serial
while [ $# -gt 0 ]; do
    case "$1" in
    --filter) filter="$2"; shift ;;
    --skip) skip="$2"; shift ;;
    --xunit-output) xml="$2"; shift ;;
    --parallel) pass=parallel ;;
    esac
    shift
done
for t in $(grep -E "$filter" "$FAKE/names" | grep -vE "$skip"); do
    [ "$t" != "${DROP:-}" ] || continue
    if [ "$pass" = parallel ]; then
        echo "<testcase classname=\"${t%/*}\" name=\"${t#*/}\" time=\"0.1\">" >> "$xml"
    else
        echo "Test Case '-[${t%/*} ${t#*/}]' started."
        [ "$t" != "${CRASH:-}" ] || exit 1
    fi
done
[ "${RED:-}" != "$pass" ]
STUB
chmod +x "$WORK/bin/swift"

slow="$(sed -n "s/^SLOW='\(.*\)'\$/\1/p" "$SCRIPT" | tr '|' ' ')"
[ -n "$slow" ] || note_fail "no SLOW list in ci-chat-tests.sh"
{
    for c in $slow; do echo "ChatUITests.$c/testA"; done
    # A name that only contains a slow class's stays in the serial pass.
    echo "ChatUITests.My${slow%% *}/testA"
    echo "ChatWireTests.WordDiffTests/testA"
    echo "ChatWireTests.WordDiffTests/testB"
} > "$WORK/names"
cp "$WORK/names" "$WORK/names.all"
total="$(wc -l < "$WORK/names" | tr -d ' ')"

run() { # [VAR=value…]: prints the exit code, the output is in $WORK/out
    local rc=0
    : > "$WORK/calls"
    env FAKE="$WORK" PATH="$WORK/bin:$PATH" "$@" bash "$SCRIPT" > "$WORK/out" 2>&1 || rc=$?
    echo "$rc"
}
expect() { # <what> <exit code> <want exit code> <text in the output>
    [ "$2" = "$3" ] || note_fail "$1: exit $2, want $3: $(cat "$WORK/out")"
    grep -qF -- "$4" "$WORK/out" || note_fail "$1: no '$4' in: $(cat "$WORK/out")"
}

expect "all green" "$(run)" 0 "ran $total of $total tests"
grep -q -- '--parallel --num-workers 3 --filter ' "$WORK/calls" || note_fail "no parallel pass with 3 workers: $(cat "$WORK/calls")"
grep -- ' --skip ' "$WORK/calls" | grep -q -- --parallel && note_fail "the --skip pass is parallel"
expect "dropped by the parallel pass" "$(run DROP="ChatUITests.${slow%% *}/testA")" 1 "ran $((total - 1)) of $total tests"
expect "dropped by the serial pass" "$(run DROP=ChatWireTests.WordDiffTests/testB)" 1 "ChatWireTests.WordDiffTests/testB"
expect "red parallel pass" "$(run RED=parallel)" 1 "ran $total of $total tests"
expect "red serial pass" "$(run RED=serial)" 1 "ran $total of $total tests"
expect "crash in the serial pass" "$(run CRASH=ChatWireTests.WordDiffTests/testA)" 1 "ChatWireTests.WordDiffTests/testB"
grep -v "ChatUITests.${slow%% *}/" "$WORK/names.all" > "$WORK/names"
expect "a slow class is gone" "$(run)" 1 "no class ${slow%% *} in ChatUITests"
: > "$WORK/names"
expect "an empty list" "$(run)" 1 "named no test"

if [ "$FAILURES" -ne 0 ]; then
    echo "$FAILURES failure(s)"
    exit 1
fi
echo "ok"
