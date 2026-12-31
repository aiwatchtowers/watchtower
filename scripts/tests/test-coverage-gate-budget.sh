#!/bin/bash
# Tests the Go test time budget of scripts/coverage-gate.sh: --budget over a
# timings file, the same check inside --shards, the shard report lines it reads,
# go-test-budget.txt and ci.yml's knob.
#
# The entries name real packages, as the check looks them up in the tree. `go`
# is a stub first in PATH where a shard runs.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
GATE="$SCRIPT_DIR/../coverage-gate.sh"
CI="$SCRIPT_DIR/../../.github/workflows/ci.yml"
unset SHARD COVER_TIMINGS COVER_REPORT COVER_OUT COVER_SHARD_EXTRA GITHUB_ACTIONS GITHUB_STEP_SUMMARY COVER_BUDGET COVER_BUDGET_ENFORCE COVER_BUDGET_LIST

FAILURES=0
note_fail() {
    echo "FAIL: $1"
    FAILURES=$((FAILURES + 1))
}

TMP="$(mktemp -d "${TMPDIR:-/tmp}/coverage-budget-test.XXXXXX")"
trap 'rm -rf "$TMP"' EXIT
export COVER_BUDGET_LIST="$TMP/list.txt"

# check <label> <warning-mode exit> <enforced exit>: --budget over $TMP/t in both
# modes; out is the enforced run's output.
check() {
    local mode want rc
    for mode in 0 1; do
        if [[ $mode == 0 ]]; then want=$2; else want=$3; fi
        rc=0
        out="$(COVER_BUDGET_ENFORCE=$mode bash "$GATE" --budget "$TMP/t" 2>&1)" || rc=$?
        [[ $rc -eq $want ]] || note_fail "$1: enforce=$mode exits $rc, want $want: $out"
    done
}
says() { [[ "$out" == *"$2"* ]] || note_fail "$1: expected '$2', got: $out"; }
silent() { [[ "$out" != *"$2"* ]] || note_fail "$1: did not expect '$2', got: $out"; }

A=watchtower/internal/ai K=watchtower/internal/kb Q=watchtower/internal/sync CMD=watchtower/cmd DB=watchtower/internal/db

# The general budget: at it is within it, compared at the printed 0.1 s.
printf '# none\n\n' > "$TMP/list.txt"
printf '%s\n' "$A 89.9" "$K 90" "$Q 90.04" > "$TMP/t"
check "at the budget" 0 0
says "at the budget" "0 of 3 packages and slices over"
printf '%s\n' "$A 90.1" "$K 240.5" "$Q 3" > "$TMP/t"
check "over" 0 1
says "over" "$A took 90.1 s, over the 90 s budget"
says "over" "2 of 3 packages and slices over"
[[ "$(grep ' took ' <<<"$out" | awk '{ print $4 }' | tr '\n' ' ')" == "$K $A " ]] || note_fail "over: want the slowest first, got: $out"
[[ "$(COVER_BUDGET=300 COVER_BUDGET_ENFORCE=1 bash "$GATE" --budget "$TMP/t")" == *"0 of 3 "* ]] || note_fail "COVER_BUDGET must set the budget"
# Unset, it only warns.
out="$(bash "$GATE" --budget "$TMP/t")" || note_fail "without COVER_BUDGET_ENFORCE the check must not fail"
says "default mode" "(warning only)"
for v in "COVER_BUDGET=x" "COVER_BUDGET_ENFORCE=true"; do
    if out="$(env "$v" bash "$GATE" --budget "$TMP/t" 2>&1)"; then note_fail "$v must be refused"; fi
done
if bash "$GATE" --budget "$TMP/absent" > /dev/null 2>&1; then note_fail "a missing timings file must fail"; fi

# A listed package may take its own number, and leaves the list once it fits.
echo "$A 200 slow for a reason (#1)" > "$TMP/list.txt"
echo "$A 200" > "$TMP/t"
check "listed, at its number" 0 0
silent "listed, at its number" "remove it"
echo "$A 200.1" > "$TMP/t"
check "listed, over its number" 0 1
says "listed, over its number" "$A took 200.1 s, over the 200 s allowed by list.txt"
echo "$A 90" > "$TMP/t"
check "listed, back in the budget" 0 1
says "listed, back in the budget" "$A took 90.0 s, within the general 90 s: remove it from list.txt"

# Slices: each against the package's number; the slowest keeps the line; a
# whole figure of a sliced package judges nothing.
printf '%s\n' "$CMD 200 slices" "$DB 200 slices" > "$TMP/list.txt"
printf '%s\n' "$CMD 1/3 201" "$CMD 2/3 199" "$CMD 3/3 10" "$DB 1/2 50" "$DB 2/2 91" > "$TMP/t"
check "slices" 0 1
says "slices" "$CMD slice 1/3 took 201.0 s, over the 200 s"
says "slices" "1 of 5 packages and slices over, 0 to remove"
printf '%s\n' "$CMD 1100" "$DB 1/2 50" "$DB 2/2 -" > "$TMP/t"
check "a sliced package without all its slices" 0 0
says "a sliced package without all its slices" "NOT judged, no seconds in this run (a cached result?) for 2: $CMD, $DB slice 2/2"
silent "a sliced package without all its slices" "remove it"

# No seconds is said, never "under budget"; an unreadable line too, and that
# fails the enforced check.
echo "$A 200 reason" > "$TMP/list.txt"
printf '%s\n' "$K -" "$Q 5" > "$TMP/t"
check "no seconds" 0 0
says "no seconds" "for 2: $A, $K"
says "no seconds" "0 of 1 packages and slices over"
says "no seconds" "2 not judged"
: > "$TMP/t"
check "no timings" 0 0
says "no timings" "0 of 0 packages and slices over"
printf '%s\n' "$K 5" "$Q fast" $'\x01\xff <html>' "$K 1 2 3" > "$TMP/t"
check "garbled timings" 0 1
says "garbled timings" "the timings have line 2 that is not"
says "garbled timings" "3 lines unreadable"

# A list line that cannot be used fails both modes, by its number.
echo "$K 5" > "$TMP/t"
# bad_line <label> <line> <message>
bad_line() {
    printf '# c\n%s 200 ok\n%s\n' "$A" "$2" > "$TMP/list.txt"
    check "$1" 2 2
    says "$1" "list.txt line 3: $3"
}
bad_line "no number" "$K soon enough" "want '<package>"
bad_line "no reason" "$K 200" "want '<package>"
bad_line "zero" "$K 0 reason" "want '<package>"
bad_line "a bare name" "kb 200 reason" "want '<package>"
bad_line "twice" "$A 300 reason" "$A is listed twice"
bad_line "a removed package" "watchtower/internal/gone 200 reason" "watchtower/internal/gone is no package with tests in the tree"
rm "$TMP/list.txt"
check "no list" 2 2
says "no list" "cannot read the budget list"
printf '%s 200 the last line has no newline, the file CRLF\r\n\r\n%s 200 reason' "$A" "$K" > "$TMP/list.txt"
echo "$K 150" > "$TMP/t"
check "CRLF, no newline at the end" 0 0

# Annotations: on GitHub only, ten at most, the slowest; the summary has all.
: > "$TMP/list.txt"
for i in $(seq 1 12); do echo "watchtower/internal/p$i $((100 + i))"; done > "$TMP/t"
check "off GitHub" 0 1
silent "off GitHub" "::"
out="$(GITHUB_ACTIONS=true GITHUB_STEP_SUMMARY="$TMP/summary" bash "$GATE" --budget "$TMP/t")" || note_fail "annotations: the warning mode must pass"
[[ "$(grep -c '^::warning title=Go test time budget::' <<<"$out")" == 10 ]] || note_fail "annotations: want 10, got: $out"
grep -q '^::warning .*internal/p12 took' <<<"$out" || note_fail "annotations: the slowest must have one"
[[ "$(grep -c '^go test budget: .* took ' <<<"$out")" == 12 ]] || note_fail "annotations: the log must name all 12"
[[ "$(grep -c '^| watchtower/internal/p[0-9]* | [0-9.]* | 90 | over |$' "$TMP/summary")" == 12 ]] || note_fail "summary: want 12 rows, got: $(cat "$TMP/summary")"
[[ "$(grep -A2 '^| Package' "$TMP/summary" | tail -1)" == "| watchtower/internal/p12 |"* ]] || note_fail "summary: want the slowest first"
out="$(COVER_BUDGET_ENFORCE=1 GITHUB_ACTIONS=true bash "$GATE" --budget "$TMP/t")" && note_fail "annotations: the enforced mode must fail"
says "enforced annotations" "::error title="
out="$(GITHUB_STEP_SUMMARY="$TMP" bash "$GATE" --budget "$TMP/t" 2>&1)" || note_fail "an unwritable summary must not fail the check"
says "unwritable summary" "could not write the step summary"

# --shards. Shard 1 has cmd: 700 s in 100 s of wall-clock, 7 at once, so its
# seconds count half (LANES 3.5).
BUD="$TMP/reports"
mkdir -p "$BUD"
for k in 1 2; do printf 'tree %s\n' "$CMD" "$DB" "$A" "$K" "$Q" watchtower/internal/x > "$BUD/shard.${k}of2.txt"; done
printf '%s\n' "ran $CMD" "ran $A" "wall 100" "slice $CMD 1/2 250" "slice $CMD 2/2 150" "time $CMD 400" "time $A 170" \
    "slice $DB 1/2 130" "time $DB 130" >> "$BUD/shard.1of2.txt"
printf '%s\n' "ran $K" "ran $Q" "ran watchtower/internal/x" "wall 100" "time $K 170" "none watchtower/internal/x" "slice $DB 2/2 95" "time $DB 95" >> "$BUD/shard.2of2.txt"
echo "$CMD 120 slices" > "$TMP/list.txt"
# shards <enforce>: runs it; the timings into $TMP/next, the rest into out.
shards() { COVER_TIMINGS="$K 10" COVER_BUDGET_ENFORCE=$1 bash "$GATE" --shards "$BUD" 2>&1 > "$TMP/next"; }
out="$(shards 0)" || note_fail "--shards: the warning mode must pass: $out"
says "--shards" "$CMD slice 1/2 took 125.0 s, over the 120 s"
says "--shards, not averaged with the old 10 s" "$K took 170.0 s, over the 90 s budget"
says "--shards" "$DB slice 2/2 took 95.0 s"
says "--shards" "3 of 6 packages and slices over"
says "--shards, a package that ran without seconds" "for 1: $Q"
[[ "$(tr '\n' ' ' < "$TMP/next")" == "$CMD 200 $A 85 $K 90 " ]] || note_fail "--shards: stdout must be the timings alone, got: $(cat "$TMP/next")"
out="$(shards 1)" && note_fail "--shards: the enforced mode must fail"
[[ "$(wc -l < "$TMP/next")" -eq 3 ]] || note_fail "--shards: the timings must be written before the budget fails"
echo "$CMD" > "$TMP/list.txt"
out="$(shards 0)" && note_fail "--shards: an unreadable list must fail in warning mode"
says "--shards, bad list" "list.txt line 1"
: > "$TMP/list.txt"
# A cancelled shard has no report: that fails before the budget says anything.
mkdir -p "$TMP/cancelled"
cp "$BUD/shard.1of2.txt" "$TMP/cancelled/"
BUD="$TMP/cancelled"
out="$(shards 0)" && note_fail "a missing shard must fail --shards"
says "a missing shard" "shard report 2of2 missing"
silent "a missing shard" "go test budget"

# A real shard run (stubbed go) writes the lines --shards reads.
mkdir -p "$TMP/bin"
printf '%s\n' "$CMD" "$DB" "$A" "$K" "$Q" watchtower/internal/x > "$TMP/pkgs"
cat > "$TMP/bin/go" <<STUB
#!/bin/bash
if [[ "\$1" == list ]]; then cat "$TMP/pkgs"; exit 0; fi
shift
if [[ " \$* " == *" -list "* ]]; then printf 'TestOne\nTestTwo\nTestThree\n'; exit 0; fi
prev=""
for a in "\$@"; do
    if [[ "\$prev" == -coverprofile ]]; then
        printf 'mode: set\n%s/a.go:1.1,2.2 1 1\n' "\$1" > "\$a"
        took=100.5s
        if [[ "\$1 \$a" == "$CMD "*/1.cov ]]; then took="(cached)"; fi
        printf 'ok  \t%s\t%s\tcoverage: 1.0%% of statements\n' "\$1" "\$took"
        exit 0
    fi
    prev="\$a"
done
printf 'ok  \t%s\t1.5s\tcoverage: 9.0%% of statements\n' "$A"
printf 'ok  \t%s\t(cached)\tcoverage: 9.0%% of statements\n' "$K"
printf '\t%s\t\tcoverage: 0.0%% of statements\n' "$Q"
printf '?   \t%s\t[no test files]\n' watchtower/internal/x
STUB
chmod +x "$TMP/bin/go"
: > "$TMP/thresholds"
PATH="$TMP/bin:$PATH" CMD_SHARDS=2 DB_SHARDS=1 COVER_REPORT=1 SHARD=1/1 COVER_OUT="$TMP/out" bash "$GATE" "$TMP/thresholds" > "$TMP/run" 2>&1 \
    || note_fail "the shard run failed: $(cat "$TMP/run")"
[[ "$(grep -E '^(slice|none)' "$TMP/out/shard.1of1.txt" | sort | tr '\n' ',')" == "none $Q,none watchtower/internal/x,slice $CMD 1/2 100.5,slice $CMD 2/2 -,slice $DB 1/1 100.5," ]] \
    || note_fail "the report's slice and none lines: $(cat "$TMP/out/shard.1of1.txt")"
sed 's/^wall .*/wall 1000/' "$TMP/out/shard.1of1.txt" > "$TMP/r" && cp "$TMP/r" "$TMP/out/shard.1of1.txt"
BUD="$TMP/out"
out="$(shards 0)" || note_fail "the run's own report must be read: $out"
says "end to end" "for 2: $CMD slice 2/2, $K"
says "end to end" "2 of 3 packages and slices over"

# The tracked list, and ci.yml's knob.
unset COVER_BUDGET_LIST
: > "$TMP/t"
check "go-test-budget.txt" 0 0
job="$(awk '$0 == "  go-coverage:" { on = 1; next } on && /^  [a-z][a-z0-9-]*:$/ { exit } on' "$CI")"
grep -qx '          COVER_BUDGET_ENFORCE: "[01]"' <<<"$job" || note_fail "ci.yml's go-coverage job lacks COVER_BUDGET_ENFORCE"

if [[ $FAILURES -ne 0 ]]; then
    echo "$FAILURES failure(s)"
    exit 1
fi
echo "PASS: coverage-gate budget"
